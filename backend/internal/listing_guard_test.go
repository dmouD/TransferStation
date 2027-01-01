// 用旧运营表单、权限变更、并发和故障注入验证自助报价的写入边界。
// 在独立数据库中保留真实的锁、约束和审计，任何失败都不能让新价格先于审批或通知落库。
package station

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const (
	managedOffer = `{"provider":"north","model":"demo","application_id":1,"id":2,"input":700000,"cached":0,"output":1200000,"buyinput":111111,"buycached":0,"buyoutput":333333,"currency":"CNY","fx":1000000,"compact":true,"active":true}`
	newSpec      = `{"model":"demo","input":1000000,"cached":250000,"output":2000000,"currency":"CNY","fx":1000000,"contextlimit":3000,"outputlimit":100,"compact":true,"active":true}`
)

// TestManagedOfferGuard 验证旧入口不能代替商家首次发布、改零售价、覆盖过期版本或重新上架。
// 成本变更产生新版本，已排期的变价无法沿用新的采购条件。
func TestManagedOfferGuard(t *testing.T) {
	d := listingFixture(t)
	const path = "/api/admin/offer"
	d.must(path, listingAdmin, managedOffer, 409)
	listingResponse(d, listingSubmit, firstListing, "pending")
	listingResponse(d, listingReview, initialApproval, "published")
	d.must(path, listingAdmin, strings.Replace(managedOffer, "700000", "700001", 1), 409)
	d.must(path, listingAdmin, strings.Replace(managedOffer, `"id":2,`, "", 1), 409)
	listingResponse(d, listingSubmit, listingChange(2, 730000, 0, 1200000), "scheduled")
	d.must(path, listingAdmin, managedOffer, 200)
	d.must(path, listingAdmin, managedOffer, 409)
	d.check(`(SELECT id=3 AND input=700000 AND buy_input=111111 AND currency='CNY' FROM current_prices WHERE provider='north')
 AND (SELECT status='stale' AND closed_by=801 FROM merchant_proposals WHERE id=2)
 AND (SELECT count(*)=1 FROM price_alert_events)`)
	// 新平台版本不应由采购表单隐式确认。切换后需商家重新提报完整的零售价。
	listingResponse(d, listingSubmit, listingChange(3, 700000, 1, 1200000), "pending")
	d.must("/api/admin/price", listingAdmin, newSpec, 200)
	d.check(`(SELECT status='stale' FROM merchant_proposals WHERE id=3) AND NOT EXISTS(SELECT FROM sellable_offers)`)
	current := strings.Replace(managedOffer, `"id":2`, `"id":3`, 1)
	d.must(path, listingAdmin, current, 409)
	revised := strings.Replace(listingChange(3, 700000, 0, 1200000), `"base_id":1`, `"base_id":4`, 1)
	if got := listingResponse(d, listingPreview, revised, "preview"); got["kind"] != "relist" || got["requires_review"] != true {
		t.Fatal("平台规格变更后应要求重新上架")
	}
	d.must(path, listingAdmin, strings.Replace(current, `"active":true`, `"active":false`, 1), 200)
	d.must(path, listingAdmin, strings.Replace(current, `"id":3`, `"id":5`, 1), 409)
	d.check(`NOT EXISTS(SELECT FROM sellable_offers) AND (SELECT NOT offered AND id=5 FROM current_prices WHERE provider='north')`)
}

// TestListingInvalidation 取消经营授权、暂停销售与线路停用不会让原排期绕过当前条件。
// 提案失效不覆盖已上架的不可变版本，也不能在重新启用后自动复活。
func TestListingInvalidation(t *testing.T) {
	for _, scenario := range []string{"provider", "user", "route", "revoked"} {
		t.Run(scenario, func(t *testing.T) {
			d := listingFixture(t)
			listingResponse(d, listingSubmit, firstListing, "pending")
			listingResponse(d, listingReview, initialApproval, "published")
			listingResponse(d, listingSubmit, listingChange(2, 725000, 0, 1200000), "scheduled")
			matureListing(d, 2)
			want := "stale"
			switch scenario {
			case "provider":
				for _, active := range []string{"false", "true"} {
					d.must("/api/admin/provider", listingAdmin, `{"name":"北辰","provider":"north","active":`+active+`}`, 200)
				}
			case "user":
				for _, banned := range []string{"true", "false"} {
					d.must("/api/admin/user", listingAdmin, `{"id":802,"rpm":30,"concurrency":2,"banned":`+banned+`}`, 200)
				}
			case "route":
				d.route("north-lab", "north", d.s.router, "", 0, 1, false)
				d.route("north-lab", "north", d.s.router, "", 0, 2, true)
			case "revoked":
				d.must("/api/admin/merchant/revoke", listingAdmin, `{"id":1,"reason":"委托到期"}`, 200)
				want = "cancelled"
			}
			if err := d.s.applyDueListings(context.Background()); err != nil {
				t.Fatal(err)
			}
			d.check(`(SELECT status=$1 AND price_id IS NULL AND length(reason)>0 FROM merchant_proposals WHERE id=2)
 AND (SELECT count(*)=1 FROM model_prices WHERE provider='north')
 AND (SELECT count(*)=1 FROM audit_logs WHERE action='listing_publish')`, want)
		})
	}
}

// TestListingJobRecovery 在发布的最后一步故意拒绝审计。失败时版本、通知和生效状态必须一起回滚，
// 解除故障后重新启动任务，应立即通过数据库排期恢复，不用等到下一轮定时器。
func TestListingJobRecovery(t *testing.T) {
	d := listingFixture(t)
	d.must("/api/price-alerts", listingBuyer, `{"enabled":true,"email":true,"revision":0}`, 200)
	listingResponse(d, listingSubmit, firstListing, "pending")
	listingResponse(d, listingReview, initialApproval, "published")
	drainAlerts(t, d.s)
	// 输入小幅上涨、输出下降，整笔预留同步下降，以验证失败回滚不会生成新的投递事件。
	listingResponse(d, listingSubmit, listingChange(2, 701000, 0, 900000), "scheduled")
	matureListing(d, 2)
	d.exec(`ALTER TABLE audit_logs ADD CONSTRAINT fail_publication CHECK (action<>'listing_publish') NOT VALID`)
	if err := d.s.applyDueListings(context.Background()); err == nil {
		t.Fatal("注入的审计故障没有使发布失败")
	}
	d.check(`(SELECT status='scheduled' AND price_id IS NULL FROM merchant_proposals WHERE id=2)
 AND (SELECT count(*)=1 FROM model_prices WHERE provider='north')
 AND (SELECT count(*)=1 FROM price_alert_events) AND (SELECT count(*)=1 FROM price_alert_inbox)`)
	d.exec("ALTER TABLE audit_logs DROP CONSTRAINT fail_publication")
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	var jobs sync.WaitGroup
	jobs.Go(func() { d.s.runListings(ctx) })
	defer func() { cancel(); jobs.Wait() }()
	for {
		var published bool
		if err := d.s.db.QueryRow(ctx, `SELECT status='published' FROM merchant_proposals WHERE id=2`).Scan(&published); err != nil {
			t.Fatalf("未在启动首轮补发到期报价 %v", err)
		}
		if published {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	drainAlerts(t, d.s)
	d.check(`(SELECT count(*)=2 FROM price_alert_events)
 AND (SELECT count(*)=2 FROM price_alert_inbox WHERE uid=803 AND next_attempt IS NOT NULL)
 AND (SELECT count(*)=2 FROM audit_logs WHERE action='listing_publish')
 AND (SELECT count(*)=2 FROM model_prices WHERE provider='north')`)
}

// TestManagedOfferHandover 撤销前打开的采购表单不能在撤销后改写代运营报价。
// 即使同一账号重新接管，先前代次的表单也必须重新核对。
func TestManagedOfferHandover(t *testing.T) {
	d := listingFixture(t)
	listingResponse(d, listingSubmit, firstListing, "pending")
	listingResponse(d, listingReview, initialApproval, "published")
	d.must("/api/admin/merchant/revoke", listingAdmin, `{"id":1,"reason":"收回经营权限"}`, 200)
	d.must("/api/admin/offer", listingAdmin, managedOffer, 409)
	d.must("/api/merchant/apply", listingBuyer, `{"name":"新经营账号","description":"重新委托","authorized":true}`, 200)
	d.must("/api/admin/merchant/approve", listingAdmin, `{"id":2,"provider":"north","confirm_existing":true,"expected_name":"北辰"}`, 200)
	d.must("/api/admin/offer", listingAdmin, managedOffer, 409)
	d.must("/api/admin/offer", listingAdmin, strings.Replace(managedOffer, `"application_id":1`, `"application_id":2`, 1), 200)
	d.check(`(SELECT count(*)=2 FROM model_prices WHERE provider='north')
 AND (SELECT buy_input=111111 FROM current_prices WHERE provider='north')`)
}

// TestOfferScope 短期冷却与运营撤销型号授权是两种状态。停用最后一条可用线路后，商家的
// 工作台、运营价格表和提醒要同时撤下在售标签。另有备用线路时不能误伤仍有效的排期。
func TestOfferScope(t *testing.T) {
	d := listingFixture(t)
	d.must("/api/price-alerts", listingBuyer, `{"enabled":true,"email":false,"revision":0}`, 200)
	listingResponse(d, listingSubmit, firstListing, "pending")
	listingResponse(d, listingReview, initialApproval, "published")
	listingResponse(d, listingSubmit, listingChange(2, 750000, 0, 1200000), "scheduled")
	check := func(want bool) {
		t.Helper()
		for path, user := range map[string]string{merchantDesk: listingMerchant, "/api/admin/market": listingAdmin, "/api/price-alerts": listingBuyer} {
			var data struct {
				Offers []struct{ Available bool }
				Items  []struct{ Current bool }
			}
			if err := json.Unmarshal(d.must(path, user, "", 200).Body.Bytes(), &data); err != nil {
				t.Fatal(err)
			}
			if path == "/api/price-alerts" {
				if len(data.Items) != 1 || data.Items[0].Current != want {
					t.Errorf("提醒在售状态与线路不符 want=%t", want)
				}
			} else if len(data.Offers) != 1 || data.Offers[0].Available != want {
				t.Errorf("%s 在售状态与线路不符 want=%t", path, want)
			}
		}
	}
	check(true)
	d.route("north-spare", "north", d.s.router, "fixture-spare-listing", 1, 0, true)
	d.route("north-lab", "north", d.s.router, "", 0, 1, false)
	d.check("(SELECT status='scheduled' FROM merchant_proposals WHERE id=2)")
	check(true)
	d.route("north-spare", "north", d.s.router, "", 1, 1, false)
	check(false)
	d.route("north-lab", "north", d.s.router, "", 0, 2, true)
	check(true)
	d.check("(SELECT status='stale' FROM merchant_proposals WHERE id=2)")
}

// TestCompactChange 在型号和原价编号都没变时单独改变线路能力。重新启用后，曾经显示需审批
// 的预览也不能变成一次即时降价。平台关闭 Compact 时同样不能借用采购编辑复售旧报价。
func TestCompactChange(t *testing.T) {
	d := listingFixture(t)
	listingResponse(d, listingSubmit, firstListing, "pending")
	listingResponse(d, listingReview, initialApproval, "published")
	change := listingChange(2, 600000, 0, 1200000)
	d.must(listingPreview, listingMerchant, strings.Replace(change, `"base_compact":true,`, "", 1), 400)
	listingResponse(d, listingPreview, change, "preview")
	d.must("/api/admin/routes", listingAdmin, `{"id":"north-lab","provider":"north","origin":"`+d.s.router+`","priority":0,"weight":1,"active":true,"compact":false,"revision":1,"models":["demo"],"model_map":{"demo":"vendor/v1"}}`, 200)
	d.must(listingSubmit, listingMerchant, change, 409)
	changed := strings.Replace(change, `"base_compact":true`, `"base_compact":false`, 1)
	if got := listingResponse(d, listingPreview, changed, "preview"); got["kind"] != "relist" || got["requires_review"] != true {
		t.Fatalf("Compact 能力失配应要求重新上架")
	}
	d.route("north-lab", "north", d.s.router, "", 0, 2, true)
	d.must(listingSubmit, listingMerchant, changed, 409)
	spec := strings.NewReplacer("3000", "2000", `"compact":true`, `"compact":false`).Replace(newSpec)
	d.must("/api/admin/price", listingAdmin, spec, 200)
	d.must("/api/admin/offer", listingAdmin, strings.Replace(managedOffer, `"compact":true`, `"compact":false`, 1), 409)
	d.check(`NOT EXISTS(SELECT FROM sellable_offers) AND (SELECT count(*)=1 FROM model_prices WHERE provider='north')`)
	if !strings.Contains(d.must(merchantDesk, listingMerchant, "", 200).Body.String(), `"relist_required":true`) {
		t.Error("型号能力已变化但未提示商家重新申请")
	}
}

// TestListingDuringInference 把一次已预扣的真实网关请求停在本地模拟上游，待降价提交后才
// 允许它完成。请求不能持有价格锁跨网络，旧请求与下一笔必须各自只结算一次，并使用各自的版本。
func TestListingDuringInference(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var posts atomic.Int32
	d := newDispatchFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			io.WriteString(w, `{"data":[{"id":"vendor/v1"}]}`)
			return
		}
		n := posts.Add(1)
		if n == 1 {
			close(started)
			select {
			case <-release:
			case <-time.After(6 * time.Second):
				t.Error("价格发布被等待推理的事务阻塞")
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
		}
		fmt.Fprintf(w, `{"id":"price-window-%d","status":"completed","model":"vendor/v1","output":[],"usage":{"input_tokens":100,"output_tokens":10}}`, n)
	})
	d.route("north-lab", "north", d.s.router, "fixture-listing-quote", 0, 0, true)
	d.must("/api/merchant/apply", listingMerchant, `{"name":"北辰","description":"测试期间授权","authorized":true}`, 200)
	d.must("/api/admin/merchant/approve", listingAdmin, `{"id":1,"provider":"north"}`, 200)
	listingResponse(d, listingSubmit, firstListing, "pending")
	listingResponse(d, listingReview, initialApproval, "published")
	d.must("/api/subscriptions", listingMerchant, `{"provider":"north","subscribed":true}`, 200)
	key := d.key(true, "")
	const body = `{"model":"demo","input":"test","max_output_tokens":100}`
	done := make(chan int, 1)
	var finish sync.Once
	unblock := func() { finish.Do(func() { close(release) }) }
	defer unblock()
	go func() { done <- call(d.h, "/v1/responses", key, body).Code }()
	select {
	case <-started:
	case status := <-done:
		t.Fatalf("首笔请求未到达模拟上游，HTTP %d", status)
	case <-time.After(5 * time.Second):
		t.Fatal("首笔请求未到达模拟上游")
	}
	d.check(`(SELECT held=1520 FROM wallets WHERE uid=802) AND (SELECT state='pending' AND price_id=2 FROM requests)`)
	listingResponse(d, listingSubmit, listingChange(2, 500000, 0, 1000000), "published")
	d.check(`(SELECT id=3 FROM sellable_offers) AND (SELECT held=1520 FROM wallets WHERE uid=802)`)
	unblock()
	if status := <-done; status != 200 {
		t.Fatalf("旧报价结算返回 HTTP %d", status)
	}
	d.must("/v1/responses", key, body, 200)
	d.check(`(SELECT count(*)=2 FROM requests WHERE state='settled') AND
 EXISTS(SELECT FROM requests r JOIN billing_reservations b ON b.request_id=r.id WHERE r.price_id=2 AND b.amount=1520 AND r.fee=82) AND
 EXISTS(SELECT FROM requests r JOIN billing_reservations b ON b.request_id=r.id WHERE r.price_id=3 AND b.amount=1100 AND r.fee=60) AND
 (SELECT balance=9000000-142 AND held=0 FROM wallets WHERE uid=802) AND
 (SELECT spent=142 AND held=0 FROM api_keys WHERE uid=802)`)
	if posts.Load() != 2 {
		t.Errorf("模拟上游推理次数 %d，期望 2", posts.Load())
	}
}
