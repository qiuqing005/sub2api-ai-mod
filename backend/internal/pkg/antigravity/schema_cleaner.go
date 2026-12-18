package antigravity

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/toolschema"
)

// CleanJSONSchema 清理 JSON Schema，移除 Antigravity/Gemini 不支持的字段
// 参考 Antigravity-Manager/src-tauri/src/proxy/common/json_schema.rs 实现
// 确保 schema 符合 JSON Schema draft 2020-12 且适配 Gemini v1internal
func CleanJSONSchema(schema map[string]any) map[string]any {
	if schema == nil {
		return nil
	}
	schema = toolschema.ExpandLocalRefs(schema)
	DeepCleanUndefined(schema)

	// 递归清理
	cleaned := cleanJSONSchemaRecursive(schema)
	result, ok := cleaned.(map[string]any)
	if !ok {
		return nil
	}

	return result
}

// cleanJSONSchemaRecursive 递归核心清理逻辑
// 返回处理后的值 (通常是 input map，但可能修改内部结构)
func cleanJSONSchemaRecursive(value any) any {
	schemaMap, ok := value.(map[string]any)
	if !ok {
		return value
	}

	mergeUnion(schemaMap, "anyOf")
	mergeUnion(schemaMap, "oneOf")
	mergeAllOf(schemaMap)

	// 0.5 [FIX] 处理 Draft 2020-12 的 prefixItems (元组定义)
	if prefixItemsVal, hasPrefix := schemaMap["prefixItems"]; hasPrefix {
		if prefixItems, ok := prefixItemsVal.([]any); ok && len(prefixItems) > 0 {
			itemsVal, hasItems := schemaMap["items"]
			_, itemsIsBool := itemsVal.(bool)
			// 如果没有 items，或者 items 为 nil，或者 items 是布尔值（如 Draft 2020-12 中表示元组闭合的 items: false），
			// 用选出的最佳元组项填充 items，以满足 Gemini 对 array.items 必须为合法 Schema 对象的规范。
			if !hasItems || itemsVal == nil || itemsIsBool {
				best := extractBestSchemaFromUnion(prefixItems)
				if best == nil {
					best = map[string]any{"type": "string"}
				}
				schemaMap["items"] = best
			}
		}
		// 无论 prefixItems 是否为空数组，都彻底删除 prefixItems 关键字以防 Gemini 400
		delete(schemaMap, "prefixItems")
	}

	// 1. [CRITICAL] 深度递归处理子项
	if props, ok := schemaMap["properties"].(map[string]any); ok {
		for _, v := range props {
			cleanJSONSchemaRecursive(v)
		}
	}
	if items, ok := schemaMap["items"]; ok {
		// [FIX] Gemini 期望 "items" 是单个 Schema 对象（列表验证），而不是数组（元组验证）。
		if itemsArr, ok := items.([]any); ok {
			// 策略：将元组 [A, B] 视为 A、B 中的最佳匹配项。
			best := extractBestSchemaFromUnion(itemsArr)
			if best == nil {
				// 回退到通用字符串
				best = map[string]any{"type": "string"}
			}
			// 用处理后的对象替换原有数组
			cleanedBest := cleanJSONSchemaRecursive(best)
			schemaMap["items"] = cleanedBest
		} else {
			cleanJSONSchemaRecursive(items)
		}
	}

	if len(schemaMap) > 0 {
		// 4. [ROBUST] 约束迁移与 const 规范化
		migrateConstraints(schemaMap)

		// 规范化 const 关键字 (Draft 6+ 转换为 Gemini 兼容的 enum: [const])
		if constVal, exists := schemaMap["const"]; exists {
			if _, hasEnum := schemaMap["enum"]; !hasEnum {
				schemaMap["enum"] = []any{constVal}
			} else if constant, ok := constVal.(string); ok {
				if existing, ok := schemaMap["enum"].([]any); ok {
					// Both constraints apply; preserve their intersection before dropping const.
					values := []any{}
					for _, value := range existing {
						if text, ok := value.(string); ok && text == constant {
							values = append(values, constant)
							break
						}
					}
					schemaMap["enum"] = values
				}
			}
			if _, hasType := schemaMap["type"]; !hasType {
				switch constVal.(type) {
				case string:
					schemaMap["type"] = "string"
				case int, int32, int64:
					schemaMap["type"] = "integer"
				case float32, float64:
					schemaMap["type"] = "number"
				case bool:
					schemaMap["type"] = "boolean"
				default:
					schemaMap["type"] = "string"
				}
			}
			delete(schemaMap, "const")
		}

		// 5. [CRITICAL] 白名单过滤
		allowedFields := map[string]bool{
			"type":        true,
			"description": true,
			"properties":  true,
			"required":    true,
			"items":       true,
			"enum":        true,
			"title":       true,
		}
		for k := range schemaMap {
			if !allowedFields[k] {
				delete(schemaMap, k)
			}
		}

		// 6. 处理 type 字段 (Lowercase + Nullable 提取)
		isEffectivelyNullable := false
		if typeVal, exists := schemaMap["type"]; exists {
			var selectedType string
			switch v := typeVal.(type) {
			case string:
				lower := strings.ToLower(v)
				if lower == "null" {
					isEffectivelyNullable = true
					selectedType = "string" // fallback
				} else {
					selectedType = lower
				}
			case []any:
				// ["string", "null"]
				for _, t := range v {
					if ts, ok := t.(string); ok {
						lower := strings.ToLower(ts)
						if lower == "null" {
							isEffectivelyNullable = true
						} else if selectedType == "" {
							selectedType = lower
						}
					}
				}
				if selectedType == "" {
					selectedType = "string"
				}
			}
			schemaMap["type"] = selectedType
		} else {
			// 如果没有 type，但有 properties/items/enum，推断并补全
			if hasKey(schemaMap, "properties") {
				schemaMap["type"] = "object"
			} else if hasKey(schemaMap, "items") {
				schemaMap["type"] = "array"
			} else if enumArr, ok := schemaMap["enum"].([]any); ok && len(enumArr) > 0 {
				// [FIX] 针对仅含 enum 的 schema，按其元素类型推断标量类型，避免被误判为 object 并注入 reason 属性
				switch enumArr[0].(type) {
				case int, int32, int64:
					schemaMap["type"] = "integer"
				case float32, float64:
					schemaMap["type"] = "number"
				case bool:
					schemaMap["type"] = "boolean"
				default:
					schemaMap["type"] = "string"
				}
			} else {
				schemaMap["type"] = "string"
			}
		}

		// 7. [SAFETY] 处理空 Object
		if t, _ := schemaMap["type"].(string); t == "object" {
			hasProps := false
			if props, ok := schemaMap["properties"].(map[string]any); ok && len(props) > 0 {
				hasProps = true
			}
			if !hasProps {
				schemaMap["properties"] = map[string]any{
					"reason": map[string]any{
						"type":        "string",
						"description": "Reason for calling this tool",
					},
				}
				schemaMap["required"] = []any{"reason"}
			}
		}

		// 8. Gemini 只允许 array 携带 items，且 items 必须是非空 Schema 对象。
		if t, _ := schemaMap["type"].(string); t == "array" {
			if items, ok := schemaMap["items"].(map[string]any); !ok || len(items) == 0 {
				schemaMap["items"] = map[string]any{
					"type": "string",
				}
			}
		} else {
			delete(schemaMap, "items")
		}

		// 9. [SAFETY] Required 字段对齐
		if props, ok := schemaMap["properties"].(map[string]any); ok {
			if req, ok := schemaMap["required"].([]any); ok {
				var validReq []any
				for _, r := range req {
					if rStr, ok := r.(string); ok {
						if _, exists := props[rStr]; exists {
							validReq = append(validReq, r)
						}
					}
				}
				if len(validReq) > 0 {
					schemaMap["required"] = validReq
				} else {
					delete(schemaMap, "required")
				}
			}
		}

		if isEffectivelyNullable {
			desc, _ := schemaMap["description"].(string)
			if !strings.Contains(desc, "nullable") {
				if desc != "" {
					desc += " "
				}
				desc += "(nullable)"
				schemaMap["description"] = desc
			}
		}

		// 9. Enum 值强制转字符串
		if enumVals, ok := schemaMap["enum"].([]any); ok {
			hasNonString := false
			for i, val := range enumVals {
				if _, isStr := val.(string); !isStr {
					hasNonString = true
					if val == nil {
						enumVals[i] = "null"
					} else {
						enumVals[i] = fmt.Sprintf("%v", val)
					}
				}
			}
			// If we mandated string values, we must ensure type is string
			if hasNonString {
				schemaMap["type"] = "string"
			}
		}
	}
	return schemaMap
}

func hasKey(m map[string]any, k string) bool {
	_, ok := m[k]
	return ok
}

// v1internal cannot represent a union. Keep every object field, but only
// require fields common to every alternative. Preserve discriminator values.
func mergeUnion(m map[string]any, key string) {
	branches, ok := m[key].([]any)
	if !ok {
		return
	}
	delete(m, key)
	props, _ := m["properties"].(map[string]any)
	if props == nil {
		props = make(map[string]any)
	}
	alternatives := make(map[string][]any)
	required := make(map[string]int)
	var enum []any
	allEnum := len(branches) != 0
	nullable := false
	for _, raw := range branches {
		branch, _ := raw.(map[string]any)
		mergeUnion(branch, "anyOf")
		mergeUnion(branch, "oneOf")
		if branch["type"] == "null" {
			nullable = true
			continue
		}
		if v, exists := branch["const"]; exists {
			enum = append(enum, v)
		} else if values, ok := branch["enum"].([]any); ok {
			enum = append(enum, values...)
		} else {
			allEnum = false
		}
		fields, _ := branch["properties"].(map[string]any)
		for name, field := range fields {
			alternatives[name] = append(alternatives[name], field)
		}
		req, _ := branch["required"].([]any)
		seen := make(map[string]bool)
		for _, v := range req {
			if name, ok := v.(string); ok && !seen[name] {
				seen[name] = true
				required[name]++
			}
		}
	}
	best, _ := extractBestSchemaFromUnion(branches).(map[string]any)
	for k, v := range best {
		switch k {
		case "properties", "required", "const", "enum":
			continue
		}
		if !hasKey(m, k) {
			m[k] = v
		}
	}
	if allEnum && len(enum) > 0 && !hasKey(m, "enum") {
		m["enum"] = enum
	}
	if len(alternatives) > 0 {
		for name, fields := range alternatives {
			if hasKey(props, name) {
				continue
			}
			if len(fields) == 1 {
				props[name] = fields[0]
			} else {
				props[name] = map[string]any{"anyOf": fields}
			}
		}
		m["properties"] = props
	}
	req, _ := m["required"].([]any)
	for _, name := range slices.Sorted(maps.Keys(required)) {
		if required[name] == len(branches) && !slices.Contains(req, any(name)) {
			req = append(req, name)
		}
	}
	if len(req) > 0 {
		m["required"] = req
	}
	if nullable {
		m["nullable"] = true
	}
	if len(branches) > 1 && !allEnum {
		addConstraintHint(m, key, branches)
	}
}

func addConstraintHint(m map[string]any, key string, value any) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return
	}
	if len(encoded) > 1024 {
		encoded = append(encoded[:1024], "..."...)
	}
	desc, _ := m["description"].(string)
	m["description"] = strings.TrimSpace(desc + " [Constraint: " + key + ": " + strings.ToValidUTF8(string(encoded), "") + "]")
}

func migrateConstraints(m map[string]any) {
	constraints := []struct {
		key   string
		label string
	}{
		{"minLength", "minLen"},
		{"maxLength", "maxLen"},
		{"pattern", "pattern"},
		{"minimum", "min"},
		{"maximum", "max"},
		{"multipleOf", "multipleOf"},
		{"exclusiveMinimum", "exclMin"},
		{"exclusiveMaximum", "exclMax"},
		{"minItems", "minItems"},
		{"maxItems", "maxItems"},
		{"minProperties", "minProperties"},
		{"maxProperties", "maxProperties"},
		{"uniqueItems", "uniqueItems"},
		{"nullable", "nullable"},
		{"propertyNames", "propertyNames"},
		{"format", "format"},
	}

	var hints []string
	for _, c := range constraints {
		if val, ok := m[c.key]; ok && val != nil {
			hints = append(hints, fmt.Sprintf("%s: %v", c.label, val))
		}
	}

	if len(hints) > 0 {
		suffix := fmt.Sprintf(" [Constraint: %s]", strings.Join(hints, ", "))
		desc, _ := m["description"].(string)
		if !strings.Contains(desc, suffix) {
			m["description"] = desc + suffix
		}
	}
	for _, key := range []string{"additionalProperties", "patternProperties", "contains", "if", "then", "else", "not", "dependentSchemas", "dependentRequired"} {
		if value, ok := m[key]; ok {
			addConstraintHint(m, key, value)
		}
	}
}

// mergeAllOf 合并 allOf
func mergeAllOf(m map[string]any) {
	allOf, ok := m["allOf"].([]any)
	if !ok {
		return
	}
	delete(m, "allOf")

	mergedProps := make(map[string]any)
	mergedReq := make(map[string]bool)
	otherFields := make(map[string]any)

	for _, sub := range allOf {
		if subMap, ok := sub.(map[string]any); ok {
			// Props
			if props, ok := subMap["properties"].(map[string]any); ok {
				for k, v := range props {
					mergedProps[k] = v
				}
			}
			// Required
			if reqs, ok := subMap["required"].([]any); ok {
				for _, r := range reqs {
					if s, ok := r.(string); ok {
						mergedReq[s] = true
					}
				}
			}
			// Others
			for k, v := range subMap {
				if k != "properties" && k != "required" && k != "allOf" {
					if _, exists := otherFields[k]; !exists {
						otherFields[k] = v
					}
				}
			}
		}
	}

	// Apply
	for k, v := range otherFields {
		if _, exists := m[k]; !exists {
			m[k] = v
		}
	}
	if len(mergedProps) > 0 {
		existProps, _ := m["properties"].(map[string]any)
		if existProps == nil {
			existProps = make(map[string]any)
			m["properties"] = existProps
		}
		for k, v := range mergedProps {
			if _, exists := existProps[k]; !exists {
				existProps[k] = v
			}
		}
	}
	if len(mergedReq) > 0 {
		existReq, _ := m["required"].([]any)
		var validReqs []any
		for _, r := range existReq {
			if s, ok := r.(string); ok {
				validReqs = append(validReqs, s)
				delete(mergedReq, s) // already exists
			}
		}
		// append new
		for _, r := range slices.Sorted(maps.Keys(mergedReq)) {
			validReqs = append(validReqs, r)
		}
		m["required"] = validReqs
	}
}

// extractBestSchemaFromUnion 从 anyOf/oneOf 中选取最佳分支
func extractBestSchemaFromUnion(unionArray []any) any {
	var bestOption any
	bestScore := -1

	for _, item := range unionArray {
		score := scoreSchemaOption(item)
		if score > bestScore {
			bestScore = score
			bestOption = item
		}
	}
	return bestOption
}

func scoreSchemaOption(val any) int {
	m, ok := val.(map[string]any)
	if !ok {
		return 0
	}
	typeStr, _ := m["type"].(string)

	if hasKey(m, "properties") || typeStr == "object" {
		return 3
	}
	if hasKey(m, "items") || typeStr == "array" {
		return 2
	}
	if hasKey(m, "enum") || hasKey(m, "const") {
		return 1
	}
	if typeStr != "" && typeStr != "null" {
		return 1
	}
	return 0
}

// DeepCleanUndefined 深度清理值为 "[undefined]" 的字段
func DeepCleanUndefined(value any) {
	if value == nil {
		return
	}
	switch v := value.(type) {
	case map[string]any:
		for k, val := range v {
			if s, ok := val.(string); ok && s == "[undefined]" {
				delete(v, k)
				continue
			}
			DeepCleanUndefined(val)
		}
	case []any:
		for _, val := range v {
			DeepCleanUndefined(val)
		}
	}
}
