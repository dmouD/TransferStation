// 独立模型广场用一个只读快照列出平台与在售商家的零售报价。只看本地配置与冷却期，
// 不查询私人订阅、解密独立凭据或请求上游。实际可购性在调用时按客户权限和实时目录复核。
package station

import (
	"maps"
	"slices"

	"github.com/gin-gonic/gin"
)

// showcase 在同一个 SQL 语句内读取平台价、商家价和线路摘要，防止跨版本拼接价格。
// 任一独立线路（包括停用）都会接管该池，未接管的旧池才可以使用环境授权。
// 三个入口都能转换基本文本和本地工具。Compact 另需原生 Responses 线路和报价均已开放。
func (s *Server) showcase(c *gin.Context, settings map[string]any) error {
	legacy := slices.Sorted(maps.Keys(s.providerKeys))
	if s.key != "" {
		legacy = append(legacy, standardPool)
	}
	rows, err := s.rows(c, `WITH pools AS MATERIALIZED (
 SELECT u.provider,u.models,u.compact,
 u.active AND u.origin=ANY($2::text[]) AND (h.cooldown_until IS NULL OR h.cooldown_until<=now()) AS ready
 FROM upstream_routes u LEFT JOIN route_health h ON h.route_id=u.id AND h.generation=u.generation
 UNION ALL
 SELECT id,ARRAY[]::text[],true,true FROM unnest($1::text[]) AS old(id)
 WHERE NOT EXISTS (SELECT FROM upstream_routes r WHERE r.provider=old.id)
), offers AS (
 SELECT p.model,'station' AS provider,'' AS name,p.input,p.cached,p.output,p.context_limit,p.output_limit,p.compact
 FROM current_prices p JOIN models m USING(model) JOIN channel_models cm ON cm.model=p.model AND cm.channel='router'
 JOIN channels ch ON ch.id=cm.channel WHERE p.provider IS NULL AND m.active AND ch.active
 UNION ALL
 SELECT p.model,p.provider,v.name,p.input,p.cached,p.output,p.context_limit,p.output_limit,p.compact
 FROM sellable_offers p JOIN providers v ON v.id=p.provider
)
SELECT o.model,o.provider,o.name,o.input,o.cached,o.output,o.context_limit,o.output_limit,
 coalesce(bool_or(p.ready),false) AS available, o.compact AND coalesce(bool_or(p.ready AND p.compact),false) AS compact
 FROM offers o LEFT JOIN pools p ON p.provider=o.provider AND (cardinality(p.models)=0 OR o.model=ANY(p.models))
 WHERE o.provider='station' OR EXISTS(SELECT FROM pools configured WHERE configured.provider=o.provider)
 GROUP BY o.model,o.provider,o.name,o.input,o.cached,o.output,o.context_limit,o.output_limit,o.compact
 ORDER BY o.model,o.provider`, legacy, s.routes.origins)
	if err != nil {
		return err
	}
	prices, offers := []map[string]any{}, []map[string]any{}
	for _, row := range rows {
		row["protocols"] = []string{}
		if row["available"] == true {
			row["protocols"] = []string{"responses", "messages", "chat"}
		}
		if row["provider"] == standardPool {
			delete(row, "provider")
			delete(row, "name")
			prices = append(prices, row)
		} else {
			offers = append(offers, row)
		}
	}
	c.JSON(200, gin.H{"settings": settings, "prices": prices, "offers": offers})
	return nil
}
