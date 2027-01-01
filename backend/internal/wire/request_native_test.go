// 原生请求和转换入口共享字段边界。只用虚构历史验证预检、编码和工具选择，
// 不访问真实上游，也不依赖具体供应商忽略未知字段的行为。
package wire

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

// TestNativeFields 过去原生专有选项不参与转换校验。未开放的类型、错位的密文和未定价选项
// 现在应在所有候选线路之前被拒绝，而不能仅通过排除转换线路来继续发送。
func TestNativeFields(t *testing.T) {
	for _, field := range []string{
		`"include":["output.encrypted_content"]`,
		`"input":[{"role":"assistant","content":"ok","encrypted_content":"private"}]`,
		`"input":[{"type":"item_reference","id":"private"}]`,
		`"reasoning":{"effort":"high","summary":"auto","mode":"pro"}`,
		`"reasoning":{"summary":"unsupported"}`, `"reasoning":null`,
		`"input":[{"type":"reasoning","id":"no-content"}]`,
		`"input":[{"type":"reasoning","id":"no-content","summary":[],"content":[]}]`,
		`"input":[{"type":"reasoning","id":"no-content","summary":[{"type":"summary_text","text":""}]}]`,
		`"input":[{"type":"reasoning","summary":[{"type":"other","text":"no"}]}]`,
		`"input":[{"type":"compaction","id":"no-content"}]`,
		`"input":[{"role":"user","content":[{"type":"input_text","text":"ok","cache_control":{"type":"ephemeral"}}]}]`,
		`"input":[{"role":"user","content":"ok","phase":"final_answer"}]`,
		`"input":[{"role":"user","content":"ok","id":null}]`,
		`"input":[{"type":"function_call","name":"lookup","call_id":"c","arguments":"{\"value\":1,\"value\":2}"}]`,
		`"input":[{"type":"function_call","name":"lookup","call_id":"c","arguments":"[]"}]`,
		`"input":[{"type":"function_call_output","call_id":"c","output":[{"type":"input_image"}]}]`,
		`"input":[{"type":"local_shell_call","call_id":"c","action":{"type":"exec","command":[]}}]`,
		`"input":[{"type":"custom_tool_call","call_id":"c","name":"edit","input":{}}]`,
		`"input":[{"type":"local_shell_call_output","id":"c","output":{}}]`,
		`"input":[{"type":"function_call","caller":{"type":"program"},"call_id":"c","name":"lookup","arguments":"{}"}]`,
		`"messages":[]`, `"store":true`, `"background":true`, `"prompt_cache_retention":"in_memory"`,
		`"cache_control":null`, `"input_audio":{}`, `"image_url":"unavailable"`, `"input_file":{}`,
		`"prompt":{}`, `"conversation":"unavailable"`, `"stream_options":{"include_usage":true}`,
		`"previous_response_id":{}`, `"previous_response_id":""`, `"prompt_cache_key":false`,
		`"tools":null`, `"additional_tools":null`, `"additional_tools":[{"type":"namespace","name":"x","tools":[{"type":"custom","name":"edit"}]}]`,
		`"tools":[{"type":"function","name":"run","allowed_callers":["programmatic"]}]`,
		`"tools":[{"type":"function","name":"run","defer_loading":true}]`,
		`"tools":[{"type":"function","name":"run","parameters":{"type":"array"}}]`,
		`"tools":[{"type":"custom","name":"run","format":{"type":"url"}}]`,
		`"tools":[{"type":"local_shell","extra":true}]`,
		`"tools":[{"type":"function","name":"run"}],"additional_tools":[{"type":"custom","name":"run"}]`,
		`"tools":[{"type":"function","name":"run"}],"tool_choice":{"type":"function","name":"run","namespace":"x"}`,
		`"tools":[{"type":"custom","name":"run"}],"tool_choice":{"type":"function","name":"run"}`,
		`"tools":[{"type":"function","name":"run"}],"tool_choice":{"type":"allowed_tools","mode":"auto","tools":[{"type":"web_search"}]}`,
		`"tool_choice":{"type":"local_shell"}`, `"tool_choice":"required"`, `"tool_choice":null`,
	} {
		raw := requestFixture(t, `{"model":"demo",`+field+`}`)
		if r, err := Parse(Responses, raw, 4096); err != errInvalid || r != nil {
			t.Errorf("未拒绝原生字段 %s，错误 %v", field, err)
		}
	}
}

// TestRawRequestFields 即使上层直接传入单个 RawMessage，解析器也要拒绝含重复键、
// 非法 Unicode 或多个值的字段。独立工具校验与完整请求必须同样保留任意精度的数字。
func TestRawRequestFields(t *testing.T) {
	for _, field := range []string{
		`[{"role":"user","content":"a","cont\u0065nt":"b"}]`,
		`"\ud800"`, `"a" "b"`,
	} {
		raw := map[string]json.RawMessage{"model": json.RawMessage(`"demo"`), "input": json.RawMessage(field)}
		if _, err := Parse(Responses, raw, 100); err != errInvalid {
			t.Errorf("原生解析器接受了有歧义的 input，错误 %v", err)
		}
		if _, err := ParseCompact(raw, 100); err != errInvalid {
			t.Errorf("Compact 解析器接受了有歧义的 input，错误 %v", err)
		}
	}
	const tools = `[{"type":"function","name":"lookup","parameters":{"type":"object","properties":{"n":{"type":"number","maximum":1e+400}}}}]`
	if !ClientTools(json.RawMessage(tools)) {
		t.Fatal("独立工具校验错误地将合法数字限制为浮点范围")
	}
	r := parseRequestFixture(t, Responses, `{"model":"demo","tools":`+tools+`}`)
	out, err := r.Encode(Responses, "demo", "", "")
	if err != nil || !bytes.Contains(out, []byte("1e+400")) {
		t.Fatalf("工具定义中的极大数字被改写，错误 %v", err)
	}
}

// TestNativeCodex 验证分组之外的本地工具、历史密文、内联语法和工具结果均能原样往返。
// Schema 中业务属性和参数中的大整数不可被当成协议字段或浮点值。
func TestNativeCodex(t *testing.T) {
	const data = `{"model":"alias","store":false,"max_output_tokens":4096,"stream":true,
    "include":["reasoning.encrypted_content"],"reasoning":{"effort":"high","summary":"auto"},
    "text":{"format":{"type":"json_schema","name":"result","schema":{"type":"object","properties":{"file_id":{"type":"integer","maximum":9007199254740993}}}}},
    "tools":[{"type":"function","name":"read","allowed_callers":["direct"],"defer_loading":false},{"type":"custom","name":"patch","format":{"type":"grammar","syntax":"lark","definition":"start: WORD"}}],
    "additional_tools":[{"type":"local_shell"}],
    "tool_choice":{"type":"allowed_tools","mode":"auto","tools":[{"type":"function","name":"read"},{"type":"custom","name":"patch"},{"type":"local_shell"}]},
    "input":[{"role":"user","content":[{"type":"input_text","text":"任务"}]},
    {"type":"reasoning","id":"r","summary":[{"type":"summary_text","text":"摘要"}],"encrypted_content":"opaque"},
    {"type":"message","role":"assistant","phase":"commentary","content":[{"type":"output_text","text":"进度","annotations":[]}]},
    {"type":"function_call","name":"read","call_id":"c1","arguments":"{\"file_id\":9007199254740993,\"cache_control\":\"data\"}"},
    {"type":"function_call_output","call_id":"c1","output":[{"type":"input_text","text":"结果"}]},
    {"type":"custom_tool_call","call_id":"c2","name":"patch","input":"demo"},
    {"type":"custom_tool_call_output","call_id":"c2","output":"done"},
    {"type":"local_shell_call","id":"i","call_id":"c3","action":{"type":"exec","command":["fixture"],"env":{},"timeout_ms":100}},
    {"type":"local_shell_call_output","id":"i","output":"example"},
    {"type":"compaction","encrypted_content":"opaque"}]}`
	r := parseRequestFixture(t, Responses, data)
	if r.Compatible(Messages) || r.Compatible(Chat) {
		t.Fatal("原生专用历史被错误地放入转换线路")
	}
	got, err := r.Encode(Responses, "alias", "", "")
	if err != nil {
		t.Fatal(err)
	}
	checkRequestJSON(t, got, data)
}

// TestCompactFields 固定压缩端点不添加普通推理的控制项，也不能转成其他协议。
// 在生成缓存摘要前移除客户标识，未提供缓存提示时不能从原始正文恢复。
func TestCompactFields(t *testing.T) {
	raw := requestFixture(t, `{"model":"client","input":[],"instructions":"short","stream":false,"client_metadata":{"id":"private"},"prompt_cache_key":"private","safety_identifier":"private"}`)
	r, err := ParseCompact(raw, 100)
	if err != nil || r.MaxOutput != 100 || r.Stream || !r.Compatible(Responses) || r.Compatible(Chat) || r.Compatible(Messages) {
		t.Fatalf("压缩请求能力错误 %v", err)
	}
	for _, target := range []Protocol{Chat, Messages} {
		if b, err := r.Encode(target, "mapped", "", ""); err != errUnsupported || len(b) != 0 {
			t.Errorf("Compact 不得编码到 %s", target)
		}
	}
	data, err := r.Encode(Responses, "mapped", "safe", "unused")
	if err != nil || bytes.Contains(data, []byte("private")) {
		t.Fatalf("压缩请求未清理外部标识，错误 %v", err)
	}
	checkRequestJSON(t, data, `{"model":"mapped","input":[],"instructions":"short","prompt_cache_key":"safe"}`)
	for _, field := range []string{`"max_output_tokens":10`, `"stream":true`, `"text":{}`, `"tool_choice":"auto"`, `"background":false`, `"store":false`, `"parallel_tool_calls":false`} {
		fixture := requestFixture(t, `{"model":"client","input":[],`+field+"}")
		if _, err := ParseCompact(fixture, 100); err != errInvalid {
			t.Errorf("压缩请求不应接受 %s", field)
		}
	}
	// 归一化重新编码应独立于调用方给定的原始字段字节。
	raw["input"] = json.RawMessage(`"replacement"`)
	repeated, err := r.Encode(Responses, "mapped", "", "")
	if err != nil || strings.Contains(string(repeated), "replacement") || strings.Contains(string(repeated), "prompt_cache_key") {
		t.Errorf("多次压缩编码相互污染，错误 %v", err)
	}
}
