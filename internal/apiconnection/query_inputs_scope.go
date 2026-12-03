package apiconnection

import (
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// SelectableQueryInputs lists each existing URL key and each addressable object
// member or array index inside its single JSON value. Only the paths are returned.
func (cfg Config) SelectableQueryInputs(fixed string) []string {
	fields, err := FixedQueryStructure(fixed)
	if err != nil {
		return nil
	}
	paths := make([]string, 0, len(fields))
	var visit func(string, any)
	visit = func(path string, value any) {
		paths = append(paths, path)
		switch children := value.(type) {
		case map[string]any:
			for key, child := range children {
				visit(path+"/"+escapeQueryPointer(key), child)
			}
		case []any:
			for index, child := range children {
				visit(path+"/"+strconv.Itoa(index), child)
			}
		}
	}
	for key, value := range fields {
		visit("/"+escapeQueryPointer(key), value)
	}
	slices.Sort(paths)
	return paths
}

// PermitsBindSource reports whether a unified parameter may write this position given
// only the fixed query. A binding may target any position the fixed query contains, so
// a parameter can be bound before the request is read. The request itself still has to
// accept the position: an interface dataset only sends positions of its own query.
func (cfg Config) PermitsBindSource(fixed, path string) bool {
	return validatePointer(path) == nil && containsQueryPointer(fixed, path)
}

// containsQueryPointer resolves the decoded path against the current fixed query.
func containsQueryPointer(fixed, path string) bool {
	parts := queryInputParts(path)
	query, err := url.ParseQuery(fixed)
	if err != nil || !query.Has(parts[0]) {
		return false
	}
	if len(parts) == 1 {
		return true
	}
	document, ok := queryDocument(query[parts[0]])
	return ok && setJSONInput(document, parts[1:], nil, false)
}

// escapeQueryPointer encodes one key without changing slashes between segments.
func escapeQueryPointer(key string) string {
	return pointerEncoding.Replace(key)
}

// validatePointer reports why a position is not a usable JSON Pointer, or nil.
func validatePointer(path string) error {
	if len(path) < 2 || path[0] != '/' || path[1] == '/' ||
		strings.Contains(validEscapes.Replace(path), "~") || strings.IndexFunc(path, unicode.IsControl) >= 0 {
		return invalid("/apiInput", "可控入参须填写有效的 JSON Pointer")
	}
	return nil
}

// ValidateQueryInput reports why a position cannot be bound, or nil when it can.
// It checks the position against the fixed query the request actually sends.
func (cfg Config) ValidateQueryInput(fixed, path string) error {
	if err := validatePointer(path); err != nil {
		return err
	}
	if !containsQueryPointer(fixed, path) {
		return invalid("/apiInput", "固定查询参数中找不到可控位置 "+path)
	}
	return nil
}
