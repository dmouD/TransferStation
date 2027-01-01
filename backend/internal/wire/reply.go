// 上游计量与对客表现分开。这里只临时保存本次响应的逻辑输出，绝不读取请求提供的
// 用量或根据输出长度推算费用。原生 Responses 沿用网关原有的绑定及 Compact 处理。
package wire

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

// Tokens 中 Input 包含缓存读取，单位均为 Token。nil 代表上游没有足够的结算依据。
type Tokens struct{ Input, Cached, Output int64 }

// counts 用指针区分未上报与真实 0。Messages 的 Input 不含缓存，Chat 的 Prompt 已含缓存。
// 缓存写入没有单独定价，主动请求已被清理，若仍发生则保留请求等待人工核对。
type counts struct {
	Input      *int64 `json:"input_tokens"`
	Output     *int64 `json:"output_tokens"`
	Prompt     *int64 `json:"prompt_tokens"`
	Completion *int64 `json:"completion_tokens"`
	Total      *int64 `json:"total_tokens"`
	Read       *int64 `json:"cache_read_input_tokens"`
	Write      int64  `json:"cache_creation_input_tokens"`
	Creation   struct {
		Short int64 `json:"ephemeral_5m_input_tokens"`
		Long  int64 `json:"ephemeral_1h_input_tokens"`
	} `json:"cache_creation"`
	ServerUse    map[string]int64 `json:"server_tool_use"`
	InputDetails struct {
		Cached int64 `json:"cached_tokens"`
	} `json:"input_tokens_details"`
	PromptDetails struct {
		Cached int64 `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
}

// unpriced 识别额外计费类型。即使缓存写入总数缺失，也不能忽略分时段写缓存或托管工具计数。
func (c counts) unpriced() bool {
	if c.Write != 0 || c.Creation.Short != 0 || c.Creation.Long != 0 {
		return true
	}
	for _, n := range c.ServerUse {
		if n != 0 {
			return true
		}
	}
	return false
}

// tokens 对三种终态使用相同的范围检查。先核实各分量再相加，避免异常计数溢出。
func (c counts) tokens(p Protocol) *Tokens {
	const limit = 10_000_000
	input, output, cache := c.Input, c.Output, c.InputDetails.Cached
	if p == Chat {
		input, output, cache = c.Prompt, c.Completion, c.PromptDetails.Cached
	}
	if p == Messages {
		cache = 0
		if c.Read != nil {
			cache = *c.Read
		}
	}
	if input == nil || output == nil || *input < 0 || *input > limit || *output < 0 || *output > limit || cache < 0 || cache > limit || c.unpriced() {
		return nil
	}
	n := *input
	if p == Messages {
		n += cache
	}
	if n > limit || n < cache || c.Total != nil && *c.Total != n+*output {
		return nil
	}
	return &Tokens{n, cache, *output}
}

// usageFields 只为转换后的客户端重建用量结构。原生上游的完整用量随原事件保留。
func (m *Tokens) usageFields(p Protocol) object {
	if m == nil {
		return nil
	}
	switch p {
	case Messages:
		return object{"input_tokens": m.Input - m.Cached, "cache_read_input_tokens": m.Cached, "cache_creation_input_tokens": 0, "output_tokens": m.Output}
	case Chat:
		return object{"prompt_tokens": m.Input, "prompt_tokens_details": object{"cached_tokens": m.Cached}, "completion_tokens": m.Output, "total_tokens": m.Input + m.Output}
	default:
		return object{"input_tokens": m.Input, "input_tokens_details": object{"cached_tokens": m.Cached}, "output_tokens": m.Output, "total_tokens": m.Input + m.Output}
	}
}

type object = map[string]any

// ResponsesTokens 供原生 Responses 和 Compact 复用相同的计量边界。
// 缺失计数、总数矛盾或含未定价能力时返回 nil，不能把解码失败记成免费调用。
func ResponsesTokens(raw json.RawMessage) *Tokens {
	var c counts
	if json.Unmarshal(raw, &c) != nil {
		return nil
	}
	return c.tokens(Responses)
}

// toolCall 在内存中按工具序号累积参数。多项并行工具可交错到达，不能把不同 ID 的 JSON 拼在一起。
type toolCall struct {
	id, name, namespace string
	itemID              string // Responses 事件条目编号，与下一轮用于回填的 call_id 不同。
	status              string // 已收到的 Responses 工具状态，不能仅凭整条响应完成就当作可执行。
	args                strings.Builder
}

// Reply 只在处理一条请求的协程内使用。Done 代表协议完整结束，Limited 表示上限或拒答，
// 两者可以同时成立。只有 Usage 非空才提供结算依据，不能从结束原因推算用量。
// 跨协议生成的编号仅用于本次输出和 SSE 事件关联，不能成为下一轮的上游响应引用。
type Reply struct {
	Done, Limited bool
	Usage         *Tokens

	up, client        Protocol
	id, model         string
	created           int64
	text              strings.Builder
	calls             map[int]*toolCall
	functions         map[string]functionRef
	priorIDs          map[string]bool
	callIDs           map[string]bool // 本轮已占用的调用编号，与只读的历史编号分开。
	singleTool        bool
	stop              string
	upstreamID        string
	usage             counts
	reportedInput     *int64 // Messages 同一快照的总量减输出，仅校验含缓存的输入，不能替代真实分量。
	invalidUsage      bool
	gotUsage          bool
	closed            bool // 已消费普通快照或流解码、写入失败，调用方不可再追加事件。
	started, textOpen bool
	sequence, block   int
	blockType         string
	lastBlock         int
	size              int
}

// NewReply 使用网关生成的请求号合成输出编号，不把上游中间对象的内部模型别名传给客户。
// 未提供本轮声明时默认禁止调用工具，网关通过 Request.Reply 注入允许的函数。
func NewReply(up, client Protocol, model, requestID string) *Reply {
	return &Reply{up: up, client: client, model: model, id: strings.TrimPrefix(requestID, "req_"), created: time.Now().Unix(),
		calls: make(map[int]*toolCall), block: -1, lastBlock: -1}
}

var errReply = errors.New("上游响应格式无效或未正常结束")

// call 根据稳定索引归并工具片段。重复声明只能与原有名称和调用 ID 完全相同。
// 名字首次出现时立即检查本轮权限，原生流也不应先发出已知越界的调用再补错误。
func (r *Reply) call(index int, id, name string) (*toolCall, error) {
	if index < 0 || index > 4095 || len(r.functions) == 0 {
		return nil, errReply
	}
	v := r.calls[index]
	if v == nil {
		if r.singleTool && len(r.calls) > 0 {
			return nil, errReply
		}
		v = &toolCall{}
	}
	if id != "" {
		if v.id != "" && v.id != id || r.priorIDs[id] || !validCallID(id) ||
			r.client == Messages && !requestMessageID.MatchString(id) || v.id == "" && r.callIDs[id] {
			return nil, errReply
		}
	}
	if name != "" {
		if _, ok := r.functions[name]; !ok || v.name != "" && v.name != name {
			return nil, errReply
		}
		v.name = name
	}
	// 编号与函数权限必须全部通过，才可把该片段并入当前调用并占用编号。
	if id != "" && v.id == "" {
		if r.callIDs == nil {
			r.callIDs = make(map[string]bool)
		}
		r.callIDs[id], v.id = true, id
	}
	r.calls[index] = v
	return v, nil
}

// tools 按上游约定的输出顺序排列。只在终态一次性验证完整的 JSON 对象，保留大整数原文。
func (r *Reply) tools() []*toolCall {
	result := make([]*toolCall, 0, len(r.calls))
	for _, i := range slices.Sorted(maps.Keys(r.calls)) {
		result = append(result, r.calls[i])
	}
	return result
}

// finish 仅由各协议确认终态后调用。校验结束原因与可执行工具参数，缺少用量不伪造零费用。
// 已收到真实终态后即使下游写入中断，网关仍可以按上游原始用量结算。
func (r *Reply) finish() error {
	if r.Done || r.upstreamID == "" || r.stop == "" {
		return errReply
	}
	// 上限和拒答可能截在参数串中间。仍须确认每个调用的编号及已授权名称，
	// 但不能用参数能否执行来决定上游终态和用量是否可信。
	limited := r.stop == "length" || r.stop == "content_filter"
	for _, c := range r.calls {
		if c.id == "" || c.name == "" {
			return errReply
		}
		if limited {
			continue
		}
		if c.status == "incomplete" || c.status == "in_progress" || !validToolArguments(c.args.String()) {
			return errReply
		}
		ref := r.functions[c.name]
		c.name, c.namespace = ref.name, ref.namespace
	}
	switch r.stop {
	case "length", "content_filter":
		r.Limited = true
		// 原生响应保留真实分片和停止原因，不补全参数。清除内部调用，
		// 确保跨协议输出不把残片或空占位对象合成为可执行工具。
		clear(r.calls)
	case "tool_calls":
		if len(r.calls) == 0 {
			return errReply
		}
	case "stop":
		if len(r.calls) > 0 {
			// Responses 的本地工具以输出类型表达。其他协议必须显式返回相应终止原因。
			if r.up != Responses {
				return errReply
			}
			r.stop = "tool_calls"
		}
	default:
		return errReply
	}
	if !r.invalidUsage {
		r.Usage = r.usage.tokens(r.up)
		if r.Usage != nil && r.reportedInput != nil && r.Usage.Input != *r.reportedInput {
			r.Usage = nil
		}
	}
	r.Done = true
	return nil
}

// publicModel 只更新消息对象本身的模型字段。输出文本、工具参数或思考签名中的字符串不替换。
func (r *Reply) publicModel(raw []byte, nested bool) ([]byte, error) {
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil || obj == nil {
		return nil, errReply
	}
	if nested {
		message, err := r.publicModel(obj["message"], false)
		if err != nil {
			return nil, err
		}
		obj["message"] = message
	} else if _, ok := obj["model"]; ok {
		obj["model"], _ = json.Marshal(r.model)
	} else {
		return raw, nil
	}
	return json.Marshal(obj)
}

// responseItem 给转换出的本地工具分配当前响应内唯一的条目编号，回填仍使用原始 call_id。
func (r *Reply) responseItem(c *toolCall, i int, done bool) object {
	status, args := "in_progress", ""
	if done {
		status, args = "completed", c.args.String()
	}
	item := object{"id": fmt.Sprintf("fc_%s_%d", r.id, i), "type": "function_call", "call_id": c.id, "name": c.name, "arguments": args, "status": status}
	if c.namespace != "" {
		item["namespace"] = c.namespace
	}
	return item
}

// textPart 生成可直接用于 Responses 正文与内容事件的文本片段。
func textPart(s string) object {
	return object{"type": "output_text", "text": s, "annotations": []string{}}
}

// textItem 使用稳定的消息 ID 匹配首帧、增量和最后的输出快照。
func (r *Reply) textItem(done bool) object {
	item := object{"type": "message", "id": "msg_" + r.id, "role": "assistant", "status": "in_progress", "content": []object{}}
	if done {
		item["status"] = "completed"
		item["content"] = []object{textPart(r.text.String())}
	}
	return item
}

// responseBody 为 Codex 返回完整输出。客户端需显式回填下一轮历史，转换编号没有续聊授权。
func (r *Reply) responseBody(done bool) object {
	result := object{"object": "response", "id": "resp_" + r.id, "model": r.model, "created_at": r.created, "status": "in_progress",
		"output": []object{}, "usage": nil, "error": nil, "incomplete_details": nil}
	if !done {
		return result
	}
	result["status"] = "completed"
	if r.Limited {
		reason := "max_output_tokens"
		if r.stop == "content_filter" {
			reason = "content_filter"
		}
		result["status"] = "incomplete"
		result["incomplete_details"] = object{"reason": reason}
	}
	out := []object{}
	if r.text.Len() > 0 || len(r.calls) == 0 {
		out = append(out, r.textItem(true))
	}
	for i, c := range r.tools() {
		out = append(out, r.responseItem(c, i, true))
	}
	result["output"] = out
	result["usage"] = r.Usage.usageFields(Responses)
	return result
}

// messagesStop 转换正常、工具、上限和拒绝等结束原因。
func (r *Reply) messagesStop() string {
	switch r.stop {
	case "tool_calls":
		return "tool_use"
	case "length":
		return "max_tokens"
	case "content_filter":
		return "refusal"
	}
	return "end_turn"
}

// messageBody 的流式首帧只能给出暂时计数，最终 message_delta 覆盖为上游报告的累计值。
// 普通响应缺用量时显式保留 null，不把初值用于账务。
func (r *Reply) messageBody(done bool) object {
	result := object{"type": "message", "id": "msg_" + r.id, "role": "assistant", "model": r.model, "content": []object{}, "stop_reason": nil, "stop_sequence": nil, "usage": object{"input_tokens": 0, "output_tokens": 0}}
	if !done {
		return result
	}
	parts := []object{}
	if r.text.Len() > 0 || len(r.calls) == 0 {
		parts = append(parts, object{"type": "text", "text": r.text.String()})
	}
	for _, c := range r.tools() {
		parts = append(parts, object{"type": "tool_use", "id": c.id, "name": c.name, "input": json.RawMessage(c.args.String())})
	}
	result["content"] = parts
	result["stop_reason"] = r.messagesStop()
	result["usage"] = r.Usage.usageFields(Messages)
	return result
}

// chatTool 使用原始参数 JSON 字符串。普通响应无需为工具添加分片序号。
func chatTool(c *toolCall, i int) object {
	value := object{"id": c.id, "type": "function", "function": object{"name": c.name, "arguments": c.args.String()}}
	if i >= 0 {
		value["index"] = i
	}
	return value
}

// chatBody 将文本和并行工具写入同一条候选，不允许把多候选拆成多个计费请求。
func (r *Reply) chatBody() object {
	msg := object{"role": "assistant", "content": r.text.String()}
	if len(r.calls) > 0 {
		if r.text.Len() == 0 {
			msg["content"] = nil
		}
		tools := []object{}
		for _, c := range r.tools() {
			tools = append(tools, chatTool(c, -1))
		}
		msg["tool_calls"] = tools
	}
	return object{"id": "chatcmpl-" + r.id, "object": "chat.completion", "created": r.created, "model": r.model,
		"choices": []object{{"index": 0, "message": msg, "finish_reason": r.stop}}, "usage": r.Usage.usageFields(Chat)}
}
