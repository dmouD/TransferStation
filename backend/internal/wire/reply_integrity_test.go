// 使用离线快照和增量序列验证跨协议状态、累计计量与原生透传的内存边界。
package wire

import (
	"strings"
	"testing"
)

// TestResponseStatus 区分兼容服务未提供状态、显式空状态和真正的失败。
// error 只能出现在确认失败的快照上，此时保留上游计数，但不交付错误中的内容。
func TestResponseStatus(t *testing.T) {
	for _, tc := range []struct {
		name, fields  string
		deliver, bill bool
	}{
		{"省略", "", true, true},
		{"完成", `"status":"completed","error":null,`, true, true},
		{"显式空", `"status":null,`, false, false},
		{"空串", `"status":"",`, false, false},
		{"未知", `"status":"another",`, false, false},
		{"伪装完成", `"type":"error","status":"completed",`, false, false},
		{"成功却有错误", `"error":{},`, false, false},
		{"失败", `"status":"failed","error":{},`, false, true},
	} {
		snapshot := `{` + tc.fields + `"id":"r","output":[],"usage":{"input_tokens":2,"output_tokens":3}}`
		for _, stream := range []bool{false, true} {
			r := NewReply(Responses, Chat, "demo", "req_status")
			event := "response.completed"
			if tc.bill && !tc.deliver {
				event = "response.failed"
			}
			body, err := collectToolReply(r, stream, snapshot, `{"type":"`+event+`","response":`+snapshot+`}`)
			if (err == nil) != tc.deliver || (body != "") != tc.deliver || r.Done != tc.deliver || (r.Usage != nil) != tc.bill {
				t.Errorf("%s 流式=%t，错误=%v，交付=%t，终态=%t，用量=%v", tc.name, stream, err, body != "", r.Done, r.Usage)
			}
		}
	}
}

// TestResponseInterrupted 错误、取消或自相矛盾的过程帧必须中止整条流。
// 未识别但不携带冲突状态的扩展事件仍允许略过，不能把错误之后的新快照当作原请求。
func TestResponseInterrupted(t *testing.T) {
	const done = `{"type":"response.completed","response":{"id":"r","output":[],"usage":{"input_tokens":2,"output_tokens":3}}}`
	const extension = `{"type":"response.extension","response":{"id":"r","status":"queued"}}`
	ignore := func(string, []byte) error { return nil }
	for _, frame := range []string{
		`{"type":"response.error"}`, `{"type":"response.cancelled"}`, `{"type":"response.canceled"}`,
		`{"type":"response.in_progress","response":{"error":{}}}`,
		`{"type":"response.created","response":{"status":null}}`,
		`{"type":"response.extension","response":{"id":"other"}}`,
		`{"type":"response.extension","response":{"status":"failed"}}`,
		`{"type":"response.extension","response":{"status":"completed"}}`,
		`{"type":"response.extension","response":{"status":"unknown"}}`,
		`{"type":"response.output_text.delta","delta":"x","response":{"type":"error"}}`,
	} {
		r := NewReply(Responses, Messages, "demo", "req_interrupted")
		if err := r.Event([]byte(extension), ignore); err != nil {
			t.Fatal("合法扩展通知被拒绝", err)
		}
		out, err := collectToolReply(r, true, "", frame)
		if err == nil || out != "" || r.Event([]byte(done), ignore) == nil || r.Done || r.Usage != nil {
			t.Errorf("异常帧未中止，错误=%v，已发=%t，终态=%t，用量=%v，帧=%s", err, out != "", r.Done, r.Usage, frame)
		}
	}
}

// TestMessagesUsageSnapshots 允许后续完整累计快照补齐输入和缓存。
// 每次总量只与同一阶段的输出配对，不能复用为终态，也不能让矛盾被下一帧覆盖。
func TestMessagesUsageSnapshots(t *testing.T) {
	for _, tc := range []struct {
		label, first, next, last string
		want                     *Tokens
	}{
		{"补齐输入和缓存", `{"output_tokens":1,"total_tokens":9}`, `{"input_tokens":5,"output_tokens":2,"total_tokens":10}`, `{"cache_read_input_tokens":3,"output_tokens":7}`, &Tokens{8, 3, 7}},
		{"补齐真实零值", `null`, `{"output_tokens":0}`, `{"input_tokens":0,"output_tokens":0,"total_tokens":0}`, &Tokens{}},
		{"输入不可从总量推算", `null`, `{"output_tokens":1,"total_tokens":6}`, `{"output_tokens":7}`, nil},
		{"首帧总量矛盾", `{"input_tokens":5,"output_tokens":1,"total_tokens":99}`, `{"output_tokens":2}`, `{"output_tokens":7}`, nil},
		{"中间总量矛盾", `{"input_tokens":5}`, `{"output_tokens":2,"total_tokens":9}`, `{"output_tokens":7}`, nil},
		{"累计基数倒退", `{"input_tokens":5,"output_tokens":1,"total_tokens":9}`, `{"output_tokens":2,"total_tokens":7}`, `{"output_tokens":7,"total_tokens":12}`, nil},
		{"中间出现未定价计数", `{"input_tokens":5}`, `{"cache_creation_input_tokens":1}`, `{"output_tokens":7}`, nil},
		{"不可覆盖真实零值", `{"input_tokens":0}`, `{"input_tokens":5}`, `{"output_tokens":7}`, nil},
	} {
		r := NewReply(Messages, Chat, "demo", "req_usage")
		_, err := collectToolReply(r, true, "",
			`{"type":"message_start","message":{"type":"message","role":"assistant","id":"a","content":[],"usage":`+tc.first+`}}`,
			`{"type":"message_delta","delta":{},"usage":`+tc.next+`}`,
			`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":`+tc.last+`}`,
			`{"type":"message_stop"}`)
		if err != nil || !r.Done || (r.Usage == nil) != (tc.want == nil) || r.Usage != nil && *r.Usage != *tc.want {
			t.Errorf("%s 错误=%v，终态=%t，用量=%v，应为 %v", tc.label, err, r.Done, r.Usage, tc.want)
		}
	}
}

// TestRejectedToolBlock 不给错误工具预留块号或调用编号，解码失败后重复调用也只返回错误。
func TestRejectedToolBlock(t *testing.T) {
	req := parseRequestFixture(t, Messages, `{"model":"demo","max_tokens":16,"messages":[{"role":"user","content":"x"}],"tools":[{"name":"demo","input_schema":{"type":"object"}}]}`)
	for _, tool := range []string{
		`{"type":"tool_use","name":"other","id":"c","input":{}}`,
		`{"type":"tool_use","name":"demo","id":"c","input":{"x":1}}`,
		`{"type":"tool_use","name":"demo","id":"bad id","input":{}}`,
	} {
		r := req.Reply(Messages, "demo", "req_block")
		_, err := collectToolReply(r, true, "",
			`{"type":"message_start","message":{"type":"message","role":"assistant","id":"m","content":[]}}`,
			`{"type":"content_block_start","index":0,"content_block":`+tool+`}`)
		if err == nil || r.block != -1 || len(r.calls) != 0 || len(r.callIDs) != 0 {
			t.Errorf("错误块残留状态，错误=%v，块=%d，调用=%d，编号=%d", err, r.block, len(r.calls), len(r.callIDs))
		}
		if _, err := collectToolReply(r, true, "", `{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{}"}}`); err == nil {
			t.Error("已失败的响应仍接收了参数增量")
		}
	}
}

// TestNativeTextForwarding 模拟一段由许多分片组成的原生输出。原文立即写出，
// 不需要为不会重建的终态快照保留整条答案，跨协议到 Responses 仍由快照测试覆盖。
func TestNativeTextForwarding(t *testing.T) {
	text := strings.Repeat("x", 4096)
	for _, p := range []Protocol{Chat, Messages} {
		r := NewReply(p, p, "demo", "req_forward")
		emitted := 0
		out := func(_ string, data []byte) error {
			if strings.Contains(string(data), text) {
				emitted++
			}
			return nil
		}
		frame := `{"id":"r","choices":[{"index":0,"delta":{"content":"` + text + `"}}]}`
		if p == Messages {
			for _, start := range []string{
				`{"type":"message_start","message":{"type":"message","role":"assistant","id":"r","content":[]}}`,
				`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
			} {
				if err := r.Event([]byte(start), out); err != nil {
					t.Fatal(p, err)
				}
			}
			frame = `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"` + text + `"}}`
		}
		for range 32 {
			if err := r.Event([]byte(frame), out); err != nil {
				t.Fatal(p, err)
			}
		}
		if emitted != 32 || r.text.Cap() != 0 {
			t.Errorf("%s 写出 %d 片，仍保留 %d 字节文本缓冲", p, emitted, r.text.Cap())
		}
	}
}
