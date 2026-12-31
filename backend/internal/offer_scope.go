// 商家、运营与低价提醒共用本地授权条件，确保线路暂停或被移出范围后不会显示仍在售。
// 授权查询不访问上游。实际调用还要受限于密钥策略、线路健康、目录和本次请求的能力。
package station

import (
	"context"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"
)

// localOffers 限定激活的商家、型号、渠道、相同规格与已配置的授权。独立线路须启用、来源
// 受允许且覆盖型号。停用所有直连也不能回退到环境授权。暂时冷却不改变已上架的价格基线。
// 所有查询的前两个参数都只包含编号和允许源，无须解密商家凭据。
const localOffers = `WITH pools AS MATERIALIZED (
 SELECT provider,models,compact FROM upstream_routes WHERE active AND origin=ANY($2::text[])
 UNION ALL SELECT id,ARRAY[]::text[],true FROM unnest($1::text[]) AS old(id)
 WHERE NOT EXISTS (SELECT FROM upstream_routes r WHERE r.provider=old.id)
), live AS NOT MATERIALIZED (
 SELECT p.id,p.provider,p.model,p.input,p.output,p.context_limit,p.output_limit,scope.compact AS compact_open
 FROM sellable_offers p
 JOIN LATERAL (
  SELECT bool_or(r.compact) AS compact FROM pools r
  WHERE r.provider=p.provider AND (cardinality(r.models)=0 OR p.model=ANY(r.models))
 ) scope ON scope.compact IS NOT NULL
) `

// legacyOfferProviders 返回允许进入比较范围的旧商家编号。独立线路在同一数据库快照中核对。
func (s *Server) legacyOfferProviders() []string {
	return slices.Sorted(maps.Keys(s.providerKeys))
}

// offerState 对现价 p、平台价 b 和有效授权 s 区分销售状态与再次提交时是否需要重新上架。
// 暂无任何可用线路时先提示暂停，不预判线路恢复后的能力。
const offerState = `s.id IS NOT NULL AS available,
 p.offered AND (p.context_limit<>b.context_limit OR p.output_limit<>b.output_limit OR
 (p.compact AND (NOT b.compact OR NOT coalesce(s.compact_open,true)))) AS relist_required`

// invalidateRouteProposals 持有配置写锁时依据变更后的整个商家池复核在途申请。备用线路
// 仍覆盖该型号和能力时保留排期。最后一条授权移除或 Compact 条件变化则必须重新预览，
// 避免停用期间的待审价格在恢复后静默生效。临时健康冷却不改变申请所依据的配置。
func (s *Server) invalidateRouteProposals(ctx context.Context, tx pgx.Tx, actor int, provider string) error {
	if provider == standardPool {
		return nil
	}
	_, err := tx.Exec(ctx, `UPDATE merchant_proposals p SET status='stale',closed_by=$4,reason='型号授权或 Compact 能力已变化，请重新预览'
 FROM merchant_applications a, (`+listingCatalog+`) spec
 WHERE a.provider=$1 AND a.id=p.application_id AND p.status IN ('pending','scheduled') AND p.model=spec.model
 AND (NOT spec.available OR spec.compact<>p.base_compact)`, provider, s.routes.origins, s.providerKeys[provider] != "", actor)
	return err
}
