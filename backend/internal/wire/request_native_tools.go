// 原生 Responses 仅透传客户自行执行的工具。校验定义和选择指令使用同一份本轮清单，
// 不允许历史工具、同名分组或补充工具改变本轮获准使用的类型。
package wire

// nativeTools 的键为原生分组名和函数名。空组表示普通工具，空名只用于无名称的 local_shell。
type nativeTools map[functionRef]string

// register 同时检查 tools 和 additional_tools，只展开一层仅含函数的 namespace。
// 保留客户提供的原始 JSON Schema，其中属性名称与协议字段同名也不能改变工具类型。
func (tools nativeTools) register(value any, group string) bool {
	list, ok := value.([]any)
	if !ok || list == nil || group != "" && len(list) == 0 {
		return false
	}
	for _, member := range list {
		tool := reqMap(member)
		kind, name := reqString(tool["type"]), reqString(tool["name"])
		if group != "" && kind != "function" {
			return false
		}
		if kind != "local_shell" && !requestToolName.MatchString(name) {
			return false
		}
		ref := functionRef{group, name}
		if _, defined := tools[ref]; defined {
			return false
		}
		if desc, exists := tool["description"]; exists && desc != nil {
			if _, ok := desc.(string); !ok {
				return false
			}
		}
		if raw, exists := tool["allowed_callers"]; exists {
			callers, ok := raw.([]any)
			if !ok || len(callers) != 1 || callers[0] != "direct" {
				return false
			}
		}
		if flag, set := tool["defer_loading"]; set && flag != false {
			return false
		}
		switch kind {
		case "namespace":
			if !reqFields(tool, "type", "name", "description", "tools") || !tools.register(tool["tools"], name) {
				return false
			}
		case "local_shell":
			if !reqFields(tool, "type") {
				return false
			}
		case "custom":
			if !reqFields(tool, "type", "name", "description", "format", "allowed_callers", "defer_loading") {
				return false
			}
			if format, set := tool["format"]; set && !customFormat(reqMap(format)) {
				return false
			}
		case "function":
			if !reqFields(tool, "type", "name", "description", "parameters", "strict", "allowed_callers", "defer_loading") ||
				!reqOptionalBool(tool, "strict") {
				return false
			}
			if raw, exists := tool["parameters"]; exists {
				schema := reqMap(raw)
				if typ, typed := schema["type"]; schema == nil || typed && typ != "object" {
					return false
				}
			}
		default:
			return false
		}
		tools[ref] = kind
	}
	return true
}

// customFormat 允许纯文本或内联语法。定义是传给模型的数据，不加载外部引用或执行语法。
func customFormat(format requestObject) bool {
	switch format["type"] {
	case "text":
		return reqFields(format, "type")
	case "grammar":
		return reqFields(format, "type", "definition", "syntax") && reqString(format["definition"]) != "" && reqEnum(format["syntax"], "lark", "regex")
	}
	return false
}

// permits 显式选择必须精确匹配已声明的本地工具。限定列表只能缩小范围，不能内嵌其他定义。
func (tools nativeTools) permits(value any) bool {
	if reqEnum(value, "auto", "none") {
		return true
	}
	if value == "required" {
		return len(tools) > 0
	}
	choice := reqMap(value)
	if choice["type"] != "allowed_tools" {
		return tools.matches(choice)
	}
	list, ok := choice["tools"].([]any)
	if !ok || len(list) == 0 || !reqFields(choice, "type", "mode", "tools") || !reqEnum(choice["mode"], "auto", "required") {
		return false
	}
	for _, entry := range list {
		if !tools.matches(reqMap(entry)) {
			return false
		}
	}
	return true
}

// matches 使用原生名称，禁止用一个分组的声明选择另一个分组或未声明的托管工具。
func (tools nativeTools) matches(choice requestObject) bool {
	kind := reqString(choice["type"])
	if kind == "local_shell" {
		return reqFields(choice, "type") && tools[functionRef{}] == kind
	}
	if !reqEnum(kind, "function", "custom") || !reqFields(choice, "type", "name", "namespace") {
		return false
	}
	group := reqString(choice["namespace"])
	if _, set := choice["namespace"]; set && group == "" {
		return false
	}
	name := reqString(choice["name"])
	return name != "" && tools[functionRef{group, name}] == kind
}
