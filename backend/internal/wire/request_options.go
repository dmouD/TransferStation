// 本文件校验生成控制项并按协议映射，不允许外部客户端通过扩展键指定上游、服务加速档、
// 已存对话、托管资源或其他没有定价的功能。所有拒绝都发生在预扣之前。
package wire

import (
	"encoding/json"
	"maps"
	"math"
	"strings"
)

// readOptions 只保留本服务有计量依据的选项。模型和输出上限在 Encode 重新写入，
// 终端提交的用户身份、调试元数据和缓存标识不能跨越客户边界或写入共享上游。
// native 只在首次核验原生 Responses 时为真，转换阶段仍须满足可无损转换的子集。
func (s *requestShape) readOptions(r *Request, native bool) bool {
	b := s.body
	if _, set := b["cache_control"]; set && r.source == Responses {
		return false
	}
	if strings.TrimSpace(reqString(b["model"])) == "" || !stripRequestCache(b) {
		return false
	}
	for k, v := range b {
		switch k {
		case "model", "stream", "tools", "tool_choice":
			// Parse、readTools 分别验证结构和取值。
		case "metadata", "client_metadata":
			if reqMap(v) == nil {
				return false
			}
			for _, field := range reqMap(v) {
				if _, ok := field.(string); !ok {
					return false
				}
			}
			delete(b, k)
		case "user", "safety_identifier", "prompt_cache_key":
			if native && v == nil {
				delete(b, k)
				continue
			}
			if reqString(v) == "" {
				return false
			}
			delete(b, k)
		case "temperature":
			if !reqNumeric(v, 0, 2) || r.source == Messages && !reqNumeric(v, 0, 1) {
				return false
			}
		case "top_p":
			if !reqNumeric(v, 0, 1) {
				return false
			}
		case "service_tier":
			if r.source == Messages && !reqEnum(v, "auto", "standard_only") ||
				r.source != Messages && !reqEnum(v, "auto", "default") {
				return false
			}
		case "messages":
			if r.source == Responses {
				return false
			}
		case "max_tokens":
			if r.source == Responses {
				return false
			}
		case "store", "parallel_tool_calls":
			if r.source == Messages || !reqOptionalBool(b, k) || k == "store" && v != false {
				return false
			}
		case "stream_options":
			opts := reqMap(v)
			if !r.Stream || r.source == Messages || !reqFields(opts, "include_usage", "include_obfuscation") ||
				!reqOptionalBool(opts, "include_usage") || !reqOptionalBool(opts, "include_obfuscation") {
				return false
			}
			if _, supplied := opts["include_usage"]; supplied && r.source != Chat {
				return false
			}
		default:
			switch r.source {
			case Messages:
				if !s.messageOption(k, v, r.MaxOutput) {
					return false
				}
			case Chat:
				if !s.chatOption(k, v) {
					return false
				}
			case Responses:
				if !responseOption(k, v) && !(native && nativeOption(k, v)) {
					return false
				}
			}
		}
	}
	return true
}

// stripRequestCache 仅从协议规定的位置移除临时缓存写标记。平台尚未对缓存创建单独定价，
// 因此接受 Claude Code 附带的标准提示，但不要求上游写入 5 分钟或 1 小时缓存。
func stripRequestCache(m requestObject) bool {
	raw, exists := m["cache_control"]
	if !exists {
		return true
	}
	cache := reqMap(raw)
	if !reqFields(cache, "type", "ttl") || cache["type"] != "ephemeral" {
		return false
	}
	if ttl, ok := cache["ttl"]; ok && !reqEnum(ttl, "5m", "1h") {
		return false
	}
	delete(m, "cache_control")
	return true
}

// reqNumeric 只对采样参数检查范围，出站仍使用原始十进制 JSON 数字。
func reqNumeric(v any, low, high float64) bool {
	n, ok := v.(json.Number)
	x, err := n.Float64()
	return ok && err == nil && x >= low && x <= high
}

// reqInteger 对预算、候选数等要求整数的字段拒绝小数、字符串以及越界值。
func reqInteger(v any, low, high int64) bool {
	n, ok := v.(json.Number)
	x, err := n.Int64()
	return ok && err == nil && x >= low && x <= high
}

// reqStops 读取完整停止序列。Messages 只接受数组，Chat 还可提交单个字符串。
func reqStops(v any, chat bool) bool {
	if chat && reqString(v) != "" {
		return true
	}
	items, ok := v.([]any)
	if !ok || chat && len(items) > 4 {
		return false
	}
	for _, x := range items {
		if reqString(x) == "" {
			return false
		}
	}
	return true
}

// messageOption 校验 Claude 的生成配置。单独的强度档可跨协议传递，明确的思考预算、
// 展示方式和结构化输出仍需原生协议。不能把预算换算成近似档位。
func (s *requestShape) messageOption(k string, v any, maxOutput int) bool {
	switch k {
	case "system":
		return true // 与消息正文一起检查每个文本块。
	case "stop_sequences":
		return reqStops(v, false)
	case "top_k":
		s.nativeOnly = true
		return reqInteger(v, 0, math.MaxInt32)
	case "thinking":
		m := reqMap(v)
		if m["type"] == "disabled" {
			return reqFields(m, "type")
		}
		if display, ok := m["display"]; ok {
			if !reqEnum(display, "summarized", "omitted") {
				return false
			}
			s.nativeOnly = true
		}
		switch m["type"] {
		case "adaptive":
			return reqFields(m, "type", "display")
		case "enabled":
			s.nativeOnly = true
			return reqFields(m, "type", "budget_tokens", "display") && reqInteger(m["budget_tokens"], 1024, int64(maxOutput)-1)
		}
	case "output_config":
		m := reqMap(v)
		if !reqFields(m, "effort", "format") {
			return false
		}
		if effort, ok := m["effort"]; ok && !sharedEffort(effort) {
			return false
		}
		if format, ok := m["format"]; ok {
			f := reqMap(format)
			if !reqFields(f, "type", "schema") || f["type"] != "json_schema" || reqMap(f["schema"]) == nil {
				return false
			}
			s.nativeOnly = true
		}
		return true
	}
	return false
}

// chatOption 保持单次请求只有一个候选。Chat 专有的采样与诊断参数仅能发往原生上游。
func (s *requestShape) chatOption(k string, v any) bool {
	switch k {
	case "max_completion_tokens":
		return true
	case "n":
		delete(s.body, "n")
		return reqInteger(v, 1, 1)
	case "modalities":
		items, ok := v.([]any)
		return ok && len(items) == 1 && items[0] == "text"
	case "stop":
		return reqStops(v, true)
	case "reasoning_effort":
		return reqEffort(v)
	case "verbosity":
		return reqEnum(v, "low", "medium", "high")
	case "response_format":
		return validRequestFormat(reqMap(v), true)
	case "seed":
		s.nativeOnly = true
		return reqInteger(v, math.MinInt64, math.MaxInt64)
	case "frequency_penalty", "presence_penalty":
		s.nativeOnly = true
		return reqNumeric(v, -2, 2)
	case "logprobs":
		s.nativeOnly = s.nativeOnly || v == true
		return reqOptionalBool(s.body, k)
	case "top_logprobs":
		s.nativeOnly = true
		return reqInteger(v, 0, 20) && s.body["logprobs"] == true
	}
	return false
}

// responseOption 校验原生与转换共用的选项。网关另行核对实际续聊归属。
func responseOption(k string, v any) bool {
	switch k {
	case "input", "max_output_tokens":
		return true
	case "instructions":
		_, ok := v.(string)
		return ok
	case "background":
		return v == false
	case "previous_response_id":
		return v == nil
	case "truncation":
		return v == "disabled"
	case "include":
		items, ok := v.([]any)
		// Codex 可能始终请求在有推理条目时附带密文。目标协议没有该条目时不合成，
		// 输入中已有的密文则由 readResponseItem 拒绝，不能降级成可见文本或丢弃。
		return ok && (len(items) == 0 || len(items) == 1 && items[0] == "reasoning.encrypted_content")
	case "reasoning":
		m := reqMap(v)
		effort, set := m["effort"]
		// Codex 的 auto 仅请求服务在支持时返回自动摘要。其他协议没有这个返回字段，
		// 不合成摘要，也不丢弃 detailed 等明确的摘要要求，后者只能走原生线路。
		summary, asked := m["summary"]
		return reqFields(m, "effort", "summary") && (!set || reqEffort(effort)) && (!asked || summary == "auto")
	case "text":
		m := reqMap(v)
		format, hasFormat := m["format"]
		verbosity, hasVerbosity := m["verbosity"]
		return reqFields(m, "format", "verbosity") && (!hasFormat || validRequestFormat(reqMap(format), false)) &&
			(!hasVerbosity || reqEnum(verbosity, "low", "medium", "high"))
	}
	return false
}

// sharedEffort 只映射三种协议都声明的相对强度。具体模型支持的档位和实际用量可能不同，
// 不降低请求档位，也不改变已预扣的最大输出 Token 数或在上游拒绝后重试。
func sharedEffort(v any) bool {
	return reqEnum(v, "low", "medium", "high", "xhigh", "max")
}

// reqEffort 还允许 OpenAI 特有的 none 和 minimal，后者没有等价的 Messages 强度。
func reqEffort(v any) bool {
	return sharedEffort(v) || reqEnum(v, "none", "minimal")
}

// validRequestFormat 校验 OpenAI 结构化输出。schema 是用户提供的数据定义，
// 不把其中的属性名解释成协议指令或主动修改大整数和约束。
func validRequestFormat(f requestObject, chat bool) bool {
	if reqEnum(f["type"], "text", "json_object") {
		return reqFields(f, "type")
	}
	if f["type"] != "json_schema" {
		return false
	}
	if chat {
		if !reqFields(f, "type", "json_schema") {
			return false
		}
		f = reqMap(f["json_schema"])
		if !reqFields(f, "name", "description", "schema", "strict") {
			return false
		}
	} else if !reqFields(f, "type", "name", "description", "schema", "strict") {
		return false
	}
	if d, exists := f["description"]; exists {
		if _, ok := d.(string); !ok {
			return false
		}
	}
	return reqString(f["name"]) != "" && reqMap(f["schema"]) != nil && reqOptionalBool(f, "strict")
}

// writeOptions 为跨协议请求重建语义等价的生成参数。没有对应字段时拒绝该候选线路，
// 由调用方在发起推理之前继续选择，不能在 POST 后因上游不接受参数而重试。
func (s *requestShape) writeOptions(dst requestObject, source, target Protocol) bool {
	b := s.body
	for _, key := range []string{"temperature", "top_p", "service_tier"} {
		if v, ok := b[key]; ok {
			dst[key] = v
		}
	}
	if target == Messages {
		if temp, ok := b["temperature"]; ok && !reqNumeric(temp, 0, 1) {
			return false
		}
		if dst["service_tier"] == "default" {
			dst["service_tier"] = "standard_only"
		}
	} else if dst["service_tier"] == "standard_only" {
		dst["service_tier"] = "default"
	}
	if obfuscate, ok := reqMap(b["stream_options"])["include_obfuscation"]; ok {
		if target == Messages {
			return false
		}
		dst["stream_options"] = requestObject{"include_obfuscation": obfuscate}
	}
	stops, ok := b["stop"]
	if source == Messages {
		stops, ok = b["stop_sequences"]
	}
	if ok {
		if text, single := stops.(string); single {
			stops = []any{text}
		}
		switch target {
		case Responses:
			if len(stops.([]any)) != 0 {
				return false
			}
		case Chat:
			if !reqStops(stops, true) {
				return false
			}
			dst["stop"] = stops
		case Messages:
			dst["stop_sequences"] = stops
		}
	}
	// 读取完整配置后再合并强度和思考开关，避免依赖 JSON 键顺序。Claude 的 effort 在
	// 关闭思考后仍可影响回答，因此 disabled 与显式强度不能一起折叠成 OpenAI 的 none。
	effort, verbosity, format := b["reasoning_effort"], b["verbosity"], reqMap(b["response_format"])
	if source == Messages {
		effort = reqMap(b["output_config"])["effort"]
		switch reqMap(b["thinking"])["type"] {
		case "disabled":
			if effort != nil {
				return false
			}
			effort = "none"
		case "adaptive":
			// 明确档位时由目标模型按该档调节推理量；没有档位时不能推测默认强度。
			if effort == nil {
				return false
			}
		}
	}
	if source == Responses {
		effort = reqMap(b["reasoning"])["effort"]
		text := reqMap(b["text"])
		verbosity, format = text["verbosity"], reqMap(text["format"])
	}
	if target == Messages {
		if verbosity != nil || format != nil && format["type"] != "text" {
			return false
		}
		switch {
		case effort == nil:
			return true
		case effort == "none":
			dst["thinking"] = requestObject{"type": "disabled"}
		case sharedEffort(effort):
			dst["output_config"] = requestObject{"effort": effort}
		default:
			return false
		}
		return true
	}
	if target == Chat {
		if effort != nil {
			dst["reasoning_effort"] = effort
		}
		if verbosity != nil {
			dst["verbosity"] = verbosity
		}
		if format != nil {
			if format["type"] == "json_schema" {
				schema := maps.Clone(format)
				delete(schema, "type")
				format = requestObject{"type": "json_schema", "json_schema": schema}
			}
			dst["response_format"] = format
		}
		return true
	}
	if effort != nil {
		dst["reasoning"] = requestObject{"effort": effort}
	}
	text := requestObject{}
	if verbosity != nil {
		text["verbosity"] = verbosity
	}
	if format != nil {
		if format["type"] == "json_schema" {
			format = maps.Clone(reqMap(format["json_schema"]))
			format["type"] = "json_schema"
		}
		text["format"] = format
	}
	if len(text) > 0 {
		dst["text"] = text
	}
	return true
}
