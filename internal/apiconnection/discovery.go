package apiconnection

import (
	"bytes"
	"context"
	"encoding/json"
	"sort"
	"strings"
)

// DiscoveredColumn is one field the response carried, with the type its values
// actually showed. Business users cannot answer "declare a scalar type", so the
// platform reads it from a real response instead of asking.
type DiscoveredColumn struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Nullable bool   `json:"nullable"`
}

// DiscoveredResult describes what an interface returns. Every value here is
// inferred from a live response, so registering a result table becomes a review
// step rather than a specification the user has to author.
type DiscoveredResult struct {
	RecordsPath   string             `json:"recordsPath"`
	Columns       []DiscoveredColumn `json:"columns"`
	SortKey       []string           `json:"sortKey"`
	SortKeyReason string             `json:"sortKeyReason,omitempty"`
	RowCount      int                `json:"rowCount"`
}

// DiscoverResult reads up to two pages of a real response and derives the record
// location, the field list with inferred types, and a stable sort key.
func (p *Tester) DiscoverResult(ctx context.Context, cfg Config, credentials Credentials, endpoint ResultEndpoint) (DiscoveredResult, error) {
	if strings.TrimSpace(endpoint.RecordsPath) == "" {
		path, err := p.detectRecordsPath(ctx, cfg, credentials, endpoint)
		if err != nil {
			return DiscoveredResult{}, err
		}
		endpoint.RecordsPath = path
	}
	type sample struct {
		rows []map[string]json.RawMessage
	}
	collected := sample{}
	// The sort key must identify rows in the complete result, not just the first
	// page, so the whole result is read here. Registration validates it anyway,
	// making the extra pass the same cost as a failed registration and retry.
	err := p.ScanResult(ctx, cfg, credentials, endpoint, func(row map[string]json.RawMessage) error {
		collected.rows = append(collected.rows, row)
		return nil
	})
	if err != nil {
		return DiscoveredResult{}, err
	}
	result := DiscoveredResult{RecordsPath: endpoint.RecordsPath, RowCount: len(collected.rows)}
	result.Columns = inferColumns(collected.rows)
	usable := make([]string, 0, len(result.Columns))
	for _, column := range result.Columns {
		if !column.Nullable && column.Type != "" {
			usable = append(usable, column.Name)
		}
	}
	result.SortKey, result.SortKeyReason = chooseSortKey(collected.rows, result.Columns, usable)
	return result, nil
}

// detectRecordsPath tries the configured path and then the shapes interfaces
// actually use, so the user does not have to know that the array sits under
// $.rows or $.data.list.
func (p *Tester) detectRecordsPath(ctx context.Context, cfg Config, credentials Credentials, endpoint ResultEndpoint) (string, error) {
	candidates := []string{"$", "$.rows", "$.data", "$.data.rows", "$.data.list", "$.data.items", "$.data.records",
		"$.result", "$.result.rows", "$.result.list", "$.result.items", "$.result.records",
		"$.list", "$.items", "$.records", "$.content", "$.data.content"}
	for _, candidate := range candidates {
		probe := endpoint
		probe.RecordsPath = candidate
		found := false
		err := p.ReadResult(ctx, cfg, credentials, probe, func(map[string]json.RawMessage) error {
			found = true
			return nil
		})
		if err == nil && found {
			return candidate, nil
		}
	}
	return "", invalid("/api/recordsPath", "无法从接口响应中定位记录数组，请在数据源中确认返回结构")
}

// inferColumns derives each field's type from the sampled values. A field whose
// values are missing or of conflicting shape becomes nullable so it cannot be
// used as a sort key.
func inferColumns(rows []map[string]json.RawMessage) []DiscoveredColumn {
	order := []string{}
	seen := map[string]bool{}
	kinds := map[string]string{}
	nullable := map[string]bool{}
	excluded := map[string]bool{}
	for _, row := range rows {
		for name, raw := range row {
			if !seen[name] {
				seen[name] = true
				order = append(order, name)
			}
			if isNullJSON(raw) {
				nullable[name] = true
				continue
			}
			kind := jsonKind(raw)
			if kind == "" {
				// Objects and arrays are not scalar fields, and a value that is an
				// object in any sampled row disqualifies the field entirely.
				excluded[name] = true
				continue
			}
			if current, ok := kinds[name]; ok && current != kind {
				// Mixed shapes are reported as text so no numeric rule silently
				// applies to a column that is only sometimes a number.
				if !(isNumericKind(current) && isNumericKind(kind)) {
					kinds[name] = "string"
					continue
				}
				if kind == "decimal" {
					kinds[name] = "decimal"
				}
				continue
			}
			kinds[name] = kind
		}
	}
	sort.Strings(order)
	columns := make([]DiscoveredColumn, 0, len(order))
	for _, name := range order {
		if excluded[name] || !validResultFieldName(name) {
			continue
		}
		// A field absent from some row arrives as a missing key, which the reader
		// rejects unless the field is nullable, so presence is checked per row.
		if present := countPresent(rows, name); present < len(rows) {
			nullable[name] = true
		}
		kind := kinds[name]
		if kind == "" {
			kind = "string"
			nullable[name] = true
		}
		columns = append(columns, DiscoveredColumn{Name: name, Type: kind, Nullable: nullable[name]})
	}
	return columns
}

func countPresent(rows []map[string]json.RawMessage, name string) int {
	count := 0
	for _, row := range rows {
		if _, ok := row[name]; ok {
			count++
		}
	}
	return count
}

func validResultFieldName(name string) bool {
	if strings.TrimSpace(name) == "" || len(name) > 128 {
		return false
	}
	for _, r := range name {
		if r < 0x21 || r == '"' || r == '\\' {
			return false
		}
	}
	return true
}

func isNullJSON(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null"))
}

func isNumericKind(kind string) bool {
	return kind == "integer" || kind == "decimal"
}

// jsonKind classifies a scalar JSON value. Objects and arrays are not scalar
// fields, so they are excluded from the column list.
func jsonKind(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	switch trimmed[0] {
	case '{', '[':
		return ""
	case '"':
		var text string
		if json.Unmarshal(trimmed, &text) != nil {
			return "string"
		}
		if strings.TrimSpace(text) == "" {
			return "string"
		}
		return "string"
	case 't', 'f':
		return "boolean"
	}
	text := string(trimmed)
	if !strings.ContainsAny(text, ".eE") {
		return "integer"
	}
	return "decimal"
}

// chooseSortKey picks the smallest non-null field that identifies every sampled
// row, preferring an explicit identifier over a number that merely looks unique.
func chooseSortKey(rows []map[string]json.RawMessage, columns []DiscoveredColumn, usable []string) ([]string, string) {
	// Identifier-looking fields make better keys than a numeric measure that
	// merely happens to differ row by row, so they are tried first.
	ordered := make([]DiscoveredColumn, 0, len(columns))
	for _, column := range columns {
		if !column.Nullable && looksLikeIdentifier(column.Name) {
			ordered = append(ordered, column)
		}
	}
	for _, column := range columns {
		if !column.Nullable && !looksLikeIdentifier(column.Name) {
			ordered = append(ordered, column)
		}
	}
	for _, column := range ordered {
		if uniqueAcrossRows(rows, []string{column.Name}) {
			return []string{column.Name}, "字段 " + column.Name + " 在样本中每行都不同且均非空，可直接作为稳定排序键"
		}
	}
	// A field can be unique per page yet repeat across the full result, so pairs
	// are tried before giving up on a stable key.
	preferred := make([]string, 0, len(usable))
	for _, name := range usable {
		if looksLikeIdentifier(name) {
			preferred = append(preferred, name)
		}
	}
	for _, name := range usable {
		if !looksLikeIdentifier(name) {
			preferred = append(preferred, name)
		}
	}
	bounded := preferred
	if len(bounded) > 16 {
		bounded = bounded[:16]
	}
	for i := 0; i < len(bounded); i++ {
		for j := i + 1; j < len(bounded); j++ {
			if uniqueAcrossRows(rows, []string{bounded[i], bounded[j]}) {
				return []string{bounded[i], bounded[j]}, "单字段在完整结果中会重复，" + bounded[i] + "、" + bounded[j] +
					" 组合后每行都不同，可作为稳定排序键"
			}
		}
	}

	if len(usable) > 0 {
		keys := usable
		if len(keys) > 3 {
			keys = keys[:3]
		}
		return keys, "样本中未找到唯一字段，暂用 " + strings.Join(keys, "、") +
			" 组合；如分页出现重复或漏行，请调整排序键"
	}
	return nil, "响应中没有可用作排序键的非空字段"
}

func looksLikeIdentifier(name string) bool {
	lower := strings.ToLower(name)
	for _, hint := range []string{"id", "code", "key", "no", "num", "serial", "uuid", "编码", "编号", "代码"} {
		if strings.Contains(lower, hint) {
			return true
		}
	}
	return false
}

func uniqueAcrossRows(rows []map[string]json.RawMessage, names []string) bool {
	if len(rows) == 0 {
		return false
	}
	seen := make(map[string]bool, len(rows))
	for _, row := range rows {
		parts := make([]string, 0, len(names))
		for _, name := range names {
			raw, ok := row[name]
			if !ok || isNullJSON(raw) {
				return false
			}
			parts = append(parts, string(bytes.TrimSpace(raw)))
		}
		identity := strings.Join(parts, "\x1f")
		if seen[identity] {
			return false
		}
		seen[identity] = true
	}
	return true
}
