// 独立上游运营防护使用虚构授权与回环目录。不接触外网，不执行推理，
// 集成用例只使用 fixture 提供的独立 PostgreSQL schema 和测试 Redis。
package station

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// TestRouteOrigins 校验清单的每一项并统一默认端口。即使站点名大小写不同，也不能登记自身。
func TestRouteOrigins(t *testing.T) {
	s := Server{origin: "https://station.example/", secret: strings.Repeat("a", 32)}
	master := strings.Repeat("cd", 32)
	cfg, err := s.parseRouteConfig(master, `["https://UP.example:443","https://[::1]:8443"]`)
	if err != nil || cfg.aead == nil || !slices.Equal(cfg.origins, []string{"https://up.example", "https://[::1]:8443"}) {
		t.Fatal("有效的允许清单校验失败")
	}
	for _, raw := range []string{
		"null", "{}", `["https://up.example","https://UP.example:443"]`, `["https://STATION.example:443"]`,
		`["https://test:fixture@up.example"]`, `["https://up.example/"]`, `["https://up.example/v1"]`,
		`["https://up.example?"]`, `["https://up.example#"]`, `["https://up.example?secret=fixture"]`,
		`["https://up.example:0"]`, `["https://up.example:65536"]`, `["https://up.example:"]`,
		`["https://up..example"]`, `["http://127.0.0.1:4000"]`, `["http://up.example"]`,
	} {
		if _, err := s.parseRouteConfig(master, raw); err == nil || strings.Contains(err.Error(), "fixture") {
			t.Fatal("拒绝无效上游源时不应返回配置内容")
		}
	}
	for _, bad := range []string{"broken", strings.Repeat("ff", 16), strings.Repeat("61", 32), strings.Repeat("gg", 32)} {
		if _, err := s.parseRouteConfig(bad, ""); err == nil {
			t.Fatal("主密钥长度、字符集或用途隔离错误")
		}
	}
	if cfg, err := s.parseRouteConfig("", ""); err != nil || cfg.aead != nil || len(cfg.origins) != 0 {
		t.Fatal("旧环境授权未保留兼容性")
	}
	if routeOrigin("http://127.0.0.1:4000", true) == "" || routeOrigin("http://localhost:4000", true) != "" || routeOrigin("http://127.0.0.2:4000", true) != "" {
		t.Fatal("本机明文调试只能使用指定回环地址")
	}
}

// TestRouteSealing 只验证标准库接口的正确使用。重复保存的密文不同，且密文绑定原线路、池、源与授权代次。
func TestRouteSealing(t *testing.T) {
	s := Server{}
	cfg, err := s.parseRouteConfig(strings.Repeat("ce", 32), "")
	if err != nil {
		t.Fatal(err)
	}
	r := upstreamRoute{ID: "primary", Provider: "station", Origin: "https://up.example", Key: "fictional-upstream-token", Generation: 1}
	seal := func() []byte { return cfg.aead.Seal(nil, nil, []byte(r.Key), r.routeAAD()) }
	encoded := seal()
	if bytes.Equal(encoded, seal()) || bytes.Contains(encoded, []byte(r.Key)) {
		t.Fatal("每次保存应生成独立随机密文")
	}
	if raw, e := cfg.aead.Open(nil, nil, encoded, r.routeAAD()); e != nil || string(raw) != r.Key {
		t.Fatal("原线路无法解封")
	}
	for _, field := range []string{"id", "provider", "origin", "generation"} {
		changed := r
		switch field {
		case "id":
			changed.ID = "other"
		case "provider":
			changed.Provider = "north"
		case "origin":
			changed.Origin = "https://other.example"
		case "generation":
			changed.Generation++
		}
		if _, err := cfg.aead.Open(nil, nil, encoded, changed.routeAAD()); err == nil {
			t.Errorf("修改 %s 后不应接受原授权", field)
		}
	}
	if raw, _ := json.Marshal(r); bytes.Contains(raw, []byte(r.Key)) {
		t.Fatal("服务端快照不能序列化密钥")
	}
}

// routeFixture 提供管理员与普通客户的会话替身，以及一条获准的回环模拟源。
// 测试主密钥及令牌只作用于当前测试，所有密钥均为虚构内容。
func routeFixture(t *testing.T, handler http.HandlerFunc) *Server {
	t.Helper()
	s := fixture(t, handler)
	ctx := context.Background()
	// 临时 schema 共用测试 Redis，802 的分钟计数会跨用例累加。独立引导与网关用例
	// 使用相同的测试配额，既不清空已有计数，也不让用例执行顺序影响目录查询。
	if _, err := s.db.Exec(ctx, "INSERT INTO users(id,email,password,admin,rpm) VALUES(801,'routes@example.test','disabled',true,1000),(802,'reader@example.test','disabled',false,1000)"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(ctx, "INSERT INTO sessions VALUES($1,801,now()+interval '1 hour'),($2,802,now()+interval '1 hour')", s.digest("session", "route-op"), s.digest("session", "route-reader")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("UPSTREAM_MASTER_KEY", strings.Repeat("9b", 32))
	t.Setenv("UPSTREAM_ALLOWED_ORIGINS", fmt.Sprintf(`[%q,"https://unused.example"]`, s.router))
	if err := s.loadRouteConfig(ctx); err != nil {
		t.Fatal(err)
	}
	return s
}

// TestRouteAdministration 验证新增、换代和旧授权隔离。核对目录时只允许查询已登记线路，
// 不得携带操作人的 Cookie、客户选路头或请求正文。模拟重定向与错误回显不能泄露密钥。
func TestRouteAdministration(t *testing.T) {
	const original = "mock-commercial-credential-A"
	const replacement = "mock-commercial-credential-B"
	var probes atomic.Int32
	var redirect, echo atomic.Bool
	s := routeFixture(t, func(w http.ResponseWriter, r *http.Request) {
		probes.Add(1)
		if r.Method != "GET" || r.URL.Path != "/v1/models" || r.Header.Get("Cookie") != "" || r.Header.Get("X-Routerapi-Profile") != "" {
			t.Error("核对目录时出现非预期路径、请求或头部")
			w.WriteHeader(403)
			return
		}
		if redirect.Load() {
			http.Redirect(w, r, "/unexpected", http.StatusTemporaryRedirect)
			return
		}
		if echo.Load() {
			fmt.Fprintf(w, `{"data":[{"id":%q}]}`, replacement)
			return
		}
		switch r.Header.Get("Authorization") {
		case "Bearer " + original:
			io.WriteString(w, `{"data":[{"id":"vendor/demo"}]}`)
		case "Bearer " + replacement:
			io.WriteString(w, `{"data":[{"id":"vendor/next"}]}`)
		default:
			t.Error("新旧线路用错授权")
			w.WriteHeader(401)
		}
	})
	s.providerKeys = map[string]string{"north": "rp-north-mock"}
	h := s.API()
	ctx := context.Background()
	const endpoint = "/api/admin/routes"
	const probe = endpoint + "/probe"
	const op = "route-op"
	const query = `{"id":"main"}`
	must := func(path, actor, raw string, want int) string {
		t.Helper()
		w := call(h, path, actor, raw)
		if w.Code != want {
			t.Fatalf("%s 期望 %d 实际 %d", path, want, w.Code)
		}
		for _, secret := range []string{original, replacement, "rp-mock", "rp-north-mock", "key_ciphertext", "key_digest"} {
			if strings.Contains(w.Body.String(), secret) {
				t.Fatal("管理接口暴露凭据或密文字段")
			}
		}
		return w.Body.String()
	}
	body := map[string]any{"id": "main", "provider": "station", "origin": s.router, "priority": 0, "weight": 1000, "active": false, "compact": true, "models": []string{"demo"}, "model_map": map[string]string{"demo": "vendor/demo"}, "revision": 0, "key": original}
	format := func() string {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	save := func(revision, generation int) {
		t.Helper()
		var reply struct {
			Ok                   bool
			Revision, Generation int
		}
		if err := json.Unmarshal([]byte(must(endpoint, op, format(), 200)), &reply); err != nil || !reply.Ok || reply.Revision != revision || reply.Generation != generation {
			t.Fatalf("应保存为版本 %d 授权代次 %d", revision, generation)
		}
		body["revision"] = revision
		delete(body, "key")
	}
	snapshot := func() upstreamRoute {
		t.Helper()
		routes, err := s.directRoutes(ctx)
		if err != nil || len(routes) != 1 {
			t.Fatal("数据库线路快照读取失败", err)
		}
		return routes[0]
	}
	verify := func(r upstreamRoute, allowed bool) {
		t.Helper()
		err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error { return s.checkRoute(ctx, tx, r) })
		var f fault
		if allowed && err != nil || !allowed && (!errors.As(err, &f) || f.status != 409) {
			t.Fatalf("预扣校验期望允许=%t 实际错误 %v", allowed, err)
		}
	}
	must(endpoint, "", "", 401)
	must(endpoint, "route-reader", "", 403)
	must(endpoint, "route-reader", format(), 403)
	must(probe, "route-reader", query, 403)
	must(probe, op, query, 404)
	must(probe, op, `{"id":"main","origin":"https://other.example"}`, 400)
	must(endpoint, op, `{"id":"main","host":"other.example"}`, 400)
	must(endpoint, op, strings.Replace(format(), `"demo":"vendor/demo"`, `"demo":"vendor/demo","demo":"other"`, 1), 400)
	for k, values := range map[string][]any{
		"id": {"station", "Upper", "two words"}, "provider": {"", "vendor!"}, "origin": {"https://other.example", s.router + "/v1"},
		"key":      {"", "rp-mock", "rp-north-mock", "sk-ts-customer", "abc\nxyz", "Bearer abc", strings.Repeat("a", 2049)},
		"priority": {nil, -1, 101}, "weight": {nil, 0, 1001}, "active": {nil}, "compact": {nil},
		"models": {nil, []string{"bad id"}, []string{"demo", "demo"}}, "model_map": {nil, map[string]string{"other": "demo"}, map[string]string{"demo": "bad id"}},
	} {
		old := body[k]
		for _, v := range values {
			body[k] = v
			must(endpoint, op, format(), 400)
		}
		body[k] = old
	}
	if probes.Load() != 0 {
		t.Fatal("拒绝配置或权限不足仍触发了上游查询")
	}
	legacy := upstreamRoute{Provider: "station"}
	verify(legacy, true)
	save(1, 1)
	verify(legacy, false)
	verify(upstreamRoute{Provider: "north"}, true)
	first := snapshot()
	verify(first, false)
	if first.Key != original || first.Provider != "station" || first.ModelMap["demo"] != "vendor/demo" {
		t.Fatal("平台线路快照与原始授权不符")
	}
	if data := must(endpoint, op, "", 200); !strings.Contains(data, `"configured":true`) || !strings.Contains(data, `"legacy":["station","north"]`) || !strings.Contains(data, `"generation":1`) {
		t.Fatal("管理接口遗漏独立线路或旧池信息")
	}
	if data := must(probe, op, query, 200); !strings.Contains(data, "vendor/demo") {
		t.Fatal("停用时应可核对原始目录")
	}
	var before []byte
	if err := s.db.QueryRow(ctx, "SELECT key_ciphertext FROM upstream_routes WHERE id='main'").Scan(&before); err != nil || bytes.Contains(before, []byte(original)) {
		t.Fatal("数据库不应保存密钥明文")
	}
	body["origin"] = "https://unused.example"
	must(endpoint, op, format(), 409)
	body["origin"] = s.router
	body["provider"] = "north"
	must(endpoint, op, format(), 409)
	body["provider"] = "station"
	body["active"] = true
	save(2, 1)
	enabled := snapshot()
	verify(enabled, true)
	body["priority"] = 100
	delete(body, "model_map")
	stale := format()
	save(3, 1)
	verify(enabled, false)
	must(endpoint, op, stale, 409)
	if current := snapshot(); current.Key != original || current.ModelMap["demo"] != "vendor/demo" {
		t.Fatal("普通编辑改变了凭据或丢失模型映射")
	}
	body["model_map"] = map[string]string{"demo": "vendor/next"}
	save(4, 2)
	body["key"] = replacement
	save(5, 3)
	if snapshot().Key != replacement {
		t.Fatal("轮换后未使用新授权")
	}
	if data := must(probe, op, query, 200); !strings.Contains(data, "vendor/next") {
		t.Fatal("轮换后目录授权不正确")
	}
	redirect.Store(true)
	must(probe, op, query, 502)
	redirect.Store(false)
	echo.Store(true)
	must(probe, op, query, 502)
	if probes.Load() != 4 {
		t.Fatal("探测发生了重放或跟随重定向")
	}
	var clean bool
	if err := s.db.QueryRow(ctx, `SELECT count(*)=9 AND bool_and(actor=801 AND position($1 in target)=0 AND position($2 in target)=0)
 AND NOT EXISTS(SELECT FROM requests) AND NOT EXISTS(SELECT FROM wallet_transactions) FROM audit_logs WHERE action LIKE 'route-%'`, original, replacement).Scan(&clean); err != nil || !clean {
		t.Fatal("审计缺失、泄露授权或产生费用", err)
	}
	// 模拟恢复时仅更换主密钥、遗漏允许源、恢复了错误代次的密文，都必须在启动前失败。
	for _, key := range []string{"", strings.Repeat("19", 32)} {
		t.Setenv("UPSTREAM_MASTER_KEY", key)
		if err := s.loadRouteConfig(ctx); err == nil {
			t.Fatal("缺失或错误主密钥未阻止启动")
		}
	}
	t.Setenv("UPSTREAM_MASTER_KEY", strings.Repeat("9b", 32))
	t.Setenv("UPSTREAM_ALLOWED_ORIGINS", "[]")
	if err := s.loadRouteConfig(ctx); err == nil {
		t.Fatal("未审核的源不应继续可用")
	}
	t.Setenv("UPSTREAM_ALLOWED_ORIGINS", fmt.Sprintf("[%q]", s.router))
	if err := s.loadRouteConfig(ctx); err != nil {
		t.Fatal("正确恢复授权后仍无法启动", err)
	}
	// 先停用再从允许清单撤掉源后可以重启。即使其他源可用，被撤掉的这条也不能探测或启用。
	body["active"] = false
	save(6, 3)
	t.Setenv("UPSTREAM_ALLOWED_ORIGINS", `["https://unused.example"]`)
	if err := s.loadRouteConfig(ctx); err != nil {
		t.Fatal("撤销停用源后应保留记录", err)
	}
	verify(legacy, false)
	if !strings.Contains(must(endpoint, op, "", 200), `"allowed":false`) {
		t.Fatal("已撤销源仍在清单内")
	}
	must(probe, op, query, 409)
	body["active"] = true
	must(endpoint, op, format(), 400)
	if probes.Load() != 4 {
		t.Fatal("撤销源后仍向该目的地发送请求")
	}
	t.Setenv("UPSTREAM_ALLOWED_ORIGINS", fmt.Sprintf("[%q]", s.router))
	if err := s.loadRouteConfig(ctx); err != nil {
		t.Fatal(err)
	}
	save(7, 3)
	if _, err := s.db.Exec(ctx, "UPDATE upstream_routes SET key_ciphertext=$1 WHERE id='main'", before); err != nil {
		t.Fatal(err)
	}
	if err := s.loadRouteConfig(ctx); err == nil {
		t.Fatal("其他代次的密文被接受")
	}
	if _, err := s.directRoutes(ctx); err == nil {
		t.Fatal("运行期间读取到损坏配置未失败")
	}
}

// TestRouteCapacity 并行抢占最后的名额。任何重试都必须重新读取已提交快照，
// 不能越过每池 8 条启用、32 条登记、16 家商家或各授权独占的限制。
func TestRouteCapacity(t *testing.T) {
	s := routeFixture(t, nil)
	for i := range 15 {
		s.providerKeys[fmt.Sprintf("old%d", i)] = fmt.Sprintf("rp-legacy%d", i)
	}
	h := s.API()
	race := func(n, expected int, provider, credential func(int) string, group string, active bool) {
		t.Helper()
		var wg sync.WaitGroup
		var wins atomic.Int32
		for i := range n {
			wg.Go(func() {
				raw := fmt.Sprintf(`{"id":"%s%d","provider":%q,"origin":%q,"priority":1,"weight":1,"active":%t,"compact":false,"models":[],"key":%q}`, group, i, provider(i), s.router, active, credential(i))
				w := call(h, "/api/admin/routes", "route-op", raw)
				if w.Code == 200 {
					wins.Add(1)
				} else if w.Code != 409 {
					t.Errorf("竞争写入意外状态 %d", w.Code)
				}
			})
		}
		wg.Wait()
		if int(wins.Load()) != expected {
			t.Fatalf("%s 应成功 %d 次，实际 %d", group, expected, wins.Load())
		}
	}
	race(10, 8, func(int) string { return "station" }, func(i int) string { return fmt.Sprintf("mock-standard-%d", i) }, "standard", true)
	race(25, 24, func(int) string { return "station" }, func(i int) string { return fmt.Sprintf("mock-paused-%d", i) }, "paused", false)
	race(3, 1, func(i int) string { return fmt.Sprintf("new%d", i) }, func(i int) string { return fmt.Sprintf("mock-new-%d", i) }, "merchant", false)
	race(2, 1, func(i int) string { return fmt.Sprintf("old%d", i) }, func(int) string { return "mock-shared-value" }, "overlap", false)
	if rows, err := s.directRoutes(context.Background()); err != nil || len(rows) != 34 {
		t.Fatal("线路使用量和实际写入不一致", err)
	}
}

// TestDirectRouteBootstrap 在无 RouterAPI 环境授权时重新启动服务并登记首条平台线路。
// 新启用的映射仅允许客户看到销售型号。只读目录验证不应产生任何付费推理。
func TestDirectRouteBootstrap(t *testing.T) {
	var lookups atomic.Int32
	mock := routeFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/v1/models" || r.Header.Get("Authorization") != "Bearer mock-independent" {
			t.Error("独立引导时出现了非预期上游请求")
			w.WriteHeader(403)
			return
		}
		lookups.Add(1)
		io.WriteString(w, `{"data":[{"id":"vendor/raw"}]}`)
	})
	ctx := context.Background()
	t.Setenv("ROUTER_URL", "")
	t.Setenv("ROUTER_HOST", "")
	t.Setenv("ROUTER_KEY", "")
	t.Setenv("ROUTER_PROVIDER_KEYS", "")
	s, err := Open(ctx)
	if err != nil {
		t.Fatal("不配置旧池也应能启动", err)
	}
	defer s.Close()
	h := s.API()
	const admin = "/api/admin/routes"
	w := call(h, admin, "route-op", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"legacy":[]`) || !strings.Contains(w.Body.String(), `"routes":[]`) {
		t.Fatal("空的独立部署不应出现兼容授权")
	}
	line := fmt.Sprintf(`{"id":"first","provider":"station","origin":%q,"priority":0,"weight":1,"active":true,"compact":false,"models":["demo"],"model_map":{"demo":"vendor/raw"},"key":"mock-independent"}`, mock.router)
	if w := call(h, admin, "route-op", line); w.Code != 200 {
		t.Fatalf("登记独立平台线路失败 %d", w.Code)
	}
	const price = `{"model":"demo","input":1000000,"cached":250000,"output":2000000,"currency":"CNY","fx":1000000,"contextlimit":2000,"outputlimit":100,"active":true}`
	if w := call(h, "/api/admin/price", "route-op", price); w.Code != 200 {
		t.Fatalf("上线平台型号失败 %d", w.Code)
	}
	w = call(h, "/api/account/create", "route-reader", `{"name":"独立调度"}`)
	var key struct{ Secret string }
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &key) != nil || key.Secret == "" {
		t.Fatal("生成客户密钥失败")
	}
	w = call(h, "/v1/models", key.Secret, "")
	if w.Code != 200 || lookups.Load() != 1 || !strings.Contains(w.Body.String(), `"id":"demo"`) || strings.Contains(w.Body.String(), "vendor/raw") {
		t.Fatalf("独立部署目录核对失败，状态 %d，目录请求数 %d", w.Code, lookups.Load())
	}
}

// TestRouteReservationLocks 使用两个数据库连接验证从校验到预扣提交之间的互斥边界。
// 不依赖线程调度或 sleep，未提交的兼容预扣应阻止首行接管，独立预扣只锁定中选线路。
func TestRouteReservationLocks(t *testing.T) {
	s := routeFixture(t, nil)
	ctx := context.Background()
	if err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if err := s.checkRoute(ctx, tx, upstreamRoute{Provider: "station"}); err != nil {
			return err
		}
		var acquired bool
		if err := s.db.QueryRow(ctx, "SELECT pg_try_advisory_xact_lock(710824)").Scan(&acquired); err != nil {
			return err
		}
		if acquired {
			return errors.New("兼容预扣尚未提交时允许首条线路接管")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	line := fmt.Sprintf(`{"id":"primary","provider":"station","origin":%q,"priority":1,"weight":1,"active":true,"compact":false,"models":[],"key":"mock-primary"}`, s.router)
	if w := call(s.API(), "/api/admin/routes", "route-op", line); w.Code != 200 {
		t.Fatalf("登记线路失败 %d", w.Code)
	}
	routes, err := s.directRoutes(ctx)
	if err != nil || len(routes) != 1 {
		t.Fatal("线路快照缺失", err)
	}
	if err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if err := s.checkRoute(ctx, tx, routes[0]); err != nil {
			return err
		}
		_, err := s.db.Exec(ctx, "SELECT 1 FROM upstream_routes WHERE id='primary' FOR UPDATE NOWAIT")
		var pg *pgconn.PgError
		if !errors.As(err, &pg) || pg.Code != "55P03" {
			return errors.New("未提交的独立预扣未阻止并发修改")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
