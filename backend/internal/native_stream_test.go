// 原生 Responses 与 Compact 的计量回归测试。使用进程内读取器和 Gin 记录器，
// 在 HTTP 已建立的条件下分别模拟上游截断、事件冲突和下游最后一次写入失败。
package station

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/gin-gonic/gin"
)

// TestNativeMeter 让普通 JSON 和完整 SSE 终态共用同一组异常用量。
// 明确完成但计量不可核对时仍应可交付，不能自动扣款或将其计为线路成功。
func TestNativeMeter(t *testing.T) {
	for _, tc := range []struct {
		name, counts string
		want         *usage
	}{
		{"零值", `{"input_tokens":0,"output_tokens":0,"total_tokens":0}`, &usage{}},
		{"缓存包含在输入中", `{"input_tokens":5,"input_tokens_details":{"cached_tokens":3},"output_tokens":2,"total_tokens":7}`, &usage{5, 3, 2}},
		{"未报输出", `{"input_tokens":5}`, nil},
		{"总量矛盾", `{"input_tokens":5,"output_tokens":2,"total_tokens":999}`, nil},
		{"错误类型", `{"input_tokens":"5","output_tokens":2}`, nil},
		{"额外写缓存", `{"input_tokens":5,"output_tokens":2,"cache_creation_input_tokens":1}`, nil},
		{"分时段写缓存", `{"input_tokens":5,"output_tokens":2,"cache_creation":{"ephemeral_1h_input_tokens":1}}`, nil},
		{"托管工具", `{"input_tokens":5,"output_tokens":2,"server_tool_use":{"web_search_requests":1}}`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := `{"id":"r","status":"completed","error":null,"usage":` + tc.counts + `}`
			for _, sse := range []bool{false, true} {
				data := body
				if sse {
					data = `{"type":"response.completed","response":` + body + `}`
				}
				o := outcome{status: 502}
				if !inspect([]byte(data), &o, sse) || o.status != 200 {
					t.Fatalf("有效终态无法交付，SSE=%t", sse)
				}
				if (o.meter == nil) != (tc.want == nil) || o.meter != nil && *o.meter != *tc.want {
					t.Fatalf("SSE=%t，期望计量 %+v，实际 %+v", sse, tc.want, o.meter)
				}
				if ok := o.signal(); ok == nil || *ok != (tc.want != nil) {
					t.Fatalf("计量可信度与线路信号不符，SSE=%t", sse)
				}
			}
		})
	}
}

// TestNativeStatus 验证 Compact 可以省略状态，但错误对象和非法状态不能冒充正常完成。
// 真实失败的终态不建立续聊归属，有核实用量时仍然可以进入按实结算。
func TestNativeStatus(t *testing.T) {
	const rest = `"id":"r","usage":{"input_tokens":5,"output_tokens":2,"total_tokens":7}}`
	for _, prefix := range []string{`"status":null,`, `"status":"",`, `"type":"error",`, `"error":{},`, `"status":"completed","error":{"code":"rejected"},`} {
		o := outcome{status: 502}
		if inspect([]byte("{"+prefix+rest), &o, false) || o.response != "" || o.meter != nil || o.status != 502 {
			t.Errorf("异常普通响应被采纳，字段为 %s", prefix)
		}
	}
	var compact outcome
	if !inspect([]byte("{"+rest), &compact, false) || compact.response != "r" || compact.meter == nil || *compact.meter != (usage{5, 0, 2}) {
		t.Fatal("合法 Compact 省略 status 后无法结算")
	}
	failed := outcome{status: 502}
	if !inspect([]byte(`{"status":"failed","error":{"code":"failure"},`+rest), &failed, false) || failed.response != "" || failed.status != 502 || failed.meter == nil || *failed.meter != (usage{5, 0, 2}) {
		t.Fatal("已确认失败应保留真实计量，不得创建续聊归属或成功样本")
	}
}

// nativeDone 用作可独立结算的完整原生终态，测试中可改写某个字段来构造矛盾。
const nativeDone = `{"type":"response.completed","response":{"id":"r","status":"completed","usage":{"input_tokens":5,"output_tokens":2,"total_tokens":7}}}`

// nativeRecorder 用任意分片、错误或 EOF 构成模拟上游读取器，校验网关建流后按事件返回结果。
func nativeRecorder(t *testing.T, reader io.Reader, model string) (outcome, string) {
	t.Helper()
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	res := &http.Response{Body: io.NopCloser(reader), Header: http.Header{"Content-Type": {"text/event-stream; charset=utf-8"}}}
	o := outcome{status: 502, publicModel: model}
	if err := stream(c, res, &o, "fixture-key"); err != nil || !w.Flushed || w.Code != http.StatusOK {
		t.Fatalf("流建立异常，HTTP=%d，刷新=%t，错误=%v", w.Code, w.Flushed, err)
	}
	return o, w.Body.String()
}

// TestNativeInterrupted 真实中断不能补造 SSE 终态。矛盾帧后追加另一完整终态，
// 确保第一次错误就结束，不从后续内容挑选可扣款的结果，且下游看不到伪成功。
func TestNativeInterrupted(t *testing.T) {
	const data = "data: " + nativeDone
	const done = data + "\n\n"
	for _, tc := range []struct {
		name, raw string
	}{
		{"缺结束空行", data + "\n"},
		{"末行缺换行", data},
		{"错误事件配完成数据", "event: error\n" + done + done},
		{"事件名冲突", "event: response.failed\n" + done + done},
		{"重复事件名", "event: response.completed\nevent: response.completed\n" + done},
		{"重复空事件名", "event:\nevent: response.completed\n" + done},
		{"额外空格属于事件名", "event:  response.completed\n" + done},
		{"空错误帧", "event: error\n\n" + done},
		{"无数据的失败帧", "event: response.failed\n\n" + done},
		{"通用错误", `data: {"type":"error","response":{"id":"r","usage":{"input_tokens":5,"output_tokens":2}}}` + "\n\n" + done},
		{"顶层附带错误", strings.Replace(done, `"response":`, `"error":{},"response":`, 1) + done},
		{"内层附带错误", strings.Replace(done, `"usage":`, `"error":{},"usage":`, 1) + done},
		{"内层状态矛盾", strings.Replace(done, `"status":"completed"`, `"status":"failed"`, 1) + done},
		{"内层状态无效", strings.Replace(done, `"status":"completed"`, `"status":null`, 1) + done},
		{"响应编号改变", `data: {"type":"response.created","response":{"id":"another"}}` + "\n\n" + done},
		{"过程事件带失败终态", `data: {"type":"response.in_progress","response":{"id":"r","status":"failed"}}` + "\n\n" + done},
		{"未确认结束", "data: [DONE]\n\n" + done},
		{"同一帧尾行含授权", data + "\n: fixture-key\n\n" + done},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o, out := nativeRecorder(t, iotest.OneByteReader(strings.NewReader(tc.raw)), "")
			if o.status != 502 || o.meter != nil || o.response != "" || o.limited {
				t.Fatalf("未确认的流形成了计费或绑定，状态=%d 计量=%+v 归属=%q", o.status, o.meter, o.response)
			}
			if !strings.Contains(out, "incomplete_stream") || strings.Contains(out, "response.completed") || strings.Contains(out, "fixture-key") {
				t.Fatalf("异常流未隔离，输出 %q", out)
			}
		})
	}
	broken := io.MultiReader(strings.NewReader(data+"\n"), iotest.ErrReader(io.ErrUnexpectedEOF))
	if o, out := nativeRecorder(t, broken, "demo"); o.meter != nil || o.response != "" || !strings.Contains(out, "incomplete_stream") {
		t.Fatal("上游读取报错后不得从缓冲区补齐别名映射的终态")
	}
}

// TestNativeLimited 只有截断原因和真实计量同时成立时才可排除在故障统计之外。
func TestNativeLimited(t *testing.T) {
	for _, reason := range []string{"max_output_tokens", "content_filter"} {
		raw := `data: {"type":"response.incomplete","response":{"status":"incomplete","id":"r","incomplete_details":{"reason":"` + reason + `"},"usage":{"input_tokens":5,"output_tokens":2,"total_tokens":7}}}` + "\n\n"
		o, _ := nativeRecorder(t, strings.NewReader(raw), "")
		if o.status != 200 || !o.limited || o.response != "" || o.signal() != nil || o.meter == nil || *o.meter != (usage{5, 0, 2}) {
			t.Errorf("%s 真实截断未按实记录或误计故障", reason)
		}
		bad, _ := nativeRecorder(t, strings.NewReader(strings.Replace(raw, `"total_tokens":7`, `"total_tokens":8`, 1)), "")
		if ok := bad.signal(); bad.status != 200 || !bad.limited || bad.meter != nil || ok == nil || *ok {
			t.Errorf("%s 不可信计量掩盖了线路故障", reason)
		}
	}
}

// TestNativeMappedStream 模拟 CRLF、多行 data、逐字节到达和同名输出文本。
// 只有协议中的型号字段可被重写，计量仍来自原始完成事件，重试字段不得下传。
func TestNativeMappedStream(t *testing.T) {
	raw := ": heartbeat\r\nretry: 400\r\n\r\n" +
		`data: {"type":"response.created","response":{"id":"r","model":"alias"}}` + "\r\n\r\n" +
		`data: {"type":"response.output_text.delta","delta":"alias"}` + "\r\n\r\n" +
		"event: response.completed\r\n" + `data: {"type":"response.completed",` + "\r\n" +
		`data: "response":{"id":"r","model":"alias","usage":{"input_tokens":5,"output_tokens":2}}}` + "\r\n\r\n"
	o, out := nativeRecorder(t, iotest.OneByteReader(strings.NewReader(raw)), "demo")
	if o.status != 200 || o.response != "r" || o.meter == nil || *o.meter != (usage{5, 0, 2}) {
		t.Fatalf("合法多行 SSE 未完成计量，状态=%d 归属=%q 计量=%+v", o.status, o.response, o.meter)
	}
	if strings.Count(out, `"model":"demo"`) != 2 || strings.Count(out, "alias") != 1 || !strings.Contains(out, `"delta":"alias"`) || strings.Contains(out, "retry:") || strings.Contains(out, "incomplete_stream") {
		t.Fatalf("型号映射或事件边界错误，输出 %q", out)
	}
}

// nativeWriteFailure 模拟下游客户端在终态写入时断开，不影响已经完成的上游读取。
type nativeWriteFailure struct{ gin.ResponseWriter }

func (nativeWriteFailure) Write([]byte) (int, error)       { return 0, io.ErrClosedPipe }
func (nativeWriteFailure) WriteString(string) (int, error) { return 0, io.ErrClosedPipe }

// TestNativeWriteFailure 在最后一帧交付失败时仍保留真实计量，失败不能被计为成功请求。
func TestNativeWriteFailure(t *testing.T) {
	for _, tc := range []struct {
		kind, data, binding string
	}{
		{"completed", nativeDone, "r"},
		{"failed", `{"type":"response.failed","response":{"status":"failed","error":{"code":"failure"},"id":"r","usage":{"input_tokens":5,"output_tokens":2}}}`, ""},
	} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Writer = nativeWriteFailure{c.Writer}
		r := &http.Response{Body: io.NopCloser(strings.NewReader("event: response." + tc.kind + "\ndata: " + tc.data + "\n\n")), Header: http.Header{"Content-Type": {"text/event-stream"}}}
		o := outcome{status: 502}
		if err := stream(c, r, &o, "fixture-key"); err != nil || o.meter == nil || *o.meter != (usage{5, 0, 2}) || o.response != tc.binding || (o.status == 200) != (tc.kind == "completed") {
			t.Errorf("%s 交付中断丢失了上游真实终态，状态=%d 归属=%q 计量=%+v 错误=%v", tc.kind, o.status, o.response, o.meter, err)
		}
	}
}
