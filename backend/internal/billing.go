// 本文件集中维护资金不变量。事务内只操作 PostgreSQL，不等待 Redis、邮件或上游网络。
package station

import (
	"context"
	"errors"
	"github.com/jackc/pgx/v5"
	"math/big"
	"time"
)

// price 的销售价为微元/百万 Token。采购价按币种百万分之一计，汇率 fx 为微元/采购币种单位。
type price struct {
	Provider                                                  string // 空串对应标准密钥，非空时取已锁定报价版本的商家编号。
	ID                                                        int
	Input, Cached, Output, BuyInput, BuyCached, BuyOutput, FX int64
	ContextLimit, OutputLimit                                 int
	Compact                                                   bool
}

const priceCols = "p.id,p.input,p.cached,p.output,p.buy_input,p.buy_cached,p.buy_output,p.fx,p.context_limit,p.output_limit,p.compact,coalesce(p.provider,'')"

func (p *price) fields() []any {
	return []any{&p.ID, &p.Input, &p.Cached, &p.Output, &p.BuyInput, &p.BuyCached, &p.BuyOutput, &p.FX, &p.ContextLimit, &p.OutputLimit, &p.Compact, &p.Provider}
}

// usage 缓存已包含在输入 Token 内。nil 表示缺失明细，不能把缺失的输入或输出视作零用量。
type usage struct{ Input, Cached, Output int64 }

func (u usage) valid() bool {
	return u.Input >= 0 && u.Input <= 10000000 && u.Cached >= 0 && u.Cached <= u.Input && u.Output >= 0 && u.Output <= 10000000
}

// quote 先加总，再应用万分比倍率或百万分比汇率，最后仅向上取整一次。
// 使用大整数避免高单价和长上下文相乘时溢出，超过可精确展示的金额时拒绝交易。
func quote(u usage, in, cached, out, ratio, unit int64) (int64, error) {
	if !u.valid() || in < 0 || cached < 0 || out < 0 || ratio <= 0 {
		return 0, fail(400, "用量或价格异常")
	}
	n := new(big.Int)
	for _, item := range [][2]int64{{u.Input - u.Cached, in}, {u.Cached, cached}, {u.Output, out}} {
		n.Add(n, new(big.Int).Mul(big.NewInt(item[0]), big.NewInt(item[1])))
	}
	d := unit * 1000000
	n.Mul(n, big.NewInt(ratio))
	n.Add(n, big.NewInt(d-1))
	n.Div(n, big.NewInt(d))
	if !n.IsInt64() || n.Int64() > 9000000000000000 {
		return 0, fail(400, "金额超过安全上限")
	}
	return n.Int64(), nil
}

// ledger 通过条件更新锁定钱包。总额和冻结额的变化连同事后快照写入不可覆盖的流水，重复业务编号使整个事务回滚。
func ledger(ctx context.Context, tx pgx.Tx, uid int, delta, hold int64, kind, ref, reason string) error {
	var balance, held int64
	err := tx.QueryRow(ctx, "UPDATE wallets SET balance=balance+$2,held=held+$3 WHERE uid=$1 AND balance+$2>=held+$3 AND held+$3>=0 RETURNING balance,held", uid, delta, hold).Scan(&balance, &held)
	if errors.Is(err, pgx.ErrNoRows) {
		return fail(402, "可用余额不足")
	}
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, "INSERT INTO wallet_transactions(uid,kind,amount,balance,held,reference,reason) VALUES($1,$2,$3,$4,$5,$6,$7)", uid, kind, delta, balance, held, ref, reason)
	return err
}

// reserve 先锁钱包再更新密钥限额，结算沿用同一锁顺序。任一步失败都撤销冻结，提交成功后才能向上游发送。
// 无法从前序响应、图片或工具历史可靠推断实际 Token，统一用模型上下文上限预留输入费。
func (s *Server) reserve(ctx context.Context, k identity, id, model, path string, p price, output int) error {
	if k.market != (p.Provider != "") || k.market && s.providerKeys[p.Provider] == "" {
		return fail(409, "商家配置或计费模式已变更")
	}
	maxFee, err := p.maximumFee(output, k.multiplier)
	if err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if err := ledger(ctx, tx, k.uid, 0, maxFee, "hold", id, ""); err != nil {
			return err
		}
		// 身份读取和预扣之间可能刚收窄权限。随密钥行更新再次校验，失败将钱包冻结及流水一起回滚。
		tag, err := tx.Exec(ctx, `UPDATE api_keys SET held=held+$2,last_used=now()
 WHERE id=$1 AND uid=$3 AND active AND NOT deleted AND (quota=0 OR spent+held+$2<=quota)
 AND market=$5 AND (cardinality(allowed_models)=0 OR $4=ANY(allowed_models))
 AND EXISTS(SELECT FROM users WHERE id=api_keys.uid AND NOT banned)`, k.key, maxFee, k.uid, model, k.market)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return fail(403, "密钥已停用、模型未授权或剩余额度不足")
		}
		if k.market {
			if err := checkOffer(ctx, tx, k.uid, model, p); err != nil {
				return err
			}
		}
		_, err = tx.Exec(ctx, "INSERT INTO requests(id,uid,key_id,price_id,multiplier,model,endpoint) VALUES($1,$2,$3,$4,$5,$6,$7)", id, k.uid, k.key, p.ID, k.multiplier, model, path)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "INSERT INTO billing_reservations VALUES($1,$2)", id, maxFee)
		return err
	})
}

// outcome 只有明确拒绝才能直接释放。网络超时、响应截断与缺失计量默认进入待核。
type outcome struct {
	status, elapsed    int
	upstream, response string
	meter              *usage
	reject, expired    bool
}

// finish 以请求行锁串行化直播结算、管理员核对与超时释放。已终结记录幂等返回，不再扣款。
// 进程退出时未写完的事务会回滚，保留 pending 供后台恢复，绝不通过重发推理来找回用量。
func (s *Server) finish(ctx context.Context, id string, o outcome, actor int) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var p price
		var uid, key int
		var held, ratio int64
		var model, state string
		var created time.Time
		dest := []any{&state, &uid, &key, &held, &ratio, &model, &created}
		err := tx.QueryRow(ctx, "SELECT r.state,r.uid,r.key_id,b.amount,r.multiplier,r.model,r.created,"+priceCols+" FROM requests r JOIN billing_reservations b ON b.request_id=r.id JOIN model_prices p ON r.price_id=p.id WHERE r.id=$1 FOR UPDATE OF r", id).Scan(append(dest, p.fields()...)...)
		if err != nil {
			return err
		}
		if actor != 0 && state != "review" {
			return fail(409, "只能核对待核请求")
		}
		if state != "pending" && state != "review" {
			return nil
		}
		if actor != 0 {
			if err = audit(ctx, tx, actor, "resolve", id); err != nil {
				return err
			}
		}
		if o.response != "" {
			// 同一上游编号若出现第二个所有者，将归属置空，避免可疑响应被任何客户继续引用。
			_, err = tx.Exec(ctx, `INSERT INTO response_bindings(digest,uid,model,provider) VALUES($1,$2,$3,NULLIF($4::text,''))
 ON CONFLICT(digest) DO UPDATE SET uid=NULL WHERE response_bindings.uid IS DISTINCT FROM excluded.uid
 OR response_bindings.model<>excluded.model OR response_bindings.provider IS DISTINCT FROM excluded.provider`, s.digest("response", o.response), uid, model, p.Provider)
			if err != nil {
				return err
			}
		}
		var fee, cost int64
		var in, cache, out, knownCost any
		state = "review"
		if o.expired {
			state = "loss"
		} else if o.reject {
			state = "released"
		} else if u := o.meter; u != nil && u.valid() {
			fee, err = quote(*u, p.Input, p.Cached, p.Output, ratio, 10000)
			if err != nil {
				return err
			}
			cost, err = quote(*u, p.BuyInput, p.BuyCached, p.BuyOutput, p.FX, 1000000)
			if err != nil {
				return err
			}
			if fee <= held {
				state = "settled"
				in, cache, out, knownCost = u.Input, u.Cached, u.Output, cost
			} else {
				// 上游违反配置上限时不动用其他请求的冻结额，等待核对模型配置。
				if actor != 0 {
					return fail(409, "费用超过原冻结额")
				}
				fee = 0
			}
		}
		if state != "review" {
			if err = ledger(ctx, tx, uid, -fee, -held, state, id, ""); err != nil {
				return err
			}
			if _, err = tx.Exec(ctx, "UPDATE api_keys SET held=held-$2,spent=spent+$3 WHERE id=$1", key, held, fee); err != nil {
				return err
			}
			if state == "settled" {
				_, err = tx.Exec(ctx, "INSERT INTO daily_usage AS d VALUES($1::timestamptz::date,$2,$3,$4) ON CONFLICT(day) DO UPDATE SET tokens=d.tokens+excluded.tokens,cost=d.cost+excluded.cost,fee=d.fee+excluded.fee", created, o.meter.Input+o.meter.Output, cost, fee)
				if err != nil {
					return err
				}
			}
		}
		_, err = tx.Exec(ctx, "UPDATE requests SET state=$2,status=COALESCE(NULLIF($3::int,0),status),elapsed=COALESCE(NULLIF($4::int,0),elapsed),upstream_id=COALESCE(NULLIF($5::text,''),upstream_id),input=$6,cached=$7,output=$8,fee=$9,cost=$10 WHERE id=$1", id, state, o.status, o.elapsed, o.upstream, in, cache, out, fee, knownCost)
		return err
	})
}
