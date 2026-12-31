// 验证独立调度不因客户设置误伤线路，且在目录 GET 与付费 POST 之间再次验证续聊授权。
// 使用真实网关和服务端私有测试密钥，故障均由本机 HTTP 替身模拟。
package station

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestDirectOutcomes 模拟正常触达输出上限、请求被限速和无凭据的冲突。只有明确拒绝解冻，
// 达到客户设定的上限仍按实扣费，不消耗线路故障预算。诊断与等待头不可包含授权。
func TestDirectOutcomes(t *testing.T) {
	var calls atomic.Int32
	d := newDispatchFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			io.WriteString(w, `{"data":[{"id":"vendor/v1"}]}`)
			return
		}
		n := calls.Add(1)
		w.Header().Set("X-Request-Id", "trace-sk-private-fixture-hidden")
		if n == 7 {
			w.Header().Set("Retry-After", "bad-sk-private-fixture")
			w.WriteHeader(429)
			return
		}
		if n == 8 {
			w.WriteHeader(409)
			return
		}
		reply := fmt.Sprintf(`{"id":"limited-%d","model":"vendor/v1","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"usage":{"input_tokens":100,"output_tokens":1}}`, n)
		if n > 3 {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: {\"type\":\"response.incomplete\",\"response\":%s}\n\n", reply)
		} else {
			io.WriteString(w, reply)
		}
	})
	d.route("main", "station", d.s.router, "sk-private-fixture", 0, 0, true)
	key := d.key(false, "")
	const path = "/v1/responses"
	const prompt = `{"model":"demo","input":"test","max_output_tokens":1}`
	for range 3 {
		d.must(path, key, prompt, 200)
	}
	for range 3 {
		d.must(path, key, `{"model":"demo","input":"test","stream":true,"max_output_tokens":1}`, 200)
	}
	d.check("(SELECT count(*)=6 FROM requests WHERE state='settled' AND fee=102 AND route_ok IS NULL)")
	d.check("NOT EXISTS(SELECT FROM route_health WHERE cooldown_until IS NOT NULL OR call_failures>0)")
	w := d.must(path, key, prompt, 429)
	if w.Header().Get("Retry-After") != "" || strings.Contains(w.Body.String(), "sk-private") {
		t.Fatal("错误响应包含上游授权")
	}
	w = d.must(path, key, prompt, 502)
	if calls.Load() != 8 {
		t.Fatal("上游拒绝或冲突不应重放")
	}
	d.check("(SELECT state='review' AND status=409 AND route_ok IS NULL FROM requests WHERE id=$1)", w.Header().Get("X-Request-Id"))
	d.check("NOT EXISTS(SELECT FROM requests WHERE upstream_id<>'') AND (SELECT held=2002 FROM wallets WHERE uid=802)")
}

// TestUnconfirmedOutcomes 标准直连线路模拟三种不可信计量。未结束的 JSON、矛盾的 SSE
// 和超过冻结的终态均不得形成扣款或成功样本。Compact 上限冲突更早拒绝，不占用冻结。
func TestUnconfirmedOutcomes(t *testing.T) {
	var calls atomic.Int32
	d := newDispatchFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			io.WriteString(w, `{"data":[{"id":"vendor/v1"}]}`)
			return
		}
		switch calls.Add(1) {
		case 1:
			io.WriteString(w, `{"id":"p1","status":"in_progress","usage":{"input_tokens":100,"output_tokens":1}}`)
		case 2:
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintln(w, `data: {"type":"response.completed","response":{"id":"p2","status":"failed","usage":{"input_tokens":100,"output_tokens":1}}}`)
			fmt.Fprintln(w)
		default:
			io.WriteString(w, `{"id":"p3","status":"completed","usage":{"input_tokens":5000,"output_tokens":1}}`)
		}
	})
	d.route("meter", "station", d.s.router, "sk-meter-fixture", 0, 0, true)
	key := d.key(false, "")
	const path = "/v1/responses"
	const body = `{"model":"demo","input":"test"}`
	d.must(path+"/compact", key, `{"model":"demo","max_output_tokens":999}`, 400)
	d.check("NOT EXISTS(SELECT FROM requests) AND NOT EXISTS(SELECT FROM wallet_transactions WHERE kind='hold')")
	d.must(path, key, body, 502)
	d.must(path, key, `{"model":"demo","stream":true}`, 200)
	d.check("NOT EXISTS(SELECT FROM response_bindings)")
	d.must(path, key, body, 200)
	d.must(path, key, body, 503)
	if calls.Load() != 3 {
		t.Fatalf("异常计量时只允许三次主动调用，实际 %d", calls.Load())
	}
	d.check("(SELECT count(*)=3 FROM requests WHERE state='review' AND NOT route_ok AND fee=0 AND input IS NULL)")
	d.check("(SELECT held=6600 AND balance=9000000 FROM wallets WHERE uid=802) AND (SELECT held=6600 AND spent=0 FROM api_keys)")
	d.check("(SELECT call_failures=3 AND cooldown_until>now() FROM route_health WHERE route_id='meter')")
}

// TestCredentialReflection 模拟上游误将授权头放入普通响应和拆成两次写入的 SSE 事件。
// 两种路径都必须在交付该行前拦截，不对外显示、不绑定响应或自动计费。
func TestCredentialReflection(t *testing.T) {
	const credential = "sk-upstream-diagnostic-fixture"
	var calls atomic.Int32
	d := newDispatchFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			io.WriteString(w, `{"data":[{"id":"vendor/v1"}]}`)
			return
		}
		if calls.Add(1) == 1 {
			fmt.Fprintf(w, `{"id":"echo","status":"completed","debug":%q,"usage":{"input_tokens":100,"output_tokens":10}}`, r.Header.Get("Authorization"))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, `data: {"type":"response.output_text.delta","delta":"Bearer `+credential[:11])
		w.(http.Flusher).Flush()
		io.WriteString(w, credential[11:]+"\"}\n\n")
	})
	d.route("echo", "station", d.s.router, credential, 0, 0, true)
	key := d.key(false, "")
	const path = "/v1/responses"
	normal := d.must(path, key, `{"model":"demo"}`, 502)
	streaming := d.must(path, key, `{"model":"demo","stream":true}`, 200)
	if strings.Contains(normal.Body.String()+streaming.Body.String(), credential[:11]) || !strings.Contains(streaming.Body.String(), "incomplete_stream") || calls.Load() != 2 {
		t.Fatal("上游回显了授权、未中止输出或重放了推理")
	}
	d.check("(SELECT count(*)=2 FROM requests WHERE state='review' AND NOT route_ok AND fee=0) AND NOT EXISTS(SELECT FROM response_bindings)")
}

// TestBindingRace 主请求完成后，故意在续聊的目录预检期间撤销归属，保证预扣拒绝旧快照。
// 它与上游响应编号碰撞或后台清理过期绑定时的数据库状态相同。
func TestBindingRace(t *testing.T) {
	var block atomic.Bool
	var calls atomic.Int32
	ready, release := make(chan struct{}, 1), make(chan struct{})
	d := newDispatchFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			if block.Load() {
				ready <- struct{}{}
				select {
				case <-release:
				case <-r.Context().Done():
					return
				}
			}
			io.WriteString(w, `{"data":[{"id":"vendor/v1"}]}`)
			return
		}
		calls.Add(1)
		io.WriteString(w, `{"id":"response-unique","status":"completed","usage":{"input_tokens":100,"output_tokens":10}}`)
	})
	d.route("single", "station", d.s.router, "sk-binding-fixture", 0, 0, true)
	key := d.key(false, "")
	const path = "/v1/responses"
	d.must(path, key, `{"model":"demo","input":"test"}`, 200)
	block.Store(true)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- call(d.h, path, key, `{"model":"demo","previous_response_id":"response-unique"}`) }()
	select {
	case <-ready:
	case <-time.After(3 * time.Second):
		t.Fatal("预检未开始")
	}
	d.exec("UPDATE response_bindings SET uid=NULL")
	close(release)
	if reply := <-done; reply.Code != 409 || calls.Load() != 1 {
		t.Fatalf("预检后失效的会话错误地被允许，HTTP %d，发送 %d 次", reply.Code, calls.Load())
	}
	d.check("(SELECT count(*)=1 FROM wallet_transactions WHERE kind='hold') AND (SELECT count(*)=1 FROM requests) AND (SELECT held=0 FROM wallets WHERE uid=802)")
}
