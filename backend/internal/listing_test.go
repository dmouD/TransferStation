// 测试用平台价、商家、上架审批和全部变价均通过真实会话接口创建，存储在独立临时 schema。
// 只在隔离库移动时间戳模拟三小时过去，不修改生产时钟、数据库迁移或计费公式。
package station

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
)

const (
	listingPreview  = "/api/merchant/listings/preview"
	listingSubmit   = "/api/merchant/listings/submit"
	listingReview   = "/api/admin/listings/review"
	listingWithdraw = "/api/merchant/listings/withdraw"
	merchantDesk    = "/api/merchant/listings"
	listingMerchant = "route-reader"
	listingAdmin    = "route-op"
	listingBuyer    = "listing-buyer"
	firstListing    = `{"model":"demo","application_id":1,"base_id":1,"base_compact":true,"current_id":0,"input":700000,"cached":0,"output":1200000,"active":true}`
	initialApproval = `{"action":"approve","id":1,"procurement":{"buy_input":123456,"buy_cached":7654,"buy_output":323456,"currency":"USD","fx":7200000,"compact":true}}`
)

// listingFixture 使用真实的商家入驻审批和直连配置。查看、预览和发布价格不应发起任何上游请求。
func listingFixture(t *testing.T) *dispatchFixture {
	t.Helper()
	d := newDispatchFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		t.Error("商家提报或审核不应探测上游")
		w.WriteHeader(500)
	})
	d.route("north-lab", "north", d.s.router, "fixture-north-listing", 0, 0, true)
	d.exec(`INSERT INTO users(id,email,password) VALUES(803,'other@example.test','disabled')`)
	d.exec("INSERT INTO sessions VALUES($1,803,now()+interval '1 hour')", d.s.digest("session", listingBuyer))
	d.must("/api/merchant/apply", listingMerchant, `{"name":"北辰","description":"仅供审核的业务说明","authorized":true}`, 200)
	d.must("/api/admin/merchant/approve", listingAdmin, `{"id":1,"provider":"north"}`, 200)
	return d
}

// listingResponse 同时检查返回状态与敏感字段白名单。采购币种、价格和密钥摘要仅限运营。
func listingResponse(d *dispatchFixture, path, body, expected string) map[string]any {
	d.t.Helper()
	actor := listingMerchant
	if path == listingReview {
		actor = listingAdmin
	}
	response := d.must(path, actor, body, 200).Body.Bytes()
	assertRetailOnly(d.t, string(response))
	var result struct{ Proposal map[string]any }
	if json.Unmarshal(response, &result) != nil || result.Proposal["status"] != expected {
		d.t.Fatalf("%s 期望状态 %s，实际状态 %v", path, expected, result.Proposal["status"])
	}
	return result.Proposal
}

// assertRetailOnly 断言商家接口不会泄露上游、采购或其他申请人的内部资料。
func assertRetailOnly(t *testing.T, response string) {
	t.Helper()
	for _, field := range []string{"buy_", "procurement", `"currency"`, `"fx"`, "fixture-north-listing", "key_ciphertext", "upstream_routes", "仅供审核的业务说明", "other@example.test"} {
		if strings.Contains(response, field) {
			t.Errorf("零售报价包含非预期字段 %s", field)
		}
	}
}

// listingChange 通过精确版本构造完整三项报价，不能把缺少的缓存单价解释成 0。
func listingChange(version int, in, cached, out int64) string {
	return fmt.Sprintf(`{"model":"demo","application_id":1,"base_id":1,"base_compact":true,"current_id":%d,"active":true,"input":%d,"cached":%d,"output":%d}`, version, in, cached, out)
}

// matureListing 在测试数据库中移动全部相关时间戳，让排期达到真实查询谓词，同时保留时间差约束。
func matureListing(d *dispatchFixture, id int) {
	d.t.Helper()
	d.exec(`UPDATE merchant_proposals SET created=created-interval '4 hours', reviewed_at=reviewed_at-interval '4 hours',
 effective_at=effective_at-interval '4 hours' WHERE id=$1 AND status='scheduled'`, id)
}

// TestListingPerVersionReview 连续两次恰好上涨四分之一，相对首发已经超过 25%，
// 仍按每次提交时的在售价分别判断。单次超过一微元则必须审核，不能直接排期。
func TestListingPerVersionReview(t *testing.T) {
	d := listingFixture(t)
	listingResponse(d, listingSubmit, firstListing, "pending")
	listingResponse(d, listingReview, initialApproval, "published")
	for i, input := range []int64{875000, 1093750} {
		change := listingChange(2+i, input, 0, 1200000)
		if got := listingResponse(d, listingPreview, change, "preview"); got["requires_review"] != false || got["delay_hours"] != float64(3) {
			t.Fatalf("第 %d 次正好涨 25%% 应免审排期三小时", i+1)
		}
		listingResponse(d, listingSubmit, change, "scheduled")
		matureListing(d, 2+i)
		if err := d.s.applyDueListings(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	// 输出从 1200000 变为 1500001，突破该项逐版阈值。输入下降不抵消输出涨幅。
	listingResponse(d, listingSubmit, listingChange(4, 1000000, 0, 1500001), "pending")
	d.check(`(SELECT count(*)=2 FROM merchant_proposals WHERE status='published' AND NOT requires_review)
 AND (SELECT requires_review AND effective_at IS NULL FROM merchant_proposals WHERE id=4)
 AND (SELECT input=1093750 AND output=1200000 FROM current_prices WHERE provider='north')`)
}

// TestListingLifecycle 从申请、报价预览、双人审批一直到生效、三小时等待、重启补发和再下架。
// 每步核对旧快照、状态和低价通知，特别覆盖缓存从零涨价以及跨商家越权。
func TestListingLifecycle(t *testing.T) {
	d := listingFixture(t)
	d.must("/api/price-alerts", listingBuyer, `{"enabled":true,"email":false,"revision":0}`, 200)
	d.must(merchantDesk, "", "", 401)
	d.must(merchantDesk, listingBuyer, "", 403)
	d.must(listingSubmit, listingBuyer, firstListing, 403)
	d.must(listingSubmit, listingMerchant, strings.Replace(firstListing, "{", `{"provider":"other",`, 1), 400)
	d.must(listingSubmit, listingMerchant, strings.Replace(firstListing, "{", `{"buy_input":0,`, 1), 400)
	d.must(listingSubmit, listingMerchant, strings.Replace(firstListing, `"cached":0,`, "", 1), 400)
	d.must(listingSubmit, listingMerchant, strings.Replace(firstListing, `"cached":0`, `"cached":700001`, 1), 400)
	d.must(listingSubmit, listingMerchant, strings.Replace(firstListing, `"base_id":1`, `"base_id":2`, 1), 409)
	d.must("/api/admin/listings", listingMerchant, "", 403)
	d.must(listingReview, listingMerchant, initialApproval, 403)
	d.must("/api/admin/listings?status=garbage", listingAdmin, "", 400)
	d.must(merchantDesk+"?page=0", listingMerchant, "", 400)
	result := listingResponse(d, listingPreview, firstListing, "preview")
	if result["kind"] != "listing" || result["requires_review"] != true || result["base_compact"] != true {
		t.Fatalf("首发预览类型或权限不符 %v", result)
	}
	d.check("NOT EXISTS(SELECT FROM merchant_proposals) AND NOT EXISTS(SELECT FROM price_alert_events) AND NOT EXISTS(SELECT FROM audit_logs WHERE action LIKE 'listing_%')")
	listingResponse(d, listingSubmit, firstListing, "pending")
	d.must(listingSubmit, listingMerchant, firstListing, 409)
	d.must(listingWithdraw, listingBuyer, `{"id":1}`, 404)
	d.must(listingReview, listingAdmin, `{"action":"approve","id":1}`, 400)
	d.must(listingReview, listingAdmin, strings.Replace(initialApproval, `"buy_cached":7654,`, "", 1), 400)
	d.must(listingReview, listingAdmin, strings.Replace(initialApproval, `"USD"`, `"CNY"`, 1), 400)
	d.check("NOT EXISTS(SELECT FROM model_prices WHERE provider IS NOT NULL) AND NOT EXISTS(SELECT FROM price_alert_events)")
	if !strings.Contains(d.must("/api/admin/listings", listingAdmin, "", 200).Body.String(), `"status":"pending"`) {
		t.Fatal("首发没有进入运营队列")
	}
	listingResponse(d, listingReview, initialApproval, "published")
	d.must(listingReview, listingAdmin, initialApproval, 409)
	drainAlerts(t, d.s)
	d.check(`EXISTS(SELECT FROM current_prices WHERE id=2 AND provider='north' AND compact AND input=700000 AND buy_input=123456 AND fx=7200000)
 AND (SELECT count(*)=1 FROM price_alert_inbox WHERE uid=803)`)
	d.must(listingSubmit, listingMerchant, firstListing, 409)
	d.must(listingSubmit, listingMerchant, listingChange(2, 700000, 0, 1200000), 400)
	// 纯降价立即生效。缓存从零转为收费，即便其他两项下降，也必须审批并在审批后等待。
	listingResponse(d, listingSubmit, listingChange(2, 600000, 0, 1100000), "published")
	pending := listingResponse(d, listingSubmit, listingChange(3, 500000, 1, 1000000), "pending")
	if pending["delay_hours"] != float64(3) || pending["effective_at"] != nil {
		t.Fatal("待审涨价不允许提前开始等待期")
	}
	d.check(`(SELECT id=3 FROM current_prices WHERE provider='north') AND (SELECT count(*)=2 FROM price_alert_events)`)
	d.must(listingReview, listingAdmin, strings.Replace(initialApproval, `"id":1`, `"id":3`, 1), 400)
	listingResponse(d, listingReview, `{"id":3,"action":"approve"}`, "scheduled")
	d.check(`(SELECT effective_at-reviewed_at=interval '3 hours' FROM merchant_proposals WHERE id=3)`)
	if err := d.s.applyDueListings(context.Background()); err != nil {
		t.Fatal(err)
	}
	d.check("(SELECT id=3 FROM current_prices WHERE provider='north')")
	matureListing(d, 3)
	// 六个扫描者共用数据库，最多新增一份价格、一条发布审计和一份低价事件。
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			if err := d.s.applyDueListings(context.Background()); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	d.check(`(SELECT count(*)=3 FROM model_prices WHERE provider='north') AND
 (SELECT count(*)=3 FROM audit_logs WHERE action='listing_publish') AND
 (SELECT count(*)=3 FROM price_alert_events) AND (SELECT id=4 AND cached=1 AND currency='USD' AND buy_cached=7654 FROM current_prices WHERE provider='north')`)
	// 输入涨幅恰好为 25%，输出下降也不能抵消三小时等待。
	listingResponse(d, listingSubmit, listingChange(4, 625000, 1, 999999), "scheduled")
	d.check(`(SELECT NOT requires_review AND effective_at-created=interval '3 hours' FROM merchant_proposals WHERE id=4)`)
	d.must(listingWithdraw, listingMerchant, `{"id":4}`, 200)
	d.must(listingWithdraw, listingMerchant, `{"id":4}`, 409)
	listingResponse(d, listingSubmit, listingChange(4, 625001, 1, 999999), "pending")
	d.must(listingReview, listingAdmin, `{"id":5,"action":"reject"}`, 400)
	listingResponse(d, listingReview, `{"id":5,"action":"reject","reason":"请重新核价"}`, "rejected")
	listingResponse(d, listingSubmit, listingChange(4, 510000, 1, 900000), "scheduled")
	listingResponse(d, listingReview, `{"id":6,"action":"cancel","reason":"已收到商家修正"}`, "cancelled")
	listingResponse(d, listingSubmit, `{"application_id":1,"model":"demo","base_id":1,"base_compact":true,"current_id":4,"active":false}`, "published")
	d.check(`NOT EXISTS(SELECT FROM sellable_offers) AND (SELECT input=500000 AND cached=1 AND NOT offered FROM current_prices WHERE provider='north')`)
	relist := listingResponse(d, listingSubmit, listingChange(5, 750000, 1, 900000), "pending")
	if relist["kind"] != "relist" || relist["delay_hours"] != float64(3) {
		t.Fatal("下架重新上架绕过涨价限制")
	}
	listingResponse(d, listingReview, strings.Replace(initialApproval, `"id":1`, `"id":8`, 1), "scheduled")
	matureListing(d, 8)
	if err := d.s.applyDueListings(context.Background()); err != nil {
		t.Fatal(err)
	}
	d.check("(SELECT count(*)=1 FROM sellable_offers WHERE id=6 AND input=750000)")
	desk := d.must(merchantDesk, listingMerchant, "", 200).Body.String()
	assertRetailOnly(t, desk)
	if !strings.Contains(desk, "请重新核价") || !strings.Contains(desk, `"history":[`) {
		t.Fatal("运营驳回原因或历史丢失")
	}
}

// TestListingThreshold 独立核对高精度单价边界，证明审核判定没有转换为百分比浮点数。
func TestListingThreshold(t *testing.T) {
	st := listingState{active: true, compact: true, available: true, listed: true, contextLimit: 1, outputLimit: 1, baseID: 1,
		old: adminInput{ID: 2, Model: "demo", Active: true, Currency: "CNY", FX: 1000000, ContextLimit: 1, OutputLimit: 1, Input: 7200000000000000, Cached: 4, Output: 4}}
	for _, tc := range []struct {
		input, cached, out int64
		review             bool
	}{
		{9000000000000000, 5, 5, false}, {9000000000000000, 6, 4, true}, {9000000000000000, 3, 6, true},
	} {
		var b listingInput
		if err := json.Unmarshal([]byte(listingChange(2, tc.input, tc.cached, tc.out)), &b); err != nil {
			t.Fatal(err)
		}
		p, err := st.buildListingPlan(b)
		if err != nil || p.review != tc.review || p.delay != 3 {
			t.Errorf("审核阈值判定不符 %+v err=%v", tc, err)
		}
	}
}
