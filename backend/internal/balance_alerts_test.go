// 低余额邮件与聚合告警只用进程内替身。真实 PostgreSQL 验证领取、关停及解冻，
// SMTP 仅模拟 DATA 写入和最终回执，不连接外部服务或发送邮件。
package station

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/textproto"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"transferstation/internal/wire"
)

// dataReply 模拟 SMTP 库交出的 DATA 写入器，分别控制正文失败与结束符之后的回执。
type dataReply struct {
	writeErr, closeErr error
	closed             bool
}

// Write 只记录是否成功写入，不存储邮件内容。
func (w *dataReply) Write(p []byte) (int, error) {
	if w.writeErr != nil {
		return 0, w.writeErr
	}
	return len(p), nil
}

// Close 标记提交并模拟最后一条 SMTP 响应。
func (w *dataReply) Close() error {
	w.closed = true
	return w.closeErr
}

// TestSubmitMailReceipt 只有结束符之后的不明回执才可能已投递，正文写失败不能提交半封邮件。
func TestSubmitMailReceipt(t *testing.T) {
	temporary := &textproto.Error{Code: 451}
	permanent := fmt.Errorf("模拟 SMTP 拒绝 %w", &textproto.Error{Code: 550})
	for _, tc := range []struct {
		name               string
		write, close, want error
	}{
		{"正文断开", io.ErrUnexpectedEOF, nil, io.ErrUnexpectedEOF},
		{"明确接收", nil, nil, nil},
		{"临时拒绝", nil, temporary, temporary},
		{"永久拒绝", nil, permanent, permanent},
		{"最终断开", nil, io.ErrUnexpectedEOF, errMailUnknown},
		{"意外状态", nil, &textproto.Error{Code: 354}, errMailUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := &dataReply{writeErr: tc.write, closeErr: tc.close}
			got := submitMail(w, "from@example.test", "to@example.test", "测试")
			if !errors.Is(got, tc.want) || w.closed != (tc.write == nil) {
				t.Fatalf("提交状态错误，得到 %v，期望 %v，已关闭 %t", got, tc.want, w.closed)
			}
		})
	}
}

// balanceFixture 为两个客户各记一笔正向流水。其余账号没有入账，即使余额为零也不应收信。
func balanceFixture(t *testing.T) *alertFixture {
	t.Helper()
	f := newAlertFixture(t)
	f.exec(`UPDATE wallets SET balance=100 WHERE uid IN (2,3);
 INSERT INTO wallet_transactions(uid,kind,amount,balance,held,reference)
 SELECT uid,'adjust',100,100,0,'credit-'||uid FROM wallets WHERE uid IN (2,3)`)
	return f
}

// TestBalanceAlertsClaim 多实例不能重复领取。未到期租约模拟进程在第一步后崩溃，
// 到期后可恢复处理。投递期间同一用户和钱包仍可立即加锁。
func TestBalanceAlertsClaim(t *testing.T) {
	f := balanceFixture(t)
	ctx := context.Background()
	f.exec(`UPDATE users SET balance_notice_after=now()+interval '1 minute' WHERE id=2`)
	var ada, bob atomic.Int32
	send := func(to, _ string) error {
		switch to {
		case "ada@example.test":
			ada.Add(1)
		case "bob@example.test":
			bob.Add(1)
		default:
			t.Error("无入账用户意外收到提醒")
		}
		if _, err := f.db.Exec(ctx, `SELECT FROM users u JOIN wallets w ON w.uid=u.id WHERE u.email=$1 FOR UPDATE NOWAIT`, to); err != nil {
			t.Error("发送仍占用账户或钱包行锁", err)
		}
		return nil
	}
	var workers sync.WaitGroup
	for range 8 {
		workers.Go(func() {
			if err := f.sendBalanceAlerts(ctx, send); err != nil {
				t.Error(err)
			}
		})
	}
	workers.Wait()
	if ada.Load() != 0 || bob.Load() != 1 {
		t.Fatalf("多实例或未到期租约重复投递，收到 %d、%d 次", ada.Load(), bob.Load())
	}
	f.exec(`UPDATE users SET balance_notice_after=now()-interval '1 second' WHERE id=2`)
	if err := f.sendBalanceAlerts(ctx, send); err != nil || ada.Load() != 1 || bob.Load() != 1 {
		t.Fatalf("租约到期未正确续投，收到 %d、%d 次，错误 %v", ada.Load(), bob.Load(), err)
	}
	f.exec(`UPDATE wallets SET balance=5000000 WHERE uid=2;
 INSERT INTO wallet_transactions(uid,kind,amount,balance,held,reference) VALUES(2,'adjust',4999900,5000000,0,'recovered')`)
	if err := f.sendBalanceAlerts(ctx, send); err != nil {
		t.Fatal(err)
	}
	f.check("余额恰好恢复阈值后重置提醒", `(SELECT NOT reminded AND balance_notice_after='-infinity' FROM users WHERE id=2)`)
	f.exec(`UPDATE wallets SET balance=4999999 WHERE uid=2;
 INSERT INTO wallet_transactions(uid,kind,amount,balance,held,reference) VALUES(2,'adjust',-1,4999999,0,'below-again')`)
	if err := f.sendBalanceAlerts(ctx, send); err != nil || ada.Load() != 2 || bob.Load() != 1 {
		t.Fatalf("再次跌破阈值未正确提醒，累计 %d、%d 次，错误 %v", ada.Load(), bob.Load(), err)
	}
}

// TestBalanceAlertsFailures 明确拒绝只让该账号进入冷却，未知结果不可重发。
// 阈值修改使旧租约失效，即使此时旧的发送才返回失败也不能覆盖新设置。
func TestBalanceAlertsFailures(t *testing.T) {
	f := balanceFixture(t)
	ctx := context.Background()
	rejected := errors.New("模拟拒收")
	calls := 0
	err := f.sendBalanceAlerts(ctx, func(to, _ string) error {
		calls++
		if to == "ada@example.test" {
			return rejected
		}
		return errMailUnknown
	})
	if !errors.Is(err, errMailUnknown) || calls != 2 {
		t.Fatalf("明确失败阻塞了其他账号或未知回执未报告，投递 %d 次，错误 %v", calls, err)
	}
	f.check("明确失败冷却，未知回执保留标记", `(SELECT NOT reminded AND balance_notice_after>now() FROM users WHERE id=2)
 AND (SELECT reminded FROM users WHERE id=3)`)
	f.exec(`UPDATE users SET balance_notice_after=now()-interval '1 second' WHERE id IN (2,3)`)
	err = f.sendBalanceAlerts(ctx, func(to, _ string) error {
		calls++
		if to != "ada@example.test" {
			t.Error("重发了结果未知的邮件")
		}
		// 新阈值仍高于余额，旧标记失效后本轮也不能立即再给同一用户发送。
		w := call(f.h, "/api/account/preferences", "ada", `{"amount":200}`)
		if w.Code != 200 {
			t.Fatalf("发送时重新设置阈值返回 %d", w.Code)
		}
		return rejected
	})
	if !errors.Is(err, rejected) || calls != 3 {
		t.Fatalf("到期重试异常，累计 %d 次，错误 %v", calls, err)
	}
	f.check("旧失败不能重置新阈值的租约", `(SELECT low_balance=200 AND NOT reminded AND balance_notice_after='-infinity' FROM users WHERE id=2)`)
}

// TestBalanceAlertsSkipLocked 第一名正被另一实例封禁，后续账号不能被行锁阻塞，
// 事务结束后也不得继续向已封禁的账号投递。阈值为零同样不会发信。
func TestBalanceAlertsSkipLocked(t *testing.T) {
	f := balanceFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tx, err := f.db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `UPDATE users SET banned=true WHERE id=2`); err != nil {
		t.Fatal(err)
	}
	calls := 0
	send := func(to, _ string) error {
		calls++
		if to != "bob@example.test" {
			t.Error("向锁定或禁用的账号发信")
		}
		return nil
	}
	if err := f.sendBalanceAlerts(ctx, send); err != nil || calls != 1 {
		t.Fatalf("未跳过被锁定的账号，投递 %d 次，错误 %v", calls, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	f.exec("UPDATE users SET low_balance=0,reminded=false WHERE id=3")
	if err := f.sendBalanceAlerts(ctx, send); err != nil || calls != 1 {
		t.Fatalf("应跳过已封禁和阈值为零的账号，累计投递 %d 次，错误 %v", calls, err)
	}
}

// TestBalanceAlertsCancel 关闭时已经发出的明确失败可写回，后续账号不得被领取。
func TestBalanceAlertsCancel(t *testing.T) {
	f := balanceFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	calls := 0
	err := f.sendBalanceAlerts(ctx, func(string, string) error {
		calls++
		cancel()
		return io.ErrClosedPipe
	})
	if !errors.Is(err, context.Canceled) || calls != 1 {
		t.Fatalf("取消后仍继续发送，投递 %d 次，错误 %v", calls, err)
	}
	f.check("已领取账号恢复可重试，下一人仍等待", `(SELECT NOT reminded AND balance_notice_after>now() FROM users WHERE id=2)
 AND (SELECT NOT reminded AND balance_notice_after='-infinity' FROM users WHERE id=3)`)
}

// TestSlowBalanceMailDoesNotDelayRecovery 模拟一个已预扣但最终用量超界的请求。
// 待邮件进入阻塞后才把待核记录移到超时窗口外，确保验证的是下一轮自动解冻。
func TestSlowBalanceMailDoesNotDelayRecovery(t *testing.T) {
	var up limitedUpstream
	d := newDispatchFixture(t, up.serve)
	key := d.key(false, "")
	d.configureWire("main", "station", wire.Responses, 0)
	up.body.Store(strings.Replace(limitedAnswer(wire.Responses, true), `"output_tokens":10`, `"output_tokens":18`, 1))
	w := d.must(wire.Responses.Path(), key, exampleCall(wire.Responses, true), 200)
	id := w.Header().Get("X-Request-Id")
	d.check(`(SELECT state='review' FROM requests WHERE id=$1) AND (SELECT held>0 FROM wallets WHERE uid=802)`, id)
	d.exec("UPDATE users SET low_balance=10000000 WHERE id=802")
	ctx, cancel := context.WithCancel(context.Background())
	started, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		d.s.runJobs(ctx, 30*time.Millisecond, func(string, string) error {
			close(started)
			<-release
			return nil
		})
	}()
	defer func() {
		cancel()
		close(release)
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("关停后仍有后台任务未退出")
		}
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("模拟邮件未进入等待")
	}
	d.exec("UPDATE requests SET created=now()-interval '31 minutes' WHERE id=$1", id)
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		var finished bool
		if err := d.s.db.QueryRow(ctx, `SELECT (SELECT state='loss' FROM requests WHERE id=$1)
 AND (SELECT held=0 FROM wallets WHERE uid=802) AND (SELECT count(*)=1 FROM wallet_transactions WHERE reference=$1 AND kind='loss')`, id).Scan(&finished); err != nil {
			t.Fatal(err)
		}
		if finished {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("邮件阻塞期间未按时释放超期冻结")
}
