// 渠道维护与经营授权的回归均使用独立账库和回环替身。改变通道状态不能等同于撤销经营资格。
package station

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// TestChannelPause 待审和排期跨越全局维护窗口。暂停期不能误判 stale，恢复后只允许原排期发布一次。
func TestChannelPause(t *testing.T) {
	d := listingFixture(t)
	ctx := context.Background()
	channel := func(active bool) {
		t.Helper()
		body := `{"active":false}`
		if active {
			body = `{"active":true}`
		}
		d.must("/api/admin/channel", listingAdmin, body, 200)
		for _, pair := range [][2]string{{merchantDesk, listingMerchant}, {"/api/admin/listings", listingAdmin}, {"/api/admin/market", listingAdmin}} {
			var r struct {
				Active *bool `json:"channel_active"`
			}
			if json.Unmarshal(d.must(pair[0], pair[1], "", 200).Body.Bytes(), &r) != nil || r.Active == nil || *r.Active != active {
				t.Errorf("%s 的全局通道状态应为 %t", pair[0], active)
			}
		}
	}
	listingResponse(d, listingSubmit, firstListing, "pending")
	channel(false)
	d.must(listingPreview, listingMerchant, firstListing, 409)
	d.must(listingSubmit, listingMerchant, firstListing, 409)
	d.must(listingReview, listingAdmin, initialApproval, 409)
	d.check("status='pending' AND reviewed_at IS NULL FROM merchant_proposals WHERE id=1")
	channel(true)
	listingResponse(d, listingReview, initialApproval, "published")
	listingResponse(d, listingSubmit, listingChange(2, 725000, 0, 1200000), "scheduled")
	channel(false)
	matureListing(d, 2)
	// 模拟扫描器在暂停之前读到待处理 ID，取锁时通道已经暂停，必须保留原截止时间和状态。
	if err := pgx.BeginFunc(ctx, d.s.db, func(tx pgx.Tx) error { return d.s.processListing(ctx, tx, 2, 0, nil) }); err != nil {
		t.Fatal(err)
	}
	if err := d.s.applyDueListings(ctx); err != nil {
		t.Fatal(err)
	}
	d.check(`(SELECT status='scheduled' AND effective_at=created+interval '3 hours' AND price_id IS NULL FROM merchant_proposals WHERE id=2)
 AND (SELECT count(*)=1 FROM model_prices WHERE provider='north')`)
	channel(true)
	for range 2 {
		if err := d.s.applyDueListings(ctx); err != nil {
			t.Fatal(err)
		}
	}
	d.check(`(SELECT status='published' AND effective_at=created+interval '3 hours' FROM merchant_proposals WHERE id=2)
 AND (SELECT count(*)=2 FROM model_prices WHERE provider='north')
 AND (SELECT count(*)=2 FROM audit_logs WHERE action='listing_publish')`)
}

// TestApprovedListingPause 验证超过阈值且已通过人工审核的提案。暂停期间不重置审核结论，
// 恢复早于生效时间时仍要等待，跨过原生效时间后才按原审核人和原价发布一次。
func TestApprovedListingPause(t *testing.T) {
	d := listingFixture(t)
	listingResponse(d, listingSubmit, firstListing, "pending")
	listingResponse(d, listingReview, initialApproval, "published")
	listingResponse(d, listingSubmit, listingChange(2, 700000, 10000, 1200000), "pending")
	listingResponse(d, listingReview, `{"id":2,"action":"approve"}`, "scheduled")
	scan := func() {
		t.Helper()
		if err := d.s.applyDueListings(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	for _, due := range []bool{false, true} {
		d.must("/api/admin/channel", listingAdmin, `{"active":false}`, 200)
		if due {
			matureListing(d, 2)
		}
		scan()
		d.check(`(SELECT status='scheduled' AND requires_review AND reviewed_by=801 AND price_id IS NULL
 AND effective_at=reviewed_at+interval '3 hours' FROM merchant_proposals WHERE id=2)`)
		d.must("/api/admin/channel", listingAdmin, `{"active":true}`, 200)
		scan()
		if !due {
			d.check(`(SELECT status='scheduled' AND price_id IS NULL FROM merchant_proposals WHERE id=2)
 AND (SELECT cached=0 FROM current_prices WHERE provider='north')`)
		}
	}
	scan()
	d.check(`(SELECT status='published' AND reviewed_by=801 AND price_id=3 AND effective_at=reviewed_at+interval '3 hours'
 FROM merchant_proposals WHERE id=2) AND (SELECT count(*)=2 FROM model_prices WHERE provider='north')
 AND (SELECT cached=10000 FROM current_prices WHERE provider='north')`)
}

// TestListingReviewerIsolation 人为模拟角色变更后仍保留的旧提案。运营与所属账号相同时不允许自审、驳回或取消。
func TestListingReviewerIsolation(t *testing.T) {
	d := listingFixture(t)
	listingResponse(d, listingSubmit, firstListing, "pending")
	d.exec("UPDATE users SET admin=true WHERE id=802")
	for _, body := range []string{initialApproval, `{"id":1,"action":"reject","reason":"测试拒绝"}`} {
		d.must(listingReview, listingMerchant, body, 403)
	}
	d.check("status='pending' FROM merchant_proposals WHERE id=1")
	d.exec("UPDATE users SET admin=false WHERE id=802")
	listingResponse(d, listingReview, initialApproval, "published")
	listingResponse(d, listingSubmit, listingChange(2, 725000, 0, 1200000), "scheduled")
	d.exec("UPDATE users SET admin=true WHERE id=802")
	d.must(listingReview, listingMerchant, `{"id":2,"action":"cancel","reason":"测试取消"}`, 403)
	d.check("status='scheduled' AND closed_by IS NULL FROM merchant_proposals WHERE id=2")
}

// TestMerchantQuota 配额按账号和操作划分，不能靠切换型号或其他用户的待审提案改变本人的写入预算。
func TestMerchantQuota(t *testing.T) {
	d := listingFixture(t)
	listingResponse(d, listingSubmit, firstListing, "pending")
	for i := 1; i < 20; i++ {
		d.must(listingSubmit, listingMerchant, firstListing, 409)
	}
	d.must(listingSubmit, listingMerchant, firstListing, 429)
	d.must(listingSubmit, listingBuyer, firstListing, 403)
	d.must(listingWithdraw, listingMerchant, `{"id":1}`, 200)
	d.must(listingPreview, listingMerchant, firstListing, 200)
	const application = `{"name":"模拟商家","description":"模拟说明","authorized":true}`
	for i := 1; i < 6; i++ {
		d.must("/api/merchant/apply", listingMerchant, application, 409)
	}
	d.must("/api/merchant/apply", listingMerchant, application, 429)
	d.must("/api/merchant/apply", listingBuyer, application, 200)
	d.check(`(SELECT count(*)=1 FROM merchant_proposals) AND NOT EXISTS (SELECT FROM price_alert_events)
 AND NOT EXISTS(SELECT FROM model_prices WHERE provider IS NOT NULL)`)
}

// TestDelistAfterQuota 调价额度耗尽时仍允许紧急下架。即使恰逢平台维护，也不能在恢复时自动复售。
func TestDelistAfterQuota(t *testing.T) {
	d := listingFixture(t)
	listingResponse(d, listingSubmit, firstListing, "pending")
	listingResponse(d, listingReview, initialApproval, "published")
	for i := 1; i < 20; i++ {
		d.must(listingSubmit, listingMerchant, listingChange(2, 700000, 0, 1200000), 400)
	}
	d.must(listingSubmit, listingMerchant, listingChange(2, 650000, 0, 1200000), 429)
	d.must("/api/admin/channel", listingAdmin, `{"active":false}`, 200)
	listingResponse(d, listingSubmit, `{"application_id":1,"model":"demo","base_id":1,"current_id":2,"active":false}`, "published")
	d.must("/api/admin/channel", listingAdmin, `{"active":true}`, 200)
	d.check(`(SELECT NOT offered AND id=3 FROM current_prices WHERE provider='north')
 AND NOT EXISTS(SELECT FROM sellable_offers) AND NOT EXISTS(SELECT FROM price_alert_events WHERE price_id>=3)`)
}

// TestTableQueryBudget 验证页码边界、独立的搜索预算和不同账号的额度。超限不回落到第一页。
func TestTableQueryBudget(t *testing.T) {
	d := listingFixture(t)
	const table = "/api/data/ledger"
	d.must(table+"?page=1000", listingMerchant, "", 200)
	for _, q := range []string{"?page=0", "?page=-1", "?page=1001", "?page=x", "?page=1&page=2"} {
		d.must(table+q, listingMerchant, "", 400)
	}
	for range 30 {
		d.must(table+"?q=example", listingMerchant, "", 200)
	}
	d.must("/api/data/keys?q=other", listingMerchant, "", 429)
	d.must(table+"?q=example", listingBuyer, "", 200)
	d.must(table, listingMerchant, "", 200)
	d.must("/api/admin/data/users", listingMerchant, "", 403)
	for _, p := range [][2]string{{merchantDesk, listingMerchant}, {"/api/admin/listings", listingAdmin}, {"/api/admin/merchant/access", listingAdmin}} {
		d.must(p[0]+"?page=1000", p[1], "", 200)
		d.must(p[0]+"?page=1001", p[1], "", 400)
		d.must(p[0]+"?page=2&page=1", p[1], "", 400)
	}
}

// TestTableTimeout 用专用账库的读冲突模拟超时。列表应在查询预算内结束，
// 额度、连接和后台资金处理不能因单个筛选长时间挂起。这里只锁临时模式的测试表。
func TestTableTimeout(t *testing.T) {
	d := listingFixture(t)
	ctx := context.Background()
	tx, err := d.s.db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, "LOCK TABLE wallet_transactions IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	done := make(chan int, 1)
	go func() { done <- call(d.h, "/api/data/ledger?q=search", listingMerchant, "").Code }()
	select {
	case code := <-done:
		if code != 503 {
			t.Fatalf("查询预算耗尽应返回 503，收到 %d", code)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("列表查询超过预算仍未停止")
	}
	if err = tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	d.must("/api/data/ledger", listingMerchant, "", 200)
}

// TestWithdrawWaitsForBan 先让封禁事务持有用户写锁。另一条会话仍读到旧身份，必须等封禁
// 提交才能决定是否允许撤回。这里刻意不提前改提案，确保拒绝来自写入时的用户身份核验。
func TestWithdrawWaitsForBan(t *testing.T) {
	d := listingFixture(t)
	listingResponse(d, listingSubmit, firstListing, "pending")
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	tx, err := d.s.db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err = tx.Exec(ctx, "UPDATE users SET banned=true WHERE id=802"); err != nil {
		t.Fatal(err)
	}
	result := make(chan int, 1)
	go func() { result <- call(d.h, listingWithdraw, listingMerchant, `{"id":1}`).Code }()
	waitForListingLock(t, ctx, tx, result, "撤回与封禁")
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-result:
		if code != 404 {
			t.Fatalf("封禁后不应允许撤回，状态 %d", code)
		}
	case <-ctx.Done():
		t.Fatal("封禁提交后撤回没有及时结束")
	}
	d.check(`(SELECT status='pending' AND closed_by IS NULL FROM merchant_proposals WHERE id=1)
 AND NOT EXISTS(SELECT FROM audit_logs WHERE action='listing_withdrawn')`)
}

// waitForListingLock 等待第二个连接真正进入锁竞争，避免固定等待时间掩盖提前提交或慢机器上的失败。
func waitForListingLock(t *testing.T, ctx context.Context, tx pgx.Tx, result <-chan int, action string) {
	t.Helper()
	for {
		var waiting bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM pg_locks WHERE NOT granted
   AND pg_backend_pid()=ANY(pg_blocking_pids(pid)))`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		select {
		case code := <-result:
			t.Fatalf("%s 未按提交顺序串行，另一操作提前返回 %d", action, code)
		case <-ctx.Done():
			t.Fatalf("%s 未进入预期锁等待", action)
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// TestPauseDuringRestore 恢复商家和首次可售标记尚未提交时，暂停通道不能抢先提交。
// 如果恢复最终回滚，首次可售和事件也应回滚，下一次真正恢复后才可触发提醒。
func TestPauseDuringRestore(t *testing.T) {
	f := newAlertFixture(t)
	f.exec("UPDATE providers SET active=false WHERE id='north'")
	f.publishOnly("north", 1000000, 1000000, true, false)
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	tx, err := f.db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err = tx.Exec(ctx, "UPDATE providers SET active=true WHERE id='north'"); err != nil {
		t.Fatal(err)
	}
	if err = f.syncSalesScope(ctx, tx, "north", true); err != nil {
		t.Fatal(err)
	}
	result := make(chan int, 1)
	go func() { result <- call(f.h, "/api/admin/channel", "op", `{"active":false}`).Code }()
	waitForListingLock(t, ctx, tx, result, "全局暂停与商家恢复")
	if err = tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-result:
		if code != 200 {
			t.Fatalf("全局暂停失败 %d", code)
		}
	case <-ctx.Done():
		t.Fatal("恢复回滚后暂停仍在等待")
	}
	if w := call(f.h, "/api/admin/provider", "op", `{"provider":"north","name":"北辰","active":true}`); w.Code != 200 {
		t.Fatalf("商家恢复失败 %d", w.Code)
	}
	f.check("回滚后全局暂停，报价尚未可售", `NOT EXISTS(SELECT FROM price_alert_events)
 AND (SELECT first_live_at IS NULL FROM price_activations WHERE price_id=2)`)
	if w := call(f.h, "/api/admin/channel", "op", `{"active":true}`); w.Code != 200 {
		t.Fatalf("恢复通道失败 %d", w.Code)
	}
	f.check("首次真正恢复后产生一条提醒", "(SELECT count(*)=1 FROM price_alert_events WHERE price_id=2)")
}
