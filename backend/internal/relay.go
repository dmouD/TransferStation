// 协议适配的 HTTP 边界。只把一条经过预扣的上游响应交给译码器；读取失败、下游断开
// 或转换失败都不会再发起推理。原生 Responses 和 Compact 的续聊归属仍由 stream.go 处理。
package station

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"mime"
	"net/http"

	"github.com/gin-gonic/gin"
	"transferstation/internal/wire"
)

// relay 完成普通或流式响应转换。即使客户端写失败，完整上游终态也有可能已收到。
// 只有基于真实协议解析的计量可写入 outcome，合成消息编号绝不进入 response_bindings。
func relay(c *gin.Context, res *http.Response, o *outcome, route upstreamRoute, plan *transferPlan, model, id string) error {
	reply := plan.request.Reply(route.Protocol, model, id)
	secret := []byte(route.Key)
	accepted := func() {
		// Done 只证明协议正常结束。截断也能交付 200，是否按实结算仍取决于独立的用量校验。
		if reply.Done {
			o.status = 200
			o.limited = reply.Limited
		}
		if u := reply.Usage; u != nil {
			o.meter = &usage{u.Input, u.Cached, u.Output}
		}
	}
	if plan.request.Stream {
		return relayEvents(c, res, reply, plan.source, route.Protocol, secret, accepted)
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, (64<<20)+1))
	if err != nil || len(b) > 64<<20 || bytes.Contains(b, secret) {
		return fail(502, "上游响应无效")
	}
	data, err := reply.JSON(b)
	if err != nil || bytes.Contains(data, secret) {
		if err != nil && reply.Usage != nil && !reply.Done {
			accepted()
		}
		return fail(502, "上游响应无效")
	}
	accepted()
	c.Data(200, "application/json", data)
	return nil
}

// relayEvents 按 SSE 空行拆帧，兼容 CRLF、重复 data 行和任意 TCP 分片。注释、id 和 retry
// 不参与协议转换，尤其不能把上游重试字段传给客户。单帧和整场均限长，断开前未读到真实
// 终态则保留待核。已经发出 HTTP 200 时只追加客户协议可识别的通用错误，不发成功标记。
func relayEvents(c *gin.Context, res *http.Response, reply *wire.Reply, source, upstream wire.Protocol, secret []byte, accepted func()) error {
	contentType, _, err := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if err != nil || contentType != "text/event-stream" {
		return fail(502, "未收到事件流")
	}
	c.Header("Content-Type", "text/event-stream; charset=utf-8")
	c.Header("X-Accel-Buffering", "no")
	c.Writer.Flush()
	ctx := c.Request.Context()
	scanner := bufio.NewScanner(res.Body)
	const limit = 32 << 20
	scanner.Buffer(make([]byte, 32<<10), limit)
	var frame bytes.Buffer
	var event string
	blocked := false
	emit := func(event string, data []byte) error {
		if bytes.Contains(data, secret) {
			blocked = true
			return fail(502, "上游响应无效")
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if event != "" {
			if _, err := io.WriteString(c.Writer, "event: "+event+"\n"); err != nil {
				return err
			}
		}
		for line := range bytes.SplitSeq(data, []byte("\n")) {
			if _, err := io.WriteString(c.Writer, "data: "); err != nil {
				return err
			}
			if _, err := c.Writer.Write(line); err != nil {
				return err
			}
			if _, err := io.WriteString(c.Writer, "\n"); err != nil {
				return err
			}
		}
		if _, err := io.WriteString(c.Writer, "\n"); err != nil {
			return err
		}
		c.Writer.Flush()
		return nil
	}
	for scanner.Scan() {
		line := scanner.Bytes()
		if bytes.Contains(line, secret) {
			break
		}
		if len(line) != 0 {
			if value, ok := bytes.CutPrefix(line, []byte("event:")); ok {
				if len(value) > 180 || event != "" {
					break
				}
				event = string(bytes.TrimSpace(value))
				continue
			}
			if data, ok := bytes.CutPrefix(line, []byte("data:")); ok {
				if frame.Len()+len(data)+1 > limit {
					break
				}
				if frame.Len() > 0 {
					frame.WriteByte('\n')
				}
				frame.Write(bytes.TrimPrefix(data, []byte(" ")))
			}
			continue
		}
		if event == "error" {
			break
		}
		if frame.Len() == 0 {
			event = ""
			continue
		}
		// 显式事件名与 JSON 事件必须一致，避免把标记为错误的帧误作完成事件。
		if event != "" && event != "message" {
			var meta struct{ Type string }
			if upstream == wire.Chat || json.Unmarshal(frame.Bytes(), &meta) != nil || meta.Type != event {
				break
			}
		}
		event = ""
		err = reply.Event(frame.Bytes(), emit)
		frame.Reset()
		if reply.Done && !blocked {
			accepted()
			return nil
		}
		if !reply.Done && reply.Usage != nil && !blocked {
			accepted()
		}
		if err != nil || ctx.Err() != nil {
			break
		}
	}
	if ctx.Err() == nil {
		switch source {
		case wire.Messages:
			_ = emit("error", []byte(`{"type":"error","error":{"type":"api_error","message":"上游连接中断"}}`))
		case wire.Chat:
			_ = emit("", []byte(`{"error":{"type":"api_error","code":"incomplete_stream","message":"上游连接中断"}}`))
		default:
			_ = emit("error", []byte(`{"type":"error","code":"incomplete_stream","message":"上游连接中断"}`))
		}
	}
	return nil
}
