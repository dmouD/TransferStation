// 商家入驻是普通客户申请、运营审核的独立权限边界。订阅、消费记录和商家名称
// 均不能推导经营资格。只读取授权池标识，不解密上游密钥，也不触发目录探测或付费请求。
package station

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
)

// registerMerchantAccess 只接收经过登录和管理员中间件校验的同源控制台分组。
// 不开放代客申请、直接修改属主或使用客户 API 密钥管理入驻记录的路径。
func (s *Server) registerMerchantAccess(u, a *gin.RouterGroup) {
	u.GET("/merchant/access", respond(s.customerMerchantAccess))
	u.POST("/merchant/apply", respond(s.applyMerchantAccess))
	u.POST("/merchant/withdraw", respond(s.withdrawMerchantAccess))
	a.GET("/merchant/access", respond(s.adminMerchantAccess))
	a.POST("/merchant/approve", respond(s.approveMerchantAccess))
	a.POST("/merchant/reject", respond(s.endMerchantAccess(false)))
	a.POST("/merchant/revoke", respond(s.endMerchantAccess(true)))
}

// customerMerchantAccess 使用同一条语句读取自己的历史与当前资格。当前资格一定是最近一次申请，
// 只取最近 20 次。已撤销的记录不再关联商家现在的名称、经营状态或后续属主信息。
func (s *Server) customerMerchantAccess(c *gin.Context) error {
	if c.GetBool("admin") {
		c.JSON(200, gin.H{"applications": []gin.H{}, "access": nil, "can_apply": false})
		return nil
	}
	rows, err := s.rows(c, `SELECT a.id,a.name,a.description,a.status,a.provider,a.reason,
 a.created,a.withdrawn,a.reviewed,a.revoked,p.name AS bound_name,
 p.active AND (coalesce(p.id=ANY($2::text[]),false) OR EXISTS(SELECT FROM upstream_routes r WHERE r.provider=p.id)) AS bound_active
 FROM merchant_applications a LEFT JOIN providers p ON a.status='approved' AND p.id=a.provider
 WHERE a.uid=$1 ORDER BY a.id DESC LIMIT 20`, c.GetInt("uid"), slices.Collect(maps.Keys(s.providerKeys)))
	if err != nil {
		return err
	}
	var access gin.H
	canApply := true
	for _, row := range rows {
		switch row["status"] {
		case "approved":
			access = gin.H{"id": row["id"], "provider": row["provider"], "name": row["bound_name"], "active": row["bound_active"]}
			canApply = false
		case "pending":
			canApply = false
		}
		delete(row, "bound_name")
		delete(row, "bound_active")
	}
	c.JSON(200, gin.H{"applications": rows, "access": access, "can_apply": canApply})
	return nil
}

// adminMerchantAccess 按状态分页，只有管理员可见申请邮箱、业务说明和授权池列表。
// 授权池可来自旧环境或已登记的独立商家线路。前端所见的归属仅用于选择，审批时必须重新校验。
func (s *Server) adminMerchantAccess(c *gin.Context) error {
	status := c.DefaultQuery("status", "pending")
	const limit = 20
	offset, err := tableOffset(c, limit)
	if err != nil {
		return err
	}
	if !slices.Contains([]string{"pending", "approved", "rejected", "withdrawn", "revoked"}, status) {
		return fail(400, "请检查申请状态和页码")
	}
	rows, err := s.rows(c, `SELECT a.id,a.uid,u.email,a.name,a.description,a.status,a.provider,a.reason,a.authorized,
 a.created,a.withdrawn,a.reviewed,a.reviewed_by,a.revoked,a.revoked_by,
 a.uid=$2 AS self,u.banned OR u.admin AS ineligible
 FROM merchant_applications a JOIN users u ON u.id=a.uid
 WHERE a.status=$1 ORDER BY a.id DESC LIMIT $3 OFFSET $4`, status, c.GetInt("uid"), limit+1, offset)
	if err != nil {
		return err
	}
	pools, err := s.rows(c, `WITH configured AS (
 SELECT unnest($1::text[]) AS provider UNION SELECT provider FROM upstream_routes
 )
 SELECT f.provider,p.name,coalesce(p.active,false) AS active,
 EXISTS(SELECT FROM merchant_applications a WHERE a.status='approved' AND a.provider=f.provider) AS bound
 FROM configured f LEFT JOIN providers p ON p.id=f.provider
 WHERE f.provider<>'station' ORDER BY f.provider`, slices.Collect(maps.Keys(s.providerKeys)))
	if err != nil {
		return err
	}
	c.JSON(200, gin.H{"applications": rows[:min(len(rows), limit)], "more": len(rows) > limit, "pools": pools})
	return nil
}

// merchantText 按字符数限制申请表及审核意见。多行说明允许普通换行，不允许隐藏控制字符。
func merchantText(value string, limit int, multiline bool) bool {
	if value == "" || utf8.RuneCountInString(value) > limit {
		return false
	}
	for _, ch := range value {
		if unicode.IsControl(ch) && !(multiline && (ch == '\n' || ch == '\r' || ch == '\t')) {
			return false
		}
	}
	return true
}

// applyMerchantAccess 从会话取得申请人，由 read 拒绝指定属主、授权池等不属于申请表的字段。
// 不按名称匹配老商家。唯一索引在并发提交时只允许一条待审或已批准记录，审计失败则整体回滚。
func (s *Server) applyMerchantAccess(c *gin.Context) error {
	if c.GetBool("admin") {
		return fail(403, "管理员不能申请商家资格")
	}
	var b struct {
		Name, Description string
		Authorized        bool
	}
	if err := read(c, &b); err != nil {
		return err
	}
	b.Name = strings.TrimSpace(b.Name)
	b.Description = strings.TrimSpace(b.Description)
	if !merchantText(b.Name, 48, false) || !merchantText(b.Description, 300, true) || !b.Authorized {
		return fail(400, "请填写商家名称、业务说明并确认商业授权")
	}
	if err := s.controlLimit(c, "merchant-apply", 6); err != nil {
		return err
	}
	uid, ctx := c.GetInt("uid"), c.Request.Context()
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var id int
		err := tx.QueryRow(ctx, `INSERT INTO merchant_applications(uid,name,description,authorized)
 SELECT id,$2,$3,true FROM users WHERE id=$1 AND NOT banned AND NOT admin
 ON CONFLICT (uid) WHERE status IN ('pending','approved') DO NOTHING RETURNING id`,
			uid, b.Name, b.Description).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return fail(409, "申请资格已变化，请刷新查看当前状态")
		}
		if err != nil {
			return err
		}
		return audit(ctx, tx, uid, "merchant-apply", fmt.Sprintf("application=%d", id))
	})
}

// withdrawMerchantAccess 以账号、代次和待审状态一起约束更新。同行审批和撤回只有先提交者成功，
// 其他账号与已经失效的申请统一返回未找到，避免向客户披露他人申请是否存在。
func (s *Server) withdrawMerchantAccess(c *gin.Context) error {
	if c.GetBool("admin") {
		return fail(403, "管理员不能代客户撤回申请")
	}
	var b struct{ ID int }
	if err := read(c, &b); err != nil {
		return err
	}
	if b.ID <= 0 || b.ID > math.MaxInt32 {
		return fail(400, "请指定申请编号")
	}
	if err := s.controlLimit(c, "merchant-withdraw", 12); err != nil {
		return err
	}
	uid, ctx := c.GetInt("uid"), c.Request.Context()
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE merchant_applications SET status='withdrawn',withdrawn=now()
 WHERE id=$1 AND uid=$2 AND status='pending'`, b.ID, uid)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return pgx.ErrNoRows
		}
		return audit(ctx, tx, uid, "merchant-withdraw", fmt.Sprintf("application=%d", b.ID))
	})
}
