// 入驻审核的目标是指定的申请代次和授权池。运营确认后的关联只授权报价维护，
// 不改写订阅、密钥、钱包、线上价格、历史请求或渠道。每个状态变化与审计同事务提交。
package station

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
)

// merchantApplicant 仅含决定当前申请需要的字段，审核日志永不复制申请人的业务说明。
type merchantApplicant struct {
	uid            int
	name, provider string
}

// lockMerchantApplicant 与撤回、报价提交、审核和定时发布协调同一代次。短事务先锁申请行，
// 再核验状态，禁止账号权限变动后自审或重新操作已结束的申请。重复提交不写第二条审计。
func lockMerchantApplicant(ctx context.Context, tx pgx.Tx, actor, id int, want string) (merchantApplicant, error) {
	var a merchantApplicant
	var status string
	err := tx.QueryRow(ctx, `SELECT uid,name,coalesce(provider,''),status
 FROM merchant_applications WHERE id=$1 FOR UPDATE`, id).Scan(&a.uid, &a.name, &a.provider, &status)
	if err != nil {
		return a, err
	}
	if a.uid == actor {
		return a, fail(403, "不能审核自己的入驻申请")
	}
	if status != want {
		return a, fail(409, "申请状态已变化，请刷新后重试")
	}
	return a, nil
}

// merchantApproval 为既有主体绑定携带管理员看到的名称和二次确认，避免过期页面误绑。
// 未登记时不接受沿用旧确认，名称始终来自锁定的申请记录。
type merchantApproval struct {
	ID              int
	Provider        string
	ConfirmExisting bool   `json:"confirm_existing"`
	ExpectedName    string `json:"expected_name"`
}

// bindMerchantProvider 先核对配置的授权池。既有主体持有行写锁，与运营直接发布报价的
// 共享锁互斥，随后用新的语句快照复查当前属主。并发新建时只允许插入，不能覆盖运营资料。
func (s *Server) bindMerchantProvider(ctx context.Context, tx pgx.Tx, b merchantApproval, applicantName string) error {
	configured, err := s.hasProvider(ctx, tx, b.Provider)
	if err != nil {
		return err
	}
	if !configured {
		return fail(409, "请先在上游调度中登记商家授权池")
	}
	var name string
	err = tx.QueryRow(ctx, "SELECT name FROM providers WHERE id=$1 FOR UPDATE", b.Provider).Scan(&name)
	if errors.Is(err, pgx.ErrNoRows) {
		if b.ConfirmExisting || b.ExpectedName != "" {
			return fail(409, "商家资料已变化，请刷新后重试")
		}
		// 业务说明可能包含非公开信息，不能将其当成面向客户的商家介绍。
		tag, err := tx.Exec(ctx, `INSERT INTO providers(id,name,active) VALUES ($1,$2,true)
 ON CONFLICT DO NOTHING`, b.Provider, applicantName)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return fail(409, "商家编号或名称已被登记，请核对后重试")
		}
		return nil
	}
	if err != nil {
		return err
	}
	if !b.ConfirmExisting || b.ExpectedName != name {
		return fail(409, "绑定已有商家需要重新核对商家名称并明确确认")
	}
	var occupied bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM merchant_applications
 WHERE status='approved' AND provider=$1)`, b.Provider).Scan(&occupied); err != nil {
		return err
	}
	if occupied {
		return fail(409, "该商家已经绑定其他账号")
	}
	return nil
}

// approveMerchantAccess 只有管理员能选择授权池，不能为已封禁或转为管理员的客户授予资格。
// 有效属主和客户的唯一约束共同保护审批，失败时新建的主体也会回滚。
func (s *Server) approveMerchantAccess(c *gin.Context) error {
	var b merchantApproval
	if err := read(c, &b); err != nil {
		return err
	}
	if b.ID <= 0 || b.ID > math.MaxInt32 || !providerID.MatchString(b.Provider) || b.Provider == standardPool {
		return fail(400, "请指定入驻申请和商家授权池")
	}
	actor, ctx := c.GetInt("uid"), c.Request.Context()
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		applicant, err := lockMerchantApplicant(ctx, tx, actor, b.ID, "pending")
		if err != nil {
			return err
		}
		var eligible bool
		if err = tx.QueryRow(ctx, `SELECT NOT banned AND NOT admin FROM users WHERE id=$1 FOR SHARE`, applicant.uid).Scan(&eligible); err != nil {
			return err
		}
		if !eligible {
			return fail(409, "申请账号已停用或不再是普通客户")
		}
		if err = s.bindMerchantProvider(ctx, tx, b, applicant.name); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `UPDATE merchant_applications SET status='approved',reviewed=now(),
 reviewed_by=$2,provider=$3 WHERE id=$1`, b.ID, actor, b.Provider); err != nil {
			return err
		}
		target := fmt.Sprintf("application=%d uid=%d provider=%s existing=%t", b.ID, applicant.uid, b.Provider, b.ConfirmExisting)
		return audit(ctx, tx, actor, "merchant-approve", target)
	})
}

// endMerchantAccess 将拒绝和撤销分开限定前置状态。撤销先锁申请，再在同一事务取消本代次未生效的
// 报价提案。已生效报价与预扣快照保持原样。审核意见保存在不可重开的申请记录，审计通过编号追溯。
func (s *Server) endMerchantAccess(revoke bool) func(*gin.Context) error {
	expected, action := "pending", "merchant-reject"
	query := `UPDATE merchant_applications SET status='rejected',reason=$2,reviewed_by=$3,reviewed=now() WHERE id=$1`
	if revoke {
		expected, action = "approved", "merchant-revoke"
		query = `UPDATE merchant_applications SET status='revoked',reason=$2,revoked_by=$3,revoked=now() WHERE id=$1`
	}
	return func(c *gin.Context) error {
		var b struct {
			ID     int
			Reason string
		}
		if err := read(c, &b); err != nil {
			return err
		}
		b.Reason = strings.TrimSpace(b.Reason)
		if b.ID <= 0 || b.ID > math.MaxInt32 || !merchantText(b.Reason, 300, true) {
			return fail(400, "请指定申请并填写 1 至 300 字的原因")
		}
		actor, ctx := c.GetInt("uid"), c.Request.Context()
		return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
			applicant, err := lockMerchantApplicant(ctx, tx, actor, b.ID, expected)
			if err != nil {
				return err
			}
			if _, err = tx.Exec(ctx, query, b.ID, b.Reason, actor); err != nil {
				return err
			}
			target := fmt.Sprintf("application=%d uid=%d", b.ID, applicant.uid)
			if revoke {
				// 提案从本次撤销记录读取 closed_by，先登记撤销人，任一步失败全部回滚。
				if err = cancelMerchantProposals(ctx, tx, b.ID); err != nil {
					return err
				}
				target += " provider=" + applicant.provider
			}
			return audit(ctx, tx, actor, action, target)
		})
	}
}
