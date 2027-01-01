// 模拟三种上游的本地函数回包，验证历史、选择约束和截断不会产生错误的可执行调用。
// 所有用量均为虚构计数，区分协议矛盾需复核和达到上限后可正常计量两条路径。
package wire

import (
	"fmt"
	"strings"
	"testing"
)

// collectToolReply 用同一组断言检查 JSON 和 SSE。即使解析失败，也保留失败前已发的帧供核对。
func collectToolReply(r *Reply, stream bool, jsonBody string, frames ...string) (string, error) {
	if !stream {
		data, err := r.JSON([]byte(jsonBody))
		return string(data), err
	}
	var output strings.Builder
	emit := func(_ string, data []byte) error {
		output.Write(data)
		output.WriteByte('\n')
		return nil
	}
	for _, frame := range frames {
		if err := r.Event([]byte(frame), emit); err != nil {
			return output.String(), err
		}
	}
	return output.String(), nil
}

// TestNativeToolEvents 明确声明的原生工具仍逐帧即时返回，附加字段和大整数原样保留。
// 禁止工具时，不能先交付已知越界的首帧，等到 message_stop 才补错误。
func TestNativeToolEvents(t *testing.T) {
	const raw = `{"model":"demo","max_tokens":16,"messages":[{"role":"user","content":"x"}],"tools":[{"name":"lookup","input_schema":{"type":"object"}}]}`
	const start = `{"message":{"type":"message","role":"assistant","id":"m","content":[],"usage":{"input_tokens":4}},"type":"message_start"}`
	const tool = `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"c1","name":"lookup","input":{},"extension":9007199254740993}}`
	req := parseRequestFixture(t, Messages, raw)
	r := req.Reply(Messages, "demo", "req_1")
	for _, frame := range []string{
		start, tool,
		`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{}"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":3}}`,
		`{"type":"message_stop"}`,
	} {
		out, err := collectToolReply(r, true, "", frame)
		if err != nil || out != frame+"\n" {
			t.Fatalf("原生 SSE 未实时保留原事件 %s %s %v", frame, out, err)
		}
	}
	if !r.Done || r.Usage == nil || *r.Usage != (Tokens{Input: 4, Output: 3}) {
		t.Fatalf("原生终态或计量丢失 %v", r.Usage)
	}
	disabled := parseRequestFixture(t, Messages, strings.TrimSuffix(raw, "}")+`,"tool_choice":{"type":"none"}}`)
	r = disabled.Reply(Messages, "demo", "req_2")
	out, err := collectToolReply(r, true, "", start, tool)
	if err == nil || out != start+"\n" || r.Done || r.Usage != nil {
		t.Fatalf("被禁用的原生工具已发出 %s %v", out, r.Usage)
	}
}

// TestReplyToolPermissions 旧分组只在历史中存在，新分组与普通函数同名。本轮允许集须独立
// 于历史、命名空间冲突检测表和另一条线路的回复，错误回包不能发出工具或结算依据。
func TestReplyToolPermissions(t *testing.T) {
	const raw = `{"model":"demo","tools":[{"type":"function","name":"lookup"},
		{"type":"namespace","name":"desk","tools":[{"type":"function","name":"lookup"}]}],
		"input":[{"role":"user","content":"x"},
		{"type":"function_call","name":"lookup","namespace":"old","arguments":"{}","call_id":"old1"},
		{"type":"function_call_output","call_id":"old1","output":"ok"}]`
	const selected = `,"tool_choice":{"type":"function","name":"lookup","namespace":"desk"}`
	const call = `{"type":"function","index":0,"id":"c1","function":{"name":"%s","arguments":"{}"}}`
	const second = `,{"type":"function","index":1,"id":"c2","function":{"name":"lookup","arguments":"{}"}}`
	const usage = `{"id":"x","choices":[],"usage":{"prompt_tokens":4,"completion_tokens":3}}`
	for _, tc := range []struct {
		label, options, calls string
		ok                    bool
	}{
		{"指定分组", selected, fmt.Sprintf(call, "ns4_desk_lookup"), true},
		{"指定分组却被替为同名普通函数", selected, fmt.Sprintf(call, "lookup"), false},
		{"历史别名已移除", "", fmt.Sprintf(call, "ns3_old_lookup"), false},
		{"工具已禁用", `,"tool_choice":"none"`, fmt.Sprintf(call, "lookup"), false},
		{"未知名称", "", fmt.Sprintf(call, "missing"), false},
		{"历史调用编号重复", "", strings.Replace(fmt.Sprintf(call, "lookup"), "c1", "old1", 1), false},
		{"并行调用编号重复", "", fmt.Sprintf(call, "lookup") + strings.Replace(second, "c2", "c1", 1), false},
		{"禁止并行", `,"parallel_tool_calls":false`, fmt.Sprintf(call, "ns4_desk_lookup") + second, false},
	} {
		req := parseRequestFixture(t, Responses, raw+tc.options+"}")
		if !req.Compatible(Chat) {
			t.Fatalf("%s 测试请求本应能转换", tc.label)
		}
		body := `{"id":"x","choices":[{"message":{"role":"assistant","tool_calls":[` + tc.calls + `]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":4,"completion_tokens":3}}`
		chunk := `{"id":"x","choices":[{"delta":{"tool_calls":[` + tc.calls + `]},"finish_reason":"tool_calls"}]}`
		for _, stream := range []bool{false, true} {
			r := req.Reply(Chat, "demo", "req_1")
			output, err := collectToolReply(r, stream, body, chunk, usage, "[DONE]")
			if tc.ok {
				if err != nil || !r.Done || r.Usage == nil || !strings.Contains(output, `"namespace":"desk"`) || strings.Contains(output, "ns4_desk") {
					t.Errorf("%s stream=%t 未准确还原工具 %s %v", tc.label, stream, output, err)
				}
			} else if err == nil || r.Done || r.Usage != nil || output != "" {
				t.Errorf("%s stream=%t 产生了工具或计数，输出 %s，用量 %v", tc.label, stream, output, r.Usage)
			}
		}
	}
}

// TestTruncatedToolReply Chat 参数截断、Messages 空输入占位和 Responses 未完成函数均不是
// 可执行调用。达到上限仍保留上游实际输入 4、输出 3；缺计数时继续等待人工核对。
func TestTruncatedToolReply(t *testing.T) {
	const codex = `{"model":"demo","input":"x","tools":[{"type":"function","name":"lookup"}]}`
	const claude = `{"model":"demo","max_tokens":16,"messages":[{"role":"user","content":"x"}],"tools":[{"name":"lookup","input_schema":{"type":"object"}}]}`
	const chat = `{"id":"x","choices":[{"message":{"role":"assistant","content":"hello","tool_calls":[{"type":"function","id":"c1","index":0,"function":{"name":"lookup","arguments":"{"}}]},"finish_reason":"length"}],"usage":{"prompt_tokens":4,"completion_tokens":3}}`
	const messages = `{"id":"x","type":"message","role":"assistant","content":[{"type":"tool_use","id":"c1","name":"lookup","input":{}}],"stop_reason":"max_tokens","usage":{"input_tokens":4,"output_tokens":3}}`
	const response = `{"id":"x","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output":[{"type":"function_call","name":"lookup","call_id":"c1","arguments":"{","status":"incomplete"}],"usage":{"input_tokens":4,"output_tokens":3}}`
	for _, tc := range []struct {
		up, client            Protocol
		request, body, reason string
		frames                []string
	}{
		{Chat, Responses, codex, chat, "max_output_tokens", []string{
			strings.Replace(chat, `"message":`, `"delta":`, 1),
			`{"id":"x","choices":[],"usage":{"prompt_tokens":4,"completion_tokens":3}}`, "[DONE]",
		}},
		{Messages, Responses, codex, messages, "max_output_tokens", []string{
			`{"type":"message_start","message":{"id":"x","type":"message","role":"assistant","content":[],"usage":{"input_tokens":4}}}`,
			`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"c1","name":"lookup","input":{}}}`,
			`{"type":"content_block_stop","index":0}`,
			`{"type":"message_delta","delta":{"stop_reason":"max_tokens"},"usage":{"output_tokens":3}}`,
			`{"type":"message_stop"}`,
		}},
		{Responses, Messages, claude, response, "max_tokens", []string{
			`{"type":"response.incomplete","response":` + response + `}`,
		}},
	} {
		req := parseRequestFixture(t, tc.client, tc.request)
		for _, stream := range []bool{false, true} {
			r := req.Reply(tc.up, "demo", "req_1")
			out, err := collectToolReply(r, stream, tc.body, tc.frames...)
			if err != nil || !r.Done || !r.Limited || r.Usage == nil || *r.Usage != (Tokens{Input: 4, Output: 3}) ||
				!strings.Contains(out, tc.reason) || tc.up == Chat && !strings.Contains(out, "hello") {
				t.Errorf("%s stream=%t 截断状态或计数错误 %s %v %v", tc.up, stream, out, r.Usage, err)
			}
			for _, forbidden := range []string{"lookup", "function_call", "tool_use", "input_json_delta", "tool_calls"} {
				if strings.Contains(out, forbidden) {
					t.Errorf("%s stream=%t 截断后仍输出工具 %s", tc.up, stream, out)
				}
			}
		}
	}
	req := parseRequestFixture(t, Responses, codex)
	r := req.Reply(Chat, "demo", "req_2")
	raw := strings.Replace(strings.Replace(chat, "length", "content_filter", 1), `,"completion_tokens":3`, "", 1)
	out, err := r.JSON([]byte(raw))
	if err != nil || !r.Done || !r.Limited || r.Usage != nil || !strings.Contains(string(out), "content_filter") || strings.Contains(string(out), "lookup") {
		t.Errorf("拒答无计数时错误交付或计量 %s %v %v", out, r.Usage, err)
	}
	// 保持 Responses 的终态检查。外层明确触顶也不能为快照中仍在生成的工具背书。
	pending := strings.Replace(response, `"arguments":"{","status":"incomplete"`, `"arguments":"{","status":"in_progress"`, 1)
	for _, stream := range []bool{false, true} {
		r := parseRequestFixture(t, Messages, claude).Reply(Responses, "demo", "req_3")
		got, err := collectToolReply(r, stream, pending, `{"type":"response.incomplete","response":`+pending+`}`)
		if err == nil || r.Done || r.Limited || r.Usage != nil || got != "" {
			t.Errorf("stream=%t 采信了仍在生成的工具，输出=%s 计量=%v 错误=%v", stream, got, r.Usage, err)
		}
	}
}

// TestNativeLimitedToolMeter 原生流先交付参数分片，结束原因可能晚于工具块结束。
// 截断时保留原生标记和残片，不补成可执行调用。只有最后的用量和终止帧都到齐才可结算。
func TestNativeLimitedToolMeter(t *testing.T) {
	const chatReq = `{"model":"demo","messages":[{"role":"user","content":"x"}],"tools":[{"type":"function","function":{"name":"lookup"}}]}`
	const msgReq = `{"model":"demo","max_tokens":16,"messages":[{"role":"user","content":"x"}],"tools":[{"name":"lookup","input_schema":{"type":"object"}}]}`
	const chat = `{"id":"x","choices":[{"message":{"role":"assistant","tool_calls":[{"index":0,"type":"function","id":"c1","function":{"name":"lookup","arguments":"{"}}]},"finish_reason":"length"}],"usage":{"prompt_tokens":4,"completion_tokens":3}}`
	const msg = `{"id":"x","type":"message","role":"assistant","content":[{"type":"tool_use","id":"c1","name":"lookup","input":{}}],"stop_reason":"max_tokens","usage":{"input_tokens":4,"output_tokens":3}}`
	chatStream := []string{
		`{"id":"x","choices":[{"delta":{"tool_calls":[{"index":0,"type":"function","id":"c1","function":{"name":"lookup","arguments":"{"}}]}}]}`,
		`{"id":"x","choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"n\":"}}]},"finish_reason":"length"}]}`,
		`{"id":"x","choices":[],"usage":{"prompt_tokens":4,"completion_tokens":3}}`,
		"[DONE]",
	}
	msgStream := []string{
		`{"message":{"id":"x","type":"message","role":"assistant","content":[],"usage":{"input_tokens":4}},"type":"message_start"}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"c1","name":"lookup","input":{}}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"message_delta","delta":{"stop_reason":"max_tokens"},"usage":{"output_tokens":3}}`,
		`{"type":"message_stop"}`,
	}
	for _, tc := range []struct {
		p                      Protocol
		req, raw               string
		frames                 []string
		stop, filtered, output string
	}{
		{Chat, chatReq, chat, chatStream, "length", "content_filter", "completion_tokens"},
		{Messages, msgReq, msg, msgStream, "max_tokens", "refusal", "output_tokens"},
	} {
		req := parseRequestFixture(t, tc.p, tc.req)
		for _, stream := range []bool{false, true} {
			input := tc.raw
			if stream {
				input = strings.Join(tc.frames, "\n")
			}
			for _, scenario := range []struct {
				name, data string
				meter      bool
			}{
				{"达到上限", input, true},
				{"内容拒答", strings.Replace(input, tc.stop, tc.filtered, 1), true},
				{"缺输出量", strings.Replace(input, tc.output, "omitted", 1), false},
				{"总量矛盾", strings.Replace(input, tc.output+`":3`, tc.output+`":3,"total_tokens":8`, 1), false},
			} {
				r := req.Reply(tc.p, "demo", "req_1")
				got, err := collectToolReply(r, stream, scenario.data, strings.Split(scenario.data, "\n")...)
				if err != nil || !r.Done || !r.Limited || len(r.calls) != 0 || strings.TrimSuffix(got, "\n") != scenario.data ||
					(r.Usage != nil) != scenario.meter || r.Usage != nil && *r.Usage != (Tokens{Input: 4, Output: 3}) {
					t.Errorf("%s stream=%t %s 终态=%t 截断=%t 工具数=%d 计量=%v 错误=%v 输出=%s", tc.p, stream, scenario.name, r.Done, r.Limited, len(r.calls), r.Usage, err, got)
				}
			}
			// 截断允许参数残缺，不能放宽身份、权限，或把残缺参数报作工具完成。
			bad := map[string]string{
				"缺编号": strings.Replace(input, `"id":"c1"`, `"id":""`, 1),
				"缺名称": strings.Replace(input, "lookup", "", 1),
				"未授权": strings.Replace(input, "lookup", "unknown", 1),
			}
			if tc.p == Chat {
				bad["参数未完成"] = strings.Replace(input, tc.stop, "tool_calls", 1)
			} else if stream {
				bad["参数未完成"] = strings.Replace(input, tc.stop, "tool_use", 1)
			} else {
				bad["参数非对象"] = strings.Replace(input, `"input":{}`, `"input":[]`, 1)
			}
			for name, data := range bad {
				r := req.Reply(tc.p, "demo", "req_2")
				if _, err := collectToolReply(r, stream, data, strings.Split(data, "\n")...); err == nil || r.Done || r.Limited || r.Usage != nil {
					t.Errorf("%s stream=%t %s 被错误采信，终态=%t 截断=%t 计量=%v 错误=%v", tc.p, stream, name, r.Done, r.Limited, r.Usage, err)
				}
			}
		}
		// 仅有停止原因和计量帧时仍可能断流，不得提前认账。
		r := req.Reply(tc.p, "demo", "req_3")
		if _, err := collectToolReply(r, true, "", tc.frames[:len(tc.frames)-1]...); err != nil || r.Done || r.Limited || r.Usage != nil {
			t.Errorf("%s 缺少终止帧时状态有误，终态=%t 截断=%t 计量=%v 错误=%v", tc.p, r.Done, r.Limited, r.Usage, err)
		}
	}
	// 相同的工具残片换成另一种入口时，合成的流只保留截断原因和可信用量。
	for _, tc := range []struct {
		up, client Protocol
		req, stop  string
		frames     []string
	}{
		{Chat, Messages, msgReq, `"stop_reason":"max_tokens"`, chatStream},
		{Messages, Chat, chatReq, `"finish_reason":"length"`, msgStream},
	} {
		r := parseRequestFixture(t, tc.client, tc.req).Reply(tc.up, "demo", "req_4")
		got, err := collectToolReply(r, true, "", tc.frames...)
		if err != nil || !r.Done || !r.Limited || r.Usage == nil || *r.Usage != (Tokens{Input: 4, Output: 3}) ||
			!strings.Contains(got, tc.stop) || strings.Contains(got, "lookup") || strings.Contains(got, "tool_") {
			t.Errorf("%s 转 %s 未正确隔离残片，输出=%s 计量=%v 错误=%v", tc.up, tc.client, got, r.Usage, err)
		}
	}
}

// TestReplyFunctionSnapshot 状态或名称矛盾的工具快照不可执行。即使上游提供用量，
// 也不能把矛盾响应当作完整可结算的终态。
func TestReplyFunctionSnapshot(t *testing.T) {
	const raw = `{"model":"demo","messages":[{"role":"user","content":"x"}],
		"tools":[{"type":"function","function":{"name":"lookup"}}]}`
	const item = `{"id":"fc1","type":"function_call","call_id":"c1","name":"lookup","arguments":"{}"`
	req := parseRequestFixture(t, Chat, raw)
	for _, tc := range []struct {
		label, extras string
		ok            bool
	}{
		{"完成", `,"status":"completed"`, true},
		{"省略可选状态", "", true},
		{"分组错配", `,"namespace":"desk"`, false},
		{"工具未完成", `,"status":"incomplete"`, false},
		{"工具尚在生成", `,"status":"in_progress"`, false},
		{"未知状态", `,"status":"failed"`, false},
		{"空状态", `,"status":null`, false},
	} {
		body := `{"id":"x","status":"completed","output":[` + item + tc.extras + `}],"usage":{"input_tokens":4,"output_tokens":3}}`
		for _, stream := range []bool{false, true} {
			r := req.Reply(Responses, "demo", "req_1")
			output, err := collectToolReply(r, stream, body, `{"type":"response.completed","response":`+body+`}`)
			if tc.ok {
				if err != nil || !r.Done || r.Usage == nil || !strings.Contains(output, `"tool_calls"`) {
					t.Errorf("%s stream=%t 工具未交付 %s %v", tc.label, stream, output, err)
				}
			} else if err == nil || r.Done || r.Usage != nil || output != "" {
				t.Errorf("%s stream=%t 异常快照已被采信 %s %v", tc.label, stream, output, r.Usage)
			}
		}
	}
	// 上游只在末帧提供用量时，同样不能将仍在生成或明确截断的工具发给客户端。
	const added = `{"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","id":"fc1","call_id":"c1","name":"lookup","arguments":"","status":"in_progress"}}`
	const done = `{"type":"response.output_item.done","output_index":0,"item":` + item + `,"status":"completed"}}`
	const end = `{"type":"response.completed","response":{"id":"x","usage":{"input_tokens":4,"output_tokens":3}}}`
	for _, bad := range []string{
		strings.Replace(done, "completed", "incomplete", 1),
		strings.Replace(done, "fc1", "fc2", 1),
		`{"type":"response.function_call_arguments.delta","output_index":0,"item_id":"other","delta":"{}"}`,
		`{"type":"response.function_call_arguments.done","output_index":0,"name":"other","arguments":"{}"}`,
		`{"type":"response.function_call_arguments.delta","output_index":0,"item_id":"fc1","delta":"{}"}`,
	} {
		r := req.Reply(Responses, "demo", "req_1")
		out, err := collectToolReply(r, true, "", added, bad, end)
		if err == nil || r.Done || r.Usage != nil || out != "" {
			t.Fatalf("矛盾或缺少完成状态的分片被交付 %s %s", bad, out)
		}
	}
}
