// 后台任务可重复执行。资金恢复使用请求锁，个人提醒使用数据库领取标记，运营告警使用 Redis 冷却。
package station

import (
	"context"
	"fmt"
	"log"
	"os"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// recoverHolds 超过 7 分钟仍在途说明已越过网关超时；先转待核，满 30 分钟才释放。
// 查询不跨网络持锁，实际结算时再次核对状态，人工已处理的请求会被跳过。
func (s *Server) recoverHolds(ctx context.Context) error {
	_, err := s.db.Exec(ctx, "UPDATE requests SET state='review' WHERE state='pending' AND created<now()-interval '7 minutes'")
	if err != nil {
		return err
	}
	rows, err := s.rows(ctx, "SELECT id FROM requests WHERE state='review' AND created<now()-interval '30 minutes' ORDER BY created LIMIT 200")
	if err != nil {
		return err
	}
	for _, r := range rows {
		if err = s.finish(ctx, r["id"].(string), outcome{expired: true}, 0); err != nil {
			return err
		}
	}
	return nil
}

// requestAlerts 统计待核及近期异常请求，同一笔只计一次。正常交付且计量可信的截断不触发告警。
// 若用量缺失或越界，仍会因 review 计入，不能因已开始返回 200 而屏蔽资金异常。
func (s *Server) requestAlerts(ctx context.Context) (count, limit int, err error) {
	err = s.db.QueryRow(ctx, `SELECT (SELECT count(*) FROM requests
 WHERE state='review' OR (created>now()-interval '5 minutes' AND status>=429)),alert_count FROM settings`).Scan(&count, &limit)
	return
}

// sendOperationsAlert 聚合告警每半小时最多一封，不包含提示词或用户密钥。
// 发送失败仍保留冷却，避免多个实例同时向异常的邮件服务重试。
func (s *Server) sendOperationsAlert(ctx context.Context, send func(string, string) error) error {
	addr := os.Getenv("ALERT_EMAIL")
	if addr == "" {
		return nil
	}
	n, limit, err := s.requestAlerts(ctx)
	if err != nil {
		return err
	}
	var mismatches int
	if err = s.db.QueryRow(ctx, "SELECT coalesce((SELECT mismatches FROM account_checks ORDER BY day DESC LIMIT 1),0)").Scan(&mismatches); err != nil {
		return err
	}
	disk := lowDisk()
	if n >= limit || mismatches > 0 || disk {
		ok, e := s.cache.SetNX(ctx, "ts:alert", 1, 30*time.Minute).Result()
		if e != nil {
			return e
		}
		if ok && ctx.Err() == nil {
			return send(addr, fmt.Sprintf("近期异常请求 %d 条，钱包差异 %d 个，磁盘余量低于 10%% 为 %t，请检查运营后台与主机。", n, mismatches, disk))
		}
	}
	return nil
}

// Jobs 启动时即恢复遗留冻结。只删除过期的明细和认证数据，财务流水、价格版本和日汇总长期保留。
func (s *Server) Jobs(ctx context.Context) {
	s.runJobs(ctx, time.Minute, s.send)
}

// runJobs 将资金任务与两类通知分开调度。生产每分钟执行一轮，测试可以缩短周期并替换邮件投递。
func (s *Server) runJobs(ctx context.Context, interval time.Duration, send func(string, string) error) {
	// 报价排期、低价邮件和冻结恢复各自运行。慢 SMTP 不能推迟价格切换或资金核对。
	// 先取消任务再由主进程关闭数据库，避免在事务中途释放连接池。
	var workers sync.WaitGroup
	workers.Go(func() { s.runListings(ctx) })
	workers.Go(func() { s.runPriceFanout(ctx) })
	workers.Go(func() { s.runPriceAlerts(ctx) })
	// 单类通知串行执行，下一轮只在上一轮结束后开始。关停等待已提交的投递完成，
	// 取消后不再领取新邮件。仅记录任务类型，错误可能包含收件人等隐私信息。
	startNotification := func(name string, notify func(context.Context, func(string, string) error) error) {
		workers.Go(func() {
			tick := time.NewTicker(interval)
			defer tick.Stop()
			for ctx.Err() == nil {
				if err := notify(ctx, send); err != nil && ctx.Err() == nil {
					log.Printf("%s处理失败", name)
				}
				select {
				case <-ctx.Done():
					return
				case <-tick.C:
				}
			}
		})
	}
	startNotification("低余额提醒", s.sendBalanceAlerts)
	startNotification("运营告警", s.sendOperationsAlert)
	defer workers.Wait()
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		if s.recoverHolds(ctx) != nil && ctx.Err() == nil {
			log.Print("冻结恢复任务失败")
		}
		var checked bool
		if err := s.db.QueryRow(ctx, "SELECT EXISTS(SELECT FROM account_checks WHERE day=current_date)").Scan(&checked); err == nil && !checked {
			if n, e := s.checkWallets(ctx, 0); e != nil || n != 0 {
				log.Printf("每日钱包核验异常，差异数 %d", n)
			}
		}
		_, err := s.db.Exec(ctx, `DELETE FROM sessions WHERE expires<now();DELETE FROM email_codes WHERE expires<now();
 DELETE FROM response_bindings WHERE created<now()-interval '30 days';
 DELETE FROM requests WHERE created<now()-interval '30 days' AND state NOT IN ('pending','review')`)
		if err != nil && ctx.Err() == nil {
			log.Print("过期记录清理失败")
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// checkWallets 用同一条查询快照比对所有钱包的净流水、未结预留与密钥余额。
// 异常时只记录差异并告警，不自动改写历史资金。actor 为零表示定时任务，非零则审计手动核对。
func (s *Server) checkWallets(ctx context.Context, actor int) (int, error) {
	var count int
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `WITH ledger AS (
 SELECT uid,sum(amount) AS amount FROM wallet_transactions GROUP BY uid
 ), frozen AS (
 SELECT uid,sum(b.amount) AS amount FROM requests r JOIN billing_reservations b ON b.request_id=r.id
 WHERE r.state IN ('pending','review') GROUP BY uid
 ), keys AS (SELECT uid,sum(held) AS amount FROM api_keys GROUP BY uid)
 INSERT INTO account_checks(day,mismatches)
 SELECT current_date,count(*) FROM wallets w LEFT JOIN ledger l USING(uid) LEFT JOIN frozen f USING(uid) LEFT JOIN keys k USING(uid)
 WHERE w.balance<>coalesce(l.amount,0) OR w.held<>coalesce(f.amount,0) OR w.held<>coalesce(k.amount,0)
 ON CONFLICT(day) DO UPDATE SET checked=now(),mismatches=excluded.mismatches RETURNING mismatches`).Scan(&count)
		if err != nil {
			return err
		}
		if actor != 0 {
			return audit(ctx, tx, actor, "check", fmt.Sprintf("差异钱包 %d", count))
		}
		return nil
	})
	return count, err
}
