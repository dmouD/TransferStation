// 负向用例覆盖客户端不能越权指定的能力，以及协议转换无法保持原意时的预检拒绝。
// 所有夹具均使用虚构值，错误文本必须固定，不能带入请求正文。
package wire

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

// TestRequestRejectedOptions 为有效文本请求分别加入单个越界参数，避免错误地因为缺失
// 基本字段才被拒绝。确保用户不能伪造计量、扩大输出、多候选或变更共享上游的账户状态。
func TestRequestRejectedOptions(t *testing.T) {
	common := []string{
		`"provider":"private"`, `"upstream":"private"`, `"routing":{}`, `"route":{}`, `"router":"private"`, `"channel":"private"`,
		`"conversation":"private"`, `"previous_response_id":"private"`, `"file_id":"private"`, `"usage":{"input_tokens":0}`,
		`"service_tier":"priority"`, `"stream":null`, `"stream":"true"`, `"temperature":null`, `"top_p":"0.7"`,
		`"tools":null`, `"tool_choice":null`, `"cache_control":{"type":"ephemeral","ttl":"24h"}`,
		`"metadata":{"user_id":{"secret":"private"}}`, `"safety_identifier":null`, `"prompt_cache_key":false`,
		`"max_output_tokens":1`, `"store":true`, `"tool_choice":{"type":"web_search"}`,
	}
	for _, p := range []Protocol{Chat, Messages} {
		fields := map[string]json.RawMessage{
			"messages": json.RawMessage(`[{"role":"user","content":"private"}]`), "model": json.RawMessage(`"demo"`),
		}
		var invalid []string
		if p == Messages {
			if _, err := Parse(p, fields, 4096); err == nil {
				t.Fatal("Messages 未提供 max_tokens 仍被接受")
			}
			fields["max_tokens"] = json.RawMessage(`4096`)
			invalid = []string{
				`"max_tokens":null`, `"max_tokens":0`, `"max_tokens":-1`, `"max_tokens":4097`, `"max_tokens":"4096"`,
				`"temperature":1.2`, `"stream_options":{"include_usage":true}`, `"n":1`, `"parallel_tool_calls":true`,
				`"thinking":null`, `"thinking":{"type":"enabled","budget_tokens":1023}`, `"thinking":{"type":"enabled","budget_tokens":4096}`,
				`"thinking":{"type":"adaptive","budget_tokens":1024}`, `"thinking":{"type":"disabled","display":"omitted"}`,
				`"output_config":{"effort":"private"}`, `"output_config":{"task_budget":1}`, `"speed":"fast"`,
				`"container":"private"`, `"mcp_servers":[]`, `"system":[{"type":"document","source":{"file_id":"private"}}]`,
				`"tools":[{"type":"web_search_20250305","name":"web_search","input_schema":{"type":"object"}}]`,
				`"tools":[{"name":"run","input_schema":{"type":"object"},"defer_loading":true}]`,
				`"tools":[{"name":"run","input_schema":{"type":"object"},"allowed_callers":["code_execution_20250825"]}]`,
				`"tools":[{"name":"run","input_schema":null}]`, `"tools":[{"name":"run","input_schema":{"type":"array"}}]`,
				`"tool_choice":{"type":"tool","name":"notDeclared"}`, `"tool_choice":{"type":"auto","disable_parallel_tool_use":null}`,
				`"messages":[{"role":"user","content":[{"type":"tool_use","id":"a","name":"test","input":{}}]}]`,
				`"messages":[{"role":"user","content":[{"type":"image","source":{"type":"url","url":"private"}}]}]`,
				`"messages":[{"role":"assistant","content":[{"type":"text","text":"check","citations":[{"document_index":1}]}]}]`,
				`"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"alien","content":"private"}]}]`,
				`"messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"private"}]}]`,
				`"messages":[{"role":"assistant","content":[{"type":"server_tool_use","id":"a","name":"search","input":{}}]}]`,
			}
		} else {
			invalid = []string{
				`"max_tokens":0`, `"max_completion_tokens":null`, `"max_completion_tokens":1.5`,
				`"max_tokens":10,"max_completion_tokens":20`, `"max_completion_tokens":4097`,
				`"n":2`, `"n":null`, `"n":"1"`, `"n":1.0`, `"n":0`,
				`"stream_options":{"include_usage":false}`, `"stream":true,"stream_options":{"include_usage":"true"}`,
				`"stream":true,"stream_options":{"provider":"private"}`, `"parallel_tool_calls":null`,
				`"modalities":["text","audio"]`, `"audio":{}`, `"web_search_options":{}`,
				`"tool_choice":"required"`, `"tool_choice":{"type":"function","function":{"name":"notDeclared"}}`,
				`"tools":[{"type":"function","function":{"name":"a","strict":null}}]`,
				`"tools":[{"type":"function","function":{"name":"a"}},{"type":"function","function":{"name":"a"}}]`,
				`"tools":[{"type":"function","function":{"name":"a","parameters":null}}]`,
				`"tools":[{"type":"function","function":{"name":"a","type":"web_search"}}]`,
				`"messages":[{"role":"assistant","content":null}]`, `"messages":[{"role":"user","content":null}]`,
				`"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"private"}}]}]`,
				`"messages":[{"role":"tool","tool_call_id":"alien","content":"private"}]`,
			}
		}
		for _, snippet := range append(invalid, common...) {
			b := requestFixture(t, "{"+snippet+"}")
			for key, raw := range fields {
				if _, present := b[key]; !present {
					b[key] = raw
				}
			}
			if _, err := Parse(p, b, 4096); err != errInvalid {
				t.Errorf("%s 应安全拒绝 %s，实际错误 %v", p, snippet, err)
			}
		}
	}
}

// TestRequestToolRejections 两个调用必须各有唯一的完整结果。转发截断 JSON、重复
// 编号或漏掉任一结果都会使下一轮模型误判本地工具已经执行的内容。
func TestRequestToolRejections(t *testing.T) {
	const valid = `{"model":"x","messages":[{"role":"user","content":"run"},{"role":"assistant","content":null,"tool_calls":[
		{"id":"a","type":"function","function":{"name":"one","arguments":"{}"}},
		{"id":"b","type":"function","function":{"name":"two","arguments":"{}"}}]},
		{"role":"tool","tool_call_id":"b","content":"ok"},
		{"role":"tool","tool_call_id":"a","content":"ok"}]}`
	r := parseRequestFixture(t, Chat, valid)
	data, err := r.Encode(Messages, "y", "", "")
	if err != nil || bytes.Count(data, []byte(`"type":"tool_use"`)) != 2 || bytes.Count(data, []byte(`"type":"tool_result"`)) != 2 {
		t.Fatalf("纯工具调用回填缺失，错误 %v，结果 %s", err, data)
	}
	for _, pair := range [][2]string{
		{`"id":"b"`, `"id":"a"`},
		{`"tool_call_id":"a"`, `"tool_call_id":"b"`},
		{`"tool_call_id":"b"`, `"tool_call_id":"unknown"`},
		{`"arguments":"{}"`, `"arguments":"{"`},
		{`"arguments":"{}"`, `"arguments":"[]"`},
		{`"arguments":"{}"`, `"arguments":"{\"n\":1,\"n\":2}"`},
		{`"arguments":"{}"`, `"arguments":"\u00a0{}"`},
		{`"arguments":"{}"`, `"arguments":{}`},
		{`"name":"one"`, `"name":"bad name"`},
		{`"role":"tool","tool_call_id":"b"`, `"role":"user"`},
	} {
		payload := strings.Replace(valid, pair[0], pair[1], 1)
		if _, err := Parse(Chat, requestFixture(t, payload), 4096); err != errInvalid {
			t.Errorf("错误接受工具参数替换 %s -> %s，错误 %v", pair[0], pair[1], err)
		}
	}
}

// TestRequestNativeOnly 保留获准的原生能力，不让跨协议线路接收远端状态、
// 非等价推理配置或需特殊处理的历史。网关另行核对前序响应归属。
func TestRequestNativeOnly(t *testing.T) {
	for _, test := range []struct {
		p    Protocol
		body string
	}{
		{Responses, `{"model":"alias","previous_response_id":"private"}`},
		{Responses, `{"model":"alias"}`},
		{Responses, `{"model":"alias","input":"ok","tools":[{"type":"custom","name":"edit"}]}`},
		{Responses, `{"model":"alias","input":[{"type":"reasoning","encrypted_content":"private"}],"include":["reasoning.encrypted_content"]}`},
		{Responses, `{"model":"alias","input":[{"role":"assistant","content":"ok","phase":"commentary"}]}`},
		{Responses, `{"model":"alias","input":[{"type":"compaction","encrypted_content":"opaque"}]}`},
		{Responses, `{"model":"alias","input":[{"type":"function_call_output","call_id":"private","output":"x"}]}`},
		{Responses, `{"model":"alias","input":"ok","reasoning":{"summary":"detailed"}}`},
		{Messages, `{"model":"alias","max_tokens":16,"messages":[{"role":"user","content":"ok"}],"thinking":{"type":"adaptive"}}`},
		{Messages, `{"model":"alias","max_tokens":16,"messages":[{"role":"user","content":"ok"}],"output_config":{"effort":"high","format":{"type":"json_schema","schema":{"type":"object"}}}}`},
		{Messages, `{"model":"alias","max_tokens":16,"messages":[{"role":"user","content":"ok"},{"role":"assistant","content":"prefill"}]}`},
		{Chat, `{"model":"alias","messages":[{"role":"user","content":"ok"}],"frequency_penalty":0.1}`},
		{Chat, `{"model":"alias","messages":[{"role":"user","content":"ok"}],"seed":9007199254740993}`},
	} {
		r := parseRequestFixture(t, test.p, test.body)
		if !r.Compatible(test.p) {
			t.Errorf("原生请求被误拒绝 %s", test.body)
		}
		for _, target := range []Protocol{Chat, Messages, Responses} {
			if target == test.p {
				continue
			}
			data, err := r.Encode(target, "vendor", "", "")
			if r.Compatible(target) || data != nil || err != errUnsupported && err != errInvalid {
				t.Errorf("错误允许 %s 转 %s，原请求 %s，结果 %s，错误 %v", test.p, target, test.body, data, err)
			}
		}
	}
}

// TestMessagesHistoryOrder 保留对话中系统说明的位置，连续同角色消息按块合并。
// 仅系统指令、末尾助手续写没有等价的跨协议表示，必须在选路时跳过 Messages。
func TestMessagesHistoryOrder(t *testing.T) {
	const turns = `[{"role":"developer","content":"first"},
		{"role":"user","content":"a"},{"role":"user","content":"b"},
		{"role":"assistant","content":"c"},{"role":"assistant","content":"d"},
		{"role":"system","content":"rule"},{"role":"user","content":"e"},
		{"role":"developer","content":"later"},{"role":"user","content":"f"}]`
	const want = `{"model":"target","stream":false,"max_tokens":4096,"system":[{"type":"text","text":"first"}],
		"messages":[{"role":"user","content":[{"type":"text","text":"a"},{"type":"text","text":"b"}]},
		{"role":"assistant","content":[{"type":"text","text":"c"},{"type":"text","text":"d"}]},
		{"role":"system","content":[{"type":"text","text":"rule"}]},{"role":"user","content":[{"type":"text","text":"e"}]},
		{"role":"system","content":[{"type":"text","text":"later"}]},{"role":"user","content":[{"type":"text","text":"f"}]}]}`
	for p, prefix := range map[Protocol]string{Chat: `{"model":"x","messages":`, Responses: `{"model":"x","input":`} {
		r := parseRequestFixture(t, p, prefix+turns+"}")
		data, err := r.Encode(Messages, "target", "", "")
		if err != nil || !r.Compatible(Messages) {
			t.Fatalf("%s 对话中的系统说明或相邻同角色被拒绝，错误 %v", p, err)
		}
		checkRequestJSON(t, data, want)
		for _, history := range []string{`[{"role":"system","content":"only"}]`, `[{"role":"user","content":"x"},{"role":"assistant","content":"partial"}]`} {
			r := parseRequestFixture(t, p, prefix+history+"}")
			if _, err := r.Encode(Messages, "target", "", ""); err == nil || r.Compatible(Messages) || !r.Compatible(p) {
				t.Errorf("%s 不等价的历史未在选路时排除 Messages，历史 %s", p, history)
			}
		}
	}
}

// TestRequestGenerationOptions 验证 OpenAI 两协议的结构化输出和推理参数，兼顾 Claude
// 关闭思考、停止序列和工具并行选项。没有语义等价物时必须拒绝候选，而非丢掉字段。
func TestRequestGenerationOptions(t *testing.T) {
	for _, test := range []struct {
		from, to, exclude Protocol
		body, want        string
	}{
		{Responses, Chat, Messages,
			`{"model":"x","instructions":"system","input":"ok","store":false,"background":false,"truncation":"disabled","include":[],
			  "reasoning":{"effort":"medium"},"text":{"verbosity":"low","format":{"type":"json_schema","name":"demo","strict":true,"schema":{"type":"object"}}}}`,
			`{"model":"target","stream":false,"max_completion_tokens":4096,"messages":[{"role":"system","content":"system"},{"role":"user","content":"ok"}],
			  "reasoning_effort":"medium","verbosity":"low","response_format":{"type":"json_schema","json_schema":{"name":"demo","strict":true,"schema":{"type":"object"}}}}`},
		{Chat, Responses, Messages,
			`{"model":"x","messages":[{"role":"developer","content":"rule"},{"role":"user","content":"ok"}],
			  "reasoning_effort":"high","verbosity":"medium","response_format":{"type":"json_schema","json_schema":{"name":"demo","schema":{"type":"object"}}}}`,
			`{"model":"target","stream":false,"store":false,"max_output_tokens":4096,"input":[{"role":"developer","content":"rule"},{"role":"user","content":"ok"}],
			  "reasoning":{"effort":"high"},"text":{"verbosity":"medium","format":{"type":"json_schema","name":"demo","schema":{"type":"object"}}}}`},
		{Messages, Chat, Responses,
			`{"model":"x","max_tokens":13,"temperature":0.25,"service_tier":"standard_only","thinking":{"type":"disabled"},
			  "tools":[{"name":"run","input_schema":{"type":"object"}}],"tool_choice":{"type":"any","disable_parallel_tool_use":false},
			  "stop_sequences":["done"],"messages":[{"role":"user","content":"ok"}]}`,
			`{"model":"target","stream":false,"max_completion_tokens":13,"temperature":0.25,"service_tier":"default","reasoning_effort":"none",
			  "tools":[{"type":"function","function":{"name":"run","parameters":{"type":"object"}}}],"tool_choice":"required","parallel_tool_calls":true,
			  "stop":["done"],"messages":[{"role":"user","content":"ok"}]}`},
		{Chat, Messages, Responses,
			`{"model":"x","top_p":0.2,"reasoning_effort":"none","stop":"done","tools":[{"type":"function","function":{"name":"run"}}],
			  "tool_choice":"required","messages":[{"role":"user","content":"ok"}]}`,
			`{"model":"target","stream":false,"max_tokens":4096,"top_p":0.2,"thinking":{"type":"disabled"},"stop_sequences":["done"],
			  "tools":[{"name":"run","input_schema":{"type":"object","properties":{},"additionalProperties":false}}],"tool_choice":{"type":"any"},
			  "messages":[{"role":"user","content":[{"type":"text","text":"ok"}]}]}`},
	} {
		r := parseRequestFixture(t, test.from, test.body)
		data, err := r.Encode(test.to, "target", "", "")
		if err != nil || !r.Compatible(test.to) || r.Compatible(test.exclude) {
			t.Errorf("%s 到 %s 生成参数映射异常，错误 %v，排除 %s 结果 %t", test.from, test.to, err, test.exclude, r.Compatible(test.exclude))
			continue
		}
		checkRequestJSON(t, data, test.want)
	}
}
