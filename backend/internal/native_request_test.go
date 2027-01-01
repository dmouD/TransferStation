// 本机模拟源只检查协议字段与请求次数。结构预检失败时不得探测目录，编码失败时不得发送推理或冻结。
// 协议验收不依赖真实商业授权，不保存提示词、请求正文或密钥。
package station

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/klauspost/compress/zstd"
)

// TestRequestPreflight 四个推理入口共享无歧义 JSON 规则。原生和 Compact 的开放能力
// 要在选择供应商之前判断，拒绝后只返回固定的参数错误。
func TestRequestPreflight(t *testing.T) {
	var contacts atomic.Int32
	d := newDispatchFixture(t, func(w http.ResponseWriter, r *http.Request) {
		contacts.Add(1)
		if r.Method == "GET" {
			io.WriteString(w, `{"data":[{"id":"vendor/v1"}]}`)
			return
		}
		io.WriteString(w, `{"id":"unexpected","status":"completed","usage":{"input_tokens":1,"output_tokens":1}}`)
	})
	d.route("main", "station", d.s.router, "test-native", 0, 0, true)
	key := d.key(false, "")
	const path = "/v1/responses"
	// 使用等价的 Unicode 转义键和普通重复键，验证任何协议均不按出现顺序选择其中一个。
	for _, tc := range []struct{ path, body string }{
		{path, `{"model":"demo","model":"demo","input":"ok"}`},
		{path, `{"model":"demo","input":[{"role":"user","content":"a","cont\u0065nt":"b"}]}`},
		{path + "/compact", `{"model":"demo","input":[{"role":"user","role":"user","content":"ok"}]}`},
		{"/v1/chat/completions", `{"model":"demo","messages":[{"role":"user","content":"a","content":"b"}]}`},
		{"/v1/messages", `{"model":"demo","max_tokens":10,"messages":[{"role":"user","content":"a","content":"b"}]}`},
	} {
		w := call(d.h, tc.path, key, tc.body)
		if w.Code != 400 {
			t.Errorf("%s 重复字段应返回 400，实际 %d", tc.path, w.Code)
		}
	}
	for _, field := range []string{
		`"cache_control":{"type":"ephemeral"}`, `"prompt_cache_retention":"24h"`, `"prompt_cache_options":{}`,
		`"max_tokens":1`, `"max_completion_tokens":1`, `"max_tool_calls":1`, `"service_tier":"priority"`,
		`"unknown_option":"fixture-value"`, `"tool_choice":{"type":"web_search"}`,
		`"tool_choice":{"type":"function","name":"unlisted"}`, `"additional_tools":[{"type":"file_search"}]`,
		`"input":[{"role":"user","content":[{"type":"input_image","image_url":"fixture-value"}]}]`,
		`"input":[{"type":"input_file","file_id":"fixture-value"}]`,
		`"input":[{"type":"message","role":"user","content":[{"type":"input_audio","data":"fixture-value"}]}]`,
		`"input":[{"type":"function_call_output","call_id":"c","output":[{"type":"input_file"}]}]`,
		`"input":[{"type":"reasoning","id":"fixture-value","summary":[]}]`,
		`"input":[{"role":"user","content":"ok","extra":true}]`,
		`"reasoning":{"effort":"medium","unknown_option":true}`,
	} {
		for _, endpoint := range []string{path, path + "/compact"} {
			w := call(d.h, endpoint, key, `{"model":"demo",`+field+"}")
			if w.Code != 400 || strings.Contains(w.Body.String(), "fixture-value") {
				t.Errorf("%s 未按预期拒绝测试字段 %s，状态 %d", endpoint, field, w.Code)
			}
		}
	}
	// 压缩体必须在解压后按相同规则检查到嵌套的业务对象，不能只核对最外层键。
	z, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	data := z.EncodeAll([]byte(`{"model":"demo","tools":[{"type":"function","name":"lookup","parameters":{"type":"object","properties":{"p":{},"p":{}}}}]}`), nil)
	z.Close()
	req := httptest.NewRequest("POST", path, bytes.NewReader(data))
	req.Header.Set("Content-Encoding", "zstd")
	req.Header.Set("Authorization", "Bearer "+key)
	result := httptest.NewRecorder()
	d.h.ServeHTTP(result, req)
	if result.Code != 400 {
		t.Errorf("压缩请求中重复字段状态 %d", result.Code)
	}
	if n := contacts.Load(); n != 0 {
		t.Errorf("无效请求产生 %d 次上游通信", n)
	}
	d.check("NOT EXISTS (SELECT FROM requests) AND NOT EXISTS (SELECT FROM wallet_transactions WHERE kind='hold') AND NOT EXISTS (SELECT FROM route_health)")
	d.check("held=0 AND balance=9000000 FROM wallets WHERE uid=802")
}

// TestNativeSize 入站报文恰好 16 MiB，选线后写入真实模型、身份摘要和输出上限才超限。
// 此时允许单次目录核对，但必须在预扣前结束，不能截断客户输入或尝试发送推理。
func TestNativeSize(t *testing.T) {
	var gets, posts atomic.Int32
	d := newDispatchFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			gets.Add(1)
			io.WriteString(w, `{"data":[{"id":"vendor/v1"}]}`)
			return
		}
		posts.Add(1)
		w.WriteHeader(413)
	})
	d.route("main", "station", d.s.router, "test-size", 0, 0, true)
	const prefix, suffix = `{"model":"demo","input":"`, `"}`
	body := prefix + strings.Repeat("a", (16<<20)-len(prefix)-len(suffix)) + suffix
	d.must("/v1/responses", d.key(false, ""), body, 413)
	if gets.Load() != 1 || posts.Load() != 0 {
		t.Fatalf("出站超限应只查一次目录，实际 GET %d 次，POST %d 次", gets.Load(), posts.Load())
	}
	d.check("NOT EXISTS (SELECT FROM requests) AND NOT EXISTS (SELECT FROM wallet_transactions WHERE kind='hold')")
	d.check("held=0 AND balance=9000000 FROM wallets WHERE uid=802")
}

// TestNativeRequestPlan 在同一映射线路上依次发送工具历史、仅前序引用和 Compact。
// 验证缓存与身份隔离、别名、精确数字、输出上限、原生特性和三笔独立计量。
func TestNativeRequestPlan(t *testing.T) {
	var posts atomic.Int32
	d := newDispatchFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			io.WriteString(w, `{"data":[{"id":"vendor/v1"}]}`)
			return
		}
		n := posts.Add(1)
		data, err := io.ReadAll(r.Body)
		var body map[string]json.RawMessage
		if err != nil || json.Unmarshal(data, &body) != nil || str(body["model"]) != "vendor/v1" || bytes.Contains(data, []byte("private-")) {
			t.Error("模型映射错误或未隔离客户端标识")
		}
		if str(body["prompt_cache_key"]) == "" || r.Header.Get("Session-Id") == "" {
			t.Error("预期隔离后的缓存与会话标识")
		}
		if n != 3 && (str(body["safety_identifier"]) == "" || r.URL.Path != "/v1/responses") {
			t.Error("普通请求缺少网关身份摘要或端点不符")
		}
		switch n {
		case 1:
			if string(body["max_output_tokens"]) != "17" || !bytes.Contains(body["tools"], []byte("9007199254740993")) ||
				!bytes.Contains(body["input"], []byte("9007199254740993")) || !bytes.Contains(body["tools"], []byte("file_id")) {
				t.Error("原生工具的声明、业务数据或输出上限未保留")
			}
		case 2:
			if str(body["previous_response_id"]) != "native-1" || string(body["max_output_tokens"]) != "100" {
				t.Error("前序响应引用或默认上限错误")
			}
		case 3:
			if r.URL.Path != "/v1/responses/compact" || body["safety_identifier"] != nil || body["max_output_tokens"] != nil || !bytes.Contains(body["input"], []byte("compaction")) {
				t.Error("Compact 输出限制或压缩历史错误")
			}
		default:
			t.Error("意外重放")
		}
		fmt.Fprintf(w, `{"id":"native-%d","status":"completed","usage":{"input_tokens":4,"output_tokens":3}}`, n)
	})
	d.route("main", "station", d.s.router, "test-native", 0, 0, true)
	key := d.key(false, "")
	const path = "/v1/responses"
	d.must(path, key, `{"model":"demo","store":false,"max_output_tokens":17,"prompt_cache_key":"private-cache",
        "user":"private-user","metadata":{"tag":"private-tag"},"safety_identifier":"private-id","client_metadata":{"key":"private-client"},
        "input":[{"role":"user","content":"ok"},{"type":"function_call","call_id":"a","name":"lookup","arguments":"{\"file_id\":9007199254740993}"},
        {"type":"function_call_output","call_id":"a","output":"done"}],
        "tools":[{"type":"function","name":"lookup","parameters":{"type":"object","properties":{"file_id":{"type":"integer","maximum":9007199254740993}}}}]}`, 200)
	d.must(path, key, `{"model":"demo","previous_response_id":"native-1"}`, 200)
	d.must(path+"/compact", key, `{"model":"demo","prompt_cache_key":"private-cache","input":[{"type":"compaction","encrypted_content":"opaque"}]}`, 200)
	d.check("count(*)=3 AND sum(fee)=30 AND bool_and(state='settled') FROM requests")
	d.check("balance=9000000-30 AND held=0 FROM wallets WHERE uid=802")
	d.check("count(*)=3 AND sum(amount)=2034+2200+2200 FROM billing_reservations")
}
