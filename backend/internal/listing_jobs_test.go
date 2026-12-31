// 定时发布的翻页回归使用临时 PostgreSQL 模式。模拟整页写入失败，验证下一页仍能生效，
// 且回到队首后能恢复失败的报价，不会为已发布的提案重复写入版本。
package station

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// TestListingScanPastFailedPage 在同一授权池构造 101 个型号。编号 101 最早到期，
// 其余 100 条同时到期，故首批为 101、1 至 99，下一轮必须能读取同一时刻的第 100 号。
func TestListingScanPastFailedPage(t *testing.T) {
	d := listingFixture(t)
	ctx := context.Background()
	// 通过原有管理接口取消模拟线路的型号限制。只变更临时配置，任务不访问上游。
	d.must("/api/admin/routes", listingAdmin, fmt.Sprintf(`{"id":"north-lab","provider":"north","origin":%q,
 "priority":0,"weight":1,"active":true,"compact":true,"revision":1,"models":[],"model_map":{}}`, d.s.router), 200)
	// 批量造出有真实版本依赖的三小时涨价排期。数据库约束只阻断首批发布，
	// 若按编号单独排序，能成功的 queue-100 将在错误的批次提前发布。
	d.exec(`INSERT INTO models SELECT 'queue-'||lpad(i::text,3,'0'),true FROM generate_series(1,101) i;
 INSERT INTO channel_models SELECT 'router',model FROM models WHERE model LIKE 'queue-%';
 INSERT INTO model_prices(model,provider,input,cached,output,buy_input,buy_cached,buy_output,currency,fx,context_limit,output_limit,compact)
 SELECT model,provider,700000,0,1200000,100000,0,200000,'CNY',1000000,2000,100,true
 FROM models CROSS JOIN (VALUES (NULL::text),('north')) v(provider) WHERE model LIKE 'queue-%';
 INSERT INTO merchant_proposals(application_id,model,base_id,base_compact,current_id,kind,input,cached,output,
 requires_review,delay_hours,status,created,effective_at)
 SELECT 1,b.model,b.id,true,o.id,'increase',725000,0,1200000,false,3,'scheduled',now()-interval '5 hours',
 now()-CASE WHEN b.model='queue-101' THEN interval '2 hours' ELSE interval '1 hour' END
 FROM current_prices b JOIN current_prices o USING(model)
 WHERE b.provider IS NULL AND o.provider='north' ORDER BY b.model;
 ALTER TABLE merchant_proposals ADD CONSTRAINT fail_first_page CHECK(status<>'published' OR model='queue-100')`)

	var cursor listingCursor
	err := d.s.applyDueListingPage(ctx, &cursor)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.ConstraintName != "fail_first_page" || cursor.ID != 99 {
		t.Fatalf("首批失败后应继续从第 99 号之后扫描，实际游标 %+v，错误 %v", cursor, err)
	}
	d.check(`(SELECT count(*)=101 FROM merchant_proposals WHERE status='scheduled' AND price_id IS NULL)
 AND NOT EXISTS(SELECT FROM model_prices WHERE input=725000)`)
	if err = d.s.applyDueListingPage(ctx, &cursor); err != nil {
		t.Fatalf("首批仍在失败时未能发布队尾报价 %v", err)
	}
	d.check(`(SELECT count(*)=100 FROM merchant_proposals WHERE status='scheduled')
 AND (SELECT status='published' FROM merchant_proposals WHERE model='queue-100')
 AND (SELECT count(*)=1 FROM model_prices WHERE input=725000)`)

	// 最后一页未满，下一轮从头补发。再扫一次恰好满页的边界，不应重复写版本或审计。
	d.exec("ALTER TABLE merchant_proposals DROP CONSTRAINT fail_first_page")
	for range 2 {
		if err = d.s.applyDueListingPage(ctx, &cursor); err != nil {
			t.Fatalf("解除发布故障后恢复排期失败 %v", err)
		}
	}
	d.check(`(SELECT count(*)=101 FROM merchant_proposals WHERE status='published')
 AND (SELECT count(*)=101 FROM model_prices WHERE input=725000)
 AND (SELECT count(*)=101 FROM audit_logs WHERE action='listing_publish')`)
}
