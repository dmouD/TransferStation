// 低价提醒邮件从 PostgreSQL 收件箱领取。只发送固定摘要及站内链接，不写入商家自填内容、
// 顾客资料或密钥。发送沿用强制 STARTTLS 的 s.send，本地测试使用回环开发模式或注入替身。
package station

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// runPriceAlerts 在单独的后台协程串行执行。一次失败不妨碍定时发布或账务恢复，
// 关停时不再开始下一次领取。已开始的 SMTP 有 5 秒建连和 12 秒连接截止时间。
func (s *Server) runPriceAlerts(ctx context.Context) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for ctx.Err() == nil {
		if err := s.deliverPriceAlerts(ctx); err != nil && ctx.Err() == nil {
			log.Print("低价提醒邮件处理失败")
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// deliverPriceAlerts 使用服务端邮件配置，调用者无法指定收件人。每轮有独立的发送上限和过期清理。
func (s *Server) deliverPriceAlerts(ctx context.Context) error {
	return s.sendPriceAlerts(ctx, s.send)
}

// priceMail 固定一次领取的账号、设置代次和数据库租约。versions 仅包含本次最终符合条件的
// 价格编号。until 在准备提交后转为账号级冷却截止时间，防止旧发送者释放其他实例的领取。
type priceMail struct {
	uid, revision int
	until         time.Time
	address       string
	versions      []int
}

// claimPriceMail 领取账号但不消费邮件。进程在复核前退出时，队列在两分钟后自然恢复，
// 其他实例跳过该账号继续投递。退订后旧代次永久失效，解封后仍可投递封禁前未过期的同代邮件。
func (s *Server) claimPriceMail(ctx context.Context) (priceMail, error) {
	var m priceMail
	// 通道一次恢复多个型号时，收件箱可能只投完前几个事件。对刚领取的单个账号补齐
	// 同一设置代次、24 小时内至多一页待投记录，避免把本应合并的摘要拆到半小时之后。
	// 只写已确定的资格，游标仍由后台推进。并发读确认或投递不能重置尝试次数与已读状态。
	err := s.db.QueryRow(ctx, `WITH waiting AS (
 SELECT a.uid FROM price_alert_settings a JOIN users u ON u.id=a.uid
 WHERE a.email AND NOT u.banned AND a.mail_after<=now() AND EXISTS (
  SELECT FROM price_alert_inbox i JOIN price_alert_events e USING(price_id)
  WHERE i.uid=a.uid AND i.mail_revision=a.revision AND i.next_attempt<=now()
  AND e.created>now()-interval '24 hours'
 )
 ORDER BY a.mail_after,a.uid LIMIT 1 FOR NO KEY UPDATE OF a SKIP LOCKED
 ), claimed AS (
 UPDATE price_alert_settings a SET mail_after=now()+interval '2 minutes'
 FROM waiting w WHERE a.uid=w.uid RETURNING a.uid,a.revision,a.mail_after
 ), fill AS (
 INSERT INTO price_alert_inbox(uid,price_id,mail_revision,next_attempt)
 SELECT a.uid,p.price_id,p.mail_revision,p.created FROM claimed a CROSS JOIN LATERAL (`+pendingPriceAlerts+`) p
 WHERE p.mail_revision=a.revision AND p.created>now()-interval '24 hours'
 ORDER BY p.price_id LIMIT $1 ON CONFLICT DO NOTHING
 )
 SELECT uid,revision,mail_after FROM claimed`, fanoutPage).Scan(&m.uid, &m.revision, &m.until)
	return m, err
}

// preparePriceMail 发送前按领取标记复核身份、设置代次、24 小时时限和当前可售版本。
// 每个待发版本只判定一次，整批消费与 30 分钟冷却一起提交。提交后到 SMTP 返回前若进程
// 崩溃，外部结果不能确定，宁可漏发邮件也不重放，用户仍可在站内查询。
func (s *Server) preparePriceMail(ctx context.Context, m *priceMail) error {
	return s.db.QueryRow(ctx, localOffers+`, recipient AS (
 UPDATE price_alert_settings a SET mail_after=now()+interval '30 minutes' FROM users u
 WHERE a.uid=$3 AND a.revision=$4 AND a.mail_after=$5 AND a.mail_after>clock_timestamp()
 AND a.email AND u.id=a.uid AND NOT u.banned RETURNING u.email,a.uid,a.revision,a.mail_after
 ), due AS MATERIALIZED (
 SELECT i.uid,i.price_id,e.created>now()-interval '24 hours' AND `+alertIsCurrent+` AS eligible
 FROM recipient r JOIN price_alert_inbox i ON i.uid=r.uid JOIN price_alert_events e ON e.price_id=i.price_id
 JOIN model_prices p ON p.id=i.price_id WHERE i.mail_revision=r.revision AND i.next_attempt<=now()
 ), messages AS (
 UPDATE price_alert_inbox i SET next_attempt=NULL,attempts=i.attempts+d.eligible::integer
 FROM due d WHERE i.uid=d.uid AND i.price_id=d.price_id
 RETURNING i.price_id,d.eligible
 )
 SELECT r.email,r.mail_after,ARRAY(SELECT price_id FROM messages WHERE eligible)
 FROM recipient r`, s.legacyOfferProviders(), s.routes.origins, m.uid, m.revision, m.until).Scan(&m.address, &m.until, &m.versions)
}

// restorePriceMail 在关停时也给本地回写独立的短时限。明确未调用 SMTP 时撤销本轮次数与冷却，
// 明确拒绝则只重排未达到三次的记录。未知回执不能走此分支，且旧代次不得解除其他批次的冷却。
func (s *Server) restorePriceMail(ctx context.Context, m priceMail, unsent bool) error {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if unsent {
		_, err := s.db.Exec(cleanup, `WITH released AS (
 UPDATE price_alert_settings SET mail_after=now() WHERE uid=$1 AND mail_after=$2 RETURNING uid
 ) UPDATE price_alert_inbox i SET attempts=attempts-1,next_attempt=now() FROM released r
 WHERE i.uid=r.uid AND i.mail_revision=$3 AND i.price_id=ANY($4::int[]) AND i.attempts>0 AND i.next_attempt IS NULL`,
			m.uid, m.until, m.revision, m.versions)
		return err
	}
	_, err := s.db.Exec(cleanup, `UPDATE price_alert_inbox i SET next_attempt=now()+interval '30 minutes'
 FROM price_alert_settings a WHERE i.uid=$1 AND i.mail_revision=$2 AND i.price_id=ANY($3::int[])
 AND i.attempts<3 AND i.next_attempt IS NULL AND a.uid=i.uid AND a.revision=i.mail_revision AND a.email`,
		m.uid, m.revision, m.versions)
	return err
}

// submitPriceMail 在数据库事务外调用邮件服务。调用前取消可以确定尚未外发；调用后仅根据
// SMTP 结果处理，不能因本地上下文同时取消而重发。返回值区分单个收件失败与需要结束本轮的故障。
func (s *Server) submitPriceMail(ctx context.Context, m priceMail, send func(string, string) error) (failed bool, err error) {
	if len(m.versions) == 0 || ctx.Err() != nil {
		if err = s.restorePriceMail(ctx, m, true); err != nil {
			return false, err
		}
		return false, ctx.Err()
	}
	if !validEmail(m.address) {
		return true, nil
	}
	body := fmt.Sprintf("共有 %d 条新报价在上架时刷新了同型号的最低预留。实际扣费由真实用量决定。\r\n请在控制台的低价提醒中查看详情或关闭邮件提醒。\r\n%s/app/#alerts", len(m.versions), strings.TrimSuffix(s.origin, "/"))
	if err = send(m.address, body); err == nil {
		return false, nil
	}
	if errors.Is(err, errMailUnknown) {
		return true, nil
	}
	if errors.Is(err, errMailUnavailable) {
		return true, errors.Join(errMailUnavailable, s.restorePriceMail(ctx, m, false))
	}
	return true, s.restorePriceMail(ctx, m, false)
}

// sendPriceAlerts 每轮至多处理 20 个账号，单个收件失败不影响其他人，公共连接故障则结束本轮。
// 记录脱敏的批次错误，不把原始 SMTP 响应、地址或邮件正文写入日志。
func (s *Server) sendPriceAlerts(ctx context.Context, send func(string, string) error) error {
	if _, err := s.db.Exec(ctx, `DELETE FROM price_alert_events WHERE price_id IN (
 SELECT price_id FROM price_alert_events WHERE created<=now()-interval '30 days'
 ORDER BY created LIMIT 200 FOR UPDATE SKIP LOCKED)`); err != nil {
		return err
	}
	var failed bool
	for range 20 {
		if err := ctx.Err(); err != nil {
			return err
		}
		m, err := s.claimPriceMail(ctx)
		if errors.Is(err, pgx.ErrNoRows) {
			break
		}
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return errors.Join(ctx.Err(), s.restorePriceMail(ctx, m, true))
		}
		// 一旦开始数据库消费，等待确定的返回值，再决定是否撤回。关停不能截断语句回执而丢失批次编号。
		prepare, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		err = s.preparePriceMail(prepare, &m)
		cancel()
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		skipped, err := s.submitPriceMail(ctx, m, send)
		if err != nil {
			return err
		}
		failed = failed || skipped
	}
	if failed {
		return errors.New("部分低价提醒邮件未确认送达")
	}
	return nil
}
