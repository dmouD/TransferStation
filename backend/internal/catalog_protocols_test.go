// 分别测试客户与上游的目录分页，确保本地游标不会交给商业账户、目录错误不会转成缺货。
package station

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
	"transferstation/internal/wire"
)

// TestMessagesCatalogCursor 覆盖前向、后向、无结果及访问未授权游标。目录时间取本站上架时间。
func TestMessagesCatalogCursor(t *testing.T) {
	rows := []catalogModel{{ID: "demo", Created: 123}, {ID: "lab/foo", Created: 456}, {ID: "z", Created: 789}}
	for _, tc := range []struct {
		query, first, last string
		more, bad          bool
	}{
		{"limit=2", "demo", "lab/foo", true, false},
		{"limit=1&after_id=lab%2Ffoo", "z", "z", false, false},
		{"limit=1&before_id=z", "lab/foo", "lab/foo", true, false},
		{"after_id=z", "", "", false, false},
		{"limit=0", "", "", false, true},
		{"after_id=private", "", "", false, true},
		{"after_id=demo&before_id=z", "", "", false, true},
	} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("GET", "/v1/models?"+tc.query, nil)
		page, err := parseCatalogPage(c.Request.URL.RawQuery)
		if err == nil {
			err = page.messagesCatalog(c, rows)
		}
		if (err != nil) != tc.bad {
			t.Fatalf("游标 %s 校验异常 %v", tc.query, err)
		}
		if tc.bad {
			continue
		}
		var result struct {
			First string `json:"first_id"`
			Last  string `json:"last_id"`
			More  bool   `json:"has_more"`
			Data  []struct {
				ID, Type string
				Name     string `json:"display_name"`
				Created  string `json:"created_at"`
			}
		}
		if json.Unmarshal(w.Body.Bytes(), &result) != nil || result.First != tc.first || result.Last != tc.last || result.More != tc.more || result.Data == nil {
			t.Errorf("%s 分页与预期不符 %s", tc.query, w.Body.String())
		}
		for _, m := range result.Data {
			if m.Name != m.ID || m.Type != "model" || m.Created == "" {
				t.Error("缺少 Messages 目录字段")
			}
		}
	}
}

// TestMessagesUpstreamPages 第一页只有其他型号。目标在第二页，若上游重复游标就让目录整体失败。
func TestMessagesUpstreamPages(t *testing.T) {
	var gets atomic.Int32
	var loop atomic.Bool
	d := newDispatchFixture(t, func(w http.ResponseWriter, r *http.Request) {
		gets.Add(1)
		if r.Method != "GET" || r.URL.Path != "/v1/models" || r.Header.Get("X-Api-Key") != "test-fixture-main" || r.Header.Get("Authorization") != "" {
			t.Error("模型目录请求路径或协议头错误")
		}
		if r.URL.Query().Get("limit") != "1000" {
			t.Error("Messages 首页和后续页都应请求最大页长")
		}
		if r.URL.Query().Has("after_id") {
			if r.URL.Query().Get("after_id") != "hidden/id" {
				t.Error("上游收到了非预期游标")
			}
			if !loop.Load() {
				io.WriteString(w, `{"data":[{"id":"hidden/id"},{"id":"vendor/v1"}],"last_id":"vendor/v1","has_more":false}`)
				return
			}
		}
		io.WriteString(w, `{"data":[{"id":"hidden/id"}],"last_id":"hidden/id","has_more":true}`)
	})
	d.configureWire("main", "station", wire.Messages, 0)
	key := d.key(false, "")
	read := func(query string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "/v1/models?"+query, nil)
		req.Header.Set("X-Api-Key", key)
		w := httptest.NewRecorder()
		d.h.ServeHTTP(w, req)
		return w
	}
	// 语法错误在查上游前拒绝。格式合法的游标仍须按该用户的最终授权交集验证。
	for _, query := range []string{"limit=1001", "limit=1&limit=2", "limit=x", "before_id=", "after_id=demo&before_id=demo", "after_id=a%20b", "after_id=%zz"} {
		if w := read(query); w.Code != 400 || !strings.Contains(w.Body.String(), `"type":"error"`) || gets.Load() != 0 {
			t.Fatalf("无效分页 %q 应在目录核对前返回 400，HTTP=%d，已查询 %d 页", query, w.Code, gets.Load())
		}
	}
	w := read("limit=1")
	if w.Code != 200 || gets.Load() != 2 || !strings.Contains(w.Body.String(), `"display_name":"demo"`) || strings.Contains(w.Body.String(), "hidden") || strings.Contains(w.Body.String(), "vendor") {
		t.Errorf("未返回公开型号或暴露内部目录，状态 %d，请求次数 %d", w.Code, gets.Load())
	}
	if w := read("after_id=hidden%2Fid"); w.Code != 400 || gets.Load() != 4 {
		t.Fatalf("不能使用供应商内部型号翻页，HTTP=%d，已查询 %d 页", w.Code, gets.Load())
	}
	loop.Store(true)
	w = read("limit=1")
	if w.Code < 500 || gets.Load() != 6 || !strings.Contains(w.Body.String(), `"type":"error"`) {
		t.Errorf("重复游标未失败退出，状态 %d，累计请求 %d", w.Code, gets.Load())
	}
	d.check("(SELECT count(*)=0 FROM requests)")
}
