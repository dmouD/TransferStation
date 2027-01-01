// 运营在停卖期间录入的版本，只有恢复时仍为当前版本且确实可售才能参与比较。
// 通过实际管理接口变更通道、商家、线路和平台规格，模拟恢复和重复恢复，禁止访问真实上游。
package station

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
)

// TestPriceRestoreChannel 暂停前预留 5000 微元，维护期间只录入过的 2000 微元不能阻止
// 恢复时 3500 微元的新低。恢复时再确定订阅人，多实例同时恢复最多通知一次，清理过期事件也不重发。
func TestPriceRestoreChannel(t *testing.T) {
	f := newAlertFixture(t)
	admin := func(path, body string) {
		t.Helper()
		if w := call(f.h, "/api/admin/"+path, "op", body); w.Code != 200 {
			t.Fatalf("%s 操作失败 %d", path, w.Code)
		}
	}
	offer := func(input int) {
		t.Helper()
		admin("offer", fmt.Sprintf(`{"provider":"north","model":"lab/demo","active":true,"input":%d,"output":1000000,"currency":"CNY","fx":1000000}`, input))
	}
	offer(2000000)
	drainAlerts(t, f.Server)
	admin("channel", `{"active":false}`)
	offer(500000)
	offer(1250000)
	f.request("ada", enableMail, 200)
	f.check("暂停内两个版本都不能算作首售", `(SELECT count(*)=1 FROM price_alert_events)
 AND (SELECT count(*)=2 FROM price_activations WHERE first_live_at IS NULL)`)
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			if w := call(f.h, "/api/admin/channel", "op", `{"active":true}`); w.Code != 200 {
				t.Errorf("并发恢复通道失败 %d", w.Code)
			}
		})
	}
	wg.Wait()
	got := f.request("ada", "", 200)
	if len(got.Items) != 1 || got.Items[0].Reserve != 3500 || got.Items[0].Previous != 5000 || !got.Items[0].Current {
		t.Fatalf("未用上次实际可售的报价比较 %+v", got.Items)
	}
	drainAlerts(t, f.Server)
	f.check("只处理最后一个可售版本", `(SELECT count(*)=2 FROM price_alert_events)
 AND (SELECT count(*)=1 AND bool_and(price_id=4 AND mail_revision=1) FROM price_alert_inbox)
 AND (SELECT first_live_at IS NULL FROM price_activations WHERE price_id=3)`)
	f.exec("UPDATE price_alert_events SET created=now()-interval '31 days'")
	if err := f.sendPriceAlerts(context.Background(), func(string, string) error { t.Fatal("过期事件不应发信"); return nil }); err != nil {
		t.Fatal(err)
	}
	admin("channel", `{"active":false}`)
	admin("channel", `{"active":true}`)
	offer(1250000)
	f.check("事件清理、通道切换和同价新版本都不应重复提醒", "NOT EXISTS(SELECT FROM price_alert_events)")
}

// TestPriceRestoreSources 覆盖通道以外的可售范围恢复。将授权暂时移出本地允许源来模拟服务重启，
// 旧报价和新报价跨越停用窗口，每条路径都必须根据同一型号实际生效记录比较。
func TestPriceRestoreSources(t *testing.T) {
	for _, source := range []string{"provider", "route", "model", "configuration"} {
		t.Run(source, func(t *testing.T) {
			d := newDispatchFixture(t, func(http.ResponseWriter, *http.Request) { t.Error("恢复报价不应探测上游") })
			d.route("lab", "north", d.s.router, "fixture-north-agency", 0, 0, true)
			provider := func(active bool) {
				d.must("/api/admin/provider", listingAdmin, fmt.Sprintf(`{"provider":"north","name":"北辰","active":%t}`, active), 200)
			}
			provider(true)
			initialOrigins := d.s.routes.origins
			change := func(active bool) {
				t.Helper()
				switch source {
				case "provider":
					provider(active)
				case "route":
					rev := 1
					if active {
						rev = 2
					}
					d.route("lab", "north", d.s.router, "", 0, rev, active)
				case "model":
					d.must("/api/admin/price", listingAdmin, fmt.Sprintf(`{"model":"demo","input":1000000,"output":2000000,"currency":"CNY","fx":1000000,"contextlimit":2000,"outputlimit":100,"compact":true,"active":%t}`, active), 200)
				case "configuration":
					d.s.routes.origins = nil
					if active {
						d.s.routes.origins = initialOrigins
					}
					ctx := context.Background()
					if err := pgx.BeginFunc(ctx, d.s.db, func(tx pgx.Tx) error { return d.s.syncSalesScope(ctx, tx, "", true) }); err != nil {
						t.Fatal(err)
					}
				}
			}
			offer := func(input int) {
				d.must("/api/admin/offer", listingAdmin, fmt.Sprintf(`{"provider":"north","model":"demo","active":true,"input":%d,"output":1000000,"currency":"CNY","fx":1000000}`, input), 200)
			}
			offer(700000)
			change(false)
			offer(500000)
			d.check("(SELECT count(*)=1 FROM price_alert_events) AND NOT EXISTS(SELECT FROM price_alert_events WHERE reserve=1100)")
			change(true)
			d.check(`(SELECT count(*)=2 FROM price_alert_events) AND EXISTS(SELECT FROM price_alert_events WHERE reserve=1100 AND previous=1500)`)
		})
	}
}

// TestPriceRestoreCompetition 恢复的一批报价按同一销售快照比较。两家同时恢复且最低价相同，
// 或一家连续上架但比自己上次实际售价更贵，都不满足严格新低。
func TestPriceRestoreCompetition(t *testing.T) {
	f := newAlertFixture(t)
	f.newPrice("north", 1000000, 1000000, true, false)
	change := func(active bool) {
		if r := call(f.h, "/api/admin/channel", "op", fmt.Sprintf(`{"active":%t}`, active)); r.Code != 200 {
			t.Fatalf("切换通道失败 %d", r.Code)
		}
	}
	change(false)
	f.publishOnly("north", 900000, 900000, true, false)
	f.publishOnly("south", 900000, 900000, true, false)
	change(true)
	f.check("平价不通知但均成为可售基准", `(SELECT count(*)=1 FROM price_alert_events)
 AND (SELECT count(*)=3 FROM price_activations WHERE first_live_at IS NOT NULL)`)
	change(false)
	f.publishOnly("south", 800000, 800000, true, false)
	f.publishOnly("south", 1500000, 1500000, true, false)
	f.publishOnly("north", 1000000, 1000000, true, false)
	change(true)
	f.check("比其他商家便宜但比自己的上次可售版本贵，不应发提醒", "(SELECT count(*)=1 FROM price_alert_events)")
}
