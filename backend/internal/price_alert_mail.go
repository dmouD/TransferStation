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

// sendPriceAlerts 每轮处理至多 20 个账号。针对同一用户把 24 小时内到期的提醒合成一封，
// 连续失败时让出本轮，避免一台实例密集请求不可用的 SMTP。队列状态和冷却不依赖进程存活。
func (s *Server) sendPriceAlerts(ctx context.Context, send func(string, string) error) error {
	// 按批清理，CASCADE 只作用于提醒的收件记录。并行清理跳过其他实例已锁定的行。
	if _, err := s.db.Exec(ctx, `DELETE FROM price_alert_events WHERE price_id IN (
 SELECT price_id FROM price_alert_events WHERE created<=now()-interval '30 days'
 ORDER BY created LIMIT 200 FOR UPDATE SKIP LOCKED)`); err != nil {
		return err
	}
	for range 20 {
		if err := ctx.Err(); err != nil {
			return err
		}
		var uid, revision int
		var until time.Time
		// 一条语句完成竞争与领取。mail_after 是 30 分钟的账号级冷却，也是本次领取的标记。
		// 若此后但在领取正文前进程退出，未消费的收件记录在冷却结束后自动重新参与。
		err := s.db.QueryRow(ctx, `WITH waiting AS (
 SELECT a.uid FROM price_alert_settings a JOIN users u ON u.id=a.uid
 WHERE a.email AND NOT u.banned AND a.mail_after<=now() AND EXISTS (
  SELECT FROM price_alert_inbox i JOIN price_alert_events e USING(price_id)
  WHERE i.uid=a.uid AND i.mail_revision=a.revision AND i.next_attempt<=now()
  AND e.created>now()-interval '24 hours'
 )
 ORDER BY a.mail_after,a.uid LIMIT 1 FOR NO KEY UPDATE OF a SKIP LOCKED
) UPDATE price_alert_settings a SET mail_after=now()+interval '30 minutes'
 FROM waiting w WHERE a.uid=w.uid RETURNING a.uid,a.revision,a.mail_after`).Scan(&uid, &revision, &until)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		var address string
		var versions []int
		// 发送前重新核对本人设置代次、禁用状态、租约和真实在售版本。只消费本次符合条件的行，
		// 中途新增的提醒留给下轮。先提交消费再调用 SMTP，不持有任何数据库锁跨网络。
		// 若 SMTP 接受后进程意外退出，不自动重发这批结果未知的邮件，站内通知仍然可查。
		err = s.db.QueryRow(ctx, localOffers+`, recipient AS (
 SELECT u.email,a.uid,a.revision FROM price_alert_settings a JOIN users u ON u.id=a.uid
 WHERE a.uid=$3 AND a.revision=$4 AND a.mail_after=$5 AND a.mail_after>now()+interval '1 minute'
 AND a.email AND NOT u.banned FOR NO KEY UPDATE OF a
), due AS (
 SELECT i.uid,i.price_id,e.created>now()-interval '24 hours' AND EXISTS(
   SELECT FROM live p WHERE p.id=i.price_id
 ) AS eligible FROM recipient r JOIN price_alert_inbox i ON i.uid=r.uid
 JOIN price_alert_events e ON e.price_id=i.price_id
 WHERE i.mail_revision=r.revision AND i.next_attempt<=now()
), messages AS (
 UPDATE price_alert_inbox i SET next_attempt=NULL,attempts=i.attempts+d.eligible::integer
 FROM due d WHERE i.uid=d.uid AND i.price_id=d.price_id
 RETURNING i.price_id,d.eligible
)
 SELECT r.email, ARRAY(SELECT price_id FROM messages WHERE eligible)
 FROM recipient r`, s.legacyOfferProviders(), s.routes.origins, uid, revision, until).Scan(&address, &versions)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		if len(versions) == 0 {
			// 整批已过期或失效时没有尝试发送。只释放本次领取，新的有效版本无需额外等半小时。
			if _, err = s.db.Exec(ctx, "UPDATE price_alert_settings SET mail_after=now() WHERE uid=$1 AND revision=$2 AND mail_after=$3", uid, revision, until); err != nil {
				return err
			}
			continue
		}
		if !validEmail(address) {
			continue
		}
		if err = ctx.Err(); err != nil {
			return err
		}
		body := fmt.Sprintf("共有 %d 条新报价在上架时刷新了同型号的最低预留。实际扣费由真实用量决定。\r\n请在控制台的低价提醒中查看详情或关闭邮件提醒。\r\n%s/app/#alerts", len(versions), strings.TrimSuffix(s.origin, "/"))
		if send(address, body) != nil {
			// 仅在明确返回发送错误时重新排队。一次首发、两次重试，始终受账号级冷却和开关代次约束。
			if _, err = s.db.Exec(ctx, `UPDATE price_alert_inbox SET next_attempt=now()+interval '30 minutes'
 WHERE uid=$1 AND mail_revision=$2 AND price_id=ANY($3::int[]) AND attempts<3`, uid, revision, versions); err != nil {
				return err
			}
			return errors.New("低价提醒邮件暂时无法发送")
		}
	}
	return nil
}
