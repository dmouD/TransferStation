// 商家内调度只在已批准且协议兼容的线路中选择。主备、权重与会话隔离在本服务完成。
// 这里最多查询只读目录，不构造推理 POST。选中后还必须在预扣事务内复核线路版本。
package station

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"slices"
	"strings"
	"time"

	"transferstation/internal/wire"
)

const standardPool = "station"

// routePools 在一次目录或选路请求内共享同一份配置。即使直连池全部停用，也不能回落旧工作空间。
type routePools struct {
	plan   *transferPlan
	groups map[string][]upstreamRoute
	states map[string]routeState
}

// poolName 将报价的空商家编号规范为平台标准池。商家不能登记成这个保留名称。
func poolName(id string) string {
	if id == "" {
		return standardPool
	}
	return id
}

// loadPools 先加载数据库的独立池，再为从未接管的池补入单线路兼容授权。
// 旧授权不参与其他池的备选，不向直连服务发送旧 Host。
func (s *Server) loadPools(ctx context.Context) (routePools, error) {
	pools := routePools{groups: map[string][]upstreamRoute{}}
	routes, err := s.directRoutes(ctx)
	if err != nil {
		return pools, err
	}
	for _, r := range routes {
		pools.groups[r.Provider] = append(pools.groups[r.Provider], r)
	}
	if len(routes) > 0 {
		if pools.states, err = s.routeStates(ctx); err != nil {
			return pools, err
		}
	}
	legacy := func(id, key string) {
		if key != "" && len(pools.groups[id]) == 0 {
			pools.groups[id] = []upstreamRoute{{Protocol: wire.Responses, Provider: id, Key: key, Origin: s.router, Host: s.host, Active: true, Compact: true, Weight: 1}}
		}
	}
	legacy(standardPool, s.key)
	for id, key := range s.providerKeys {
		legacy(id, key)
	}
	return pools, nil
}

// providerIDs 只将商家编号传入市场查询，不暴露内部线路和凭据。
func (p routePools) providerIDs() []string {
	ids := make([]string, 0, len(p.groups))
	for id := range p.groups {
		if id != standardPool {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}

// target 精确映射单条线路上的模型名。公开价格快照、权限和响应归属始终使用公开型号。
func (r upstreamRoute) target(model string) string {
	if name := r.ModelMap[model]; name != "" {
		return name
	}
	return model
}

// supports 不从别名推导额外权限。空列表只代表未进一步限制，网关还会核对销售目录与密钥授权。
func (r upstreamRoute) supports(model string, compact bool) bool {
	return (!compact || r.Compact) && (len(r.Models) == 0 || slices.Contains(r.Models, model))
}

func (p routePools) cooling(r upstreamRoute) bool {
	st := p.states[r.ID]
	return st.generation == r.Generation && st.until != nil
}

// candidates 供市场预览和真实选路共用。没有匹配的型号或能力可继续看下一家，
// 已支持但全部停用或冷却属于商家故障，跨商家必须另获授权。可用只代表通过本地检查。
// 保留冷却线路的排序位置，让选择备用线路的原因可追踪。停用线路不参与权重。
func (p routePools) candidates(provider, model string, compact bool, bound *routeBinding) ([]upstreamRoute, string) {
	list := p.groups[poolName(provider)]
	var eligible []upstreamRoute
	state := "missing"
	incompatible := false
	if len(list) == 0 {
		return nil, "unavailable"
	}
	for _, r := range list {
		if bound != nil && (r.ID != bound.id || r.Generation != bound.generation) || !r.supports(model, compact) {
			continue
		}
		if !p.plan.supports(r.Protocol) {
			incompatible = true
			continue
		}
		if state == "missing" {
			state = "unavailable"
		}
		if !r.Active {
			continue
		}
		eligible = append(eligible, r)
		if !p.cooling(r) {
			state = "available"
		}
	}
	if state == "missing" && incompatible {
		state = "protocol"
	}
	return eligible, state
}

// routeBinding 一旦有前序响应，必须严格命中原线路及凭据代次。空 ID 只匹配旧工作空间。
type routeBinding struct {
	provider, id string
	digest       string
	generation   int
}

// routeDecision 与价格版本一起穿过预扣。内部线路仅由网关使用，客户只见策略名称与选择原因。
type routeDecision struct {
	route            upstreamRoute
	strategy, reason string
	switched         bool
	skipped          []routeSkip
	previousDigest   string // 仅在预扣前复核，不持久化前序响应原文。
}

type routeSkip struct {
	Provider string `json:"provider"`
	Reason   string `json:"reason"`
}

// weightedOrder 按优先级从小到大，同级按权重无放回抽取。稳定的会话摘要生成相同的顺序，
// 没有会话提示则使用本次随机种子。配置或健康状态变化时重新分配，前序响应绑定优先于权重。
func weightedOrder(list []upstreamRoute, seed string) []upstreamRoute {
	candidates := slices.Clone(list)
	slices.SortFunc(candidates, func(a, b upstreamRoute) int {
		if a.Priority != b.Priority {
			return a.Priority - b.Priority
		}
		return strings.Compare(a.ID, b.ID)
	})
	order := make([]upstreamRoute, 0, len(list))
	digest := sha256.Sum256([]byte(seed))
	for len(candidates) > 0 {
		total := 0
		for _, r := range candidates {
			if r.Priority != candidates[0].Priority {
				break
			}
			total += r.Weight
		}
		draw := int(binary.BigEndian.Uint64(digest[:8]) % uint64(total))
		for i, r := range candidates {
			draw -= r.Weight
			if draw < 0 {
				order = append(order, r)
				candidates = slices.Delete(candidates, i, i+1)
				break
			}
		}
		digest = sha256.Sum256(digest[:])
	}
	return order
}

// probeCandidate 对每个候选单独限制目录等待。主动取消或总预算耗尽不计为上游故障。
// 只有正式目录和推理前的独立线路核对影响冷却。预览失败不累计，成功也不清除真实故障。
func (s *Server) probeCandidate(ctx context.Context, r upstreamRoute, short bool, preview *previewBudget) ([]string, error) {
	probeCtx := ctx
	if short || r.ID != "" {
		var cancel context.CancelFunc
		// 单条直连也留出一秒记录超时，不能让挂起的最后一条线路永远逃过健康采样。
		window := 5 * time.Second
		if short {
			window = 1500 * time.Millisecond
		}
		probeCtx, cancel = context.WithTimeout(ctx, window)
		defer cancel()
	}
	ids, err := s.routeCatalog(probeCtx, r, preview)
	if preview == nil && ctx.Err() == nil {
		s.healthSignal(r, true, err == nil)
	}
	return ids, err
}

// chooseRoute 只在同一报价内更换未发出推理的候选。明确缺少型号、暂不可用、目录异常三类原因
// 分开返回，交给商家策略决定能否继续。续聊甚至不能换同一商家的另一把上游密钥。
func (s *Server) chooseRoute(ctx context.Context, pools routePools, provider, model string, compact bool, bound *routeBinding, seed string, allowNext bool) (upstreamRoute, bool, string) {
	candidates, state := pools.candidates(provider, model, compact, bound)
	if state != "available" {
		return upstreamRoute{}, false, state
	}
	issue := "missing"
	order := weightedOrder(candidates, seed)
	// 运营主备顺序优先。同一级先使用原生能力，各组内部保留按会话权重抽取的顺序。
	var preview *previewBudget
	if pools.plan != nil {
		preview = pools.plan.preview
		source := pools.plan.source
		slices.SortStableFunc(order, func(a, b upstreamRoute) int {
			if a.Priority != b.Priority {
				return a.Priority - b.Priority
			}
			if a.Protocol == source && b.Protocol != source {
				return -1
			}
			if b.Protocol == source && a.Protocol != source {
				return 1
			}
			return 0
		})
	}
	for i, r := range order {
		if ctx.Err() != nil {
			return upstreamRoute{}, false, "error"
		}
		if pools.cooling(r) {
			if issue != "error" {
				issue = "unavailable"
			}
			continue
		}
		// 平台旧池历史上直接转发，不能因新增目录请求改变原有配额或依赖。
		if r.ID == "" && provider == "" {
			return r, false, ""
		}
		ids, err := s.probeCandidate(ctx, r, allowNext || i+1 < len(candidates), preview)
		if err == errPreviewLimit {
			return upstreamRoute{}, false, "budget"
		}
		if err != nil {
			issue = "error"
			continue
		}
		if slices.Contains(ids, r.target(model)) {
			return r, i > 0, ""
		}
	}
	return upstreamRoute{}, false, issue
}

// standardRoute 保持平台计费模式独立。没有平台授权时不能借用任何已订阅商家的线路。
func (s *Server) standardRoute(ctx context.Context, model string, compact bool, bound *routeBinding, seed string, plan *transferPlan) (routeDecision, error) {
	pools, err := s.loadPools(ctx)
	if err != nil {
		return routeDecision{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	pools.plan = plan
	r, switched, issue := s.chooseRoute(ctx, pools, "", model, compact, bound, seed, false)
	if issue != "" {
		if bound != nil {
			return routeDecision{}, fail(409, "原线路不可用，请开启新对话")
		}
		return routeDecision{}, routeUnavailable(issue)
	}
	reason := "standard"
	if switched {
		reason = "fallback"
	}
	if bound != nil {
		reason = "bound"
	}
	return routeDecision{route: r, strategy: "standard", reason: reason, switched: switched}, nil
}

// routeUnavailable 不暴露源、凭据、内部线路号或服务端返回的错误正文。
func routeUnavailable(issue string) error {
	switch issue {
	case "protocol":
		return fail(400, "可用线路无法完整保留请求中的协议能力，请调整参数或改用原生协议")
	case "missing":
		return fail(404, "没有支持该模型与能力的可用线路")
	case "unavailable":
		return fail(503, "当前线路已停用或处于冷却期，请稍后再试")
	default:
		return fail(502, "上游目录暂时不可用")
	}
}
