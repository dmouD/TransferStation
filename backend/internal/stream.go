// 响应解析只读取状态、编号和用量。增量文本及工具参数不入库，避免把客户对话留在诊断记录中。
package station

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"strings"

	"transferstation/internal/wire"

	"github.com/gin-gonic/gin"
)

// publicResponse 只替换协议对象上的模型字段，不在正文、工具参数或任意字符串里查找内部型号。
// SSE 的 response 位于事件内，保留事件类型和其余原始 JSON 值；非 JSON（如 [DONE]）不改。
func publicResponse(data []byte, model string, event bool) []byte {
	var obj map[string]json.RawMessage
	if model == "" || json.Unmarshal(data, &obj) != nil || obj == nil {
		return data
	}
	changed := false
	if _, ok := obj["model"]; ok {
		obj["model"], _ = json.Marshal(model)
		changed = true
	}
	if nested, ok := obj["response"]; event && ok {
		rewritten := publicResponse(nested, model, false)
		if !bytes.Equal(nested, rewritten) {
			obj["response"] = rewritten
			changed = true
		}
	}
	if !changed {
		return data
	}
	out, err := json.Marshal(obj)
	if err != nil {
		return data
	}
	return out
}

// nativeResponse 只检查原生 Responses 的状态、续聊编号与用量。单独解码 usage，
// 可使完整但计量异常的响应仍能交付，且不会把缺失或矛盾的计数当作真实零值。
type nativeResponse struct {
	ID, Type string
	Status   json.RawMessage
	Error    *json.RawMessage
	Details  struct{ Reason string } `json:"incomplete_details"`
	Usage    json.RawMessage
}

// state 区分省略 status 与显式的空值。Compact 和部分兼容服务可以省略该字段，
// 若显式提供则必须为非空字符串，且与 SSE 外层终态吻合。
func (r nativeResponse) state(expected string) (string, bool) {
	if r.Status == nil {
		return expected, true
	}
	var status string
	if json.Unmarshal(r.Status, &status) != nil || status == "" || expected != "" && status != expected {
		return "", false
	}
	return status, true
}

// accept 在确认终态后才写入结算结果，续聊仅绑定正常完成的原生响应。
func (r nativeResponse) accept(o *outcome, expected string) bool {
	status, valid := r.state(expected)
	if !valid || strings.TrimSpace(r.ID) == "" || r.Type == "error" {
		return false
	}
	// 真实失败有时已消耗 Token，只有它允许附带错误对象。普通错误、排队和执行中的
	// 快照既不能结算，也不能创建下一轮可引用的响应归属。
	if r.Error != nil && status != "failed" {
		return false
	}
	switch status {
	case "", "completed":
		o.status = 200
		o.response = r.ID
	case "incomplete":
		// 只承认协议明确的两种停止原因。保留截断事实，即使用量不可用也不得建立续聊绑定。
		if r.Details.Reason == "max_output_tokens" || r.Details.Reason == "content_filter" {
			o.status = 200
			o.limited = true
		}
	case "failed":
	default:
		return false
	}
	// 原生与跨协议调用使用相同的总数、缓存及未定价用量规则，金额仍按预扣快照结算。
	if m := wire.ResponsesTokens(r.Usage); m != nil {
		o.meter = &usage{Input: m.Input, Cached: m.Cached, Output: m.Output}
	}
	return true
}

// inspect 判断普通响应或单个完整 SSE 事件是否为终态。错误事件也会终止读取，
// HTTP 200、[DONE] 和仍在执行的 JSON 均不能单独证明有可结算的用量。
func inspect(data []byte, o *outcome, sse bool) bool {
	if sse {
		var id string
		terminal, _ := inspectNativeEvent(data, "", &id, o)
		return terminal
	}
	var r nativeResponse
	return json.Unmarshal(data, &r) == nil && r.accept(o, "")
}

// inspectNativeEvent 在交付前同时核对 SSE 事件名、JSON 类型和同一条流的响应编号。
// 终止与有效性分开返回，错误或矛盾的终态不能继续等下一帧，也不能伪装为正常完成。
func inspectNativeEvent(data []byte, event string, id *string, o *outcome) (terminal, valid bool) {
	var f struct {
		Type     string
		Error    *json.RawMessage
		Response *nativeResponse
	}
	if json.Unmarshal(data, &f) != nil || f.Type == "" {
		return false, false
	}
	if event != "" && event != "message" && event != f.Type || f.Error != nil {
		return true, false
	}
	if r := f.Response; r != nil && r.ID != "" {
		if *id != "" && *id != r.ID {
			return true, false
		}
		*id = r.ID
	}
	switch f.Type {
	case "response.completed", "response.incomplete", "response.failed":
		return true, f.Response != nil && f.Response.accept(o, strings.TrimPrefix(f.Type, "response."))
	case "error", "response.error", "response.cancelled", "response.canceled":
		return true, false
	default:
		// 过程事件若带有失败、完成等终态快照，不能再采用后续的另一份计数。
		if r := f.Response; r != nil {
			status, ok := r.state("")
			if !ok || r.Error != nil || status != "" && status != "in_progress" && status != "queued" {
				return false, false
			}
		}
		return false, strings.HasPrefix(f.Type, "response.") || f.Type == "ping"
	}
}

// writeNativeEvent 仅重发已验证的事件名和数据。保留每个 data 行的换行语义，
// 只恢复协议字段中的公开型号，不向客户端转交上游的重试指令。
func writeNativeEvent(w io.Writer, event string, data []byte, model string) error {
	if event != "" {
		if _, err := io.WriteString(w, "event: "+event+"\n"); err != nil {
			return err
		}
	}
	for line := range bytes.SplitSeq(publicResponse(data, model, true), []byte("\n")) {
		if _, err := io.WriteString(w, "data: "); err != nil {
			return err
		}
		if _, err := w.Write(line); err != nil {
			return err
		}
		if _, err := io.WriteString(w, "\n"); err != nil {
			return err
		}
	}
	_, err := io.WriteString(w, "\n")
	return err
}

// stream 以空行确认完整的原生 SSE 帧。每帧只暂存到类型和授权检查完成，立即刷新。
// EOF 和读取错误都不能补出最后一个空行。建流后失败只追加通用事件，不改写状态或重放。
func stream(c *gin.Context, res *http.Response, o *outcome, credential string) error {
	contentType, _, err := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if err != nil || contentType != "text/event-stream" {
		return fail(502, "未收到事件流")
	}
	c.Header("Content-Type", "text/event-stream; charset=utf-8")
	c.Header("X-Accel-Buffering", "no")
	c.Writer.Flush()
	scanner := bufio.NewScanner(res.Body)
	const limit = 32 << 20
	scanner.Buffer(make([]byte, 32<<10), limit)
	var frame bytes.Buffer
	var event, id string
	var seenEvent bool
	var size int
	secret := []byte(credential)
	for scanner.Scan() {
		line := scanner.Bytes()
		// Scanner 已重组跨 TCP 分片的整行。授权回显、重复事件名和超大帧一律
		// 停在当前帧，不能交付它的前半段或接受其中恰好完整的 JSON。
		size += len(line)
		if size > limit || bytes.Contains(line, secret) {
			break
		}
		if len(line) != 0 {
			size++
			field, value, _ := bytes.Cut(line, []byte(":"))
			// SSE 只允许去除冒号后的一个空格，多余字符仍属于事件名。
			value = bytes.TrimPrefix(value, []byte(" "))
			if bytes.Equal(field, []byte("event")) {
				if seenEvent || len(value) > 180 {
					break
				}
				event, seenEvent = string(value), true
			} else if bytes.Equal(field, []byte("data")) {
				frame.Write(value)
				frame.WriteByte('\n')
			}
			continue
		}
		if event == "error" || frame.Len() == 0 && event != "" && event != "message" && event != "ping" {
			break
		}
		if frame.Len() == 0 {
			// 心跳只用于保活，不把上游注释、id 或 retry 原文带入客户连接。
			if size != 0 {
				if _, err := io.WriteString(c.Writer, ": ping\n\n"); err != nil {
					return nil
				}
				c.Writer.Flush()
			}
		} else {
			data := bytes.TrimSuffix(frame.Bytes(), []byte("\n"))
			terminal, valid := inspectNativeEvent(data, event, &id, o)
			if !valid {
				break
			}
			// 先确认上游终态再写出。客户端恰在最后一次写入时断开不改变已核实的消耗。
			if err := writeNativeEvent(c.Writer, event, data, o.publicModel); err != nil {
				return nil
			}
			c.Writer.Flush()
			if terminal {
				return nil
			}
		}
		event, size, seenEvent = "", 0, false
		frame.Reset()
	}
	io.WriteString(c.Writer, "event: error\ndata: {\"type\":\"error\",\"code\":\"incomplete_stream\",\"message\":\"上游连接中断\"}\n\n")
	c.Writer.Flush()
	return nil
}
