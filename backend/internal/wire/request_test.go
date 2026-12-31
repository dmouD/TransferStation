// 请求转换单测仅使用本地虚构协议数据。不连接供应商，覆盖预扣前的权限、上限、
// 工具回填、数字精度和同一请求多次选路之间的隔离。
package wire

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
)

// requestFixture 模拟网关完成限长解压后的输入。测试夹具不能通过 float64 构造大整数。
func requestFixture(t *testing.T, payload string) map[string]json.RawMessage {
	t.Helper()
	var body map[string]json.RawMessage
	if err := json.Unmarshal([]byte(payload), &body); err != nil {
		t.Fatalf("测试请求不是 JSON 对象：%v，内容 %s", err, payload)
	}
	return body
}

// parseRequestFixture 为测试模型给出 4096 Token 的输出上限。
func parseRequestFixture(t *testing.T, p Protocol, payload string) *Request {
	t.Helper()
	r, err := Parse(p, requestFixture(t, payload), 4096)
	if err != nil {
		t.Fatalf("%s 拒绝有效请求：%v，内容 %s", p, err, payload)
	}
	return r
}

// checkRequestJSON 按 JSON 结构核对内容。数字按原始十进制比较，数组保持严格顺序。
func checkRequestJSON(t *testing.T, data []byte, expected string) {
	t.Helper()
	decode := func(raw []byte) any {
		var value any
		d := json.NewDecoder(bytes.NewReader(raw))
		d.UseNumber()
		if err := d.Decode(&value); err != nil {
			t.Fatalf("请求 JSON 无效：%v，内容 %s", err, raw)
		}
		return value
	}
	if !reflect.DeepEqual(decode(data), decode([]byte(expected))) {
		t.Errorf("转换内容不一致\n实际 %s\n期望 %s", data, expected)
	}
}

// TestRequestMatrix 用相同的历史检查八条编码路径。两个并行工具逆序回填，末尾
// 还有新用户指令；参数和 schema 中的整数均超过 JavaScript 精确表示范围。
func TestRequestMatrix(t *testing.T) {
	examples := map[Protocol]string{
		Chat: `{
			"model":"client","stream":true,"max_completion_tokens":777,"stream_options":{"include_usage":true},
			"messages":[
				{"role":"system","content":"约束"},
				{"role":"user","content":"查询"},
				{"role":"assistant","content":"读取","tool_calls":[
					{"type":"function","id":"a","function":{"name":"read","arguments":"{\"line\":9007199254740993}"}},
					{"type":"function","id":"b","function":{"name":"read","arguments":"{\"line\":2}"}}]},
				{"role":"tool","tool_call_id":"b","content":"乙"},
				{"role":"tool","tool_call_id":"a","content":"甲"},
				{"role":"user","content":"合并"}
			],
			"tools":[{"type":"function","function":{"name":"read","description":"读行","strict":false,"parameters":{"type":"object","properties":{"line":{"type":"integer","maximum":9007199254740993}}}}}],
			"tool_choice":{"type":"function","function":{"name":"read"}},"parallel_tool_calls":false
		}`,
		Responses: `{
			"model":"client","stream":true,"max_output_tokens":777,"store":false,
			"input":[
				{"role":"system","content":"约束"},
				{"role":"user","content":"查询"},
				{"role":"assistant","content":"读取"},
				{"type":"function_call","call_id":"a","name":"read","arguments":"{\"line\":9007199254740993}"},
				{"type":"function_call","call_id":"b","name":"read","arguments":"{\"line\":2}"},
				{"type":"function_call_output","call_id":"b","output":"乙"},
				{"type":"function_call_output","call_id":"a","output":"甲"},
				{"role":"user","content":"合并"}
			],
			"tools":[{"type":"function","name":"read","description":"读行","strict":false,"parameters":{"type":"object","properties":{"line":{"type":"integer","maximum":9007199254740993}}}}],
			"tool_choice":{"type":"function","name":"read"},"parallel_tool_calls":false
		}`,
		Messages: `{
			"model":"client","stream":true,"max_tokens":777,
			"system":[{"type":"text","text":"约束"}],
			"messages":[
				{"role":"user","content":[{"type":"text","text":"查询"}]},
				{"role":"assistant","content":[{"type":"text","text":"读取"},
					{"type":"tool_use","id":"a","name":"read","input":{"line":9007199254740993}},
					{"type":"tool_use","id":"b","name":"read","input":{"line":2}}]},
				{"role":"user","content":[
					{"type":"tool_result","tool_use_id":"b","content":"乙"},
					{"type":"tool_result","tool_use_id":"a","content":"甲"},
					{"type":"text","text":"合并"}]}
			],
			"tools":[{"name":"read","description":"读行","strict":false,"input_schema":{"type":"object","properties":{"line":{"type":"integer","maximum":9007199254740993}}}}],
			"tool_choice":{"type":"tool","name":"read","disable_parallel_tool_use":true}
		}`,
	}
	for source, payload := range examples {
		r := parseRequestFixture(t, source, payload)
		if r.MaxOutput != 777 || !r.Stream {
			t.Errorf("%s 预扣上限或流式标记错误，得到 %d、%v", source, r.MaxOutput, r.Stream)
		}
		for target, expected := range examples {
			t.Run(string(source)+"_to_"+string(target), func(t *testing.T) {
				if !source.Supports(target) || !r.Compatible(target) {
					t.Fatal("完整的本地工具历史被标为不兼容")
				}
				if target == Responses && source == Responses {
					return // 原生 Responses 由网关执行其特有的授权与历史检查。
				}
				data, err := r.Encode(target, "vendor/mapped", "", "")
				if err != nil {
					t.Fatalf("通过预检后编码失败：%v", err)
				}
				checkRequestJSON(t, data, strings.Replace(expected, `"client"`, `"vendor/mapped"`, 1))
			})
		}
	}
}

// TestRequestLimits 确认单候选、旧版上限参数、默认上限和服务端设置的流式计量选项。
// 受信任的缓存摘要和安全标识只发送给支持这些字段的上游。
func TestRequestLimits(t *testing.T) {
	if Responses.Path() != "/v1/responses" || Chat.Path() != "/v1/chat/completions" || Messages.Path() != "/v1/messages" ||
		Protocol("").Valid() || Protocol("other").Path() != "" || Chat.Supports("unknown") {
		t.Fatal("协议路径或未知协议识别错误")
	}
	const raw = `{"model":"demo","messages":[{"role":"user","content":"ok"}],"n":1,"stream":true,
		"stream_options":{"include_usage":false,"include_obfuscation":false},"max_tokens":9,
		"user":"private","metadata":{"device":"private"},"safety_identifier":"private","prompt_cache_key":"private"}`
	r := parseRequestFixture(t, Chat, raw)
	data, err := r.Encode(Chat, "vendor", "cache-digest", "safety-digest")
	if err != nil || r.MaxOutput != 9 || !r.Stream {
		t.Fatalf("旧版上限转换失败，得到上限 %d、流式 %t、错误 %v", r.MaxOutput, r.Stream, err)
	}
	checkRequestJSON(t, data, `{"model":"vendor","messages":[{"role":"user","content":"ok"}],"stream":true,
		"stream_options":{"include_usage":true,"include_obfuscation":false},"max_tokens":9,
		"safety_identifier":"safety-digest","prompt_cache_key":"cache-digest"}`)
	r = parseRequestFixture(t, Chat, `{"model":"x","messages":[{"role":"user","content":"hi"}]}`)
	data, err = r.Encode(Responses, "y", "", "")
	if err != nil || r.MaxOutput != 4096 || r.Stream {
		t.Fatalf("默认上限错误，得到上限 %d、流式 %t、错误 %v", r.MaxOutput, r.Stream, err)
	}
	checkRequestJSON(t, data, `{"model":"y","input":[{"role":"user","content":"hi"}],"store":false,"max_output_tokens":4096,"stream":false}`)
}

// TestRequestNativeMessages 模拟 Claude Code 的多处自动缓存标记、工具结果、元数据和
// 签名思考历史。清洗仅作用于协议层，嵌在工具参数内的同名字段必须完整保留。
func TestRequestNativeMessages(t *testing.T) {
	const fixture = `{
		"model":"alias","max_tokens":4096,"stream":true,
		"cache_control":{"type":"ephemeral"},"metadata":{"user_id":"private"},
		"thinking":{"type":"enabled","budget_tokens":2048,"display":"summarized"},
		"output_config":{"effort":"high"},
		"system":[{"type":"text","text":"first","cache_control":{"type":"ephemeral","ttl":"1h"}},{"type":"text","text":"second"}],
		"tools":[{"type":"custom","name":"run","input_schema":{"type":"object"},"cache_control":{"type":"ephemeral"}}],
		"messages":[
			{"role":"user","content":[{"type":"text","text":"go","cache_control":{"type":"ephemeral","ttl":"5m"}}]},
			{"role":"assistant","content":[
				{"type":"thinking","thinking":"","signature":"fixture-sig"},
				{"type":"redacted_thinking","data":"fixture-data"},
				{"type":"text","text":"check","citations":null},
				{"type":"tool_use","id":"tool1","name":"run","input":{"file_id":9007199254740993,"cache_control":"user-data"},"cache_control":{"type":"ephemeral"}}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"tool1","is_error":true,
				"cache_control":{"type":"ephemeral"},"content":[{"type":"text","text":"failure","cache_control":{"type":"ephemeral"}}]}]},
			{"role":"system","content":"reminder"},
			{"role":"user","content":"next"}
		]
	}`
	body := requestFixture(t, fixture)
	before, _ := json.Marshal(body)
	r, err := Parse(Messages, body, 4096)
	if err != nil {
		t.Fatalf("原生 Messages 请求被拒绝：%v", err)
	}
	data, err := r.Encode(Messages, "mapped", "cache-digest", "safety-digest")
	if err != nil || r.Compatible(Responses) || r.Compatible(Chat) {
		t.Fatalf("原生历史限制失效或编码失败：%v", err)
	}
	for _, banned := range []string{"private", "metadata", "ephemeral", "cache-digest", "safety-digest", "alias"} {
		if bytes.Contains(data, []byte(banned)) {
			t.Errorf("Messages 仍携带不应出站的字段或值 %q", banned)
		}
	}
	for _, kept := range []string{"fixture-sig", "fixture-data", "9007199254740993", `"cache_control":"user-data"`, `"is_error":true`, `"budget_tokens":2048`, `"effort":"high"`, `"role":"system"`} {
		if !bytes.Contains(data, []byte(kept)) {
			t.Errorf("原生历史丢失 %s", kept)
		}
	}
	after, _ := json.Marshal(body)
	if !bytes.Equal(before, after) {
		t.Fatal("Parse 或 Encode 改写了网关输入")
	}
}

// TestRequestCodexHistory 使用 Codex 的可选返回字段和完整内联历史。没有推理条目的
// 目标协议不需要生成密文。原会话编号、安装信息和条目展示 ID 不随工具回填跨线路传递。
func TestRequestCodexHistory(t *testing.T) {
	r := parseRequestFixture(t, Responses, `{
		"model":"alias","stream":true,"store":false,"include":["reasoning.encrypted_content"],
		"reasoning":{},"parallel_tool_calls":true,"tool_choice":"auto",
		"prompt_cache_key":"private-session","client_metadata":{"x-codex-installation-id":"private-device"},
		"input":[
			{"type":"message","role":"developer","content":[{"type":"input_text","text":"rules"}]},
			{"type":"message","role":"user","content":[{"type":"input_text","text":"ask"}]},
			{"type":"message","id":"private-id","role":"assistant","status":"completed","content":[{"type":"output_text","text":"check","annotations":[]}]},
			{"type":"function_call","id":"private-func","name":"run","call_id":"call1","arguments":"{}","status":"completed"},
			{"type":"function_call_output","call_id":"call1","output":[{"type":"input_text","text":"done"}]}],
		"tools":[{"type":"function","name":"run","parameters":{"type":"object","properties":{}},"strict":false}]
	}`)
	for _, target := range []Protocol{Chat, Messages} {
		data, err := r.Encode(target, "mapped", "cache", "safe")
		if err != nil || !r.Compatible(target) {
			t.Fatalf("Codex 完整内联历史转换到 %s 失败：%v", target, err)
		}
		for _, field := range []string{"rules", "ask", "check", "run", "done"} {
			if !bytes.Contains(data, []byte(field)) {
				t.Errorf("%s 丢失原始内容 %s", target, field)
			}
		}
		if bytes.Contains(data, []byte("private")) || bytes.Contains(data, []byte("encrypted_content")) ||
			bytes.Count(data, []byte("call1")) != 2 {
			t.Errorf("%s 泄露原始元数据或未保留调用编号：%s", target, data)
		}
	}
}

// TestRequestConcurrentChoices 模拟选路层同时检查多个目标。每次编码必须使用自己的
// 模型别名与缓存隔离值，不能因为首个候选的改写影响后续候选或原请求。
func TestRequestConcurrentChoices(t *testing.T) {
	raw := requestFixture(t, `{"model":"a","instructions":"system","input":"hi","stream":true,"prompt_cache_key":"private"}`)
	r, err := Parse(Responses, raw, 4096)
	if err != nil {
		t.Fatal(err)
	}
	raw["input"] = json.RawMessage(`"unexpected"`)
	var wg sync.WaitGroup
	for i := range 32 {
		wg.Go(func() {
			target, name := Chat, fmt.Sprintf("test-%d", i)
			if i%2 == 0 {
				target = Messages
			}
			data, err := r.Encode(target, name, name, "safe")
			if !r.Compatible(target) || err != nil {
				t.Errorf("并发目标 %s 编码失败：%v", target, err)
				return
			}
			var doc struct {
				Model string
				Cache string `json:"prompt_cache_key"`
			}
			if json.Unmarshal(data, &doc) != nil || doc.Model != name || target == Chat && doc.Cache != name || target == Messages && doc.Cache != "" ||
				bytes.Contains(data, []byte("unexpected")) || bytes.Contains(data, []byte("private")) {
				t.Errorf("目标 %s、模型 %s 的请求受另一条线路污染", target, name)
			}
		})
	}
	wg.Wait()
}
