// 生成强度转换测试使用虚构单轮请求。检查预检和实际出站采用同一约束，
// 特别是不能为了跨协议静默移除思考历史、改写预算或降级到另一档位。
package wire

import (
	"fmt"
	"strings"
	"testing"
)

// effortFixtures 为三种协议描述同一个意图。输出上限 123 与模型默认上限不同，
// 即使选择最高强度，也不能修改冻结时使用的最大输出 Token 数。
func effortFixtures(level string) map[Protocol]string {
	return map[Protocol]string{
		Messages: fmt.Sprintf(`{"model":"demo","stream":false,"max_tokens":123,"output_config":{"effort":%q},
			"messages":[{"role":"user","content":[{"type":"text","text":"ok"}]}]}`, level),
		Chat: fmt.Sprintf(`{"model":"demo","stream":false,"max_completion_tokens":123,"reasoning_effort":%q,
			"messages":[{"role":"user","content":"ok"}]}`, level),
		Responses: fmt.Sprintf(`{"model":"demo","stream":false,"max_output_tokens":123,"store":false,"reasoning":{"effort":%q},
			"input":[{"role":"user","content":"ok"}]}`, level),
	}
}

// TestRequestEffortMapping 各档在六个方向按原值传递，原生 Chat 和 Messages 保持原形。
// 只比较协议参数，不假设不同模型会使用相同数量的思考 Token。
func TestRequestEffortMapping(t *testing.T) {
	for _, level := range []string{"low", "medium", "high", "xhigh", "max"} {
		examples := effortFixtures(level)
		for source, raw := range examples {
			request := parseRequestFixture(t, source, raw)
			for target, want := range examples {
				if source == Responses && target == Responses {
					continue
				}
				t.Run(fmt.Sprintf("%s_%s_to_%s", level, source, target), func(t *testing.T) {
					got, err := request.Encode(target, "demo", "", "")
					if err != nil || !request.Compatible(target) || request.MaxOutput != 123 {
						t.Fatalf("强度预检或编码失败，上限 %d，错误 %v", request.MaxOutput, err)
					}
					checkRequestJSON(t, got, want)
				})
			}
		}
	}
}

// TestRequestEffortClientDefaults 模拟 Claude Code 的自适应配置与 Codex 的自动摘要。
// 自动返回项在目标协议没有对应对象时不生成，强度、正文及输出上限仍应完整保留。
func TestRequestEffortClientDefaults(t *testing.T) {
	examples := effortFixtures("high")
	for source, raw := range map[Protocol]string{
		Messages: strings.Replace(examples[Messages], `"output_config"`, `"thinking":{"type":"adaptive"},"output_config"`, 1),
		Responses: strings.Replace(examples[Responses], `"reasoning":{"effort"`,
			`"include":["reasoning.encrypted_content"],"reasoning":{"summary":"auto","effort"`, 1),
	} {
		request := parseRequestFixture(t, source, raw)
		for target, want := range examples {
			if target == source {
				continue
			}
			got, err := request.Encode(target, "demo", "", "")
			if err != nil || !request.Compatible(target) {
				t.Fatalf("%s 的可选配置转到 %s 失败：%v", source, target, err)
			}
			checkRequestJSON(t, got, want)
		}
	}
	request := parseRequestFixture(t, Responses, `{"model":"demo","input":"ok","reasoning":{"summary":"auto"}}`)
	got, err := request.Encode(Chat, "demo", "", "")
	if err != nil {
		t.Fatal(err)
	}
	checkRequestJSON(t, got, `{"model":"demo","stream":false,"max_completion_tokens":4096,"messages":[{"role":"user","content":"ok"}]}`)
}

// TestRequestEffortBoundaries 验证同名强度不能掩盖其他协议专属语义。仅原生支持的
// 真实签名、展示要求、预算及 JSON 输出约束既不能丢失，也不能用近似值替代。
func TestRequestEffortBoundaries(t *testing.T) {
	const messages = `{"model":"demo","stream":false,"max_tokens":4096,"messages":[{"role":"user","content":"ok"}],`
	const high = `"output_config":{"effort":"high"}`
	for _, options := range []string{
		high + `,"thinking":{"type":"disabled"}`,
		high + `,"thinking":{"type":"adaptive","display":"omitted"}`,
		high + `,"thinking":{"type":"enabled","budget_tokens":1024}`,
		high + `,"top_k":20`,
		`"output_config":{"effort":"high","format":{"type":"json_schema","schema":{"type":"object"}}}`,
	} {
		payload := messages + options + "}"
		r := parseRequestFixture(t, Messages, payload)
		for _, target := range []Protocol{Chat, Responses} {
			if data, err := r.Encode(target, "demo", "", ""); r.Compatible(target) || err != errUnsupported || data != nil {
				t.Errorf("不应将 %s 转换到 %s，错误 %v", options, target, err)
			}
		}
		data, err := r.Encode(Messages, "demo", "", "")
		if err != nil {
			t.Fatalf("原生请求被错误拒绝：%v", err)
		}
		checkRequestJSON(t, data, payload)
	}
	for _, block := range []string{
		`{"type":"thinking","thinking":"","signature":"fixture-signature"}`,
		`{"type":"redacted_thinking","data":"fixture-history"}`,
	} {
		raw := fmt.Sprintf(`{"model":"demo","stream":false,"max_tokens":4096,"thinking":{"type":"adaptive"},%s,
			"messages":[{"role":"user","content":"ok"},{"role":"assistant","content":[%s,{"type":"text","text":"done"}]},
			{"role":"user","content":"next"}]}`, high, block)
		r := parseRequestFixture(t, Messages, raw)
		data, err := r.Encode(Messages, "demo", "", "")
		if err != nil || r.Compatible(Responses) || r.Compatible(Chat) {
			t.Fatalf("含思考历史时必须保留原生协议，错误 %v", err)
		}
		checkRequestJSON(t, data, raw)
	}
	for _, field := range []string{`"summary":"detailed"`, `"summary":"concise"`, `"summary":null`, `"summary":"auto","mode":"pro"`} {
		r := parseRequestFixture(t, Responses, `{"model":"demo","input":"ok","reasoning":{"effort":"high",`+field+"}}")
		if !r.Compatible(Responses) || r.Compatible(Chat) || r.Compatible(Messages) {
			t.Errorf("专有摘要或附加参数 %s 错误地允许跨协议", field)
		}
	}
	r := parseRequestFixture(t, Chat, effortFixtures("minimal")[Chat])
	if r.Compatible(Messages) || !r.Compatible(Responses) {
		t.Error("minimal 不应降档为 Messages 的 low，也不能阻止两个 OpenAI 协议间的原值转换")
	}
	for _, invalid := range []string{`null`, `"minimal"`, `"none"`, `"HIGH"`, `1`, `{}`} {
		body := requestFixture(t, messages+`"output_config":{"effort":`+invalid+"}}")
		if _, err := Parse(Messages, body, 4096); err != errInvalid {
			t.Errorf("错误接受无效 Messages effort %s，错误 %v", invalid, err)
		}
	}
}
