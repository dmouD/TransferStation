// 用离线帧验证三种协议计数的可信边界。不得从半截工具、增量计数或缺失的终态合成账单。
package wire

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// TestReplyMeter 区分缓存内含与外加。异常计数仍让客户看到正常文本，资金进入待核。
func TestReplyMeter(t *testing.T) {
	for _, tc := range []struct {
		label string
		p     Protocol
		raw   string
		want  *Tokens
	}{
		{"零值", Chat, `{"prompt_tokens":0,"completion_tokens":0}`, &Tokens{}},
		{"缺输入", Chat, `{"completion_tokens":4}`, nil},
		{"缓存超输入", Chat, `{"prompt_tokens":1,"completion_tokens":1,"prompt_tokens_details":{"cached_tokens":3}}`, nil},
		{"总量矛盾", Responses, `{"input_tokens":6,"output_tokens":1,"total_tokens":8}`, nil},
		{"读缓存单列", Messages, `{"input_tokens":6,"output_tokens":1,"cache_read_input_tokens":4}`, &Tokens{10, 4, 1}},
		{"超出范围", Messages, `{"input_tokens":9223372036854775807,"output_tokens":1,"cache_read_input_tokens":4}`, nil},
		{"写缓存", Messages, `{"input_tokens":6,"output_tokens":1,"cache_creation_input_tokens":2}`, nil},
		{"分段写缓存", Messages, `{"input_tokens":6,"output_tokens":1,"cache_creation":{"ephemeral_1h_input_tokens":2}}`, nil},
		{"托管工具", Messages, `{"input_tokens":6,"output_tokens":1,"server_tool_use":{"web_search_requests":1}}`, nil},
	} {
		var c counts
		if err := json.Unmarshal([]byte(tc.raw), &c); err != nil {
			t.Fatal(err)
		}
		got := c.tokens(tc.p)
		if (got == nil) != (tc.want == nil) || got != nil && *got != *tc.want {
			t.Errorf("%s 计量得到 %v，应为 %v", tc.label, got, tc.want)
		}
	}
}

// TestMessagesCumulative 中间计数只用于检测回退。缺失 message_stop 或最后的用量均不能扣款。
func TestMessagesCumulative(t *testing.T) {
	const start = `{"type":"message_start","message":{"id":"abc","type":"message","role":"assistant","content":[],"usage":{"input_tokens":5,"cache_read_input_tokens":3,"output_tokens":1,"total_tokens":9}}}`
	const delta = `{"type":"message_delta","delta":{},"usage":{"output_tokens":2}}`
	const end = `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":7}}`
	const stop = `{"type":"message_stop"}`
	ignore := func(string, []byte) error { return nil }
	for _, tc := range []struct {
		label, last string
		stop, ok    bool
	}{
		{"正常累计", end, true, true},
		{"正确终态总量", strings.Replace(end, `"output_tokens"`, `"total_tokens":15,"output_tokens"`, 1), true, true},
		{"终态总量矛盾", strings.Replace(end, `"output_tokens"`, `"total_tokens":999,"output_tokens"`, 1), true, false},
		{"撤回输入", strings.Replace(end, `"output_tokens"`, `"input_tokens":1,"output_tokens"`, 1), true, false},
		{"显式撤回缓存", strings.Replace(end, `"output_tokens"`, `"cache_read_input_tokens":0,"output_tokens"`, 1), true, false},
		{"尾帧缺计数", strings.Replace(end, `"output_tokens":7`, "", 1), true, false},
		{"输出量回退", strings.Replace(end, ":7", ":1", 1), true, false},
		{"无停止事件", end, false, false},
	} {
		r := NewReply(Messages, Chat, "demo", "req_test")
		frames := []string{start, delta, tc.last}
		if tc.stop {
			frames = append(frames, stop)
		}
		for _, raw := range frames {
			if err := r.Event([]byte(raw), ignore); err != nil {
				t.Fatal(tc.label, err)
			}
		}
		if r.Done != tc.stop || (r.Usage != nil) != tc.ok || r.Usage != nil && *r.Usage != (Tokens{8, 3, 7}) {
			t.Errorf("%s 终态 %t 用量 %v", tc.label, r.Done, r.Usage)
		}
	}
}

// TestToolAndTermination 拒绝伪造成功、无证据计费、半个 JSON 参数及错误原因与工具的冲突。
func TestToolAndTermination(t *testing.T) {
	ignore := func(string, []byte) error { return nil }
	const text = `{"id":"x","choices":[{"index":0,"delta":{"content":"a"},"finish_reason":"stop"}]}`
	const tool = `{"id":"x","choices":[{"index":0,"delta":{"tool_calls":[{"id":"c1","index":0,"function":{"name":"demo","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`
	const usage = `{"id":"x","choices":[],"usage":{"prompt_tokens":4,"completion_tokens":3}}`
	const done = "[DONE]"
	req := parseRequestFixture(t, Messages, `{"model":"demo","max_tokens":16,"messages":[{"role":"user","content":"x"}],
		"tools":[{"name":"demo","input_schema":{"type":"object"}}]}`)
	for _, frames := range [][]string{{done}, {text, usage}, {text, usage, usage, done}, {text, strings.Replace(usage, `"x"`, `"y"`, 1), done},
		{strings.Replace(tool, `"{}"`, `"{"`, 1), usage, done}, {strings.Replace(tool, `"finish_reason":"tool_calls"`, `"finish_reason":"stop"`, 1), usage, done}} {
		r := req.Reply(Chat, "demo", "req_test")
		for _, s := range frames {
			if r.Event([]byte(s), ignore) != nil {
				break
			}
		}
		if r.Done || r.Usage != nil {
			t.Error("错误或半截事件产生成功标志或计数")
		}
	}
	r := req.Reply(Chat, "demo", "req_test")
	for _, s := range []string{text, done} {
		if r.Event([]byte(s), ignore) != nil {
			t.Fatal("完整文字与终态应能交付")
		}
	}
	if !r.Done || r.Usage != nil {
		t.Error("缺少独立计量帧应保留用量待核")
	}
}

// TestResponseTerminalWrite 模拟兼容服务只在最终快照中提供正文。客户此时断开仍须保留
// 已可信的用量；失败终态可结算，矛盾状态或一般 error 不能采信附带用量。
func TestResponseTerminalWrite(t *testing.T) {
	failWrite := func(string, []byte) error { return errors.New("模拟断连") }
	const payload = `{"type":"response.completed","response":{"status":"completed","id":"item2","output":[{"type":"message","content":[{"type":"output_text","text":"x"}]}],"usage":{"input_tokens":3,"output_tokens":8}}}`
	for _, tc := range []struct {
		raw         string
		done, meter bool
	}{
		{payload, true, true},
		{strings.ReplaceAll(payload, "completed", "failed"), false, true},
		{strings.Replace(payload, "completed", "failed", 1), false, false},
		{strings.Replace(payload, "response.completed", "error", 1), false, false},
	} {
		r := NewReply(Responses, Chat, "demo", "req_test")
		if err := r.Event([]byte(tc.raw), failWrite); err == nil || r.Done != tc.done || (r.Usage != nil) != tc.meter {
			t.Errorf("终态写失败时计费错误 %t %v", r.Done, r.Usage)
		}
	}
}

// TestParallelToolReply 交错到达的工具参数必须按各自编号合并。确认首个文字增量即时发出，
// 并核对大整数在工具输入对象中没有因中间层浮点转换损失精度。
func TestParallelToolReply(t *testing.T) {
	var frames []string
	emit := func(name string, data []byte) error {
		if !json.Valid(data) || name == "" {
			t.Error("Messages 缺少事件名或合法 JSON")
		}
		frames = append(frames, string(data))
		return nil
	}
	req := parseRequestFixture(t, Messages, `{"model":"demo","max_tokens":16,"messages":[{"role":"user","content":"x"}],
		"tools":[{"name":"f","input_schema":{"type":"object"}},{"name":"g","input_schema":{"type":"object"}}]}`)
	r := req.Reply(Chat, "demo", "req_test")
	for i, raw := range []string{
		`{"id":"x","choices":[{"delta":{"content":"hello"}}]}`,
		`{"id":"x","choices":[{"delta":{"tool_calls":[{"id":"a","index":0,"function":{"name":"f","arguments":"{\"n\":"}},{"id":"b","index":1,"function":{"name":"g","arguments":"{\"s\":"}}]}}]}`,
		`{"id":"x","choices":[{"delta":{"tool_calls":[{"index":1,"function":{"arguments":"1}"}},{"index":0,"function":{"arguments":"9007199254740993}"}}]},"finish_reason":"tool_calls"}]}`,
		`{"id":"x","choices":[],"usage":{"prompt_tokens":4,"completion_tokens":3}}`, "[DONE]",
	} {
		if err := r.Event([]byte(raw), emit); err != nil {
			t.Fatal(err)
		}
		if i == 0 && !strings.Contains(strings.Join(frames, ""), "hello") {
			t.Fatal("文字没有及时刷新")
		}
	}
	out := strings.Join(frames, "\n")
	if !r.Done || !strings.Contains(out, "9007199254740993") || strings.Count(out, `"input_json_delta"`) != 2 || !strings.Contains(out, "message_stop") {
		t.Fatal("并行调用参数未完整抵达")
	}
}

// TestStopError 拒绝在错误事件或不完整的 message_stop 里伪装的成功，不能据此扣费。
func TestStopError(t *testing.T) {
	for _, stop := range []string{`{"type":"message_stop","error":{"type":"api_error"}}`, `{"type":"message_stop","incomplete":true}`} {
		r := NewReply(Messages, Chat, "demo", "req_test")
		out := func(string, []byte) error { return nil }
		for _, s := range []string{
			`{"type":"message_start","message":{"id":"a","type":"message","role":"assistant","content":[],"usage":{"input_tokens":5}}}`,
			`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":7}}`,
		} {
			if err := r.Event([]byte(s), out); err != nil {
				t.Fatal(err)
			}
		}
		if r.Event([]byte(stop), out) == nil || r.Done || r.Usage != nil {
			t.Fatalf("错误停止帧被识别为结算依据 %s", stop)
		}
	}
}
