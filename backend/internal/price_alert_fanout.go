// 首售事件记录资格代次，收件箱由可重入的短事务分批填充。读接口在投递完成前也可看到
// 属于当前用户的待投事件，已读操作与后台任务使用同一个唯一键，不能重置阅读状态或重复排邮件。
package station

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/jackc/pgx/v5"
)

// fanoutPage 是每个事务最多处理的账号数。一轮最多八页，多个进程可各自处理不同事件。
const fanoutPage = 256

// pendingPriceAlerts 与后台按同一左闭右开区间判断资格。a 只能来自当前会话的提醒设置。
// 已提前标为已读的事件已有物理收件记录，游标经过前也不能再次展示。
const pendingPriceAlerts = `SELECT e.price_id,e.created,w.mail_revision
 FROM price_alert_events e JOIN price_alert_windows w ON w.uid=a.uid
 AND w.start_rev<=e.audience_rev AND (w.end_rev IS NULL OR w.end_rev>e.audience_rev)
 WHERE e.audience_rev IS NOT NULL AND e.fanout_after<a.uid AND e.created>now()-interval '30 days'
 AND NOT EXISTS(SELECT FROM price_alert_inbox x WHERE x.uid=a.uid AND x.price_id=e.price_id)`

// fanoutPricePage 将本页收件与推进游标放入一条原子语句。崩溃后未提交的整页可重做。
// 锁定事件时跳过其他实例，不占用型号或商家锁。邮件资格沿用发布时的代次，发送前仍须复核。
func (s *Server) fanoutPricePage(ctx context.Context) (bool, error) {
	var processed int
	// 在每个已领取事件的子查询里限定游标、排序和页长，让资格索引直接从下一人开始。
	// 若在外层连接后再限行，大目录的后几页可能逐批重读前面已经收过提醒的所有账号。
	err := s.db.QueryRow(ctx, `WITH event AS MATERIALIZED (
 SELECT price_id,created,audience_rev,fanout_after FROM price_alert_events
 WHERE audience_rev IS NOT NULL ORDER BY created,price_id LIMIT 1 FOR NO KEY UPDATE SKIP LOCKED
 ), batch AS MATERIALIZED (
 SELECT w.uid,w.mail_revision,e.price_id,e.created FROM event e CROSS JOIN LATERAL (
  SELECT uid,mail_revision FROM price_alert_windows
  WHERE uid>e.fanout_after AND start_rev<=e.audience_rev AND (end_rev IS NULL OR end_rev>e.audience_rev)
  ORDER BY uid LIMIT $1
 ) w WHERE e.created>now()-interval '30 days'
 ), received AS (
 INSERT INTO price_alert_inbox(uid,price_id,mail_revision,next_attempt)
 SELECT uid,price_id,mail_revision,CASE WHEN mail_revision IS NOT NULL THEN created END FROM batch
 ON CONFLICT DO NOTHING
 )
 UPDATE price_alert_events e SET fanout_after=coalesce((SELECT max(uid) FROM batch),e.fanout_after),
 audience_rev=CASE WHEN (SELECT count(*) FROM batch)=$1 THEN e.audience_rev END
 FROM event n WHERE e.price_id=n.price_id RETURNING e.price_id`, fanoutPage).Scan(&processed)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// fanoutPriceAlerts 清理早于最旧待投事件的关闭区间。资格变动需要写锁代次行，早于变动的
// 发布一定先提交，故清理不会删掉尚未提交事件需要的资格。无待投事件时所有已关闭区间均可清理。
func (s *Server) fanoutPriceAlerts(ctx context.Context) error {
	for range 8 {
		more, err := s.fanoutPricePage(ctx)
		if err != nil {
			return err
		}
		if !more {
			break
		}
	}
	_, err := s.db.Exec(ctx, `DELETE FROM price_alert_windows WHERE (uid,start_rev) IN (
 SELECT uid,start_rev FROM price_alert_windows WHERE end_rev<=coalesce(
 (SELECT min(audience_rev) FROM price_alert_events WHERE audience_rev IS NOT NULL),
 (SELECT revision FROM price_alert_clock)) ORDER BY end_rev LIMIT 512 FOR UPDATE SKIP LOCKED)`)
	return err
}

// runPriceFanout 与邮件、报价、冻结恢复分开执行。进程重启立即续投，数据库故障留待下一轮。
func (s *Server) runPriceFanout(ctx context.Context) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for ctx.Err() == nil {
		if err := s.fanoutPriceAlerts(ctx); err != nil && ctx.Err() == nil {
			log.Print("低价提醒投递失败")
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
