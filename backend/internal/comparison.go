// 自动比价只选授信商家的销售版本。RouterAPI 按该商家工作空间密钥的授权范围
// 决定实际渠道、上游账号和会话调度。这里不探测线路、不维护账号健康度，也不重放推理。
package station

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
)

// marketModels 聚合已订阅商家的实时目录，结果与在售报价、当前密钥授权求交并按精确 ID 去重。
// 目录查询最多四路并发，共用六秒期限。任一目录异常都显式报告，避免误判为无权访问或上架失败。
func (s *Server) marketModels(ctx context.Context, k identity) ([]gin.H, error) {
	rows, err := s.db.Query(ctx, `SELECT p.provider,p.model FROM sellable_offers p
 JOIN provider_subscriptions sub ON sub.provider=p.provider AND sub.uid=$1
 JOIN api_keys k ON k.id=$2 AND k.uid=$1 AND k.active AND NOT k.deleted AND k.market
 WHERE p.provider=ANY($3) AND (cardinality(k.allowed_models)=0 OR p.model=ANY(k.allowed_models))`, k.uid, k.key, s.providerIDs())
	if err != nil {
		return nil, err
	}
	byProvider := map[string]map[string]bool{}
	for rows.Next() {
		var id, model string
		if err := rows.Scan(&id, &model); err != nil {
			rows.Close()
			return nil, err
		}
		if byProvider[id] == nil {
			byProvider[id] = map[string]bool{}
		}
		byProvider[id][model] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	type listing struct {
		id     string
		models []string
		err    error
	}
	results := make(chan listing, len(byProvider))
	limit := make(chan struct{}, 4)
	var group sync.WaitGroup
	for id := range byProvider {
		group.Go(func() {
			limit <- struct{}{}
			defer func() { <-limit }()
			models, err := s.catalog(ctx, id)
			results <- listing{id, models, err}
		})
	}
	group.Wait()
	close(results)
	seen := map[string]bool{}
	ids := []string{}
	for r := range results {
		if r.err != nil {
			return nil, r.err
		}
		for _, model := range r.models {
			if byProvider[r.id][model] && !seen[model] {
				seen[model] = true
				ids = append(ids, model)
			}
		}
	}
	slices.Sort(ids)
	data := make([]gin.H, 0, len(ids))
	for _, id := range ids {
		data = append(data, gin.H{"id": id, "object": "model", "owned_by": "station"})
	}
	return data, nil
}

// maximumFee 与预扣复用同一整数微元公式。发送前无法知道命中缓存和真实输出，
// 因此比较全上下文无缓存输入与本次输出上限的合计，不承诺所有实际用量下都最便宜。
func (p price) maximumFee(output int, multiplier int64) (int64, error) {
	return quote(usage{int64(p.ContextLimit), 0, int64(output)}, p.Input, p.Cached, p.Output, multiplier, 10000)
}

// compare 是工作区中的免费核对。只按当前会话的订阅模拟新请求，不占用客户密钥、不发送输入。
// 显式请求与独立频率上限控制目录开销，退订或改价后付费网关仍会重新审批。
func (s *Server) compare(c *gin.Context) error {
	var b struct {
		Model   string
		Output  int
		Compact bool
	}
	if err := read(c, &b); err != nil {
		return err
	}
	if !validName.MatchString(b.Model) || b.Output < 1 || b.Output > 10000000 {
		return fail(400, "请检查模型和最大输出 Token")
	}
	ctx := c.Request.Context()
	uid := c.GetInt("uid")
	if err := s.allow(ctx, "comparison:"+strconv.Itoa(uid), 12, 60); err != nil {
		return err
	}
	// 工作区价格与标准组倍率一致。真实请求始终通过 identify 取得密钥倍率和模型权限。
	k := identity{uid: uid, multiplier: 10000, market: true}
	p, err := s.bestOffer(ctx, k, b.Model, "", b.Output, b.Compact)
	if err != nil {
		return err
	}
	amount, err := p.maximumFee(b.Output, k.multiplier)
	if err != nil {
		return err
	}
	c.JSON(200, gin.H{"provider": p.Provider, "price_id": p.ID, "maximum": amount})
	return nil
}

// bestOffer 仅评估当前客户订阅的有效报价。先比最高预留金额，同价按稳定商家编号排序。
// 只查询可能胜出的 RouterAPI 目录。明确不含该型号时继续核对下一家，目录故障时不擅自提价。
// 有前序响应时限定原商家，失去授权后提示新建对话，绝不把历史引用交给其他主体。
func (s *Server) bestOffer(ctx context.Context, k identity, model, previous string, output int, compact bool) (price, error) {
	rows, err := s.db.Query(ctx, `SELECT `+priceCols+` FROM sellable_offers p
 JOIN provider_subscriptions sub ON sub.provider=p.provider AND sub.uid=$1
 WHERE p.model=$2 AND p.provider=ANY($3) AND ($4::text='' OR p.provider=$4)
 AND (NOT $5::boolean OR p.compact)`, k.uid, model, s.providerIDs(), previous, compact)
	if err != nil {
		return price{}, err
	}
	type ranked struct {
		p   price
		fee int64
	}
	offers, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (ranked, error) {
		var p price
		if err := row.Scan(p.fields()...); err != nil {
			return ranked{}, err
		}
		// 预览可能携带旧页面的上限。Compact 始终使用全量输出预留。
		if output > p.OutputLimit || compact && output != p.OutputLimit {
			return ranked{}, fail(409, "模型上限已变化，请刷新后重试")
		}
		fee, err := p.maximumFee(output, k.multiplier)
		return ranked{p, fee}, err
	})
	if err != nil {
		return price{}, err
	}
	slices.SortFunc(offers, func(a, b ranked) int {
		if a.fee < b.fee {
			return -1
		}
		if a.fee > b.fee {
			return 1
		}
		return strings.Compare(a.p.Provider, b.p.Provider)
	})
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	for _, offer := range offers {
		ids, err := s.catalog(ctx, offer.p.Provider)
		if err != nil {
			return price{}, err
		}
		if slices.Contains(ids, model) {
			return offer.p, nil
		}
	}
	if previous != "" {
		return price{}, fail(409, "原商家不可用或已退订，请开启新对话")
	}
	return price{}, fail(404, "已订阅商家中没有可用报价，请检查商家订阅、型号与能力")
}

// checkOffer 在钱包和密钥已锁定后，短暂共享锁定型号、商家、通道和订阅。
// 若退订、下架或改价先提交，使用第二条语句的新快照核验报价版本，失败回滚全部冻结和流水。
// 事务里不调用 RouterAPI。预扣先提交时，本次请求继续使用已购买版本，不影响后续退订。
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
