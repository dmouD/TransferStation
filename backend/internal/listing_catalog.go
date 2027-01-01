// 商家工作台与运营审核均从同一份提案展示列读取。平台价格、已生效商家报价和提案分别返回，
// 客户不能通过传入 provider 切换主体，采购条款、上游路由配置和其他申请人资料不进入结果。
package station

import (
	"context"
	"errors"
	"slices"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
)

// listingColumns 以提交时的两个不可变版本还原当时的原价与规格。零是旧缓存价的合法值，
// 从未上架由 current_id=0 表示。只列明允许分享的列，不随采购表增加字段而扩展响应。
const listingColumns = `SELECT p.id,p.application_id,a.provider,v.name,p.model,p.base_id,coalesce(p.current_id,0) AS current_id,
 p.kind,p.status,p.input,p.cached,p.output,coalesce(o.input,0) AS old_input,coalesce(o.cached,0) AS old_cached,
 coalesce(o.output,0) AS old_output,p.requires_review,p.delay_hours,p.base_compact,
 b.context_limit,b.output_limit,p.created,p.reviewed_at,p.effective_at,p.published_at,p.reason,p.price_id
 FROM merchant_proposals p JOIN merchant_applications a ON a.id=p.application_id
 JOIN providers v ON v.id=a.provider JOIN model_prices b ON b.id=p.base_id
 LEFT JOIN model_prices o ON o.id=p.current_id `

// listingRows 仅用于服务端固定查询。在同一事务中取得多组工作台数据时共用一个快照。
func listingRows(ctx context.Context, tx pgx.Tx, q string, args ...any) ([]map[string]any, error) {
	rows, err := tx.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToMap)
}

// listingDetails 在写入事务内回读最终状态，调用方仅在提交成功后向浏览器返回结果。
func listingDetails(ctx context.Context, tx pgx.Tx, id int) (map[string]any, error) {
	rows, err := tx.Query(ctx, listingColumns+"WHERE p.id=$1", id)
	if err != nil {
		return nil, err
	}
	return pgx.CollectExactlyOneRow(rows, pgx.RowToMap)
}

// merchantListings 读取当前获批主体的全部本地规格、已生效及下架报价、在途提案和历史分页。
// 同一快照避免排期切换的瞬间出现新版本与待发布版本重叠。没有上游探测、解密或扣费。
func (s *Server) merchantListings(c *gin.Context) error {
	offset, err := tableOffset(c, 50)
	if err != nil {
		return err
	}
	ctx := c.Request.Context()
	result := gin.H{}
	err = pgx.BeginTxFunc(ctx, s.db, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var owner listingOwner
		var name string
		var active, channelActive bool
		err := tx.QueryRow(ctx, `SELECT a.id,a.provider,v.name,v.active,(SELECT active FROM channels WHERE id='router') FROM merchant_applications a JOIN providers v ON v.id=a.provider
   JOIN users u ON a.uid=u.id WHERE a.uid=$1 AND a.status='approved' AND NOT u.admin AND NOT u.banned`, c.GetInt("uid")).
			Scan(&owner.ID, &owner.Provider, &name, &active, &channelActive)
		if errors.Is(err, pgx.ErrNoRows) {
			return fail(403, "商家资格尚未生效或已撤销")
		}
		if err != nil {
			return err
		}
		configured, err := s.hasProvider(ctx, tx, owner.Provider)
		if err != nil {
			return err
		}
		active = active && configured
		models, err := listingRows(ctx, tx, listingCatalog+" AND m.active AND ch.active ORDER BY p.model", owner.Provider, s.routes.origins, s.providerKeys[owner.Provider] != "")
		if err != nil {
			return err
		}
		offers, err := listingRows(ctx, tx, localOffers+`SELECT p.id,p.model,p.input,p.cached,p.output,p.compact,p.offered,p.created,b.id AS base_id,
   p.context_limit,p.output_limit,`+offerState+`
   FROM current_prices p JOIN current_prices b ON b.provider IS NULL AND b.model=p.model
   LEFT JOIN live s ON s.id=p.id WHERE p.provider=$3 ORDER BY p.model`, s.legacyOfferProviders(), s.routes.origins, owner.Provider)
		if err != nil {
			return err
		}
		pending, err := listingRows(ctx, tx, listingColumns+"WHERE p.application_id=$1 AND p.status IN ('pending','scheduled') ORDER BY p.id DESC", owner.ID)
		if err != nil {
			return err
		}
		history, err := listingRows(ctx, tx, listingColumns+"WHERE p.application_id=$1 AND p.status NOT IN ('pending','scheduled') ORDER BY p.id DESC LIMIT 51 OFFSET $2", owner.ID, offset)
		if err != nil {
			return err
		}
		result = gin.H{"provider": owner.Provider, "name": name, "application_id": owner.ID, "active": active, "channel_active": channelActive, "models": models,
			"offers": offers, "pending": pending, "history": history[:min(len(history), 50)], "more": len(history) > 50}
		return nil
	})
	if err != nil {
		return err
	}
	c.JSON(200, result)
	return nil
}

// adminListings 按审核状态翻页，默认只看需要人工判断的报价。商家与零售价均由存储的提案确定。
func (s *Server) adminListings(c *gin.Context) error {
	status := c.DefaultQuery("status", "pending")
	if !slices.Contains([]string{"pending", "scheduled", "published", "rejected", "withdrawn", "cancelled", "stale", "all"}, status) {
		return fail(400, "请检查审核状态")
	}
	offset, err := tableOffset(c, 50)
	if err != nil {
		return err
	}
	rows, err := s.rows(c, listingColumns+"WHERE ($1::text='all' OR p.status=$1) ORDER BY p.id DESC LIMIT 51 OFFSET $2", status, offset)
	if err != nil {
		return err
	}
	return s.withChannelStatus(c, gin.H{"items": rows[:min(len(rows), 50)], "more": len(rows) > 50})
}

// withChannelStatus 管理列表为空也要展示当前维护状态。提交不能信任这个只读提示，
// 审核和调度必须在各自事务内再次核验通道。
func (s *Server) withChannelStatus(c *gin.Context, result gin.H) error {
	var active bool
	if err := s.db.QueryRow(c.Request.Context(), "SELECT active FROM channels WHERE id='router'").Scan(&active); err != nil {
		return err
	}
	result["channel_active"] = active
	c.JSON(200, result)
	return nil
}
