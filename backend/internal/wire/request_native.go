// 原生 Responses 的额外能力是有范围的内联历史、本地工具和已绑定的前序响应。
// 本文件只检查协议层结构。客户、模型、商家与具体线路的归属由网关在预扣前再次核对。
package wire

import "math"

// nativeOption 补充通用选项无法表达的原生字段。未定价的服务档、延长缓存、
// 后台任务和托管资源没有默认放行路径。工具和输入在所有字段解码完毕后统一检查。
func nativeOption(key string, value any) bool {
	switch key {
	case "previous_response_id":
		return validCallID(reqString(value))
	case "additional_tools":
		return true
	case "truncation":
		return value == "auto"
	case "reasoning":
		m := reqMap(value)
		effort, hasEffort := m["effort"]
		summary, hasSummary := m["summary"]
		return reqFields(m, "effort", "summary") && (!hasEffort || reqEffort(effort)) &&
			(!hasSummary || summary == nil || reqEnum(summary, "auto", "concise", "detailed"))
	}
	return false
}

// nativeResponses 只接收可按现有 Token 单价结算的字段。Compact 使用模型固定上限，
// 允许 SDK 显式关闭流式输出，发出时不附加普通端点的控制字段。
func nativeResponses(body requestObject, compact bool) bool {
	if compact {
		if !reqFields(body, "model", "input", "instructions", "previous_response_id", "tools", "reasoning", "service_tier", "stream") || body["stream"] == true {
			return false
		}
		delete(body, "stream")
	}
	tools := nativeTools{}
	for _, key := range []string{"tools", "additional_tools"} {
		if raw, ok := body[key]; ok && !tools.register(raw, "") {
			return false
		}
	}
	if choice, ok := body["tool_choice"]; ok && !tools.permits(choice) {
		return false
	}
	// 保留只带前序响应的续聊和空历史压缩，不能用未识别的远端资源替代内联数据。
	raw, ok := body["input"]
	if !ok {
		return true
	}
	switch value := raw.(type) {
	case string:
		return true
	case []any:
		for _, v := range value {
			if !nativeItem(reqMap(v)) {
				return false
			}
		}
		return true
	}
	return false
}

// nativeItem 对每种历史条目分别限定字段。内联文字、函数参数和工具结果是业务数据，
// 不按关键词递归猜测其用途。id 只伴随完整内容，不能凭编号单独请求远端条目。
func nativeItem(m requestObject) bool {
	if m == nil {
		return false
	}
	if id, ok := m["id"]; ok && !validCallID(reqString(id)) {
		return false
	}
	if status, ok := m["status"]; ok && !reqEnum(status, "completed", "incomplete", "in_progress") {
		return false
	}
	if ns, ok := m["namespace"]; ok && !requestToolName.MatchString(reqString(ns)) {
		return false
	}
	if caller, ok := m["caller"]; ok && (!reqFields(reqMap(caller), "type") || reqMap(caller)["type"] != "direct") {
		return false
	}
	kind, hasType := m["type"]
	if !hasType {
		kind = "message"
	}
	switch kind {
	case "message":
		if !reqFields(m, "type", "role", "content", "id", "status", "phase") || !reqEnum(m["role"], "user", "developer", "system", "assistant") {
			return false
		}
		assistant := m["role"] == "assistant"
		if v, ok := m["phase"]; ok && v != nil && (!assistant || !reqEnum(v, "commentary", "final_answer")) {
			return false
		}
		_, ok := reqTexts(m["content"], Responses, assistant)
		return ok
	case "function_call", "custom_tool_call":
		if !validCallID(reqString(m["call_id"])) || !requestToolName.MatchString(reqString(m["name"])) {
			return false
		}
		if kind == "custom_tool_call" {
			_, ok := m["input"].(string)
			return ok && reqFields(m, "type", "id", "status", "call_id", "name", "namespace", "input", "caller")
		}
		// 参数是内嵌的 JSON 字符串，外层解码不会检查其中的结构。保留原字符串和数字精度。
		args := reqString(m["arguments"])
		return reqFields(m, "type", "id", "status", "call_id", "name", "namespace", "arguments", "caller") &&
			validHistoryArguments(args)
	case "function_call_output", "custom_tool_call_output":
		if !reqFields(m, "type", "id", "status", "call_id", "output", "name", "namespace", "caller") || !validCallID(reqString(m["call_id"])) {
			return false
		}
		if name, ok := m["name"]; ok && !requestToolName.MatchString(reqString(name)) {
			return false
		}
		_, ok := reqTexts(m["output"], Responses, false)
		return ok
	case "reasoning":
		if !reqFields(m, "type", "id", "status", "summary", "content", "encrypted_content") {
			return false
		}
		encrypted, hasEncrypted := m["encrypted_content"]
		if hasEncrypted && encrypted != nil && reqString(encrypted) == "" {
			return false
		}
		summary, summaryOK := reasoningBlocks(m, "summary", "summary_text")
		content, contentOK := reasoningBlocks(m, "content", "reasoning_text")
		return summaryOK && contentOK && (reqString(encrypted) != "" || summary || content)
	case "compaction":
		return reqFields(m, "type", "id", "encrypted_content") && reqString(m["encrypted_content"]) != ""
	case "local_shell_call":
		return reqFields(m, "type", "id", "status", "call_id", "action") && validCallID(reqString(m["call_id"])) && localShellHistory(reqMap(m["action"]))
	case "local_shell_call_output":
		_, ok := m["output"].(string)
		return ok && reqFields(m, "type", "id", "status", "output") && validCallID(reqString(m["id"]))
	}
	return false
}

// reasoningBlocks 分别返回是否有实际文字和结构是否合法。空摘要可以随密文出现，
// 但空列表本身不能使只有编号的远端引用成为内联历史。
func reasoningBlocks(m requestObject, key, kind string) (hasText, valid bool) {
	v, exists := m[key]
	if !exists {
		return false, true
	}
	list, ok := v.([]any)
	if !ok {
		return false, false
	}
	for _, value := range list {
		block := reqMap(value)
		text, ok := block["text"].(string)
		if !ok || !reqFields(block, "type", "text") || block["type"] != kind {
			return false, false
		}
		hasText = hasText || text != ""
	}
	return hasText, true
}

// localShellHistory 仅接受客户端已发生的本地工具历史，网关从不执行其中的操作或选择远端容器。
func localShellHistory(action requestObject) bool {
	if !reqFields(action, "type", "command", "env", "timeout_ms", "user", "working_directory") || action["type"] != "exec" {
		return false
	}
	commands, ok := action["command"].([]any)
	if !ok || len(commands) == 0 {
		return false
	}
	for _, cmd := range commands {
		if _, ok := cmd.(string); !ok {
			return false
		}
	}
	if v, set := action["env"]; set {
		if reqMap(v) == nil {
			return false
		}
		for _, value := range reqMap(v) {
			if _, ok := value.(string); !ok {
				return false
			}
		}
	}
	for _, field := range []string{"user", "working_directory"} {
		if v, ok := action[field]; ok && v != nil {
			if _, ok := v.(string); !ok {
				return false
			}
		}
	}
	timeout, set := action["timeout_ms"]
	return !set || timeout == nil || reqInteger(timeout, 0, math.MaxInt64)
}
