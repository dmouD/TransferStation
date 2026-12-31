// 纯计费和协议解析不依赖外部服务。每组输入都注明容易产生账差的边界。
package station

import (
	"math"
	"testing"
)

// TestQuote 校验缓存扣除、分组倍率、整笔向上舍入、非法计数和超大金额。
func TestQuote(t *testing.T) {
	cases := []struct {
		u                               usage
		input, cache, output, mul, want int64
		bad                             bool
	}{
		{usage{100, 80, 10}, 1000000, 250000, 2000000, 10000, 60, false},
		{usage{100, 80, 10}, 1000000, 250000, 2000000, 15000, 90, false},
		{usage{2, 1, 1}, 1, 1, 1, 10000, 1, false},
		{usage{0, 0, 0}, 1, 1, 1, 10000, 0, false},
		{usage{2, 3, 1}, 1, 1, 1, 10000, 0, true},
		{usage{10000000, 0, 1}, math.MaxInt64, 1, 1, 10000, 0, true},
	}
	for _, test := range cases {
		got, err := quote(test.u, test.input, test.cache, test.output, test.mul, 10000)
		if (err != nil) != test.bad || got != test.want {
			t.Errorf("%+v 结算为 %d，错误 %v", test, got, err)
		}
	}
}

// TestInspect 无用量、未完整上报和真实的零 Token 必须区分。失败终态携带可信数据时仍可核对扣费。
func TestInspect(t *testing.T) {
	for _, tc := range []struct {
		data            string
		terminal, meter bool
	}{
		{`{"type":"response.completed","response":{"id":"r","usage":{"input_tokens":0,"output_tokens":0}}}`, true, true},
		{`{"type":"response.incomplete","response":{"id":"r","usage":{"input_tokens":9,"output_tokens":3}}}`, true, true},
		{`{"type":"response.completed","response":{"id":"r","usage":{"output_tokens":2}}}`, true, false},
		{`{"type":"response.completed","response":{"id":"r","usage":{"input_tokens":5,"output_tokens":2,"input_tokens_details":{"cached_tokens":9}}}}`, true, false},
		{`{"type":"error"}`, true, false},
		{`{"type":"error","response":{"id":"r","usage":{"input_tokens":2,"output_tokens":1}}}`, true, false},
		{`{"type":"response.failed","response":{"id":"r","status":"failed","usage":{"input_tokens":2,"output_tokens":1}}}`, true, true},
		{`{"type":"response.completed","response":{"id":"r","status":"in_progress","usage":{"input_tokens":2,"output_tokens":1}}}`, true, false},
		{`{"type":"response.incomplete","response":{"id":"r","status":"completed","usage":{"input_tokens":2,"output_tokens":1}}}`, true, false},
		{`[DONE]`, false, false},
	} {
		var out outcome
		if inspect([]byte(tc.data), &out, true) != tc.terminal || (out.meter != nil) != tc.meter {
			t.Errorf("事件解析异常 %s", tc.data)
		}
	}
}

// TestJSONStatus 兼容未带状态的 Compact 结果，拒绝对排队中、执行中或无法识别的状态自动计费。
func TestJSONStatus(t *testing.T) {
	for _, status := range []string{"queued", "in_progress", "unknown"} {
		var o outcome
		if inspect([]byte(`{"id":"temp","status":"`+status+`","usage":{"input_tokens":1,"output_tokens":2}}`), &o, false) || o.response != "" || o.meter != nil {
			t.Fatalf("错误采纳了状态 %s 的用量或续聊归属", status)
		}
	}
	var o outcome
	if !inspect([]byte(`{"id":"compact","usage":{"input_tokens":1,"output_tokens":2}}`), &o, false) || o.response != "compact" || o.meter == nil {
		t.Fatal("无 status 的 Compact 响应仍应正常识别")
	}
}
