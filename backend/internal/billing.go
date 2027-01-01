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
	decision                                                  routeDecision // 内部选路快照，与本次选择的报价一起进入预扣，绝不序列化线路密钥。
	Provider                                                  string        // 空串对应标准密钥，非空时取已锁定报价版本的商家编号。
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

// reserve 先复查续聊绑定、再锁钱包和密钥，结算沿用同一锁顺序。任一步失败都撤销冻结，提交成功后才能向上游发送。
// 无法从前序响应、图片或工具历史可靠推断实际 Token，统一用模型上下文上限预留输入费。
func (s *Server) reserve(ctx context.Context, k identity, id, model, path string, p price, output int) error {
	d := p.decision
	if k.market != (p.Provider != "") || d.route.Provider != "" && d.route.Provider != poolName(p.Provider) {
		return fail(409, "商家配置或计费模式已变更")
	}
	maxFee, err := p.maximumFee(output, k.multiplier)
	if err != nil {
		return err
	}
	if k.market && (!k.policy.rule(model).permits(p, k.multiplier) || !k.policy.allowAmount(maxFee)) {
		return fail(403, "报价超出密钥路由限制")
	}
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		// 预检期间可能有另一个请求返回了相同编号并撤销归属。先共享锁定仍然唯一且未过期的绑定，
		// 再更新钱包，与 finish 的响应归属、钱包、密钥顺序一致。冲突时不留任何冻结或推理。
		if d.previousDigest != "" {
			var ok bool
			err := tx.QueryRow(ctx, `SELECT true FROM response_bindings WHERE digest=$1 AND uid=$2 AND model=$3
 AND coalesce(provider,'')=$4 AND coalesce(route_id,'')=$5 AND route_generation=$6
 AND created>now()-interval '30 days' FOR SHARE`, d.previousDigest, k.uid, model, p.Provider, d.route.ID, d.route.Generation).Scan(&ok)
			if errors.Is(err, pgx.ErrNoRows) {
				return fail(409, "前序响应归属已变化，请开启新对话")
			}
			if err != nil {
				return err
			}
		}
		if err := ledger(ctx, tx, k.uid, 0, maxFee, "hold", id, ""); err != nil {
			return err
		}
		// 身份读取和预扣之间可能刚收窄权限。随密钥行更新再次校验，失败将钱包冻结及流水一起回滚。
		tag, err := tx.Exec(ctx, `UPDATE api_keys SET held=held+$2,last_used=now()
 WHERE id=$1 AND uid=$3 AND active AND NOT deleted AND (quota=0 OR spent+held+$2<=quota)
 AND market=$5 AND routing_revision=$6 AND (cardinality(allowed_models)=0 OR $4=ANY(allowed_models))
 AND EXISTS(SELECT FROM pricing_groups g WHERE g.id=api_keys.group_id AND g.multiplier=$7)
 AND EXISTS(SELECT FROM users WHERE id=api_keys.uid AND NOT banned)`, k.key, maxFee, k.uid, model, k.market, k.revision, k.multiplier)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return fail(403, "密钥权限、策略已变更或剩余额度不足")
		}
		if k.market {
			if err := checkOffer(ctx, tx, k.uid, model, p); err != nil {
				return err
			}
		} else if err := checkStandard(ctx, tx, model, p.ID); err != nil {
			return err
		}
		// 先于发出 POST 再核实所选线路的修订号。管理员先提交停用或轮换时，本次冻结全部回滚。
		// 此后即使管理员再次修改线路，已预扣的请求仍只使用同一份授权快照发送一次。
		if d.route.Key == "" || d.route.Provider != poolName(p.Provider) {
			return fail(409, "上游授权已变化")
		}
		if err := s.checkRoute(ctx, tx, d.route); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO requests(id,uid,key_id,price_id,multiplier,model,endpoint,route_id,route_generation,route_strategy,route_reason,route_revision,route_switched,upstream_protocol)
 VALUES($1,$2,$3,$4,$5,$6,$7,NULLIF($8::text,''),$9,$10,$11,$12,$13,$14)`, id, k.uid, k.key, p.ID, k.multiplier, model, path, d.route.ID, d.route.Generation, d.strategy, d.reason, d.route.Revision, d.switched, d.route.Protocol)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "INSERT INTO billing_reservations(request_id,amount,output_limit) VALUES($1,$2,$3)", id, maxFee, output)
		return err
	})
}

// outcome 区分已核实的协议终态、交付状态与计量。只有明确拒绝才能直接释放。
// 正常截断按核实用量结算，未收到终态的断流、网络超时与缺失计量默认进入待核。
type outcome struct {
	status, elapsed    int
	upstream, response string
	meter              *usage
	reject, expired    bool
	publicModel        string // 启用别名映射时只重写协议中的模型字段，客户内容保持原样。
	limited            bool   // 明确达到输出上限或触发内容过滤。用量另行校验，不从截断原因推测。
}

// finish 以请求行锁串行化直播结算、管理员核对与超时释放。已终结记录幂等返回，不再扣款。
// 进程退出时未写完的事务会回滚，保留 pending 供后台恢复，绝不通过重发推理来找回用量。
func (s *Server) finish(ctx context.Context, id string, o outcome, actor int) error {
	_, err := s.finishWithSignal(ctx, id, o, actor)
	return err
}

// finishWithSignal 在核验冻结额后确定线路信号，确保商家质量统计和被动冷却使用同一结果。
// 人工核对与后台释放没有新的技术信号，已完成的请求不会重复增加或清空故障计数。
func (s *Server) finishWithSignal(ctx context.Context, id string, o outcome, actor int) (*bool, error) {
	var signal *bool
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var p price
		var uid, key, outputLimit int
		var held, ratio int64
		var model, state string
		var created time.Time
		dest := []any{&state, &uid, &key, &held, &ratio, &model, &created, &outputLimit}
		err := tx.QueryRow(ctx, "SELECT r.state,r.uid,r.key_id,b.amount,r.multiplier,r.model,r.created,coalesce(b.output_limit,p.output_limit),"+priceCols+" FROM requests r JOIN billing_reservations b ON b.request_id=r.id JOIN model_prices p ON r.price_id=p.id WHERE r.id=$1 FOR UPDATE OF r", id).Scan(append(dest, p.fields()...)...)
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
		// 冻结额只能保护资金总数。输入偏小时，超出客户上限的输出仍可能低于冻结额。
		// 先核对两项 Token 上界，防止越界数据自动扣费、建立前序绑定或产生成功信号。
		if u := o.meter; u != nil && (!u.valid() || u.Input > int64(p.ContextLimit) || u.Output > int64(outputLimit)) {
			if actor != 0 {
				return fail(409, "用量超过原请求上限，请重新核对")
			}
			o.meter, o.response = nil, ""
		}
		if o.response != "" {
			// 同一上游编号若出现第二个所有者，将归属置空，避免可疑响应被任何客户继续引用。
			_, err = tx.Exec(ctx, `INSERT INTO response_bindings(digest,uid,model,provider,route_id,route_generation)
 SELECT $1,$2,$3,NULLIF($4::text,''),route_id,route_generation FROM requests WHERE id=$5
 ON CONFLICT(digest) DO UPDATE SET uid=NULL WHERE response_bindings.uid IS DISTINCT FROM excluded.uid
 OR response_bindings.model<>excluded.model OR response_bindings.provider IS DISTINCT FROM excluded.provider
 OR response_bindings.route_id IS DISTINCT FROM excluded.route_id OR response_bindings.route_generation<>excluded.route_generation`, s.digest("response", o.response), uid, model, p.Provider, id)
			if err != nil {
				return err
			}
		}
		signal = o.signal()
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
				if o.status != 0 && o.status != 499 {
					signal = new(bool)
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
		// 与钱包、密钥和日汇总在同一事务提交。人工核对和超时释放没有新的协议终态，
		// 仅改变账务，不清除首次交付的状态、截断标记或技术信号。
		_, err = tx.Exec(ctx, `UPDATE requests SET state=$2,status=COALESCE(NULLIF($3::int,0),status),
 elapsed=COALESCE(NULLIF($4::int,0),elapsed),upstream_id=COALESCE(NULLIF($5::text,''),upstream_id),
 input=$6,cached=$7,output=$8,fee=$9,cost=$10,route_ok=coalesce(route_ok,$11),limited=limited OR $12
 WHERE id=$1`, id, state, o.status, o.elapsed, o.upstream, in, cache, out, fee, knownCost, signal, o.limited)
		return err
	})
	return signal, err
}
