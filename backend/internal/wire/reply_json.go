// 普通响应按真实上游协议解析。仅承认单条候选、明确的终止原因与合法的本地工具调用。
// 原生 Chat 和 Messages 保留原有协议扩展，跨协议只输出允许的消息结构和已核实的计数。
package wire

import (
	"bytes"
	"encoding/json"
	"strings"
)

// chatPart 同时描述普通 message 和流式 delta。工具参数可能按 index 交替到达。
type chatPart struct {
	Role    string          `json:"role"`
	Content string          `json:"content"`
	Refusal string          `json:"refusal"`
	Legacy  json.RawMessage `json:"function_call"`
	Calls   []struct {
		ID, Type  string
		Index     *int
		Namespace json.RawMessage
		Function  struct {
			Name, Arguments string
			Namespace       json.RawMessage
		}
	} `json:"tool_calls"`
}

type chatFrame struct {
	ID      string
	Error   json.RawMessage
	Usage   *counts
	Choices []struct {
		Index   int
		Message *chatPart
		Delta   *chatPart
		Finish  string `json:"finish_reason"`
	}
}

// block 可表达 Messages 的文本和工具，以及 Responses 中的消息和函数条目。
type block struct {
	Type, ID, Name, Text, Refusal, Arguments string
	CallID                                   string `json:"call_id"`
	Input                                    json.RawMessage
	Namespace, Status                        json.RawMessage
	Content                                  []struct{ Type, Text, Refusal string }
}

type messageFrame struct {
	Type, ID, Role string
	Stop           string `json:"stop_reason"`
	Content        []block
	Usage          *counts
	Error          json.RawMessage
}

type responseFrame struct {
	ID, Status string
	Output     []block
	Usage      *counts
	Error      json.RawMessage
	Details    struct{ Reason string } `json:"incomplete_details"`
}

// hasValue 只把未提供及显式 null 当作没有错误或没有旧工具调用。
func hasValue(data json.RawMessage) bool {
	return len(data) > 0 && !bytes.Equal(bytes.TrimSpace(data), []byte("null"))
}

// JSON 把完整上游 JSON 变换到指定的入口协议。只有完成验收后网关才向客户提交 HTTP 200。
func (r *Reply) JSON(raw []byte) ([]byte, error) {
	switch r.up {
	case Chat:
		var frame chatFrame
		if json.Unmarshal(raw, &frame) != nil || frame.ID == "" || hasValue(frame.Error) || len(frame.Choices) != 1 {
			return nil, errReply
		}
		r.upstreamID = frame.ID
		choice := frame.Choices[0]
		if choice.Index != 0 || choice.Message == nil || choice.Message.Role != "assistant" {
			return nil, errReply
		}
		if err := r.chatPart(choice.Message, false, nil); err != nil {
			return nil, err
		}
		r.stop = choice.Finish
		if frame.Usage != nil {
			r.usage = *frame.Usage
		}
	case Messages:
		var frame messageFrame
		if json.Unmarshal(raw, &frame) != nil || frame.ID == "" || hasValue(frame.Error) || frame.Type != "message" || frame.Role != "assistant" || frame.Content == nil {
			return nil, errReply
		}
		r.upstreamID = frame.ID
		if frame.Usage != nil {
			r.usage = *frame.Usage
		}
		for i, b := range frame.Content {
			if err := r.messageBlock(i, b, false, nil); err != nil {
				return nil, err
			}
		}
		r.stop = messageReason(frame.Stop)
	case Responses:
		var frame responseFrame
		if json.Unmarshal(raw, &frame) != nil {
			return nil, errReply
		}
		if err := r.responseSnapshot(frame, ""); err != nil {
			return nil, err
		}
	default:
		return nil, errReply
	}
	if err := r.finish(); err != nil {
		return nil, err
	}
	if r.client == r.up {
		return r.publicModel(raw, false)
	}
	switch r.client {
	case Chat:
		return json.Marshal(r.chatBody())
	case Messages:
		return json.Marshal(r.messageBody(true))
	case Responses:
		return json.Marshal(r.responseBody(true))
	}
	return nil, errReply
}

// chatPart 先按模型的单候选合同检查角色及工具序号，再合并该分片。普通响应的工具按列表顺序编号。
func (r *Reply) chatPart(part *chatPart, stream bool, out Emit) error {
	if hasValue(part.Legacy) || part.Role != "" && part.Role != "assistant" {
		return errReply
	}
	if err := r.addText(part.Content+part.Refusal, out); err != nil {
		return err
	}
	for i, tool := range part.Calls {
		if stream {
			if tool.Index == nil {
				return errReply
			}
			i = *tool.Index
		}
		if tool.Type != "function" && !(stream && tool.Type == "") ||
			r.up != r.client && (hasValue(tool.Namespace) || hasValue(tool.Function.Namespace)) {
			return errReply
		}
		call, err := r.call(i, tool.ID, tool.Function.Name)
		if err != nil {
			return err
		}
		call.args.WriteString(tool.Function.Arguments)
	}
	return nil
}

// messageReason 只接受已明确结束本轮的原因。需要续接的托管暂停不能算正常终态。
func messageReason(reason string) string {
	switch reason {
	case "end_turn", "stop_sequence":
		return "stop"
	case "tool_use":
		return "tool_calls"
	case "max_tokens", "model_context_window_exceeded":
		return "length"
	case "refusal":
		return "content_filter"
	}
	return ""
}

// messageBlock 首个工具块中的空对象是流式占位值。必须等分片合并完才能把它解释成空参数。
// 签名思考仅在同协议时按原文保留，跨协议不会把思考内容当作答案输出。
func (r *Reply) messageBlock(i int, b block, stream bool, out Emit) error {
	switch b.Type {
	case "text":
		return r.addText(b.Text, out)
	case "tool_use":
		if r.up != r.client && hasValue(b.Namespace) {
			return errReply
		}
		c, err := r.call(i, b.ID, b.Name)
		if err != nil {
			return err
		}
		if stream {
			var obj map[string]json.RawMessage
			if json.Unmarshal(b.Input, &obj) != nil || obj == nil || len(obj) != 0 {
				return errReply
			}
		} else {
			// 普通 Messages 的 input 已随整条 JSON 解析为原始值，必须是对象。
			// 即使因上限停止，也不能把缺失、null 或数组解释为流式参数残片。
			if !bytes.HasPrefix(bytes.TrimSpace(b.Input), []byte("{")) {
				return errReply
			}
			c.args.Write(b.Input)
		}
	case "thinking", "redacted_thinking":
		// 上游自行启用的思考块不进入跨协议的正文，原生 Messages 仍可保留签名。
	default:
		return errReply
	}
	return nil
}

// responseSnapshot 核实 Responses 的真实终态。部分兼容服务只发最后快照，
// 补发未送达的尾段，已送达的前缀必须与快照相同，禁止重复输出或拼接另一条答案。
func (r *Reply) responseSnapshot(frame responseFrame, expected string) error {
	if frame.ID == "" || r.upstreamID != "" && frame.ID != r.upstreamID {
		return errReply
	}
	if expected != "" && frame.Status != "" && frame.Status != expected {
		return errReply
	}
	r.upstreamID = frame.ID
	if frame.Status == "" {
		frame.Status = expected
	}
	// 已确认失败的响应也可能有真实消耗。只接受状态一致的原始用量，绝不回显错误正文。
	if frame.Status == "failed" {
		if frame.Usage != nil {
			r.Usage = frame.Usage.tokens(Responses)
		}
		return errReply
	}
	if hasValue(frame.Error) {
		return errReply
	}
	switch frame.Status {
	case "completed", "":
		r.stop = "stop"
	case "incomplete":
		switch frame.Details.Reason {
		case "max_output_tokens":
			r.stop = "length"
		case "content_filter":
			r.stop = "content_filter"
		default:
			return errReply
		}
	default:
		return errReply
	}
	if frame.Usage != nil {
		r.usage = *frame.Usage
	}
	if frame.Output == nil {
		// 兼容仅在完成帧里给计数的上游，但不能把没有正文的对象伪装为成功消息。
		if expected == "" || r.text.Len() == 0 && len(r.calls) == 0 {
			return errReply
		}
		return nil
	}
	var text strings.Builder
	calls := 0
	for i, item := range frame.Output {
		switch item.Type {
		case "message":
			for _, part := range item.Content {
				switch part.Type {
				case "output_text":
					text.WriteString(part.Text)
				case "refusal":
					text.WriteString(part.Refusal)
				default:
					return errReply
				}
			}
		case "function_call":
			calls++
			if err := r.snapshotCall(i, item, false); err != nil {
				return err
			}
		case "reasoning":
			// 不将内部推理、签名或加密状态写入不支持这些对象的客户端。
		default:
			return errReply
		}
	}
	if calls != len(r.calls) || !strings.HasPrefix(text.String(), r.text.String()) {
		return errReply
	}
	r.text.WriteString(text.String()[r.text.Len():])
	return nil
}

// snapshotCall 合并增量和最终工具快照。发往 Responses 的跨协议定义均为未分组函数，
// 意外的 namespace 不能直接丢弃，否则可能误执行本地同名函数。状态允许兼容源省略，
// 但工具明确未完成时不能用外层 completed 覆盖，也不能把终态改回进行中。
func (r *Reply) snapshotCall(i int, item block, added bool) error {
	if hasValue(item.Namespace) {
		return errReply
	}
	c, err := r.call(i, item.CallID, item.Name)
	if err != nil || !strings.HasPrefix(item.Arguments, c.args.String()) ||
		c.itemID != "" && item.ID != "" && c.itemID != item.ID {
		return errReply
	}
	if item.ID != "" {
		c.itemID = item.ID
	}
	status := "completed"
	if added {
		status = "in_progress"
	}
	if item.Status != nil {
		if !hasValue(item.Status) || json.Unmarshal(item.Status, &status) != nil ||
			!reqEnum(status, "in_progress", "completed", "incomplete") {
			return errReply
		}
	}
	if !added && status == "in_progress" ||
		c.status != "" && c.status != "in_progress" && (status != c.status || item.Arguments != c.args.String()) {
		return errReply
	}
	c.status = status
	c.args.WriteString(item.Arguments[c.args.Len():])
	return nil
}
