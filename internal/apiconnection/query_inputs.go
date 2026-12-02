package apiconnection

import (
	"encoding/json"
	"net/url"
	"strconv"
	"strings"
	"unicode"
)

var pointerEscapes = strings.NewReplacer("~0", "~", "~1", "/")
var validEscapes = strings.NewReplacer("~0", "", "~1", "")

// Each pointer starts at a query key. Further segments address its decoded JSON value.
func queryInputParts(path string) []string {
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	for i, part := range parts {
		parts[i] = pointerEscapes.Replace(part)
	}
	return parts
}

// ControlsQueryKey reports whether a binding can change any part of this URL parameter.
func (cfg Config) ControlsQueryKey(key string) bool {
	for _, path := range cfg.QueryInputs {
		name, _, _ := strings.Cut(strings.TrimPrefix(path, "/"), "/")
		if pointerEscapes.Replace(name) == key {
			return true
		}
	}
	return false
}

func validateQueryInputs(cfg Config) error {
	if cfg.AuthType == "haier_iam" && len(cfg.QueryInputs) != 0 {
		return invalid("/queryInputs", "海尔 IAM 账号信息接口使用固定地址，请清空可控入参")
	}
	seen := make(map[string]bool, len(cfg.QueryInputs))
	size := 0
	for _, path := range cfg.QueryInputs {
		size += len(path)
		if size > 16<<10 || len(path) <= 1 || path[0] != '/' || path[1] == '/' ||
			strings.IndexFunc(path, unicode.IsControl) >= 0 || strings.Contains(validEscapes.Replace(path), "~") {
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
			if len(query[key]) != 1 || !json.Valid([]byte(query.Get(key))) {
				return "", invalid("/queryInputs", path+" 对应的固定查询参数须为单个有效 JSON 值")
			}
			decoder := json.NewDecoder(strings.NewReader(query.Get(key)))
			decoder.UseNumber()
			if err := decoder.Decode(&document); err != nil {
				return "", invalid("/queryInputs", path+" 对应的固定查询参数无法解析")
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

func setJSONInput(node any, parts []string, value any, supplied bool) bool {
	for i, part := range parts {
		last := i == len(parts)-1
		switch parent := node.(type) {
		case map[string]any:
			child, ok := parent[part]
			if !ok {
				return false
			}
			if last && supplied {
				parent[part] = value
			}
			node = child
		case []any:
			index, err := strconv.Atoi(part)
			if err != nil || index < 0 || index >= len(parent) || strconv.Itoa(index) != part {
				return false
			}
			if last && supplied {
				parent[index] = value
			}
			node = parent[index]
		default:
			return false
		}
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
