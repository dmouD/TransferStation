// 低价邮件仅注入进程内替身。通过数据库位移冷却和过期时刻来覆盖多实例竞争、失败重试、
// 开关代次和失效版本，禁止向任何外部邮箱投递，也不依赖真实时间等待。
package station

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const enableMail = `{"enabled":true,"email":true,"revision":0}`

// TestPriceAlertDigest 并发模拟多个投递实例。确认同一账号只收到一封摘要，SMTP 等待期间
// 同一账号可以继续关闭提醒或发布新价，不占用报价和用户设置行锁。
func TestPriceAlertDigest(t *testing.T) {
	f := newAlertFixture(t)
	ctx := context.Background()
	f.request("ada", enableMail, 200)
	f.request("bob", `{"enabled":true,"email":false,"revision":0}`, 200)
	f.newPrice("north", 1000000, 10000000, true, false)
	f.newPrice("south", 2000000, 1000000, true, false)
	var calls atomic.Int32
	send := func(to, body string) error {
		calls.Add(1)
		if to != "ada@example.test" || !strings.Contains(body, "2 条") || !strings.Contains(body, "/app/#alerts") ||
			strings.Contains(body, "@example") || strings.Contains(body, "private-info") || strings.Contains(body, "rp-") {
			t.Error("邮件收件人、合并条数或字段范围异常")
		}
		// 建一个独立事务短暂锁住同一设置及价格，证明网络回调内未持有数据库行锁。
		_, err := f.db.Exec(ctx, "SELECT FROM price_alert_settings WHERE uid=2 FOR UPDATE NOWAIT; SELECT FROM models FOR UPDATE NOWAIT")
		if err != nil {
			t.Error("投递时仍持有数据库行锁", err)
		}
		return nil
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if err := f.sendPriceAlerts(ctx, send); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	f.newPrice("south", 1000000, 1000000, true, false)
	if err := f.sendPriceAlerts(ctx, send); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatalf("多实例领取或冷却失效，邮件调用 %d 次", calls.Load())
	}
	f.check("已领取的两条记录停止排队，新价只给授权邮箱排队", `(SELECT count(*)=2 FROM price_alert_inbox WHERE uid=2 AND attempts=1 AND next_attempt IS NULL)
 AND (SELECT count(*)=1 FROM price_alert_inbox WHERE next_attempt IS NOT NULL)
 AND (SELECT mail_after>now()+interval '29 minutes' FROM price_alert_settings WHERE uid=2)`)
}

// TestPriceAlertDeliveryStops 先开启再关闭并立即恢复，旧代次、旧版本、封禁和超过 24 小时的提醒
// 都不发邮件。关闭邮件不影响用户继续查看站内记录。
func TestPriceAlertDeliveryStops(t *testing.T) {
	f := newAlertFixture(t)
	ctx := context.Background()
	f.request("ada", enableMail, 200)
	f.newPrice("north", 1000000, 10000000, true, false)
	skip := func() {
		t.Helper()
		err := f.sendPriceAlerts(ctx, func(string, string) error { t.Error("向已撤销、超期或版本失效的账号投递"); return nil })
		if err != nil {
			t.Fatal(err)
		}
	}
	f.request("ada", `{"enabled":true,"email":false,"revision":1}`, 200)
	skip()
	f.request("ada", `{"enabled":true,"email":true,"revision":2}`, 200)
	skip()
	f.newPrice("north", 1000000, 9000000, true, false)
	f.exec("UPDATE users SET banned=true WHERE id=2")
	skip()
	f.exec("UPDATE users SET banned=false WHERE id=2")
	f.exec("UPDATE price_alert_events SET created=now()-interval '25 hours'")
	skip()
	f.newPrice("north", 1000000, 8000000, true, false)
	f.newPrice("north", 1000000, 8000000, false, false)
	skip()
	f.check("撤销、超期和版本失效都不消耗邮件次数", `(SELECT count(*)=3 FROM price_alert_inbox WHERE uid=2 AND attempts=0)`)
	if len(f.request("ada", "", 200).Items) != 3 {
		t.Fatal("邮件停发不能删除站内记录")
	}
}

// TestPriceAlertDeliveryRetry 只重试明确失败的当前批次。到达上限后站内可用，后续批次不受损。
func TestPriceAlertDeliveryRetry(t *testing.T) {
	f := newAlertFixture(t)
	ctx := context.Background()
	f.request("ada", enableMail, 200)
	f.newPrice("north", 1000000, 10000000, true, false)
	n := 0
	send := func(string, string) error { n++; return errors.New("mock SMTP failure") }
	for i := 1; i <= 3; i++ {
		if err := f.sendPriceAlerts(ctx, send); err == nil || strings.Contains(err.Error(), "mock SMTP") {
			t.Fatal("失败应返回脱敏的投递错误")
		}
		if err := f.sendPriceAlerts(ctx, send); err != nil || n != i {
			t.Fatalf("冷却内错误重试，第 %d 次得到 %d 次调用，错误 %v", i, n, err)
		}
		f.exec("UPDATE price_alert_settings SET mail_after=now(); UPDATE price_alert_inbox SET next_attempt=now() WHERE next_attempt IS NOT NULL")
	}
	if err := f.sendPriceAlerts(ctx, send); err != nil || n != 3 {
		t.Fatal("失败批次超过三次仍被领取")
	}
	f.check("失败不阻断站内记录", `(SELECT count(*)=1 FROM price_alert_inbox WHERE attempts=3 AND next_attempt IS NULL)`)
	f.newPrice("north", 1000000, 9000000, true, false)
	if !f.local {
		t.Fatal("测试只能使用本地邮件替身")
	}
	if err := f.deliverPriceAlerts(ctx); err != nil {
		t.Fatal(err)
	}
	f.check("新批次仍可完成", `(SELECT count(*)=1 FROM price_alert_inbox WHERE attempts=1 AND next_attempt IS NULL)`)
	closed, cancel := context.WithCancel(ctx)
	cancel()
	done := make(chan struct{})
	go func() { defer close(done); f.runPriceAlerts(closed) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("服务取消后投递协程未退出")
	}
}
