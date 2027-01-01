// 本文件只转换客户端自行执行的函数定义和工具选择约束。JSON Schema 是数据，
// 网关不代执行函数，也不允许把搜索、代码执行等另计费服务伪装成工具选择项。
package wire

import (
	"maps"
	"regexp"
)

// Messages 支持比 OpenAI 更长的工具名，跨协议不能截断名称，否则可能调用另一个工具。
var requestToolName = regexp.MustCompile("^[a-zA-Z0-9_-]{1,128}$")

// validToolName 同时检查历史调用与本轮工具定义。历史中的函数不必仍在本轮清单中。
func (s *requestShape) validToolName(p Protocol, name string) bool {
	if !requestToolName.MatchString(name) || p != Messages && len(name) > 64 {
		return false
	}
	if len(name) > 64 {
		s.nativeOnly = true
	}
	return true
}

// readTools 拒绝同名定义、非函数工具和无效选择。禁用并行时必须把约束传给目标协议，
// 不能只保留工具名，否则客户端会收到它没有准备处理的多个并发调用。
func (s *requestShape) readTools(p Protocol) bool {
	s.allowed = make(map[string]functionRef)
	if raw, present := s.body["tools"]; present {
		tools, ok := raw.([]any)
		if !ok {
			return false
		}
		if p == Responses {
			tools, ok = s.expandTools(tools)
			if !ok {
				return false
			}
		}
		for _, value := range tools {
			tool := s.readTool(p, reqMap(value))
			name := reqString(tool["name"])
			if !s.validToolName(p, name) || s.allowed[name].name != "" {
				return false
			}
			ref := functionRef{name: name}
			if p == Responses {
				ref = s.functions[name]
			}
			s.allowed[name] = ref
			s.tools = append(s.tools, tool)
		}
	}
	if parallel, present := s.body["parallel_tool_calls"].(bool); present {
		s.parallel = &parallel
	}
	raw, present := s.body["tool_choice"]
	if !present {
		return true
	}
	choice := reqMap(raw)
	if p == Messages {
		if !reqFields(choice, "type", "name", "disable_parallel_tool_use") || !reqOptionalBool(choice, "disable_parallel_tool_use") {
			return false
		}
		if disabled, ok := choice["disable_parallel_tool_use"].(bool); ok {
			parallel := !disabled
			s.parallel = &parallel
		}
		if _, hasName := choice["name"]; hasName != (choice["type"] == "tool") {
			return false
		}
		switch choice["type"] {
		case "auto", "none":
			s.choice = reqString(choice["type"])
		case "any":
			s.choice = "required"
		case "tool":
			s.choice, s.namedTool = "function", reqString(choice["name"])
		default:
			return false
		}
		if s.choice == "none" && s.parallel != nil ||
			(s.choice == "required" || s.choice == "function") && reqEnum(reqMap(s.body["thinking"])["type"], "enabled", "adaptive") {
			return false
		}
	} else if reqEnum(raw, "auto", "none", "required") {
		s.choice = reqString(raw)
	} else {
		if choice["type"] != "function" {
			return false
		}
		if p == Chat {
			if !reqFields(choice, "type", "function") || !reqFields(reqMap(choice["function"]), "name") {
				return false
			}
			choice = reqMap(choice["function"])
		} else {
			if !reqFields(choice, "type", "name", "namespace") {
				return false
			}
			if _, ok := choice["namespace"]; ok && reqString(choice["namespace"]) == "" {
				return false
			}
			// 选择项可能同时用于原生编码，别名只属于转换副本。
			choice = maps.Clone(choice)
			choice["name"] = s.alias(reqString(choice["namespace"]), reqString(choice["name"]))
		}
		s.choice, s.namedTool = "function", reqString(choice["name"])
	}
	// 上游可能返回与 tool_choice 相反的调用。保留原定义用于编码，单独收紧回包清单。
	switch s.choice {
	case "none":
		s.allowed = nil
	case "required":
		return len(s.allowed) > 0
	case "function":
		ref, ok := s.allowed[s.namedTool]
		if !ok {
			return false
		}
		s.allowed = map[string]functionRef{s.namedTool: ref}
	}
	return true
}

// readTool 统一为扁平的函数对象。带 type 的 Claude 工具只允许 custom，日期化的
// 服务器工具或带远程调用方的工具不能借客户端定义绕过平台的能力边界。
func (s *requestShape) readTool(p Protocol, t requestObject) requestObject {
	if !stripRequestCache(t) {
		return nil
	}
	schemaKey := "parameters"
	switch p {
	case Chat:
		if t["type"] != "function" || !reqFields(t, "type", "function") {
			return nil
		}
		t = reqMap(t["function"])
		if !reqFields(t, "name", "description", "parameters", "strict") {
			return nil
		}
	case Responses:
		if t["type"] != "function" || !reqFields(t, "type", "name", "description", "parameters", "strict") {
			return nil
		}
	case Messages:
		schemaKey = "input_schema"
		if !reqFields(t, "type", "name", "description", schemaKey, "strict", "defer_loading", "eager_input_streaming", "allowed_callers", "input_examples") {
			return nil
		}
		if kind, ok := t["type"]; ok && kind != "custom" {
			return nil
		}
		if deferred, ok := t["defer_loading"]; ok && deferred != false {
			return nil
		}
		if !reqOptionalBool(t, "eager_input_streaming") {
			return nil
		}
		if raw, ok := t["allowed_callers"]; ok {
			callers, valid := raw.([]any)
			if !valid || len(callers) != 1 || callers[0] != "direct" {
				return nil
			}
		}
		if raw, ok := t["input_examples"]; ok {
			examples, valid := raw.([]any)
			if !valid {
				return nil
			}
			for _, v := range examples {
				if reqMap(v) == nil {
					return nil
				}
			}
			s.nativeOnly = true
		}
		if t["eager_input_streaming"] == true {
			s.nativeOnly = true
		}
	}
	f := requestObject{"name": t["name"]}
	if d, has := t["description"]; has {
		if _, ok := d.(string); !ok {
			return nil
		}
		f["description"] = d
	}
	if strict, has := t["strict"]; has {
		if !reqOptionalBool(t, "strict") {
			return nil
		}
		f["strict"] = strict
	}
	if raw, has := t[schemaKey]; has {
		schema := reqMap(raw)
		if schema == nil {
			return nil
		}
		if kind, typed := schema["type"]; typed && kind != "object" || !typed && p == Messages {
			return nil
		}
		f["parameters"] = schema
	} else if p == Messages {
		return nil
	}
	return f
}

// writeTools 逐一重建工具。省略 parameters 的 OpenAI 函数表示无参数，而 Messages
// 要求显式对象。Responses 可能自动收紧 schema，来自其他协议时显式保留非严格默认值。
func (s *requestShape) writeTools(dst requestObject, target Protocol) {
	if len(s.tools) == 0 {
		return
	}
	tools := make([]requestObject, 0, len(s.tools))
	for _, raw := range s.tools {
		f := maps.Clone(raw)
		switch target {
		case Chat:
			f = requestObject{"type": "function", "function": f}
		case Responses:
			f["type"] = "function"
			if _, ok := f["strict"]; !ok {
				f["strict"] = false
			}
		case Messages:
			schema := maps.Clone(reqMap(f["parameters"]))
			if schema == nil {
				schema = requestObject{"properties": requestObject{}, "additionalProperties": false}
			}
			schema["type"] = "object"
			f["input_schema"] = schema
			delete(f, "parameters")
		}
		tools = append(tools, f)
	}
	dst["tools"] = tools
	if target == Messages {
		if s.choice == "" && s.parallel == nil {
			return
		}
		choice := requestObject{"type": s.choice}
		switch s.choice {
		case "":
			choice["type"] = "auto"
		case "required":
			choice["type"] = "any"
		case "function":
			choice["type"], choice["name"] = "tool", s.namedTool
		}
		if s.parallel != nil && s.choice != "none" {
			choice["disable_parallel_tool_use"] = !*s.parallel
		}
		dst["tool_choice"] = choice
		return
	}
	if s.parallel != nil {
		dst["parallel_tool_calls"] = *s.parallel
	}
	if s.choice == "function" {
		choice := requestObject{"type": "function", "name": s.namedTool}
		if target == Chat {
			choice = requestObject{"type": "function", "function": requestObject{"name": s.namedTool}}
		}
		dst["tool_choice"] = choice
	} else if s.choice != "" {
		dst["tool_choice"] = s.choice
	}
}
