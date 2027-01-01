// 管理接口只维护服务端登记的独立上游。新增和编辑共用全量配置与版本校验，
// 凭据只写不读，核对目录时也只接受已保存的线路编号。所有入口由管理员中间件保护。
package station

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	"transferstation/internal/wire"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
)

// routeAliases 区分省略字段和明确清空映射。省略时必须保留原值，否则改权重的旧表单
// 可能意外更换上游型号。逐项读取 JSON 对象，禁止同一公开型号被后一项静默覆盖。
type routeAliases map[string]string

// UnmarshalJSON 只接受单个对象，显式 null 不代表解除映射。解析错误不携带输入内容。
func (a *routeAliases) UnmarshalJSON(raw []byte) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') || *a != nil {
		return invalidRouteConfig
	}
	*a = routeAliases{}
	for dec.More() {
		tok, err := dec.Token()
		id, ok := tok.(string)
		var mapped string
		if err != nil || !ok || (*a)[id] != "" || len(*a) >= 100 || dec.Decode(&mapped) != nil || mapped == "" {
			return invalidRouteConfig
		}
		(*a)[id] = mapped
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') {
		return invalidRouteConfig
	}
	return nil
}

// adminRoutes 使用字段白名单输出运营可见的配置。旧池和独立线路分开返回，
// 同一池出现任何独立线路时旧授权即被覆盖，与当前是否启用无关。
func (s *Server) adminRoutes(c *gin.Context) error {
	ctx := c.Request.Context()
	routes, err := s.directRoutes(ctx)
	if err != nil {
		return err
	}
	var health map[string]gin.H
	if len(routes) > 0 {
		health, err = s.routeHealth(ctx, routes)
		if err != nil {
			return err
		}
	}
	legacy := []string{}
	if s.key != "" {
		legacy = append(legacy, "station")
	}
	legacy = append(legacy, slices.Sorted(maps.Keys(s.providerKeys))...)
	rows := make([]gin.H, 0, len(routes))
	for _, r := range routes {
		rows = append(rows, gin.H{
			"id": r.ID, "provider": r.Provider, "origin": r.Origin, "protocol": r.Protocol,
			"allowed":  s.routes.allowed[r.Origin],
			"priority": r.Priority, "weight": r.Weight, "active": r.Active, "compact": r.Compact,
			"models": r.Models, "model_map": r.ModelMap, "revision": r.Revision,
			"generation": r.Generation, "health": health[r.ID],
		})
	}
	c.JSON(200, gin.H{"configured": s.routes.aead != nil && len(s.routes.origins) > 0, "origins": s.routes.origins, "legacy": legacy, "routes": rows})
	return nil
}

// saveRoute 必须显式设置启停、能力和型号，防止未加载完的编辑表单扩大授权。revision=0 只可创建。
// 更新时空凭据沿用原授权；重新填写新凭据或修改真实型号映射或协议均切换代次，旧会话不能跨代发送。
func (s *Server) saveRoute(c *gin.Context) error {
	var b struct {
		ID, Provider, Origin, Key string
		Protocol                  json.RawMessage
		Priority, Weight          *int
		Active, Compact           *bool
		Revision                  int
		Models                    []string
		ModelMap                  routeAliases `json:"model_map"`
	}
	if err := read(c, &b); err != nil {
		return err
	}
	if s.routes.aead == nil || len(s.routes.origins) == 0 {
		return fail(409, "请先配置独立上游主密钥和允许的源")
	}
	if b.Priority == nil || b.Weight == nil || b.Active == nil || b.Compact == nil || b.Revision < 0 {
		return fail(400, "请指定优先级、权重、启停状态、能力和有效版本")
	}
	if b.Revision == 0 && b.ModelMap == nil {
		b.ModelMap = routeAliases{}
	}
	r := upstreamRoute{ID: b.ID, Provider: b.Provider, Origin: b.Origin, Key: b.Key,
		Priority: *b.Priority, Weight: *b.Weight, Active: *b.Active, Compact: *b.Compact,
		Revision: b.Revision, Models: b.Models, ModelMap: b.ModelMap}
	// 旧版表单未提交 protocol 时，新建采用历史默认，编辑则在写锁内继承原协议。
	if b.Protocol != nil && (json.Unmarshal(b.Protocol, &r.Protocol) != nil || !r.Protocol.Valid()) {
		return fail(400, "请选择有效的上游协议")
	}
	if !s.routes.allowed[r.Origin] || !r.validRouteMetadata() {
		return fail(400, "请检查线路编号、所属池、允许的源、优先级、权重与模型映射")
	}
	if (r.Revision == 0 || r.Key != "") && !s.validRouteKey(r.Key) {
		return fail(400, "请提供独立的上游授权，不能复用客户密钥或旧工作空间密钥")
	}
	ctx := c.Request.Context()
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		// 管理操作很少，用事务级独占咨询锁串行化跨实例写入。在下一条语句的新快照里
		// 统计商家和线路上限，避免两个管理员同时占用最后一个名额。此处不执行上游请求。
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(710824)"); err != nil {
			return err
		}
		existing, err := s.readRoutes(ctx, tx, s.routes)
		if err != nil {
			return err
		}
		action, err := s.prepareRoute(&r, existing)
		if err != nil {
			return err
		}
		sealed := s.routes.aead.Seal(nil, nil, []byte(r.Key), r.routeAAD())
		// 凭据明文不进入 SQL。冲突分支只允许用精确的前一版覆盖同一不可变标识，
		// 旧表单即使提交空凭据也无法撤回他人的轮换。审计与变更同事务提交。
		tag, err := tx.Exec(ctx, `INSERT INTO upstream_routes AS old
 (id,provider,origin,priority,weight,active,compact,models,model_map,revision,generation,key_ciphertext,key_digest,protocol)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)
 ON CONFLICT(id) DO UPDATE SET priority=excluded.priority,weight=excluded.weight,
 active=excluded.active,compact=excluded.compact,models=excluded.models,model_map=excluded.model_map,
 revision=excluded.revision,generation=excluded.generation,key_ciphertext=excluded.key_ciphertext,
 key_digest=excluded.key_digest,protocol=excluded.protocol,updated=now()
 WHERE old.provider=excluded.provider AND old.origin=excluded.origin AND old.revision=excluded.revision-1`,
			r.ID, r.Provider, r.Origin, r.Priority, r.Weight, r.Active, r.Compact, r.Models, r.ModelMap, r.Revision, r.Generation, sealed, s.digest("upstream-key", r.Key), r.Protocol)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return fail(409, "线路版本已变化，请刷新后重试")
		}
		if err = s.invalidateRouteProposals(ctx, tx, c.GetInt("uid"), r.Provider); err != nil {
			return err
		}
		if r.Provider != standardPool && r.Active {
			if err = s.restoreOffers(ctx, tx, r.Provider, ""); err != nil {
				return err
			}
		}
		target := fmt.Sprintf("%s/%s revision=%d generation=%d active=%t protocol=%s", r.Provider, r.ID, r.Revision, r.Generation, r.Active, r.Protocol)
		return audit(ctx, tx, c.GetInt("uid"), action, target)
	})
	if err != nil {
		return err
	}
	c.JSON(200, gin.H{"ok": true, "revision": r.Revision, "generation": r.Generation})
	return nil
}

// prepareRoute 只在持有管理写锁时分配下一版。新旧来源同名商家只算一个池，
// 平台标准池单独占位。停用不删除行，避免凭据复用、旧授权恢复或历史绑定失去对象。
func (s *Server) prepareRoute(r *upstreamRoute, existing []upstreamRoute) (string, error) {
	counts := s.initialRouteCapacity()
	var old upstreamRoute
	for _, other := range existing {
		if other.ID == r.ID {
			old = other
		} else {
			counts.add(other)
		}
		if other.Key == r.Key {
			return "", fail(409, "该上游凭据已使用，请提供另一份独立授权")
		}
	}
	if r.Revision != old.Revision {
		return "", fail(409, "线路已存在或版本已变化，请刷新后重试")
	}
	if !counts.add(*r) {
		return "", fail(409, "最多支持 16 家商家，每个池最多启用 8 条、登记 32 条独立线路")
	}
	if r.Protocol == "" {
		r.Protocol = old.Protocol
		if old.ID == "" {
			r.Protocol = wire.Responses
		}
	}
	if !r.Protocol.Valid() || r.Compact && r.Protocol != wire.Responses {
		return "", fail(400, "只有 Responses 线路可开启 Compact")
	}
	r.Revision++
	if old.ID == "" {
		r.Generation = 1
		return "route-create", nil
	}
	if r.Provider != old.Provider || r.Origin != old.Origin {
		return "", fail(409, "已登记的线路不能更换所属池或源")
	}
	if r.ModelMap == nil {
		r.ModelMap = old.ModelMap
		if !r.validRouteMetadata() {
			return "", fail(400, "原有映射超出新的模型范围，请同步调整映射")
		}
	}
	r.Generation = old.Generation
	action := "route-update"
	if r.Key != "" {
		action = "route-rotate"
		r.Generation++
	} else {
		r.Key = old.Key
		if r.Protocol != old.Protocol || !maps.Equal(r.ModelMap, old.ModelMap) {
			r.Generation++
		}
	}
	return action, nil
}

// checkRoute 在资金预扣事务中复核授权。旧池没有可锁定的行，使用管理写锁的共享模式，
// 确保首条独立线路登记与旧池预扣按提交顺序生效；独立线路只锁对应行，允许同时预扣。
// 已提交预扣继续使用内存中的原始快照，网络发送及响应期间不持有这些锁。
func (s *Server) checkRoute(ctx context.Context, tx pgx.Tx, r upstreamRoute) error {
	changed := fail(409, "线路已变更，请重新发起请求")
	var ok bool
	if r.ID == "" {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock_shared(710824)"); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, "SELECT NOT EXISTS(SELECT FROM upstream_routes WHERE provider=$1)", r.Provider).Scan(&ok); err != nil {
			return err
		}
		if !ok {
			return changed
		}
		return nil
	}
	// 预检之后，其他调用的失败仍可能触发冷却。资金冻结前再看一次已提交的同代状态，
	// 不持有健康记录锁，避免与在途响应结算互相等待。
	err := tx.QueryRow(ctx, `SELECT true FROM upstream_routes u
 WHERE u.id=$1 AND u.provider=$2 AND u.revision=$3 AND u.generation=$4 AND u.protocol=$5 AND u.active
 AND NOT EXISTS(SELECT FROM route_health h WHERE h.route_id=u.id AND h.generation=u.generation
 AND h.cooldown_until>statement_timestamp()) FOR SHARE OF u`, r.ID, r.Provider, r.Revision, r.Generation, r.Protocol).Scan(&ok)
	if errors.Is(err, pgx.ErrNoRows) {
		return changed
	}
	return err
}

// probeRoute 对指定线路执行一次只读目录查询，停用期间也能在恢复销售前核验授权。
// 该操作不调用推理、不改变健康状态，不接受临时地址、凭据或客户输入。
func (s *Server) probeRoute(c *gin.Context) error {
	var b struct{ ID string }
	if err := read(c, &b); err != nil {
		return err
	}
	if !providerID.MatchString(b.ID) {
		return fail(400, "请指定已登记的线路编号")
	}
	ctx := c.Request.Context()
	actor := c.GetInt("uid")
	if err := s.allow(ctx, "route-probe:"+s.digest("probe", strconv.Itoa(actor)), 30, 60); err != nil {
		return err
	}
	routes, err := s.directRoutes(ctx)
	if err != nil {
		return err
	}
	for _, r := range routes {
		if r.ID != b.ID {
			continue
		}
		if !s.routes.allowed[r.Origin] {
			return fail(409, "该线路的源已移出允许清单")
		}
		models, probeErr := s.routeCatalog(ctx, r, nil)
		logCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		if err := pgx.BeginFunc(logCtx, s.db, func(tx pgx.Tx) error {
			target := fmt.Sprintf("%s/%s revision=%d ok=%t", r.Provider, r.ID, r.Revision, probeErr == nil)
			return audit(logCtx, tx, actor, "route-probe", target)
		}); err != nil {
			return err
		}
		if probeErr != nil {
			return fail(502, "无法核对该线路的模型目录")
		}
		c.JSON(200, gin.H{"models": models})
		return nil
	}
	return fail(404, "未找到该线路")
}
