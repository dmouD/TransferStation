// 本文件从三种协议读取完整的文本历史与本地工具往返，拒绝共享远端条目、
// 多媒体输入及无法配对的工具结果。仅在请求生命周期内保留，不记录原文。
package wire

import (
	"encoding/json"
	"encoding/json/jsontext"
	"regexp"
	"strings"
	"unicode"
)

// requestTurn 按原始顺序保存内容。Messages 同一轮可能既有多个工具结果，又有新的用户文本。
type requestTurn struct {
	role  string
	parts []requestPart
}

// requestPart 的 arguments 来自 OpenAI 的 JSON 字符串或 Messages 的 JSON 对象。
// 不在筛线路时重编码工具参数；text 也可表示同一个工具结果的多个独立文本块。
type requestPart struct {
	kind      string
	text      []string
	id, name  string
	arguments any
}

// Messages 的 tool_use_id 有字符集限制。跨协议遇到不能直接表示的编号时禁止改写。
var requestMessageID = regexp.MustCompile("^[a-zA-Z0-9_-]+$")

// readHistory 校验角色、内容和工具调用归属。Responses 的 instructions 和 Messages
// 的 system 是高优先级说明，跨协议依然使用系统角色，不能拼入用户指令。
func (s *requestShape) readHistory(p Protocol) bool {
	b := s.body
	if raw, ok := b["system"]; ok {
		system, valid := reqTexts(raw, Messages, false)
		if !valid {
			return false
		}
		s.history = append(s.history, requestTurn{"system", []requestPart{{kind: "text", text: system}}})
	}
	if p == Responses {
		if raw, ok := b["instructions"]; ok {
			s.history = append(s.history, requestTurn{"system", []requestPart{{kind: "text", text: []string{reqString(raw)}}}})
		}
		if text, ok := b["input"].(string); ok {
			s.history = append(s.history, requestTurn{"user", []requestPart{{kind: "text", text: []string{text}}}})
			return true
		}
	}
	items, ok := b["messages"].([]any)
	if p == Responses {
		items, ok = b["input"].([]any)
	}
	if !ok || len(items) == 0 {
		return false
	}
	for _, raw := range items {
		m := reqMap(raw)
		var valid bool
		switch p {
		case Chat:
			valid = s.readChatTurn(m)
		case Messages:
			valid = s.readMessageTurn(m)
		case Responses:
			valid = s.readResponseItem(m)
		}
		if !valid {
			return false
		}
	}
	// 全是高优先级说明的 OpenAI 请求转过去会只剩顶层 system。Messages 要求
	// 非空消息列表，不能补造一条空用户消息来改变语义。
	if p != Messages {
		s.noMessages = true
		for _, turn := range s.history {
			if turn.role == "user" || turn.role == "assistant" {
				s.noMessages = false
				break
			}
		}
	}
	// Messages 末尾的 assistant 表示续写，不等价于请求生成一个全新回合。
	if s.history[len(s.history)-1].role == "assistant" {
		if p == Messages {
			s.nativeOnly = true
		} else {
			s.noMessages = true
		}
	}
	return s.validToolHistory(p)
}

// reqTexts 只解析真正的文本块。工具实参中即使有 type、file_id 或 cache_control
// 这些同名属性，也仍然只是本地函数的业务数据。
func reqTexts(raw any, p Protocol, assistant bool) ([]string, bool) {
	if text, ok := raw.(string); ok {
		return []string{text}, true
	}
	items, ok := raw.([]any)
	if !ok || len(items) == 0 {
		return nil, false
	}
	values := make([]string, 0, len(items))
	for _, item := range items {
		block := reqMap(item)
		text, ok := block["text"].(string)
		if _, set := block["cache_control"]; set && p == Responses {
			return nil, false
		}
		if !ok || !stripRequestCache(block) {
			return nil, false
		}
		if p == Messages {
			if !validMessageText(block) {
				return nil, false
			}
		} else if p == Responses && assistant && block["type"] == "output_text" {
			if !reqFields(block, "type", "text", "annotations", "logprobs") || !reqEmptyList(block, "annotations") || !reqEmptyList(block, "logprobs") {
				return nil, false
			}
		} else if !reqFields(block, "type", "text") || p == Responses && block["type"] != "input_text" || p != Responses && block["type"] != "text" {
			return nil, false
		}
		values = append(values, text)
	}
	return values, true
}

// validMessageText 允许 SDK 把没有来源的文本按上游原样带回。非空 citations 可能引用
// 远端文档或托管搜索结果，本服务不具备核验这些引用归属的能力。
func validMessageText(block requestObject) bool {
	return block["type"] == "text" && reqFields(block, "type", "text", "citations") &&
		(block["citations"] == nil || reqEmptyList(block, "citations"))
}

// reqEmptyList 接受省略或确实为空的诊断数组，不能丢弃带来源引用的注释。
func reqEmptyList(m requestObject, key string) bool {
	v, exists := m[key]
	a, ok := v.([]any)
	return !exists || ok && len(a) == 0
}

// readChatTurn 只有带 tool_calls 的助手消息可以缺省 content 或传 null。
// 工具结果通过 tool_call_id 配对，不按客户端返回顺序猜测属于哪一个函数。
func (s *requestShape) readChatTurn(m requestObject) bool {
	role := reqString(m["role"])
	turn := requestTurn{role: role}
	if !stripRequestCache(m) {
		return false
	}
	switch role {
	case "assistant":
		if !reqFields(m, "role", "content", "tool_calls", "refusal", "annotations", "reasoning_content") ||
			m["refusal"] != nil || !reqEmptyList(m, "annotations") {
			return false
		}
		if value, present := m["reasoning_content"]; present {
			if _, ok := value.(string); !ok {
				return false
			}
			s.nativeOnly = true
		}
	case "user", "system", "developer":
		if !reqFields(m, "role", "content") {
			return false
		}
	case "tool":
		if !reqFields(m, "role", "content", "tool_call_id") {
			return false
		}
		turn.role = "user"
	default:
		return false
	}
	if role != "assistant" || m["content"] != nil {
		text, ok := reqTexts(m["content"], Chat, role == "assistant")
		if !ok {
			return false
		}
		part := requestPart{kind: "text", text: text}
		if role == "tool" {
			part.kind, part.id = "result", reqString(m["tool_call_id"])
		}
		turn.parts = append(turn.parts, part)
	}
	if raw, present := m["tool_calls"]; present {
		calls, ok := raw.([]any)
		if !ok {
			return false
		}
		for _, item := range calls {
			c := reqMap(item)
			f := reqMap(c["function"])
			if !reqFields(c, "type", "id", "function") || c["type"] != "function" || !reqFields(f, "name", "arguments") {
				return false
			}
			turn.parts = append(turn.parts, requestPart{kind: "call", id: reqString(c["id"]), name: reqString(f["name"]), arguments: f["arguments"]})
		}
	}
	s.history = append(s.history, turn)
	return len(turn.parts) > 0
}

// readResponseItem 只接受内联历史。完成条目的 id 是原端点的展示编号，跨协议仅保留
// 真正连接函数及回填的 call_id，不向新线路提交任何外部状态引用。
func (s *requestShape) readResponseItem(m requestObject) bool {
	if status, exists := m["status"]; exists && status != "completed" {
		return false
	}
	if id, exists := m["id"]; exists && reqString(id) == "" {
		return false
	}
	kind, exists := m["type"]
	if !exists {
		kind = "message"
	}
	turn := requestTurn{role: reqString(m["role"])}
	switch kind {
	case "message":
		if !reqFields(m, "id", "type", "role", "content", "status") || !reqEnum(turn.role, "user", "assistant", "system", "developer") {
			return false
		}
		text, ok := reqTexts(m["content"], Responses, turn.role == "assistant")
		if !ok {
			return false
		}
		turn.parts = []requestPart{{kind: "text", text: text}}
	case "function_call":
		if !reqFields(m, "id", "type", "call_id", "namespace", "name", "arguments", "status") {
			return false
		}
		if _, ok := m["namespace"]; ok && reqString(m["namespace"]) == "" {
			return false
		}
		turn.role = "assistant"
		turn.parts = []requestPart{{kind: "call", id: reqString(m["call_id"]), name: s.alias(reqString(m["namespace"]), reqString(m["name"])), arguments: m["arguments"]}}
	case "function_call_output":
		if !reqFields(m, "id", "type", "call_id", "output", "status") {
			return false
		}
		text, ok := reqTexts(m["output"], Responses, false)
		if !ok {
			return false
		}
		turn.role = "user"
		turn.parts = []requestPart{{kind: "result", id: reqString(m["call_id"]), text: text}}
	default:
		return false
	}
	// Responses 的并行调用分散在多个条目，Chat 需要放在同一个 assistant.tool_calls。
	if n := len(s.history); n > 0 && turn.role == "assistant" && s.history[n-1].role == "assistant" {
		s.history[n-1].parts = append(s.history[n-1].parts, turn.parts...)
	} else {
		s.history = append(s.history, turn)
	}
	return true
}

// readMessageTurn 保留原生思考签名与工具失败标志。另一种协议没有能逐项重放这些
// 字段的等价形式，必须在预检时拒绝跨协议，不能把失败的本地命令当成成功结果。
func (s *requestShape) readMessageTurn(m requestObject) bool {
	if !reqFields(m, "role", "content") || !reqEnum(m["role"], "user", "assistant", "system") {
		return false
	}
	turn := requestTurn{role: reqString(m["role"])}
	if text, ok := m["content"].(string); ok {
		turn.parts = []requestPart{{kind: "text", text: []string{text}}}
	} else {
		blocks, ok := m["content"].([]any)
		if !ok || len(blocks) == 0 {
			return false
		}
		for _, raw := range blocks {
			block := reqMap(raw)
			if !stripRequestCache(block) {
				return false
			}
			switch block["type"] {
			case "text":
				text, ok := block["text"].(string)
				if !ok || !validMessageText(block) {
					return false
				}
				turn.parts = append(turn.parts, requestPart{kind: "text", text: []string{text}})
			case "tool_use":
				if turn.role != "assistant" || !reqFields(block, "type", "id", "name", "input", "caller") || reqMap(block["input"]) == nil {
					return false
				}
				if caller, ok := block["caller"]; ok && (!reqFields(reqMap(caller), "type") || reqMap(caller)["type"] != "direct") {
					return false
				}
				turn.parts = append(turn.parts, requestPart{kind: "call", id: reqString(block["id"]), name: reqString(block["name"]), arguments: block["input"]})
			case "tool_result":
				if turn.role != "user" || !reqFields(block, "type", "tool_use_id", "content", "is_error") || !reqOptionalBool(block, "is_error") {
					return false
				}
				content, hasContent := block["content"]
				if !hasContent {
					content = ""
				}
				text, valid := reqTexts(content, Messages, false)
				if !valid {
					return false
				}
				s.nativeOnly = s.nativeOnly || block["is_error"] == true
				turn.parts = append(turn.parts, requestPart{kind: "result", id: reqString(block["tool_use_id"]), text: text})
			case "thinking":
				if _, ok := block["thinking"].(string); !ok || turn.role != "assistant" ||
					!reqFields(block, "type", "thinking", "signature") || reqString(block["signature"]) == "" {
					return false
				}
				s.nativeOnly = true
			case "redacted_thinking":
				if turn.role != "assistant" || !reqFields(block, "type", "data") || reqString(block["data"]) == "" {
					return false
				}
				s.nativeOnly = true
			default:
				return false
			}
		}
	}
	s.history = append(s.history, turn)
	return true
}

// validToolHistory 要求每批调用全部、且仅一次地被后续工具结果覆盖。允许结果乱序，
// 禁止孤立回填、同编号重用及夹在并行结果之间的新指令，防止跨协议重排造成错配。
func (s *requestShape) validToolHistory(p Protocol) bool {
	seen, pending := map[string]bool{}, map[string]bool{}
	replying := false
	for _, turn := range s.history {
		hasText := false
		for _, part := range turn.parts {
			switch part.kind {
			case "call":
				if seen[part.id] || replying && len(pending) != 0 || !s.validToolCall(p, part) {
					return false
				}
				seen[part.id], pending[part.id], replying = true, true, false
			case "result":
				if !pending[part.id] || hasText {
					return false
				}
				delete(pending, part.id)
				replying = true
			case "text":
				if len(pending) != 0 {
					if turn.role != "assistant" || replying {
						return false
					}
					s.noChat = true
				}
				hasText = true
			}
		}
	}
	s.priorIDs = seen
	return len(pending) == 0
}

// validCallID 同时约束历史和待回填的输出，避免生成下一轮无法配对的编号。
func validCallID(id string) bool {
	return id != "" && strings.IndexFunc(id, unicode.IsSpace) < 0 && strings.IndexFunc(id, unicode.IsControl) < 0
}

// validToolCall 要求输入是完整 JSON 对象，并保留原始数字。OpenAI 的参数来自字符串，
// 不能把截断片段或数组当作 Messages 的 input，也不能生成新的调用编号代替原编号。
func (s *requestShape) validToolCall(p Protocol, part requestPart) bool {
	if !s.validToolName(p, part.name) || !validCallID(part.id) {
		return false
	}
	if !requestMessageID.MatchString(part.id) {
		if p == Messages {
			return false
		}
		s.noMessages = true
	}
	if p == Messages {
		return reqMap(part.arguments) != nil
	}
	return validHistoryArguments(reqString(part.arguments))
}

// validHistoryArguments 对客户传入的内嵌参数字符串单独执行对象和唯一键检查。
// 普通文本无需按 JSON 解释。已解析的 Messages 对象由 decodeFields 检查。
func validHistoryArguments(raw string) bool {
	return strings.HasPrefix(strings.TrimLeft(raw, " \t\r\n"), "{") && jsontext.Value(raw).IsValid()
}

// validToolArguments 核验上游完成的工具参数能否作为对象编码。保持终态计量规则独立于入站校验，
// 截断及拒答仍由 Reply.finish 直接结算已核实的用量。
func validToolArguments(raw string) bool {
	return strings.HasPrefix(strings.TrimLeft(raw, " \t\r\n"), "{") && json.Valid([]byte(raw))
}
