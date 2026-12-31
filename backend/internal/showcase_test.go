// 模型广场只使用本地已发布目录和零售价。通过真实管理接口切换上架状态，
// 公开查询不需要登录，不能泄露采购信息、商家订阅、源或其他内部授权。
package station

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"transferstation/internal/wire"
)

// TestPublicShowcase 验证轻量目录与模型广场的公开范围分别受控。独立池一旦接管，停用或冷却
// 不得套用环境授权。所有状态都应通过单个本地快照返回，零次上游 GET、零次推理。
func TestPublicShowcase(t *testing.T) {
	var calls atomic.Int32
	d := newDispatchFixture(t, func(w http.ResponseWriter, _ *http.Request) { calls.Add(1); w.WriteHeader(500) })
	type quoteRow struct {
		Provider, Name        string
		Model                 string
		Input, Cached, Output int64
		Available, Compact    bool
		Protocols             []string
	}
	check := func(platform, canCompact bool, merchantCount int, active bool) {
		t.Helper()
		w := d.must("/api/public?showcase=1", "", "", 200)
		var body struct{ Prices, Offers []quoteRow }
		if json.Unmarshal(w.Body.Bytes(), &body) != nil || len(body.Prices) != 1 || len(body.Offers) != merchantCount || body.Offers == nil {
			t.Fatal("模型广场未精确列出当前可售型号与商家报价")
		}
		base := body.Prices[0]
		if base.Input != 1000000 || base.Model != "demo" || base.Available != platform || base.Compact != canCompact || (len(base.Protocols) == 3) != platform {
			t.Fatal("平台价与可用性、协议不一致")
		}
		if merchantCount > 0 {
			q := body.Offers[0]
			if q.Name != "北方" || q.Provider != "north" || q.Model != "demo" || q.Input != 100000 || q.Cached != 2000 || q.Output != 300000 || q.Available != active || (len(q.Protocols) == 3) != active || q.Compact {
				t.Fatal("商家报价不是同一份真实可售价格快照")
			}
		}
		for _, secret := range []string{"test-fixture", "key_ciphertext", "model_map", "vendor/v1", d.s.router, "route_id", "subscribed", "buy_", "multiplier", "currency", "workspace", "upstream", `"fx"`, "checkout-private", "rp-mock"} {
			if strings.Contains(w.Body.String(), secret) {
				t.Errorf("公开目录意外包含内部字段 %s", secret)
			}
		}
		if calls.Load() != 0 {
			t.Fatal("访问模型广场不应触发上游探测或推理")
		}
	}
	check(true, true, 0, false)
	d.configureWire("main", "station", wire.Chat, 0)
	d.configureWire("merchant", "north", wire.Messages, 0)
	d.must("/api/admin/provider", "route-op", `{"provider":"north","name":"北方","description":"checkout-private","active":true}`, 200)
	const offer = `{"provider":"north","model":"demo","input":100000,"cached":2000,"output":300000,"currency":"CNY","fx":1000000,"buyinput":90000,"compact":false,"active":true}`
	d.must("/api/admin/offer", "route-op", offer, 200)
	d.must("/api/subscriptions", "route-reader", `{"provider":"north","subscribed":true}`, 200)
	check(true, false, 1, true)
	if strings.Contains(d.must("/api/public", "", "", 200).Body.String(), "north") {
		t.Fatal("普通页面不应载入全部商家报价")
	}
	d.exec(`UPDATE upstream_routes SET active=false WHERE id='main';
 INSERT INTO route_health(route_id,generation,cooldown_until) VALUES('merchant',1,now()+interval '1 minute')`)
	check(false, false, 1, false)
	d.exec("UPDATE route_health SET cooldown_until=now()-interval '1 minute'")
	check(false, false, 1, true)
	d.must("/api/admin/offer", "route-op", strings.Replace(offer, "true", "false", 1), 200)
	check(false, false, 0, false)
	d.must("/api/admin/offer", "route-op", offer, 200)
	d.must("/api/admin/provider", "route-op", `{"provider":"north","name":"北方","active":false}`, 200)
	check(false, false, 0, false)
	d.exec("UPDATE models SET active=false")
	if body := d.must("/api/public?showcase=1", "", "", 200).Body.String(); !strings.Contains(body, `"prices":[]`) || !strings.Contains(body, `"offers":[]`) {
		t.Error("停售型号仍出现在模型广场")
	}
}

// TestRouteProtocolRegistration 防止旧客户端编辑时重置协议或降级到历史凭据。
// 新增、编辑和协议变更都通过旧有的运营权限、加密和版本控制。
func TestRouteProtocolRegistration(t *testing.T) {
	d := newDispatchFixture(t, func(http.ResponseWriter, *http.Request) { t.Error("登记不能触发推理") })
	const path = "/api/admin/routes"
	body := fmt.Sprintf(`{"id":"main","provider":"station","origin":%q,"priority":10,"weight":1,"active":true,"compact":false,"revision":1,"models":["demo"]}`, d.s.router)
	d.configureWire("main", "station", wire.Messages, 0)
	for _, param := range []string{`"bad"`, `""`, "null", "true", "1"} {
		d.must(path, "route-op", strings.TrimSuffix(body, "}")+`,"protocol":`+param+"}", 400)
	}
	d.must(path, "route-op", strings.Replace(body, "false", "true", 1), 400)
	d.must(path, "route-reader", body, 403)
	d.must(path, "route-op", body, 200)
	d.check(`(SELECT protocol='messages' AND generation=1 AND revision=2 FROM upstream_routes WHERE id='main')`)
	if w := d.must(path, "route-op", "", 200); !strings.Contains(w.Body.String(), `"protocol":"messages"`) || strings.Contains(w.Body.String(), "test-fixture") {
		t.Fatal("运营端未正确展示协议或回显了上游凭据")
	}
	d.must(path, "route-op", strings.Replace(body, `"revision":1`, `"revision":2,"protocol":"chat"`, 1), 200)
	d.check(`(SELECT protocol='chat' AND generation=2 AND revision=3 FROM upstream_routes WHERE id='main')`)
}
