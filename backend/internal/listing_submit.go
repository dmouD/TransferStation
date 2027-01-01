// 商家端只允许创建、预览和撤回自己的提案。客户确认的原报价与平台版本失效时要求重新预览，
// 不在后台悄悄改用另一套报价。只有发布事务能写入不可变价格版本并产生新低价提醒。
package station

import (
	"context"
	"fmt"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
)

// registerListings 将客户会话和管理会话分开。管理端只能审核既存提案，不接收替代零售价。
func (s *Server) registerListings(u, a *gin.RouterGroup) {
	u.GET("/merchant/listings", respond(s.merchantListings))
	u.POST("/merchant/listings/preview", respond(s.proposeListing(true)))
	u.POST("/merchant/listings/submit", respond(s.proposeListing(false)))
	u.POST("/merchant/listings/withdraw", respond(s.withdrawListing))
	a.GET("/listings", respond(s.adminListings))
	a.POST("/listings/review", respond(s.reviewListing))
}

// proposeListing 预览使用数据库只读事务，禁止写入价格、排期、审计或提醒。提交重新获取
// 每个锁并计算同一规则，不依赖浏览器保存的草稿。所有写入提交后才把新状态返回给客户。
func (s *Server) proposeListing(preview bool) handler {
	return func(c *gin.Context) error {
		var b listingInput
		if err := read(c, &b); err != nil {
			return err
		}
		if err := b.validate(); err != nil {
			return err
		}
		uid, ctx := c.GetInt("uid"), c.Request.Context()
		options := pgx.TxOptions{}
		if preview {
			if err := s.controlLimit(c, "listing-preview", 60); err != nil {
				return err
			}
			options = pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
		} else {
			// 单独保留下架额度，防止调价操作耗尽配额后，商家无法及时停止销售。
			scope := "listing-submit"
			if !*b.Active {
				scope = "listing-delist"
			}
			if err := s.controlLimit(c, scope, 20); err != nil {
				return err
			}
		}
		var result map[string]any
		err := pgx.BeginTxFunc(ctx, s.db, options, func(tx pgx.Tx) error {
			owner, err := readListingOwner(ctx, tx, b.ApplicationID, uid, !preview)
			if err != nil {
				return err
			}
			st, err := s.readListingState(ctx, tx, owner, b.Model, !preview)
			if err != nil {
				return err
			}
			if *b.Active && !st.channelActive {
				return fail(409, "全局通道已暂停，恢复后再预览或提交报价")
			}
			var pending bool
			if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM merchant_proposals WHERE application_id=$1 AND model=$2
    AND status IN ('pending','scheduled'))`, owner.ID, b.Model).Scan(&pending); err != nil {
				return err
			}
			if pending {
				return fail(409, "当前型号已有待审核或待生效的报价，请先撤回")
			}
			plan, err := st.buildListingPlan(b)
			if err != nil {
				return err
			}
			if preview {
				result = plan.preview(owner, st)
				return nil
			}
			id, err := plan.submit(ctx, tx, owner, st)
			if err != nil {
				return err
			}
			if !plan.review && plan.delay == 0 {
				if err = s.publishListing(ctx, tx, id, uid, plan.price); err != nil {
					return err
				}
			}
			result, err = listingDetails(ctx, tx, id)
			return err
		})
		if err != nil {
			return err
		}
		c.JSON(200, gin.H{"proposal": result})
		return nil
	}
}

// submit 即时发布的提案只在本事务内短暂处于 scheduled。审核类在通过前没有生效时间，
// 未超阈值的涨价从提交开始计时。以同一个数据库时间点为准，避免多个实例的本机时钟差异。
func (plan listingPlan) submit(ctx context.Context, tx pgx.Tx, owner listingOwner, st listingState) (int, error) {
	var id int
	b := plan.price
	err := tx.QueryRow(ctx, `WITH moment AS MATERIALIZED (SELECT clock_timestamp() AS t)
  INSERT INTO merchant_proposals(application_id,model,base_id,base_compact,current_id,kind,input,cached,output,requires_review,delay_hours,status,created,effective_at)
  SELECT $1,$2,$3,$4,nullif($5::int,0),$6,$7,$8,$9,$10,$11::smallint,
   CASE WHEN $10::boolean THEN 'pending' ELSE 'scheduled' END,t,
   CASE WHEN NOT $10 THEN t+$11::smallint*interval '1 hour' END FROM moment RETURNING id`,
		owner.ID, b.Model, st.baseID, st.compact, st.old.ID, plan.kind, b.Input, b.Cached, b.Output, plan.review, plan.delay).Scan(&id)
	if err != nil {
		return 0, err
	}
	target := fmt.Sprintf("%s/%s proposal=%d application=%d kind=%s", b.Provider, b.Model, id, owner.ID, plan.kind)
	return id, audit(ctx, tx, owner.UID, "listing_submit", target)
}

// publishListing 调用时已取得型号写锁和本提案的排他锁。旧状态或提前执行都让整个事务回滚，
// 新版本、低价事件、状态变化和审计不可分割。已冻结的旧账单不参与此次修改。
func (s *Server) publishListing(ctx context.Context, tx pgx.Tx, id, actor int, b adminInput) error {
	version, err := s.publishPriceVersion(ctx, tx, b)
	if err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `UPDATE merchant_proposals SET status='published',price_id=$2,published_at=clock_timestamp()
  WHERE id=$1 AND status='scheduled' AND effective_at<=clock_timestamp() AND price_id IS NULL`, id, version)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return fail(409, "报价未到生效时间或已处理")
	}
	return audit(ctx, tx, actor, "listing_publish", fmt.Sprintf("%s/%s proposal=%d v%d", b.Provider, b.Model, id, version))
}

// withdrawListing 只能撤回当前授权代次下自己的未生效提案，结果已发布时提示重新读取。
// 与定时执行者争用同一提案行，先提交的一方决定是否会出现价格版本。
func (s *Server) withdrawListing(c *gin.Context) error {
	var input struct {
		ID int `json:"id"`
	}
	if err := read(c, &input); err != nil {
		return err
	}
	if !validListingID(input.ID) {
		return fail(400, "请指定有效的报价提案")
	}
	if err := s.controlLimit(c, "listing-withdraw", 30); err != nil {
		return err
	}
	ctx, uid := c.Request.Context(), c.GetInt("uid")
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var appID int
		// 登录检查与写事务间可能已经发生封禁。在锁提案前与审批一样锁定授权代次和用户，
		// 等候封禁提交后按新资格重新判断，不能覆盖封禁事务已写入的失效原因。
		if err := tx.QueryRow(ctx, `SELECT a.id FROM merchant_applications a JOIN merchant_proposals p ON p.application_id=a.id
   JOIN users u ON u.id=a.uid WHERE p.id=$1 AND a.uid=$2 AND a.status='approved'
   AND NOT u.banned AND NOT u.admin FOR SHARE OF a,u`, input.ID, uid).Scan(&appID); err != nil {
			return err
		}
		return closeProposal(ctx, tx, input.ID, uid, "withdrawn", "商家撤回")
	})
}
