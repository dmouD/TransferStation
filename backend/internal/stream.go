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

// inspect 解析普通响应或完整 SSE 事件。返回值表示已识别终态，HTTP 200 或 [DONE] 本身不能证明成功。
// 缓存字段未上报时按公开价目中的未缓存输入计算，缺少输入或输出数则完全放弃自动计费。
func inspect(data []byte, o *outcome, sse bool) bool {
	completed := true
	if sse {
		var event struct {
			Type     string
			Response json.RawMessage
		}
		if json.Unmarshal(data, &event) != nil {
			return false
		}
		switch event.Type {
		case "response.completed":
		case "response.incomplete", "response.failed", "error":
			completed = false
		default:
			return false
		}
		data = event.Response
	}
	var r struct {
		ID, Status string
		Usage      *struct {
			Input   *int64 `json:"input_tokens"`
			Output  *int64 `json:"output_tokens"`
			Details struct {
				Cached int64 `json:"cached_tokens"`
			} `json:"input_tokens_details"`
		}
	}
	if json.Unmarshal(data, &r) != nil || r.ID == "" {
		return sse && !completed
	}
	if completed && (r.Status == "" || r.Status == "completed") {
		o.status = 200
		o.response = r.ID
	}
	if u := r.Usage; u != nil && u.Input != nil && u.Output != nil {
		meter := usage{*u.Input, u.Details.Cached, *u.Output}
		if meter.valid() {
			o.meter = &meter
		}
	}
	return true
}

// stream 按行处理任意 TCP 分片，以空行识别 SSE 帧，合并多行 data 只用于计量。
// 每个完整事件立即刷新，未收到终态就断开时发送通用错误，连接已建立后禁止改写 HTTP 状态或重试。
func stream(c *gin.Context, res *http.Response, o *outcome) error {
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
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			terminal := inspect(frame.Bytes(), o, true)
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
		}
		if _, e := c.Writer.Write(line); e != nil {
			return nil
		}
		if _, e := io.WriteString(c.Writer, "\n"); e != nil {
			return nil
		}
	}
	if frame.Len() > 0 && inspect(frame.Bytes(), o, true) {
		io.WriteString(c.Writer, "\n")
		return nil
	}
	io.WriteString(c.Writer, "\n\nevent: error\ndata: {\"type\":\"error\",\"code\":\"incomplete_stream\",\"message\":\"上游连接中断\"}\n\n")
	return nil
}
