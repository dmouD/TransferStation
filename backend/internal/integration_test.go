// 本文件通过真实 HTTP 路由、PostgreSQL 及 Redis 验收资金与跨租户边界。
// 上游由 httptest 替代，不访问公网、不调用真实模型，也不发送邮件。
package station

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/pquerna/otp/totp"
)

// call 模拟浏览器 Cookie 或 SDK 密钥，返回完整响应供测试核验。请求正文仅保存在测试进程。
func call(h http.Handler, path, auth, body string) *httptest.ResponseRecorder {
	method := "POST"
	if body == "" {
		method = "GET"
	}
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if strings.HasPrefix(auth, "sk-ts-") {
		r.Header.Set("Authorization", "Bearer "+auth)
	} else if auth != "" {
		r.AddCookie(&http.Cookie{Name: "station", Value: auth})
	}
	r.Header.Set("X-Station", "1")
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("session_id", "shared-conversation")
	r.Header.Set("X-Routerapi-Profile", "untrusted")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// TestLifecycle 将用户、财务和计量联系起来，防止单独测试某一层漏掉 SQL 参数类型或鉴权问题。
func TestLifecycle(t *testing.T) {
	var upstreamCalls atomic.Int32
	var sessions sync.Map
	cancelled := make(chan struct{})
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		if r.Header.Get("Authorization") != "Bearer rp-mock" || r.Header.Get("X-Routerapi-Profile") != "" || r.Header.Get("Cookie") != "" {
			t.Error("发生未授权的头部转发")
		}
		if r.Method == "GET" {
			io.WriteString(w, `{"data":[{"id":"demo"},{"id":"hidden"}]}`)
			return
		}
		var b map[string]any
		json.NewDecoder(r.Body).Decode(&b)
		id := r.Header.Get("Session-Id")
		if id != "" {
			sessions.Store(id, true)
		}
		if id == "shared-conversation" || b["prompt_cache_key"] == "unsafe" {
			t.Error("客户会话未做隔离")
		}
		if b["input"] == "429" {
			w.Header().Set("Retry-After", "4")
			w.WriteHeader(429)
			return
		}
		resp := fmt.Sprintf(`{"id":"resp_%d","status":"completed","usage":{"input_tokens":100,"output_tokens":10,"input_tokens_details":{"cached_tokens":80}}}`, upstreamCalls.Load())
		w.Header().Set("X-Routerapi-Request-Id", "internal-id")
		if b["stream"] == true {
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"text\"}\r\n\r\n")
			w.(http.Flusher).Flush()
			if b["input"] == "break" {
				return
			}
			if b["input"] == "cancel" {
				close(cancelled)
				<-r.Context().Done()
				return
			}
			io.WriteString(w, "event: response.completed\r\ndata: {\"type\":\"response.completed\",\r\ndata: \"response\":")
			w.(http.Flusher).Flush()
			io.WriteString(w, resp+"}\r\n\r\n")
			return
		}
		if b["input"] == "missing" {
			io.WriteString(w, `{"id":"missing","status":"completed"}`)
			return
		}
		if b["input"] == "tools" && (b["tools"] == nil || b["max_output_tokens"] != float64(100)) {
			t.Error("工具或输出上限被改写")
		}
		io.WriteString(w, resp)
	})
	ctx := context.Background()
	h := s.API()
	must := func(path, auth, body string, status int) *httptest.ResponseRecorder {
		t.Helper()
		w := call(h, path, auth, body)
		if w.Code != status {
			t.Fatalf("%s 期望 %d 得到 %d", path, status, w.Code)
		}
		return w
	}
	check := func(query string, args ...any) {
		t.Helper()
		var ok bool
		if err := s.db.QueryRow(ctx, "SELECT "+query, args...).Scan(&ok); err != nil || !ok {
			t.Fatalf("未满足 %s，错误 %v", query, err)
		}
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := s.db.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	must("/v1/chat/completions", "", "{}", 401)
	must("/v1/messages", "", "{}", 401)
	must("/v1/unlisted", "", "{}", 404)
	must("/v1/models", "", "", 401)
	if err := s.Bootstrap(ctx, "ops@example.test", "test-station-123"); err != nil {
		t.Fatal(err)
	}
	otp, _ := totp.GenerateCode(s.seed, time.Now())
	credentials := `{"email":"ops@example.test","password":"test-station-123","code":"` + otp + `"}`
	must("/api/auth/login", "", `{"email":"ops@example.test","password":"test-station-123"}`, 401)
	admin := must("/api/auth/login", "", credentials, 200).Result().Cookies()[0].Value
	must("/api/auth/login", "", credentials, 401)
	// 两名客户分别取得凭证；封闭注册阶段仅通过邀请名单开户。
	register := func(email string) (string, string) {
		must("/api/admin/invite", admin, `{"active":true,"email":"`+email+`"}`, 200)
		var result struct {
			Code   string `json:"local_code"`
			Secret string
		}
		json.Unmarshal(must("/api/auth/code", "", `{"email":"`+email+`"}`, 200).Body.Bytes(), &result)
		creds := `{"email":"` + email + `","password":"client-test-001","code":"` + result.Code + `"}`
		must("/api/auth/register", "", creds, 200)
		cookie := must("/api/auth/login", "", creds, 200).Result().Cookies()[0].Value
		json.Unmarshal(must("/api/account/create", cookie, `{"name":"test"}`, 200).Body.Bytes(), &result)
		if !strings.HasPrefix(result.Secret, "sk-ts-") {
			t.Fatal("密钥生成失败")
		}
		return cookie, result.Secret
	}
	alice, aKey := register("a@example.test")
	bob, bKey := register("b@example.test")
	must("/api/admin/data/users", alice, "", 403)
	must("/api/account/key", bob, `{"id":1,"deleted":true}`, 404)
	for table := range adminQueries {
		must("/api/admin/data/"+table, admin, "", 200)
	}
	for table := range customerQueries {
		must("/api/data/"+table, alice, "", 200)
	}
	priceBody := `{"model":"demo","compact":true,"input":1000000,"cached":250000,"output":2000000,"currency":"CNY","fx":1000000,"contextlimit":2000,"outputlimit":100,"active":true}`
	must("/api/admin/price", admin, priceBody, 200)
	if res := must("/v1/models", aKey, "", 200); strings.Contains(res.Body.String(), "hidden") || !strings.Contains(res.Body.String(), "demo") {
		t.Fatal("目录未按授权过滤")
	}
	issue := `{"amount":2200,"quantity":1,"reference":"order-1"}`
	var codes struct{ Codes []string }
	json.Unmarshal(must("/api/admin/issue", admin, issue, 200).Body.Bytes(), &codes)
	must("/api/admin/issue", admin, issue, 409)
	var wg sync.WaitGroup
	var wins atomic.Int32
	for range 8 {
		wg.Go(func() {
			w := call(h, "/api/account/redeem", alice, `{"code":"`+codes.Codes[0]+`"}`)
			if w.Code == 200 {
				wins.Add(1)
			} else if w.Code != 409 {
				t.Errorf("重复兑换状态 %d", w.Code)
			}
		})
	}
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatal("重复兑换成功")
	}
	// 放宽并发限制使全部 20 路进入资金事务，钱包只够冻结一次。
	exec("UPDATE users SET concurrency=20,rpm=1000; UPDATE settings SET capacity=20,key_concurrency=20")
	const path = "/v1/responses"
	wins.Store(0)
	before := upstreamCalls.Load()
	for range 20 {
		wg.Go(func() {
			w := call(h, path, aKey, `{"model":"demo","input":"test"}`)
			if w.Code == 200 {
				wins.Add(1)
			} else if w.Code != 402 {
				t.Errorf("并发状态 %d", w.Code)
			}
		})
	}
	wg.Wait()
	if wins.Load() != 1 || upstreamCalls.Load() != before+1 {
		t.Fatal("低余额透支或重复调用")
	}
	check("balance=2140 AND held=0 FROM wallets WHERE uid=2")
	check("count(*)=1 FROM wallet_transactions WHERE kind='settled'")
	must("/api/admin/adjust", admin, `{"id":2,"reference":"adjust-A","reason":"test","amount":50000}`, 200)
	must("/api/admin/adjust", admin, `{"id":3,"reference":"adjust-B","reason":"test","amount":50000}`, 200)
	first := must(path, aKey, `{"model":"demo","input":"tools","tools":[{"type":"function","name":"test"}],"prompt_cache_key":"unsafe"}`, 200)
	if first.Header().Get("X-Routerapi-Request-Id") != "" {
		t.Fatal("上游编号泄漏")
	}
	var reply struct{ ID string }
	json.Unmarshal(first.Body.Bytes(), &reply)
	next := `{"model":"demo","input":"next","previous_response_id":"` + reply.ID + `"}`
	must(path, bKey, next, 409)
	must(path, aKey, next, 200)
	must(path, bKey, `{"model":"demo","input":"other"}`, 200)
	n := 0
	sessions.Range(func(_, _ any) bool { n++; return true })
	if n != 2 {
		t.Fatalf("会话空间数量 %d", n)
	}
	must(path, aKey, `{"model":"demo","input":[{"type":"item_reference","id":"xx"}]}`, 400)
	must(path, aKey, `{"model":"demo","input":"test","tools":[{"type":"web_search"}]}`, 400)
	must(path+"/compact", aKey, `{"model":"demo","input":[]}`, 200)
	// zstd 内容解压后，模拟上游把终止事件拆成多个 data 行与 TCP 分片。
	encoder, _ := zstd.NewWriter(nil)
	z := encoder.EncodeAll([]byte(`{"model":"demo","input":"sse","stream":true}`), nil)
	encoder.Close()
	req := httptest.NewRequest("POST", path, bytes.NewReader(z))
	req.Header.Set("Content-Encoding", "zstd")
	req.Header.Set("Authorization", "Bearer "+aKey)
	stream := httptest.NewRecorder()
	h.ServeHTTP(stream, req)
	if stream.Code != 200 || !stream.Flushed || !strings.Contains(stream.Body.String(), "response.completed") {
		t.Fatal("流式响应不完整")
	}
	id := stream.Header().Get("X-Request-Id")
	check("state='settled' AND fee=60 AND upstream_id='internal-id' FROM requests WHERE id=$1", id)
	for range 4 {
		wg.Go(func() {
			if err := s.finish(ctx, id, outcome{meter: &usage{1, 0, 2}}, 0); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	check("count(*)=1 FROM wallet_transactions WHERE reference=$1 AND kind='settled'", id)
	refund := fmt.Sprintf(`{"id":2,"amount":60,"reference":"%s","reason":"service"}`, id)
	must("/api/admin/refund", admin, refund, 200)
	must("/api/admin/refund", admin, refund, 409)
	before = upstreamCalls.Load()
	retry := must(path, aKey, `{"model":"demo","input":"429"}`, 429)
	if upstreamCalls.Load() != before+1 || retry.Header().Get("Retry-After") != "4" {
		t.Fatal("限流请求触发重发或丢失等待时间")
	}
	check("state='released' FROM requests WHERE id=$1", retry.Header().Get("X-Request-Id"))
	missing := must(path, aKey, `{"model":"demo","input":"missing"}`, 200).Header().Get("X-Request-Id")
	must("/api/admin/price", admin, strings.Replace(priceBody, "1000000", "3000000", 1), 200)
	must("/api/admin/resolve", admin, `{"reference":"`+missing+`","input":100,"cached":80,"output":10}`, 200)
	check("fee=60 AND price_id=1 FROM requests WHERE id=$1", missing)
	interrupted := must(path, aKey, `{"model":"demo","input":"break","stream":true}`, 200)
	if !strings.Contains(interrupted.Body.String(), "incomplete_stream") {
		t.Error("缺少断流错误")
	}
	// 主动取消不能让已经发出的推理直接解冻；独立的结算上下文应记录 499。
	abort, cancel := context.WithCancel(ctx)
	defer cancel()
	req = httptest.NewRequestWithContext(abort, "POST", path, strings.NewReader(`{"model":"demo","input":"cancel","stream":true}`))
	req.Header.Set("Authorization", "Bearer "+aKey)
	w := httptest.NewRecorder()
	wg.Go(func() { h.ServeHTTP(w, req) })
	select {
	case <-cancelled:
		cancel()
	case <-time.After(4 * time.Second):
		cancel()
		t.Fatal("上游未收到取消测试")
	}
	wg.Wait()
	check("status=499 AND state='review' FROM requests WHERE id=$1", w.Header().Get("X-Request-Id"))
	// 模拟进程在冻结后退出和任务重启。通过回拨测试记录创建时间跨过恢复窗口。
	exec("UPDATE requests SET state='pending',created=now()-interval '31 minutes' WHERE state='review'")
	for range 2 {
		if err := s.recoverHolds(ctx); err != nil {
			t.Fatal(err)
		}
	}
	check("count(*)=2 FROM requests WHERE state='loss'")
	check("bool_and(held=0) FROM wallets")
	check("bool_and(held=0) FROM api_keys")
	check("balance=(SELECT sum(amount) FROM wallet_transactions WHERE uid=2) FROM wallets WHERE uid=2")
	// 日核对既要发现故障，又不能自动修改资金。故意在临时库制造一微元不平衡并还原。
	if count, err := s.checkWallets(ctx, 0); count != 0 || err != nil {
		t.Fatalf("正常钱包误报 %v %v", count, err)
	}
	exec("UPDATE wallets SET balance=balance+1 WHERE uid=2")
	if count, err := s.checkWallets(ctx, 0); count != 1 || err != nil {
		t.Fatalf("未发现账差 %v %v", count, err)
	}
	exec("UPDATE wallets SET balance=balance-1 WHERE uid=2")
	must("/api/admin/check", admin, "{}", 200)
	// Redis 不可用不得继续发出新请求。
	before = upstreamCalls.Load()
	s.cache.Close()
	must(path, aKey, `{"model":"demo","input":"test"}`, 503)
	if upstreamCalls.Load() != before {
		t.Fatal("限流失效后发生付费请求")
	}
}
