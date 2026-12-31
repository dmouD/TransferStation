// 低价提醒只比较公开在售的报价版本。站内收件与新价生效同事务，邮件任务另行领取，
// 不修改商家订阅、密钥策略、钱包或历史价格，也不向供应商做实时探测。
package station

import (
	"context"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
)

// recordPriceAlert 由已锁定型号的发布事务在写入真实生效版本后调用。平台价始终参与比较。
// 除其他商家外，再取本商家同规格最近一次在售的报价，跳过下架记录，防止反复上架同价刷提醒。
// 计费沿用 maximumFee，先合计整笔再向上取整到人民币微元，只有严格低于所有基线才触发。
func (s *Server) recordPriceAlert(ctx context.Context, tx pgx.Tx, version int) error {
	// 先按主键取型号，只为这个型号物化候选，避免发布一条报价时扫描所有商家所有型号。
	rows, err := tx.Query(ctx, localOffers+`, candidates AS MATERIALIZED (
 SELECT * FROM live WHERE model=(SELECT model FROM model_prices WHERE id=$3)
), published AS (
 SELECT * FROM candidates WHERE id=$3
), baseline AS (
 SELECT p.id,p.input,p.output,p.context_limit,p.output_limit
 FROM current_prices p WHERE p.provider IS NULL AND p.model=(SELECT model FROM published)
 UNION ALL
 SELECT p.id,p.input,p.output,p.context_limit,p.output_limit
 FROM candidates p WHERE EXISTS (SELECT FROM published)
 UNION ALL (
 SELECT p.id,p.input,p.output,p.context_limit,p.output_limit
 FROM model_prices p JOIN published n ON p.provider=n.provider AND p.model=n.model
 WHERE p.offered AND p.id<n.id AND p.context_limit=n.context_limit AND p.output_limit=n.output_limit
 ORDER BY p.id DESC LIMIT 1
 ))
 SELECT * FROM baseline`, s.legacyOfferProviders(), s.routes.origins, version)
	if err != nil {
		return err
	}
	defer rows.Close()
	var reserve, previous int64
	for rows.Next() {
		var p price
		if err = rows.Scan(&p.ID, &p.Input, &p.Output, &p.ContextLimit, &p.OutputLimit); err != nil {
			return err
		}
		amount, err := p.maximumFee(p.OutputLimit, 10000)
		if err != nil {
			return err
		}
		if p.ID == version {
			reserve = amount
		} else if previous == 0 || amount < previous {
			previous = amount
		}
	}
	if err = rows.Err(); err != nil {
		return err
	}
	if reserve == 0 || reserve >= previous {
		return nil
	}
	// 唯一版本成功落库才有 RETURNING 行。重复处理不能给后开启的账号补发。
	// 收件人只取本语句快照，禁用账号无收件记录；即使发布回滚也不会残留外发邮件。
	_, err = tx.Exec(ctx, `WITH posted AS (
 INSERT INTO price_alert_events(price_id,name,reserve,previous)
 SELECT p.id,v.name,$2,$3 FROM model_prices p JOIN providers v ON p.provider=v.id WHERE p.id=$1
 ON CONFLICT DO NOTHING RETURNING price_id,created
)
 INSERT INTO price_alert_inbox(uid,price_id,mail_revision,next_attempt)
 SELECT a.uid,e.price_id,CASE WHEN a.email THEN a.revision END,CASE WHEN a.email THEN e.created END
 FROM posted e CROSS JOIN price_alert_settings a JOIN users u ON u.id=a.uid
 WHERE a.enabled AND NOT u.banned`, version, reserve, previous)
	return err
}

// priceAlerts 只读当前会话的收件箱。开关与记录使用同一快照；关闭后仍可查已收历史。
// current 仅说明该报价版本仍在售，既不保证实时可调用，也不能据此断言它仍是最低价。
func (s *Server) priceAlerts(c *gin.Context) error {
	uid := c.GetInt("uid")
	rows, err := s.rows(c, localOffers+`
 SELECT coalesce(a.enabled,false) AS enabled,coalesce(a.email,false) AS email,coalesce(a.revision,0) AS revision,
 r.price_id,r.name,r.reserve,r.previous,r.created,r.unread,p.model,p.provider,p.context_limit,p.output_limit,
 EXISTS (SELECT FROM live WHERE id=r.price_id) AS current
 FROM (SELECT $3::integer AS uid) u LEFT JOIN price_alert_settings a ON a.uid=u.uid
 LEFT JOIN LATERAL (
   SELECT e.*, i.read_at IS NULL AS unread FROM price_alert_inbox i JOIN price_alert_events e USING(price_id)
   WHERE i.uid=u.uid AND e.created>now()-interval '30 days'
   ORDER BY e.created DESC,e.price_id DESC LIMIT 50
 ) r ON true LEFT JOIN model_prices p ON p.id=r.price_id
 ORDER BY r.created DESC,r.price_id DESC`, s.legacyOfferProviders(), s.routes.origins, uid)
	if err != nil {
		return err
	}
	// 即使没有设置或历史，左连接也返回一行默认开关；占位行不能变成零价提醒。
	result := gin.H{"enabled": rows[0]["enabled"], "email": rows[0]["email"], "revision": rows[0]["revision"]}
	if rows[0]["price_id"] == nil {
		rows = rows[:0]
	}
	for _, row := range rows {
		delete(row, "enabled")
		delete(row, "email")
		delete(row, "revision")
	}
	result["items"] = rows
	c.JSON(200, result)
	return nil
}

// alertFlags 只读本人的开关和未读状态。未开启的账号不显示红点；已过期的记录在
// 后台物理清理前也不会再次出现。使用未读部分索引，不在账户入口加载价格或邮件内容。
const alertFlags = `coalesce(a.enabled,false) AS alerts_enabled,
 coalesce(a.enabled,false) AND EXISTS (
  SELECT FROM price_alert_inbox i JOIN price_alert_events e USING(price_id)
  WHERE i.uid=$1 AND i.read_at IS NULL AND e.created>now()-interval '30 days'
 ) AS alerts_unread`

// priceAlertStatus 供已开启站内提醒的工作区做轻量复查，不查销售目录或上游。
func (s *Server) priceAlertStatus(c *gin.Context) error {
	rows, err := s.rows(c, `SELECT `+alertFlags+` FROM (SELECT $1::int AS uid) u LEFT JOIN price_alert_settings a USING(uid)`, c.GetInt("uid"))
	if err != nil {
		return err
	}
	c.JSON(200, rows[0])
	return nil
}

// readPriceAlerts 只确认本人已收的那一版及更早的记录。时间与编号共同确定顺序，
// 避免查看页面后新到的消息一并被确认。重复点击、无权属或已过期均不修改其他记录，
// 响应为本人的最新收件箱，不影响设置代次、邮件冷却、采购或商家订阅。
func (s *Server) readPriceAlerts(c *gin.Context) error {
	var b struct {
		PriceID int `json:"price_id"`
	}
	if err := read(c, &b); err != nil {
		return err
	}
	if !validListingID(b.PriceID) {
		return fail(400, "请指定当前提醒版本")
	}
	_, err := s.db.Exec(c, `WITH last_seen AS (
 SELECT e.created,e.price_id FROM price_alert_inbox i JOIN price_alert_events e USING(price_id)
 WHERE i.uid=$1 AND i.price_id=$2 AND e.created>now()-interval '30 days'
 )
 UPDATE price_alert_inbox i SET read_at=now()
 FROM price_alert_events e, last_seen seen
 WHERE i.uid=$1 AND i.price_id=e.price_id AND i.read_at IS NULL
 AND (e.created,e.price_id)<=(seen.created,seen.price_id)`, c.GetInt("uid"), b.PriceID)
	if err != nil {
		return err
	}
	return s.priceAlerts(c)
}

// setPriceAlerts 使用显式状态及设置代次阻止旧页面覆盖退订。首次写入要求 revision=0。
// 重复保存相同状态不丢弃排队中的邮件。重新订阅生成新代次，不能补发关闭前或关闭期间的通知。
func (s *Server) setPriceAlerts(c *gin.Context) error {
	var b struct {
		Enabled, Email *bool
		Revision       *int32
	}
	if err := read(c, &b); err != nil {
		return err
	}
	if b.Enabled == nil || b.Email == nil || b.Revision == nil || *b.Revision < 0 {
		return fail(400, "请提供完整的提醒设置和版本")
	}
	if *b.Email && !*b.Enabled {
		return fail(400, "请先开启站内提醒，再选择是否接收邮件")
	}
	uid := c.GetInt("uid")
	query := `INSERT INTO price_alert_settings(uid,enabled,email) VALUES($1,$2,$3) ON CONFLICT DO NOTHING`
	args := []any{uid, *b.Enabled, *b.Email}
	if *b.Revision > 0 {
		query = `UPDATE price_alert_settings SET enabled=$2,email=$3,
 revision=revision+CASE WHEN enabled=$2 AND email=$3 THEN 0 ELSE 1 END
 WHERE uid=$1 AND revision=$4`
		args = append(args, *b.Revision)
	}
	tag, err := s.db.Exec(c, query, args...)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return fail(409, "提醒设置已在别处修改，请重新读取")
	}
	return s.priceAlerts(c)
}
