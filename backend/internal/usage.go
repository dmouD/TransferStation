// 客户用量分析只聚合当前会话的请求快照。历史密钥改名、停用或模型调价不会改变已记账的消费。
package station

import (
	"strconv"

	"github.com/gin-gonic/gin"
)

// usageDays 将分析和明细的时间窗口限制为相同的上海自然日，含今天。明细的默认值 0 保留原查询。
func usageDays(c *gin.Context, fallback int) (int, error) {
	if _, exists := c.GetQuery("days"); exists {
		switch c.Query("days") {
		case "1", "7", "30":
			return strconv.Atoi(c.Query("days"))
		}
		return 0, fail(400, "请选择今天、近 7 天或近 30 天")
	}
	return fallback, nil
}

// usageReport 只从固定分组中选择。HTTP 已开始不代表请求成功，完成和截断按网关确认的终态分列。
// 处理中或待核属于独立的资金状态，可能与任一种已交付结果重叠。
// 未结算用量不填零，消费按原始结算口径统计，退款另见钱包。求和转文本避免浏览器丢失整数精度。
func (s *Server) usageReport(c *gin.Context) error {
	days, err := usageDays(c, 7)
	if err != nil {
		return err
	}
	group := c.DefaultQuery("group", "model")
	columns := "r.model AS label, r.model AS value"
	switch group {
	case "key":
		columns = "k.name AS label, k.id::text AS value"
	case "provider":
		columns = "coalesce(v.name,'平台标准价') AS label,coalesce(p.provider,'station') AS value"
	case "model":
	default:
		return fail(400, "请选择模型、商家或密钥分组")
	}
	rows, err := s.rows(c, `SELECT `+columns+`, count(*) AS calls,
 count(*) FILTER(WHERE r.status=200 AND NOT r.limited) AS completed,
 count(*) FILTER(WHERE r.status=200 AND r.limited) AS limited,
 count(*) FILTER(WHERE r.state IN ('pending','review')) AS unresolved,
 round(avg(r.elapsed) FILTER(WHERE r.status=200 AND NOT r.limited))::bigint AS average_ms,
 sum(r.input)::text AS input, sum(r.cached)::text AS cached, sum(r.output)::text AS output,
 sum(r.fee)::text AS fee
 FROM requests r JOIN api_keys k ON k.id=r.key_id AND k.uid=r.uid
 JOIN model_prices p ON p.id=r.price_id LEFT JOIN providers v ON v.id=p.provider
 WHERE r.uid=$1 AND r.created>=current_date-($2::int-1)
 GROUP BY 1,2 ORDER BY sum(r.fee) DESC,count(*) DESC,2`, c.GetInt("uid"), days)
	if err != nil {
		return err
	}
	c.JSON(200, gin.H{"items": rows})
	return nil
}

// requestFilter 追加精确筛选，保留原来的 uid 和文本搜索。历史型号下架或密钥删除后仍能查到自己的请求。
func requestFilter(c *gin.Context) (string, []any, error) {
	days, err := usageDays(c, 0)
	if err != nil {
		return "", nil, err
	}
	model := c.Query("model")
	provider := c.Query("provider")
	if provider != "" && !providerID.MatchString(provider) {
		return "", nil, fail(400, "商家筛选条件无效")
	}
	key, err := strconv.Atoi(c.DefaultQuery("key", "0"))
	if err != nil || key < 0 || key > 2147483647 || (model != "" && !validName.MatchString(model)) {
		return "", nil, fail(400, "模型或密钥筛选条件无效")
	}
	return ` AND ($2::int=0 OR r.created>=current_date-($2::int-1))
 AND ($3::text='' OR r.model=$3) AND ($4::int=0 OR r.key_id=$4)
 AND ($5::text='' OR coalesce(p.provider,'station')=$5)`, []any{days, model, key, provider}, nil
}
