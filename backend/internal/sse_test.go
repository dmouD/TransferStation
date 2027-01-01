// 通过本地读取器验证 SSE 真实字节预算与 HTTP 适配边界。所有授权、计数均为虚构值。
package station

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"

	"transferstation/internal/wire"

	"github.com/gin-gonic/gin"
)

// TestSSEFrameBudgets 缩小每帧和整场预算以核对最后一个字节。即使注释、未知字段、
// CRLF 和分隔空行不进入 JSON，也必须计入预算。首帧不能吃掉下一帧的单帧额度。
func TestSSEFrameBudgets(t *testing.T) {
	const one = ": 心跳\r\nid: a\r\nretry: 2\r\nother: x\r\nevent: message\r\ndata: A\r\ndata:\r\ndata:  B\r\n\r\n"
	const body = one + one
	for _, tc := range []struct {
		label              string
		frame, total, want int
	}{
		{"刚好", len(one), len(body), 2},
		{"帧少一字节", len(one) - 1, len(body), 0},
		{"整场少一字节", len(one), len(body) - 1, 1},
	} {
		source := io.LimitReader(iotest.OneByteReader(strings.NewReader(body)), int64(tc.total))
		r := newSSEReader(source, []byte("fixture-key"))
		r.frameLimit = tc.frame
		for i := 0; i <= tc.want; i++ {
			event, data, ok := r.next()
			if ok != (i < tc.want) || ok && (event != "message" || string(data) != "A\n\n B") {
				t.Fatalf("%s 第 %d 帧，可读=%t，事件=%q，数据=%q", tc.label, i+1, ok, event, data)
			}
		}
	}
}

// TestSSELongLine 内容与授权可能跨越读取器内部的 32 KiB 缓冲区。
// 一帧中前面的 data 不会被长行覆盖，同帧尾部的授权回显也必须阻止整帧交付。
func TestSSELongLine(t *testing.T) {
	long := strings.Repeat("x", 64<<10)
	body := "data: A\ndata: " + long + "\n\n"
	r := newSSEReader(strings.NewReader(body), []byte("fixture-key"))
	if _, data, ok := r.next(); !ok || string(data) != "A\n"+long {
		t.Fatalf("跨缓冲区的 data 合并失败，可读=%t，长度=%d", ok, len(data))
	}
	bad := "data: A\n:" + strings.Repeat("x", (32<<10)-14) + "fixture-key\n\n"
	r = newSSEReader(strings.NewReader(bad), []byte("fixture-key"))
	if _, data, ok := r.next(); ok || data != nil {
		t.Fatalf("含跨分片授权的注释未中止整帧，可读=%t，长度=%d", ok, len(data))
	}
}

// TestSSELongNative 复用心跳块构造 64 MiB 原生流。仅将末帧的分隔空行推到预算外一字节，
// 即使此前 JSON 已完整也不能信任其用量或建立续聊归属。读取器不得消耗预算之外的内容。
func TestSSELongNative(t *testing.T) {
	const done = "data: " + nativeDone + "\n\n"
	const size = 64 << 10
	block := ":" + strings.Repeat("x", size-3) + "\n\n"
	for _, extra := range []int{0, 1} {
		parts := make([]io.Reader, 0, 1025)
		for range 1023 {
			parts = append(parts, strings.NewReader(block))
		}
		last := strings.NewReader(done)
		padding := block[:size-len(done)-2+extra] + "\n\n"
		parts = append(parts, strings.NewReader(padding), last)
		o, out := nativeRecorder(t, io.MultiReader(parts...), "demo")
		complete := extra == 0
		if last.Len() != extra || (o.status == 200) != complete || (o.meter != nil) != complete ||
			(o.response == "r") != complete || strings.Contains(out, "response.completed") != complete ||
			strings.Contains(out, "incomplete_stream") == complete {
			t.Fatalf("64 MiB 加 %d 字节，未读=%d，状态=%d，计量=%v，归属=%q", extra, last.Len(), o.status, o.meter, o.response)
		}
	}
}

// TestRelayFrameIntegrity 模拟分片、同帧冲突和错误后追加成功帧。只有真正完成的适配
// 响应才允许交付 [DONE] 并回调计量，异常只产生通用错误且不泄露上游原文。
func TestRelayFrameIntegrity(t *testing.T) {
	const data = "data: " + `{"type":"response.completed",` + "\r\n" + "data: " + `"response":{"id":"r","output":[],"usage":{"input_tokens":2,"output_tokens":3}}}` + "\r\n\r\n"
	for _, tc := range []struct {
		name, raw string
		ok        bool
	}{
		{"多行终态", ": hello\r\nid: 1\r\nretry: 1\r\n\r\nevent: response.completed\r\n" + data, true},
		{"重复空事件", "event:\nevent: response.completed\n" + data, false},
		{"额外空格", "event:  response.completed\n" + data, false},
		{"空的失败事件", "event: response.failed\n\n" + data, false},
		{"空数据", "data:\n\n" + data, false},
		{"无终止空行", strings.TrimSuffix(data, "\r\n"), false},
		{"注释回显", ": fixture-key\n" + data, false},
		{"上游已取消", `data: {"type":"response.canceled"}` + "\n\n" + data, false},
		{"矛盾的进度", `data: {"type":"response.progress","response":{"id":"r","status":"failed"}}` + "\n\n" + data, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
			res := &http.Response{Body: io.NopCloser(iotest.OneByteReader(strings.NewReader(tc.raw))), Header: http.Header{"Content-Type": {"text/event-stream"}}}
			reply := wire.NewReply(wire.Responses, wire.Chat, "demo", "req_stream")
			accepted := 0
			err := relayEvents(c, res, reply, wire.Chat, wire.Responses, []byte("fixture-key"), func() { accepted++ })
			out := w.Body.String()
			if err != nil || !w.Flushed || reply.Done != tc.ok || (reply.Usage != nil) != tc.ok || (accepted == 1) != tc.ok || accepted > 1 ||
				strings.Contains(out, "[DONE]") != tc.ok || strings.Contains(out, "incomplete_stream") == tc.ok ||
				strings.Contains(out, "fixture-key") || strings.Contains(out, "retry:") {
				t.Fatalf("错误=%v，刷新=%t，终态=%t，计量=%v，回调=%d，输出=%q", err, w.Flushed, reply.Done, reply.Usage, accepted, out)
			}
		})
	}
}
