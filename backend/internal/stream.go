// 响应解析只读取状态、编号和用量。增量文本及工具参数不入库，避免把客户对话留在诊断记录中。
package station

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"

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

// inspect 解析普通响应或完整 SSE 事件。返回值表示已识别终态，HTTP 200 或 [DONE] 本身不能证明成功。
// 缓存字段未上报时按公开价目中的未缓存输入计算，缺少输入或输出数则完全放弃自动计费。
func inspect(data []byte, o *outcome, sse bool) bool {
	expected := ""
	if sse {
		var event struct {
			Type     string
			Response json.RawMessage
		}
		if json.Unmarshal(data, &event) != nil {
			return false
		}
		switch event.Type {
		case "response.completed", "response.incomplete", "response.failed":
			expected = strings.TrimPrefix(event.Type, "response.")
		case "error":
			// 通用错误事件没有可信的 Responses 用量契约，不读取随附的任意对象。
			return true
		default:
			return false
		}
		data = event.Response
	}
	var r struct {
		ID, Status string
		Details    struct{ Reason string } `json:"incomplete_details"`
		Usage      *struct {
			Input   *int64 `json:"input_tokens"`
			Output  *int64 `json:"output_tokens"`
			Details struct {
				Cached int64 `json:"cached_tokens"`
			} `json:"input_tokens_details"`
		}
	}
	if json.Unmarshal(data, &r) != nil || r.ID == "" {
		return sse && expected != "completed"
	}
	// Compact 及部分兼容接口省略 status 时沿用完成语义。SSE 内外状态矛盾时以异常终止，
	// 不接受其中的计数或继续等待另一个终态。排队中、执行中等快照不能作为最终用量。
	if sse {
		if r.Status != "" && r.Status != expected {
			return true
		}
		r.Status = expected
	}
	switch r.Status {
	case "", "completed":
		o.status = 200
		o.response = r.ID
	case "incomplete", "failed":
	default:
		return false
	}
	if u := r.Usage; u != nil && u.Input != nil && u.Output != nil {
		meter := usage{*u.Input, u.Details.Cached, *u.Output}
		if meter.valid() {
			o.meter = &meter
		}
	}
	// 请求上限和内容策略可造成正常截断。仅在具备可信用量时按实结算且不参与健康统计；
	// 断流或缺失用量仍然待核，不能通过伪造一个截断原因掩盖协议故障。
	o.limited = o.meter != nil && r.Status == "incomplete" &&
		(r.Details.Reason == "max_output_tokens" || r.Details.Reason == "content_filter")
	return true
}

// stream 按行处理任意 TCP 分片，以空行识别 SSE 帧，合并多行 data 只用于计量。
// 每个完整事件立即刷新，未收到终态就断开时发送通用错误，连接已建立后禁止改写 HTTP 状态或重试。
func stream(c *gin.Context, res *http.Response, o *outcome, credential string) error {
	if !strings.HasPrefix(res.Header.Get("Content-Type"), "text/event-stream") {
		return fail(502, "未收到事件流")
	}
	c.Header("Content-Type", "text/event-stream; charset=utf-8")
	c.Header("X-Accel-Buffering", "no")
	c.Writer.Flush()
	scanner := bufio.NewScanner(res.Body)
	const limit = 32 << 20
	scanner.Buffer(make([]byte, 32<<10), limit)
	var frame bytes.Buffer
	// 只有启用型号映射时才暂存 data 行到单个事件结束。合并多行后重写协议元数据，
	// 不缓存整条事件流，不改写输出文本，完成事件仍按原始上游数据计量。
	flushMapped := func() error {
		if o.publicModel == "" || frame.Len() == 0 {
			return nil
		}
		data := publicResponse(bytes.TrimSuffix(frame.Bytes(), []byte("\n")), o.publicModel, true)
		for _, line := range bytes.Split(data, []byte("\n")) {
			if _, err := c.Writer.Write(append(append([]byte("data: "), line...), '\n')); err != nil {
				return err
			}
		}
		return nil
	}
	for scanner.Scan() {
		line := scanner.Bytes()
		// Scanner 已重组跨 TCP 分片的整行。上游若误将授权原文放入事件或注释，
		// 在首次写出该行之前丢弃当前帧并发通用错误，不能继续接受该帧的计量。
		if bytes.Contains(line, []byte(credential)) {
			frame.Reset()
			break
		}
		if len(line) == 0 {
			terminal := inspect(frame.Bytes(), o, true)
			if err := flushMapped(); err != nil {
				return nil
			}
			frame.Reset()
			if _, e := io.WriteString(c.Writer, "\n"); e != nil {
				return nil
			}
			c.Writer.Flush()
			if terminal {
				return nil
			}
			continue
		}
		if data, ok := bytes.CutPrefix(line, []byte("data:")); ok {
			if frame.Len()+len(data) > limit {
				break
			}
			frame.Write(bytes.TrimPrefix(data, []byte(" ")))
			frame.WriteByte('\n')
			if o.publicModel != "" {
				continue
			}
		}
		if _, e := c.Writer.Write(line); e != nil {
			return nil
		}
		if _, e := io.WriteString(c.Writer, "\n"); e != nil {
			return nil
		}
	}
	if frame.Len() > 0 && inspect(frame.Bytes(), o, true) {
		if err := flushMapped(); err != nil {
			return nil
		}
		io.WriteString(c.Writer, "\n")
		return nil
	}
	io.WriteString(c.Writer, "\n\nevent: error\ndata: {\"type\":\"error\",\"code\":\"incomplete_stream\",\"message\":\"上游连接中断\"}\n\n")
	return nil
}
