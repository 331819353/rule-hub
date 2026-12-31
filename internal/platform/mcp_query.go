package platform

import (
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
	// Nulls 为 last 时空值总在最后；为空时空值小于任何取值，即升序在前、降序在后。
	Nulls string `json:"nulls,omitempty"`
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

// unknownFieldName 取出错误中写错的字段名。
var unknownFieldName = regexp.MustCompile(`unknown (?:\w+ )?field ("(?:[^"\\]|\\.)*")`)

// queryError 在「字段不存在」的错误后指出哪些数据集有这个字段。同一单元的原始明细与规则结果表字段不同，
// 智能体常拿结果表新增的列（如「行层级」）去查明细；只列本表字段时它无从得知该查哪一个，会换个写法再试。
func (h *ruleConfigMCPHandler) queryError(ds conclusionDatasetInput, err error) string {
	text := err.Error()
	m := unknownFieldName.FindStringSubmatch(text)
	if m == nil || strings.Contains(text, "in aggregate result") {
		return text
	}
	name, bad := strconv.Unquote(m[1])
	if bad != nil {
		return text
	}
	var owners []string
	for _, other := range h.deliverableInputs() {
		if other.ID == ds.ID {
			continue
		}
		if _, ok := resolveDatasetColumn(other.Columns, other.Rows, name); ok {
			owners = append(owners, fmt.Sprintf("%s (%s)", other.ID, other.Name))
		}
	}
	if len(owners) == 0 {
		return text
	}
	more := ""
	if len(owners) > queryFieldOwners {
		more = fmt.Sprintf(" 等 %d 个", len(owners))
		owners = owners[:queryFieldOwners]
	}
	return fmt.Sprintf("%s。字段「%s」不在 %s，而在 %s%s：需要它时请改查该数据集，否则去掉这个字段", text, name, ds.ID, strings.Join(owners, "、"), more)
}

// queryFieldOwners 是字段写错时最多列出的数据集数。
const queryFieldOwners = 5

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
			cols = append(cols, columnContext(c))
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
			// 汇总沿用来源列的单位，计数除外；查询结果与数据集给出的单位一致。
			if unit, err := summedUnit(ds.Columns, m.op, m.field, ""); err == nil && unit != "" {
				entry["unit"] = unit
			}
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

// numericText 是可以当作数值计算的文字：十进制写法，可带正负号与指数。
// big.Rat 还接受 2026/01（当作分数）与 0x10（十六进制），这两种在业务数据中是日期与编码，不能换算成数值。
var numericText = regexp.MustCompile(`^[+-]?([0-9]+(\.[0-9]*)?|\.[0-9]+)([eE][+-]?[0-9]{1,3})?$`)

// periodText 是以年份开头的期间与日期写法，用于判断是否需要补零后再比较先后。
var periodText = regexp.MustCompile(`^[0-9]{4}(年第?|-?[Ww]|[-/.])[0-9]{1,2}(周|季度|季|月|[-/.月][0-9]{1,2}(日|[T ].*)?)?$`)

// lonelyDigit 匹配前后都不是数字的一位数。
var lonelyDigit = regexp.MustCompile(`(^|[^0-9])([0-9])([^0-9]|$)`)

// orderText 返回比较先后所用的文字：期间与日期的月、日、周不足两位时补零，使 2026-2 排在 2026-10 之前；其余文字不变。
func orderText(s string) string {
	if !periodText.MatchString(s) {
		return s
	}
	// 相邻的两个一位数共用一个分隔符，一次替换只处理其中一个，因此替换两次。
	for range 2 {
		s = lonelyDigit.ReplaceAllString(s, "${1}0${2}${3}")
	}
	return s
}

// parseMCPRat 把单元格取值解析为精确数值，不是数值时 ok 为假。文字允许千位分隔符，但须是十进制写法。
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
		if !numericText.MatchString(s) {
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
	x, y := fmt.Sprint(a), fmt.Sprint(b)
	if c := strings.Compare(orderText(x), orderText(y)); c != 0 {
		return c
	}
	return strings.Compare(x, y)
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
