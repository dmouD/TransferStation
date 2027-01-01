// 运营只能批准、驳回或取消既有的报价，无法通过审核接口代改商家零售价。
// 采购条件由运营在上架审批时填写。普通调价继承原采购版本，定时发布前再次核对授权与依赖。
package station

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
)

// procurementInput 不接受省略的成本或能力。显式 0 是允许的采购价，FX 为人民币微元。
type procurementInput struct {
	Currency  string `json:"currency"`
	FX        int64  `json:"fx"`
	BuyInput  *int64 `json:"buy_input"`
	BuyCached *int64 `json:"buy_cached"`
	BuyOutput *int64 `json:"buy_output"`
	Compact   *bool  `json:"compact"`
}

// reviewListing 当前登录管理员是唯一审核人。错误与成功都不回显采购条件，客户只能查看状态和驳回说明。
func (s *Server) reviewListing(c *gin.Context) error {
	var b struct {
		ID          int               `json:"id"`
		Action      string            `json:"action"`
		Reason      string            `json:"reason"`
		Procurement *procurementInput `json:"procurement"`
	}
	if err := read(c, &b); err != nil {
		return err
	}
	actor, ctx := c.GetInt("uid"), c.Request.Context()
	b.Reason = strings.TrimSpace(b.Reason)
	if !validListingID(b.ID) || (b.Action != "approve" && b.Action != "reject" && b.Action != "cancel") ||
		b.Action == "approve" && b.Reason != "" || b.Action != "approve" && (b.Procurement != nil || !merchantText(b.Reason, 500, true)) {
		return fail(400, "请核对报价和审核操作，驳回或取消必须填写原因")
	}
	var result map[string]any
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if b.Action == "approve" {
			if err := s.processListing(ctx, tx, b.ID, actor, b.Procurement); err != nil {
				return err
			}
		} else {
			// 管理员可能曾经是该商家的申请人。驳回与取消也只能由其他运营账号处理。
			var owner int
			if err := tx.QueryRow(ctx, `SELECT a.uid FROM merchant_proposals p JOIN merchant_applications a ON a.id=p.application_id
 WHERE p.id=$1 FOR SHARE OF a`, b.ID).Scan(&owner); err != nil {
				return err
			}
			if owner == actor {
				return fail(403, "不能审核自己的报价")
			}
			status := "rejected"
			if b.Action == "cancel" {
				status = "cancelled"
			}
			if err := closeProposal(ctx, tx, b.ID, actor, status, b.Reason); err != nil {
				return err
			}
		}
		var err error
		result, err = listingDetails(ctx, tx, b.ID)
		return err
	})
	if err != nil {
		return err
	}
	if result["status"] == "stale" {
		return fail(409, "授权、型号或报价已变化，该提案已失效")
	}
	c.JSON(200, gin.H{"proposal": result})
	return nil
}

// closeProposal 原子检查允许的前态。撤回可以发生在送审或排期期间，运营驳回只针对待审，
// 取消只针对排期。竞态失败不改原因与审计，已发布版本只能由新提案取代。
func closeProposal(ctx context.Context, tx pgx.Tx, id, actor int, status, reason string) error {
	expected := []string{"pending", "scheduled"}
	switch status {
	case "rejected":
		expected = []string{"pending"}
	case "cancelled":
		expected = []string{"scheduled"}
	case "withdrawn", "stale":
	default:
		return fail(400, "状态无效")
	}
	tag, err := tx.Exec(ctx, `UPDATE merchant_proposals SET status=$2,closed_by=$3,reason=$4 WHERE id=$1 AND status=ANY($5::text[])`,
		id, status, actor, reason, expected)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return fail(409, "该报价已经处理，请刷新")
	}
	return audit(ctx, tx, actor, "listing_"+status, fmt.Sprintf("proposal=%d", id))
}

// storedListing 保留提交时的零售意图和规则判定。复核时按当前授权重新计算，再与原判定比对。
type storedListing struct {
	input           listingInput
	kind            string
	delay, reviewer int
	review          bool
}

// listingForUpdate 只在取得入驻行和型号锁后读取待执行提案，避免与撤销或直接调价拿锁顺序相反。
// 任务只会拿到数据库时钟已经到期的行，已发布、撤回、重复消费都不会再次执行。
func listingForUpdate(ctx context.Context, tx pgx.Tx, id int, due bool) (storedListing, error) {
	var saved storedListing
	b := &saved.input
	query := `SELECT application_id,model,base_id,base_compact,coalesce(current_id,0),input,cached,output,kind,delay_hours,requires_review,coalesce(reviewed_by,0)
 FROM merchant_proposals WHERE id=$1 AND `
	if due {
		query += "status='scheduled' AND effective_at<=clock_timestamp()"
	} else {
		query += "status='pending'"
	}
	err := tx.QueryRow(ctx, query+" FOR UPDATE", id).Scan(&b.ApplicationID, &b.Model, &b.BaseID, &b.BaseCompact, &b.CurrentID,
		&b.Input, &b.Cached, &b.Output, &saved.kind, &saved.delay, &saved.review, &saved.reviewer)
	active := saved.kind != "delist"
	b.Active = &active
	return saved, err
}

// processListing 供人工通过与定时器共用，actor=0 专供定时任务。依次锁申请人、型号和提案，
// 到期时重新核验权属、启停、授权范围、规格及两份价格版本。业务条件不再满足时终止并留痕，
// 数据库故障则回滚以便下轮重试，不会把网络故障当成审批成功。
func (s *Server) processListing(ctx context.Context, tx pgx.Tx, id, actor int, proc *procurementInput) error {
	due := actor == 0
	var appID int
	var model string
	if err := tx.QueryRow(ctx, "SELECT application_id,model FROM merchant_proposals WHERE id=$1", id).Scan(&appID, &model); err != nil {
		return err
	}
	owner, err := readListingOwner(ctx, tx, appID, 0, true)
	if err != nil {
		return err
	}
	if actor == owner.UID {
		return fail(403, "不能审核自己的报价")
	}
	st, err := s.readListingState(ctx, tx, owner, model, true)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	saved, err := listingForUpdate(ctx, tx, id, due)
	if errors.Is(err, pgx.ErrNoRows) {
		if due {
			return nil
		}
		return fail(409, "该报价不在待审核状态，请刷新")
	}
	if err != nil {
		return err
	}
	// 通道维护会暂停通过和定时发布，保留原状态和截止时间。锁内复查覆盖扫描与暂停交错，
	// 授权撤销、下架或版本变化仍由对应写入事务使提案失效。
	if st.baseID != 0 && !st.channelActive {
		if due {
			return nil
		}
		return fail(409, "全局通道已暂停，恢复后再审核")
	}
	if due {
		actor = saved.reviewer
		if actor == 0 {
			actor = owner.UID
		}
	}
	plan, ruleErr := st.buildListingPlan(saved.input)
	if !owner.Permitted || ruleErr != nil || plan.kind != saved.kind || plan.review != saved.review || plan.delay != saved.delay {
		return closeProposal(ctx, tx, id, actor, "stale", "商家资格、线路、平台规格或原报价已变化，请重新提交")
	}
	if plan.kind == "listing" || plan.kind == "relist" {
		if err = reviewProcurement(ctx, tx, id, proc, due, st.compact, &plan.price); err != nil {
			var invalid fault
			if due && errors.As(err, &invalid) {
				return closeProposal(ctx, tx, id, actor, "stale", "已审核的采购条件或 Compact 能力不再有效")
			}
			return err
		}
	} else if proc != nil {
		return fail(400, "本次调价须沿用原采购条件")
	}
	if !due {
		// 大幅涨价从运营通过时起重新计算完整三小时，不能抵扣此前等待审批的时间。
		_, err = tx.Exec(ctx, `WITH moment AS MATERIALIZED (SELECT clock_timestamp() AS t)
   UPDATE merchant_proposals SET status='scheduled',reviewed_by=$2,reviewed_at=t,effective_at=t+delay_hours*interval '1 hour'
   FROM moment WHERE id=$1`, id, actor)
		if err != nil {
			return err
		}
		if err = audit(ctx, tx, actor, "listing_approve", fmt.Sprintf("proposal=%d delay=%dh", id, plan.delay)); err != nil {
			return err
		}
		if plan.delay > 0 {
			return nil
		}
	}
	return s.publishListing(ctx, tx, id, actor, plan.price)
}

// reviewProcurement 首发和重新上架不能依赖零值默认成本。先明确审核，再按同一提案编号保存，
// 延迟发布只能使用此前核准的采购条件。没有运营写入的采购记录时不能转成免费采购。
func reviewProcurement(ctx context.Context, tx pgx.Tx, id int, in *procurementInput, due, compact bool, p *adminInput) error {
	if due {
		err := tx.QueryRow(ctx, "SELECT currency,fx,buy_input,buy_cached,buy_output,compact FROM merchant_procurement WHERE proposal_id=$1", id).
			Scan(&p.Currency, &p.FX, &p.BuyInput, &p.BuyCached, &p.BuyOutput, &p.Compact)
		if errors.Is(err, pgx.ErrNoRows) {
			return fail(409, "缺少已审核的采购条件")
		}
		if err != nil {
			return err
		}
	} else {
		if in == nil || in.BuyInput == nil || in.BuyCached == nil || in.BuyOutput == nil || in.Compact == nil {
			return fail(400, "首次或重新上架必须填写完整采购条件和 Compact 能力")
		}
		p.Currency, p.FX, p.BuyInput, p.BuyCached, p.BuyOutput, p.Compact = in.Currency, in.FX, *in.BuyInput, *in.BuyCached, *in.BuyOutput, *in.Compact
	}
	if p.Compact && !compact {
		return fail(400, "平台型号或商家线路未开放 Compact")
	}
	if err := validatePriceVersion(*p); err != nil {
		return err
	}
	if due {
		return nil
	}
	_, err := tx.Exec(ctx, `INSERT INTO merchant_procurement(proposal_id,currency,fx,buy_input,buy_cached,buy_output,compact)
  VALUES($1,$2,$3,$4,$5,$6,$7)`, id, p.Currency, p.FX, p.BuyInput, p.BuyCached, p.BuyOutput, p.Compact)
	return err
}
