package apiconnection

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
)

// validateInputFormats 只接受固定查询中的业务位置。复用指针校验，避免同时改写整份文档和子项。
func (cfg Config) validateInputFormats() error {
	paths := make([]string, 0, len(cfg.QueryInputFormats))
	for path, format := range cfg.QueryInputFormats {
		if !cfg.ResultEndpoint().BusinessInput(path) {
			return invalid("/queryInputFormats", "不能为分页、鉴权或无效位置设置入参格式")
		}
		switch format {
		case "text", "array", "json":
		case "repeat":
			if len(queryInputParts(path)) != 1 {
				return invalid("/queryInputFormats", "重复参数仅适用于顶层查询参数")
			}
		default:
			return invalid("/queryInputFormats", "入参格式须为文本、数组、JSON 或重复参数")
		}
		paths = append(paths, path)
	}
	if err := validateQueryInputs(Config{AuthType: cfg.AuthType, QueryInputs: paths}); err != nil {
		return invalid("/queryInputFormats", "请使用独立的业务入参位置，不能同时设置父项和子项")
	}
	return nil
}

// fixedInputValue 从原始查询模板读取一个位置。顶层重复键保留顺序，嵌套数字沿用 json.Number。
func fixedInputValue(query url.Values, path string) (any, bool) {
	parts := queryInputParts(path)
	values := query[parts[0]]
	if len(values) == 0 {
		return nil, false
	}
	if len(parts) == 1 {
		if len(values) == 1 {
			return values[0], true
		}
		items := make([]any, len(values))
		for i, v := range values {
			items[i] = v
		}
		return items, true
	}
	doc, ok := queryDocument(values)
	if !ok {
		return nil, false
	}
	return jsonInputAt(doc, parts[1:])
}

// QueryValue 将逻辑值转换为声明的类型，保留结构化文本中的逗号和大整数精度。
// 此处不做 URL 编码，因此分析单元还可追加有序成员。
func QueryValue(format string, value any) (any, error) {
	if format == "json" {
		if text, ok := value.(string); ok {
			doc, valid := queryDocument([]string{text})
			if !valid {
				return nil, invalid("/params", "JSON 入参须填写有效的 JSON 对象或数组")
			}
			value = doc
		}
		switch value.(type) {
		case map[string]any, []any:
			return value, nil
		}
		// 区间等 Go 类型按其公开 JSON 形态验证，避免把普通文本当作 JSON 发送。
		raw, err := json.Marshal(value)
		if err != nil || len(raw) == 0 || (raw[0] != '{' && raw[0] != '[') {
			return nil, invalid("/params", "JSON 入参须填写有效的 JSON 对象或数组")
		}
		return value, nil
	}
	items, list := value.([]any)
	if format == "array" || format == "repeat" {
		if !list {
			items = []any{value}
			if text, ok := value.(string); ok {
				if strings.HasPrefix(strings.TrimSpace(text), "[") {
					doc, valid := queryDocument([]string{text})
					if !valid {
						return nil, invalid("/params", "请填写有效的 JSON 数组或用英文逗号分隔的值")
					}
					items = doc.([]any)
				} else {
					items = []any{}
					for _, item := range strings.Split(text, ",") {
						if item = strings.TrimSpace(item); item != "" {
							items = append(items, item)
						}
					}
				}
			}
		}
		if format == "repeat" && len(items) == 0 {
			return nil, invalid("/params", "重复参数至少需要一个值")
		}
		return items, nil
	}
	if !list {
		// 原有数字、布尔值和区间对象在嵌套查询中保留类型，单个文本也无需转换。
		return value, nil
	}
	texts := make([]string, 0, len(items))
	for _, item := range items {
		switch item.(type) {
		case map[string]any, []any:
			return nil, invalid("/params", "结构化多值请使用数组或 JSON 格式")
		}
		texts = append(texts, fmt.Sprint(item))
	}
	return strings.Join(texts, ","), nil
}

// wireQueryValue 顶层数组作为单个 JSON 值写入 URL，只有 repeat 才展开为同名键。
// 嵌套位置直接接收原生数组或对象，由整份查询文档统一编码。
func wireQueryValue(path, format string, value any) (any, error) {
	v, err := QueryValue(format, value)
	if err != nil {
		return nil, err
	}
	if _, list := v.([]any); list && format != "repeat" && len(queryInputParts(path)) == 1 {
		raw, err := json.Marshal(v)
		if err != nil {
			return nil, invalid("/params", "无法编码数组入参")
		}
		return json.RawMessage(raw), nil
	}
	return v, nil
}

// formatQueryInputs 在发出请求前统一处理固定默认值和业务覆盖值。对已覆盖的父子位置
// 不再套用固定值，保证嵌套修改不丢失兄弟字段。只改本次请求的副本。
func (cfg Config) formatQueryInputs(fixed string, inputs map[string]any) (map[string]any, error) {
	out := make(map[string]any, len(inputs)+len(cfg.QueryInputFormats))
	for path, v := range inputs {
		value, err := wireQueryValue(path, cfg.QueryInputFormats[path], v)
		if err != nil {
			return nil, err
		}
		out[path] = value
	}
	if len(cfg.QueryInputFormats) == 0 {
		return out, nil
	}
	query, _ := url.ParseQuery(fixed)
	for path, format := range cfg.QueryInputFormats {
		v, ok := fixedInputValue(query, path)
		if !ok {
			return nil, invalid("/queryInputFormats", "固定查询参数中找不到格式对应的位置 "+path)
		}
		overridden := false
		for input := range inputs {
			if input == path || strings.HasPrefix(input, path+"/") || strings.HasPrefix(path, input+"/") {
				overridden = true
				break
			}
		}
		if overridden || v == nil || v == "" {
			continue
		}
		value, err := wireQueryValue(path, format, v)
		if err != nil {
			return nil, invalid("/queryInputFormats", "请核对 "+path+" 的固定值与入参格式")
		}
		out[path] = value
	}
	return out, nil
}
