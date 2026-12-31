// 独立上游回归只使用回环 HTTP 与临时数据库，覆盖真实授权、预扣、映射、冷却、续聊与账单。
// 同一测试同时保留旧环境授权，用它捕捉任何误回退到 RouterAPI 的行为。
package station

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestWeightAndQuality 按固定种子遍历足够多的会话，验证同级比例、优先级边界与会话稳定性。
// 商家排序独立于线路权重；质量比较须区分零耗时和未知，并在全部缺少数据时回到价格排序。
func TestWeightAndQuality(t *testing.T) {
	list := []upstreamRoute{{ID: "spare", Weight: 1000, Priority: 1}, {ID: "b", Weight: 3}, {ID: "a", Weight: 1}}
	var a int
	for i := range 10000 {
		seed := strconv.Itoa(i)
		order := weightedOrder(list, seed)
		if order[2].ID != "spare" || order[0].ID != weightedOrder(list, seed)[0].ID || order[0].ID == order[1].ID {
			t.Fatal("线路优先级、粘性或去重失败")
		}
		if order[0].ID == "a" {
			a++
		}
	}
	if a < 2300 || a > 2700 {
		t.Fatalf("1:3 权重出现异常偏差，主线命中 %d/10000", a)
	}
	zero, slow := 0, 1500
	makeOffer := func(id string, fee, n int64, bps int, latency *int) rankedOffer {
		return rankedOffer{price: price{Provider: id}, fee: fee, quality: quality{n, bps, latency}}
	}
	offers := []rankedOffer{makeOffer("new", 1, 4, 10000, &zero), makeOffer("slow", 2, 6, 9000, &slow), makeOffer("bad", 3, 8, 8000, &zero), makeOffer("fast", 4, 5, 9000, &zero), makeOffer("unknown", 2, 7, 9000, nil)}
	policy := routingPolicy{Strategy: "quality"}
	if rankOffers(offers, policy, modelRule{}) != "quality" {
		t.Fatal("没有按质量排序")
	}
	for i, id := range []string{"fast", "slow", "unknown", "bad", "new"} {
		if offers[i].price.Provider != id {
			t.Fatalf("质量排序第 %d 项预期 %s，实际 %s", i, id, offers[i].price.Provider)
		}
		offers[i].quality.Samples = 4
	}
	if rankOffers(offers, policy, modelRule{}) != "price" || offers[0].price.Provider != "new" {
		t.Fatal("全部低于五个样本时必须按价格")
	}
	if rankOffers(offers, routingPolicy{Strategy: "priority"}, modelRule{}) != "price" {
		t.Fatal("未指定顺序时应按价格")
	}
}

// TestRoutingValidation 验证不完整对象、重复字段、大小写别名和无效限价都不会隐式清空名单。
func TestRoutingValidation(t *testing.T) {
	const valid = `{"strategy":"priority","providers":["north"],"max_reserve":0,"fallback":false,"rules":[{"model":"a","providers":["north"],"max_input":1,"max_output":0}]}`
	if _, err := decodeRouting([]byte(valid)); err != nil {
		t.Fatal(err)
	}
	for _, b := range []string{"null", "{}", `{"strategy":"price"}`,
		strings.Replace(valid, "priority", "unknown", 1), strings.Replace(valid, `"max_reserve":0`, `"max_reserve":-1`, 1),
		strings.Replace(valid, `"providers":["north"]`, `"providers":["north","north"]`, 1),
		strings.Replace(valid, `"providers":["north"]`, `"providers":null`, 1),
		strings.Replace(valid, `"providers":["north"]`, `"providers":["south"]`, 1),
		strings.Replace(valid, "max_input", "Max_Input", 1), strings.Replace(valid, "false", "true,\"fallback\":false", 1),
		strings.Replace(valid, `"max_output":0`, `"max_output":9000000000000001`, 1)} {
		if _, err := decodeRouting([]byte(b)); err == nil {
			t.Errorf("接受了非法策略 %s", b)
		}
	}
	r := modelRule{Providers: []string{"north"}, MaxInput: 101, MaxOutput: 100}
	if r.permits(price{Provider: "south"}, 10000) || r.permits(price{Provider: "north", Input: 101}, 10001) ||
		!r.permits(price{Provider: "north", Input: 100, Output: 99}, 10001) {
		t.Fatal("单价限制必须含倍率并向上取整")
	}
}

// dispatchFixture 通过正式管理接口准备商家和价格。全部业务数据属于当前临时 schema。
type dispatchFixture struct {
	t *testing.T
	s *Server
	h http.Handler
}

func newDispatchFixture(t *testing.T, handler http.HandlerFunc) *dispatchFixture {
	t.Helper()
	s := routeFixture(t, handler)
	d := &dispatchFixture{t, s, s.API()}
	d.exec(`INSERT INTO wallets(uid,balance) VALUES(802,9000000);
 INSERT INTO wallet_transactions(uid,kind,amount,balance,held,reference) VALUES(802,'adjust',9000000,9000000,0,'fixture')`)
	d.must("/api/admin/price", "route-op", `{"model":"demo","input":1000000,"cached":250000,"output":2000000,"currency":"CNY","fx":1000000,"contextlimit":2000,"outputlimit":100,"compact":true,"active":true}`, 200)
	return d
}

func (d *dispatchFixture) exec(q string, args ...any) {
	d.t.Helper()
	if _, err := d.s.db.Exec(context.Background(), q, args...); err != nil {
		d.t.Fatal(err)
	}
}
func (d *dispatchFixture) check(expr string, args ...any) {
	d.t.Helper()
	var ok bool
	if err := d.s.db.QueryRow(context.Background(), "SELECT "+expr, args...).Scan(&ok); err != nil || !ok {
		d.t.Fatalf("路由不变量未满足 %s，错误 %v", expr, err)
	}
}
func (d *dispatchFixture) must(path, auth, body string, want int) *httptest.ResponseRecorder {
	d.t.Helper()
	w := call(d.h, path, auth, body)
	if w.Code != want {
		d.t.Fatalf("请求 %s 期望状态 %d，实际 %d", path, want, w.Code)
	}
	return w
}

// route 通过管理接口新增或编辑线路。公开 demo 统一映射到实际授权的 vendor/v1。
func (d *dispatchFixture) route(id, provider, origin, key string, priority, revision int, active bool) {
	d.t.Helper()
	d.must("/api/admin/routes", "route-op", fmt.Sprintf(`{"id":%q,"provider":%q,"origin":%q,"key":%q,
 "priority":%d,"weight":1,"active":%t,"compact":true,"revision":%d,"models":["demo"],"model_map":{"demo":"vendor/v1"}}`, id, provider, origin, key, priority, active, revision), 200)
}
func (d *dispatchFixture) key(market bool, rule string) string {
	d.t.Helper()
	var result struct{ Secret string }
	data := fmt.Sprintf(`{"name":"demo","market":%t,"models":["demo"]`, market)
	if rule != "" {
		data += `,"routing":` + rule
	}
	w := d.must("/api/account/create", "route-reader", data+"}", 200)
	if json.Unmarshal(w.Body.Bytes(), &result) != nil || result.Secret == "" {
		d.t.Fatal("未取得测试密钥")
	}
	return result.Secret
}

// TestIndependentDispatch 跨两个真实回环源验证直连。即便标准池覆盖了旧配置，所有目录、请求、缓存与诊断标识
// 仍必须使用正确源；备用线路只可接手尚未发送的请求，前序绑定不得跟随故障转移或换钥。
func TestIndependentDispatch(t *testing.T) {
	var firstGets, firstPosts, backPosts atomic.Int32
	var broken, limit, wait atomic.Bool
	var primarySession, backupSession atomic.Value
	started, release := make(chan struct{}, 1), make(chan struct{})
	handler := func(primary bool) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			auth := r.Header.Get("Authorization")
			if primary && auth != "Bearer sk-main-direct" || !primary && auth != "Bearer sk-back-direct" && auth != "Bearer sk-back-rotated" ||
				r.Header.Get("Cookie") != "" || r.Host == "router.invalid" || r.Header.Get("X-Routerapi-Profile") != "" {
				t.Error("线路未使用对应的授权或泄漏了请求头")
				w.WriteHeader(401)
				return
			}
			if r.Method == "GET" {
				if primary {
					firstGets.Add(1)
				}
				if primary && broken.Load() {
					w.WriteHeader(503)
					return
				}
				io.WriteString(w, `{"data":[{"id":"vendor/v1"},{"id":"hidden"}]}`)
				return
			}
			session := r.Header.Get("Session-Id")
			if session == "" || session == "shared-conversation" {
				t.Error("上游会话隔离失败")
			}
			var body struct {
				Model  string
				Stream bool
			}
			if json.NewDecoder(r.Body).Decode(&body) != nil || body.Model != "vendor/v1" {
				t.Error("未执行模型映射")
			}
			var id string
			if primary {
				primarySession.Store(session)
				id = fmt.Sprintf("first-%d", firstPosts.Add(1))
				if limit.Load() {
					w.WriteHeader(429)
					return
				}
			} else {
				backupSession.Store(session)
				id = fmt.Sprintf("backup-%d", backPosts.Add(1))
			}
			if wait.Load() {
				started <- struct{}{}
				select {
				case <-release:
				case <-r.Context().Done():
					return
				case <-time.After(7 * time.Second):
					t.Error("在途轮换被数据库锁阻塞")
					return
				}
			}
			w.Header().Set("X-Request-Id", "upstream-diag")
			reply := fmt.Sprintf(`{"id":%q,"status":"completed","model":"vendor/v1","output":[{"text":"vendor/v1"}],"usage":{"input_tokens":100,"output_tokens":10}}`, id)
			if body.Stream {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprintf(w, "event: response.completed\r\ndata: {\"type\":\"response.completed\",\r\ndata: \"response\":%s}\r\n\r\n", reply)
			} else {
				io.WriteString(w, reply)
			}
		}
	}
	d := newDispatchFixture(t, handler(true))
	s := d.s
	s.host = "router.invalid"
	other := httptest.NewServer(handler(false))
	defer other.Close()
	t.Setenv("UPSTREAM_ALLOWED_ORIGINS", fmt.Sprintf(`[%q,%q]`, s.router, other.URL))
	if err := s.loadRouteConfig(context.Background()); err != nil {
		t.Fatal(err)
	}
	d.route("core", "station", s.router, "sk-main-direct", 0, 0, true)
	d.route("spare", "station", other.URL, "sk-back-direct", 1, 0, true)
	key := d.key(false, "")
	const path = "/v1/responses"
	const body = `{"model":"demo","input":"test"}`
	const follow = `{"model":"demo","previous_response_id":"backup-1"}`
	w := d.must("/v1/models", key, "", 200)
	if !strings.Contains(w.Body.String(), `"id":"demo"`) || strings.Contains(w.Body.String(), "vendor/") {
		t.Fatal("目录没有屏蔽内部型号")
	}
	w = d.must(path, key, body, 200)
	if w.Header().Get("X-Station-Reason") != "standard" || !strings.Contains(w.Body.String(), `"model":"demo"`) || !strings.Contains(w.Body.String(), `"text":"vendor/v1"`) {
		t.Fatal("不应改写正文或泄漏实际型号")
	}
	d.check("(SELECT route_id='core' AND route_generation=1 AND route_ok AND fee=120 AND upstream_id='upstream-diag' FROM requests WHERE id=$1)", w.Header().Get("X-Request-Id"))
	broken.Store(true)
	for i := range 3 {
		b := body
		if i == 0 {
			b = `{"model":"demo","stream":true}`
		}
		w = d.must(path, key, b, 200)
		if w.Header().Get("X-Station-Reason") != "fallback" || !strings.Contains(w.Body.String(), `"model":"demo"`) || strings.Contains(w.Body.String(), `"model":"vendor/v1"`) {
			t.Fatal("预检切换或 SSE 映射异常")
		}
	}
	n := firstGets.Load()
	d.check("(SELECT cooldown_until>now() AND catalog_failures=3 FROM route_health WHERE route_id='core')")
	if w := d.must("/v1/models", key, "", 200); w.Header().Get("X-Station-Catalog") != "partial" || !strings.Contains(w.Body.String(), `"id":"demo"`) {
		t.Fatal("主线冷却时应返回备线确认的目录和部分结果提示")
	}
	broken.Store(false)
	d.must(path, key, body, 200)
	d.must(path, key, `{"model":"demo","previous_response_id":"first-1"}`, 409)
	if firstGets.Load() != n || firstPosts.Load() != 1 || backPosts.Load() != 4 || primarySession.Load() == backupSession.Load() {
		t.Fatal("冷却或线路会话隔离失效")
	}
	d.exec("UPDATE route_health SET cooldown_until=now()-interval '1 second'")
	w = d.must(path, key, follow, 200)
	if w.Header().Get("X-Station-Reason") != "bound" || backPosts.Load() != 5 {
		t.Fatal("恢复后续聊应保留原备线")
	}
	// 模拟已预扣请求尚未完成时更换凭据。数据库操作必须能完成，随后旧响应不能在新密钥上续聊。
	wait.Store(true)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- call(d.h, path, key, follow) }()
	select {
	case <-started:
	case <-time.After(4 * time.Second):
		t.Fatal("未发出在途请求")
	}
	d.route("spare", "station", other.URL, "sk-back-rotated", 1, 1, true)
	close(release)
	if (<-done).Code != 200 {
		t.Fatal("换钥影响已预扣的在途请求")
	}
	wait.Store(false)
	d.must(path, key, follow, 409)
	d.must(path, key, `{"model":"demo","previous_response_id":"backup-6"}`, 409)
	// 三次真实 429 均不能重放。三次成功 GET 不应消除连续的 POST 故障。
	limit.Store(true)
	for range 3 {
		d.must(path, key, body, 429)
	}
	if firstPosts.Load() != 4 || backPosts.Load() != 6 {
		t.Fatal("限流后错误重放推理")
	}
	d.must(path+"/compact", key, body, 200)
	if backPosts.Load() != 7 {
		t.Fatal("下一次请求未跳过已冷却的线路")
	}
	d.check("(SELECT count(*)=3 FROM requests WHERE state='released' AND NOT route_ok)")
	d.check("(SELECT held=0 AND balance=9000000-(SELECT sum(fee) FROM requests) FROM wallets WHERE uid=802)")
	admin := d.must("/api/admin/routes", "route-op", "", 200).Body.String()
	if !strings.Contains(admin, `"failures":3`) || !strings.Contains(admin, `"success_bps":2500`) || strings.Contains(admin, "sk-back") {
		t.Fatal("健康统计错误或回显了授权")
	}
	// 客户可见结果和原因，内部线路号及诊断只允许出现在管理端。
	history := d.must("/api/data/requests", "route-reader", "", 200).Body.String()
	if strings.Contains(history, "route_id") || strings.Contains(history, "upstream-diag") || !strings.Contains(history, `"route_reason":"bound"`) {
		t.Fatal("历史账单线路隐私或原因不正确")
	}
	d.route("core", "station", s.router, "", 0, 1, false)
	if w := d.must("/v1/models", key, "", 200); w.Header().Get("X-Station-Catalog") != "" {
		t.Fatal("主动停用的线路不应导致仍然正常的目录被标为不完整")
	}
	d.route("spare", "station", other.URL, "", 1, 2, false)
	d.must(path, key, body, 503)
	if firstPosts.Load()+backPosts.Load() != 11 {
		t.Fatal("全部停用不应触发旧工作空间调用")
	}
}
