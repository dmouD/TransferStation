// 在隔离库中构造包含历史版本的八商家目录，核对批量重扫、站内 current 和发信资格。
// 不将特定 PostgreSQL 版本的执行计划或随主机负载变化的毫秒数写成测试断言。
package station

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// TestPriceAlertLiveCatalog 80 个型号各有平台价和 8 家各 25 版商家价。前 50 个型号有
// 唯一更低的当前商家，其他型号同价。停卖一半后，收件箱仍保留历史，摘要只计仍可售的 25 条。
func TestPriceAlertLiveCatalog(t *testing.T) {
	f := newAlertFixture(t)
	ctx := context.Background()
	f.request("ada", enableMail, 200)
	for i := 1; i <= 8; i++ {
		f.providerKeys[fmt.Sprintf("v%d", i)] = fmt.Sprintf("rp-mock-pool-%d", i)
	}
	f.exec(`INSERT INTO providers(id,name,active)
 SELECT 'v'||i,'模拟商家'||i,true FROM generate_series(1,8) i;
 INSERT INTO models SELECT 'batch/'||i,true FROM generate_series(1,80) i;
 INSERT INTO channel_models SELECT 'router',model FROM models WHERE model LIKE 'batch/%';
 INSERT INTO model_prices(model,input,cached,output,buy_input,buy_cached,buy_output,currency,fx,context_limit,output_limit,compact)
 SELECT model,5000000,0,10000000,0,0,0,'CNY',1000000,2000,1000,false FROM models WHERE model LIKE 'batch/%';
 INSERT INTO model_prices(model,provider,input,cached,output,buy_input,buy_cached,buy_output,currency,fx,context_limit,output_limit,compact)
 SELECT 'batch/'||m,'v'||v,CASE WHEN v=1 AND m<=50 AND n=25 THEN 1000000 ELSE 2000000 END,
 0,2000000,0,0,0,'CNY',1000000,2000,1000,false
 FROM generate_series(1,25) n,generate_series(1,80) m,generate_series(1,8) v ORDER BY n,m,v;
 INSERT INTO price_activations(price_id) SELECT id FROM model_prices WHERE provider IS NOT NULL;
 ANALYZE model_prices; ANALYZE price_activations`)
	if err := pgx.BeginFunc(ctx, f.db, func(tx pgx.Tx) error { return f.syncSalesScope(ctx, tx, "", true) }); err != nil {
		t.Fatal(err)
	}
	// 模拟启动时投递程序只完成第一轮，邮件协程先于第二轮唤醒。
	if err := f.fanoutPriceAlerts(ctx); err != nil {
		t.Fatal(err)
	}
	f.check("旧版本不得参与批量恢复，当期仅一批 50 个新低", `(SELECT count(*)=640 FROM price_activations WHERE first_live_at IS NOT NULL)
 AND (SELECT count(*)=50 AND bool_and(reserve=4000 AND previous=6000) FROM price_alert_events)
 AND (SELECT count(*)=8 FROM price_alert_inbox)`)
	// 追加下架版本，不改原报价。历史仍可查，其他商家同型号仍在售也不能把旧提醒标为当前。
	f.exec(`INSERT INTO model_prices(model,provider,input,cached,output,buy_input,buy_cached,buy_output,currency,fx,context_limit,output_limit,compact,offered)
 SELECT model,provider,input,cached,output,buy_input,buy_cached,buy_output,currency,fx,context_limit,output_limit,compact,false
 FROM current_prices WHERE provider='v1' AND model IN (SELECT 'batch/'||n FROM generate_series(1,25)n);
 ANALYZE price_alert_events; ANALYZE price_alert_inbox`)
	items := f.request("ada", "", 200).Items
	current := 0
	for _, item := range items {
		if item.Provider != "v1" || !strings.HasPrefix(item.Model, "batch/") {
			t.Fatal("历史提醒被错误关联到其他报价")
		}
		if item.Current {
			current++
		}
	}
	if len(items) != 50 || current != 25 {
		t.Fatalf("应显示 50 条历史、25 条在售，实际 %d 和 %d", len(items), current)
	}
	sent := 0
	if err := f.sendPriceAlerts(ctx, func(to, body string) error {
		if to != "ada@example.test" || !strings.Contains(body, "25 条") {
			t.Error("摘要应只包含仍在售的版本")
		}
		sent++
		return nil
	}); err != nil || sent != 1 {
		t.Fatalf("摘要数量 %d，错误 %v", sent, err)
	}
	f.check("仅实际可售版本消耗次数，失效版本停止排队", `(SELECT count(*)=50 AND sum(attempts)=25
 AND bool_and(next_attempt IS NULL) FROM price_alert_inbox)`)
	// 后台再处理剩余事件不能重排已经并入摘要的邮件。
	for range 6 {
		drainAlerts(t, f.Server)
	}
	f.exec("UPDATE price_alert_settings SET mail_after=now()")
	if err := f.sendPriceAlerts(ctx, func(string, string) error { t.Fatal("已合并的摘要被再次投递"); return nil }); err != nil {
		t.Fatal(err)
	}
	f.check("投递完成且已消费的摘要不会再次排队", `NOT EXISTS(SELECT FROM price_alert_events WHERE audience_rev IS NOT NULL)
 AND NOT EXISTS(SELECT FROM price_alert_inbox WHERE next_attempt IS NOT NULL)`)
}
