// 排期由 PostgreSQL 持久化。每个实例可执行相同的恢复扫描；不依赖进程内计时器保存剩余时长。
// 调度只发布已核准的本地价格数据，不持有用户钱包，不访问上游或等待邮件服务。
package station

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/jackc/pgx/v5"
)

// 每轮最多核验 100 笔，限制重启时积压任务占用的数据库资源。
const listingBatchSize = 100

// listingCursor 对应排期索引的两列。同一时刻可有多笔报价到期，必须按编号区分。
// 只在本实例的扫描循环内保存，零值表示从头开始，不代表任何提案已经发布。
type listingCursor struct {
	EffectiveAt time.Time
	ID          int
}

// runListings 启动即补发到期的报价，后续每 15 秒复查。按轮串行避免同一实例堆积任务。
// 持续失败的记录保留在数据库，扫到队尾后再重试。重启丢弃游标即可从最早的排期恢复。
func (s *Server) runListings(ctx context.Context) {
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	var cursor listingCursor
	for ctx.Err() == nil {
		if err := s.applyDueListingPage(ctx, &cursor); err != nil && ctx.Err() == nil {
			log.Print("到期商家报价发布异常，请核对排期")
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// applyDueListings 独立执行一次从队首开始的补发，不改变后台循环或其他扫描者的位置。
func (s *Server) applyDueListings(ctx context.Context) error {
	return s.applyDueListingPage(ctx, &listingCursor{})
}

// dueListingPage 按数据库时钟和复合索引取下一页。其他实例随时可能发布或撤销排期，
// 故使用上次看到的时间与编号作开区间下界，避免前页记录消失时按行号翻页漏读。
func (s *Server) dueListingPage(ctx context.Context, after listingCursor) ([]listingCursor, error) {
	rows, err := s.db.Query(ctx, `SELECT effective_at,id FROM merchant_proposals
 WHERE status='scheduled' AND effective_at<=statement_timestamp() AND (effective_at,id)>($1,$2)
 AND EXISTS(SELECT FROM channels WHERE id='router' AND active)
 ORDER BY effective_at,id LIMIT $3`, after.EffectiveAt, after.ID, listingBatchSize)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[listingCursor])
}

// applyDueListingPage 每笔用独立事务复核。交易级咨询锁跳过其他进程已领取的编号，
// 崩溃时自动释放。最终防重依赖提案行状态和同事务写版本，游标只决定下轮扫描范围。
func (s *Server) applyDueListingPage(ctx context.Context, cursor *listingCursor) error {
	page, err := s.dueListingPage(ctx, *cursor)
	if err == nil && len(page) == 0 && cursor.ID != 0 {
		// 上一轮恰好读满最后一页，或剩余任务已被其他实例处理。本轮可直接从头重试。
		page, err = s.dueListingPage(ctx, listingCursor{})
	}
	if err != nil {
		return err
	}
	var failed error
	for _, candidate := range page {
		if err = ctx.Err(); err != nil {
			return err
		}
		id := candidate.ID
		item, cancel := context.WithTimeout(ctx, 5*time.Second)
		err = pgx.BeginFunc(item, s.db, func(tx pgx.Tx) error {
			var ok bool
			if err := tx.QueryRow(item, "SELECT pg_try_advisory_xact_lock(710825,$1::int)", id).Scan(&ok); err != nil {
				return err
			}
			if !ok {
				return nil
			}
			return s.processListing(item, tx, id, 0, nil)
		})
		cancel()
		if err != nil {
			failed = errors.Join(failed, err)
		}
	}
	// 即使整页写入失败也推进游标，后续报价仍能按期处理。读到短页说明已到队尾。
	*cursor = listingCursor{}
	if len(page) == listingBatchSize {
		*cursor = page[len(page)-1]
	}
	return failed
}
