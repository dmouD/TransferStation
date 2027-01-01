// 原生 Responses、Compact 与跨协议转换共用上游状态判断。用量、续聊归属和输出结构
// 在识别真实终态后分别验收，不能仅凭 HTTP 200 或某次增量就接受后续计数。
package wire

import (
	"encoding/json"
	"strings"
)

// ResponseState 只接收响应快照中的标识及状态，不保存增量、工具参数或错误正文到日志。
type ResponseState struct {
	ID, Type      string
	Status, Error json.RawMessage
}

// status 只有字段缺省时才允许借用外层事件类型或兼容普通响应。显式 null、空串和
// 非字符串都属于不可信状态，不能退回默认值。
func (s ResponseState) status(fallback string) (string, bool) {
	if s.Status == nil {
		return fallback, true
	}
	var status string
	if json.Unmarshal(s.Status, &status) != nil || status == "" {
		return "", false
	}
	return status, true
}

// TerminalStatus 核对编号、错误对象和可选的 SSE 终态名称。只有明确失败的快照
// 可以同时含有错误和真实消耗，续聊和截断原因仍需由各自的调用方判断。
func (s ResponseState) TerminalStatus(expected string) (string, bool) {
	fallback := expected
	if fallback == "" {
		fallback = "completed"
	}
	status, ok := s.status(fallback)
	if !ok || expected != "" && status != expected || strings.TrimSpace(s.ID) == "" || s.Type == "error" ||
		hasValue(s.Error) && status != "failed" {
		return "", false
	}
	switch status {
	case "completed", "incomplete", "failed":
		return status, true
	}
	return "", false
}

// CheckEvent 核对 SSE 整条流中出现的响应编号及生命周期。两个返回值分别表示是否
// 终止和帧是否可继续处理。合法终态仍需调用 TerminalStatus 检查内外状态是否一致。
// 未知扩展通知只允许携带执行中、排队中或缺省状态，错误和取消后不能等待另一份计数。
func (s ResponseState) CheckEvent(kind string, id *string) (terminal, valid bool) {
	if *id != "" && s.ID != "" && *id != s.ID {
		return true, false
	}
	switch kind {
	case "response.completed", "response.incomplete", "response.failed":
		return true, true
	case "error", "response.error", "response.cancelled", "response.canceled":
		return true, false
	}
	status, ok := s.status("")
	if !ok || s.Type == "error" || hasValue(s.Error) || status != "" && status != "in_progress" && status != "queued" ||
		!strings.HasPrefix(kind, "response.") && kind != "ping" {
		return false, false
	}
	if s.ID != "" {
		*id = s.ID
	}
	return false, true
}
