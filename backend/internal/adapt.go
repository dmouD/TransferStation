// 入口和出站协议完全由固定路径、运营登记决定。转换只在选路前验证、预扣前编码，
// 已发送推理不因转换失败而改投其他商家。这里不缓存请求正文到任何全局对象。
package station

import (
	"encoding/json"
	"strings"

	"github.com/gin-gonic/gin"
	"transferstation/internal/wire"
)

// transferPlan 在一次请求内共享入口协议和解析结果。非空请求只在选路时检查一次每种出站协议。
// 预览没有历史消息，按请求协议的基础文本能力进行比较。空计划只用于兼容旧的只读目录。
type transferPlan struct {
	source     wire.Protocol
	request    *wire.Request
	compatible map[wire.Protocol]bool
	preview    *previewBudget // 仅免费比价分配，按请求跨商家、线路和目录分页共享。
}

// requestPlan 在任何目录探测前检查输出上限、流式开关和非 Responses 的协议结构。
// Compact 仍由原生路径校验，不接受替代协议或客户设置的输出上限。
func requestPlan(c *gin.Context, body map[string]json.RawMessage, limit int) (*transferPlan, error) {
	source := wire.Responses
	switch c.Request.URL.Path {
	case "/v1/messages":
		source = wire.Messages
	case "/v1/chat/completions":
		source = wire.Chat
	case "/v1/responses", "/v1/responses/compact":
	default:
		return nil, fail(404, "接口不存在")
	}
	request, err := wire.Parse(source, body, limit)
	if err != nil {
		return nil, fail(400, err.Error())
	}
	return &transferPlan{source: source, request: request, compatible: make(map[wire.Protocol]bool)}, nil
}

// supports 在优先级、权重抽样之前排除无法承载本次历史和工具的线路。
// 同一请求的目录预检按顺序执行，不会在并发探测的目录合并路径中修改此映射。
func (p *transferPlan) supports(target wire.Protocol) bool {
	if p == nil {
		return true
	}
	if p.request == nil {
		return p.source.Supports(target)
	}
	if ok, seen := p.compatible[target]; seen {
		return ok
	}
	ok := p.request.Compatible(target)
	p.compatible[target] = ok
	return ok
}

// inboundPath 是质量统计和最终账单的客户维度，不使用线路转换后的 URL。
func (p *transferPlan) inboundPath(compact bool) string {
	if compact {
		return "/v1/responses/compact"
	}
	if p == nil {
		return wire.Responses.Path()
	}
	return p.source.Path()
}

// encode 保留原生 Responses、Compact 和续聊语义。其他组合由协议包重新构建，
// 只在此处带入网关生成的租户命名空间和最终模型别名，禁止客户指定授权或路径。
func (p *transferPlan) encode(body map[string]json.RawMessage, r upstreamRoute, model, path string) (string, []byte, error) {
	if p.source == wire.Responses && r.Protocol == wire.Responses {
		data, err := json.Marshal(body)
		return path, data, err
	}
	if strings.HasSuffix(path, "/compact") || !p.supports(r.Protocol) {
		return "", nil, routeUnavailable("protocol")
	}
	data, err := p.request.Encode(r.Protocol, r.target(model), str(body["prompt_cache_key"]), str(body["safety_identifier"]))
	if err != nil {
		return "", nil, fail(400, err.Error())
	}
	if len(data) > 16<<20 {
		return "", nil, fail(413, "转换后请求超过 16 MiB")
	}
	return r.Protocol.Path(), data, nil
}
