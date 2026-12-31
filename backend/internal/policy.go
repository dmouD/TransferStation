// 项目密钥的路由约束同时作用于目录、免费预览、正式选价与预扣。
// 商家限制只会缩小实时订阅范围；停用、退订或下架不会自动把固定商家变成不限。
package station

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"slices"

	"github.com/jackc/pgx/v5"
)

// routingPolicy 的策略默认按价格。Providers 顺序只在 priority 下影响排序，其余策略也严格按名单过滤。
// 单次上限单位为人民币微元，零表示不另设限制。Fallback 只允许在首次推理发送前跨商家切换。
type routingPolicy struct {
	Strategy   string      `json:"strategy"`
	Providers  []string    `json:"providers"`
	Fallback   bool        `json:"fallback"`
	MaxReserve int64       `json:"max_reserve"`
	Rules      []modelRule `json:"rules"`
}

// modelRule 按原始公开型号匹配。单价单位为人民币微元/百万 Token，均含密钥倍率。
// 名单不为空时只能进一步缩小总范围，并按该名单覆盖优先顺序。
type modelRule struct {
	Model     string   `json:"model"`
	Providers []string `json:"providers"`
	MaxInput  int64    `json:"max_input"`
	MaxOutput int64    `json:"max_output"`
}

// strategy 兼容未设置路由策略的 004 密钥与旧客户端。
func (p routingPolicy) strategy() string {
	if p.Strategy == "" {
		return "price"
	}
	return p.Strategy
}

// rule 为指定型号构造实际生效的名单与限价；未单独设置的型号沿用密钥总范围。
func (p routingPolicy) rule(model string) modelRule {
	r := modelRule{Model: model}
	for _, candidate := range p.Rules {
		if candidate.Model == model {
			r = candidate
			break
		}
	}
	if len(r.Providers) == 0 {
		r.Providers = p.Providers
	}
	return r
}

// permits 使用正式预扣的向上取整公式比较单价。价格上限不能因缓存命中或浮点舍入被绕过。
func (r modelRule) permits(p price, ratio int64) bool {
	if len(r.Providers) > 0 && !slices.Contains(r.Providers, p.Provider) {
		return false
	}
	for _, pair := range [][2]int64{{p.Input, r.MaxInput}, {p.Output, r.MaxOutput}} {
		if pair[1] == 0 {
			continue
		}
		v, err := quote(usage{Input: 1000000}, pair[0], 0, 0, ratio, 10000)
		if err != nil || v > pair[1] {
			return false
		}
	}
	return true
}

// allowAmount 独立于钱包余额和累计额度。超过单次预留上限不得尝试冻结。
func (p routingPolicy) allowAmount(fee int64) bool {
	return p.MaxReserve == 0 || fee <= p.MaxReserve
}

// decodeRouting 严格解析整份规则。省略整个 routing 代表保留原规则，提交时必须给出完整列表，
// 拒绝空值、重复属性、未知字段或缺失字段，防止草稿读取失败被解释为解除限制。
func decodeRouting(data json.RawMessage) (routingPolicy, error) {
	var policy routingPolicy
	bad := fail(400, "请检查路由策略、商家范围与限价")
	if len(data) == 0 {
		return policy, nil
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	if !validPolicyJSON(dec, 0) {
		return policy, bad
	}
	dec = json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if dec.Decode(&policy) != nil || dec.Decode(&struct{}{}) != io.EOF || len(policy.Rules) > 100 || policy.MaxReserve < 0 || policy.MaxReserve > 9000000000000000 {
		return policy, bad
	}
	switch policy.Strategy {
	case "price", "priority", "quality":
	default:
		return policy, bad
	}
	validIDs := func(ids []string) bool {
		if ids == nil || len(ids) > 16 {
			return false
		}
		seen := map[string]bool{}
		for _, id := range ids {
			if id == "station" || !providerID.MatchString(id) || seen[id] {
				return false
			}
			seen[id] = true
		}
		return true
	}
	if !validIDs(policy.Providers) || policy.Rules == nil {
		return policy, bad
	}
	seen := map[string]bool{}
	for _, r := range policy.Rules {
		if !validName.MatchString(r.Model) || seen[r.Model] || !validIDs(r.Providers) ||
			min(r.MaxInput, r.MaxOutput) < 0 || max(r.MaxInput, r.MaxOutput) > 9000000000000000 ||
			len(r.Providers) == 0 && r.MaxInput == 0 && r.MaxOutput == 0 {
			return policy, bad
		}
		seen[r.Model] = true
		for _, id := range r.Providers {
			if len(policy.Providers) > 0 && !slices.Contains(policy.Providers, id) {
				return policy, fail(400, "模型商家不能超出密钥的商家范围")
			}
		}
	}
	return policy, nil
}

// validPolicyJSON 拒绝 encoding/json 默认会忽略的 null、覆盖同名字段或大小写别名。
// 形状只有一层策略和一层型号规则，限制深度确保畸形输入不会递归占用大量栈空间。
func validPolicyJSON(dec *json.Decoder, depth int) bool {
	if depth > 4 {
		return false
	}
	token, err := dec.Token()
	if err != nil || token == nil {
		return false
	}
	switch token {
	case json.Delim('{'):
		required := []string{"strategy", "providers", "fallback", "max_reserve", "rules"}
		if depth != 0 {
			required = []string{"model", "providers", "max_input", "max_output"}
		}
		seen := map[string]bool{}
		for dec.More() {
			key, err := dec.Token()
			name, ok := key.(string)
			if err != nil || !ok || !slices.Contains(required, name) || seen[name] || !validPolicyJSON(dec, depth+1) {
				return false
			}
			seen[name] = true
		}
		if len(seen) != len(required) {
			return false
		}
	case json.Delim('['):
		for dec.More() {
			if !validPolicyJSON(dec, depth+1) {
				return false
			}
		}
	default:
		return true
	}
	_, err = dec.Token()
	return err == nil
}

// validateRouting 只允许新增当前账户已订阅的商家和已上架的型号。原来已退订或下架的
// 规则可以保留以免编辑时扩大权限；发送时必须重新满足实时订阅、目录、型号和授权范围。
func validateRouting(ctx context.Context, tx pgx.Tx, uid int, p, old routingPolicy) error {
	ids := map[string]bool{}
	collect := func(list, prev []string) {
		for _, id := range list {
			if !slices.Contains(prev, id) {
				ids[id] = true
			}
		}
	}
	collect(p.Providers, old.Providers)
	models, prior := []string{}, []string{}
	for _, r := range old.Rules {
		prior = append(prior, r.Model)
	}
	for _, r := range p.Rules {
		models = append(models, r.Model)
		collect(r.Providers, old.rule(r.Model).Providers)
	}
	if err := validateModels(ctx, tx, models, prior); err != nil {
		return err
	}
	if len(ids) == 0 {
		return nil
	}
	names := make([]string, 0, len(ids))
	for id := range ids {
		names = append(names, id)
	}
	var n int
	if err := tx.QueryRow(ctx, "SELECT count(*) FROM provider_subscriptions WHERE uid=$1 AND provider=ANY($2)", uid, names).Scan(&n); err != nil {
		return err
	}
	if n != len(names) {
		return fail(400, "新增路由限制只能选择已订阅的商家")
	}
	return nil
}
