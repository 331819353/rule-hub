package apiconnection

import (
	"encoding/json"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

var pointerEscapes = strings.NewReplacer("~0", "~", "~1", "/")
var pointerEncoding = strings.NewReplacer("~", "~0", "/", "~1")
var validEscapes = strings.NewReplacer("~0", "", "~1", "")

// Each pointer starts at a query key. Further segments address its decoded JSON value.
func queryInputParts(path string) []string {
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	for i, part := range parts {
		parts[i] = pointerEscapes.Replace(part)
	}
	return parts
}

func validateQueryInputs(cfg Config) error {
	if cfg.AuthType == "haier_iam" && len(cfg.QueryInputs) != 0 {
		return invalid("/queryInputs", "海尔 IAM 账号信息接口使用固定地址，请清空可控入参")
	}
	seen := make(map[string]bool, len(cfg.QueryInputs))
	size := 0
	for _, path := range cfg.QueryInputs {
		size += len(path)
		if err := validatePointer(path); err != nil {
			return invalid("/queryInputs", "可控入参须填写有效的 JSON Pointer，例如 /year 或 /paramCollection/0/value，总长度不能超过 16 KiB")
		}
		if size > 16<<10 {
			return invalid("/queryInputs", "可控入参须填写有效的 JSON Pointer，例如 /year 或 /paramCollection/0/value，总长度不能超过 16 KiB")
		}
		if seen[path] {
			return invalid("/queryInputs", "可控入参的位置不能重复")
		}
		seen[path] = true
	}
	for path := range seen {
		for i := 1; i < len(path); i++ {
			if path[i] == '/' && seen[path[:i]] {
				return invalid("/queryInputs", "同一查询参数不能同时开放整个值和其中的子项")
			}
		}
	}
	return nil
}

// NormalizeSourceCredentials checks a draft or edited connection against its fixed query.
// Every fixed parameter is bindable by default, so the saved query only has to contain
// the key each declared position starts from.
func NormalizeSourceCredentials(cfg Config, credentials Credentials, retained []string) (Credentials, error) {
	// 测试和读取时按格式发送，持久化仍保存原始模板，以便更改格式或编辑嵌套位置。
	raw := credentials.QueryParams
	credentials, err := NormalizeCredentials(cfg, credentials)
	if err == nil && len(cfg.QueryInputFormats) > 0 {
		credentials.QueryParams, err = normalizeQueryParams(raw)
	}
	if err != nil || len(cfg.QueryInputs) == 0 {
		return credentials, err
	}
	query, _ := url.ParseQuery(credentials.QueryParams) // Already normalized above.
	for _, path := range cfg.QueryInputs {
		if !query.Has(queryInputParts(path)[0]) && !slices.Contains(retained, path) {
			return Credentials{}, invalid("/queryInputs", "请从固定查询参数中选择要传值的参数")
		}
	}
	return credentials, nil
}

// bindablePaths combines the supplied inputs with any saved legacy declaration. A
// new position must exist in the fixed query, regardless of the name of its root key.
func bindablePaths(cfg Config, fixed string, inputs map[string]any) ([]string, error) {
	// 实际传入的路径也须互不覆盖，避免父级和子级写入顺序改变最终取值。
	if len(inputs) > 0 {
		actual := make([]string, 0, len(inputs))
		for path := range inputs {
			actual = append(actual, path)
		}
		if err := validateQueryInputs(Config{QueryInputs: actual}); err != nil {
			return nil, err
		}
	}
	paths := slices.Clone(cfg.QueryInputs)
	for path := range inputs {
		if slices.Contains(paths, path) {
			continue
		}
		if err := cfg.ValidateQueryInput(fixed, path); err != nil {
			return nil, err
		}
		paths = append(paths, path)
	}
	return paths, nil
}

func queryDocument(values []string) (any, bool) {
	if len(values) != 1 || !json.Valid([]byte(values[0])) {
		return nil, false
	}
	var document any
	decoder := json.NewDecoder(strings.NewReader(values[0]))
	decoder.UseNumber()
	err := decoder.Decode(&document)
	return document, err == nil
}

// FixedQueryStructure exposes selectable keys and array positions. Scalar defaults stay in credential storage.
func FixedQueryStructure(fixed string) (map[string]any, error) {
	query, err := url.ParseQuery(fixed)
	if err != nil {
		return nil, invalid("/queryParams", "固定查询参数编码无效")
	}
	fields := make(map[string]any, len(query))
	for key, values := range query {
		if key == "" || !utf8.ValidString(key) || strings.IndexFunc(key, unicode.IsControl) >= 0 {
			continue
		}
		document, _ := queryDocument(values)
		fields[key] = queryStructure(document)
	}
	return fields, nil
}

func queryStructure(node any) any {
	switch children := node.(type) {
	case map[string]any:
		for key, value := range children {
			if strings.IndexFunc(key, unicode.IsControl) >= 0 {
				delete(children, key)
				continue
			}
			children[key] = queryStructure(value)
		}
	case []any:
		for i, value := range children {
			children[i] = queryStructure(value)
		}
	default:
		return nil
	}
	return node
}

func resolveQueryInputs(paths []string, fixed string, inputs map[string]any) (string, error) {
	if len(paths) == 0 && len(inputs) == 0 {
		return fixed, nil
	}
	query, err := url.ParseQuery(fixed)
	if err != nil {
		return "", invalid("/queryParams", "固定查询参数编码无效")
	}
	documents := map[string]any{}
	changed := map[string]bool{}
	applied := 0
	for _, path := range paths {
		parts := queryInputParts(path)
		key := parts[0]
		value, supplied := inputs[path]
		if supplied {
			applied++
		}
		if len(parts) == 1 {
			if supplied {
				members, list := value.([]any)
				if !list {
					members = []any{value}
				}
				query.Del(key)
				for _, member := range members {
					if err := addQueryValue(query, key, member); err != nil {
						return "", err
					}
				}
			}
			continue
		}
		document, loaded := documents[key]
		if !loaded {
			var ok bool
			document, ok = queryDocument(query[key])
			if !ok {
				return "", invalid("/queryInputs", path+" 对应的固定查询参数须为单个有效 JSON 值")
			}
			documents[key] = document
		}
		if !setJSONInput(document, parts[1:], value, supplied) {
			return "", invalid("/queryInputs", "固定查询参数中找不到可控位置 "+path)
		}
		if supplied {
			changed[key] = true
		}
	}
	if applied != len(inputs) {
		return "", invalid("/queryInputs", "数据源的可控入参已改变，请核对分析单元的绑定")
	}
	if applied == 0 {
		return fixed, nil
	}
	for key := range changed {
		query.Del(key)
		if err := addQueryValue(query, key, documents[key]); err != nil {
			return "", err
		}
	}
	encoded := query.Encode()
	if len(encoded) > 16<<10 {
		return "", invalid("/params", "本次查询参数编码后超过 16 KiB")
	}
	return encoded, nil
}

// jsonInputAt 逐段读取已存在的 JSON 指针，拒绝越界、负数和非规范数组下标。
func jsonInputAt(node any, parts []string) (any, bool) {
	for _, part := range parts {
		switch parent := node.(type) {
		case map[string]any:
			var ok bool
			node, ok = parent[part]
			if !ok {
				return nil, false
			}
		case []any:
			index, err := strconv.Atoi(part)
			if err != nil || index < 0 || index >= len(parent) || strconv.Itoa(index) != part {
				return nil, false
			}
			node = parent[index]
		default:
			return nil, false
		}
	}
	return node, true
}

// FixedInputBlank 判断固定查询参数在某个可控位置上没有取值：参数不存在，或值为空文本、null、空数组。
func FixedInputBlank(fixed, path string) bool {
	query, err := url.ParseQuery(fixed)
	if err != nil {
		return false
	}
	parts := queryInputParts(path)
	values := query[parts[0]]
	document, parsed := queryDocument(values)
	if len(parts) == 1 && !parsed {
		return !slices.ContainsFunc(values, func(v string) bool { return strings.TrimSpace(v) != "" })
	}
	value, found := jsonInputAt(document, parts[1:])
	if !found {
		return true
	}
	switch v := value.(type) {
	case nil:
		return true
	case string:
		return strings.TrimSpace(v) == ""
	case []any:
		return len(v) == 0
	}
	return false
}

// setJSONInput 先验证完整路径，再仅替换最后一段。未传值时沿用已保存的原始位置。
func setJSONInput(node any, parts []string, value any, supplied bool) bool {
	if _, ok := jsonInputAt(node, parts); !ok || !supplied || len(parts) == 0 {
		return ok
	}
	last := parts[len(parts)-1]
	container, _ := jsonInputAt(node, parts[:len(parts)-1])
	switch parent := container.(type) {
	case map[string]any:
		parent[last] = value
	case []any:
		index, _ := strconv.Atoi(last)
		parent[index] = value
	}
	return true
}

func addQueryValue(query url.Values, key string, value any) error {
	if text, ok := value.(string); ok {
		query.Add(key, text)
		return nil
	}
	data, err := json.Marshal(value)
	if err != nil {
		return invalid("/params", "API 入参的值无法编码为 JSON")
	}
	query.Add(key, string(data))
	return nil
}
