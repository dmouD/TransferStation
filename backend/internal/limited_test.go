// 通过真实网关、隔离账库与本机模拟上游，核实截断、用量、告警和客户统计相互独立。
// 每个入口只发一次付费 POST，不重试，不把合成的终态或残缺函数写入续聊归属。
package station

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"transferstation/internal/wire"
)

// limitedUpstream 给每笔推理指定一份模拟响应，目录查询不计入调用次数。
// 原子读写用于在测试协程与本地 HTTP 服务之间传递当前样本，不在服务端拼接下一次结果。
type limitedUpstream struct {
	body  atomic.Value
	posts atomic.Int32
}

// serve 对 SSE 设置实际媒体类型，普通 JSON 仍走网关的整包解码流程。
func (u *limitedUpstream) serve(w http.ResponseWriter, r *http.Request) {
	if r.Method == "GET" {
		io.WriteString(w, `{"data":[{"id":"vendor/v1"}]}`)
		return
	}
	u.posts.Add(1)
	body := u.body.Load().(string)
	if strings.HasPrefix(body, "data:") {
		w.Header().Set("Content-Type", "text/event-stream")
	}
	io.WriteString(w, body)
}

// limitedAnswer 沿用协议矩阵的价格和缓存样本，仅把最后的本地函数截断。
// 普通 Messages 使用空对象占位，Chat 与流式 Messages 则在参数值到达前停止。
func limitedAnswer(up wire.Protocol, stream bool) string {
	body := upstreamAnswer(up, stream)
	switch up {
	case wire.Responses:
		return strings.NewReplacer(
			`"status":"completed"`, `"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"}`,
			`"response.completed"`, `"response.incomplete"`,
			`"arguments":"{\"n\":2}"`, `"arguments":"{\"n\":","status":"incomplete"`,
			`"delta":"2}"`, `"delta":""`,
		).Replace(body)
	case wire.Chat:
		return strings.NewReplacer(
			`"finish_reason":"tool_calls"`, `"finish_reason":"length"`,
			`"arguments":"{\"n\":2}"`, `"arguments":"{\"n\":"`,
			`"arguments":"2}"`, `"arguments":""`,
		).Replace(body)
	default:
		return strings.NewReplacer(
			`"stop_reason":"tool_use"`, `"stop_reason":"max_tokens"`,
			`"input":{"n":2}`, `"input":{}`,
			`"partial_json":"2}"`, `"partial_json":""`,
		).Replace(body)
	}
}

// lastFrameFailure 只在写入指定终帧时模拟客户端退出。底层请求上下文还未收到取消信号，
// 以覆盖写入先报错、取消通知稍后到达的时序。普通 JSON 只有一次正文写入。
type lastFrameFailure struct {
	*httptest.ResponseRecorder
	marker string
	failed bool
}

// Write 同时覆盖 JSON 一次写入和流式协议终帧写入，前面的文本仍可正常刷新。
func (w *lastFrameFailure) Write(b []byte) (int, error) {
	if strings.Contains(string(b), w.marker) {
		w.failed = true
		return 0, io.ErrClosedPipe
	}
	return w.ResponseRecorder.Write(b)
}

// WriteString 让使用字符串写出的 SSE 片段走同一处故障注入。
func (w *lastFrameFailure) WriteString(s string) (int, error) { return w.Write([]byte(s)) }

// TestLimitedLastWrite 最终计量已经到达网关，客户却没收到最后一帧。
// 按实结算一次并保留截断证据，不计入已交付统计或线路故障，不重发。
func TestLimitedLastWrite(t *testing.T) {
	var up limitedUpstream
	d := newDispatchFixture(t, up.serve)
	key := d.key(false, "")
	cases := []struct {
		up, client wire.Protocol
		stream     bool
		marker     string
	}{
		{wire.Responses, wire.Responses, true, "response.incomplete"},
		{wire.Chat, wire.Chat, true, "[DONE]"},
		{wire.Messages, wire.Messages, true, "message_stop"},
		{wire.Chat, wire.Chat, false, "length"},
		{wire.Responses, wire.Responses, false, "max_output_tokens"},
		{wire.Messages, wire.Responses, true, "response.incomplete"},
	}
	for rev, tc := range cases {
		d.configureWire("main", "station", tc.up, rev)
		up.body.Store(limitedAnswer(tc.up, tc.stream))
		w := &lastFrameFailure{ResponseRecorder: httptest.NewRecorder(), marker: tc.marker}
		req := httptest.NewRequest("POST", tc.client.Path(), strings.NewReader(exampleCall(tc.client, tc.stream)))
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/json")
		d.h.ServeHTTP(w, req)
		if !w.failed || req.Context().Err() != nil {
			t.Fatalf("入口 %s 上游 %s 未能单独模拟末次写入失败", tc.client, tc.up)
		}
		d.check(`status=499 AND limited AND state='settled' AND fee=60 AND route_ok IS NULL
 FROM requests WHERE id=$1`, w.Header().Get("X-Request-Id"))
	}
	d.check(`(SELECT balance=9000000-$1::bigint*60 AND held=0 FROM wallets WHERE uid=802)
 AND (SELECT count(*)=$1 FROM wallet_transactions WHERE kind='settled')
 AND NOT EXISTS(SELECT FROM response_bindings)`, len(cases))
	body := d.must("/api/usage", "route-reader", "", 200).Body.String()
	if int(up.posts.Load()) != len(cases) || !strings.Contains(body, `"limited":0`) || !strings.Contains(body, `"completed":0`) {
		t.Errorf("客户端断开后发生重放或误计交付，调用 %d 次，汇总 %s", up.posts.Load(), body)
	}
}

// checkRequestAlerts 直接读取运营通知所用的计数，避免依赖磁盘余量、发信冷却或真实 SMTP。
func checkRequestAlerts(t *testing.T, s *Server, want int) {
	t.Helper()
	got, _, err := s.requestAlerts(context.Background())
	if err != nil || got != want {
		t.Fatalf("异常请求告警应计入 %d 笔，实际 %d，错误 %v", want, got, err)
	}
}

// TestLimitedAccounting 三种协议分别作入口和上游，验证 JSON 及 SSE 的全部 18 种组合。
// 每次未缓存输入 20、缓存 80、输出 10，费用 60 微元。只有客户协议不同才移除截断的工具。
func TestLimitedAccounting(t *testing.T) {
	var server limitedUpstream
	d := newDispatchFixture(t, server.serve)
	key := d.key(false, "")
	modes := []wire.Protocol{wire.Responses, wire.Chat, wire.Messages}
	stops := map[wire.Protocol]string{wire.Responses: "max_output_tokens", wire.Chat: "length", wire.Messages: "max_tokens"}
	ends := map[wire.Protocol]string{wire.Responses: "response.incomplete", wire.Chat: "[DONE]", wire.Messages: "message_stop"}
	for rev, up := range modes {
		d.configureWire("main", "station", up, rev)
		for _, client := range modes {
			for _, stream := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s_to_%s_stream_%t", client, up, stream), func(t *testing.T) {
					server.body.Store(limitedAnswer(up, stream))
					sample := *d
					sample.t = t
					w := sample.must(client.Path(), key, exampleCall(client, stream), 200)
					body := w.Body.String()
					if !strings.Contains(body, stops[client]) || !strings.Contains(body, "你好") ||
						strings.Contains(body, "incomplete_stream") || strings.Contains(body, "vendor/v1") ||
						stream && (!w.Flushed || !strings.Contains(body, ends[client])) ||
						!stream && !json.Valid(w.Body.Bytes()) || strings.Contains(body, "lookup1") != (client == up) {
						t.Fatalf("截断响应丢失终态、模型映射或错误交付工具，入口 %s，上游 %s，流式 %t", client, up, stream)
					}
					id := w.Header().Get("X-Request-Id")
					sample.check(`(SELECT status=200 AND limited AND state='settled' AND route_ok IS NULL
 AND input=100 AND cached=80 AND output=10 AND fee=60 FROM requests WHERE id=$1)
 AND (SELECT count(*)=1 AND sum(amount)=-60 FROM wallet_transactions WHERE reference=$1 AND kind='settled')`, id)
				})
			}
		}
	}
	if server.posts.Load() != 18 {
		t.Fatalf("18 笔推理中出现遗漏或重放，上游共收到 %d 次", server.posts.Load())
	}
	d.check(`(SELECT held=0 AND balance=9000000-18*60 FROM wallets WHERE uid=802)
 AND (SELECT held=0 AND spent=18*60 FROM api_keys WHERE uid=802)
 AND (SELECT sum(tokens)=18*110 AND sum(fee)=18*60 FROM daily_usage)
 AND NOT EXISTS(SELECT FROM response_bindings)
 AND NOT EXISTS(SELECT FROM route_health WHERE call_failures>0 OR cooldown_until IS NOT NULL)`)
	checkRequestAlerts(t, d.s, 0)
	if strings.Contains(d.must("/api/public", "", "", 200).Body.String(), `"service":"recent"`) {
		t.Fatal("只有截断记录时首页误报近期完整响应")
	}
	for _, group := range []string{"model", "key", "provider"} {
		var report struct {
			Items []struct {
				Calls, Completed, Limited, Unresolved int
				Average                               json.RawMessage `json:"average_ms"`
				Fee                                   string
			}
		}
		w := d.must("/api/usage?group="+group, "route-reader", "", 200)
		if json.Unmarshal(w.Body.Bytes(), &report) != nil || len(report.Items) != 1 {
			t.Fatalf("按 %s 汇总截断记录失败", group)
		}
		v := report.Items[0]
		if v.Calls != 18 || v.Completed != 0 || v.Limited != 18 || v.Unresolved != 0 || string(v.Average) != "null" || v.Fee != "1080" {
			t.Errorf("按 %s 汇总时截断混入了完整响应或消费有误，实际 %+v", group, v)
		}
	}
	for path, session := range map[string]string{"/api/data/requests": "route-reader", "/api/admin/data/requests": "route-op"} {
		w := d.must(path, session, "", 200)
		if strings.Count(w.Body.String(), `"limited":true`) != 18 {
			t.Errorf("%s 未完整展示 18 次截断", path)
		}
	}
}

// TestLimitedReview 上游确认了截断，但计数缺失、相互矛盾或超过客户的 17 Token 上限。
// 逐项验证运营核对、无费用释放与超时回收均不会改写首次技术结果，也不重复扣费。
func TestLimitedReview(t *testing.T) {
	var up limitedUpstream
	d := newDispatchFixture(t, up.serve)
	key := d.key(false, "")
	for rev, tc := range []struct {
		p                    wire.Protocol
		before, after, state string
	}{
		{wire.Chat, `"completion_tokens":10`, `"omitted":10`, "settled"},
		{wire.Messages, `"output_tokens":10`, `"output_tokens":10,"total_tokens":999`, "released"},
		{wire.Responses, `"output_tokens":10`, `"output_tokens":18`, "loss"},
	} {
		d.configureWire("main", "station", tc.p, rev)
		up.body.Store(strings.Replace(limitedAnswer(tc.p, true), tc.before, tc.after, 1))
		w := d.must(tc.p.Path(), key, exampleCall(tc.p, true), 200)
		id := w.Header().Get("X-Request-Id")
		d.check(`(SELECT status=200 AND limited AND state='review' AND NOT route_ok AND input IS NULL AND fee=0 FROM requests WHERE id=$1)
 AND (SELECT held=2034 FROM wallets WHERE uid=802) AND (SELECT held=2034 FROM api_keys WHERE uid=802)`, id)
		checkRequestAlerts(t, d.s, 1)
		switch tc.state {
		case "settled":
			body := fmt.Sprintf(`{"reference":%q,"input":100,"cached":80,"output":10}`, id)
			d.must("/api/admin/resolve", "route-reader", body, 403)
			d.must("/api/admin/resolve", "route-op", body, 200)
			d.must("/api/admin/resolve", "route-op", body, 409)
		case "released":
			d.must("/api/admin/resolve", "route-op", fmt.Sprintf(`{"reference":%q,"release":true}`, id), 200)
		case "loss":
			d.exec("UPDATE requests SET created=now()-interval '31 minutes' WHERE id=$1", id)
			for range 2 {
				if err := d.s.recoverHolds(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
		}
		d.check(`(SELECT state=$2 AND status=200 AND limited AND NOT route_ok FROM requests WHERE id=$1)
 AND (SELECT count(*)=1 FROM wallet_transactions WHERE reference=$1 AND kind=$2)
 AND (SELECT held=0 AND balance=9000000-60 FROM wallets WHERE uid=802)
 AND (SELECT held=0 AND spent=60 FROM api_keys WHERE uid=802)
 AND NOT EXISTS(SELECT FROM response_bindings)`, id, tc.state)
		checkRequestAlerts(t, d.s, 0)
	}
}

// TestLimitedBoundary 对比正常截断、缺终帧的断流、带真实消耗的失败和完整但待核的请求。
// 即使每笔对外都返回了 HTTP 200，也只有完整响应进入平均耗时，断流和失败仍要告警。
func TestLimitedBoundary(t *testing.T) {
	var posts atomic.Int32
	d := newDispatchFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			io.WriteString(w, `{"data":[{"id":"vendor/v1"}]}`)
			return
		}
		switch posts.Add(1) {
		case 1:
			io.WriteString(w, strings.Replace(limitedAnswer(wire.Chat, false), "length", "content_filter", 1))
		case 2:
			w.Header().Set("Content-Type", "text/event-stream")
			// 停止原因和用量尾帧已到，但 [DONE] 没有到达。不能用 EOF 补齐。
			body, _, _ := strings.Cut(limitedAnswer(wire.Chat, true), "data: [DONE]")
			io.WriteString(w, body)
		case 3:
			io.WriteString(w, `{"id":"failed","status":"failed","usage":{"input_tokens":4,"output_tokens":3}}`)
		case 4:
			io.WriteString(w, `{"id":"complete","status":"completed"}`)
		}
	})
	key := d.key(false, "")
	d.configureWire("main", "station", wire.Chat, 0)
	d.must(wire.Chat.Path(), key, exampleCall(wire.Chat, false), 200)
	checkRequestAlerts(t, d.s, 0)
	w := d.must(wire.Chat.Path(), key, exampleCall(wire.Chat, true), 200)
	if !strings.Contains(w.Body.String(), "incomplete_stream") {
		t.Fatal("Chat 缺失 [DONE] 没有交付断流错误")
	}
	d.check(`state='review' AND status=502 AND NOT limited AND fee=0 AND NOT route_ok FROM requests WHERE id=$1`, w.Header().Get("X-Request-Id"))
	checkRequestAlerts(t, d.s, 1)
	d.configureWire("main", "station", wire.Responses, 1)
	w = d.must(wire.Responses.Path(), key, exampleCall(wire.Responses, false), 200)
	d.check(`state='settled' AND status=502 AND NOT limited AND fee=10 AND NOT route_ok FROM requests WHERE id=$1`, w.Header().Get("X-Request-Id"))
	checkRequestAlerts(t, d.s, 2)
	w = d.must(wire.Responses.Path(), key, exampleCall(wire.Responses, false), 200)
	d.check(`state='review' AND status=200 AND NOT limited AND fee=0 AND NOT route_ok FROM requests WHERE id=$1`, w.Header().Get("X-Request-Id"))
	checkRequestAlerts(t, d.s, 3)
	d.exec("UPDATE requests SET elapsed=CASE WHEN id=$1 THEN 125 ELSE 5000 END", w.Header().Get("X-Request-Id"))
	body := d.must("/api/usage", "route-reader", "", 200).Body.String()
	for _, field := range []string{`"calls":4`, `"completed":1`, `"limited":1`, `"unresolved":2`, `"average_ms":125`, `"fee":"70"`} {
		if !strings.Contains(body, field) {
			t.Errorf("混合统计缺少 %s，实际 %s", field, body)
		}
	}
	if posts.Load() != 4 {
		t.Errorf("故障或截断被重放，实际发出 %d 笔推理", posts.Load())
	}
}
