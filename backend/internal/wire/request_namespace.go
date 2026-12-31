// Codex 将同一组客户端函数放在 namespace 中。此处限制可执行的工具类型，
// 并为没有分组的协议生成仅限该请求的可逆名称映射，绝不代客户调用工具。
package wire

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
)

// ClientTools 限制原生 Responses 的工具和补充工具。命名空间仅能包含一层客户端函数，
// 不能借分组引入不在价表内的搜索、远程执行或其他需要共享账户权限的工具。
func ClientTools(raw json.RawMessage) bool {
	var list []map[string]json.RawMessage
	if json.Unmarshal(raw, &list) != nil || list == nil {
		return false
	}
	for _, t := range list {
		var kind string
		if json.Unmarshal(t["type"], &kind) != nil || t["additional_tools"] != nil {
			return false
		}
		switch kind {
		case "function", "custom", "local_shell":
			if t["tools"] != nil {
				return false
			}
		case "namespace":
			var inner []map[string]json.RawMessage
			if json.Unmarshal(t["tools"], &inner) != nil || len(inner) == 0 {
				return false
			}
			for _, f := range inner {
				// JSON null 不会清空已有字符串，每个成员都从零值开始检查。
				var member string
				if json.Unmarshal(f["type"], &member) != nil || member != "function" || f["tools"] != nil || f["additional_tools"] != nil {
					return false
				}
			}
		default:
			return false
		}
	}
	return true
}

// functionRef 区分同名函数在不同分组中的含义，普通函数的 namespace 为空。
type functionRef struct{ namespace, name string }

// alias 先保留可读的组名和函数名，超过目标的 64 字符上限时加摘要避免同前缀撞名。
// 任何冲突（包括与普通函数或历史调用撞名）都只让原生线路可用，不猜测客户端想运行哪个函数。
func (s *requestShape) alias(ns, name string) string {
	if !s.validToolName(Responses, name) {
		return ""
	}
	alias := name
	if ns != "" {
		if !requestToolName.MatchString(ns) {
			return ""
		}
		alias = fmt.Sprintf("ns%d_%s_%s", len(ns), ns, name)
		if len(alias) > 64 {
			sum := sha256.Sum256([]byte(alias))
			alias = fmt.Sprintf("ns_%x_%s", sum[:8], name[:min(len(name), 44)])
		}
	}
	if s.functions == nil {
		s.functions = make(map[string]functionRef)
	}
	ref := functionRef{ns, name}
	if old, ok := s.functions[alias]; ok && old != ref {
		return ""
	}
	s.functions[alias] = ref
	return alias
}

// expandTools 只对跨协议的 Responses 进行展开。限定展开后描述的字节数，以防一个很长的
// 分组说明随大量成员重复复制。最终请求仍经过网关的完整编码大小检查。
func (s *requestShape) expandTools(tools []any) ([]any, bool) {
	flat := make([]any, 0, len(tools))
	size := 0
	for _, value := range tools {
		t := reqMap(value)
		if t["type"] != "namespace" {
			if s.alias("", reqString(t["name"])) == "" {
				return nil, false
			}
			flat = append(flat, value)
			continue
		}
		ns := reqString(t["name"])
		members, ok := t["tools"].([]any)
		if !reqFields(t, "type", "name", "description", "tools") || ns == "" || !ok || len(members) == 0 {
			return nil, false
		}
		group, valid := t["description"].(string)
		if _, exists := t["description"]; exists && !valid {
			return nil, false
		}
		for _, item := range members {
			f := reqMap(item)
			alias := s.alias(ns, reqString(f["name"]))
			if f["type"] != "function" || alias == "" {
				return nil, false
			}
			f["name"] = alias
			if group != "" {
				desc, valid := f["description"].(string)
				if _, exists := f["description"]; exists && !valid {
					return nil, false
				}
				size += len(group) + 1 + len(desc)
				if size > 16<<20 {
					return nil, false
				}
				f["description"] = group + "\n" + desc
			}
			flat = append(flat, f)
		}
	}
	return flat, true
}

// Reply 只授权本轮工具。历史别名仅用于匹配回填，不能扩大本轮允许上游调用的范围。
// 原生 Responses 的专用工具和 previous_response_id 仍由网关处理，不要求展开其历史。
func (r *Request) Reply(up Protocol, model, id string) *Reply {
	reply := NewReply(up, r.source, model, id)
	if r.source != Responses || up != Responses {
		if s, err := r.shape(); err == nil {
			reply.functions, reply.priorIDs = s.allowed, s.priorIDs
			reply.singleTool = s.parallel != nil && !*s.parallel
		}
	}
	return reply
}
