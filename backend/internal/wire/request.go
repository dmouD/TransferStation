// 本文件负责归一化输出上限和流式选项。所有请求转换都在预扣及付费 POST 之前完成。
package wire

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
)

// Request 保存入口请求和网关实际采用的输出上限，供预扣及不同线路的兼容性预检复用。
type Request struct {
	MaxOutput int // Token 数，不超过服务端开放的模型上限。
	Stream    bool
	source    Protocol
	compact   bool          // 只由固定入口设置。预扣采用模型上限，不能发送普通推理的输出控制项。
	native    requestObject // 仅 Responses 保存已核验的原生结构。客户端身份已移除，后续只读。
	shape     func() (*requestShape, error)
}

// requestObject 保存独立解码的 JSON 对象，所有数字均为 json.Number。工具参数和
// JSON Schema 中的大整数不能经过 float64，否则跨协议回填时可能指向不同的业务记录。
type requestObject = map[string]any

// requestShape 在入口清理一次，之后只读。原生协议保留校验后的消息分块，跨协议
// 根据同一份历史重建。nativeOnly 表示历史或选项无法在另一种协议表达。
type requestShape struct {
	body       requestObject
	history    []requestTurn
	tools      []requestObject
	functions  map[string]functionRef // 检查展开时的重名冲突，包含仅在历史中出现的工具。
	allowed    map[string]functionRef // 只含本轮声明且工具选择允许的函数，回包时只读。
	priorIDs   map[string]bool        // 已有结果的历史调用，工具编号不能跨轮重复使用。
	choice     string
	namedTool  string
	parallel   *bool
	nativeOnly bool
	noMessages bool // 例如历史里的调用编号不是合法的 tool_use_id，不能截短或重新编号。
	noChat     bool // Chat 同一条助手消息的文本必须先于全部工具调用。
}

// 错误只使用固定文案，不带客户内容、授权、模型映射或工具参数。
var (
	errInvalid     = errors.New("请求格式无效或包含未开放的参数")
	errUnsupported = errors.New("该线路无法完整保留请求中的协议能力")
)

// Parse 按入口协议取得实际输出上限和流式选项。limit 是服务端模型上限，单位为 Token。
func Parse(p Protocol, body map[string]json.RawMessage, limit int) (*Request, error) {
	return parseRequest(p, body, limit, false)
}

// ParseCompact 仅接受原生压缩接口的能力。固定输出上限由服务端型号提供，不接受流式请求。
func ParseCompact(body map[string]json.RawMessage, limit int) (*Request, error) {
	return parseRequest(Responses, body, limit, true)
}

// parseRequest 入口和出站共用一份按字段解码的快照。先验证原生结构，再按需判断是否能转换，
// 避免未知扩展在所有跨协议线路都不兼容时直接进入原生线路。
func parseRequest(p Protocol, body map[string]json.RawMessage, limit int, compact bool) (*Request, error) {
	if !p.Valid() || body == nil || limit <= 0 {
		return nil, errInvalid
	}
	r := &Request{source: p, MaxOutput: limit, compact: compact}
	if raw, ok := body["stream"]; ok {
		if json.Unmarshal(raw, &r.Stream) != nil || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return nil, errInvalid
		}
	}
	field := "max_output_tokens"
	switch p {
	case Messages:
		field = "max_tokens"
	case Chat:
		field = "max_completion_tokens"
		if _, hasOld := body["max_tokens"]; hasOld {
			if _, hasNew := body[field]; hasNew {
				return nil, errInvalid
			}
			field = "max_tokens"
		}
	}
	if raw, ok := body[field]; ok {
		var max int
		if json.Unmarshal(raw, &max) != nil || max <= 0 || max > limit {
			return nil, errInvalid
		}
		r.MaxOutput = max
	} else if p == Messages {
		return nil, errInvalid
	}
	decoded, err := decodeFields(body)
	if err != nil {
		return nil, err
	}
	if p == Responses {
		s := &requestShape{body: decoded}
		if !s.readOptions(r, true) || !nativeResponses(decoded, compact) {
			return nil, errInvalid
		}
		r.native = decoded
	}
	// 转换只修改顶层副本与单独复制的工具定义。原生快照须能在其他候选预检后照常编码。
	r.shape = sync.OnceValues(func() (*requestShape, error) {
		s := &requestShape{body: maps.Clone(decoded)}
		if !s.readOptions(r, false) || !s.readTools(r.source) || !s.readHistory(r.source) {
			return nil, errInvalid
		}
		// 所有历史别名已完成冲突检查，只保留回包真正需要的本轮允许集。
		s.functions = nil
		return s, nil
	})
	if p != Responses {
		if _, err := r.shape(); err != nil {
			return nil, err
		}
	}
	return r, nil
}

// requestNumbers 让 v2 在遇到数字时按 json.Number 解码，避免将大整数或极小数舍入到
// float64。ErrUnsupported 指示标准库继续使用选定类型的默认解码器，保留严格的对象键检查。
var requestNumbers = jsonv2.WithUnmarshalers(jsonv2.UnmarshalFromFunc(func(dec *jsontext.Decoder, dst *any) error {
	if dec.PeekKind() == jsontext.KindNumber {
		*dst = json.Number("")
	}
	return errors.ErrUnsupported
}))

// decodeFields 将各字段解码为独立数据。即使调用方只提供单个原始字段，仍要求字段内
// 无重复键、非法 Unicode 或尾随数据，不把嵌套 RawMessage 直接交给上游。
func decodeFields(raw map[string]json.RawMessage) (requestObject, error) {
	body := make(requestObject, len(raw))
	for key, data := range raw {
		var v any
		if jsonv2.Unmarshal(data, &v, requestNumbers) != nil {
			return nil, errInvalid
		}
		body[key] = v
	}
	return body, nil
}

// Compatible 在选路时只检查已解析的历史、工具和少量生成参数，不序列化提示词。
// Compact 只能沿用原生线路。前序响应的归属仍须在网关结合真实客户身份检查。
func (r *Request) Compatible(target Protocol) bool {
	if r == nil || r.shape == nil || !r.source.Supports(target) {
		return false
	}
	if r.source == target {
		return true
	}
	if r.compact {
		return false
	}
	s, err := r.shape()
	return err == nil && s.foreignOptions(make(requestObject), r.source, target)
}

// foreignOptions 复用预检和实际编码的兼容条件。部分限制来自历史内容，不能只看工具定义。
func (s *requestShape) foreignOptions(dst requestObject, source, target Protocol) bool {
	return !s.nativeOnly && !(s.noMessages && target == Messages) && !(s.noChat && target == Chat) &&
		s.writeOptions(dst, source, target)
}

// Encode 按选中线路重建推理正文。模型映射、缓存隔离值及安全标识均由网关提供。
// 可针对同一份请求并发试算多种目标协议。失败只返回固定错误，不包含原始报文。
func (r *Request) Encode(target Protocol, model, cacheKey, safetyID string) ([]byte, error) {
	if r == nil || r.shape == nil || !r.source.Supports(target) || strings.TrimSpace(model) == "" ||
		r.compact && target != Responses {
		return nil, errUnsupported
	}
	var dst requestObject
	if target == Responses && r.source == Responses {
		dst = maps.Clone(r.native)
	} else {
		s, err := r.shape()
		if err != nil {
			return nil, err
		}
		if target == r.source {
			dst = maps.Clone(s.body)
		} else {
			dst = make(requestObject)
			if !s.foreignOptions(dst, r.source, target) {
				return nil, errUnsupported
			}
			s.writeHistory(dst, target)
			s.writeTools(dst, target)
		}
	}

	// 预扣用的上限必须与实际发送的参数一致。Chat 的 n 默认就是 1，部分新模型
	// 拒绝显式 n=1。流式强制索取最终 usage，即使调用方请求关闭，也不能失去计量。
	dst["model"] = model
	if !r.compact {
		dst["stream"] = r.Stream
	}
	switch target {
	case Responses:
		if !r.compact {
			dst["max_output_tokens"] = r.MaxOutput
		}
		if r.source != Responses {
			dst["store"] = false
		}
	case Chat:
		if _, legacy := dst["max_tokens"]; legacy {
			dst["max_tokens"] = r.MaxOutput
		} else {
			dst["max_completion_tokens"] = r.MaxOutput
		}
		if r.Stream {
			options := requestObject{"include_usage": true}
			if x, ok := reqMap(dst["stream_options"])["include_obfuscation"]; ok {
				options["include_obfuscation"] = x
			}
			dst["stream_options"] = options
		}
	case Messages:
		dst["max_tokens"] = r.MaxOutput
	}
	if target != Messages {
		if cacheKey != "" {
			dst["prompt_cache_key"] = cacheKey
		}
		if safetyID != "" && !r.compact {
			dst["safety_identifier"] = safetyID
		}
	}
	out, err := json.Marshal(dst)
	if err != nil {
		return nil, errInvalid
	}
	return out, nil
}

// reqMap 返回对象，类型错误或显式 null 返回 nil。调用方只读取，写入必须先校验类型。
func reqMap(v any) requestObject { m, _ := v.(requestObject); return m }

// reqFields 按大小写精确匹配协议键，避免兼容上游将未知字段当成选路、共享资源或计费指令。
func reqFields(m requestObject, allowed ...string) bool {
	if m == nil {
		return false
	}
	for key := range m {
		if !slices.Contains(allowed, key) {
			return false
		}
	}
	return true
}

// reqString 和 reqEnum 用于不可为空的协议标识符，文本正文另行保留合法空串。
func reqString(v any) string               { s, _ := v.(string); return s }
func reqEnum(v any, values ...string) bool { return slices.Contains(values, reqString(v)) }

// reqOptionalBool 只接受缺省或明确的布尔值，不能把 null、字符串和 0 误判为 false。
func reqOptionalBool(m requestObject, key string) bool {
	value, present := m[key]
	_, ok := value.(bool)
	return !present || ok
}
