package apiconnection

import (
	"bytes"
	"context"
	"encoding/json"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// Bounds for the sample values kept for a text field. Only a field with few
// distinct values that repeat across rows qualifies, so free text, names and
// identifiers are never copied into registration metadata.
const (
	maxSampleValues      = 20
	maxSampleValueLength = 64
)

// DiscoveredColumn is one field the response carried, with the type its values
// actually showed. Business users cannot answer "declare a scalar type", so the
// platform reads it from a real response instead of asking. SampleValues lists
// the distinct values of a low-cardinality text field as seen in this response;
// it is a hint for naming and rule writing, never a closed enumeration.
type DiscoveredColumn struct {
	Name         string   `json:"name"`
	Type         string   `json:"type"`
	Nullable     bool     `json:"nullable"`
	SampleValues []string `json:"sampleValues,omitempty"`
}

// ExcludedField is a response field that cannot be registered, with the reason
// in business language, so the user sees what was left out instead of finding
// a field silently missing later.
type ExcludedField struct {
	Name   string `json:"name"`
	Reason string `json:"reason"`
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
	Excluded      []ExcludedField    `json:"excludedFields,omitempty"`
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
	result.Columns, result.Excluded = inferColumns(collected.rows)
	usable := make([]string, 0, len(result.Columns))
	for _, column := range result.Columns {
		if column.Type != "" {
			usable = append(usable, column.Name)
		}
	}
	result.SortKey, result.SortKeyReason = chooseSortKey(collected.rows, result.Columns, usable)
	// Values are collected after the sort key is known: a key identifies rows
	// and is never a category.
	collectSampleValues(collected.rows, result.Columns, result.SortKey)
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
// used as a sort key. Numbers and dates an interface sends as quoted text are
// typed as numbers and dates, unless the field name marks it as a code. Fields
// that cannot be registered are returned separately with the reason.
func inferColumns(rows []map[string]json.RawMessage) ([]DiscoveredColumn, []ExcludedField) {
	order := []string{}
	seen := map[string]bool{}
	kinds := map[string]string{}
	nullable := map[string]bool{}
	excluded := map[string]string{}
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
				if excluded[name] == "" {
					excluded[name] = structuredFieldReason(name, raw)
				}
				continue
			}
			if kind == "string" && !looksLikeIdentifier(name) {
				kind = textValueKind(raw)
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
	var skipped []ExcludedField
	for _, name := range order {
		if reason := excluded[name]; reason != "" {
			// A one-level object is replaced by its flattened children, so only
			// the parts that could not be flattened are reported.
			if reason != flattenedObject {
				skipped = append(skipped, ExcludedField{Name: name, Reason: reason})
			}
			continue
		}
		if !validResultFieldName(name) {
			skipped = append(skipped, ExcludedField{Name: name, Reason: "字段名为空、过长或含控制字符"})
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
	return columns, skipped
}

// flattenedObject marks a top-level object whose scalar members were already
// exposed as dotted fields by flattenRecord; it needs no exclusion notice.
const flattenedObject = "flattened"

// structuredFieldReason explains why a non-scalar field is not registered.
// Arrays have no single value per row; objects are flattened one level, so an
// object reached through a dotted name is nested too deeply.
func structuredFieldReason(name string, raw json.RawMessage) string {
	if bytes.HasPrefix(bytes.TrimSpace(raw), []byte("[")) {
		return "数组字段每行有多个值，暂不支持登记"
	}
	if strings.Contains(name, ".") {
		return "嵌套超过一层的对象字段暂不支持登记"
	}
	return flattenedObject
}

// Text patterns that the result reader converts back to typed values. Leading
// zeros (other than a lone integer zero) mark a code, not a quantity, and long
// digit strings exceed the precision a number column can keep.
var (
	textInteger = regexp.MustCompile(`^-?(0|[1-9][0-9]{0,14})$`)
	textDecimal = regexp.MustCompile(`^-?(0|[1-9][0-9]{0,14})\.[0-9]{1,12}$`)
	textDate    = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}$`)
)

// textTimestampLayouts are the timestamp forms the reader accepts from text:
// RFC 3339 with an offset, and local wall-clock times with separators.
var textTimestampLayouts = []string{time.RFC3339Nano, "2006-01-02 15:04:05", "2006-01-02T15:04:05", "2006/01/02 15:04:05", "2006-01-02 15:04"}

// textValueKind classifies a quoted JSON value by its content: integer,
// decimal, date or timestamp when the whole text is exactly such a value, and
// string otherwise. Surrounding blanks, signs like "+" and exponents stay text
// because the reader would not accept them. A digit-only date such as 20240131
// is typed as an integer, which still orders and compares correctly.
func textValueKind(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) != nil {
		return "string"
	}
	switch {
	case textInteger.MatchString(text):
		return "integer"
	case textDecimal.MatchString(text):
		return "decimal"
	case textDate.MatchString(text):
		if _, err := time.Parse(time.DateOnly, text); err == nil {
			return "date"
		}
		return "string"
	}
	for _, layout := range textTimestampLayouts {
		if at, err := time.Parse(layout, text); err == nil && at.Year() >= 1 {
			return "timestamp"
		}
	}
	return "string"
}

// collectSampleValues records the distinct values of each low-cardinality text
// field: at most maxSampleValues values, each repeated on average at least
// twice, none longer than maxSampleValueLength. Identifier-like fields and the
// sort key are skipped because their values name rows, not categories.
func collectSampleValues(rows []map[string]json.RawMessage, columns []DiscoveredColumn, sortKey []string) {
	for i := range columns {
		column := &columns[i]
		if column.Type != "string" || looksLikeIdentifier(column.Name) || slicesContains(sortKey, column.Name) {
			continue
		}
		values, counted, eligible := []string{}, 0, true
		distinct := map[string]bool{}
		for _, row := range rows {
			raw, ok := row[column.Name]
			if !ok || isNullJSON(raw) {
				continue
			}
			var text string
			if json.Unmarshal(raw, &text) != nil || strings.TrimSpace(text) == "" || utf8.RuneCountInString(text) > maxSampleValueLength {
				eligible = false
				break
			}
			counted++
			if !distinct[text] {
				if len(distinct) == maxSampleValues {
					eligible = false
					break
				}
				distinct[text] = true
				values = append(values, text)
			}
		}
		if eligible && len(values) > 0 && len(values)*2 <= counted {
			sort.Strings(values)
			column.SampleValues = values
		}
	}
}

// slicesContains avoids importing slices for a single membership test.
func slicesContains(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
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

// chooseSortKey picks the smallest field that identifies every sampled row,
// preferring an explicit identifier over a number that merely looks unique.
// Registered fields are never required, so a nullable field is still usable:
// fields without nulls are tried first, and nulls sort after every value.
func chooseSortKey(rows []map[string]json.RawMessage, columns []DiscoveredColumn, usable []string) ([]string, string) {
	// Identifier-looking fields make better keys than a numeric measure that
	// merely happens to differ row by row, so they are tried first. Fields the
	// sample never left empty come before those that may hold null.
	ordered := make([]DiscoveredColumn, 0, len(columns))
	for _, nullable := range []bool{false, true} {
		for _, identifier := range []bool{true, false} {
			for _, column := range columns {
				if column.Nullable == nullable && looksLikeIdentifier(column.Name) == identifier {
					ordered = append(ordered, column)
				}
			}
		}
	}
	for _, column := range ordered {
		if uniqueAcrossRows(rows, []string{column.Name}) {
			return []string{column.Name}, "字段 " + column.Name + " 在样本中每行都不同，可直接作为稳定排序键"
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
	return nil, "响应中没有可用作排序键的字段"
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
				// A null key value is allowed, but two rows that share it are not
				// unique, so nulls take part in the identity like any other value.
				parts = append(parts, "\x00null")
				continue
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
