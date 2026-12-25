package platform

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"rulehub/internal/engine"
)

const (
	mcpQueryDefaultLimit = 50
	mcpQueryMaxLimit     = 200
	mcpMaxGroupMetrics   = 20
	mcpMaxGroupByFields  = 10
	mcpMaxSampleRowRefs  = 5
)

// mcpDatasetFilter is one condition: field + op + value, or an expression
// that holds or not (e.g. abs({当月利润}) > abs({同期利润})).
type mcpDatasetFilter struct {
	Field string `json:"field,omitempty"`
	Op    string `json:"op,omitempty"`
	Value any    `json:"value,omitempty"`
	Expr  string `json:"expr,omitempty"`
}

type mcpDatasetMetric struct {
	Alias string `json:"alias,omitempty"`
	Op    string `json:"op"`
	Field string `json:"field,omitempty"`
	// Denominator and Scale apply to ratio_of_sums (processing steps):
	// sum(Field) / sum(Denominator) * Scale.
	Denominator string `json:"denominator,omitempty"`
	Scale       any    `json:"scale,omitempty"`
}

type mcpDatasetOrder struct {
	Field     string `json:"field"`
	Direction string `json:"direction,omitempty"`
}

type mcpQueryDatasetArgs struct {
	Dataset string             `json:"dataset"`
	Filters []mcpDatasetFilter `json:"filters,omitempty"`
	GroupBy []string           `json:"groupBy,omitempty"`
	Metrics []mcpDatasetMetric `json:"metrics,omitempty"`
	OrderBy []mcpDatasetOrder  `json:"orderBy,omitempty"`
	Select  []string           `json:"select,omitempty"`
	Limit   *int               `json:"limit,omitempty"`
	Offset  *int               `json:"offset,omitempty"`
	Sample  *int               `json:"sample,omitempty"`
	// ctx 供执行引擎响应取消，不来自请求。
	ctx context.Context
}

type indexedRow struct {
	rowNum int // 1-based row index in the authorized dataset
	data   body
}

func resolveDatasetColumn(columns []engine.Column, rows []body, name string) (string, bool) {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return "", false
	}
	for _, c := range columns {
		if c.Field == trimmed {
			return c.Field, true
		}
	}
	for _, c := range columns {
		if c.Label == trimmed || c.FieldID == trimmed {
			return c.Field, true
		}
	}
	for _, c := range columns {
		if strings.EqualFold(c.Field, trimmed) || strings.EqualFold(c.Label, trimmed) {
			return c.Field, true
		}
	}
	if len(rows) > 0 {
		if _, ok := rows[0][trimmed]; ok {
			return trimmed, true
		}
		for k := range rows[0] {
			if strings.EqualFold(k, trimmed) {
				return k, true
			}
		}
	}
	return "", false
}

// executeMCPDatasetQuery 查询一份数据。字段写错时在错误后列出该数据集的可用字段，模型据此一次改对，不必逐个猜测。
func executeMCPDatasetQuery(ds conclusionDatasetInput, args mcpQueryDatasetArgs) (body, error) {
	out, err := runMCPDatasetQuery(ds, args)
	// 聚合结果的 orderBy 只能用别名，错误中已单独列出，不再附原始字段。
	if err != nil && unknownFieldError.MatchString(err.Error()) && !strings.Contains(err.Error(), "in aggregate result") {
		return nil, fmt.Errorf("%w; fields available in %s: %s", err, ds.ID, columnFieldList(ds.Columns, 40))
	}
	return out, err
}

// unknownFieldError 识别查询中各处「字段不存在」的错误：select、groupBy、orderBy、metric 与 filters。
var unknownFieldError = regexp.MustCompile(`unknown (\w+ )?field`)

// runMCPDatasetQuery 执行查询本身，错误只说明哪一处不成立。
func runMCPDatasetQuery(ds conclusionDatasetInput, args mcpQueryDatasetArgs) (body, error) {
	if len(args.GroupBy) > mcpMaxGroupByFields {
		return nil, fmt.Errorf("groupBy supports at most %d fields", mcpMaxGroupByFields)
	}
	if len(args.Metrics) > mcpMaxGroupMetrics {
		return nil, fmt.Errorf("metrics supports at most %d aggregations", mcpMaxGroupMetrics)
	}
	limit := mcpQueryDefaultLimit
	if args.Limit != nil {
		if *args.Limit < 1 || *args.Limit > mcpQueryMaxLimit {
			return nil, fmt.Errorf("limit must be between 1 and %d", mcpQueryMaxLimit)
		}
		limit = *args.Limit
	}
	offset := 0
	if args.Offset != nil {
		if *args.Offset < 0 {
			return nil, fmt.Errorf("offset must be >= 0")
		}
		offset = *args.Offset
	}
	if args.Sample != nil && (*args.Sample < 1 || *args.Sample > mcpQueryMaxLimit) {
		return nil, fmt.Errorf("sample must be between 1 and %d", mcpQueryMaxLimit)
	}

	// Resolve filters (field conditions and expression conditions alike).
	filters, err := compileFilterConditions(ds.Columns, ds.Rows, args.Filters)
	if err != nil {
		return nil, fmt.Errorf("filters: %w", err)
	}

	q := mcpQueryPlan{filters: filters, offset: offset, limit: limit}

	// Aggregate / GroupBy mode
	if len(args.GroupBy) > 0 || len(args.Metrics) > 0 {
		return executeMCPAggregateQuery(ds, q, args)
	}

	// Detail / Sample mode
	var selectedCols []string
	if len(args.Select) > 0 {
		selectedCols = make([]string, 0, len(args.Select))
		for _, name := range args.Select {
			// _row 是每行结果自带的行号，模型常照着结果把它写进 select；它总会返回，不必报错。
			if strings.TrimSpace(name) == "_row" {
				continue
			}
			col, ok := resolveDatasetColumn(ds.Columns, ds.Rows, name)
			if !ok {
				return nil, fmt.Errorf("unknown select field %q", name)
			}
			if !slices.Contains(selectedCols, col) {
				selectedCols = append(selectedCols, col)
			}
		}
	}

	// Optional ordering
	for _, o := range args.OrderBy {
		col, ok := resolveDatasetColumn(ds.Columns, ds.Rows, o.Field)
		if !ok {
			return nil, fmt.Errorf("unknown orderBy field %q", o.Field)
		}
		dir := strings.ToLower(strings.TrimSpace(o.Direction))
		if dir != "" && dir != "asc" && dir != "desc" {
			return nil, fmt.Errorf("invalid orderBy direction %q", o.Direction)
		}
		q.orders = append(q.orders, orderSpec{field: col, desc: dir == "desc"})
	}
	if args.Sample != nil {
		q.sample = *args.Sample
	}
	res, err := q.run(args.ctx, ds)
	if err != nil {
		return nil, err
	}

	outRows := make([]body, 0, len(res.rows))
	for _, r := range res.rows {
		item := body{"_row": r.rowNum}
		if len(selectedCols) > 0 {
			for _, col := range selectedCols {
				item[col] = transportScalar(r.data[col])
			}
		} else {
			for k, v := range r.data {
				item[k] = transportScalar(v)
			}
		}
		outRows = append(outRows, item)
	}

	cols := make([]body, 0, len(ds.Columns))
	for _, c := range ds.Columns {
		if len(selectedCols) == 0 || slices.Contains(selectedCols, c.Field) {
			cols = append(cols, body{"field": c.Field, "label": c.Label, "type": c.Type})
		}
	}
	return body{
		"dataset":      ds.ID,
		"datasetId":    ds.Dataset,
		"name":         ds.Name,
		"totalRows":    len(ds.Rows),
		"matchedRows":  res.matched,
		"returnedRows": len(outRows),
		"offset":       offset,
		"limit":        limit,
		"partial":      ds.Partial,
		"columns":      cols,
		"rows":         outRows,
	}, nil
}

// mcpQueryPlan 是一次已通过校验的查询。grouped 为真时按 groups 汇总 metrics，否则返回明细行。
type mcpQueryPlan struct {
	filters       []compiledCondition
	orders        []orderSpec
	offset, limit int
	sample        int
	grouped       bool
	groups        []string
	metrics       []queryMetric
}

// queryMetric 是一个已解析的指标。
type queryMetric struct{ alias, op, field string }

// queryResult 是查询的计算结果：满足条件的行数，以及截取后的明细行或分组。total 为截取前的组数。
type queryResult struct {
	matched, total int
	rows           []indexedRow
	groups         []body
}

// legacy 用现有引擎计算。
func (q mcpQueryPlan) legacy(ds conclusionDatasetInput) (queryResult, error) {
	matched := make([]indexedRow, 0, len(ds.Rows))
	for idx, row := range ds.Rows {
		if matchConditions(row, q.filters, false) {
			matched = append(matched, indexedRow{rowNum: idx + 1, data: row})
		}
	}
	if q.grouped {
		return q.aggregate(matched)
	}
	if len(q.orders) > 0 {
		slices.SortStableFunc(matched, func(a, b indexedRow) int {
			if c := compareOrder(a.data, b.data, q.orders); c != 0 {
				return c
			}
			return cmp.Compare(a.rowNum, b.rowNum)
		})
	}
	return queryResult{matched: len(matched), rows: q.page(matched)}, nil
}

// page 取抽样的行或指定的一页。
func (q mcpQueryPlan) page(matched []indexedRow) []indexedRow {
	if q.sample > 0 {
		return deterministicSampleRows(matched, q.sample)
	}
	if q.offset < len(matched) {
		return matched[q.offset:min(q.offset+q.limit, len(matched))]
	}
	return nil
}

// aggregate 按分组字段汇总满足条件的行，排序后取指定的一页。
func (q mcpQueryPlan) aggregate(matched []indexedRow) (queryResult, error) {
	type groupBucket struct {
		keyValues []any
		rows      []indexedRow
	}
	bucketMap := map[string]*groupBucket{}
	bucketOrder := make([]*groupBucket, 0)

	if len(q.groups) == 0 {
		b := &groupBucket{rows: matched}
		bucketOrder = append(bucketOrder, b)
	} else {
		for _, r := range matched {
			vals := make([]any, len(q.groups))
			parts := make([]string, len(q.groups))
			for i, f := range q.groups {
				vals[i] = r.data[f]
				parts[i] = canonicalKeyString(r.data[f])
			}
			key := strings.Join(parts, "\x00")
			b := bucketMap[key]
			if b == nil {
				b = &groupBucket{keyValues: vals}
				bucketMap[key] = b
				bucketOrder = append(bucketOrder, b)
			}
			b.rows = append(b.rows, r)
		}
	}

	results := make([]body, 0, len(bucketOrder))
	for _, b := range bucketOrder {
		out := body{}
		for i, gf := range q.groups {
			out[gf] = transportScalar(b.keyValues[i])
		}
		for _, m := range q.metrics {
			val, err := computeMCPMetric(b.rows, m.op, m.field)
			if err != nil {
				return queryResult{}, err
			}
			out[m.alias] = val
		}
		out["_rowCount"] = len(b.rows)
		sampleRefs := make([]int, 0, min(len(b.rows), mcpMaxSampleRowRefs))
		for i := 0; i < len(b.rows) && i < mcpMaxSampleRowRefs; i++ {
			sampleRefs = append(sampleRefs, b.rows[i].rowNum)
		}
		out["_sampleRows"] = sampleRefs
		results = append(results, out)
	}

	if len(q.orders) > 0 {
		slices.SortStableFunc(results, func(a, b body) int { return compareOrder(a, b, q.orders) })
	}
	page := []body{}
	if q.offset < len(results) {
		page = results[q.offset:min(q.offset+q.limit, len(results))]
	}
	return queryResult{matched: len(matched), total: len(results), groups: page}, nil
}

// executeMCPAggregateQuery 校验并执行汇总查询，再组装结果。
func executeMCPAggregateQuery(ds conclusionDatasetInput, q mcpQueryPlan, args mcpQueryDatasetArgs) (body, error) {
	groupFields := make([]string, 0, len(args.GroupBy))
	for _, g := range args.GroupBy {
		col, ok := resolveDatasetColumn(ds.Columns, ds.Rows, g)
		if !ok {
			return nil, fmt.Errorf("unknown groupBy field %q", g)
		}
		if !slices.Contains(groupFields, col) {
			groupFields = append(groupFields, col)
		}
	}

	metrics := args.Metrics
	if len(metrics) == 0 {
		metrics = []mcpDatasetMetric{{Alias: "count", Op: "count"}}
	}
	compiledMetrics := make([]queryMetric, 0, len(metrics))
	usedAliases := map[string]bool{}
	for _, gf := range groupFields {
		usedAliases[gf] = true
	}
	for i, m := range metrics {
		op := strings.ToLower(strings.TrimSpace(m.Op))
		if op == "distinct" {
			op = "count_distinct"
		}
		switch op {
		case "count", "sum", "avg", "min", "max", "count_distinct", "median":
		default:
			return nil, fmt.Errorf("unsupported metric op %q (allowed: count, sum, avg, min, max, count_distinct)", m.Op)
		}
		var field string
		if op != "count" || strings.TrimSpace(m.Field) != "" {
			if strings.TrimSpace(m.Field) != "" && strings.TrimSpace(m.Field) != "*" {
				col, ok := resolveDatasetColumn(ds.Columns, ds.Rows, m.Field)
				if !ok {
					return nil, fmt.Errorf("unknown metric field %q", m.Field)
				}
				field = col
			} else if op != "count" {
				return nil, fmt.Errorf("metric %q requires a field", op)
			}
		}
		alias := strings.TrimSpace(m.Alias)
		if alias == "" {
			if field != "" {
				alias = op + "_" + field
			} else {
				alias = op
			}
		}
		if usedAliases[alias] {
			alias = fmt.Sprintf("%s_%d", alias, i+1)
		}
		usedAliases[alias] = true
		compiledMetrics = append(compiledMetrics, queryMetric{alias: alias, op: op, field: field})
	}

	for _, o := range args.OrderBy {
		target := strings.TrimSpace(o.Field)
		if !usedAliases[target] && target != "_rowCount" {
			if col, ok := resolveDatasetColumn(ds.Columns, ds.Rows, target); ok && usedAliases[col] {
				target = col
			} else {
				return nil, fmt.Errorf("unknown orderBy field %q in aggregate result; available: %s", o.Field, strings.Join(slices.Sorted(maps.Keys(usedAliases)), ", "))
			}
		}
		dir := strings.ToLower(strings.TrimSpace(o.Direction))
		if dir != "" && dir != "asc" && dir != "desc" {
			return nil, fmt.Errorf("invalid orderBy direction %q", o.Direction)
		}
		q.orders = append(q.orders, orderSpec{field: target, desc: dir == "desc"})
	}
	q.grouped, q.groups, q.metrics = true, groupFields, compiledMetrics
	res, err := q.run(args.ctx, ds)
	if err != nil {
		return nil, err
	}

	metricMeta := make([]body, 0, len(compiledMetrics))
	for _, m := range compiledMetrics {
		entry := body{"alias": m.alias, "op": m.op}
		if m.field != "" {
			entry["field"] = m.field
		}
		metricMeta = append(metricMeta, entry)
	}

	return body{
		"dataset":        ds.ID,
		"datasetId":      ds.Dataset,
		"name":           ds.Name,
		"totalRows":      len(ds.Rows),
		"matchedRows":    res.matched,
		"totalGroups":    res.total,
		"returnedGroups": len(res.groups),
		"offset":         q.offset,
		"limit":          q.limit,
		"partial":        ds.Partial,
		"groupBy":        groupFields,
		"metrics":        metricMeta,
		"rows":           res.groups,
	}, nil
}

func computeMCPMetric(rows []indexedRow, op, field string) (any, error) {
	switch op {
	case "count":
		if field == "" {
			return len(rows), nil
		}
		n := 0
		for _, r := range rows {
			if !isMCPNull(r.data[field]) {
				n++
			}
		}
		return n, nil
	case "count_distinct":
		seen := map[string]bool{}
		for _, r := range rows {
			v := r.data[field]
			if isMCPNull(v) {
				continue
			}
			seen[canonicalKeyString(v)] = true
		}
		return len(seen), nil
	case "sum":
		total := new(big.Rat)
		count := 0
		for _, r := range rows {
			if rat, ok := parseMCPRat(r.data[field]); ok {
				total.Add(total, rat)
				count++
			}
		}
		if count == 0 {
			return nil, nil
		}
		return formatRatValue(total), nil
	case "avg":
		total := new(big.Rat)
		count := 0
		for _, r := range rows {
			if rat, ok := parseMCPRat(r.data[field]); ok {
				total.Add(total, rat)
				count++
			}
		}
		if count == 0 {
			return nil, nil
		}
		avg := new(big.Rat).Quo(total, big.NewRat(int64(count), 1))
		return formatRatValue(avg), nil
	case "median":
		// The middle value of the non-null numbers; the mean of the two
		// middle values when their count is even.
		var vals []*big.Rat
		for _, r := range rows {
			if rat, ok := parseMCPRat(r.data[field]); ok {
				vals = append(vals, rat)
			}
		}
		m, ok := medianRat(vals)
		if !ok {
			return nil, nil
		}
		return formatRatValue(m), nil
	case "min", "max":
		var best any
		hasBest := false
		for _, r := range rows {
			v := r.data[field]
			if isMCPNull(v) {
				continue
			}
			if !hasBest {
				best, hasBest = v, true
				continue
			}
			c := compareMCPValues(v, best)
			if (op == "min" && c < 0) || (op == "max" && c > 0) {
				best = v
			}
		}
		if !hasBest {
			return nil, nil
		}
		return transportScalar(best), nil
	default:
		return nil, fmt.Errorf("unsupported op %q", op)
	}
}

func normalizeFilterOp(op string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(op)) {
	case "eq", "=", "==":
		return "eq", true
	case "ne", "neq", "!=", "<>":
		return "ne", true
	case "gt", ">":
		return "gt", true
	case "gte", "ge", ">=":
		return "gte", true
	case "lt", "<":
		return "lt", true
	case "lte", "le", "<=":
		return "lte", true
	case "in":
		return "in", true
	case "not_in", "nin":
		return "not_in", true
	case "contains":
		return "contains", true
	case "not_contains":
		return "not_contains", true
	case "starts_with", "startswith":
		return "starts_with", true
	case "ends_with", "endswith":
		return "ends_with", true
	case "is_null", "null":
		return "is_null", true
	case "is_not_null", "not_null":
		return "is_not_null", true
	default:
		return "", false
	}
}

func isMCPNull(v any) bool {
	if v == nil {
		return true
	}
	if s, ok := v.(string); ok && strings.TrimSpace(s) == "" {
		return false
	}
	return false
}

func matchMCPFilter(cell any, op string, target any) bool {
	switch op {
	case "is_null":
		return cell == nil || (fmt.Sprint(cell) == "" && isString(cell))
	case "is_not_null":
		return !(cell == nil || (fmt.Sprint(cell) == "" && isString(cell)))
	case "eq":
		if cell == nil || target == nil {
			return cell == target
		}
		return compareMCPValues(cell, target) == 0
	case "ne":
		if cell == nil || target == nil {
			return cell != target
		}
		return compareMCPValues(cell, target) != 0
	case "gt":
		if cell == nil || target == nil {
			return false
		}
		return compareMCPValues(cell, target) > 0
	case "gte":
		if cell == nil || target == nil {
			return false
		}
		return compareMCPValues(cell, target) >= 0
	case "lt":
		if cell == nil || target == nil {
			return false
		}
		return compareMCPValues(cell, target) < 0
	case "lte":
		if cell == nil || target == nil {
			return false
		}
		return compareMCPValues(cell, target) <= 0
	case "in", "not_in":
		list, ok := target.([]any)
		if !ok {
			if s, ok := target.(string); ok {
				for _, part := range strings.Split(s, ",") {
					list = append(list, strings.TrimSpace(part))
				}
			} else {
				list = []any{target}
			}
		}
		found := false
		for _, item := range list {
			if cell != nil && item != nil && compareMCPValues(cell, item) == 0 {
				found = true
				break
			}
		}
		if op == "in" {
			return found
		}
		return !found
	case "contains":
		if cell == nil || target == nil {
			return false
		}
		return strings.Contains(strings.ToLower(fmt.Sprint(cell)), strings.ToLower(fmt.Sprint(target)))
	case "not_contains":
		if cell == nil {
			return true
		}
		if target == nil {
			return false
		}
		return !strings.Contains(strings.ToLower(fmt.Sprint(cell)), strings.ToLower(fmt.Sprint(target)))
	case "starts_with":
		if cell == nil || target == nil {
			return false
		}
		return strings.HasPrefix(strings.ToLower(fmt.Sprint(cell)), strings.ToLower(fmt.Sprint(target)))
	case "ends_with":
		if cell == nil || target == nil {
			return false
		}
		return strings.HasSuffix(strings.ToLower(fmt.Sprint(cell)), strings.ToLower(fmt.Sprint(target)))
	default:
		return false
	}
}

func isString(v any) bool {
	_, ok := v.(string)
	return ok
}

func parseMCPRat(v any) (*big.Rat, bool) {
	if v == nil {
		return nil, false
	}
	switch x := v.(type) {
	case int:
		return big.NewRat(int64(x), 1), true
	case int32:
		return big.NewRat(int64(x), 1), true
	case int64:
		return big.NewRat(x, 1), true
	case uint:
		return new(big.Rat).SetInt(new(big.Int).SetUint64(uint64(x))), true
	case uint64:
		return new(big.Rat).SetInt(new(big.Int).SetUint64(x)), true
	case float32:
		r, ok := new(big.Rat).SetString(strconv.FormatFloat(float64(x), 'g', -1, 32))
		return r, ok
	case float64:
		r, ok := new(big.Rat).SetString(strconv.FormatFloat(x, 'g', -1, 64))
		return r, ok
	case json.Number:
		r, ok := new(big.Rat).SetString(strings.TrimSpace(x.String()))
		return r, ok
	case *big.Rat:
		if x == nil {
			return nil, false
		}
		return new(big.Rat).Set(x), true
	case string:
		s := strings.TrimSpace(strings.ReplaceAll(x, ",", ""))
		if s == "" {
			return nil, false
		}
		r, ok := new(big.Rat).SetString(s)
		return r, ok
	default:
		return nil, false
	}
}

func formatRatValue(r *big.Rat) string {
	if r == nil {
		return ""
	}
	if r.IsInt() {
		return r.Num().String()
	}
	// Format up to 6 decimal places and trim trailing zeros for clean exact decimals.
	s := r.FloatString(6)
	s = strings.TrimRight(s, "0")
	s = strings.TrimRight(s, ".")
	if s == "" || s == "-0" {
		return "0"
	}
	return s
}

func compareMCPValues(a, b any) int {
	if a == nil && b == nil {
		return 0
	}
	if a == nil {
		return -1
	}
	if b == nil {
		return 1
	}
	if ra, oka := parseMCPRat(a); oka {
		if rb, okb := parseMCPRat(b); okb {
			return ra.Cmp(rb)
		}
	}
	return strings.Compare(fmt.Sprint(a), fmt.Sprint(b))
}

func canonicalKeyString(v any) string {
	if v == nil {
		return "<nil>"
	}
	if r, ok := parseMCPRat(v); ok {
		return "num:" + r.RatString()
	}
	return "str:" + fmt.Sprint(v)
}

func transportScalar(v any) any {
	switch v.(type) {
	case json.Number, int, int32, int64, uint, uint64, float32, float64:
		return fmt.Sprint(v)
	default:
		return v
	}
}

func deterministicSampleRows(rows []indexedRow, n int) []indexedRow {
	if n >= len(rows) {
		return rows
	}
	if n == 1 {
		return rows[:1]
	}
	out := make([]indexedRow, 0, n)
	step := float64(len(rows)-1) / float64(n-1)
	for i := 0; i < n; i++ {
		idx := int(float64(i)*step + 0.5)
		if idx >= len(rows) {
			idx = len(rows) - 1
		}
		out = append(out, rows[idx])
	}
	return out
}

// medianRat returns the median of vals (the mean of the two middle values
// for an even count); false when vals is empty. vals is sorted in place.
func medianRat(vals []*big.Rat) (*big.Rat, bool) {
	if len(vals) == 0 {
		return nil, false
	}
	slices.SortFunc(vals, func(a, b *big.Rat) int { return a.Cmp(b) })
	mid := len(vals) / 2
	if len(vals)%2 == 1 {
		return new(big.Rat).Set(vals[mid]), true
	}
	sum := new(big.Rat).Add(vals[mid-1], vals[mid])
	return sum.Quo(sum, big.NewRat(2, 1)), true
}
