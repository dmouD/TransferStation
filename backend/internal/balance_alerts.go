// 低余额提醒由各实例从 PostgreSQL 竞争领取。只读钱包和流水，不跨外部投递持有事务。
package station

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// sendBalanceAlerts 每次跌破阈值最多提醒一次，未入账、禁用及阈值为零的账号不提醒。
// 每轮逐个领取至多 20 人，单个收件人被拒绝不应阻塞其他到期提醒。
func (s *Server) sendBalanceAlerts(ctx context.Context, send func(string, string) error) error {
	// 余额恢复时同时清除已提醒标记和旧租约。并发阈值变更或另一实例占用的行留到下轮，
	// 旧发送者即使随后返回失败，也不能回写已重置的提醒状态。
	if _, err := s.db.Exec(ctx, `WITH recovered AS (
 SELECT u.id FROM users u JOIN wallets w ON w.uid=u.id
 WHERE (u.reminded OR u.balance_notice_after<>'-infinity') AND w.balance>=u.low_balance
 FOR NO KEY UPDATE OF u SKIP LOCKED
) UPDATE users u SET reminded=false,balance_notice_after='-infinity'
 FROM recovered r WHERE u.id=r.id`); err != nil {
		return err
	}
	var failed error
	// 多个慢 SMTP 调用可能跨过一分钟的冷却，本轮已领过的账号仍须留到下一轮。
	claimed := make([]int, 0, 20)
	for range 20 {
		if err := ctx.Err(); err != nil {
			return err
		}
		var uid int
		var until time.Time
		// 用同一条语句选人并领取，先按可领取时间、再按用户编号排序。若领取后进程
		// 在提交发送标记前退出，其他实例在一分钟后可重新领取，不依赖原进程回收。
		err := s.db.QueryRow(ctx, `WITH candidate AS (
 SELECT u.id FROM users u JOIN wallets w ON w.uid=u.id
 WHERE NOT u.reminded AND NOT u.banned AND u.low_balance>0 AND u.balance_notice_after<=now()
 AND u.id<>ALL($1::int[]) AND w.balance<u.low_balance
 AND EXISTS(SELECT FROM wallet_transactions t WHERE t.uid=u.id AND t.amount>0)
 ORDER BY u.balance_notice_after,u.id LIMIT 1 FOR NO KEY UPDATE OF u SKIP LOCKED
) UPDATE users u SET balance_notice_after=now()+interval '1 minute'
 FROM candidate c WHERE u.id=c.id RETURNING u.id,u.balance_notice_after`, claimed).Scan(&uid, &until)
		if errors.Is(err, pgx.ErrNoRows) {
			break
		}
		if err != nil {
			return err
		}
		claimed = append(claimed, uid)
		// 发送前以本次租约再次核对阈值、封禁和余额。正向入账是不可覆盖的历史流水。
		// 先提交已提醒标记，才调用 SMTP。发送中崩溃或提交后未得到明确回执时，保留
		// 标记防止多实例重复发送。此窗口内进程退出可能漏发，不影响钱包和解冻恢复。
		var address string
		err = s.db.QueryRow(ctx, `UPDATE users u SET reminded=true FROM wallets w
 WHERE u.id=$1 AND u.balance_notice_after=$2 AND u.balance_notice_after>now()
 AND NOT u.reminded AND NOT u.banned AND w.uid=u.id AND w.balance<u.low_balance
 RETURNING u.email`, uid, until).Scan(&address)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		if err = ctx.Err(); err == nil {
			err = send(address, "您的账户余额已低于提醒阈值，请登录控制台查看。")
		}
		if err == nil {
			continue
		}
		failed = err
		if errors.Is(err, errMailUnknown) {
			continue
		}
		// 仅未提交或被明确拒绝的邮件可重试。用同一租约有条件撤销标记，至少冷却一分钟。
		// 若关停发生在发送中，允许本条回写再用三秒，禁止继续领取下一个收件人。
		write, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		_, err = s.db.Exec(write, `UPDATE users SET reminded=false,balance_notice_after=now()+interval '1 minute'
 WHERE id=$1 AND reminded AND balance_notice_after=$2`, uid, until)
		cancel()
		if err != nil {
			return err
		}
		if errors.Is(failed, errMailUnavailable) {
			return errMailUnavailable
		}
	}
	return failed
}
