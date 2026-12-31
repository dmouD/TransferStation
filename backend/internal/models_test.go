// 通过两个模拟客户验证模型授权、预扣竞态和用量分组，所有请求只连接临时库和本机上游。
package station

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

// TestModelScope 建立两个同价型号，其中一个仅能通过更改权限调用。拒绝路径不得使用资金或触发推理。
func TestModelScope(t *testing.T) {
	var sent atomic.Int32
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			io.WriteString(w, `{"data":[{"id":"alpha"},{"id":"beta"},{"id":"internal"}]}`)
			return
		}
		sent.Add(1)
		io.WriteString(w, `{"id":"sample","status":"completed","usage":{"input_tokens":100,"output_tokens":10,"input_tokens_details":{"cached_tokens":80}}}`)
	})
	ctx := context.Background()
	h := s.API()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := s.db.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO users(email,password) VALUES('one@example.test','disabled'),('two@example.test','disabled');
 INSERT INTO wallets(uid,balance) VALUES(1,50000),(2,50000);
 INSERT INTO models VALUES('alpha',true),('beta',true);
 INSERT INTO channel_models SELECT 'router',model FROM models;
 INSERT INTO model_prices(model,input,cached,output,buy_input,buy_cached,buy_output,currency,fx,context_limit,output_limit,compact)
 SELECT model,1000000,250000,2000000,0,0,0,'CNY',1000000,2000,100,true FROM models`)
	exec("INSERT INTO sessions VALUES($1,1,now()+interval '1 hour'),($2,2,now()+interval '1 hour')", s.digest("session", "one"), s.digest("session", "two"))
	must := func(path, auth, body string, want int) string {
		t.Helper()
		rec := call(h, path, auth, body)
		if rec.Code != want {
			t.Fatalf("%s 期望 %d，得到 %d", path, want, rec.Code)
		}
		return rec.Body.String()
	}
	const create = "/api/account/create"
	const scope = "/api/account/key-models"
	const responses = "/v1/responses"
	const alpha = `{"model":"alpha","input":"test"}`
	const beta = `{"model":"beta","input":"test"}`
	for _, raw := range []string{`null`, `["alpha","alpha"]`, `["missing"]`, `[""]`, `["bad id"]`} {
		must(create, "one", `{"name":"test","models":`+raw+`}`, 400)
	}
	var key struct{ Secret string }
	if err := json.Unmarshal([]byte(must(create, "one", `{"name":"project","models":["alpha"]}`, 200)), &key); err != nil || key.Secret == "" {
		t.Fatal("未创建项目密钥")
	}
	for _, raw := range []string{`{"id":1}`, `{"id":1,"models":null}`, `{"id":1,"models":["missing"]}`} {
		must(scope, "one", raw, 400)
	}
	must(scope, "two", `{"id":1,"models":[]}`, 404)
	must("/api/account/key", "one", `{"id":1,"models":[]}`, 400)
	must("/api/account/key", "one", `{"id":1,"active":true,"quota":45000}`, 200)
	list := must("/v1/models", key.Secret, "", 200)
	if !strings.Contains(list, "alpha") || strings.Contains(list, "beta") || strings.Contains(list, "internal") {
		t.Fatal("授权目录错误")
	}
	for _, path := range []string{responses, responses + "/compact"} {
		must(path, key.Secret, beta, 403)
	}
	// 模拟 identify 已读出 alpha 后，另一窗口改为 beta。预扣必须依据当前数据库行撤销旧授权。
	must(scope, "one", `{"id":1,"models":["beta"]}`, 200)
	err := s.reserve(ctx, identity{uid: 1, key: 1, multiplier: 10000, models: []string{"alpha"}}, "stale", "alpha", responses, price{ID: 1, Input: 1000000, Output: 2000000, ContextLimit: 2000}, 100)
	var f fault
	if !errors.As(err, &f) || f.status != 403 {
		t.Fatalf("旧授权预扣应被拒绝，得到 %v", err)
	}
	var clean bool
	if err := s.db.QueryRow(ctx, `SELECT NOT EXISTS(SELECT FROM requests) AND NOT EXISTS(SELECT FROM wallet_transactions)
 AND (SELECT held=0 AND balance=50000 FROM wallets WHERE uid=1) AND (SELECT held=0 AND spent=0 FROM api_keys WHERE id=1)`).Scan(&clean); err != nil || !clean || sent.Load() != 0 {
		t.Fatalf("拒绝后存在资金或网络副作用 %v", err)
	}
	must(responses, key.Secret, alpha, 403)
	must(responses, key.Secret, beta, 200)
	exec("UPDATE models SET active=false WHERE model='beta'")
	must(scope, "one", `{"id":1,"models":["alpha","beta"]}`, 200)
	must(responses, key.Secret, beta, 404)
	must(scope, "one", `{"id":1,"models":[]}`, 200)
	must(responses, key.Secret, alpha, 200)
	// 一个调用在前一天，今天的汇总和明细均不得算入。其他客户不能通过指定密钥 ID 获取数据。
	exec("UPDATE requests SET created=current_date-1 WHERE model='beta'")
	must("/api/usage", "", "", 401)
	must("/api/usage?days=60", "one", "", 400)
	must("/api/usage?group=uid", "one", "", 400)
	must("/api/data/requests?days=0", "one", "", 400)
	must("/api/data/requests?key=-1", "one", "", 400)
	for _, path := range []string{"/api/usage?group=key", "/api/data/requests?key=1"} {
		if !strings.Contains(must(path, "two", "", 200), `"items":[]`) {
			t.Fatal("跨用户读取用量")
		}
	}
	today := must("/api/usage?group=model&days=1", "one", "", 200)
	if strings.Contains(today, "beta") || !strings.Contains(today, `"fee":"60"`) || !strings.Contains(today, `"cached":"80"`) {
		t.Errorf("今日用量不符 %s", today)
	}
	week := must("/api/usage?group=key&days=7", "one", "", 200)
	if !strings.Contains(week, `"fee":"120"`) || !strings.Contains(week, `"completed":2`) || !strings.Contains(week, `"label":"project"`) {
		t.Errorf("按项目统计不符 %s", week)
	}
	detail := must("/api/data/requests?model=beta&days=7&key=1&q=beta", "one", "", 200)
	if !strings.Contains(detail, "beta") || strings.Contains(detail, "alpha") {
		t.Error("明细精确筛选与搜索不符")
	}
	if !strings.Contains(must("/api/data/requests?model=beta&days=1", "one", "", 200), `"items":[]`) {
		t.Error("跨天明细未过滤")
	}
}
