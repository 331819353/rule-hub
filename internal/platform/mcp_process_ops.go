package platform

// Analytical processing operators beyond filter/derive/aggregate: window
// functions, period-over-period comparison and pivot. Like the other steps
// they are deterministic and keep each output row's lineage to the source
// rows it stands for:
//
//   - window and compare_period keep every input row and only add columns;
//     a row's lineage stays its own source rows, so the rule assertions on
//     the result (rows_match, covers…) judge the same rows as before. The
//     rows a value was computed from (the partition, the earlier period) are
//     recorded in the step detail.
//   - pivot groups rows like aggregate; an output row's lineage is the union
//     of the rows it was built from.

import (
	"cmp"
	"fmt"
	"math/big"
	"slices"
	"strings"

	"rulehub/internal/engine"
)

// Limits of the analytical operators.
const (
	mcpWindowMaxFuncs   = 10    // functions in one window step
	mcpPivotMaxColumns  = 60    // distinct pivot values (output columns)
	mcpCompareMaxFields = 10    // value fields of one compare_period step
	emptyPivot          = "（空）" // 行转列字段为空时的列名
)

// mcpWindowFunc is one function of a window step:
//
//	row_number / rank / dense_rank   position in the partition by orderBy
//	cumsum                           running sum of field up to the row
//	lag / lead                       field of the row offset rows before/after
//	share                            field / partition sum of field * scale
//	partition_sum / partition_avg /
//	partition_min / partition_max /
//	partition_count                  the partition's total of field
type mcpWindowFunc struct {
	Alias  string `json:"alias"`
	Fn     string `json:"fn"`
	Field  string `json:"field,omitempty"`
	Offset int    `json:"offset,omitempty"`
	Scale  any    `json:"scale,omitempty"`
}

// windowFnNeedsField lists the functions that read a field.
var windowFnNeedsField = map[string]bool{
	"cumsum": true, "lag": true, "lead": true, "share": true,
	"partition_sum": true, "partition_avg": true, "partition_min": true, "partition_max": true,
	"run_id": true, "run_length": true,
}

// windowFnNames lists every supported window function, for errors.
const windowFnNames = "row_number, rank, dense_rank, cumsum, lag, lead, share, partition_sum, partition_avg, partition_min, partition_max, partition_count, run_id, run_length"

// processWindow adds window-function columns: rows are split into partitions
// by partitionBy (one partition when empty) and ordered within each by
// orderBy; the output keeps the input rows in their input order.
func processWindow(rows []processedRow, columns []engine.Column, step mcpProcessStep) ([]processedRow, []engine.Column, body, error) {
	if len(step.Windows) == 0 {
		return nil, nil, nil, fmt.Errorf("window requires windows (functions to compute)")
	}
	if len(step.Windows) > mcpWindowMaxFuncs {
		return nil, nil, nil, fmt.Errorf("windows supports at most %d functions", mcpWindowMaxFuncs)
	}
	sample := sampleBodies(rows)
	partition, err := resolveFieldList(columns, sample, step.PartitionBy, "partitionBy")
	if err != nil {
		return nil, nil, nil, err
	}
	order, orderDetail, err := resolveOrder(columns, sample, step.OrderBy)
	if err != nil {
		return nil, nil, nil, err
	}
	type fn struct {
		alias, name, field string
		offset             int
		scale              *big.Rat
	}
	fns := make([]fn, 0, len(step.Windows))
	used := map[string]bool{}
	for _, c := range columns {
		used[c.Field] = true
	}
	detail := make([]body, 0, len(step.Windows))
	for _, w := range step.Windows {
		name := strings.ToLower(strings.TrimSpace(w.Fn))
		switch name {
		case "row_number", "rank", "dense_rank", "cumsum", "lag", "lead", "share",
			"partition_sum", "partition_avg", "partition_min", "partition_max", "partition_count", "run_id", "run_length":
		default:
			return nil, nil, nil, fmt.Errorf("unsupported window fn %q (allowed: %s)", w.Fn, windowFnNames)
		}
		f := fn{alias: strings.TrimSpace(w.Alias), name: name, offset: w.Offset}
		if f.alias == "" {
			return nil, nil, nil, fmt.Errorf("window fn %s requires an alias (the new column name)", name)
		}
		if used[f.alias] {
			return nil, nil, nil, fmt.Errorf("window alias %q already exists; %s", f.alias, existingFieldHint)
		}
		used[f.alias] = true
		if windowFnNeedsField[name] {
			field, ok := resolveDatasetColumn(columns, sample, w.Field)
			if !ok {
				return nil, nil, nil, fmt.Errorf("unknown field %q", w.Field)
			}
			f.field = field
		}
		if (name == "row_number" || name == "rank" || name == "dense_rank" || name == "cumsum" || name == "lag" || name == "lead" || name == "run_id" || name == "run_length") && len(order) == 0 {
			return nil, nil, nil, fmt.Errorf("window fn %s requires orderBy (row order is otherwise arbitrary)", name)
		}
		if name == "lag" || name == "lead" {
			if f.offset == 0 {
				f.offset = 1
			}
			if f.offset < 0 {
				return nil, nil, nil, fmt.Errorf("window fn %s offset must be positive", name)
			}
		}
		if name == "share" {
			f.scale = big.NewRat(100, 1)
			if w.Scale != nil {
				s, ok := parseMCPRat(w.Scale)
				if !ok {
					return nil, nil, nil, fmt.Errorf("share scale must be a number")
				}
				f.scale = s
			}
		}
		fns = append(fns, f)
		entry := body{"alias": f.alias, "fn": name}
		if f.field != "" {
			entry["field"] = f.field
		}
		if name == "lag" || name == "lead" {
			entry["offset"] = f.offset
		}
		detail = append(detail, entry)
	}

	newCols := slices.Clone(columns)
	for _, f := range fns {
		typ := "decimal"
		switch f.name {
		case "row_number", "rank", "dense_rank", "partition_count", "run_id", "run_length":
			typ = "integer"
		case "lag", "lead", "partition_min", "partition_max":
			if i := slices.IndexFunc(columns, func(c engine.Column) bool { return c.Field == f.field }); i >= 0 {
				typ = columns[i].Type
			}
		}
		newCols = append(newCols, engine.Column{Field: f.alias, Label: f.alias, Type: typ})
	}
	return nil, newCols, body{"partitionBy": partition, "orderBy": orderDetail, "windows": detail, "partitions": 0}, nil
}

// orderSpec is one resolved orderBy entry.
type orderSpec struct {
	field string
	desc  bool
	// nullsLast 表示升序时空值也排在最后；降序时空值本来就在最后。
	nullsLast bool
}

// resolveOrder resolves orderBy entries against the working columns.
func resolveOrder(columns []engine.Column, sample []body, orderBy []mcpDatasetOrder) ([]orderSpec, []body, error) {
	specs := make([]orderSpec, 0, len(orderBy))
	detail := make([]body, 0, len(orderBy))
	for _, o := range orderBy {
		field, ok := resolveDatasetColumn(columns, sample, o.Field)
		if !ok {
			return nil, nil, fmt.Errorf("unknown orderBy field %q", o.Field)
		}
		dir := strings.ToLower(strings.TrimSpace(o.Direction))
		if dir != "" && dir != "asc" && dir != "desc" {
			return nil, nil, fmt.Errorf("invalid orderBy direction %q", o.Direction)
		}
		specs = append(specs, orderSpec{field: field, desc: dir == "desc", nullsLast: o.Nulls == "last"})
		detail = append(detail, orderDetailOf(field, dir, o.Nulls))
	}
	return specs, detail, nil
}

// orderDetailOf 是一项排序在步骤说明中的写法；只有指定空值在最后时才写出 nulls，已有步骤的说明不变。
func orderDetailOf(field, dir, nulls string) body {
	out := body{"field": field, "direction": cmp.Or(dir, "asc")}
	if nulls == "last" {
		out["nulls"] = nulls
	}
	return out
}

// resolveFieldList resolves a list of field names (deduplicated).
func resolveFieldList(columns []engine.Column, sample []body, names []string, what string) ([]string, error) {
	out := make([]string, 0, len(names))
	for _, n := range names {
		field, ok := resolveDatasetColumn(columns, sample, n)
		if !ok {
			return nil, fmt.Errorf("unknown %s field %q", what, n)
		}
		if !slices.Contains(out, field) {
			out = append(out, field)
		}
	}
	return out, nil
}

// rowKey is the canonical key of a row over fields.
func rowKey(row body, fields []string) string {
	parts := make([]string, len(fields))
	for i, f := range fields {
		parts[i] = canonicalKeyString(row[f])
	}
	return strings.Join(parts, "\x00")
}

// processComparePeriod adds, for each value field, the value of the same
// object (same partitionBy keys) in the previous period (mode "mom": the
// previous month, week, quarter, year or day, in the period's own format) or
// the same period a year earlier (mode "yoy"), and the change in percent:
//
//	<字段>_上期, <字段>_环比   (mom)
//	<字段>_同期, <字段>_同比   (yoy)
//
// change = (本期 - 基期) / |基期| * 100, empty when the base is missing or 0.
// The earlier period's rows must be in the input (filter to the current
// period after this step).
func processComparePeriod(rows []processedRow, columns []engine.Column, step mcpProcessStep) ([]processedRow, []engine.Column, body, error) {
	sample := sampleBodies(rows)
	period, ok := resolveDatasetColumn(columns, sample, step.Period)
	if !ok {
		return nil, nil, nil, fmt.Errorf("compare_period requires period (the field holding the period, e.g. 2026-11, 2026-W48, 2026Q3) — unknown field %q", step.Period)
	}
	mode := strings.ToLower(strings.TrimSpace(step.Mode))
	if mode != "mom" && mode != "yoy" {
		return nil, nil, nil, fmt.Errorf("compare_period mode must be mom (上期/环比) or yoy (同期/同比)")
	}
	keys, err := resolveFieldList(columns, sample, step.PartitionBy, "partitionBy")
	if err != nil {
		return nil, nil, nil, err
	}
	if len(step.Fields) == 0 || len(step.Fields) > mcpCompareMaxFields {
		return nil, nil, nil, fmt.Errorf("compare_period requires 1 to %d value fields", mcpCompareMaxFields)
	}
	values, err := resolveFieldList(columns, sample, step.Fields, "value")
	if err != nil {
		return nil, nil, nil, err
	}
	baseSuffix, changeSuffix := "_上期", "_环比"
	if mode == "yoy" {
		baseSuffix, changeSuffix = "_同期", "_同比"
	}
	existing := map[string]bool{}
	for _, c := range columns {
		existing[c.Field] = true
	}
	for _, v := range values {
		if existing[v+baseSuffix] || existing[v+changeSuffix] {
			return nil, nil, nil, fmt.Errorf("column %s%s or %s%s already exists", v, baseSuffix, v, changeSuffix)
		}
	}
	newCols := slices.Clone(columns)
	for _, v := range values {
		typ := "decimal"
		if i := slices.IndexFunc(columns, func(c engine.Column) bool { return c.Field == v }); i >= 0 {
			typ = columns[i].Type
		}
		newCols = append(newCols,
			engine.Column{Field: v + baseSuffix, Label: v + baseSuffix, Type: typ},
			engine.Column{Field: v + changeSuffix, Label: v + changeSuffix, Type: "decimal"})
	}
	return nil, newCols, body{"period": period, "mode": mode, "partitionBy": keys, "fields": values, "matched": 0, "unparsedPeriods": 0}, nil
}

// processPivot turns the distinct values of one field into columns: rows are
// grouped by groupBy, and each group gets one column per value of field,
// holding the metric (metrics[0]) over the group's rows with that value.
// Columns are named <prefix><value>, sorted by value (periods read in
// order; the result does not depend on input row order).
func processPivot(rows []processedRow, columns []engine.Column, step mcpProcessStep, distinct []any) ([]processedRow, []engine.Column, body, error) {
	sample := sampleBodies(rows)
	groupFields, err := resolveFieldList(columns, sample, step.GroupBy, "groupBy")
	if err != nil {
		return nil, nil, nil, err
	}
	pivotField, ok := resolveDatasetColumn(columns, sample, step.Field)
	if !ok {
		return nil, nil, nil, fmt.Errorf("pivot requires field (whose values become columns) — unknown field %q", step.Field)
	}
	if len(step.Metrics) != 1 {
		return nil, nil, nil, fmt.Errorf("pivot takes exactly one metric (the value of each new column)")
	}
	m := step.Metrics[0]
	op := strings.ToLower(strings.TrimSpace(m.Op))
	var valueField, denominator string
	switch op {
	case "count":
	case "sum", "avg", "min", "max", "median":
		f, ok := resolveDatasetColumn(columns, sample, m.Field)
		if !ok {
			return nil, nil, nil, fmt.Errorf("unknown metric field %q", m.Field)
		}
		valueField = f
	case "ratio_of_sums":
		if valueField, denominator, _, err = resolveRatioOfSums(columns, sample, m); err != nil {
			return nil, nil, nil, err
		}
	default:
		return nil, nil, nil, fmt.Errorf("unsupported pivot metric op %q (allowed: count, sum, avg, min, max, median, ratio_of_sums)", m.Op)
	}
	// 取值由 DataFusion 去重，编排器只生成列名与契约。
	if len(distinct) > mcpPivotMaxColumns {
		return nil, nil, nil, fmt.Errorf("pivot field %q has more than %d distinct values; filter first", pivotField, mcpPivotMaxColumns)
	}
	pivotValues := make([]string, len(distinct))
	for i, v := range distinct {
		pivotValues[i] = cmp.Or(strings.TrimSpace(cellText(v)), emptyPivot)
	}
	slices.SortStableFunc(pivotValues, func(a, b string) int { return compareMCPValues(a, b) })
	prefix := step.Prefix
	names := make([]string, len(pivotValues))
	taken := map[string]bool{}
	for _, f := range groupFields {
		taken[f] = true
	}
	for i, pv := range pivotValues {
		names[i] = prefix + pv
		if taken[names[i]] {
			return nil, nil, nil, fmt.Errorf("pivot column %q clashes with a groupBy field; set prefix", names[i])
		}
		taken[names[i]] = true
	}
	newCols := make([]engine.Column, 0, len(groupFields)+len(names))
	for _, f := range groupFields {
		col := engine.Column{Field: f, Label: f, Type: "string"}
		if i := slices.IndexFunc(columns, func(c engine.Column) bool { return c.Field == f }); i >= 0 {
			col = columns[i]
		}
		newCols = append(newCols, col)
	}
	typ := "decimal"
	if op == "count" {
		typ = "integer"
	}
	for _, n := range names {
		newCols = append(newCols, engine.Column{Field: n, Label: n, Type: typ})
	}
	metric := body{"op": op, "alias": prefix + "*"}
	if valueField != "" {
		metric["field"] = valueField
	}
	if denominator != "" {
		metric["denominator"] = denominator
	}
	return nil, newCols, body{"groupBy": groupFields, "pivot": pivotField, "columns": names, "metrics": []body{metric}, "groups": 0}, nil
}

// resolveRatioOfSums resolves a ratio_of_sums metric: field is the
// numerator, denominator the denominator, scale (default 1; 100 for a
// percentage) multiplies the ratio.
func resolveRatioOfSums(columns []engine.Column, sample []body, m mcpDatasetMetric) (string, string, *big.Rat, error) {
	num, ok := resolveDatasetColumn(columns, sample, m.Field)
	if !ok {
		return "", "", nil, fmt.Errorf("ratio_of_sums: unknown numerator field %q", m.Field)
	}
	den, ok := resolveDatasetColumn(columns, sample, m.Denominator)
	if !ok {
		return "", "", nil, fmt.Errorf("ratio_of_sums requires denominator — unknown field %q", m.Denominator)
	}
	scale := big.NewRat(1, 1)
	if m.Scale != nil {
		s, ok := parseMCPRat(m.Scale)
		if !ok || s.Sign() == 0 {
			return "", "", nil, fmt.Errorf("ratio_of_sums scale must be a non-zero number")
		}
		scale = s
	}
	return num, den, scale, nil
}
