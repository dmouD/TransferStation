// 免费比价使用真实订阅和隔离账库，目录使用回环替身。比较预览前后的原始健康行，
// 防止预览成功清除真实故障，或把预览失败计入正式调用的熔断门槛。
package station

import (
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"transferstation/internal/wire"
)

// newPreviewFixture 单独创建零余额的预览客户，另用 route-reader 发起正式调用。
// 各测试独立建库但共用测试 Redis。随机分配测试用户编号，不能清除其他用例的限频计数。
func newPreviewFixture(t *testing.T, handler http.HandlerFunc) *dispatchFixture {
	t.Helper()
	d := newDispatchFixture(t, handler)
	uid := 1_000_000 + rand.IntN(1_000_000_000)
	d.exec("INSERT INTO users(id,email,password) VALUES($1,'preview@example.test','disabled')", uid)
	d.exec("INSERT INTO wallets(uid) VALUES($1)", uid)
	d.exec("INSERT INTO sessions VALUES($1,$2,now()+interval '1 hour')", d.s.digest("session", "preview-reader"), uid)
	return d
}

// previewOffer 为本地商家建立与正式请求相同的报价和订阅，按名称决定同价时的顺序。
func previewOffer(d *dispatchFixture, provider string) {
	d.t.Helper()
	d.must("/api/admin/provider", "route-op", fmt.Sprintf(`{"provider":%q,"name":%q,"active":true}`, provider, provider), 200)
	d.must("/api/admin/offer", "route-op", fmt.Sprintf(`{"model":"demo","provider":%q,"input":1000000,"output":2000000,"currency":"CNY","fx":1000000,"active":true}`, provider), 200)
	for _, session := range []string{"route-reader", "preview-reader"} {
		d.must("/api/subscriptions", session, fmt.Sprintf(`{"provider":%q,"subscribed":true}`, provider), 200)
	}
}

// TestPreviewHealth 先让正式请求留下两次目录失败。预览无论连续失败还是成功，都不得改变
// 计数、最近时间和冷却状态。随后一次正式失败应按原计数触发冷却，预览也须遵守冷却。
func TestPreviewHealth(t *testing.T) {
	var healthy atomic.Bool
	var gets, posts atomic.Int32
	d := newPreviewFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			gets.Add(1)
			if !healthy.Load() {
				w.WriteHeader(503)
				return
			}
			io.WriteString(w, `{"data":[{"id":"vendor/v1"}]}`)
			return
		}
		posts.Add(1)
		io.WriteString(w, `{"id":"confirmed","status":"completed","usage":{"input_tokens":4,"output_tokens":3}}`)
	})
	d.route("north-prod", "north", d.s.router, "test-preview", 0, 0, true)
	previewOffer(d, "north")
	key := d.key(true, "")
	const preview = "/api/market/compare"
	const quote = `{"model":"demo","output":100}`
	const call = `{"model":"demo","input":"demo"}`
	d.must(preview, "preview-reader", quote, 502)
	d.check("NOT EXISTS(SELECT FROM route_health)")
	for range 2 {
		d.must("/v1/responses", key, call, 502)
	}
	d.exec("CREATE TABLE preview_before AS SELECT * FROM route_health")
	d.check("catalog_failures=2 AND cooldown_until IS NULL FROM preview_before WHERE route_id='north-prod'")
	for range 3 {
		d.must(preview, "preview-reader", quote, 502)
	}
	healthy.Store(true)
	d.must(preview, "preview-reader", quote, 200)
	d.check("NOT EXISTS(TABLE preview_before EXCEPT TABLE route_health) AND NOT EXISTS(TABLE route_health EXCEPT TABLE preview_before)")
	healthy.Store(false)
	d.must("/v1/responses", key, call, 502)
	d.check("catalog_failures=3 AND cooldown_until>now() FROM route_health WHERE route_id='north-prod'")
	healthy.Store(true)
	before := gets.Load()
	// 前面共 5 次比价。冷却期间的 7 次仍消耗免费额度，第 13 次在查目录前限流。
	for range 7 {
		d.must(preview, "preview-reader", quote, 503)
	}
	d.must(preview, "preview-reader", quote, 429)
	if gets.Load() != before || posts.Load() != 0 {
		t.Fatal("冷却中仍然探测目录或预览触发了推理")
	}
	d.check("NOT EXISTS(SELECT FROM requests) AND NOT EXISTS(SELECT FROM wallet_transactions WHERE kind='hold')")
	d.exec("UPDATE route_health SET cooldown_until=now()-interval '1 second'")
	d.must("/v1/responses", key, call, 200)
	if posts.Load() != 1 {
		t.Fatalf("冷却到期后应只发送一次推理，实际 %d", posts.Load())
	}
}

// TestPreviewPages 第一家目录恰好需要 16 页，最后确认缺货。预览不能再请求下一家，
// 也不能把预算耗尽报成缺货。正式调用仍可在发送前选择第二家，预览预算每次重新分配。
func TestPreviewPages(t *testing.T) {
	var pages, other, posts atomic.Int32
	var matchLastPage atomic.Bool
	d := newPreviewFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			posts.Add(1)
			io.WriteString(w, `{"id":"priced","status":"completed","usage":{"input_tokens":4,"output_tokens":3}}`)
			return
		}
		if r.Header.Get("X-Api-Key") != "" {
			i := (pages.Add(1)-1)%16 + 1
			if i == 16 && matchLastPage.Load() {
				io.WriteString(w, `{"data":[{"id":"vendor/v1"}]}`)
				return
			}
			fmt.Fprintf(w, `{"data":[{"id":"page-%d"}],"last_id":"page-%d","has_more":%t}`, i, i, i < 16)
			return
		}
		other.Add(1)
		io.WriteString(w, `{"data":[{"id":"vendor/v1"}]}`)
	})
	d.configureWire("north-prod", "north", wire.Messages, 0)
	d.route("south-prod", "south", d.s.router, "test-preview-south", 0, 0, true)
	for _, p := range []string{"north", "south"} {
		previewOffer(d, p)
	}
	const policy = `{"strategy":"price","providers":[],"rules":[],"fallback":true,"max_reserve":0}`
	for tries := int32(1); tries <= 2; tries++ {
		w := d.must("/api/market/compare", "preview-reader", `{"model":"demo","output":100,"routing":`+policy+"}", 503)
		if !strings.Contains(w.Body.String(), "预览") || pages.Load() != 16*tries || other.Load() != 0 || posts.Load() != 0 {
			t.Fatalf("免费目录预算异常，第 %d 次，分页 %d，其他商家 %d，推理 %d", tries, pages.Load(), other.Load(), posts.Load())
		}
	}
	d.check("NOT EXISTS(SELECT FROM route_health) AND NOT EXISTS(SELECT FROM requests)")
	key := d.key(true, policy)
	w := d.must("/v1/responses", key, `{"model":"demo","input":"check"}`, 200)
	if w.Header().Get("X-Station-Provider") != "south" || pages.Load() != 48 || other.Load() != 1 || posts.Load() != 1 {
		t.Fatalf("正式选路受预览限制影响，分页 %d，其他商家 %d，推理 %d", pages.Load(), other.Load(), posts.Load())
	}
	// 恰好在最后一个额度内确认可售时必须返回有效报价，不能提前一页报预算耗尽。
	matchLastPage.Store(true)
	w = d.must("/api/market/compare", "preview-reader", `{"model":"demo","output":100,"routing":`+policy+"}", 200)
	if !strings.Contains(w.Body.String(), `"provider":"north"`) || pages.Load() != 64 || other.Load() != 1 || posts.Load() != 1 {
		t.Fatalf("最后一页确认有货时应直接返回 north，分页 %d，其他商家 %d，推理 %d", pages.Load(), other.Load(), posts.Load())
	}
}
