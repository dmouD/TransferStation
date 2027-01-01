// 低价提醒只比较公开在售的报价版本。收件资格在首售时确定，站内投递和邮件任务另行领取，
// 不修改商家订阅、密钥策略、钱包或历史价格，也不向供应商做实时探测。
package station

import "github.com/gin-gonic/gin"

// personalAlerts 只在当前账号的物理收件箱和待投事件之间合并，发布和后台提交之间也可查看、确认。
// 先按事件时间和编号取最近 50 条，再读取公开名称和价格规格。
const personalAlerts = `SELECT i.price_id,e.created,i.mail_revision,i.read_at IS NULL AS unread
 FROM price_alert_inbox i JOIN price_alert_events e USING(price_id)
 WHERE i.uid=a.uid AND e.created>now()-interval '30 days'
 UNION ALL
 SELECT pending.*,true FROM (` + pendingPriceAlerts + `) pending`

// alertIsCurrent 从单个不可变版本 p 的商家、型号查现价。两个字段正好是 current_prices 的
// 分组键，允许复用既有索引，仍由 live 统一判断授权池和销售范围。
const alertIsCurrent = `EXISTS(SELECT FROM live offer WHERE offer.provider=p.provider AND offer.model=p.model
 AND offer.id=p.id OFFSET 0)`

// priceAlerts 只读当前会话的收件箱。开关与记录使用同一快照；关闭后仍可查已收历史。
// current 仅说明该报价版本仍在售，既不保证实时可调用，也不能据此断言它仍是最低价。
func (s *Server) priceAlerts(c *gin.Context) error {
	uid := c.GetInt("uid")
	rows, err := s.rows(c, localOffers+`
 SELECT coalesce(a.enabled,false) AS enabled,coalesce(a.email,false) AS email,coalesce(a.revision,0) AS revision,
 r.price_id,e.name,e.reserve,e.previous,r.created,r.unread,p.model,p.provider,p.context_limit,p.output_limit,
 `+alertIsCurrent+` AS current
 FROM (SELECT $3::integer AS uid) u LEFT JOIN price_alert_settings a ON a.uid=u.uid
 LEFT JOIN LATERAL (
   `+personalAlerts+` ORDER BY created DESC,price_id DESC LIMIT 50
 ) r ON true LEFT JOIN model_prices p ON p.id=r.price_id LEFT JOIN price_alert_events e ON e.price_id=r.price_id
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
 coalesce(a.enabled,false) AND (EXISTS (
  SELECT FROM price_alert_inbox i JOIN price_alert_events e USING(price_id)
  WHERE i.uid=$1 AND i.read_at IS NULL AND e.created>now()-interval '30 days'
 ) OR EXISTS (` + pendingPriceAlerts + `)) AS alerts_unread`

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
	// 如果用户先于后台投递确认，提前写入本人的收件箱。并发冲突只能改已读时间，
	// 不能覆盖邮件尝试次数、冷却时间或设置代次，更不能替其他账号确认。
	_, err := s.db.Exec(c, `WITH visible AS MATERIALIZED (
 SELECT i.* FROM price_alert_settings a CROSS JOIN LATERAL (`+personalAlerts+`) i WHERE a.uid=$1
 )
 INSERT INTO price_alert_inbox(uid,price_id,mail_revision,next_attempt,read_at)
 SELECT $1,i.price_id,i.mail_revision,CASE WHEN i.mail_revision IS NOT NULL THEN i.created END,now()
 FROM visible i JOIN visible seen ON seen.price_id=$2
 WHERE i.unread AND (i.created,i.price_id)<=(seen.created,seen.price_id) ORDER BY i.price_id
 ON CONFLICT(uid,price_id) DO UPDATE SET read_at=excluded.read_at WHERE price_alert_inbox.read_at IS NULL`, c.GetInt("uid"), b.PriceID)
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
