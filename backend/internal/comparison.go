// 商家选择与商家内选路严格分层。订阅与报价决定可以购买什么产品，线路只改变同一报价的实际履约方。
// 比价、目录和正式请求不接受客户指定上游地址或账号。发出推理后不允许在任何一层重放。
package station

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"time"

	"transferstation/internal/wire"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
)

// maximumFee 与预扣复用同一整数微元公式。报价基于全上下文无缓存输入和本次输出上限，
// 发送时还不知道实际输入、缓存命中与输出长度，不能保证实际扣费最低。
func (p price) maximumFee(output int, multiplier int64) (int64, error) {
	return quote(usage{int64(p.ContextLimit), 0, int64(output)}, p.Input, p.Cached, p.Output, multiplier, 10000)
}

// previewBudget 在一次预览的顺序选路内使用。总页数等于一次完整的单线路目录上限，
// 避免因商家或备线增多放大免费查询。正式选路与并行模型目录不持有此对象。
type previewBudget struct{ remaining int }

// errPreviewLimit 表示本次核对没有完成，不是缺货或故障，不能据此改选其他商家。
var errPreviewLimit = fail(503, "本次比价预览的目录页数已达上限，请缩小商家范围后再试")

// compare 只按当前客户的真实订阅和指定策略模拟新请求，使用标准倍率，无密钥、无推理、无预扣。
// 仅返回商家与零售选择原因，内部线路、工作空间和上游目录不出现在响应中。
func (s *Server) compare(c *gin.Context) error {
	var b struct {
		Model    string
		Output   int
		Compact  bool
		Protocol wire.Protocol
		Routing  json.RawMessage
	}
	if err := read(c, &b); err != nil {
		return err
	}
	if !validName.MatchString(b.Model) || b.Output < 1 || b.Output > 10000000 {
		return fail(400, "请检查模型和最大输出 Token")
	}
	if b.Protocol == "" {
		b.Protocol = wire.Responses
	}
	if !b.Protocol.Valid() || b.Compact && b.Protocol != wire.Responses {
		return fail(400, "请选择有效的入口协议")
	}
	policy, err := decodeRouting(b.Routing)
	if err != nil {
		return err
	}
	ctx := c.Request.Context()
	uid := c.GetInt("uid")
	if err := s.allow(ctx, "comparison:"+strconv.Itoa(uid), 12, 60); err != nil {
		return err
	}
	plan := &transferPlan{source: b.Protocol, preview: &previewBudget{remaining: catalogPageLimit}}
	k := identity{plan: plan, uid: uid, multiplier: 10000, market: true, policy: policy, seed: token(16)}
	p, err := s.bestOffer(ctx, k, b.Model, "", b.Output, b.Compact)
	if err != nil {
		return err
	}
	amount, err := p.maximumFee(b.Output, k.multiplier)
	if err != nil {
		return err
	}
	d := p.decision
	c.JSON(200, gin.H{"provider": p.Provider, "price_id": p.ID, "maximum": amount,
		"strategy": d.strategy, "reason": d.reason, "skipped": d.skipped})
	return nil
}

type rankedOffer struct {
	price   price
	fee     int64
	quality quality
}

// rankOffers 先满足硬限制，再按显式顺序或质量排序，最后按预留和编号稳定打破平局。
// 质量取同型号同接口一小时内至少五个有效样本；无有效质量或未指定顺序时回到价格排序。
func rankOffers(offers []rankedOffer, policy routingPolicy, rule modelRule) string {
	strategy := policy.strategy()
	if strategy == "priority" && len(rule.Providers) == 0 || strategy == "quality" && !slices.ContainsFunc(offers, func(o rankedOffer) bool { return o.quality.Samples >= 5 }) {
		strategy = "price"
	}
	latency := func(q quality) int {
		if q.Latency == nil {
			return int(^uint(0) >> 1)
		}
		return *q.Latency
	}
	slices.SortFunc(offers, func(a, b rankedOffer) int {
		switch strategy {
		case "priority":
			if c := cmp.Compare(slices.Index(rule.Providers, a.price.Provider), slices.Index(rule.Providers, b.price.Provider)); c != 0 {
				return c
			}
		case "quality":
			qa, qb := a.quality, b.quality
			if qa.Samples >= 5 && qb.Samples < 5 {
				return -1
			}
			if qb.Samples >= 5 && qa.Samples < 5 {
				return 1
			}
			if qa.Samples >= 5 {
				if c := cmp.Compare(qb.SuccessBPS, qa.SuccessBPS); c != 0 {
					return c
				}
				if c := cmp.Compare(latency(qa), latency(qb)); c != 0 {
					return c
				}
			}
		}
		if c := cmp.Compare(a.fee, b.fee); c != 0 {
			return c
		}
		return cmp.Compare(a.price.Provider, b.price.Provider)
	})
	return strategy
}

// bestOffer 保留原始计费模式。核验当前用户的订阅与可售报价，按密钥规则预先排除不合规候选。
// 只有客户明确选择 fallback 才跨过整家目录错误或冷却。缺失型号仍可继续，续聊只准原线路。
func (s *Server) bestOffer(ctx context.Context, k identity, model, previous string, output int, compact bool) (price, error) {
	pools, err := s.loadPools(ctx)
	if err != nil {
		return price{}, err
	}
	rows, err := s.db.Query(ctx, `SELECT `+priceCols+` FROM sellable_offers p
 JOIN provider_subscriptions sub ON sub.provider=p.provider AND sub.uid=$1
 WHERE p.model=$2 AND p.provider=ANY($3) AND ($4::text='' OR p.provider=$4)
 AND (NOT $5::boolean OR p.compact) ORDER BY p.provider`, k.uid, model, pools.providerIDs(), previous, compact)
	if err != nil {
		return price{}, err
	}
	prices, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (price, error) {
		var p price
		err := row.Scan(p.fields()...)
		return p, err
	})
	if err != nil {
		return price{}, err
	}
	rule := k.policy.rule(model)
	var metrics map[signalKey]quality
	path := k.plan.inboundPath(compact)
	pools.plan = k.plan
	if k.policy.strategy() == "quality" {
		metrics, err = s.marketQuality(ctx, model, path)
		if err != nil {
			return price{}, err
		}
	}
	skipped := []routeSkip{}
	offers := make([]rankedOffer, 0, len(prices))
	for _, p := range prices {
		if output > p.OutputLimit || compact && output != p.OutputLimit {
			return price{}, fail(409, "模型上限已变化，请刷新后重试")
		}
		fee, err := p.maximumFee(output, k.multiplier)
		if err != nil {
			return price{}, err
		}
		if !rule.permits(p, k.multiplier) || !k.policy.allowAmount(fee) {
			skipped = append(skipped, routeSkip{p.Provider, "limit"})
			continue
		}
		offers = append(offers, rankedOffer{p, fee, metrics[signalKey{p.Provider, model, path}]})
	}
	reason := rankOffers(offers, k.policy, rule)
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	problem := ""
	incompatible := false
	for i, offer := range offers {
		p := offer.price
		r, switched, issue := s.chooseRoute(ctx, pools, p.Provider, model, compact, k.bound, k.seed, k.policy.Fallback && i+1 < len(offers))
		if issue == "budget" {
			return price{}, errPreviewLimit
		}
		if issue != "" {
			skipped = append(skipped, routeSkip{p.Provider, issue})
			if previous != "" {
				break
			}
			if issue == "protocol" {
				incompatible = true
				continue
			}
			if issue != "missing" {
				if !k.policy.Fallback {
					return price{}, routeUnavailable(issue)
				}
				problem = issue
			}
			continue
		}
		if i > 0 || switched {
			reason = "fallback"
		}
		if previous != "" {
			reason = "bound"
		}
		p.decision = routeDecision{route: r, strategy: k.policy.strategy(), reason: reason, switched: i > 0 || switched, skipped: skipped}
		return p, nil
	}
	if previous != "" {
		return price{}, fail(409, "原商家或线路已不可用，请开启新对话")
	}
	if problem != "" {
		return price{}, routeUnavailable(problem)
	}
	if incompatible {
		return price{}, routeUnavailable("protocol")
	}
	if len(prices) > 0 && len(offers) == 0 {
		return price{}, fail(403, "没有满足密钥商家范围和限价的报价")
	}
	return price{}, fail(404, "已订阅商家中没有可用报价，请检查商家订阅、型号与能力")
}

// checkStandard 在预扣事务中确认平台总开关和价目仍有效，避免目录预检期间停用型号后继续转发。
// 历史 channel 标识 router 继续充当全平台销售开关，同时适用于独立上游。
func checkStandard(ctx context.Context, tx pgx.Tx, model string, id int) error {
	var ok bool
	err := tx.QueryRow(ctx, `SELECT true FROM models m JOIN channel_models cm ON cm.model=m.model AND cm.channel='router'
 JOIN channels ch ON ch.id=cm.channel WHERE m.model=$1 AND m.active AND ch.active FOR SHARE OF m,ch`, model).Scan(&ok)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if ok {
		if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM current_prices WHERE provider IS NULL AND model=$1 AND id=$2)", model, id).Scan(&ok); err != nil {
			return err
		}
	}
	if !ok {
		return fail(409, "平台型号或报价已变化，请刷新后重新发起")
	}
	return nil
}

// checkOffer 在钱包和密钥已锁定后，短暂共享锁定型号、商家、通道和订阅。
// 若退订、下架或改价先提交，使用第二条语句的新快照核验报价版本，失败回滚全部冻结和流水。
// 事务里不调用上游。预扣先提交时，本次请求继续使用已购买版本，不影响后续退订。
func checkOffer(ctx context.Context, tx pgx.Tx, uid int, model string, p price) error {
	changed := fail(409, "订阅或报价已变化，请刷新后重新发起")
	var ok bool
	err := tx.QueryRow(ctx, `SELECT true FROM models m JOIN channel_models cm ON cm.model=m.model AND cm.channel='router'
 JOIN channels ch ON ch.id=cm.channel JOIN providers v ON v.id=$2
 JOIN provider_subscriptions sub ON sub.provider=v.id AND sub.uid=$1
 WHERE m.model=$3 AND m.active AND ch.active AND v.active FOR SHARE OF m,ch,v,sub`, uid, p.Provider, model).Scan(&ok)
	if errors.Is(err, pgx.ErrNoRows) {
		return changed
	}
	if err != nil {
		return err
	}
	err = tx.QueryRow(ctx, "SELECT EXISTS(SELECT FROM sellable_offers WHERE id=$1 AND model=$2 AND provider=$3)", p.ID, model, p.Provider).Scan(&ok)
	if err != nil {
		return err
	}
	if !ok {
		return changed
	}
	return nil
}
