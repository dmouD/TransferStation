// 对外模型目录先限定客户可用的公开型号，再与独立线路的真实目录求交集。
// 只对有候选的上游发 GET，限制每次请求的并发和总预算。后台可单独核对已授权商家。
package station

import (
	"context"
	"slices"
	"sync"
	"time"
)

// catalogTarget 把一条线路关联到有资格查询的型号。空的 models 仅用于管理员查看线路目录。
type catalogTarget struct {
	route  upstreamRoute
	models []string
}

type catalogResult struct {
	provider string
	ids      []string
	failed   bool
}

// collectCatalogs 在 6 秒内最多并发 4 个 GET，超时不重启整轮。同一池有成功目录时合并其可用型号。
// 未授权跨商家降级的密钥遇到整个商家目录故障仍按原语义报错，不能把故障误报为有效的空目录。
func (s *Server) collectCatalogs(ctx context.Context, pools routePools, scope map[string][]string, allowFallback bool) ([]string, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	var targets []catalogTarget
	// 主动停用的备线不应让仍然健康的目录永久显示“部分结果”。整个池均停用则视为不可用。
	disabled := map[string]bool{}
	failed := map[string]bool{}
	valid := map[string]bool{}
	for provider, models := range scope {
		for _, r := range pools.groups[provider] {
			var allowed []string
			for _, model := range models {
				if r.supports(model, false) {
					allowed = append(allowed, model)
				}
			}
			if models != nil && len(allowed) == 0 {
				continue
			}
			if !r.Active {
				disabled[provider] = true
				continue
			}
			if pools.cooling(r) {
				failed[provider] = true
				continue
			}
			targets = append(targets, catalogTarget{r, allowed})
		}
	}
	jobs := make(chan catalogTarget, len(targets))
	results := make(chan catalogResult, len(targets))
	for _, target := range targets {
		jobs <- target
	}
	close(jobs)
	var group sync.WaitGroup
	for range min(4, len(targets)) {
		group.Go(func() {
			for job := range jobs {
				r := job.route
				result := catalogResult{provider: r.Provider}
				if ctx.Err() != nil {
					result.failed = true
					results <- result
					continue
				}
				ids, err := s.probeCandidate(ctx, r, len(targets) > 1 && r.ID != "", nil)
				result.failed = err != nil
				if err == nil {
					if job.models == nil {
						result.ids = ids
					} else {
						set := make(map[string]bool, len(ids))
						for _, id := range ids {
							set[id] = true
						}
						for _, model := range job.models {
							if set[r.target(model)] {
								result.ids = append(result.ids, model)
							}
						}
					}
				}
				results <- result
			}
		})
	}
	group.Wait()
	close(results)
	seen := map[string]bool{}
	ids := []string{}
	for res := range results {
		if res.failed {
			failed[res.provider] = true
			continue
		}
		valid[res.provider] = true
		for _, id := range res.ids {
			if !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
	}
	for provider := range disabled {
		if !valid[provider] {
			failed[provider] = true
		}
	}
	for provider := range failed {
		if !valid[provider] && (!allowFallback || len(valid) == 0) {
			return nil, false, routeUnavailable("error")
		}
	}
	slices.Sort(ids)
	return ids, len(failed) > 0, nil
}

// poolCatalog 是旧管理界面的按池核对，原始上游 ID 仅管理员可见。新页面单独核对每条线路。
func (s *Server) poolCatalog(ctx context.Context, provider string) ([]string, error) {
	pools, err := s.loadPools(ctx)
	if err != nil {
		return nil, err
	}
	id := poolName(provider)
	if len(pools.groups[id]) == 0 || provider == standardPool {
		return nil, fail(409, "该上游池尚未配置")
	}
	ids, _, err := s.collectCatalogs(ctx, pools, map[string][]string{id: nil}, true)
	return ids, err
}

// catalogModel 仅包含本站公开型号的信息。时间取平台第一次上架的 Unix 秒数。
type catalogModel struct {
	ID      string `json:"id"`
	Object  string `json:"object"`
	Owner   string `json:"owned_by"`
	Created int64  `json:"created"`
}

// authorizedModels 只把该密钥允许、当前在售且符合商家/单价限制的公开 ID 交给目录求交。
// 目录不知道客户本次输出上限，按允许的最小 1 个输出 Token 排除肯定超限的报价，调用时按真实上限重算。
// 返回的布尔值仅标识有候选目录无法核对，客户看不到具体故障线路或供应商凭据。
func (s *Server) authorizedModels(ctx context.Context, k identity) ([]catalogModel, bool, error) {
	pools, err := s.loadPools(ctx)
	if err != nil {
		return nil, false, err
	}
	// 目录时间是本站首次上架时间，不暴露供应商的模型发现时间或最近一次进价变动。
	const fields = `SELECT p.model,(SELECT min(made.created) FROM model_prices made WHERE made.model=p.model AND made.provider IS NULL),` + priceCols
	query := fields + ` FROM current_prices p
 JOIN models m ON m.model=p.model AND m.active
 JOIN channel_models cm ON cm.model=m.model AND cm.channel='router'
 JOIN channels ch ON ch.id=cm.channel AND ch.active
 JOIN api_keys k ON k.uid=$1 AND k.id=$2 AND k.active AND NOT k.deleted AND NOT k.market AND k.routing_revision=$3
 WHERE p.provider IS NULL AND (cardinality(k.allowed_models)=0 OR p.model=ANY(k.allowed_models))`
	if k.market {
		query = fields + ` FROM sellable_offers p
 JOIN provider_subscriptions sub ON sub.provider=p.provider AND sub.uid=$1
 JOIN api_keys k ON k.uid=$1 AND k.id=$2 AND k.active AND NOT k.deleted AND k.market AND k.routing_revision=$3
 WHERE cardinality(k.allowed_models)=0 OR p.model=ANY(k.allowed_models)`
	}
	rows, err := s.db.Query(ctx, query, k.uid, k.key, k.revision)
	if err != nil {
		return nil, false, err
	}
	scope := map[string][]string{}
	created := map[string]time.Time{}
	for rows.Next() {
		var model string
		var added time.Time
		var p price
		if err := rows.Scan(append([]any{&model, &added}, p.fields()...)...); err != nil {
			rows.Close()
			return nil, false, err
		}
		id := poolName(p.Provider)
		if len(pools.groups[id]) == 0 {
			continue
		}
		if k.market {
			fee, e := p.maximumFee(1, k.multiplier)
			if e != nil {
				rows.Close()
				return nil, false, e
			}
			if !k.policy.rule(model).permits(p, k.multiplier) || !k.policy.allowAmount(fee) {
				continue
			}
		}
		scope[id] = append(scope[id], model)
		created[model] = added
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	ids, partial, err := s.collectCatalogs(ctx, pools, scope, k.market && k.policy.Fallback)
	if err != nil {
		return nil, false, err
	}
	data := make([]catalogModel, 0, len(ids))
	for _, id := range ids {
		data = append(data, catalogModel{ID: id, Object: "model", Owner: "station", Created: created[id].Unix()})
	}
	return data, partial, nil
}
