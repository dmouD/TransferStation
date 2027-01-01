// 模型目录的两端分别分页。客户只可看到已授权的本地 ID，供应商游标和原始型号不出网关。
// 目录是只读 GET，任何一页失败均不能据此断言某个模型缺货或转投更贵的商家。
package station

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"transferstation/internal/wire"
)

// catalogPageLimit 是单条线路的分页上限，也限制一次免费预览的全部目录 GET 次数。
const catalogPageLimit = 16

// routeCatalog 将单线路所有页限制在 6 秒、总计 2 MiB、最多 16 页内。
// 兼容单页的 OpenAI 风格响应。Messages 只使用固定端点及已核验的 after_id，不接受任意链接。
func (s *Server) routeCatalog(ctx context.Context, r upstreamRoute, preview *previewBudget) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	ids := []string{}
	next := ""
	cursors := map[string]bool{}
	seen := map[string]bool{}
	var remaining int64 = 2 << 20
	for page := 0; page < catalogPageLimit; page++ {
		// 预算在每次网络请求之前扣减，失败的 GET 同样占用一次，未读完不能据此判断缺货。
		if preview != nil {
			if preview.remaining == 0 {
				return nil, errPreviewLimit
			}
			preview.remaining--
		}
		res, err := s.upstream(ctx, "/v1/models", nil, "", r, next)
		if err != nil {
			return nil, fail(502, "上游连接失败")
		}
		payload, err := io.ReadAll(io.LimitReader(res.Body, remaining+1))
		res.Body.Close()
		remaining -= int64(len(payload))
		var data struct {
			Data []struct{ ID string }
			More bool   `json:"has_more"`
			Last string `json:"last_id"`
		}
		if res.StatusCode != http.StatusOK || err != nil || remaining < 0 || json.Unmarshal(payload, &data) != nil || data.Data == nil {
			return nil, fail(502, "无法获取上游目录")
		}
		for _, x := range data.Data {
			if strings.TrimSpace(x.ID) == "" || x.ID != strings.TrimSpace(x.ID) || strings.Contains(x.ID, r.Key) {
				return nil, fail(502, "上游目录包含无效模型编号")
			}
			// 分页过程中目录可能更新，同一型号只保留第一次出现的位置。
			// 下一页仍使用供应商原始页的最后一项，独立检查游标是否循环。
			if !seen[x.ID] {
				seen[x.ID] = true
				ids = append(ids, x.ID)
			}
		}
		if !data.More {
			return ids, nil
		}
		if r.Protocol != wire.Messages || len(data.Data) == 0 || data.Last != data.Data[len(data.Data)-1].ID || !validName.MatchString(data.Last) || cursors[data.Last] {
			return nil, fail(502, "上游目录分页无效")
		}
		cursors[data.Last] = true
		next = data.Last
	}
	return nil, fail(502, "上游目录页数超限")
}

// messagesClient 从固定入口或目录的身份头选择对客格式。选择格式不改变任何实际权限。
func messagesClient(c *gin.Context) bool {
	path := c.Request.URL.Path
	return path == "/v1/messages" || path == "/v1/models" && (c.GetHeader("X-Api-Key") != "" || c.GetHeader("Anthropic-Version") != "")
}

// catalogPage 只包含客户端提供的公开型号。空 cursor 表示第一页，绝不传到上游。
type catalogPage struct {
	limit  int
	cursor string
	before bool
}

var errCatalogPage = fail(400, "请核对目录页大小和模型游标")

// parseCatalogPage 在探测上游前检查分页语法。使用 ParseQuery 保留非法转义的错误，
// 避免 URL.Query 忽略有问题的游标后意外返回首页。
func parseCatalogPage(query string) (catalogPage, error) {
	page := catalogPage{limit: 20}
	params, err := url.ParseQuery(query)
	if err != nil || len(params["after_id"])+len(params["before_id"]) > 1 || len(params["limit"]) > 1 {
		return catalogPage{}, errCatalogPage
	}
	if params.Has("limit") {
		n, err := strconv.ParseUint(params.Get("limit"), 10, 16)
		if err != nil || n < 1 || n > 1000 {
			return catalogPage{}, errCatalogPage
		}
		page.limit = int(n)
	}
	page.before = params.Has("before_id")
	if page.before || params.Has("after_id") {
		page.cursor = params.Get("after_id")
		if page.before {
			page.cursor = params.Get("before_id")
		}
		if !validName.MatchString(page.cursor) {
			return catalogPage{}, errCatalogPage
		}
	}
	return page, nil
}

// messagesCatalog 在当前客户的完整授权交集上按稳定 ID 顺序切页。
// 过期、越权和未知的游标返回同一提示，不能根据上游的原始目录判断游标归属。
func (page catalogPage) messagesCatalog(c *gin.Context, rows []catalogModel) error {
	lo, hi := 0, len(rows)
	if page.cursor != "" {
		i := slices.IndexFunc(rows, func(row catalogModel) bool { return row.ID == page.cursor })
		if i < 0 {
			return errCatalogPage
		}
		if page.before {
			hi = i
		} else {
			lo = i + 1
		}
	}
	more := hi-lo > page.limit
	if page.before {
		lo = max(lo, hi-page.limit)
	} else {
		hi = min(hi, lo+page.limit)
	}
	data := make([]gin.H, 0, hi-lo)
	var first, last any
	for _, row := range rows[lo:hi] {
		if first == nil {
			first = row.ID
		}
		last = row.ID
		added := time.Unix(row.Created, 0).UTC().Format(time.RFC3339)
		data = append(data, gin.H{"id": last, "type": "model", "display_name": last, "created_at": added})
	}
	c.JSON(200, gin.H{"data": data, "first_id": first, "last_id": last, "has_more": more})
	return nil
}
