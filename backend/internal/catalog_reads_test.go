// 用回环目录和受控同步点模拟多客户同时选路。只合并同一版本的在途读取，
// 不能共享客户可见型号、吞掉明细页、放大一次失败的健康计数或在完成后复用结果。
package station

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"transferstation/internal/wire"
)

// awaitCatalogWaiters 等到所有请求都登记在同一次探测上再放行上游，避免用固定延时假设并发顺序。
func awaitCatalogWaiters(t *testing.T, s *Server, count int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		s.catalogs.mu.Lock()
		n := len(s.catalogs.pending)
		waiters := 0
		for _, f := range s.catalogs.pending {
			waiters += f.waiters
		}
		s.catalogs.mu.Unlock()
		if n == 1 && waiters == count {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("应有一项在途目录和 %d 位等待者，实际为 %d 项、%d 位", count, n, waiters)
		}
		time.Sleep(time.Millisecond)
	}
}

// TestCatalogReaders 三个授权集合共享原始目录。发起者取消后另两位客户仍只收到自己可见的结果。
func TestCatalogReaders(t *testing.T) {
	var gets atomic.Int32
	release := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gets.Add(1)
		select {
		case <-r.Context().Done():
			return
		case <-release:
			io.WriteString(w, `{"data":[{"id":"raw-a"},{"id":"raw-b"}]}`)
		}
	}))
	defer up.Close()
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	s := &Server{http: up.Client()}
	route := upstreamRoute{Origin: up.URL, Key: "catalog-fixture", Provider: "north", Active: true,
		Protocol: wire.Responses, ModelMap: map[string]string{"a": "raw-a", "b": "raw-b"}}
	pools := routePools{groups: map[string][]upstreamRoute{"north": {route}}}
	type result struct {
		ids []string
		err error
	}
	read := func(ctx context.Context, model string) <-chan result {
		ch := make(chan result, 1)
		go func() {
			ids, _, err := s.collectCatalogs(ctx, pools, map[string][]string{"north": {model}}, false)
			ch <- result{ids, err}
		}()
		return ch
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	first := read(ctx, "a")
	awaitCatalogWaiters(t, s, 1)
	a, b := read(t.Context(), "a"), read(t.Context(), "b")
	awaitCatalogWaiters(t, s, 3)
	// 短总预算的等待者独立超时，不延长也不切断其他客户的长预算。
	brief, stop := context.WithTimeout(t.Context(), 100*time.Millisecond)
	_, err := s.probeCandidate(brief, route, false, nil)
	stop()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("短预算应到期退出，实际错误 %v", err)
	}
	awaitCatalogWaiters(t, s, 3)
	cancel()
	if got := <-first; got.err == nil || len(got.ids) != 0 {
		t.Fatal("取消的目录请求不应返回型号")
	}
	unblock()
	for model, ch := range map[string]<-chan result{"a": a, "b": b} {
		if got := <-ch; got.err != nil || !slices.Equal(got.ids, []string{model}) {
			t.Fatalf("同批客户 %s 收到错误的授权交集 %v，错误 %v", model, got.ids, got.err)
		}
	}
	if n := gets.Load(); n != 1 {
		t.Fatalf("同批应只发出一次 GET，实际 %d", n)
	}
	if got := <-read(t.Context(), "a"); got.err != nil || gets.Load() != 2 {
		t.Fatal("在途读取完成后不得继续使用上次结果")
	}
}

// TestCatalogReadVersions 相同商家变更凭据或配置时，新请求不能加入旧探测。
// 末位客户离开应中断阻塞的 GET，预览按自己的独立目录预算查询。
func TestCatalogReadVersions(t *testing.T) {
	var gets atomic.Int32
	first, stopped := make(chan struct{}), make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if gets.Add(1) == 1 {
			close(first)
			<-r.Context().Done()
			close(stopped)
			return
		}
		io.WriteString(w, `{"data":[{"id":"new"}]}`)
	}))
	defer up.Close()
	s := &Server{http: up.Client()}
	route := upstreamRoute{Origin: up.URL, Key: "catalog-fixture", Provider: "north", Protocol: wire.Responses}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	finished := make(chan error, 1)
	go func() {
		_, err := s.probeCandidate(ctx, route, false, nil)
		finished <- err
	}()
	select {
	case <-first:
	case <-time.After(3 * time.Second):
		t.Fatal("未收到首个目录请求")
	}
	for _, tc := range []struct {
		name           string
		adjust         func(*upstreamRoute)
		short, preview bool
	}{
		{"商家", func(r *upstreamRoute) { r.Provider = "south" }, false, false},
		{"修订", func(r *upstreamRoute) { r.Revision++ }, false, false},
		{"代次", func(r *upstreamRoute) { r.Generation++ }, false, false},
		{"凭据", func(r *upstreamRoute) { r.Key = "alternate-fixture" }, false, false},
		{"协议", func(r *upstreamRoute) { r.Protocol = wire.Messages }, false, false},
		{"短探测", nil, true, false},
		{"免费预览", nil, false, true},
	} {
		r := route
		if tc.adjust != nil {
			tc.adjust(&r)
		}
		var budget *previewBudget
		if tc.preview {
			budget = &previewBudget{remaining: 1}
		}
		other, done := context.WithTimeout(t.Context(), 2*time.Second)
		ids, err := s.probeCandidate(other, r, tc.short, budget)
		done()
		if err != nil || !slices.Equal(ids, []string{"new"}) || budget != nil && budget.remaining != 0 {
			t.Fatalf("版本或预算未隔离，场景 %s，错误 %v，结果 %v", tc.name, err, ids)
		}
	}
	cancel()
	if err := <-finished; !errors.Is(err, context.Canceled) {
		t.Errorf("末位等待者离开后返回错误 %v", err)
	}
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("末位等待者离开后未取消 GET")
	}
}

// TestCatalogReadHealth 多位客户同时观察到同一失败时，正式线路只累计一次目录失败。
// 下一次查到去重后的实时目录时，仍应清除这一次失败。
func TestCatalogReadHealth(t *testing.T) {
	var gets atomic.Int32
	release := make(chan struct{})
	d := newDispatchFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch gets.Add(1) {
		case 1:
			select {
			case <-release:
				w.WriteHeader(http.StatusServiceUnavailable)
			case <-r.Context().Done():
			}
		case 2:
			io.WriteString(w, `{"data":[{"id":"a"}],"last_id":"a","has_more":true}`)
		default:
			io.WriteString(w, `{"data":[{"id":"a"},{"id":"b"}],"has_more":false}`)
		}
	})
	d.configureWire("main", "station", wire.Messages, 0)
	routes, err := d.s.directRoutes(t.Context())
	if err != nil || len(routes) != 1 {
		t.Fatal("测试线路配置错误", err)
	}
	failed := make(chan error, 6)
	for range cap(failed) {
		go func() {
			_, err := d.s.probeCandidate(t.Context(), routes[0], false, nil)
			failed <- err
		}()
	}
	awaitCatalogWaiters(t, d.s, cap(failed))
	close(release)
	for range cap(failed) {
		if <-failed == nil {
			t.Fatal("目录失败被当成成功")
		}
	}
	d.check("catalog_failures=1 AND cooldown_until IS NULL FROM route_health WHERE route_id='main'")
	ids, err := d.s.probeCandidate(t.Context(), routes[0], false, nil)
	if err != nil || !slices.Equal(ids, []string{"a", "b"}) || gets.Load() != 3 {
		t.Fatalf("失败后应重新探测并按首次出现顺序去重，实际 %v，GET %d 次，错误 %v", ids, gets.Load(), err)
	}
	d.check("catalog_failures=0 AND cooldown_until IS NULL FROM route_health WHERE route_id='main'")
}
