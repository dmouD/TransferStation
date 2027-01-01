// 模拟 Codex 的本地函数声明和调用历史。命名空间只在本次调用内展开，不能误选同名工具。
package wire

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestNamespaceRoundtrip 检查两种平面工具协议均能还原名称，且参数、回填编号与所选函数一致。
func TestNamespaceRoundtrip(t *testing.T) {
	const raw = `{"model":"demo","store":false,"reasoning":{"summary":"auto"},"include":["reasoning.encrypted_content"],
    "tools":[{"type":"function","name":"lookup"},{"type":"namespace","name":"desk","description":"分组说明","tools":[
      {"type":"function","name":"lookup","strict":false,"description":"查找","parameters":{"type":"object"}}]}],
    "tool_choice":{"type":"function","name":"lookup","namespace":"desk"},
    "input":[{"type":"message","role":"developer","id":"a","content":[{"type":"input_text","text":"简洁"}]},
    {"type":"message","role":"user","id":"b","content":"天气"},
    {"type":"function_call","namespace":"desk","name":"lookup","call_id":"c1","arguments":"{}"},
    {"type":"function_call_output","call_id":"c1","output":"晴"}]}`
	req := parseRequestFixture(t, Responses, raw)
	if !ClientTools(requestFixture(t, raw)["tools"]) {
		t.Fatal("拒绝了含函数分组的原生请求")
	}
	for _, up := range []Protocol{Chat, Messages} {
		if !req.Compatible(up) {
			t.Fatalf("无法向 %s 展开函数分组", up)
		}
		encoded, err := req.Encode(up, "target", "", "")
		if err != nil || strings.Count(string(encoded), `"ns4_desk_lookup"`) != 3 || !strings.Contains(string(encoded), "分组说明") || strings.Count(string(encoded), `"c1"`) != 2 {
			t.Fatalf("%s 展开结果与历史不一致 %s %v", up, encoded, err)
		}
		reply := req.Reply(up, "demo", "req_one")
		answer := `{"id":"a","choices":[{"finish_reason":"tool_calls","message":{"role":"assistant","tool_calls":[{"type":"function","id":"c2","function":{"name":"ns4_desk_lookup","arguments":"{}"}}]}}]}`
		if up == Messages {
			answer = `{"id":"b","type":"message","role":"assistant","content":[{"type":"tool_use","name":"ns4_desk_lookup","id":"c2","input":{}}],"stop_reason":"tool_use"}`
		}
		body, err := reply.JSON([]byte(answer))
		if err != nil || strings.Contains(string(body), "ns4_desk") || !strings.Contains(string(body), `"namespace":"desk"`) || !strings.Contains(string(body), `"name":"lookup"`) {
			t.Fatalf("%s 还原失败 %s %v", up, body, err)
		}
	}
	// 转换预检不应把展平后的名称或拼接描述写回原生请求。原生仍使用真实分组和函数名。
	native, err := req.Encode(Responses, "alias", "", "")
	if err != nil {
		t.Fatal(err)
	}
	checkRequestJSON(t, native, strings.Replace(raw, `"model":"demo"`, `"model":"alias","stream":false,"max_output_tokens":4096`, 1))
	// 普通函数主动采用同一扁平名称时，禁止让跨协议目标替用户挑一个。
	conflict := parseRequestFixture(t, Responses, strings.Replace(raw, `"name":"lookup"`, `"name":"ns4_desk_lookup"`, 1))
	if conflict.Compatible(Chat) || conflict.Compatible(Messages) || !conflict.Compatible(Responses) {
		t.Fatal("同名冲突必须留在原生线路")
	}
}

// TestClientTools 只放行本地能力。分组不能为另一层分组或托管工具提供通道。
func TestClientTools(t *testing.T) {
	if !ClientTools(json.RawMessage(`[{"type":"local_shell"},{"type":"custom","name":"edit"},{"type":"function","name":"lookup"}]`)) {
		t.Fatal("原生 Responses 的本地工具不能受跨协议函数清单限制")
	}
	for _, bad := range []string{
		`null`, `[{"type":"namespace","tools":[{"type":"web_search"}]}]`,
		`[{"type":"namespace","tools":[{"type":"namespace","tools":[{"type":"function"}]}]}]`,
		`[{"type":"function","tools":[{"type":"web_search"}]}]`,
		`[{"type":"function","additional_tools":[{"type":"image_generation"}]}]`,
		`[{"type":"namespace","tools":[]}]`,
		`[{"type":"namespace","tools":[{"type":"function"},{"type":null}]}]`,
	} {
		if ClientTools(json.RawMessage(bad)) {
			t.Errorf("不应开放 %s", bad)
		}
	}
}
