// 用户自助操作依赖已认证的会话。所有可变资源都在查询中加 uid 条件，防止靠猜测编号操作他人资产。
package station

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/bcrypt"
)

// public 仅展示已发布价格和说明，不泄露采购价、内部限额或渠道状态细节。
func (s *Server) public(c *gin.Context) error {
	// 只有完整响应能支撑首页的近期完成提示。正常截断可以计费，但不算完整响应。
	settings, err := s.rows(c, "SELECT site,registration,announcement,purchase, CASE WHEN NOT EXISTS(SELECT FROM channels WHERE active) THEN 'paused' WHEN NOT EXISTS(SELECT FROM models WHERE active) THEN 'unlisted' WHEN EXISTS(SELECT FROM requests WHERE status=200 AND NOT limited AND created>now()-interval '15 minutes') THEN 'recent' ELSE 'unknown' END AS service FROM settings")
	if err != nil {
		return err
	}
	// 只有独立模型广场需要公开商家报价。首页、控制台和教程沿用轻量目录，避免重复下载报价。
	if c.Query("showcase") == "1" {
		return s.showcase(c, settings[0])
	}
	prices, err := s.rows(c, "SELECT DISTINCT ON(p.model) p.model,input,cached,output,context_limit,output_limit,compact FROM model_prices p JOIN models m USING(model) JOIN channel_models cm USING(model) JOIN channels ch ON ch.id=cm.channel WHERE p.provider IS NULL AND m.active AND ch.active ORDER BY p.model,p.id DESC")
	if err != nil {
		return err
	}
	c.JSON(200, gin.H{"settings": settings[0], "prices": prices})
	return nil
}

// me 账单按上海时间自然日展示，用户能区分总余额和当前仍可消费的部分。
func (s *Server) me(c *gin.Context) error {
	// 首次读取会话时只附带开关与未读标志，避免首页再发一次请求或加载整个报价收件箱。
	users, err := s.rows(c, `SELECT u.id,u.email,u.admin,w.balance,w.held,u.low_balance,u.concurrency,u.rpm,`+alertFlags+`
 FROM users u JOIN wallets w ON w.uid=u.id LEFT JOIN price_alert_settings a ON a.uid=u.id WHERE u.id=$1`, c.GetInt("uid"))
	if err != nil {
		return err
	}
	stats, err := s.rows(c, `SELECT to_char(d,'MM-DD') AS day, count(r.id) AS calls,coalesce(sum(r.fee),0)::bigint AS fee,
 coalesce(sum(r.input+r.output),0)::bigint AS tokens,coalesce(sum(r.cached),0)::bigint AS cached
 FROM generate_series(current_date-6,current_date,'1 day') d LEFT JOIN requests r ON r.created>=d AND r.created<d+interval '1 day' AND uid=$1 GROUP BY d ORDER BY d`, c.GetInt("uid"))
	if err != nil {
		return err
	}
	c.JSON(200, gin.H{"user": users[0], "stats": stats})
	return nil
}

// validateModels 只接受已上架的准确 ID，重复、拼错或下架的型号不能悄悄变成全量授权。
// 编辑时允许保留原有的下架型号，实际转发仍受实时上架状态约束。
func validateModels(ctx context.Context, tx pgx.Tx, models, previous []string) error {
	if len(models) > 100 {
		return fail(400, "每把密钥最多指定 100 个模型")
	}
	if len(models) == 0 {
		return nil
	}
	for _, model := range models {
		if !validName.MatchString(model) {
			return fail(400, "模型 ID 格式无效")
		}
	}
	var valid int
	err := tx.QueryRow(ctx, `SELECT count(*) FROM models m WHERE m.model=ANY($1)
 AND (m.model=ANY($2) OR (m.active AND EXISTS(SELECT 1 FROM model_prices p WHERE p.model=m.model AND p.provider IS NULL)
 AND EXISTS(SELECT 1 FROM channel_models cm JOIN channels ch ON ch.id=cm.channel WHERE cm.model=m.model AND ch.active)))`, models, previous).Scan(&valid)
	if err != nil {
		return err
	}
	if valid != len(models) {
		return fail(400, "模型重复或未开放，请刷新目录后重新选择")
	}
	return nil
}

// account 在提交后才返回新密钥明文。删除密钥仅做逻辑删除，保留历史账单和未结算预扣的关联。
func (s *Server) account(c *gin.Context) error {
	uid := c.GetInt("uid")
	var b struct {
		ID                        int
		Name, Code, Old, Password string
		Quota, Amount             int64
		Active, Deleted           bool
		Models                    []string
		Market                    *bool // 省略时沿用原计费模式，只有新建和单独授权动作可写。
		Routing                   json.RawMessage
		RoutingRevision           *int `json:"routing_revision"`
	}
	// 兼容只传名称和额度的旧创建表单。显式 null 常意味着客户端未能加载授权，不能当作全部开放。
	if c.Param("action") == "create" {
		b.Models = []string{}
	}
	if err := read(c, &b); err != nil {
		return err
	}
	hasPolicy := len(b.Routing) > 0
	if hasPolicy || b.RoutingRevision != nil {
		action := c.Param("action")
		if (action != "create" && action != "key-models") || action == "key-models" && b.RoutingRevision == nil || action == "create" && b.RoutingRevision != nil {
			return fail(400, "请通过密钥权限提交完整路由策略和当前版本")
		}
	}
	policy, err := decodeRouting(b.Routing)
	if err != nil {
		return err
	}
	switch c.Param("action") {
	case "logout":
		raw, _ := c.Cookie("station")
		_, err := s.db.Exec(c, "DELETE FROM sessions WHERE token=$1", s.digest("session", raw))
		c.SetCookie("station", "", -1, "/api", "", !s.local, true)
		return err
	case "preferences":
		// 新阈值开启新一轮提醒，旧租约的发送结果不能覆盖这次选择。
		_, err := s.db.Exec(c, "UPDATE users SET low_balance=$2,reminded=false,balance_notice_after='-infinity' WHERE id=$1", uid, b.Amount)
		return err
	case "password":
		var old string
		if err := s.db.QueryRow(c, "SELECT password FROM users WHERE id=$1", uid).Scan(&old); err != nil {
			return err
		}
		if bcrypt.CompareHashAndPassword([]byte(old), []byte(b.Old)) != nil {
			return fail(400, "旧密码错误")
		}
		pw, err := password(b.Password)
		if err != nil {
			return err
		}
		return pgx.BeginFunc(c, s.db, func(tx pgx.Tx) error {
			tag, err := tx.Exec(c, "UPDATE users SET password=$2 WHERE id=$1 AND password=$3", uid, pw, old)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				return fail(409, "密码已经更改")
			}
			_, err = tx.Exec(c, "DELETE FROM sessions WHERE uid=$1", uid)
			return err
		})
	case "create":
		if hasPolicy && (b.Market == nil || !*b.Market) {
			return fail(400, "请先启用商家计费")
		}
		if !hasPolicy {
			b.Routing = json.RawMessage("{}")
		}
		if b.Models == nil {
			return fail(400, "请明确指定模型范围")
		}
		if strings.TrimSpace(b.Name) == "" || len(b.Name) > 96 {
			return fail(400, "请填写密钥名称")
		}
		raw := "sk-ts-" + token(32)
		err := pgx.BeginFunc(c, s.db, func(tx pgx.Tx) error {
			// 先锁定用户，避免并发新建时两次查询都通过密钥数量限制。
			if _, err := tx.Exec(c, "SELECT id FROM users WHERE id=$1 FOR UPDATE", uid); err != nil {
				return err
			}
			if err := validateModels(c, tx, b.Models, nil); err != nil {
				return err
			}
			if err := validateRouting(c, tx, uid, policy, routingPolicy{}); err != nil {
				return err
			}
			tag, err := tx.Exec(c, `INSERT INTO api_keys(uid,name,prefix,digest,quota,allowed_models,market,routing)
 SELECT $1,$2,$3,$4,$5,$6,coalesce($7,false),$8 FROM settings
 WHERE key_limit>(SELECT count(*) FROM api_keys WHERE uid=$1 AND NOT deleted)`, uid, b.Name, raw[:13], s.digest("key", raw), b.Quota, b.Models, b.Market, b.Routing)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				return fail(409, "密钥数量已达上限")
			}
			return nil
		})
		if err != nil {
			return err
		}
		c.JSON(200, gin.H{"secret": raw})
		return nil
	case "key-models":
		// 独立动作只修改授权，防止旧客户端改额度、禁用时顺带清空范围。只有显式 [] 表示不限。
		if b.Models == nil {
			return fail(400, "请明确指定模型范围")
		}
		return pgx.BeginFunc(c, s.db, func(tx pgx.Tx) error {
			var previous []string
			var old routingPolicy
			var revision int
			var market bool
			if err := tx.QueryRow(c, "SELECT allowed_models,routing,routing_revision,market FROM api_keys WHERE uid=$1 AND id=$2 AND NOT deleted FOR UPDATE", uid, b.ID).Scan(&previous, &old, &revision, &market); err != nil {
				return err
			}
			if b.RoutingRevision != nil && *b.RoutingRevision != revision {
				return fail(409, "密钥权限或路由策略已更新，请刷新后重试")
			}
			if err := validateModels(c, tx, b.Models, previous); err != nil {
				return err
			}
			// 不带策略的旧表单保留规则。显式编辑在同一行锁下比较版本并递增，旧预检结果将无法预扣。
			if hasPolicy {
				if b.Market != nil {
					market = *b.Market
				}
				if !market {
					return fail(400, "请先启用商家计费")
				}
				if err := validateRouting(c, tx, uid, policy, old); err != nil {
					return err
				}
			}
			_, err := tx.Exec(c, `UPDATE api_keys SET allowed_models=$3,market=coalesce($4,market),
 routing=CASE WHEN $5 THEN $6::jsonb ELSE routing END,
 routing_revision=routing_revision+CASE WHEN $5 OR allowed_models<>$3 OR market<>coalesce($4,market) THEN 1 ELSE 0 END
 WHERE uid=$1 AND id=$2`, uid, b.ID, b.Models, b.Market, hasPolicy, b.Routing)
			return err
		})
	case "key":
		if b.Models != nil || b.Market != nil {
			return fail(400, "请通过模型权限单独修改范围")
		}
		tag, err := s.db.Exec(c, "UPDATE api_keys SET active=$3,deleted=$4,quota=$5 WHERE uid=$1 AND id=$2 AND NOT deleted", uid, b.ID, b.Active && !b.Deleted, b.Deleted, b.Quota)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return pgx.ErrNoRows
		}
		return nil
	case "redeem":
		if err := s.allow(c, "redeem:"+c.ClientIP(), 12, 60); err != nil {
			return err
		}
		return pgx.BeginFunc(c, s.db, func(tx pgx.Tx) error {
			// 先原子领取兑换码，再入账。若钱包写入失败，领取标记随事务一起撤销。
			var ref string
			var amount int64
			err := tx.QueryRow(c, `UPDATE redemption_codes r SET uid=$1,redeemed=now() FROM payment_orders p
 WHERE p.reference=r.reference AND r.digest=$2 AND r.uid IS NULL AND NOT r.void RETURNING r.id::text,p.amount`, uid, s.digest("code", strings.TrimSpace(b.Code))).Scan(&ref, &amount)
			if errors.Is(err, pgx.ErrNoRows) {
				return fail(409, "兑换码无效或已使用")
			}
			if err != nil {
				return err
			}
			return ledger(c, tx, uid, amount, 0, "redeem", ref, "兑换码充值")
		})
	}
	return fail(404, "未知操作")
}
