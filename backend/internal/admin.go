// 运营后台使用固定查询和动作白名单。敏感写操作必须与审计日志在同一事务提交。
package station

import (
	"context"
	"fmt"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
)

// 客户查询永远绑定当前会话的用户编号，不接受筛选参数覆盖。管理员只能通过单独的管理路由使用更宽的视图。
var customerQueries = map[string]string{
	"keys":   "SELECT id,name,prefix,allowed_models,market,routing,routing_revision,quota,spent,held,active,created,last_used FROM api_keys WHERE uid=$1 AND NOT deleted ORDER BY id DESC",
	"ledger": "SELECT id,kind,amount,balance,held,reference,reason,created FROM wallet_transactions WHERE uid=$1 ORDER BY id DESC",
	// 客户只能读取自己当时购买的零售快照。不要将当前报价、采购金额或汇率混入对客账单。
	"requests": `SELECT r.id,r.model,r.endpoint,r.key_id,r.price_id,p.provider,r.multiplier,p.input AS price_input,p.cached AS price_cached,
 p.output AS price_output,b.amount AS reserved,r.state,r.status,r.limited,r.input,r.cached,r.output,r.fee,r.elapsed,r.created,
 r.route_strategy,r.route_reason,r.route_switched
 FROM requests r JOIN model_prices p ON p.id=r.price_id JOIN billing_reservations b ON b.request_id=r.id WHERE r.uid=$1`,
	"topups": "SELECT r.id,p.amount,r.redeemed FROM redemption_codes r JOIN payment_orders p USING(reference) WHERE r.uid=$1 ORDER BY redeemed DESC,r.id DESC",
}

var adminQueries = map[string]string{
	"users":    "SELECT id,email,admin,banned,concurrency,rpm,balance,held,created FROM users JOIN wallets ON uid=id ORDER BY id DESC",
	"keys":     "SELECT id,uid,name,prefix,allowed_models,market,quota,spent,held,active,deleted,last_used FROM api_keys ORDER BY id DESC",
	"requests": "SELECT r.*,p.provider FROM requests r JOIN model_prices p ON p.id=r.price_id ORDER BY r.created DESC",
	"review":   "SELECT r.*,p.provider,b.amount AS frozen FROM requests r JOIN model_prices p ON p.id=r.price_id JOIN billing_reservations b ON b.request_id=r.id WHERE r.state IN ('pending','review') ORDER BY r.created",
	"ledger":   "SELECT * FROM wallet_transactions ORDER BY id DESC",
	"codes":    "SELECT r.id,reference,amount,uid,void,redeemed,p.created FROM redemption_codes r JOIN payment_orders p USING(reference) ORDER BY r.id DESC",
	"prices":   "SELECT p.*,m.active FROM current_prices p JOIN models m USING(model) WHERE p.provider IS NULL ORDER BY model",
	"versions": "SELECT * FROM model_prices ORDER BY id DESC",
	"audit":    "SELECT * FROM audit_logs ORDER BY id DESC",
	"settings": "SELECT * FROM settings",
	"channel":  "SELECT * FROM channels",
	"blocked":  "SELECT host(ip) AS ip FROM blocked_ips",
	"invites":  "SELECT * FROM invitations",
	// reserve 同一事务内用 now() 写入请求与预扣，按连接时区 Asia/Shanghai 取日，与 daily_usage 收入同日。
	// 结算和退款都可能跨日，请求明细也会过期。按同一用户和请求号回查长期保留的 hold，
	// UNIQUE(kind,reference) 保证每笔只计一次。缺少预扣时单列无账期的退款，禁止猜测日期或改写流水。
	"reconcile": `WITH returned AS (
 SELECT reserved.created::date AS day, sum(refund.amount)::bigint AS refunds
 FROM wallet_transactions refund LEFT JOIN wallet_transactions reserved
 ON reserved.kind='hold' AND reserved.reference=refund.reference AND reserved.uid=refund.uid
 WHERE refund.kind='refund' GROUP BY 1
 )
 SELECT day::text AS day,fee,coalesce(refunds,0) AS refunds,cost,actual,tokens,router_tokens,
 router_tokens-coalesce(tokens,0) AS token_delta, coalesce(fee,0)-coalesce(refunds,0)-actual AS margin,
 CASE WHEN day IS NULL THEN '原预扣流水缺失，请核对退款归属' ELSE note END AS note
 FROM daily_usage FULL JOIN reconciliation_records USING(day) FULL JOIN returned USING(day) ORDER BY day DESC NULLS FIRST`,
	"summary": `SELECT (SELECT count(*) FROM users) AS users,(SELECT count(DISTINCT uid) FROM requests WHERE created>=current_date) AS active,
 (SELECT coalesce(sum(amount*quantity),0)::bigint FROM payment_orders) AS receipts,
 (SELECT coalesce(sum(balance),0)::bigint FROM wallets) AS liability,
 (SELECT coalesce(sum(fee),0)::bigint FROM daily_usage) -
 (SELECT coalesce(sum(amount),0)::bigint FROM wallet_transactions WHERE kind='refund') AS fee,
 (SELECT mismatches FROM account_checks ORDER BY day DESC LIMIT 1) AS mismatches,
 (SELECT coalesce(sum(cost),0)::bigint FROM daily_usage) AS cost,
 (SELECT count(*) FROM requests WHERE state='review') AS review,
 (SELECT count(*) FROM requests WHERE state='loss') AS loss`,
}

// tableOffset 统一限制通用表格、商家资格与提案队列的扫描深度。仅省略页码时默认第一页，
// 重复或越界值都明确报错，避免错误地把旧请求显示为第一页的新数据。
func tableOffset(c *gin.Context, size int) (int, error) {
	page, err := strconv.Atoi(c.DefaultQuery("page", "1"))
	if err != nil || page < 1 || page > 1000 || len(c.QueryArray("page")) > 1 {
		return 0, fail(400, "页码应为 1 至 1000，请缩小筛选范围")
	}
	return (page - 1) * size, nil
}

// data 在已授权的视图上做分页和文本筛选，查询参数不拼接进 SQL。每页多读一行以判断是否有下一页。
func (s *Server) data(c *gin.Context) error {
	table := c.Param("table")
	args := []any{}
	var q string
	if strings.HasPrefix(c.FullPath(), "/api/admin/") {
		if !c.GetBool("admin") {
			return fail(403, "仅限管理员")
		}
		q = adminQueries[table]
	} else {
		q = customerQueries[table]
		args = append(args, c.GetInt("uid"))
		if table == "requests" {
			filter, values, err := requestFilter(c)
			if err != nil {
				return err
			}
			q += filter + " ORDER BY r.created DESC,r.id DESC"
			args = append(args, values...)
		}
	}
	if q == "" {
		return fail(404, "没有此项数据")
	}
	offset, err := tableOffset(c, 50)
	if err != nil {
		return err
	}
	filter := strings.TrimSpace(c.Query("q"))
	if len(filter) > 128 {
		return fail(400, "搜索词过长")
	}
	// 过滤前已绑定角色和客户编号。空搜索直接走有序索引，不构造整行 JSON。
	// 关键词搜索的代价随历史记录增长，跨表共用更小的预算，避免挤占普通翻页。
	if err = s.controlLimit(c, "table-list", 120); err != nil {
		return err
	}
	if filter != "" {
		if err = s.controlLimit(c, "table-search", 30); err != nil {
			return err
		}
		args = append(args, filter)
		q = fmt.Sprintf("SELECT v.* FROM (%s) v WHERE position(lower($%d::text) in lower(row_to_json(v)::text))>0", q, len(args))
	}
	q = fmt.Sprintf("%s LIMIT 51 OFFSET $%d", q, len(args)+1)
	ctx, cancel := context.WithTimeout(c.Request.Context(), 3*time.Second)
	defer cancel()
	rows, err := s.rows(ctx, q, append(args, offset)...)
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return fail(503, "查询超时，请缩小筛选范围")
		}
		return err
	}
	more := len(rows) > 50
	if more {
		rows = rows[:50]
	}
	c.JSON(200, gin.H{"items": rows, "more": more})
	return nil
}

// audit 仅记录已提交操作的业务对象，禁止将原始请求或凭据传入 target。
func audit(ctx context.Context, tx pgx.Tx, actor int, action, target string) error {
	_, err := tx.Exec(ctx, "INSERT INTO audit_logs(actor,action,target) VALUES($1,$2,$3)", actor, action, target)
	return err
}

// adminInput 的金额均由前端转为整数微元。reference 为外部收款凭证或资金调整业务号，不允许用随机编号规避重复校验。
type adminInput struct {
	// ApplicationID 仅在已绑定商家的采购编辑中携带。撤销后旧表单不能沿用先前的售卖权限。
	ApplicationID                                                                                             int `json:"application_id"`
	Provider, Name, Description                                                                               string
	ID, Quantity, Concurrency, RPM, Capacity, KeyLimit, KeyConcurrency, AlertCount, ContextLimit, OutputLimit int
	Amount, Input, Cached, Output, BuyInput, BuyCached, BuyOutput, FX, RouterTokens                           int64
	Reference, Reason, Email, IP, Model, Currency, Registration, Site, Purchase, Announcement, Day            string
	Active, Banned, Compact, Release                                                                          bool
}

var validName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:/-]{0,127}$`)

// admin 在响应发送前完成事务。兑换码批次只返回一次，审计内容仅包含订单号，不可用于恢复明文。
func (s *Server) admin(c *gin.Context) error {
	var b adminInput
	if err := read(c, &b); err != nil {
		return err
	}
	actor := c.GetInt("uid")
	a := c.Param("action")
	invalid := fail(400, "请检查字段范围与必填信息")
	if a == "health" {
		ids, err := s.poolCatalog(c.Request.Context(), b.Provider)
		if err != nil {
			return err
		}
		c.JSON(200, gin.H{"models": ids})
		return nil
	}
	if a == "check" {
		count, err := s.checkWallets(c, actor)
		if err != nil {
			return err
		}
		c.JSON(200, gin.H{"mismatches": count})
		return nil
	}
	if a == "resolve" {
		o := outcome{reject: b.Release}
		if !b.Release {
			u := usage{b.Input, b.Cached, b.Output}
			if !u.valid() || u.Input+u.Output == 0 {
				return invalid
			}
			o.meter = &u
		}
		return s.finish(c, b.Reference, o, actor)
	}
	reply := gin.H{"ok": true}
	err := pgx.BeginFunc(c, s.db, func(tx pgx.Tx) error {
		target := strconv.Itoa(b.ID)
		exec := func(q string, args ...any) error {
			tag, err := tx.Exec(c, q, args...)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				return fail(409, "记录不存在或已操作")
			}
			return nil
		}
		var err error
		switch a {
		case "issue":
			if !validName.MatchString(b.Reference) || b.Quantity < 1 || b.Quantity > 100 || b.Amount < 1 || b.Amount > 1000000000000 {
				return invalid
			}
			target = b.Reference
			if err = exec("INSERT INTO payment_orders(reference,amount,quantity) VALUES($1,$2,$3)", target, b.Amount, b.Quantity); err != nil {
				return err
			}
			codes := make([]string, b.Quantity)
			for i := range codes {
				codes[i] = "ts-" + token(18)
				if err = exec("INSERT INTO redemption_codes(reference,digest) VALUES($1,$2)", target, s.digest("code", codes[i])); err != nil {
					return err
				}
			}
			reply["codes"] = codes
		case "void":
			err = exec("UPDATE redemption_codes SET void=true WHERE id=$1 AND uid IS NULL AND NOT void", b.ID)
		case "user":
			if actor == b.ID && b.Banned {
				return invalid
			}
			err = exec("UPDATE users SET banned=$2,concurrency=$3,rpm=$4 WHERE id=$1", b.ID, b.Banned, b.Concurrency, b.RPM)
			if err == nil && b.Banned {
				_, err = tx.Exec(c, "DELETE FROM sessions WHERE uid=$1", b.ID)
				if err == nil {
					err = invalidateProposals(c, tx, actor, "", "", b.ID, "经营账号已停用，请在恢复后重新提交")
				}
			}
		case "adjust", "refund":
			if !validName.MatchString(b.Reference) || b.Amount == 0 || b.Amount > 1000000000000 || b.Amount < -1000000000000 || len(strings.TrimSpace(b.Reason)) == 0 || len(b.Reason) > 500 {
				return invalid
			}
			if a == "refund" {
				// 退款只冲回实际已结算的原消费，同一请求只退一次，保留原始流水。
				var amount int64
				if err = tx.QueryRow(c, "SELECT fee FROM requests WHERE id=$1 AND uid=$2 AND state='settled' FOR UPDATE", b.Reference, b.ID).Scan(&amount); err != nil {
					return err
				}
				if amount != b.Amount || amount <= 0 {
					return invalid
				}
			}
			target += " " + b.Reference
			err = ledger(c, tx, b.ID, b.Amount, 0, a, b.Reference, b.Reason)
		case "provider":
			target = fmt.Sprintf("%s active=%t", b.Provider, b.Active)
			err = s.saveProvider(c, tx, b)
			if err == nil {
				err = s.syncSalesScope(c, tx, b.Provider, b.Active)
			}
			if err == nil && !b.Active {
				err = invalidateProposals(c, tx, actor, b.Provider, "", 0, "商家已暂停销售，请在恢复后重新提交")
			}
		case "price", "offer":
			if (a == "offer") != (b.Provider != "") {
				return invalid
			}
			target, err = s.setAdminPrice(c, tx, actor, b)
		case "settings":
			if b.Site == "" || len(b.Site) > 96 || len(b.Purchase)+len(b.Announcement) > 4000 {
				return invalid
			}
			target = b.Registration
			err = exec("UPDATE settings SET site=$1,registration=$2,announcement=$3,purchase=$4,capacity=$5,key_limit=$6,key_concurrency=$7,alert_count=$8", b.Site, b.Registration, b.Announcement, b.Purchase, b.Capacity, b.KeyLimit, b.KeyConcurrency, b.AlertCount)
		case "invite":
			target = strings.ToLower(strings.TrimSpace(b.Email))
			if !validEmail(target) {
				return invalid
			}
			if b.Active {
				err = exec("INSERT INTO invitations VALUES($1)", target)
			} else {
				err = exec("DELETE FROM invitations WHERE email=$1", target)
			}
		case "block":
			ip, e := netip.ParseAddr(b.IP)
			if e != nil || ip.IsLoopback() {
				return invalid
			}
			target = ip.Unmap().String()
			if b.Active {
				err = exec("INSERT INTO blocked_ips VALUES($1::text::inet)", target)
			} else {
				err = exec("DELETE FROM blocked_ips WHERE ip=$1::text::inet", target)
			}
		case "channel":
			target = fmt.Sprint("router ", b.Active)
			err = exec("UPDATE channels SET active=$1 WHERE id='router'", b.Active)
			if err == nil {
				err = s.syncSalesScope(c, tx, "", b.Active)
			}
		case "reconcile":
			if b.RouterTokens < 0 || b.RouterTokens > 9000000000000000 || b.Amount < 0 || b.Amount > 9000000000000000 || len(b.Reason) > 500 {
				return invalid
			}
			if _, e := time.Parse(time.DateOnly, b.Day); e != nil {
				return invalid
			}
			target = b.Day
			err = exec(`INSERT INTO reconciliation_records VALUES($1::text::date,$2,$3,$4) ON CONFLICT(day) DO UPDATE SET actual=excluded.actual,router_tokens=excluded.router_tokens,note=excluded.note`, b.Day, b.Amount, b.RouterTokens, b.Reason)
		default:
			return fail(404, "未知操作")
		}
		if err != nil {
			return err
		}
		return audit(c, tx, actor, a, target)
	})
	if err != nil {
		return err
	}
	c.JSON(200, reply)
	return nil
}
