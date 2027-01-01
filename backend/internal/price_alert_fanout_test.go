// 通过隔离 PostgreSQL 注入投递延迟、事务回滚和并发重启。测试只使用本地账户，
// 验证后台是否延迟不能改变发布时的收件资格、邮件设置代次和已读状态。
package station

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// TestPriceFanout 报价发布时有一千人订阅，其中一人封禁。投递前退订、重新开启、解禁或
// 新加入的用户不能改变这次发布的范围。首批故障必须令收件和游标一起回滚。
func TestPriceFanout(t *testing.T) {
	f := newAlertFixture(t)
	ctx := context.Background()
	f.exec(`INSERT INTO users(id,email,password) SELECT n,'reader-'||n||'@example.test','disabled' FROM generate_series(4,1001) n;
 UPDATE users SET banned=true WHERE id=3;
 INSERT INTO price_alert_settings(uid,enabled,email) SELECT id,true,true FROM users WHERE id>1`)
	// 收件表被独立维护事务锁住时照常发布，价格事务不得触碰收件箱。
	blocker, err := f.db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback(ctx)
	if _, err = blocker.Exec(ctx, "LOCK TABLE price_alert_inbox IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	deadline, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	err = pgx.BeginFunc(deadline, f.db, func(tx pgx.Tx) error {
		_, e := f.setAdminPrice(deadline, tx, 1, adminInput{Provider: "north", Model: "lab/demo", Active: true, Input: 1000000, Output: 1000000, FX: 1000000, Currency: "CNY"})
		return e
	})
	if err != nil {
		t.Fatalf("发布持有型号锁时仍依赖收件箱 %v", err)
	}
	if err = blocker.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	f.check("发布只保存事件和资格代次", `NOT EXISTS(SELECT FROM price_alert_inbox)
 AND (SELECT audience_rev IS NOT NULL AND fanout_after=0 FROM price_alert_events WHERE price_id=2)`)
	f.exec(`UPDATE price_alert_settings SET enabled=false,email=false,revision=2 WHERE uid IN (2,801);
 UPDATE price_alert_settings SET enabled=true,email=true,revision=3 WHERE uid=801;
 UPDATE users SET banned=false WHERE id=3;
 UPDATE users SET banned=true WHERE id=802;
 INSERT INTO price_alert_settings(uid,enabled,email) VALUES(1,true,false);
 ALTER TABLE price_alert_inbox ADD CONSTRAINT stop_one CHECK(uid<>100) NOT VALID`)
	if _, err = f.fanoutPricePage(ctx); err == nil {
		t.Fatal("预置的第 100 位收件故障未阻止首批")
	}
	f.check("失败批次不得推进游标", `NOT EXISTS(SELECT FROM price_alert_inbox) AND
 (SELECT fanout_after=0 AND audience_rev IS NOT NULL FROM price_alert_events WHERE price_id=2)`)
	f.exec("ALTER TABLE price_alert_inbox DROP CONSTRAINT stop_one")
	if ok, err := f.fanoutPricePage(ctx); err != nil || !ok {
		t.Fatalf("首批重试失败 %v", err)
	}
	f.check("只处理一批，游标跨过未授权账号", `(SELECT count(*)=$1 FROM price_alert_inbox)
 AND (SELECT fanout_after=$1+2 AND audience_rev IS NOT NULL FROM price_alert_events WHERE price_id=2)`, fanoutPage)
	// 下一次发布使用新的收件人集合，多个后台实例从已提交游标开始，不能漏掉上一批尚未遍历的用户。
	f.publishOnly("north", 900000, 900000, true, false)
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			if err := f.fanoutPriceAlerts(ctx); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	drainAlerts(t, f.Server)
	f.check("原有 999 位有资格，晚入和解禁账号无历史，禁用前的站内记录保留", `(SELECT count(*)=999
 AND bool_and(uid NOT IN(1,3) AND mail_revision=1) FROM price_alert_inbox WHERE price_id=2)
 AND (SELECT count(*)=999 AND bool_and(uid NOT IN(2,802)) FROM price_alert_inbox WHERE price_id=3)
 AND (SELECT mail_revision=3 FROM price_alert_inbox WHERE uid=801 AND price_id=3)
 AND (SELECT mail_revision IS NULL FROM price_alert_inbox WHERE uid=1 AND price_id=3)
 AND NOT EXISTS(SELECT FROM price_alert_events WHERE audience_rev IS NOT NULL)
 AND NOT EXISTS(SELECT FROM price_alert_windows WHERE end_rev IS NOT NULL)`)
}

// TestPriceAudienceCommitOrder 用真实锁等待控制订阅和新低事件的提交顺序。
// 先订阅再发价，已开始等待的发布必须读到新代次。先发布再退订，即使投递尚未开始，
// 原站内提醒仍属于该用户，发送前则必须按最新开关拦住邮件。
func TestPriceAudienceCommitOrder(t *testing.T) {
	f := newAlertFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	commitBefore := func(setup func(pgx.Tx) error, path, session, body string) {
		t.Helper()
		tx, err := f.db.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(context.Background())
		if err = setup(tx); err != nil {
			t.Fatal(err)
		}
		result := make(chan int, 1)
		go func() { result <- call(f.h, path, session, body).Code }()
		waitForListingLock(t, ctx, tx, result, "收件设置与报价发布")
		if err = tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		select {
		case code := <-result:
			if code != 200 {
				t.Fatalf("等待上一事务后 %s 返回 %d", path, code)
			}
		case <-ctx.Done():
			t.Fatalf("上一事务已提交，%s 仍被阻塞", path)
		}
	}
	commitBefore(func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "INSERT INTO price_alert_settings(uid,enabled,email) VALUES(2,true,true)")
		return err
	}, "/api/admin/offer", "op", `{"provider":"north","model":"lab/demo","active":true,"input":1000000,"output":1000000,"currency":"CNY","fx":1000000}`)
	commitBefore(func(tx pgx.Tx) error {
		_, err := f.setAdminPrice(ctx, tx, 1, adminInput{
			Provider: "north", Model: "lab/demo", Active: true, Input: 900000, Output: 1000000, FX: 1000000, Currency: "CNY",
		})
		return err
	}, "/api/price-alerts", "ada", `{"enabled":false,"email":false,"revision":1}`)
	f.publishOnly("north", 800000, 1000000, true, false)
	f.check("先两版共享开启代次，第三版在关闭后发布", `(SELECT count(*)=2 AND bool_and(audience_rev=2)
 FROM price_alert_events WHERE price_id IN (2,3)) AND (SELECT audience_rev=3 FROM price_alert_events WHERE price_id=4)`)
	if got := f.request("ada", "", 200); got.Enabled || len(got.Items) != 2 {
		t.Fatal("投递前应保留退订之前的两条站内提醒")
	}
	drainAlerts(t, f.Server)
	if err := f.sendPriceAlerts(ctx, func(string, string) error { t.Fatal("退订后不能发送先前代次的邮件"); return nil }); err != nil {
		t.Fatal(err)
	}
	f.check("原代次投递完成后资格历史可清理，收件记录不能被覆盖", `(SELECT count(*)=2 AND bool_and(uid=2
 AND price_id IN(2,3) AND mail_revision=1 AND attempts=0) FROM price_alert_inbox) AND NOT EXISTS(SELECT FROM price_alert_windows)`)
}

// TestPendingPriceInbox 查看、红点与确认先于后台。晚注册者不能借已知版本号创建收件记录，
// 同一用户提前确认和后台并发插入仅产生一份可发送邮件，不能将新到事件一并标为已读。
func TestPendingPriceInbox(t *testing.T) {
	f := newAlertFixture(t)
	f.request("ada", enableMail, 200)
	first := f.publishOnly("north", 1000000, 1100000, true, false)
	f.request("bob", enableMail, 200)
	f.publishOnly("north", 900000, 1100000, true, false)
	if got := f.request("ada", "", 200); len(got.Items) != 2 || !got.Items[0].Current || got.Items[1].Current {
		t.Fatal("分发前的在售状态与历史不正确")
	}
	for _, path := range []string{"/api/me", "/api/price-alerts/status"} {
		w := call(f.h, path, "ada", "")
		if w.Code != 200 || !strings.Contains(w.Body.String(), `"alerts_unread":true`) {
			t.Fatalf("%s 未能读取分发前的红点", path)
		}
	}
	f.check("只读操作不产生物理记录", "NOT EXISTS(SELECT FROM price_alert_inbox)")
	for _, actor := range []string{"bob", "ada", "ada"} {
		if w := call(f.h, "/api/price-alerts/read", actor, fmt.Sprintf(`{"price_id":%d}`, first)); w.Code != 200 {
			t.Fatalf("确认待投站内提醒失败 %d", w.Code)
		}
	}
	f.check("只写本人发布时有权收取的那一版", `(SELECT count(*)=1 AND bool_and(uid=2 AND price_id=$1 AND read_at IS NOT NULL
 AND mail_revision=1 AND next_attempt IS NOT NULL AND attempts=0) FROM price_alert_inbox)`, first)
	for range 2 {
		drainAlerts(t, f.Server)
	}
	f.check("后台投递不重置已读和邮件代次", `(SELECT count(*)=3 AND count(read_at)=1 AND count(next_attempt)=3 FROM price_alert_inbox)
 AND NOT EXISTS(SELECT FROM price_alert_inbox WHERE uid=3 AND price_id=$1)`, first)
	if got := f.request("ada", "", 200); len(got.Items) != 2 || !got.Items[0].Unread || got.Items[1].Unread {
		t.Fatal("分发后已读出现回退或漏收")
	}
}
