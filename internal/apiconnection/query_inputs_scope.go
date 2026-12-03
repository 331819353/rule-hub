package apiconnection

import (
	"net/url"
	"slices"
	"strings"
	"unicode"
)

// Reserved query keys cannot be bound to unified parameters. They either steer
// upstream paging or identify the upstream resource, so exposing them would let a
// business parameter corrupt result reads instead of narrowing them.
var reservedQueryKeys = map[string]bool{
	"page": true, "pagesize": true, "pageindex": true, "pageno": true, "pagenum": true,
	"offset": true, "limit": true, "size": true, "rows": true, "start": true, "count": true,
	"cursor": true, "nextcursor": true, "next": true, "after": true, "before": true,
	"token": true, "skiptoken": true, "scroll": true, "scrollid": true, "continuationtoken": true,
	"jspcode": true,
}

// IsReservedQueryKey reports whether a top-level fixed query parameter is platform-owned.
func IsReservedQueryKey(key string) bool {
	return reservedQueryKeys[strings.ToLower(key)]
}

// SelectableQueryInputs lists every position the console offers to the author. The
// console never narrows this list: it shows all fixed query parameters that already
// exist on the connection so the author decides what to bind. Only reserved keys,
// which steer upstream paging, stay read-only.
func (cfg Config) SelectableQueryInputs(fixed string) []string {
	query, err := url.ParseQuery(fixed)
	if err != nil {
		return nil
	}
	paths := make([]string, 0, len(query))
	for key := range query {
		if key == "" || IsReservedQueryKey(key) {
			continue
		}
		paths = append(paths, "/"+escapeQueryPointer(key))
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

func containsQueryPointer(fixed, path string) bool {
	parts := queryInputParts(path)
	if len(parts) == 0 || IsReservedQueryKey(parts[0]) {
		return false
	}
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

func escapeQueryPointer(key string) string {
	return strings.NewReplacer("~", "~0", "/", "~1").Replace(key)
}

// validatePointer reports why a position is not a usable JSON Pointer, or nil.
func validatePointer(path string) error {
	parts := queryInputParts(path)
	switch {
	case len(parts) == 0 || path == "" || path[0] != '/' || path[1] == '/':
		return invalid("/apiInput", "可控入参须填写有效的 JSON Pointer")
	case IsReservedQueryKey(parts[0]):
		return invalid("/apiInput", "分页游标与接口标识参数由平台管理，不能绑定统一参数")
	case strings.Contains(validEscapes.Replace(path), "~") || strings.IndexFunc(path, unicode.IsControl) >= 0:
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
