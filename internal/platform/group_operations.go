package platform

import (
	"encoding/json"
	"fmt"
	"math/big"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"rulehub/internal/engine"
)

// A grouping set selects dimensions and metric indexes from the shared schema.
// Keeping the selected metrics per level preserves independently authored subtotals.
type groupingSet struct {
	Keys    []string `json:"keys"`
	Metrics []int    `json:"metrics"`
}
type groupPredicate struct {
	Field    string `json:"field"`
	Operator string `json:"operator"`
	Value    string `json:"value"`
}

var wholeTable = regexp.MustCompile(`^(?:(?:统计|计算|汇总)\s*(?:整张表|全表|所有记录|全部数据)(?:的)?|(?:整张表|全表|所有记录|全部数据)(?:的)?(?:汇总|总计)?\s*[,，：:]?)\s*(.*)$`)

// Short business requests often omit “分组” or “全表”. Require a metric after
// the verb so existing instructions such as “按分期和渠道汇总” retain their meaning.
var businessGroup = regexp.MustCompile(`^(?:按(?:照)?|依(?:照)?|根据|以)\s*(.+?)\s*(?:统计|汇总)\s*([^，,；;、\s].*)$`)
var businessTotal = regexp.MustCompile(`^统计\s*(.+)$`)
var eachGroup = regexp.MustCompile(`^统计(?:各个|各|每个)\s*(.+?)\s*的\s*(.+)$`)

// A field binding represents one operand. Filters, formulas and subsequent
// steps in a sentence cannot be satisfied by binding the whole clause to a column.
var metricClause = regexp.MustCompile(`剔除|过滤|筛选|移除|排除|标记|只保留|再按|再依|排序|降序|升序|除以|乘以|大于|小于|等于|超过|[<>=*/]`)
var rollupSuffix = regexp.MustCompile(`\s*[,，;；]\s*(?:含|包含|包括|生成|输出|并输出|同时输出)?\s*(?:各级|分级|逐级|各层)?小计(?:和|与|及|、)?(总计)?$`)
var crossPrefix = regexp.MustCompile(`^(?:跨数据集|合并(?:全部|所有)?数据集(?:后)?)\s*[,，:：]?\s*`)
var havingClause = regexp.MustCompile(`^(?:仅|只)?(?:保留|筛选)\s*(.+?)\s*(大于等于|小于等于|不等于|超过|大于|小于|低于|等于|>=|<=|!=|>|<|=)\s*(-?[0-9]+(?:\.[0-9]+)?)\s*(万|亿)?\s*(?:的)?(?:分组|组)$`)
var extraMetric = regexp.MustCompile(`^(.*?)\s*(?:的)?(去重计数|不重复数|非空计数|中位数)$`)
var weightedMetric = regexp.MustCompile(`^(.+?)\s*(?:按|以)\s*(.+?)\s*(?:为权重)?(?:计算)?加权平均(?:值)?$`)
var metricFunction = regexp.MustCompile(`(?i)^(SUM|AVG|MIN|MAX|COUNT_DISTINCT|COUNT|MEDIAN|WEIGHTED_AVG)\s*\(([^()]*)\)$`)
var metricFunctions = map[string]string{"SUM": "sum", "AVG": "avg", "MIN": "min", "MAX": "max", "COUNT": "count", "COUNT_DISTINCT": "distinct", "MEDIAN": "median", "WEIGHTED_AVG": "weighted_avg"}

// metricTerms separates metrics without treating the comma in WEIGHTED_AVG(x,w)
// as a separator. Chinese conjunctions are handled only outside argument lists.
func metricTerms(text string) []string {
	var result []string
	start, depth := 0, 0
	for i := 0; i < len(text); {
		if text[i] == '(' {
			depth++
			i++
			continue
		}
		if text[i] == ')' {
			depth--
			i++
			continue
		}
		separator := ""
		if depth == 0 {
			for _, s := range []string{"以及", "、", "，", ",", "和", "与", "及"} {
				if strings.HasPrefix(text[i:], s) {
					separator = s
					break
				}
			}
		}
		if separator != "" {
			result = append(result, strings.TrimSpace(text[start:i]))
			i += len(separator)
			start = i
			continue
		}
		_, width := utf8.DecodeRuneInString(text[i:])
		i += width
	}
	return append(result, strings.TrimSpace(text[start:]))
}

// extendedMetric recognizes statistical functions and resolves both the measure
// and its optional weight against visible columns.
func extendedMetric(word string, cols []engine.Column, bindings groupFieldBindings) (groupMetric, bool, error) {
	var field, weight, op string
	switch {
	case metricFunction.MatchString(word):
		m := metricFunction.FindStringSubmatch(word)
		op = metricFunctions[strings.ToUpper(m[1])]
		args := strings.Split(m[2], ",")
		if op == "weighted_avg" && len(args) == 2 {
			weight = args[1]
		} else if op == "weighted_avg" || len(args) != 1 {
			return groupMetric{}, true, fmt.Errorf("聚合函数 %s 的参数个数错误", m[1])
		}
		field = args[0]
	case weightedMetric.MatchString(word):
		m := weightedMetric.FindStringSubmatch(word)
		field, weight, op = m[1], m[2], "weighted_avg"
	case extraMetric.MatchString(word):
		m := extraMetric.FindStringSubmatch(word)
		field = m[1]
		op = map[string]string{"去重计数": "distinct", "不重复数": "distinct", "非空计数": "count", "中位数": "median"}[m[2]]
	default:
		return groupMetric{}, false, nil
	}
	f, ok := bindings.resolve(strings.TrimSpace(field), cols)
	if !ok || f.Type == "stringList" || (op != "distinct" && op != "count" && f.Type != "integer" && f.Type != "decimal") {
		return groupMetric{}, true, fmt.Errorf("当前数据无法按所选口径统计「%s」", field)
	}
	metric := groupMetric{planField: f, Op: op}
	if op == "weighted_avg" {
		w, ok := bindings.resolve(strings.TrimSpace(weight), cols)
		if !ok || w.Type != "integer" && w.Type != "decimal" {
			return groupMetric{}, true, fmt.Errorf("当前数据无法按「%s」加权，请确认业务上应按什么加权", weight)
		}
		metric.WeightID, metric.Weight = w.ID, w.Alias
	}
	return metric, true, nil
}

// parseGroupText extracts optional rollup and HAVING clauses from a group or
// grand-total rule. The remaining metric phrase must still compile in full.
func parseGroupText(text string) (parts []string, rollup, total, cross bool, having string) {
	text = ruleSpelling(text)
	if m := crossPrefix.FindStringIndex(text); m != nil {
		cross = true
		text = text[m[1]:]
	}
	if i := strings.LastIndexAny(text, ",，;；"); i >= 0 {
		_, w := utf8.DecodeRuneInString(text[i:])
		suffix := strings.TrimSpace(text[i+w:])
		if havingClause.MatchString(suffix) {
			having = suffix
			text = text[:i]
		}
	}
	if m := rollupSuffix.FindStringSubmatchIndex(text); m != nil {
		rollup = true
		total = m[2] >= 0
		text = text[:m[0]]
	}
	if parts = groupInstruction.FindStringSubmatch(text); parts == nil {
		if m := wholeTable.FindStringSubmatch(text); m != nil {
			parts = []string{text, "", m[1]}
		} else if m := businessGroup.FindStringSubmatch(text); m != nil && simpleMetricList(m[2]) {
			parts = m
		} else if m := eachGroup.FindStringSubmatch(text); m != nil && !groupAllMetrics.MatchString(text) && simpleMetricList(m[2]) {
			parts = m
		} else if m := businessTotal.FindStringSubmatch(text); m != nil && simpleMetricList(m[1]) {
			parts = []string{text, "", m[1]}
		}
	}
	return
}

// simpleMetricList reserves shorthand statistics for complete metric operands.
// COUNT(*) remains a record count even though its spelling contains a star.
func simpleMetricList(text string) bool {
	return !metricClause.MatchString(strings.ReplaceAll(strings.ToUpper(text), "COUNT(*)", ""))
}

// canonicalGroupValue makes decimal spellings and equivalent timestamp offsets
// share a bucket while retaining the distinction between missing and empty values.
func canonicalGroupValue(kind string, value any) any {
	if value == nil {
		return nil
	}
	switch kind {
	case "decimal":
		if n, ok := sortDecimal(value); ok {
			return decimalResult(n)
		}
	case "timestamp":
		if t, err := time.Parse(time.RFC3339Nano, fmt.Sprint(value)); err == nil {
			return t.UTC().Format(time.RFC3339Nano)
		}
	}
	return value
}

// naturalSet selects the full dimension tuple and metrics of a simple grouping.
func (g *groupPlan) naturalSet() groupingSet {
	set := groupingSet{Keys: []string{}, Metrics: []int{}}
	for _, key := range g.Keys {
		set.Keys = append(set.Keys, key.ID)
	}
	for i := range g.Metrics {
		set.Metrics = append(set.Metrics, i)
	}
	return set
}

// groupingSets retains the original single-set wire format for existing releases.
func (g *groupPlan) groupingSets() []groupingSet {
	if len(g.Sets) > 0 {
		return g.Sets
	}
	return []groupingSet{g.naturalSet()}
}

// addRollup emits detail, successive prefixes and optionally the grand total.
func (g *groupPlan) addRollup(total bool) {
	set := g.naturalSet()
	minimum := 1
	if total {
		minimum = 0
	}
	for n := len(set.Keys); n >= minimum; n-- {
		g.Sets = append(g.Sets, groupingSet{Keys: slices.Clone(set.Keys[:n]), Metrics: slices.Clone(set.Metrics)})
	}
}

// mergeGroup combines explicitly requested levels and maps their metric indexes
// into one output schema. Unsupplied metrics remain null at that level.
func (g *groupPlan) mergeGroup(other *groupPlan) {
	for id, term := range other.BusinessLabels {
		g.addBusinessLabel(id, term)
	}
	sets := g.groupingSets()
	for _, key := range other.Keys {
		if !slices.Contains(g.Keys, key) {
			g.Keys = append(g.Keys, key)
		}
	}
	for _, m := range other.Metrics {
		if !slices.Contains(g.Metrics, m) {
			g.Metrics = append(g.Metrics, m)
		}
	}
	for _, set := range other.groupingSets() {
		i := slices.IndexFunc(sets, func(s groupingSet) bool { return slices.Equal(s.Keys, set.Keys) })
		if i < 0 {
			i = len(sets)
			sets = append(sets, groupingSet{Keys: set.Keys, Metrics: []int{}})
		}
		for _, index := range set.Metrics {
			target := slices.Index(g.Metrics, other.Metrics[index])
			if !slices.Contains(sets[i].Metrics, target) {
				sets[i].Metrics = append(sets[i].Metrics, target)
			}
		}
	}
	if len(sets) > 1 {
		g.Sets = sets
	}
}

// bindHaving resolves each threshold against the actual grouped schema,
// including a unique unnamed statistic such as "合计超过10万".
func (p *datasetExecutionPlan) bindHaving(text string, cols []engine.Column) error {
	m := havingClause.FindStringSubmatch(text)
	if m == nil || p.Group == nil {
		return fmt.Errorf("组筛选需要分组和明确的数值阈值")
	}
	field := strings.TrimSpace(m[1])
	col, ok := p.Group.aggregateColumn(field, cols)
	if !ok {
		var matches []engine.Column
		for op, label := range groupOpLabels {
			if label == field {
				for i, metric := range p.Group.Metrics {
					if metric.Op == op {
						matches = append(matches, cols[len(p.Group.Keys)+1+i])
					}
				}
			}
		}
		if len(matches) == 1 {
			col, ok = matches[0], true
		}
	}
	if !ok || col.Type != "integer" && col.Type != "decimal" {
		return fmt.Errorf("分组筛选的指标「%s」须唯一对应数值输出", field)
	}
	n, _ := sortDecimal(m[3])
	if m[4] == "万" {
		n.Mul(n, big.NewRat(10000, 1))
	}
	if m[4] == "亿" {
		n.Mul(n, big.NewRat(100000000, 1))
	}
	p.Group.Having = append(p.Group.Having, groupPredicate{Field: col.Field, Operator: map[string]string{"超过": "gt", "大于": "gt", ">": "gt", "低于": "lt", "小于": "lt", "<": "lt", "大于等于": "gte", ">=": "gte", "小于等于": "lte", "<=": "lte", "不等于": "neq", "!=": "neq", "等于": "eq", "=": "eq"}[m[2]], Value: decimalResult(n)})
	return nil
}

// matches applies HAVING after all pages and statistics are complete.
func (p groupPredicate) matches(row body) bool {
	n, ok := sortDecimal(row[p.Field])
	if !ok {
		return false
	}
	bound, _ := sortDecimal(p.Value)
	cmp := n.Cmp(bound)
	switch p.Operator {
	case "gt":
		return cmp > 0
	case "gte":
		return cmp >= 0
	case "lt":
		return cmp < 0
	case "lte":
		return cmp <= 0
	case "neq":
		return cmp != 0
	default:
		return cmp == 0
	}
}

// groupColumns includes expressions calculated on the completed aggregate rows.
func (p *datasetExecutionPlan) groupColumns(inputs []engine.Column) []engine.Column {
	cols := p.Group.columns(inputs)
	for _, c := range p.GroupCalculations {
		cols = append(cols, c.column())
	}
	return cols
}

// stableValue encodes a scalar for exact distinct counting, including its type.
func stableValue(kind string, v any) string {
	data, _ := json.Marshal(canonicalGroupValue(kind, v))
	return string(data)
}
