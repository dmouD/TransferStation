// 运营直接定价与商家审批共用同一个版本发布入口。只有这里新增的 model_prices 记录可进入
// 公开目录、自动比价与计费。审批中的零售价和采购条件分别保存，均不参与线上选价。
package station

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// validatePriceVersion 在预览和写入时校验同一组金额边界。采购价以对应币种百万分之一计，
// 销售价与汇率用人民币微元。先检查客户端整数精度，再用财务公式核算两种整笔上界。
func validatePriceVersion(b adminInput) error {
	invalid := fail(400, "请检查型号、价格、币种和额度范围")
	if !validName.MatchString(b.Model) || b.Input <= 0 || b.Output <= 0 || b.Cached < 0 || b.Cached > b.Input ||
		min(b.BuyInput, b.BuyCached, b.BuyOutput) < 0 || b.FX <= 0 ||
		max(b.Input, b.Cached, b.Output, b.BuyInput, b.BuyCached, b.BuyOutput, b.FX) > 9000000000000000 ||
		(b.Currency != "USD" && b.Currency != "CNY") || b.Currency == "CNY" && b.FX != 1000000 ||
		b.ContextLimit < 1 || b.ContextLimit > 10000000 || b.OutputLimit < 1 || b.OutputLimit > b.ContextLimit {
		return invalid
	}
	upper := usage{Input: int64(b.ContextLimit), Output: int64(b.OutputLimit)}
	if _, err := quote(upper, b.Input, b.Cached, b.Output, 10000, 10000); err != nil {
		return invalid
	}
	if _, err := quote(upper, max(b.BuyInput, b.BuyCached), 0, b.BuyOutput, b.FX, 1000000); err != nil {
		return invalid
	}
	return nil
}

// publishPriceVersion 需要调用方已经锁定型号并校验授权。版本、首售状态与提醒事件同事务提交，
// 失败会一起回滚。写入每个收件箱和发送邮件都在提交后进行，绝不在价格锁内等待网络。
func (s *Server) publishPriceVersion(ctx context.Context, tx pgx.Tx, b adminInput) (int, error) {
	if err := validatePriceVersion(b); err != nil {
		return 0, err
	}
	var version int
	err := tx.QueryRow(ctx, `INSERT INTO model_prices(model,input,cached,output,buy_input,buy_cached,buy_output,currency,fx,context_limit,output_limit,compact,provider,offered,created)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,NULLIF($13::text,''),$14,clock_timestamp()) RETURNING id`,
		b.Model, b.Input, b.Cached, b.Output, b.BuyInput, b.BuyCached, b.BuyOutput, b.Currency, b.FX, b.ContextLimit, b.OutputLimit, b.Compact, b.Provider, b.Provider == "" || b.Active).Scan(&version)
	if err == nil && b.Provider != "" && b.Active {
		if _, err = tx.Exec(ctx, "INSERT INTO price_activations(price_id) VALUES($1)", version); err != nil {
			return 0, err
		}
		err = s.activateOffers(ctx, tx, b.Provider, b.Model, version)
	}
	return version, err
}

// setAdminPrice 兼容既有平台和代运营商家的定价入口。绑定有效属主后仅允许维护原报价的
// 采购、能力或紧急下架，不能经旧表单绕过商家审核与等待期。型号锁串行化比价前的复核。
func (s *Server) setAdminPrice(ctx context.Context, tx pgx.Tx, actor int, b adminInput) (string, error) {
	if !validName.MatchString(b.Model) {
		return "", fail(400, "请检查型号")
	}
	target := b.Model
	if b.Provider == "" {
		if _, err := tx.Exec(ctx, "INSERT INTO models VALUES($1,$2) ON CONFLICT(model) DO UPDATE SET active=excluded.active", b.Model, b.Active); err != nil {
			return "", err
		}
		if _, err := tx.Exec(ctx, "INSERT INTO channel_models VALUES('router',$1) ON CONFLICT DO NOTHING", b.Model); err != nil {
			return "", err
		}
	} else {
		if err := s.offerLimits(ctx, tx, &b); err != nil {
			return "", err
		}
		// 先与现有主体的入驻审批串行，等审批提交后再用新快照判定属主。
		if _, err := tx.Exec(ctx, "SELECT FROM providers WHERE id=$1 FOR SHARE", b.Provider); err != nil {
			return "", err
		}
		var owner listingOwner
		owner.Provider = b.Provider
		if err := tx.QueryRow(ctx, "SELECT coalesce((SELECT id FROM merchant_applications WHERE provider=$1 AND status='approved'),0)", b.Provider).Scan(&owner.ID); err != nil {
			return "", err
		}
		// 经营资格与原价是两个独立的版本。撤销或转交后，旧的采购表单不能变成可直接改价的表单。
		if owner.ID != b.ApplicationID || (owner.ID == 0 && b.ID != 0) {
			return "", fail(409, "商家经营资格已变化，请刷新后重新核对")
		}
		if owner.ID != 0 {
			st, err := s.readListingState(ctx, tx, owner, b.Model, true)
			if err != nil {
				return "", err
			}
			old := st.old
			if old.ID == 0 || old.ID != b.ID || old.Input != b.Input || old.Cached != b.Cached || old.Output != b.Output {
				return "", fail(409, "已绑定商家的零售价由商家提交，运营仅可基于当前版本维护采购、能力或下架")
			}
			// 禁止用采购编辑使已下架、规格或能力失配的旧价重新在售，仍保留紧急下架入口。
			if b.Active && (st.needsRelist() || b.Compact && !st.compact) {
				return "", fail(409, "销售状态、规格或 Compact 能力已变化，请核对线路并由商家重新申请上架")
			}
		}
	}
	// 代运营和标准版本也要在型号、商家行锁之后，与通道开关、授权池重配串行。
	// 允许维护中录入代运营报价，只有重新可售后才会首次比较。下架永远不产生提醒。
	if _, err := tx.Exec(ctx, "SELECT FROM channels WHERE id='router' FOR SHARE"); err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock_shared(710824)"); err != nil {
		return "", err
	}
	version, err := s.publishPriceVersion(ctx, tx, b)
	if err != nil {
		return "", err
	}
	if b.Provider != "" {
		target = fmt.Sprintf("%s/%s offered=%t v%d", b.Provider, b.Model, b.Active, version)
	} else if b.Active {
		if err = s.restoreOffers(ctx, tx, "", b.Model); err != nil {
			return "", err
		}
	}
	err = invalidateProposals(ctx, tx, actor, b.Provider, b.Model, 0, "运营已更新平台或商家价格版本，请重新预览")
	return target, err
}

// invalidateProposals 在运营变更的同一事务内使旧提案失效。只允许指定型号、商家或账号范围，
// 禁止无条件清空队列。暂停后重新启用时，旧排期不会在新授权条件下意外生效。
func invalidateProposals(ctx context.Context, tx pgx.Tx, actor int, provider, model string, uid int, reason string) error {
	if provider == "" && model == "" && uid == 0 {
		return fail(400, "未指定报价范围")
	}
	_, err := tx.Exec(ctx, `UPDATE merchant_proposals p SET status='stale',closed_by=$1,reason=$2
 FROM merchant_applications a WHERE a.id=p.application_id AND ($3::text='' OR a.provider=$3)
 AND ($4::text='' OR p.model=$4) AND ($5::int=0 OR a.uid=$5) AND p.status IN ('pending','scheduled')`,
		actor, reason, provider, model, uid)
	return err
}

// cancelMerchantProposals 由撤销资格的事务在取得申请行写锁后调用。旧授权代次不再进入
// 调度，已发布的版本不被改写；是否同时停止对外销售由运营的商家开关决定。
func cancelMerchantProposals(ctx context.Context, tx pgx.Tx, applicationID int) error {
	_, err := tx.Exec(ctx, `UPDATE merchant_proposals SET status='cancelled',reason='商家经营资格已撤销',
 closed_by=(SELECT revoked_by FROM merchant_applications WHERE id=$1)
 WHERE application_id=$1 AND status IN ('pending','scheduled')`, applicationID)
	return err
}
