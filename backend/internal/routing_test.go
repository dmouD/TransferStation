// 使用两家不同单价的商家和真实网关检查策略执行，不把前端排序当作授权依据。
// 未订阅、超限、配置竞争均须在发送推理前失败，并保持钱包和密钥两套冻结额一致。
package station

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

// TestPolicyDispatch 通过管理端、客户会话、客户密钥三种身份验证规则范围、质量口径和预检降级。
func TestPolicyDispatch(t *testing.T) {
	var broken, limited atomic.Bool
	var sends, probes atomic.Int32
	d := newDispatchFixture(t, func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		north := auth == "Bearer sk-north-test"
		if !north && auth != "Bearer sk-south-test" {
			t.Error("请求越过了商家授权")
			w.WriteHeader(401)
			return
		}
		if r.Method == "GET" {
			probes.Add(1)
			if north && broken.Load() {
				w.WriteHeader(503)
				return
			}
			io.WriteString(w, `{"data":[{"id":"vendor/v1"}]}`)
			return
		}
		n := sends.Add(1)
		if north && limited.Load() {
			w.WriteHeader(429)
			return
		}
		fmt.Fprintf(w, `{"id":"resp-%d","model":"vendor/v1","status":"completed","usage":{"input_tokens":100,"output_tokens":10}}`, n)
	})
	const customer = "route-reader"
	// 同时保留六种独立配置，避免通过互相覆盖规则掩盖密钥之间的作用域错误。
	d.exec("UPDATE settings SET key_limit=6")
	const op = "route-op"
	const gateway = "/v1/responses"
	const path = "/api/account/key-models"
	const catalog = "/v1/models"
	const prompt = `{"model":"demo","input":"test"}`
	const preview = "/api/market/compare"
	const priority = `{"strategy":"priority","providers":["south","north"],"fallback":false,"max_reserve":0,"rules":[]}`
	const qualityRule = `{"strategy":"quality","providers":[],"fallback":false,"max_reserve":0,"rules":[]}`
	const fallback = `{"strategy":"price","providers":[],"fallback":true,"max_reserve":0,"rules":[]}`
	const fixed = `{"strategy":"price","providers":[],"fallback":true,"max_reserve":0,"rules":[{"model":"demo","providers":["north"],"max_input":1000000,"max_output":2000000}]}`
	const capRule = `{"strategy":"price","providers":[],"fallback":true,"max_reserve":2100,"rules":[]}`
	const beforeSub = `{"name":"scope","market":true,"routing":` + fixed + `}`
	d.must("/api/account/create", customer, beforeSub, 400)
	for i, id := range []string{"north", "south"} {
		d.route(id+"-prod", id, d.s.router, "sk-"+id+"-test", 0, 0, true)
		d.must("/api/admin/provider", op, fmt.Sprintf(`{"provider":%q,"name":%q,"active":true}`, id, id), 200)
		d.must("/api/admin/offer", op, fmt.Sprintf(`{"model":"demo","provider":%q,"input":%d,"cached":250000,"output":2000000,"currency":"CNY","fx":1000000,"compact":true,"active":true}`, id, (i+1)*1000000), 200)
		d.must("/api/subscriptions", customer, fmt.Sprintf(`{"provider":%q,"subscribed":true}`, id), 200)
	}
	key := d.key(true, priority)
	cheap := d.key(true, fixed)
	trusted := d.key(true, qualityRule)
	resilient := d.key(true, fallback)
	capped := d.key(true, capRule)
	if data := d.must(catalog, key, "", 200); data.Header().Get("X-Station-Strategy") != "priority" || data.Header().Get("X-Station-Catalog") != "" || !strings.Contains(data.Body.String(), "demo") {
		t.Fatal("查询目录未反映密钥模式")
	}
	compare := func(rule string, status int) string {
		t.Helper()
		return d.must(preview, customer, `{"model":"demo","output":100,"routing":`+rule+"}", status).Body.String()
	}
	if data := compare(priority, 200); !strings.Contains(data, `"provider":"south"`) || !strings.Contains(data, `"maximum":4200`) {
		t.Fatal("指定顺序应由服务端优先选择第二家高价商家")
	}
	compare(capRule, 403)
	if sends.Load() != 0 {
		t.Fatal("预览触发了付费调用")
	}
	d.check("NOT EXISTS(SELECT FROM requests) AND NOT EXISTS(SELECT FROM wallet_transactions WHERE kind='hold')")
	winner := func(key, want, why string) {
		t.Helper()
		w := d.must(gateway, key, prompt, 200)
		if w.Header().Get("X-Station-Provider") != want || w.Header().Get("X-Station-Reason") != why {
			t.Fatalf("预期商家 %s 原因 %s，实际 %s/%s", want, why, w.Header().Get("X-Station-Provider"), w.Header().Get("X-Station-Reason"))
		}
	}
	winner(key, "south", "priority")
	winner(trusted, "north", "price")
	d.must(gateway, capped, prompt, 403)
	d.must(gateway, capped, `{"model":"demo","max_output_tokens":50}`, 200)
	// 保留按最小输出可调用的型号。若单价上限把所有报价都排除，连目录也不能返回该型号。
	low := strings.Replace(fixed, "1000000", "999999", 1)
	restricted := d.key(true, low)
	start := probes.Load()
	if !strings.Contains(d.must(catalog, restricted, "", 200).Body.String(), `"data":[]`) {
		t.Fatal("单价超限未过滤目录")
	}
	d.must(gateway, restricted, prompt, 403)
	if probes.Load() != start {
		t.Fatal("已被限制的商家不应触发目录请求")
	}
	// 用真实请求形成至少五份成功样本，不依赖回环机器自身耗时。对两家的耗时使用确定性值。
	for range 5 {
		winner(cheap, "north", "price")
		winner(key, "south", "priority")
	}
	d.exec(`UPDATE requests SET elapsed=CASE WHEN route_id='south-prod' THEN 11 ELSE 311 END`)
	winner(trusted, "south", "quality")
	if data := compare(qualityRule, 200); !strings.Contains(data, `"provider":"south"`) || !strings.Contains(data, `"reason":"quality"`) {
		t.Fatal("质量预览与付费选择不一致")
	}
	market := d.must("/api/market", customer, "", 200).Body.String()
	if !strings.Contains(market, `"latency_ms":11`) || !strings.Contains(market, `"compact_samples":0`) || !strings.Contains(market, `"availability":"available"`) || strings.Contains(market, "-prod") {
		t.Fatal("市场不应混合不同协议样本或公开内部线路")
	}
	if w := d.must(gateway+"/compact", trusted, prompt, 200); w.Header().Get("X-Station-Reason") != "price" {
		t.Fatal("普通请求质量污染了 Compact")
	}
	d.exec(`UPDATE requests SET created=now()-interval '61 minutes'`)
	winner(trusted, "north", "price")
	// 报价允许 Compact，但北侧唯一线路仅提供普通 Responses。缺少能力可继续核对南侧，
	// 不要求客户额外授权故障降级，市场也必须与真实比较返回相同的原因。
	d.exec("UPDATE upstream_routes SET compact=false WHERE id='north-prod'")
	if !strings.Contains(d.must("/api/market", customer, "", 200).Body.String(), `"compact_availability":"missing"`) {
		t.Fatal("市场把缺少 Compact 能力误判为临时故障")
	}
	checked := d.must(preview, customer, `{"model":"demo","output":100,"compact":true}`, 200).Body.String()
	if !strings.Contains(checked, `"reason":"missing"`) || !strings.Contains(checked, `"provider":"south"`) {
		t.Fatal("缺少能力时应直接核对下一家")
	}
	d.exec("UPDATE upstream_routes SET compact=true WHERE id='north-prod'")

	// 已发出的 POST 即使返回明确 429 也不能重放。跨商家降级只对未发送的目录故障生效。
	limited.Store(true)
	n := sends.Load()
	d.must(gateway, resilient, prompt, 429)
	limited.Store(false)
	if sends.Load() != n+1 {
		t.Fatal("429 后发生跨商家重放")
	}
	broken.Store(true)
	d.must(gateway, trusted, prompt, 502)
	winner(resilient, "south", "fallback")
	data := compare(fallback, 200)
	if !strings.Contains(data, `"provider":"south"`) || !strings.Contains(data, `"reason":"error"`) {
		t.Fatal("免费核对遗漏目录异常原因")
	}
	if w := d.must(catalog, resilient, "", 200); !strings.Contains(w.Body.String(), "demo") || w.Header().Get("X-Station-Catalog") != "partial" {
		t.Fatal("降级目录应包含可用的第二家，并提示目录不完整")
	}
	d.must(gateway, cheap, prompt, 503)
	if !strings.Contains(d.must("/api/market", customer, "", 200).Body.String(), `"availability":"unavailable"`) {
		t.Fatal("市场没有区分冷却和缺少型号")
	}
	d.must(gateway, resilient, `{"model":"demo","previous_response_id":"resp-2"}`, 409)
	if sends.Load() != n+2 {
		t.Fatal("冷却、白名单或绑定失败时不应再发送")
	}
	broken.Store(false)
	d.exec("UPDATE route_health SET cooldown_until=now()-interval '1 second'")
	w := d.must(gateway, resilient, `{"model":"demo","previous_response_id":"resp-2"}`, 200)
	if w.Header().Get("X-Station-Reason") != "bound" {
		t.Fatal("恢复后仍应绑定原线路")
	}
	// 目录与冻结之间修改密钥或线路，旧快照不得通过，所有已写的冻结流水必须回滚。
	ctx := context.Background()
	identityAtCheck := identity{uid: 802, key: 1, market: true, multiplier: 10000}
	if err := json.Unmarshal([]byte(priority), &identityAtCheck.policy); err != nil {
		t.Fatal(err)
	}
	p, err := d.s.bestOffer(ctx, identityAtCheck, "demo", "", 100, false)
	if err != nil {
		t.Fatal(err)
	}
	stale := func(k identity, p price, status int) {
		t.Helper()
		var f fault
		err := d.s.reserve(ctx, k, "stale", "demo", gateway, p, 100)
		if !errors.As(err, &f) || f.status != status {
			t.Fatalf("失效快照应返回 %d，实际 %v", status, err)
		}
		d.check("NOT EXISTS(SELECT FROM requests WHERE id='stale') AND NOT EXISTS(SELECT FROM wallet_transactions WHERE reference='stale')")
	}
	// 其他实例在目录返回后触发同代冷却。即使配置版本没变也不能再冻结余额。
	for range 3 {
		d.s.healthSignal(p.decision.route, false, false)
	}
	stale(identityAtCheck, p, 409)
	d.exec("UPDATE route_health SET cooldown_until=now()-interval '1 second' WHERE route_id='south-prod'")
	d.route("south-prod", "south", d.s.router, "", 1, 1, true)
	stale(identityAtCheck, p, 409)
	p, err = d.s.bestOffer(ctx, identityAtCheck, "demo", "", 100, false)
	if err != nil {
		t.Fatal(err)
	}
	change := `{"id":1,"models":["demo"],"routing_revision":0,"routing":` + fixed + "}"
	d.must(path, op, change, 404)
	d.must(path, customer, change, 200)
	d.must(path, customer, change, 409)
	d.must(path, customer, `{"id":1,"models":[]}`, 200)
	d.check("(SELECT routing_revision=2 AND routing->'rules'->0->'providers'->>0='north' FROM api_keys WHERE id=1)")
	// 另一标签页读到的旧型号列表不能随路由编辑一起覆盖新范围。
	d.must(path, customer, `{"id":1,"models":["demo"],"routing_revision":1}`, 409)
	d.must(path, customer, `{"id":1,"models":[],"routing_revision":2}`, 200)
	stale(identityAtCheck, p, 403)
	winner(key, "north", "price")
	d.must("/api/subscriptions", customer, `{"provider":"north","subscribed":false}`, 200)
	d.must(gateway, key, prompt, 403)
	if !strings.Contains(d.must(catalog, key, "", 200).Body.String(), `"data":[]`) {
		t.Fatal("退订固定商家不可隐式扩大范围")
	}
	d.check("(SELECT held=0 AND balance=9000000-(SELECT sum(fee) FROM requests) FROM wallets WHERE uid=802) AND (SELECT bool_and(held=0) FROM api_keys)")
	if n, err := d.s.checkWallets(ctx, 0); err != nil || n != 0 {
		t.Fatalf("账务核对异常 %d %v", n, err)
	}
}
