// 本文件按目标协议组装无状态文本历史。保留每个工具编号、参数、并行组和回填顺序，
// 不把工具输出合并进高优先级的 system 或 developer 内容。
package wire

import "encoding/json"

// writeHistory 仅使用读入时校验过的结构。原生路径保留原分块，这里只处理跨协议转换。
func (s *requestShape) writeHistory(dst requestObject, target Protocol) {
	switch target {
	case Responses:
		dst["input"] = s.responseInput()
	case Chat:
		dst["messages"] = s.chatMessages()
	case Messages:
		s.claudeMessages(dst)
	}
}

// requestTextContent 单块可用协议的字符串简写，多块仍保留边界，避免隐式引入换行或分隔符。
func requestTextContent(values []string, target Protocol) any {
	if len(values) == 1 {
		return values[0]
	}
	kind := "text"
	if target == Responses {
		kind = "input_text"
	}
	blocks := make([]requestObject, 0, len(values))
	for _, value := range values {
		blocks = append(blocks, requestObject{"type": kind, "text": value})
	}
	return blocks
}

// argumentString 仅对 Messages 中已验证的 JSON 对象执行一次编码。来自 OpenAI 的实参
// 本身就是完整 JSON 字符串，逐字保留，不能重复转义或把超大整数转换成浮点数。
func (part requestPart) argumentString() string {
	if str, ok := part.arguments.(string); ok {
		return str
	}
	// 该对象只能由 UseNumber 成功解码得到，不包含自定义编码器、指针环或非法数字。
	data, _ := json.Marshal(part.arguments)
	return string(data)
}

// responseInput 将助手正文和本地函数调用拆为独立条目，工具结果使用对应的 call_id。
func (s *requestShape) responseInput() []requestObject {
	items := make([]requestObject, 0, len(s.history))
	for _, turn := range s.history {
		for _, part := range turn.parts {
			switch part.kind {
			case "text":
				items = append(items, requestObject{"role": turn.role, "content": requestTextContent(part.text, Responses)})
			case "call":
				items = append(items, requestObject{"type": "function_call", "call_id": part.id, "name": part.name, "arguments": part.argumentString()})
			case "result":
				items = append(items, requestObject{"type": "function_call_output", "call_id": part.id, "output": requestTextContent(part.text, Responses)})
			}
		}
	}
	return items
}

// chatMessages 将每次助手回合的多次函数调用合在一个 tool_calls 数组。若工具结果后面
// 还有用户文本，先输出全部 tool 消息，再追加原用户文本。纯工具调用的 content 为 null。
func (s *requestShape) chatMessages() []requestObject {
	items := make([]requestObject, 0, len(s.history))
	for _, turn := range s.history {
		var text []string
		var calls []requestObject
		for _, part := range turn.parts {
			switch part.kind {
			case "text":
				text = append(text, part.text...)
			case "call":
				f := requestObject{"name": part.name, "arguments": part.argumentString()}
				calls = append(calls, requestObject{"type": "function", "id": part.id, "function": f})
			case "result":
				items = append(items, requestObject{"role": "tool", "tool_call_id": part.id, "content": requestTextContent(part.text, Chat)})
			}
		}
		if len(text) > 0 || len(calls) > 0 {
			msg := requestObject{"role": turn.role, "content": nil}
			if len(text) > 0 {
				msg["content"] = requestTextContent(text, Chat)
			}
			if len(calls) > 0 {
				msg["tool_calls"] = calls
			}
			items = append(items, msg)
		}
	}
	return items
}

// claudeMessages 保持开头的系统指令为独立文本块。后续系统说明保留原位置，不能前移
// 到整段历史之前。相邻 user 或 assistant 按原序合为同一轮，保留每个文本块和工具编号，
// 并行工具结果仍位于对应 user 的开头。原生 Messages 不经此转换。
func (s *requestShape) claudeMessages(dst requestObject) {
	var system []requestObject
	items := make([]requestObject, 0, len(s.history))
	for _, turn := range s.history {
		role := turn.role
		if role == "developer" {
			role = "system"
		}
		var content []requestObject
		for _, part := range turn.parts {
			switch part.kind {
			case "text":
				for _, text := range part.text {
					content = append(content, requestObject{"type": "text", "text": text})
				}
			case "call":
				content = append(content, requestObject{"type": "tool_use", "id": part.id, "name": part.name, "input": json.RawMessage(part.argumentString())})
			case "result":
				content = append(content, requestObject{"type": "tool_result", "tool_use_id": part.id, "content": requestTextContent(part.text, Messages)})
			}
		}
		if role == "system" && len(items) == 0 {
			system = append(system, content...)
			continue
		}
		if n := len(items); n > 0 && (role == "user" || role == "assistant") && items[n-1]["role"] == role {
			last := items[n-1]
			last["content"] = append(last["content"].([]requestObject), content...)
		} else {
			items = append(items, requestObject{"role": role, "content": content})
		}
	}
	if len(system) > 0 {
		dst["system"] = system
	}
	dst["messages"] = items
}
