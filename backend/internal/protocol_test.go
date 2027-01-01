// 三个客户端和三个回环商业源交叉验收。所有凭据、消息、价格和金额均属隔离测试库。
// 故障时同时核对推理次数和钱包，不允许“网页显示错误但后台多发一次”的情况。
package station

import (
	"bytes"
	"compress/gzip"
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

// exampleCall 正常请求同样限制为 17 个输出 Token。实际用量不能取自这个上限。
func exampleCall(p wire.Protocol, stream bool) string {
	body := map[string]any{"model": "demo", "stream": stream}
	// 模拟源会请求 lookup，本轮须按实际入口声明工具，不能借历史或默认授权执行。
	schema := map[string]any{"type": "object", "properties": map[string]any{"n": map[string]any{"type": "integer"}}}
	switch p {
	case wire.Responses:
		body["tools"] = []any{map[string]any{"type": "function", "name": "lookup", "parameters": schema}}
	case wire.Chat:
		body["tools"] = []any{map[string]any{"type": "function", "function": map[string]any{"name": "lookup", "parameters": schema}}}
	case wire.Messages:
		body["tools"] = []any{map[string]any{"name": "lookup", "input_schema": schema}}
	}
	if p == wire.Responses {
		body["input"] = "hello"
		body["max_output_tokens"] = 17
	} else {
		body["messages"] = []any{map[string]any{"role": "user", "content": "hello"}}
		body["max_tokens"] = 17
	}
	data, _ := json.Marshal(body)
	return string(data)
}

// upstreamAnswer 各协议均为未缓存输入 20、缓存读取 80、输出 10。模拟同时含文本和本地函数。
func upstreamAnswer(p wire.Protocol, stream bool) string {
	const resp = `{"id":"real_response","model":"vendor/v1","status":"completed","output":[{"id":"om","type":"message","role":"assistant","content":[{"type":"output_text","text":"你好"}]},{"type":"function_call","call_id":"lookup1","name":"lookup","arguments":"{\"n\":2}"}],"usage":{"input_tokens":100,"output_tokens":10,"input_tokens_details":{"cached_tokens":80}}}`
	const chat = `{"id":"real_chat","object":"chat.completion","model":"vendor/v1","choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","content":"你好","tool_calls":[{"type":"function","function":{"name":"lookup","arguments":"{\"n\":2}"},"id":"lookup1"}]}}],"usage":{"prompt_tokens":100,"completion_tokens":10,"prompt_tokens_details":{"cached_tokens":80}}}`
	const message = `{"id":"real_msg","type":"message","role":"assistant","model":"vendor/v1","content":[{"type":"text","text":"你好"},{"type":"tool_use","name":"lookup","id":"lookup1","input":{"n":2}}],"stop_reason":"tool_use","usage":{"input_tokens":20,"cache_read_input_tokens":80,"output_tokens":10}}`
	if !stream {
		return map[wire.Protocol]string{wire.Responses: resp, wire.Chat: chat, wire.Messages: message}[p]
	}
	var frames []string
	switch p {
	case wire.Responses:
		frames = []string{
			`{"type":"response.created","response":{"id":"real_response","model":"vendor/v1"}}`,
			`{"type":"response.output_text.delta","delta":"你好"}`,
			`{"type":"response.output_item.added","output_index":1,"item":{"type":"function_call","name":"lookup","call_id":"lookup1","arguments":""}}`,
			`{"type":"response.function_call_arguments.delta","output_index":1,"delta":"{\"n\":"}`,
			`{"type":"response.function_call_arguments.delta","output_index":1,"delta":"2}"}`,
			`{"type":"response.completed","response":` + resp + "}",
		}
	case wire.Chat:
		frames = []string{
			`{"id":"real_chat","model":"vendor/v1","choices":[{"index":0,"delta":{"role":"assistant","content":"你好"}}]}`,
			`{"id":"real_chat","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"type":"function","id":"lookup1","function":{"name":"lookup","arguments":"{\"n\":"}}]}}]}`,
			`{"id":"real_chat","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"2}"}}]},"finish_reason":"tool_calls"}]}`,
			`{"id":"real_chat","choices":[],"usage":{"prompt_tokens":100,"completion_tokens":10,"prompt_tokens_details":{"cached_tokens":80}}}`,
			"[DONE]",
		}
	case wire.Messages:
		frames = []string{
			`{"type":"message_start","message":{"id":"real_msg","type":"message","role":"assistant","content":[],"model":"vendor/v1","usage":{"input_tokens":20,"cache_read_input_tokens":80,"output_tokens":1}}}`,
			`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"你好"}}`,
			`{"type":"content_block_stop","index":0}`,
			`{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","name":"lookup","id":"lookup1","input":{}}}`,
			`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"n\":"}}`,
			`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"2}"}}`,
			`{"type":"content_block_stop","index":1}`,
			`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":10}}`,
			`{"type":"message_stop"}`,
		}
	}
	// 不依赖单次 Read 或单行 data，模拟上游在 JSON 属性边界拆行和 CRLF。
	frames[0] = strings.Replace(frames[0], ",", ",\r\ndata: ", 1)
	return "data: " + strings.Join(frames, "\r\n\r\ndata: ") + "\r\n\r\n"
}

// configureWire 只在首次登记时写入授权。后续只切换协议，不换密钥也必须变更代次。
func (d *dispatchFixture) configureWire(id, provider string, p wire.Protocol, revision int) {
	d.t.Helper()
	key := ""
	if revision == 0 {
		key = "test-fixture-" + id
	}
	w := d.must("/api/admin/routes", "route-op", fmt.Sprintf(`{"id":%q,"provider":%q,"origin":%q,"key":%q,"protocol":%q,
"priority":10,"weight":1,"active":true,"compact":false,"revision":%d,"models":["demo"],"model_map":{"demo":"vendor/v1"}}`,
		id, provider, d.s.router, key, p, revision), 200)
	if !strings.Contains(w.Body.String(), fmt.Sprintf(`"generation":%d`, revision+1)) {
		d.t.Fatal("切换协议后未隔离旧代次")
	}
}

// TestProtocolMatrix 每次更改上游协议后，以三个入口分别发 JSON 和 SSE，逐笔与上游原始用量核对。
func TestProtocolMatrix(t *testing.T) {
	var posts atomic.Int32
	var expected atomic.Value
	modes := []wire.Protocol{wire.Responses, wire.Chat, wire.Messages}
	d := newDispatchFixture(t, func(w http.ResponseWriter, r *http.Request) {
		p := expected.Load().(wire.Protocol)
		bearer, xkey := "Bearer test-fixture-main", ""
		if p == wire.Messages {
			bearer, xkey = "", "test-fixture-main"
			if r.Header.Get("Anthropic-Version") != "2023-06-01" {
				t.Error("没有登记的 Messages 版本头")
			}
		}
		if r.Header.Get("Authorization") != bearer || r.Header.Get("X-Api-Key") != xkey || r.Header.Get("Cookie") != "" || r.Header.Get("Anthropic-Beta") != "" || r.Header.Get("X-Routerapi-Profile") != "" {
			t.Error("上游身份头未按服务端协议组装")
		}
		if r.Method == http.MethodGet {
			if r.URL.Path != "/v1/models" {
				t.Error("未按固定路径核对目录")
			}
			io.WriteString(w, `{"data":[{"id":"vendor/v1"}]}`)
			return
		}
		posts.Add(1)
		var req map[string]any
		if json.NewDecoder(r.Body).Decode(&req) != nil || req["model"] != "vendor/v1" || r.URL.Path != p.Path() || r.URL.RawQuery != "" {
			t.Errorf("出站 %s 路径或模型映射错误", p)
		}
		if p == wire.Responses && (req["max_output_tokens"] != 17.0 || req["input"] == nil) ||
			p == wire.Messages && (req["max_tokens"] != 17.0 || req["messages"] == nil) ||
			p == wire.Chat && (req["max_tokens"] != 17.0 && req["max_completion_tokens"] != 17.0 || req["messages"] == nil) {
			t.Error("出站正文或输出上限与预留不符")
		}
		stream := req["stream"] == true
		if stream {
			w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
			if p == wire.Chat {
				opts, _ := req["stream_options"].(map[string]any)
				if opts["include_usage"] != true {
					t.Error("Chat 流式没有请求用量")
				}
			}
		}
		data := upstreamAnswer(p, stream)
		for len(data) > 0 {
			n := min(43, len(data))
			io.WriteString(w, data[:n])
			if stream {
				w.(http.Flusher).Flush()
			}
			data = data[n:]
		}
	})
	key := d.key(false, "")
	total := 0
	for rev, up := range modes {
		expected.Store(up)
		d.configureWire("main", "station", up, rev)
		for _, client := range modes {
			for _, stream := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s_to_%s_stream_%t", client, up, stream), func(t *testing.T) {
					w := d.must(client.Path(), key, exampleCall(client, stream), 200)
					body := w.Body.String()
					total++
					if int(posts.Load()) != total || strings.Contains(body, "vendor/v1") || !strings.Contains(body, "demo") || !strings.Contains(body, "你好") || !strings.Contains(body, "lookup1") ||
						strings.Contains(body, "test-fixture") || strings.Contains(body, "incomplete_stream") {
						t.Fatalf("响应、工具或请求次数不符，总计 %d 次，上游 %d 次", total, posts.Load())
					}
					if stream {
						end := map[wire.Protocol]string{wire.Chat: "data: [DONE]", wire.Messages: "message_stop", wire.Responses: "response.completed"}[client]
						if !w.Flushed || !strings.Contains(body, end) {
							t.Fatalf("流缺少终态 %s", end)
						}
					} else {
						var parsed map[string]any
						key := map[wire.Protocol]string{wire.Chat: "choices", wire.Messages: "content", wire.Responses: "output"}[client]
						if json.Unmarshal(w.Body.Bytes(), &parsed) != nil || parsed[key] == nil {
							t.Fatalf("客户端没有收到 %s", key)
						}
					}
					d.check(`(SELECT state='settled' AND fee=60 AND input=100 AND cached=80 AND output=10
 AND upstream_protocol=$2 AND endpoint=$3 AND route_ok FROM requests WHERE id=$1)
 AND (SELECT amount=2034 AND output_limit=17 FROM billing_reservations WHERE request_id=$1)`, w.Header().Get("X-Request-Id"), string(up), client.Path())
				})
			}
		}
	}
	d.check(`(SELECT count(*)=1 FROM response_bindings WHERE route_generation=1)
 AND (SELECT count(*)=18 FROM requests) AND (SELECT held=0 AND balance=9000000-18*60 FROM wallets WHERE uid=802)`)
	d.must("/v1/responses", key, `{"model":"demo","previous_response_id":"real_response","input":"followup"}`, 409)
	d.must("/v1/responses/compact", key, `{"model":"demo","input":[]}`, 404)
	if posts.Load() != 18 {
		t.Fatal("跨代续聊或非原生 Compact 不应发送推理")
	}
}

// TestMessagesAuthAndLimits 覆盖 x-api-key 与 Bearer 的边界及压缩体。无效参数必须在预扣前失败。
func TestMessagesAuthAndLimits(t *testing.T) {
	var calls atomic.Int32
	d := newDispatchFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			io.WriteString(w, `{"data":[{"id":"vendor/v1"}]}`)
			return
		}
		calls.Add(1)
		io.WriteString(w, upstreamAnswer(wire.Messages, false))
	})
	d.configureWire("main", "station", wire.Messages, 0)
	key := d.key(false, "")
	for _, path := range []string{"/v1/models", "/v1/messages", "/v1/chat/completions", "/v1/responses"} {
		for _, mixed := range []bool{false, true} {
			var buf bytes.Buffer
			z := gzip.NewWriter(&buf)
			io.WriteString(z, exampleCall(wire.Messages, false))
			z.Close()
			method := "POST"
			if path == "/v1/models" {
				method = "GET"
			}
			req := httptest.NewRequest(method, path, &buf)
			req.Header.Set("X-Api-Key", key)
			req.Header.Set("Content-Encoding", "gzip")
			if mixed {
				req.Header.Set("Authorization", "Bearer "+key)
			}
			w := httptest.NewRecorder()
			d.h.ServeHTTP(w, req)
			ok := !mixed && (path == "/v1/messages" || path == "/v1/models")
			if ok && w.Code != 200 || !ok && w.Code != 401 {
				t.Errorf("不符合入口认证范围 %s %v 得到 %d", path, mixed, w.Code)
			}
			if !ok && path == "/v1/messages" && !strings.Contains(w.Body.String(), "authentication_error") {
				t.Error("Messages 错误格式不兼容")
			}
		}
	}
	d.must("/v1/messages", key, `{"model":"demo","messages":[],"max_tokens":101}`, 400)
	d.must("/v1/messages", key, `{"model":"demo","messages":[{"role":"user","content":"x"}],"max_tokens":10,"provider":"unknown"}`, 400)
	d.must("/v1/chat/completions", key, `{"model":"demo","n":2,"messages":[{"role":"user","content":"x"}]}`, 400)
	d.must("/v1/responses", key, `{"model":"demo","input":"x","max_output_tokens":null}`, 400)
	if calls.Load() != 1 {
		t.Fatal("无效授权或非法跨协议参数到达上游")
	}
	d.check("(SELECT count(*)=1 FROM requests) AND (SELECT held=0 FROM wallets WHERE uid=802)")
}

// TestProtocolUsageBounds 用少量输入腾出冻结余额，构造费用仍在冻结额内的超量输出。
// 自动计费与管理员核对必须遵守同一请求上限，且不为越界的原生结果建立续聊绑定。
func TestProtocolUsageBounds(t *testing.T) {
	var protocol atomic.Value
	var posts atomic.Int32
	d := newDispatchFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			io.WriteString(w, `{"data":[{"id":"vendor/v1"}]}`)
			return
		}
		posts.Add(1)
		raw := upstreamAnswer(protocol.Load().(wire.Protocol), false)
		raw = strings.Replace(raw, `"output_tokens":10`, `"output_tokens":18`, 1)
		raw = strings.Replace(raw, `"completion_tokens":10`, `"completion_tokens":18`, 1)
		io.WriteString(w, raw)
	})
	key := d.key(false, "")
	for rev, p := range []wire.Protocol{wire.Responses, wire.Messages, wire.Chat} {
		protocol.Store(p)
		d.configureWire("main", "station", p, rev)
		w := d.must(wire.Responses.Path(), key, exampleCall(wire.Responses, false), 200)
		id := w.Header().Get("X-Request-Id")
		d.check(`(SELECT state='review' AND fee=0 AND NOT route_ok FROM requests WHERE id=$1)
            AND NOT EXISTS(SELECT 1 FROM response_bindings)
            AND (SELECT held=2034 AND balance=9000000 FROM wallets WHERE uid=802)`, id)
		for _, units := range []string{`"input":100,"output":18`, `"input":2001,"output":1`} {
			d.must("/api/admin/resolve", "route-op", fmt.Sprintf(`{"reference":%q,%s}`, id, units), 409)
		}
		d.must("/api/admin/resolve", "route-op", fmt.Sprintf(`{"reference":%q,"release":true}`, id), 200)
	}
	if posts.Load() != 3 {
		t.Fatalf("收到异常用量后的发起次数为 %d", posts.Load())
	}
	d.check(`(SELECT held=0 AND balance=9000000 FROM wallets WHERE uid=802)`)
}

// TestProtocolFrameAccounting 将异常终态和分段累计用量走完预扣、交付、结算路径。
// 模拟上游每次只接收一笔推理。只有真实的累计计数补齐、终态一致时允许扣款。
func TestProtocolFrameAccounting(t *testing.T) {
	const interrupted = `data: {"type":"response.cancelled"}` + "\n\n"
	const nullStatus = `{"id":"r","status":null,"output":[],"usage":{"input_tokens":100,"output_tokens":10}}`
	// 首帧只给缓存、初始输出和阶段总数，末次增量补充未缓存输入与最终累计输出。
	msg := strings.Replace(upstreamAnswer(wire.Messages, true), `"input_tokens":20,`, `"total_tokens":101,`, 1)
	msg = strings.Replace(msg, `"output_tokens":10`, `"input_tokens":20,"output_tokens":10`, 1)
	cases := []struct {
		up               wire.Protocol
		stream           bool
		raw              string
		httpStatus       int
		complete, settle bool
	}{
		{wire.Responses, false, nullStatus, 502, false, false},
		{wire.Responses, true, interrupted + upstreamAnswer(wire.Responses, true), 200, false, false},
		{wire.Messages, true, msg, 200, true, true},
		{wire.Messages, true, strings.Replace(msg, `"total_tokens":101`, `"total_tokens":102`, 1), 200, true, false},
	}
	var posts atomic.Int32
	d := newDispatchFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			io.WriteString(w, `{"data":[{"id":"vendor/v1"}]}`)
			return
		}
		i := int(posts.Add(1)) - 1
		if i >= len(cases) || r.URL.Path != cases[i].up.Path() {
			t.Errorf("第 %d 次推理发生重放或线路协议不符", i+1)
			w.WriteHeader(502)
			return
		}
		if cases[i].stream {
			w.Header().Set("Content-Type", "text/event-stream")
		}
		io.WriteString(w, cases[i].raw)
	})
	key := d.key(false, "")
	revision := 0
	for i, tc := range cases {
		if i == 0 || tc.up != cases[i-1].up {
			d.configureWire("main", "station", tc.up, revision)
			revision++
		}
		w := d.must(wire.Chat.Path(), key, exampleCall(wire.Chat, tc.stream), tc.httpStatus)
		id := w.Header().Get("X-Request-Id")
		if int(posts.Load()) != i+1 || strings.Contains(w.Body.String(), "[DONE]") != tc.complete ||
			tc.stream && strings.Contains(w.Body.String(), "incomplete_stream") == tc.complete {
			t.Fatalf("第 %d 次推理的终态或请求次数不符，已发送 %d 次", i+1, posts.Load())
		}
		if tc.settle {
			d.check(`(SELECT state='settled' AND fee=60 AND input=100 AND cached=80 AND output=10 AND route_ok FROM requests WHERE id=$1)`, id)
		} else {
			d.check(`(SELECT state='review' AND fee=0 AND NOT route_ok FROM requests WHERE id=$1) AND
				(SELECT held=2034 FROM wallets WHERE uid=802)`, id)
			d.must("/api/admin/resolve", "route-op", fmt.Sprintf(`{"reference":%q,"release":true}`, id), 200)
		}
	}
	// 仅剩 Messages 线路，末尾助手续写不等价于一次全新生成，不能预扣或试发。
	d.must(wire.Chat.Path(), key, `{"model":"demo","messages":[{"role":"user","content":"x"},{"role":"assistant","content":"partial"}]}`, 400)
	d.check(`(SELECT count(*)=4 FROM requests) AND NOT EXISTS(SELECT 1 FROM response_bindings) AND
		(SELECT held=0 AND balance=9000000-60 FROM wallets WHERE uid=802)`)
	if int(posts.Load()) != len(cases) {
		t.Fatalf("不兼容历史仍被发送，累计 %d 次", posts.Load())
	}
}

// TestNativeStreamBudgetAccounting 上游先发出 64 MiB 的完整注释帧，随后才给出用量。
// 建流后 HTTP 仍是 200，网关必须终止交付、保留冻结供核对，不能绑定响应或重发付费请求。
func TestNativeStreamBudgetAccounting(t *testing.T) {
	var posts atomic.Int32
	d := newDispatchFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			io.WriteString(w, `{"data":[{"id":"vendor/v1"}]}`)
			return
		}
		posts.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		block := ":" + strings.Repeat("p", (64<<10)-3) + "\n\n"
		for range 1024 {
			if _, err := io.WriteString(w, block); err != nil {
				return
			}
		}
		io.WriteString(w, "data: "+nativeDone+"\n\n")
	})
	d.configureWire("main", "station", wire.Responses, 0)
	key := d.key(false, "")
	w := d.must(wire.Responses.Path(), key, exampleCall(wire.Responses, true), 200)
	id := w.Header().Get("X-Request-Id")
	out := w.Body.String()
	if posts.Load() != 1 || !strings.Contains(out, "incomplete_stream") || strings.Contains(out, "response.completed") {
		t.Fatalf("超限流未按断流终止，推理次数=%d，交付字节数=%d", posts.Load(), len(out))
	}
	d.check(`(SELECT state='review' AND fee=0 AND input IS NULL AND output IS NULL AND NOT route_ok FROM requests WHERE id=$1)
 AND NOT EXISTS(SELECT FROM response_bindings) AND NOT EXISTS(SELECT FROM wallet_transactions WHERE kind='settled')
 AND (SELECT held=2034 AND balance=9000000 FROM wallets WHERE uid=802)`, id)
	d.must("/api/admin/resolve", "route-op", fmt.Sprintf(`{"reference":%q,"release":true}`, id), 200)
	d.check(`(SELECT state='released' FROM requests WHERE id=$1)
 AND (SELECT held=0 AND balance=9000000 FROM wallets WHERE uid=802)
 AND (SELECT count(*)=1 FROM wallet_transactions WHERE kind='released' AND reference=$1)`, id)
}

// TestProtocolDispatch 确认同优先级原生优先。主备顺序可由运营调整，但只有真正兼容
// 这次消息及参数的线路才能入选，不能先扣款再发现目标协议不支持。
func TestProtocolDispatch(t *testing.T) {
	var posts atomic.Int32
	d := newDispatchFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			io.WriteString(w, `{"data":[{"id":"vendor/v1"}]}`)
			return
		}
		posts.Add(1)
		for _, p := range []wire.Protocol{wire.Chat, wire.Messages, wire.Responses} {
			if r.URL.Path == p.Path() {
				io.WriteString(w, upstreamAnswer(p, false))
				return
			}
		}
		t.Error("意外的推理协议")
	})
	key := d.key(false, "")
	d.configureWire("chat", "station", wire.Chat, 0)
	d.configureWire("messages", "station", wire.Messages, 0)
	for _, p := range []wire.Protocol{wire.Chat, wire.Messages} {
		for i := 0; i < 3; i++ {
			w := d.must(p.Path(), key, exampleCall(p, false), 200)
			d.check("(SELECT state='settled' AND route_id=$2 AND upstream_protocol=$2 FROM requests WHERE id=$1)", w.Header().Get("X-Request-Id"), string(p))
		}
	}
	// 将原生 Chat 调成备用，通用文本走主线路，Chat 专有的控制项仍须走 Chat。
	d.must("/api/admin/routes", "route-op", fmt.Sprintf(`{"id":"chat","provider":"station","origin":%q,"protocol":"chat","priority":20,"weight":1,"active":true,"compact":false,"revision":1,"models":["demo"],"model_map":{"demo":"vendor/v1"}}`, d.s.router), 200)
	w := d.must(wire.Chat.Path(), key, exampleCall(wire.Chat, false), 200)
	d.check("(SELECT upstream_protocol='messages' FROM requests WHERE id=$1)", w.Header().Get("X-Request-Id"))
	w = d.must(wire.Chat.Path(), key, strings.TrimSuffix(exampleCall(wire.Chat, false), "}")+`,"seed":1}`, 200)
	d.check("(SELECT upstream_protocol='chat' FROM requests WHERE id=$1)", w.Header().Get("X-Request-Id"))
	d.must(wire.Responses.Path(), key, `{"model":"demo","input":"ok","reasoning":{"summary":"detailed"}}`, 400)
	if posts.Load() != 8 {
		t.Fatal("不兼容请求不得向替代线路发送")
	}
	d.check("(SELECT count(*)=8 FROM requests) AND (SELECT held=0 FROM wallets WHERE uid=802)")
}
