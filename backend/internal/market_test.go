// 商家比价用两个回环工作空间替身验证。只记录受控测试商家编号与次数，不留请求正文或凭据。
package station

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestProviderCredentials 防止配置不完整时误用默认池，重复 JSON 键也必须报错。
func TestProviderCredentials(t *testing.T) {
	for _, raw := range []string{"", "  ", "{}", `{"one":"rp-one","two":"rp-two"}`} {
		keys, err := providerCredentials(raw, "rp-default")
		if err != nil || keys == nil {
			t.Fatal("合法配置未通过", err)
		}
	}
	for _, raw := range []string{"null", "[]", "{", `{"bad id":"rp-x"}`, `{"station":"rp-x"}`, `{"one":"sk-ts-x"}`, `{"one":"rp-x\n"}`, `{"one":"rp-default"}`, `{"one":"rp-x","two":"rp-x"}`, `{"one":"rp-x","one":"rp-y"}`, `{"one":"rp-x"}{}`} {
		if _, err := providerCredentials(raw, "rp-default"); err == nil || strings.Contains(err.Error(), "rp-") {
			t.Fatal("无效配置应被拒绝并隐藏凭据")
		}
	}
	tooMany := map[string]string{}
	for i := range 17 {
		tooMany[fmt.Sprintf("p%d", i)] = fmt.Sprintf("rp-%d", i)
	}
	raw, _ := json.Marshal(tooMany)
	if _, err := providerCredentials(string(raw), "rp-default"); err == nil {
		t.Fatal("未限制商家目录查询数量")
	}
}

// TestMerchantPricing 用相交的输入和输出价格模拟短、长两种请求。所有拒绝路径都要核对
// 工作空间授权、冻结与实际发送次数。模拟上游等待期间可以退订或发布新价，已冻结的费用必须按旧价结算。
func TestMerchantPricing(t *testing.T) {
	var posts, lookups atomic.Int32
	var northMissing, broken, invalidItem, reject, block, duplicateID atomic.Bool
	var sessions sync.Map
	arrived, release := make(chan struct{}, 1), make(chan struct{})
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		provider := map[string]string{"Bearer rp-mock": "station", "Bearer rp-north": "north", "Bearer rp-south": "south"}[r.Header.Get("Authorization")]
		if provider == "" || r.Header.Get("X-Routerapi-Profile") != "" || r.Header.Get("Cookie") != "" {
			t.Error("授权来源或上游头部错误")
			w.WriteHeader(403)
			return
		}
		if r.Method == "GET" {
			lookups.Add(1)
			if broken.Load() {
				io.WriteString(w, `{}`)
				return
			}
			if invalidItem.Load() && provider == "north" {
				io.WriteString(w, `{"data":[{}]}`)
				return
			}
			if provider == "north" && northMissing.Load() {
				io.WriteString(w, `{"data":[]}`)
				return
			}
			io.WriteString(w, `{"data":[{"id":"demo"},{"id":"hidden"}]}`)
			return
		}
		n := posts.Add(1)
		// 客户使用相同 Session-Id，不同商家不得获得相同的映射值。
		session := r.Header.Get("Session-Id")
		if session == "" || session == "shared-conversation" {
			t.Error("未隔离客户会话标识")
		}
		if previous, loaded := sessions.LoadOrStore(session, provider); loaded && previous != provider {
			t.Error("不同商家复用了客户会话标识")
		}
		if block.Load() {
			arrived <- struct{}{}
			select {
			case <-release:
			case <-time.After(6 * time.Second):
				t.Error("上游等待期间数据库操作未能完成")
			}
		}
		if reject.Load() {
			w.WriteHeader(429)
			return
		}
		if duplicateID.Load() {
			io.WriteString(w, `{"id":"resp_north_1","status":"completed","usage":{"input_tokens":100,"output_tokens":10}}`)
			return
		}
		fmt.Fprintf(w, `{"id":"resp_%s_%d","status":"completed","usage":{"input_tokens":100,"output_tokens":10,"input_tokens_details":{"cached_tokens":80}}}`, provider, n)
	})
	s.providerKeys = map[string]string{"north": "rp-north", "south": "rp-south"}
	h := s.API()
	ctx := context.Background()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := s.db.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	check := func(q string, args ...any) {
		t.Helper()
		var ok bool
		if err := s.db.QueryRow(ctx, "SELECT "+q, args...).Scan(&ok); err != nil || !ok {
			t.Fatalf("商家不变量失败 %s，错误 %v", q, err)
		}
	}
	must := func(path, auth, body string, status int) *httptest.ResponseRecorder {
		t.Helper()
		w := call(h, path, auth, body)
		if w.Code != status {
			t.Fatalf("%s 期望 %d，实际 %d", path, status, w.Code)
		}
		if strings.Contains(w.Body.String(), "rp-") {
			t.Fatal("响应中泄露了工作空间密钥")
		}
		return w
	}
	exec(`INSERT INTO users(email,password,admin,rpm) VALUES('op@test.example','disabled',true,500),('a@test.example','disabled',false,500),('b@test.example','disabled',false,500);
 INSERT INTO wallets(uid,balance) VALUES(1,0),(2,500000),(3,500000)`)
	for i, name := range []string{"op", "alice", "bob"} {
		exec("INSERT INTO sessions VALUES($1,$2,now()+interval '1 hour')", s.digest("session", name), i+1)
	}
	const provider = "/api/admin/provider"
	const sub = "/api/subscriptions"
	const offer = "/api/admin/offer"
	const market = "/api/market"
	const models = "/v1/models"
	const responses = "/v1/responses"
	const short = `{"model":"demo","input":"test","max_output_tokens":100}`
	const long = `{"model":"demo","input":"test"}`
	const follow = `{"model":"demo","input":"test","previous_response_id":"resp_north_1"}`
	const base = `{"model":"demo","input":8000000,"cached":8000000,"output":9000000,"currency":"CNY","fx":1000000,"contextlimit":2000,"outputlimit":1000,"compact":true,"active":true}`
	const north = `{"provider":"north","name":"北方","active":true}`
	const northSub = `{"provider":"north","subscribed":true}`
	const southSub = `{"provider":"south","subscribed":true}`
	const cancel = `{"provider":"north","subscribed":false}`
	const cheapInput = `{"provider":"north","model":"demo","input":1000000,"cached":250000,"output":10000000,"currency":"CNY","fx":1000000,"buyinput":500000,"buycached":250000,"buyoutput":1000000,"compact":true,"active":true,"contextlimit":1,"outputlimit":1}`
	const cheapOutput = `{"provider":"south","model":"demo","input":2000000,"cached":500000,"output":1000000,"currency":"CNY","fx":1000000,"compact":false,"active":true}`
	must(market, "", "", 401)
	must("/api/admin/market", "alice", "", 403)
	must(provider, "alice", north, 403)
	must(provider, "op", `{"provider":"stranger","name":"未知","active":true}`, 409)
	must(provider, "op", north, 200)
	must(provider, "op", `{"provider":"south","name":"南方","active":true}`, 200)
	must(offer, "op", cheapInput, 409)
	must("/api/admin/price", "op", base, 200)
	must("/api/admin/price", "op", cheapOutput, 400)
	must(offer, "op", base, 400)
	must(offer, "op", cheapInput, 200)
	must(offer, "op", cheapOutput, 200)
	must("/api/admin/market", "op", "", 200)
	must("/api/admin/health", "op", `{"provider":"north"}`, 200)
	must("/api/admin/health", "op", `{"provider":"missing"}`, 409)
	check("(SELECT count(*)=2 FROM sellable_offers WHERE context_limit=2000 AND output_limit=1000)")
	check("(SELECT count(*)=4 FROM audit_logs WHERE action IN ('provider','offer'))")
	if page := must("/api/public", "", "", 200).Body.String(); !strings.Contains(page, `"input":8000000`) || strings.Contains(page, "provider") {
		t.Fatal("商家版本污染了标准公开价")
	}
	if data := must(market, "alice", "", 200).Body.String(); strings.Contains(data, "buy_") || strings.Contains(data, `"fx"`) || !strings.Contains(data, "北方") {
		t.Fatal("商家目录包含采购信息或遗漏在售商家")
	}
	must(sub, "alice", `{"provider":"north"}`, 400)
	must(sub, "alice", `{"provider":"north","subscribed":true,"uid":3}`, 400)
	must(sub, "alice", `{"provider":"unconfigured","subscribed":true}`, 409)
	create := func(who string, auto bool) string {
		t.Helper()
		var result struct{ Secret string }
		w := must("/api/account/create", who, fmt.Sprintf(`{"name":"app","market":%t,"models":["demo"]}`, auto), 200)
		if json.Unmarshal(w.Body.Bytes(), &result) != nil || result.Secret == "" {
			t.Fatal("创建密钥失败")
		}
		return result.Secret
	}
	key, standard, other := create("alice", true), create("alice", false), create("bob", true)
	if !strings.Contains(must(models, key, "", 200).Body.String(), `"data":[]`) {
		t.Fatal("空订阅不应获得平台目录")
	}
	must(responses, key, short, 404)
	must(sub, "alice", northSub, 200)
	must(sub, "alice", northSub, 200)
	must(sub, "alice", southSub, 200)
	must(sub, "bob", cancel, 200)
	must(responses, other, short, 404)
	must(responses, key, `{"model":"demo","provider":"south"}`, 400)
	must(responses, key, `{"model":"hidden"}`, 403)
	if posts.Load() != 0 || lookups.Load() != 1 {
		t.Fatal("拒绝请求时仍访问了上游")
	}
	check("(SELECT count(*)=2 FROM provider_subscriptions WHERE uid=2) AND NOT EXISTS(SELECT FROM wallet_transactions)")
	list := must(models, key, "", 200)
	if list.Header().Get("X-Station-Pricing") != "market" || strings.Count(list.Body.String(), "demo") != 1 || strings.Contains(list.Body.String(), "hidden") {
		t.Fatal("自动比价目录没有按订阅去重过滤")
	}
	// 工作区核对与网关共用比价规则，不接收用户编号、采购价格或请求内容，也不产生冻结。
	const preview = "/api/market/compare"
	const previewBody = `{"model":"demo","output":100}`
	must(preview, "", previewBody, 401)
	must(preview, "bob", previewBody, 404)
	must(preview, "alice", `{"model":"demo","output":100,"uid":3}`, 400)
	must(preview, "alice", `{"model":"demo","output":0}`, 400)
	must(preview, "alice", `{"model":"demo","output":100,"compact":true}`, 409)
	if data := must(preview, "alice", previewBody, 200).Body.String(); !strings.Contains(data, `"provider":"north"`) || !strings.Contains(data, `"maximum":3000`) || strings.Contains(data, "buy_") {
		t.Fatal("免费核对结果错误")
	}
	check("NOT EXISTS(SELECT FROM wallet_transactions) AND NOT EXISTS(SELECT FROM requests)")
	if posts.Load() != 0 {
		t.Fatal("免费核对发出了付费调用")
	}
	// 短输出北方预留 3000 微元，南方 4100。长输出分别为 12000 和 5000，胜者互换。
	winner := func(path, body, id string) *httptest.ResponseRecorder {
		t.Helper()
		w := must(path, key, body, 200)
		if w.Header().Get("X-Station-Provider") != id || w.Header().Get("X-Station-Price-Id") == "" || !strings.Contains(w.Body.String(), "resp_"+id+"_") {
			t.Fatalf("报价或实际授权商家错误，期望 %s", id)
		}
		return w
	}
	one := winner(responses, short, "north")
	check("(SELECT r.fee=140 AND r.cost=40 AND b.amount=3000 AND p.provider='north' FROM requests r JOIN billing_reservations b ON b.request_id=r.id JOIN model_prices p ON p.id=r.price_id WHERE r.id=$1)", one.Header().Get("X-Request-Id"))
	winner(responses, long, "south")
	winner(responses+"/compact", long, "north")
	winner(responses, follow, "north")
	must(responses, other, follow, 409)
	must(responses, standard, follow, 409)
	if !strings.Contains(must(responses, standard, long, 200).Body.String(), "resp_station_") {
		t.Fatal("旧密钥被订阅影响")
	}
	if !strings.Contains(must("/api/usage?group=provider", "alice", "", 200).Body.String(), `"value":"south"`) {
		t.Fatal("用量缺少商家分组")
	}
	if details := must("/api/data/requests?provider=north", "alice", "", 200).Body.String(); strings.Contains(details, "south") || !strings.Contains(details, `"provider":"north"`) {
		t.Fatal("商家明细筛选失败")
	}
	must("/api/data/requests?provider=invalid%20id", "alice", "", 400)
	must(sub, "alice", cancel, 200)
	must(responses, key, follow, 409)
	winner(responses, short, "south")
	must(sub, "alice", northSub, 200)
	northMissing.Store(true)
	if data := must(preview, "alice", previewBody, 200).Body.String(); !strings.Contains(data, `"provider":"south"`) {
		t.Fatal("免费核对未剔除缺失型号的商家")
	}
	winner(responses, short, "south")
	northMissing.Store(false)
	broken.Store(true)
	n := posts.Load()
	must(responses, key, short, 502)
	must(models, key, "", 502)
	broken.Store(false)
	invalidItem.Store(true)
	must(responses, key, short, 502)
	invalidItem.Store(false)
	reject.Store(true)
	must(responses, key, short, 429)
	reject.Store(false)
	if posts.Load() != n+1 {
		t.Fatal("目录异常或上游拒绝后重复发送了付费推理")
	}
	check("(SELECT held=0 FROM wallets WHERE uid=2) AND (SELECT count(*)=1 FROM requests WHERE state='released')")

	// 模拟目录查询后、预扣前的退订、换模式和改价。即使钱包已经临时冻结，事务也必须全部回滚。
	k := identity{uid: 2, key: 1, market: true, multiplier: 10000}
	old, err := s.bestOffer(ctx, k, "demo", "", 100, false)
	if err != nil {
		t.Fatal(err)
	}
	stale := func(status int) {
		t.Helper()
		var f fault
		err := s.reserve(ctx, k, "stale", "demo", responses, old, 100)
		if !errors.As(err, &f) || f.status != status {
			t.Fatalf("失效的比价快照应返回 %d，实际 %v", status, err)
		}
		check("NOT EXISTS(SELECT FROM wallet_transactions WHERE reference='stale') AND NOT EXISTS(SELECT FROM requests WHERE id='stale') AND (SELECT held=0 FROM wallets WHERE uid=2)")
	}
	must(sub, "alice", cancel, 200)
	stale(409)
	must(sub, "alice", northSub, 200)
	const scope = "/api/account/key-models"
	must(scope, "bob", `{"id":1,"models":[],"market":false}`, 404)
	must(scope, "alice", `{"id":1,"models":[],"market":false}`, 200)
	stale(403)
	must(scope, "alice", `{"id":1,"models":["demo"],"market":true}`, 200)
	must(scope, "alice", `{"id":1,"models":["demo"]}`, 200)
	// 切换两次模式后须重新读取密钥版本，不能凭外观相同的旧权限预扣。
	stale(403)
	if err := s.db.QueryRow(ctx, "SELECT routing_revision FROM api_keys WHERE id=1").Scan(&k.revision); err != nil {
		t.Fatal(err)
	}
	must(offer, "op", strings.Replace(cheapInput, `"active":true`, `"active":false`, 1), 200)
	stale(409)
	winner(responses, short, "south")
	must(offer, "op", cheapInput, 200)
	stale(409)
	must(provider, "op", strings.Replace(north, "true", "false", 1), 200)
	must(sub, "alice", northSub, 409)
	if !strings.Contains(must(market, "alice", "", 200).Body.String(), "北方") || strings.Contains(must(market, "bob", "", 200).Body.String(), "北方") {
		t.Fatal("暂停的商家只应向原订阅者保留退订入口")
	}
	must(sub, "alice", cancel, 200)
	must(sub, "alice", cancel, 200)
	must(provider, "op", north, 200)
	must(sub, "alice", northSub, 200)

	// 并列时按编号稳定选择。模拟一次发出后改价和退订，账单必须锁定在改价前。
	must(offer, "op", strings.Replace(cheapInput, "north", "south", 1), 200)
	winner(responses, short, "north")
	block.Store(true)
	reply := make(chan *httptest.ResponseRecorder, 1)
	go func() { reply <- call(h, responses, key, short) }()
	select {
	case <-arrived:
	case <-time.After(4 * time.Second):
		t.Fatal("请求没有发出")
	}
	check("(SELECT held=3000 FROM wallets WHERE uid=2)")
	must(offer, "op", strings.Replace(cheapInput, `"input":1000000`, `"input":4000000`, 1), 200)
	must(sub, "alice", cancel, 200)
	close(release)
	w := <-reply
	block.Store(false)
	if w.Code != 200 {
		t.Fatal("在途请求未完成")
	}
	check("(SELECT r.fee=140 AND r.cost=40 AND p.input=1000000 AND p.provider='north' FROM requests r JOIN model_prices p ON p.id=r.price_id WHERE r.id=$1)", w.Header().Get("X-Request-Id"))
	check("(SELECT held=0 AND balance=500000-(SELECT sum(fee) FROM requests WHERE uid=2) FROM wallets WHERE uid=2)")
	// 退订且发布新价后，客户账单仍应显示旧价和原始预留，采购成本只允许在管理端查看。
	detail := must("/api/data/requests?q="+w.Header().Get("X-Request-Id"), "alice", "", 200).Body.String()
	if !strings.Contains(detail, `"price_input":1000000`) || !strings.Contains(detail, `"reserved":3000`) || strings.Contains(detail, "buy_") || strings.Contains(detail, `"cost"`) {
		t.Fatal("历史账单未锁定原始报价或泄露了采购信息")
	}
	must(sub, "alice", northSub, 200)
	winner(responses, short, "south")
	// 两家返回同一响应编号时，即使客户相同也应注销旧归属，禁止在任一商家续聊。
	duplicateID.Store(true)
	must(responses, key, short, 200)
	duplicateID.Store(false)
	check("(SELECT uid IS NULL FROM response_bindings WHERE digest=$1)", s.digest("response", "resp_north_1"))
	must(responses, key, follow, 409)
	// 标准型号修改上限后，旧报价全部失效，不允许按过小的上限比价。
	must("/api/admin/price", "op", strings.Replace(base, "2000", "3000", 1), 200)
	must(responses, key, short, 404)
	check("NOT EXISTS(SELECT FROM sellable_offers)")
	must(offer, "op", cheapOutput, 200)
	winner(responses, short, "south")
	// 部署删除商家映射后仍可退订，不能静默使用默认工作空间。
	s.providerKeys = map[string]string{}
	must(responses, key, short, 404)
	must(sub, "alice", cancel, 200)
	must(sub, "alice", `{"provider":"south","subscribed":false}`, 200)
	check("NOT EXISTS(SELECT FROM provider_subscriptions) AND NOT EXISTS(SELECT FROM requests WHERE state='pending')")
}
