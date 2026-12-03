package apiconnection

import (
	"net/url"
	"slices"
	"strings"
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

// WritableQueryInputs lists every position a unified parameter may write. Fixed query
// parameters are writable by default, so connections no longer need an opt-in list;
// reserved keys and keys absent from the fixed query stay read-only.
func (cfg Config) WritableQueryInputs(fixed string) []string {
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

// SelectableQueryInputs narrows writable positions by an explicit declaration.
// A nil declaration keeps every writable position; an explicit list stays a subset.
func (cfg Config) SelectableQueryInputs(fixed string) []string {
	writable := cfg.WritableQueryInputs(fixed)
	if len(cfg.QueryInputs) == 0 {
		return writable
	}
	return slices.DeleteFunc(writable, func(path string) bool {
		return !slices.Contains(cfg.QueryInputs, path) && !cfg.hasQueryInputChild(path)
	})
}

func (cfg Config) hasQueryInputChild(path string) bool {
	for _, declared := range cfg.QueryInputs {
		if strings.HasPrefix(declared, path+"/") || strings.HasPrefix(path, declared+"/") {
			return true
		}
	}
	return false
}

// PermitsQueryInput reports whether a binding may write this exact position.
func (cfg Config) PermitsQueryInput(fixed, path string) bool {
	return slices.Contains(cfg.SelectableQueryInputs(fixed), path)
}

func escapeQueryPointer(key string) string {
	return strings.NewReplacer("~", "~0", "/", "~1").Replace(key)
}

// ValidateQueryInput reports why a position cannot be bound, or nil when it can.
func (cfg Config) ValidateQueryInput(fixed, path string) error {
	parts := queryInputParts(path)
	if len(parts) == 0 || path == "" || path[0] != '/' {
		return invalid("/apiInput", "可控入参须填写有效的 JSON Pointer")
	}
	if IsReservedQueryKey(parts[0]) {
		return invalid("/apiInput", "分页游标与接口标识参数由平台管理，不能绑定统一参数")
	}
	if !cfg.PermitsQueryInput(fixed, path) {
		return invalid("/apiInput", "固定查询参数中找不到可控位置 "+path)
	}
	return nil
}
