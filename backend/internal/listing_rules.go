// 商家只能提交三个零售单价与上架意图。申请代次、平台版本和当前报价共同限定提交对象。
// 预览、提交和审核都在服务端重新计算变动方向，不信任前端的涨幅、身份、成本或生效时间。
package station

import (
	"context"
	"errors"
	"log"
	"math"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
)

// listingInput 显式区分未填写与 0。首次上架没有历史，必须传 current_id=0。
// 下架不接收售价，使用数据库中同一历史版本的完整费用，防止通过下架重置涨幅基准。
type listingInput struct {
	ApplicationID int    `json:"application_id"`
	Model         string `json:"model"`
	BaseID        int    `json:"base_id"`
	// BaseCompact 来自展示的型号和授权池能力，只用于检测过期预览，不能授予新的 Compact 权限。
	BaseCompact *bool  `json:"base_compact"`
	CurrentID   *int   `json:"current_id"`
	Active      *bool  `json:"active"`
	Input       *int64 `json:"input"`
	Cached      *int64 `json:"cached"`
	Output      *int64 `json:"output"`
}

// validListingID 限定为 PostgreSQL serial 正整数，避免无效版本在查询时转换溢出。
func validListingID(id int) bool { return id > 0 && id <= math.MaxInt32 }

// validate 只做请求形状检查。价格和授权是否可用必须到事务中以当前的规格和线路为准。
func (b listingInput) validate() error {
	if !validListingID(b.ApplicationID) || !validListingID(b.BaseID) || !validName.MatchString(b.Model) ||
		b.CurrentID == nil || (*b.CurrentID != 0 && !validListingID(*b.CurrentID)) || b.Active == nil {
		return fail(400, "请使用当前商家、型号及报价版本")
	}
	if *b.Active && (b.Input == nil || b.Cached == nil || b.Output == nil || b.BaseCompact == nil) {
		return fail(400, "请核对型号能力，并完整填写输入、缓存和输出单价")
	}
	if !*b.Active && (b.Input != nil || b.Cached != nil || b.Output != nil) {
		return fail(400, "下架不能同时修改单价")
	}
	return nil
}

// listingOwner 的商家编号来自已批准的申请。同一商家变更属主后，旧申请不再具有写权限。
type listingOwner struct {
	ID, UID   int
	Provider  string
	Permitted bool
}

// readListingOwner 先锁定入驻申请和申请人身份，与撤销、封禁串行。预览只使用可重复读快照。
// uid 为 0 仅用于服务端运营审批和定时任务；商家接口必须传会话 uid，不接受请求中的账号。
func readListingOwner(ctx context.Context, tx pgx.Tx, application, uid int, lock bool) (listingOwner, error) {
	q := `SELECT a.id,a.uid,coalesce(a.provider,''),a.status='approved' AND NOT u.banned AND NOT u.admin
 FROM merchant_applications a JOIN users u ON u.id=a.uid WHERE a.id=$1 AND ($2::int=0 OR a.uid=$2)`
	if lock {
		q += " FOR SHARE OF a,u"
	}
	var owner listingOwner
	err := tx.QueryRow(ctx, q, application, uid).Scan(&owner.ID, &owner.UID, &owner.Provider, &owner.Permitted)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && uid != 0 && !owner.Permitted {
		return owner, fail(403, "当前账号没有该商家的有效经营资格")
	}
	return owner, err
}

// listingCatalog 只检查本地启用范围和部署允许源，不读取密钥或探测上游。
// 一旦有独立线路，旧池授权即失效。瞬时冷却影响实际选路，不改写运营已授予的型号范围。
const listingCatalog = `WITH pool AS MATERIALIZED (
 SELECT r.models,r.compact,r.active AND r.origin=ANY($2::text[]) AS enabled FROM upstream_routes r WHERE r.provider=$1
)
SELECT p.model,p.id AS base_id,p.context_limit,p.output_limit,p.input,p.cached,p.output,
 m.active AND ch.active AS listed,
 coalesce(scope.enabled,$3::bool) AS available,p.compact AND coalesce(scope.compact,$3::bool) AS compact
 FROM current_prices p JOIN models m USING(model) JOIN channel_models cm ON cm.model=m.model AND cm.channel='router'
 JOIN channels ch ON ch.id=cm.channel
 CROSS JOIN LATERAL (
  SELECT bool_or(enabled AND (cardinality(models)=0 OR p.model=ANY(models))) AS enabled,
  bool_or(enabled AND compact AND (cardinality(models)=0 OR p.model=ANY(models))) AS compact FROM pool
 ) scope WHERE p.provider IS NULL`

// listingState 保存单次操作内的标准版本和旧商家版本。old 中含有采购字段，只允许内部继承，不能序列化。
type listingState struct {
	name                               string
	baseID, contextLimit, outputLimit  int
	active, listed, available, compact bool
	channelActive                      bool
	old                                adminInput
}

// readListingState 按型号、商家、通道和授权池顺序与旧运营发布入口串行。必须在拿到锁后的
// 新语句中读取实际价格版本，否则等待期间已提交的版本可能仍不可见。读预览不请求写锁。
func (s *Server) readListingState(ctx context.Context, tx pgx.Tx, owner listingOwner, model string, lock bool) (listingState, error) {
	var st listingState
	q := `SELECT v.name,v.active,ch.active FROM models m JOIN providers v ON v.id=$1 JOIN channels ch ON ch.id='router' WHERE m.model=$2`
	if lock {
		q += " FOR UPDATE OF m FOR SHARE OF v,ch"
	}
	started := time.Now()
	err := tx.QueryRow(ctx, q, owner.Provider, model).Scan(&st.name, &st.active, &st.channelActive)
	// 统计包含取锁等待的语句耗时，只记录业务编号和耗时，不能把完整耗时当作纯锁等待。
	if elapsed := time.Since(started); lock && elapsed >= 250*time.Millisecond {
		log.Printf("商家报价取锁较慢 application=%d elapsed_ms=%d", owner.ID, elapsed.Milliseconds())
	}
	if err != nil {
		return st, err
	}
	if lock {
		// 与上游登记事务共用同一个配置锁，避免旧池刚被接管时仍按旧授权发布。
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock_shared(710824)"); err != nil {
			return st, err
		}
	}
	// 复用目录查询的授权判定。单项提交不读取平台零售价，忽略展示专用列。
	err = tx.QueryRow(ctx, listingCatalog+" AND p.model=$4", owner.Provider, s.routes.origins, s.providerKeys[owner.Provider] != "", model).
		Scan(nil, &st.baseID, &st.contextLimit, &st.outputLimit, nil, nil, nil, &st.listed, &st.available, &st.compact)
	if err != nil {
		return st, err
	}
	old := &st.old
	old.Model, old.Provider = model, owner.Provider
	err = tx.QueryRow(ctx, `SELECT id,input,cached,output,buy_input,buy_cached,buy_output,currency,fx,compact,offered,context_limit,output_limit
 FROM current_prices WHERE provider=$1 AND model=$2`, owner.Provider, model).
		Scan(&old.ID, &old.Input, &old.Cached, &old.Output, &old.BuyInput, &old.BuyCached, &old.BuyOutput, &old.Currency, &old.FX,
			&old.Compact, &old.Active, &old.ContextLimit, &old.OutputLimit)
	if errors.Is(err, pgx.ErrNoRows) {
		return st, nil
	}
	return st, err
}

// listingPlan 为生效前的本地判定。首次上架和重新上架必须经运营确认采购与 Compact 能力。
// 有任何一项涨价便排期，降价不能抵消其他费用的上涨。
type listingPlan struct {
	price  adminInput
	kind   string
	review bool
	delay  int
}

// needsRelist 同步约束商家提案与运营采购编辑。规格或已发布的 Compact 能力失配时，
// 旧零售价不能直接续用，即使本次只降价也必须按新规格重新审批。
func (st listingState) needsRelist() bool {
	old := st.old
	return !old.Active || old.ContextLimit != st.contextLimit || old.OutputLimit != st.outputLimit || old.Compact && !st.compact
}

// buildListingPlan 共用预览、提交、复核时的同一条规则。只比较整数微元，单位上限 9×10^15，
// 乘 4、5 均落在 int64 内。严格大于 25% 才需额外审核，缓存价从 0 增至正数必触发。
func (st listingState) buildListingPlan(b listingInput) (listingPlan, error) {
	old := st.old
	if b.BaseID != st.baseID || *b.CurrentID != old.ID {
		return listingPlan{}, fail(409, "价格或型号版本已变化，请刷新后重新预览")
	}
	if !*b.Active {
		if old.ID == 0 || !old.Active {
			return listingPlan{}, fail(409, "该型号没有可下架的报价")
		}
		old.Active = false
		return listingPlan{price: old, kind: "delist"}, nil
	}
	if !st.active || !st.listed || !st.available {
		return listingPlan{}, fail(409, "商家、平台型号或商家线路已停用或未获授权")
	}
	if b.BaseCompact == nil || *b.BaseCompact != st.compact {
		return listingPlan{}, fail(409, "型号的 Compact 能力已变化，请刷新后重新预览")
	}
	plan := listingPlan{price: old}
	p := &plan.price
	p.Active = true
	p.Input, p.Cached, p.Output = *b.Input, *b.Cached, *b.Output
	p.ContextLimit, p.OutputLimit = st.contextLimit, st.outputLimit
	if st.needsRelist() {
		plan.kind, plan.review = "relist", true
		if old.ID == 0 {
			plan.kind = "listing"
		}
		// 仅为预检零售上界使用零成本占位。发布前必须加载本次审批填写的真实采购条件。
		p.FX, p.Currency, p.BuyInput, p.BuyCached, p.BuyOutput, p.Compact = 1000000, "CNY", 0, 0, 0, false
	}
	if err := validatePriceVersion(*p); err != nil {
		return listingPlan{}, err
	}
	if old.ID == 0 {
		return plan, nil
	}
	var changed bool
	for _, pair := range [][2]int64{{old.Input, p.Input}, {old.Cached, p.Cached}, {old.Output, p.Output}} {
		if pair[1] == pair[0] {
			continue
		}
		changed = true
		if pair[1] > pair[0] {
			plan.delay = 3
			if pair[1]*4 > pair[0]*5 {
				plan.review = true
			}
		}
	}
	if plan.kind == "relist" {
		return plan, nil
	}
	if !changed {
		return listingPlan{}, fail(400, "报价未发生变化")
	}
	plan.kind = "decrease"
	if plan.delay != 0 {
		plan.kind = "increase"
	}
	return plan, nil
}

// preview 只展示公开零售字段。具体生效时间由提交或审批事务依据数据库时钟计算。
func (p listingPlan) preview(owner listingOwner, st listingState) gin.H {
	return gin.H{
		"id": 0, "application_id": owner.ID, "provider": owner.Provider, "name": st.name, "model": p.price.Model, "base_id": st.baseID,
		"current_id": st.old.ID, "kind": p.kind, "status": "preview", "input": p.price.Input, "cached": p.price.Cached, "output": p.price.Output,
		"old_input": st.old.Input, "old_cached": st.old.Cached, "old_output": st.old.Output, "requires_review": p.review,
		"delay_hours": p.delay, "base_compact": st.compact, "context_limit": st.contextLimit, "output_limit": st.outputLimit,
		"created": time.Now().UTC(), "effective_at": nil, "published_at": nil, "reason": "", "price_id": nil,
	}
}
