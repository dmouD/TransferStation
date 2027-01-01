// SSE 解析器每次只接收一个已合并的 data 事件。不采信客户端回传的计数，也不把
// TCP 断开当作结束。普通文字立即向下游刷新，工具参数待完整 JSON 校验后才跨协议交付。
package wire

import (
	"bytes"
	"encoding/json"
	"strings"
)

// Emit 写出并刷新一个完整事件。Chat 的 event 名为空，data 也可以是 [DONE]。
type Emit func(event string, data []byte) error

// Event 消费一个完整的原始事件。单场流的累计数据上限与普通响应一致，限制无终态的累积内存。
// 解析与计量总在原生转发或合成对客终态之前，避免最后一次写入失败时丢失真实计费依据。
func (r *Reply) Event(data []byte, out Emit) (err error) {
	if r.Done || r.closed {
		return errReply
	}
	// 任意失败都终止本次解析，不能靠追加帧补出成功。已确认的真实用量另行保留，
	// 例如失败快照或向已断开的客户写最后一个事件时返回错误。
	defer func() {
		if err != nil {
			r.closed = true
		}
	}()
	if out == nil || len(data) > 64<<20-r.size {
		return errReply
	}
	r.size += len(data)
	name := ""
	switch r.up {
	case Chat:
		err = r.chatEvent(data, out)
	case Messages:
		name, err = r.messageEvent(data, out)
	case Responses:
		err = r.responseEvent(data, out)
	default:
		return errReply
	}
	if err != nil {
		return err
	}
	if r.client == r.up {
		if !r.Done || r.up != Chat {
			if r.up == Chat || name == "message_start" {
				data, err = r.publicModel(data, r.up == Messages)
				if err != nil {
					return err
				}
			}
		}
		return out(name, data)
	}
	if r.Done {
		return r.end(out)
	}
	return nil
}

// chatEvent 严格区分单候选结束、独立的最终 usage 尾帧、[DONE] 三步。
// 有结束原因但未带最终用量时仍交付已完成的回答，账单待核。单独 [DONE] 不能造出成功。
func (r *Reply) chatEvent(data []byte, out Emit) error {
	if bytes.Equal(bytes.TrimSpace(data), []byte("[DONE]")) {
		return r.finish()
	}
	var f chatFrame
	if json.Unmarshal(data, &f) != nil || f.ID == "" || hasValue(f.Error) || r.upstreamID != "" && f.ID != r.upstreamID || r.gotUsage {
		return errReply
	}
	r.upstreamID = f.ID
	if len(f.Choices) == 0 {
		if f.Choices == nil || r.stop == "" || f.Usage == nil {
			return errReply
		}
		r.usage = *f.Usage
		r.gotUsage = true
		return nil
	}
	if len(f.Choices) != 1 || f.Choices[0].Index != 0 || r.stop != "" {
		return errReply
	}
	c := f.Choices[0]
	if c.Delta == nil {
		return errReply
	}
	if err := r.chatPart(c.Delta, true, out); err != nil {
		return err
	}
	r.stop = c.Finish
	// 带内容或 finish_reason 的片段可能只有累计前缀，不参与结算。
	return nil
}

type messageEvent struct {
	Type       string
	Message    *messageFrame
	Index      *int
	Block      block `json:"content_block"`
	Incomplete bool
	Error      json.RawMessage
	Delta      struct {
		Type, Text string
		JSON       string `json:"partial_json"`
		Stop       string `json:"stop_reason"`
	}
	Usage *counts
}

// mergeMessageUsage 逐次检查累计值。输入与缓存可在后续帧首次给出，显式 0 不等同于
// 缺省。总量只与本帧输出配对核对含缓存的输入，待最终分量齐备后再比对，绝不推算费用。
// 若任何一次出现矛盾或额外费用，后续帧不能把待核状态覆盖成可结算。
func (r *Reply) mergeMessageUsage(u *counts) {
	if u == nil || r.invalidUsage {
		return
	}
	merge := func(dst **int64, value *int64) {
		if value == nil {
			return
		}
		if *value < 0 || *dst != nil && **dst != *value {
			r.invalidUsage = true
			return
		}
		*dst = value
	}
	if u.unpriced() {
		r.invalidUsage = true
	}
	merge(&r.usage.Input, u.Input)
	merge(&r.usage.Read, u.Read)
	if u.Output != nil {
		if *u.Output < 0 || r.usage.Output != nil && *u.Output < *r.usage.Output {
			r.invalidUsage = true
			return
		}
		r.usage.Output = u.Output
	}
	if u.Total != nil {
		// 先排除负值和不完整的配对，校验后相减不会溢出。
		if u.Output == nil || *u.Total < *u.Output {
			r.invalidUsage = true
			return
		}
		input := *u.Total - *u.Output
		merge(&r.reportedInput, &input)
	}
}

// messageEvent 按 Messages 的块序号校验开始、增量和结束。message_start 捕获输入，
// message_delta.output_tokens 已是累计总数，只取最后一次，message_stop 才确认不会继续追加。
func (r *Reply) messageEvent(data []byte, out Emit) (string, error) {
	var f messageEvent
	if json.Unmarshal(data, &f) != nil || f.Incomplete || hasValue(f.Error) {
		return "", errReply
	}
	if f.Type == "ping" {
		return "ping", nil
	}
	if r.upstreamID == "" && f.Type != "message_start" {
		return "", errReply
	}
	if r.stop != "" && f.Type != "message_stop" {
		return "", errReply
	}
	switch f.Type {
	case "message_start":
		m := f.Message
		if r.upstreamID != "" || m == nil || m.ID == "" || m.Role != "assistant" || m.Type != "message" || len(m.Content) != 0 || hasValue(m.Error) || m.Stop != "" {
			return "", errReply
		}
		r.upstreamID = m.ID
		r.mergeMessageUsage(m.Usage)
	case "content_block_start":
		if r.block != -1 || f.Index == nil || *f.Index != r.lastBlock+1 {
			return "", errReply
		}
		if err := r.messageBlock(*f.Index, f.Block, true, out); err != nil {
			return "", err
		}
		r.block = *f.Index
		r.blockType = f.Block.Type
	case "content_block_delta":
		if f.Index == nil || r.block < 0 || *f.Index != r.block {
			return "", errReply
		}
		switch {
		case f.Delta.Type == "text_delta" && r.blockType == "text":
			if err := r.addText(f.Delta.Text, out); err != nil {
				return "", err
			}
		case f.Delta.Type == "input_json_delta" && r.blockType == "tool_use":
			r.calls[r.block].args.WriteString(f.Delta.JSON)
		case (f.Delta.Type == "thinking_delta" || f.Delta.Type == "signature_delta") && r.blockType == "thinking":
			// 原生签名只原样转发，不解释、不拼入普通文字。
		default:
			return "", errReply
		}
	case "content_block_stop":
		if f.Index == nil || r.block < 0 || *f.Index != r.block {
			return "", errReply
		}
		if r.blockType == "tool_use" && r.calls[r.block].args.Len() == 0 {
			r.calls[r.block].args.WriteString("{}")
		}
		r.lastBlock, r.block = r.block, -1
	case "message_delta":
		if r.block != -1 {
			return "", errReply
		}
		if f.Delta.Stop != "" {
			r.stop = messageReason(f.Delta.Stop)
			if r.stop == "" {
				return "", errReply
			}
		}
		r.mergeMessageUsage(f.Usage)
		if r.stop != "" && (f.Usage == nil || f.Usage.Output == nil) {
			r.invalidUsage = true
		}
	case "message_stop":
		if r.block != -1 {
			return "", errReply
		}
		return f.Type, r.finish()
	default:
		return "", errReply
	}
	return f.Type, nil
}

// responseEvent 只从真实的 response.completed 或正常截断的 response.incomplete 中取用量。
// 工具增量与最终快照按 output_index 对齐。未知生命周期通知不透传给另一种协议。
func (r *Reply) responseEvent(data []byte, out Emit) error {
	var f struct {
		Type      string
		Index     *int   `json:"output_index"`
		ItemID    string `json:"item_id"`
		Name      string
		Namespace json.RawMessage
		Response  responseFrame
		Item      block
		Delta     json.RawMessage
		Arguments string
		Error     json.RawMessage
	}
	if json.Unmarshal(data, &f) != nil || f.Type == "" || hasValue(f.Error) {
		return errReply
	}
	terminal, valid := f.Response.CheckEvent(f.Type, &r.upstreamID)
	if !valid {
		return errReply
	}
	if terminal {
		n := r.text.Len()
		if err := r.responseSnapshot(f.Response, strings.TrimPrefix(f.Type, "response.")); err != nil {
			return err
		}
		if err := r.finish(); err != nil {
			return err
		}
		return r.emitText(r.text.String()[n:], out)
	}
	switch f.Type {
	case "response.output_text.delta", "response.refusal.delta":
		var text string
		if json.Unmarshal(f.Delta, &text) != nil {
			return errReply
		}
		return r.addText(text, out)
	case "response.output_item.added", "response.output_item.done":
		if f.Item.Type == "function_call" {
			if f.Index == nil {
				return errReply
			}
			return r.snapshotCall(*f.Index, f.Item, f.Type == "response.output_item.added")
		}
	case "response.function_call_arguments.delta", "response.function_call_arguments.done":
		if f.Index == nil || r.calls[*f.Index] == nil {
			return errReply
		}
		call := r.calls[*f.Index]
		// 参数事件可同时携带条目编号和函数名。若这些信息与声明不同，不能只按
		// output_index 拼接，否则可能把一个函数的实参交给另一个函数。
		if call.status != "in_progress" || hasValue(f.Namespace) ||
			f.ItemID != "" && call.itemID != "" && f.ItemID != call.itemID ||
			f.Name != "" && call.name != f.Name {
			return errReply
		}
		if f.ItemID != "" {
			call.itemID = f.ItemID
		}
		if f.Type == "response.function_call_arguments.done" {
			if !strings.HasPrefix(f.Arguments, call.args.String()) {
				return errReply
			}
			call.args.WriteString(f.Arguments[call.args.Len():])
		} else {
			var args string
			if json.Unmarshal(f.Delta, &args) != nil {
				return errReply
			}
			call.args.WriteString(args)
		}
	}
	return nil
}
