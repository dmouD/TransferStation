// 报价意图与实际可售分离。普通发布、通道恢复、线路与平台规格变更共用同一份本地销售范围，
// 只有第一次进入该范围的版本参与低价判断。瞬时健康变化、真实请求和通知过期不重置该标记。
package station

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// syncSalesScope 在启动加载完部署允许源、运营修改商家或全局通道后调用。配置事务先取得相应行锁，
// 再与发布方的共享配置锁互斥。暂停虽无须扫描，也必须等待其他恢复事务先提交或回滚，
// 防止通道先关闭，较早开始的线路恢复却把根本不曾可售的价格标为已售。
func (s *Server) syncSalesScope(ctx context.Context, tx pgx.Tx, provider string, enabled bool) error {
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(710824)"); err != nil {
		return err
	}
	if !enabled {
		return nil
	}
	return s.restoreOffers(ctx, tx, provider, "")
}

// restoreOffers 也用于已持有配置锁的线路变更，或型号写锁及配置共享锁下的标准价变更。
// NULL 首售时间只属于新系统发布的待售版本，旧版本补基线时不能覆盖这个状态。
func (s *Server) restoreOffers(ctx context.Context, tx pgx.Tx, provider, model string) error {
	if _, err := tx.Exec(ctx, localOffers+`INSERT INTO price_activations(price_id,first_live_at)
 SELECT id,statement_timestamp() FROM live
 WHERE ($3::text='' OR provider=$3) AND ($4::text='' OR model=$4)
 ON CONFLICT DO NOTHING`, s.legacyOfferProviders(), s.routes.origins, provider, model); err != nil {
		return err
	}
	return s.activateOffers(ctx, tx, provider, model, 0)
}

// activateOffers 同一型号按行锁串行，跨型号恢复时一次取齐全部新版本，避免逐个扫描完整目录。
// 比较其他商家当下在售报价、平台价及本商家上次实际可售的同规格版本。只要进入销售范围，
// 即使没刷新最低价也要写入首售标记，下次恢复不得重算。标记、低价事件与本次变更一起回滚。
func (s *Server) activateOffers(ctx context.Context, tx pgx.Tx, provider, model string, version int) error {
	// 单型号发布必须保留等值条件，避免预编译通用计划把整张历史报价表读进型号写锁。
	// 配置范围恢复才允许扫描所有型号。所有外部值仍然通过参数传入。
	scope := ""
	args := []any{s.legacyOfferProviders(), s.routes.origins, provider, version}
	if model != "" {
		scope = " WHERE model=$5"
		args = append(args, model)
	}
	rows, err := tx.Query(ctx, localOffers+`, candidates AS MATERIALIZED (
 SELECT * FROM live`+scope+`
), arrivals AS (
 UPDATE price_activations h SET first_live_at=statement_timestamp()
 FROM candidates n WHERE h.price_id=n.id AND h.first_live_at IS NULL
 AND ($3::text='' OR n.provider=$3) AND ($4::int=0 OR n.id=$4)
 RETURNING n.id,n.provider,n.model,n.context_limit,n.output_limit
)
 SELECT n.id,b.id,b.input,b.output,b.context_limit,b.output_limit
 FROM arrivals n JOIN current_prices b ON b.model=n.model AND b.provider IS NULL
 UNION ALL
 SELECT n.id,p.id,p.input,p.output,p.context_limit,p.output_limit
 FROM arrivals n JOIN candidates p ON p.model=n.model
 UNION ALL
 SELECT n.id,o.id,o.input,o.output,o.context_limit,o.output_limit
 FROM arrivals n CROSS JOIN LATERAL (
  SELECT p.id,p.input,p.output,p.context_limit,p.output_limit
  FROM model_prices p JOIN price_activations h ON h.price_id=p.id AND h.first_live_at IS NOT NULL
  WHERE p.provider=n.provider AND p.model=n.model AND p.id<n.id
  AND p.context_limit=n.context_limit AND p.output_limit=n.output_limit
  ORDER BY p.id DESC LIMIT 1
 ) o`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	// 使用与预扣相同的人民币微元上界，先合计后向上取整。候选中含新版本自己，比较时单独保存。
	type comparison struct{ reserve, previous int64 }
	amounts := make(map[int]comparison)
	for rows.Next() {
		var id int
		var p price
		if err = rows.Scan(&id, &p.ID, &p.Input, &p.Output, &p.ContextLimit, &p.OutputLimit); err != nil {
			return err
		}
		fee, err := p.maximumFee(p.OutputLimit, 10000)
		if err != nil {
			return err
		}
		a := amounts[id]
		if p.ID == id {
			a.reserve = fee
		} else if a.previous == 0 || fee < a.previous {
			a.previous = fee
		}
		amounts[id] = a
	}
	if err = rows.Err(); err != nil {
		return err
	}
	var ids []int
	var reserves, previous []int64
	for id, a := range amounts {
		if a.reserve > 0 && a.reserve < a.previous {
			ids = append(ids, id)
			reserves = append(reserves, a.reserve)
			previous = append(previous, a.previous)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	// 共享锁与开关/封禁的资格变更串行，其他型号可并发发布。事务内只写一条事件和收件资格代次，
	// 不访问收件箱。即使后台延迟处理，晚订阅的用户也不会收到此次通知。
	_, err = tx.Exec(ctx, `WITH audience AS (SELECT revision FROM price_alert_clock FOR SHARE)
 INSERT INTO price_alert_events(price_id,name,reserve,previous,audience_rev)
 SELECT n.id,v.name,n.reserve,n.previous,a.revision
 FROM unnest($1::int[],$2::bigint[],$3::bigint[]) n(id,reserve,previous)
 JOIN model_prices p ON p.id=n.id JOIN providers v ON v.id=p.provider CROSS JOIN audience a
 ON CONFLICT DO NOTHING`, ids, reserves, previous)
	return err
}
