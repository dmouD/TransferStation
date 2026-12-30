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
		{`[DONE]`, false, false},
	} {
		var out outcome
		if inspect([]byte(tc.data), &out, true) != tc.terminal || (out.meter != nil) != tc.meter {
			t.Errorf("事件解析异常 %s", tc.data)
		}
	}
}
