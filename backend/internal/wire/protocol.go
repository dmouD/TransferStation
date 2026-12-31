// Package wire 负责网关与商业线路之间的推理协议转换，不访问数据库、网络或密钥。
// 转换前后均由网关负责租户鉴权、选择授权线路、预扣和最终结算。
package wire

// Protocol 标识入口或线路声明的推理协议。空值及未知值不可用作转发目标。
type Protocol string

// 三种协议均支持普通 JSON 和 SSE，具体参数是否兼容须在预扣前由 Request.Encode 核实。
const (
	Responses Protocol = "responses"
	Chat      Protocol = "chat"
	Messages  Protocol = "messages"
)

// Valid 检查管理端登记或网关选择的协议是否在封闭清单内。
func (p Protocol) Valid() bool { return p.Path() != "" }

// Path 返回固定推理路径。Compact 和免费目录预检由网关单独处理。
func (p Protocol) Path() string {
	switch p {
	case Responses:
		return "/v1/responses"
	case Chat:
		return "/v1/chat/completions"
	case Messages:
		return "/v1/messages"
	}
	return ""
}

// Supports 检查协议组合是否存在转换路径，不承诺特定工具或生成参数可跨协议传递。
func (p Protocol) Supports(target Protocol) bool { return p.Valid() && target.Valid() }
