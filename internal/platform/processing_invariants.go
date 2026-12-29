package platform

import (
	"encoding/json"
	"fmt"
	"maps"
	"math/big"
	"regexp"
	"slices"
	"strings"

	"rulehub/internal/engine"
)

// Processing invariants: checks that hold for any rule, run on every
// processed dataset by verifyProcessing. They catch the processing mistakes
// that deterministic operators cannot rule out by construction, because they
// depend on what the agent chose to combine:
//
//	HIERARCHY_DOUBLE_COUNT  an aggregate summed a node of a hierarchy table
//	                        together with its own descendants
//	TOTAL_ROW_MIXED         an aggregate summed a 合计/小计 row with detail rows
//	RATE_SUMMED             a rate or share column was summed
//	UNIT_MIXED              a derive added or subtracted amounts in different
//	                        units (元, 万元, 亿元) or an amount and a percentage
//	RATE_AVERAGED (warning) a rate was averaged without weights
//	LIMIT_WITHOUT_SORT (warning) top-N taken without sorting first
//	GROWTH_IMPLAUSIBLE (warning) a growth rate beyond ±1000%, usually a base
//	                        period in another unit or the wrong column
//
// Joins need no check here: processJoin already refuses keys that match
// several rows, so a join cannot multiply rows.

// Invariant issue codes.
const (
	invariantHierarchy  = "HIERARCHY_DOUBLE_COUNT"
	invariantTotalRow   = "TOTAL_ROW_MIXED"
	invariantRateSummed = "RATE_SUMMED"
	invariantUnitMixed  = "UNIT_MIXED"
	invariantRateAvg    = "RATE_AVERAGED"
	invariantLimitSort  = "LIMIT_WITHOUT_SORT"
	invariantShareFull  = "SHARE_ALWAYS_FULL"
	invariantGrowth     = "GROWTH_IMPLAUSIBLE"
	invariantSelfDiff   = "SELF_DIFFERENCE"
	invariantAllEqual   = "DIFFERENCE_ALL_ZERO"
	invariantRoundZero  = "ROUNDED_TO_ZERO"
	invariantWrongField = "FILTER_FIELD_MISMATCH"
)

// parentFieldPattern recognizes the parent column of a hierarchy table by its
// field or label (PARENT_ENTITY, 父产业, 上级部门…).
var parentFieldPattern = regexp.MustCompile(`(?i)parent|父|上级`)

// totalRowPattern recognizes a summary row by one of its text cells.
var totalRowPattern = regexp.MustCompile(`(?i)^(.*(合计|总计|小计)|汇总|全部|total|subtotal|grand total|all)$`)

// ratePattern recognizes a rate, ratio or share column by its field or label.
var ratePattern = regexp.MustCompile(`(?i)率|占比|比例|比重|同比|环比|增速|百分比|percent|ratio|rate|pct|[(（]%[)）]|%$`)

// unitPattern takes the unit out of a label such as 「当月实际(万元)」.
var unitPattern = regexp.MustCompile(`[(（](元|万元|亿元|万|亿|%)[)）]`)

// checkProcessingInvariants adds the invariant failures and warnings of one
// processed dataset; src is the authorized dataset its lineage refers to.
// upstream 是 p 所接续的上一份结果，没有时省略。
func checkProcessingInvariants(p *processedDataset, src conclusionDatasetInput, report *verificationReport, upstream ...*processedDataset) {
	if tie := p.LimitTie; tie != nil {
		report.warn("LIMIT_TIE", "", p.ID, "", fmt.Sprintf("「%s」按规则只保留前 %d 名，但另有 %d 行与第 %d 名的「%s」相同，未被列出。请在结论中说明存在并列及取舍方式；如需一并列出，请在规则中写明「并列时都保留」。",
			p.Name, tie.Count, tie.Dropped, tie.Count, tie.Field))
	}
	columns := append(slices.Clone(src.Columns), p.Columns...)
	sorted := false
	for _, step := range expandSteps(p.Steps) {
		switch step.Op {
		case "sort":
			sorted = true
		case "aggregate", "pivot":
			// An aggregate yields one row per group; a later limit on it
			// without a sort still depends on group order.
			sorted = false
			checkAggregateMetrics(p, step, columns, report)
		case "window":
			checkWindowMetrics(p, step, columns, report)
		case "limit":
			if !sorted && step.InputRows > step.OutputRows {
				report.warn(invariantLimitSort, step.RuleRef, p.ID, "", fmt.Sprintf("%s 第 %d 步取前 %d 行，但之前没有排序，结果取决于原始行序；取前 N 名请先 sort。", p.ID, step.Index, step.OutputRows))
			}
		case "derive":
			checkDeriveUnits(p, step, columns, report)
			checkGrowthRange(p, step, report)
			checkSelfDifference(p, step, columns, report)
			checkRoundedToZero(p, step, report)
		}
	}
	checkFilterFields(p, src, report)
	checkConstantShares(p, report)
	if aggregatesRows(p) {
		if !checkHierarchy(p, src, report, upstream...) {
			checkTotalRows(p, src, report, upstream...)
		}
	}
}

// aggregatesRows reports whether p summed or counted several rows into one.
func aggregatesRows(p *processedDataset) bool {
	for _, step := range expandSteps(p.Steps) {
		if step.Op != "aggregate" && step.Op != "pivot" {
			continue
		}
		metrics, _ := step.Detail["metrics"].([]body)
		for _, m := range metrics {
			switch m["op"] {
			case "sum", "avg", "count":
				return true
			}
		}
	}
	return false
}

// columnText is the field and label of a column, for name-based detection.
func columnText(columns []engine.Column, field string) string {
	for _, c := range columns {
		if c.Field == field {
			return c.Field + " " + c.Label
		}
	}
	return field
}

// checkAggregateMetrics flags sums and plain averages of rates.
func checkAggregateMetrics(p *processedDataset, step processedStepLog, columns []engine.Column, report *verificationReport) {
	metrics, _ := step.Detail["metrics"].([]body)
	for _, m := range metrics {
		field, _ := m["field"].(string)
		if field == "" || !ratePattern.MatchString(columnText(columns, field)) {
			continue
		}
		switch m["op"] {
		case "sum":
			report.fail(invariantRateSummed, step.RuleRef, p.ID, "", fmt.Sprintf("%s 第 %d 步对比率字段「%s」求和，比率相加没有意义；请分别汇总分子、分母后再相除（或直接取对象行上的比率）。", p.ID, step.Index, field))
		case "avg":
			report.warn(invariantRateAvg, step.RuleRef, p.ID, "", fmt.Sprintf("%s 第 %d 步对比率字段「%s」取简单平均，各行权重不同时结果不等于整体比率；规则要求整体比率时请先汇总分子、分母再相除。", p.ID, step.Index, field))
		}
	}
}

// checkWindowMetrics flags window functions that add rates up (a running or
// partition sum, or a share of a rate) and plain partition averages of rates.
func checkWindowMetrics(p *processedDataset, step processedStepLog, columns []engine.Column, report *verificationReport) {
	windows, _ := step.Detail["windows"].([]body)
	for _, w := range windows {
		field, _ := w["field"].(string)
		if field == "" || !ratePattern.MatchString(columnText(columns, field)) {
			continue
		}
		switch w["fn"] {
		case "cumsum", "partition_sum", "share":
			report.fail(invariantRateSummed, step.RuleRef, p.ID, "", fmt.Sprintf("%s 第 %d 步的窗口函数 %v 对比率字段「%s」求和或求占比，比率相加没有意义；请对分子、分母分别计算后再相除。", p.ID, step.Index, w["fn"], field))
		case "partition_avg":
			report.warn(invariantRateAvg, step.RuleRef, p.ID, "", fmt.Sprintf("%s 第 %d 步对比率字段「%s」取分区简单平均，各行权重不同时不等于整体比率；需要整体比率时用 aggregate 的 ratio_of_sums。", p.ID, step.Index, field))
		}
	}
}

// checkDeriveUnits flags an expression that only adds and subtracts fields
// whose labels carry different units. Products and quotients are left
// alone: they legitimately combine units (a share, a conversion).
func checkDeriveUnits(p *processedDataset, step processedStepLog, columns []engine.Column, report *verificationReport) {
	expr, _ := step.Detail["expr"].(string)
	if expr == "" || strings.ContainsAny(expr, "*/") || !strings.ContainsAny(expr, "+-") {
		return
	}
	fields := stringList(step.Detail["fields"])
	units := map[string]string{}
	for _, f := range fields {
		if m := unitPattern.FindStringSubmatch(columnText(columns, f)); m != nil {
			units[f] = normalizedUnit(m[1])
		}
	}
	var seen []string
	for _, f := range fields {
		if u, ok := units[f]; ok && !slices.Contains(seen, u) {
			seen = append(seen, u)
		}
	}
	if len(seen) > 1 {
		report.fail(invariantUnitMixed, step.RuleRef, p.ID, "", fmt.Sprintf("%s 第 %d 步表达式「%s」对不同单位的字段做加减（%s），请先换算到同一单位。", p.ID, step.Index, expr, strings.Join(seen, "、")))
	}
}

// growthColumn 匹配同比、环比等增幅列。
var growthColumn = regexp.MustCompile(`同比|环比|增幅|增速|增长率|变动率`)

// growthLimit 是增幅的合理上限（百分数）。超过时多为同期取错列，或两期单位不同而登记单位相同，平台无法从元数据发现。
const growthLimit = 1000

// ratioExpr 匹配算出比率的表达式。只有加减的「同比增量」是金额，不能按百分数判断大小。
var ratioExpr = regexp.MustCompile(`/|\b(pct|growth)\s*\(`)

// checkGrowthRange 提示幅度异常的增幅，请智能体核对同期取数与单位。基数很小时确实可能出现，因此只提示不阻止。
func checkGrowthRange(p *processedDataset, step processedStepLog, report *verificationReport) {
	field, _ := step.Detail["field"].(string)
	expr, _ := step.Detail["expr"].(string)
	if !ratioExpr.MatchString(expr) || !growthColumn.MatchString(field) {
		return
	}
	for i, row := range p.Rows {
		v, ok := parseMCPRat(row[field])
		if !ok || new(big.Rat).Abs(v).Cmp(big.NewRat(growthLimit, 1)) < 0 {
			continue
		}
		report.warn(invariantGrowth, step.RuleRef, p.ID, "", fmt.Sprintf("%s 第 %d 行「%s」为 %s，超过 ±%d%%。请核对同期取的是否为同一指标、同一期间，以及两期的金额单位是否一致；确认无误时在结论中说明基数很小。",
			p.ID, i+1, field, v.FloatString(1), growthLimit))
		return
	}
}

// normalizedUnit maps 万/亿 to 万元/亿元.
func normalizedUnit(u string) string {
	switch u {
	case "万":
		return "万元"
	case "亿":
		return "亿元"
	}
	return u
}

// stringList reads a []string or []any of strings from a step detail.
func stringList(v any) []string {
	switch x := v.(type) {
	case []string:
		return x
	case []any:
		out := make([]string, 0, len(x))
		for _, item := range x {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// hierarchyColumns finds the (node, parent) columns of a hierarchy table: a
// parent-named column whose values also occur in another column of the same
// rows (the one with most such values). ok is false when the table has none.
func hierarchyColumns(src conclusionDatasetInput) (node, parent string, ok bool) {
	for _, pc := range src.Columns {
		if !parentFieldPattern.MatchString(pc.Field + " " + pc.Label) {
			continue
		}
		parents := map[string]bool{}
		for _, r := range src.Rows {
			if v := cellText(r[pc.Field]); v != "" {
				parents[v] = true
			}
		}
		best, bestHits := "", 0
		for _, c := range src.Columns {
			if c.Field == pc.Field {
				continue
			}
			hits := 0
			for _, r := range src.Rows {
				if parents[cellText(r[c.Field])] {
					hits++
				}
			}
			if hits > bestHits {
				best, bestHits = c.Field, hits
			}
		}
		if bestHits > 0 {
			return best, pc.Field, true
		}
	}
	return "", "", false
}

// cellText is a cell as trimmed text ("" for nil).
func cellText(v any) string {
	if v == nil {
		return ""
	}
	return strings.TrimSpace(fmt.Sprint(v))
}

// summedMetric 是一项汇总指标，以及判断某个源行是否真正计入它的函数。
type summedMetric struct {
	name   string
	counts func(row int) bool
	// group 返回源行所在的分组。不同分组的行分别得出各自的结果，不会相加。
	group func(row int) string
}

// summedMetrics 列出 p 的求和、平均与计数指标。规则常要求把上级与下级分成不同的项（「其中海外小V贡献、并购区贡献」），
// 做法是先写「if(是并购区, 金额, 0)」再各自求和；一次汇总虽然读到了上级和下级，每一项却只计入其中一方，并不重复。
// 因此按步骤在源行上重算被汇总的字段：求和时为 0 或为空、平均与计数时为空的行，不算计入。
// 汇总之前已被筛去、汇总之后才关联进来的行同样不算计入：血缘包含它们，但它们没有参与求和。
// 接在另一份逐行结果之后时，直接取那份结果中各源行的实际数值（见 upstreamRows）。
// 重算不了的（字段来自关联、窗口或已汇总的上一份结果）视为计入，仍按原有方式提示，不放过真正的重复。
func summedMetrics(p *processedDataset, src conclusionDatasetInput, upstream ...*processedDataset) []summedMetric {
	rows := make([]body, len(src.Rows))
	for i, r := range src.Rows {
		rows[i] = maps.Clone(r)
	}
	known := map[string]bool{}
	if p.Input == "" || p.Input == p.Source {
		for _, c := range src.Columns {
			known[c.Field] = true
		}
	}
	var out []summedMetric
	aggregated := false
	columns := append(slices.Clone(src.Columns), p.Columns...)
	carried := map[string]bool{}
	if values, from := upstreamRows(p, len(rows), upstream); from != nil {
		rows = values
		for _, c := range from.Columns {
			known[c.Field], carried[c.Field] = true, true
		}
		columns = append(slices.Clone(from.Columns), columns...)
	}
	kept := make([]bool, len(rows))
	for i := range kept {
		kept[i] = true
	}
	for _, step := range expandSteps(p.Steps) {
		switch step.Op {
		case "filter":
			if !aggregated {
				filterOnRows(step, columns, rows, known, kept)
			}
		case "derive":
			field, _ := step.Detail["field"].(string)
			known[field] = !aggregated && deriveOnRows(step, columns, rows, known)
			columns = withDerived(columns, step)
		case "aggregate", "pivot":
			metrics, _ := step.Detail["metrics"].([]body)
			groups := groupsOnRows(step, rows, known)
			for _, m := range metrics {
				op, _ := m["op"].(string)
				if op != "sum" && op != "avg" && op != "count" {
					continue
				}
				field, _ := m["field"].(string)
				alias, _ := m["alias"].(string)
				metric := summedMetric{name: alias, counts: func(int) bool { return true }, group: groups}
				if field != "" && known[field] && !aggregated {
					// 后面的步骤可能改写同名字段，先记下此时的取值。
					used := make([]bool, len(rows))
					for i, row := range rows {
						used[i] = kept[i] && !isMCPNull(row[field])
						if v, ok := parseMCPRat(row[field]); op == "sum" && ok && v.Sign() == 0 {
							used[i] = false
						}
					}
					metric.counts = func(row int) bool { return used[row-1] }
				}
				out = append(out, metric)
			}
			// 汇总之后的字段不再与源行一一对应，只有分组字段仍是各源行原来的取值。
			aggregated = true
			grouped, _ := step.Detail["groupBy"].([]string)
			maps.DeleteFunc(known, func(field string, _ bool) bool { return !slices.Contains(grouped, field) })
		case "sort", "select", "limit":
		default:
			// 关联与窗口带入的字段无法在源行上重算，同名时以它们为准。
			for _, c := range p.Columns {
				if !slices.ContainsFunc(src.Columns, func(s engine.Column) bool { return s.Field == c.Field }) && !derivedIn(p, c.Field) && !carried[c.Field] {
					known[c.Field] = false
				}
			}
		}
	}
	return out
}

// groupsOnRows 返回源行在这次汇总中所在的分组，行转列的每个取值也各自成组。
// 无法在源行上重算的分组字段不参与区分，相当于把更多行视为同一组，不会放过真正的重复。
func groupsOnRows(step processedStepLog, rows []body, known map[string]bool) func(row int) string {
	fields, _ := step.Detail["groupBy"].([]string)
	fields = slices.Clone(fields)
	if split, _ := step.Detail["pivot"].(string); split != "" {
		fields = append(fields, split)
	}
	keys := make([]string, len(rows))
	for i, row := range rows {
		for _, f := range fields {
			if known[f] {
				keys[i] += cellText(row[f]) + "\x00"
			}
		}
	}
	return func(row int) string { return keys[row-1] }
}

// filterOnRows 在源行上重算一个筛选步骤，把被筛去的行在 kept 中记为 false，返回是否能够重算。
// 条件引用了无法重算的字段时不改动 kept，相当于仍然保留。
func filterOnRows(step processedStepLog, columns []engine.Column, rows []body, known map[string]bool, kept []bool) bool {
	described, _ := step.Detail["conditions"].([]body)
	match, _ := step.Detail["match"].(string)
	filters := make([]mcpDatasetFilter, len(described))
	for i, d := range described {
		filters[i].Field, _ = d["field"].(string)
		filters[i].Op, _ = d["op"].(string)
		filters[i].Expr, _ = d["expr"].(string)
		filters[i].Value = d["value"]
	}
	conds, err := compileFilterConditions(columns, nil, filters)
	if err != nil || len(conds) == 0 {
		return false
	}
	for _, c := range conds {
		usable := c.ref == "" || known[c.ref]
		if c.expr == nil {
			usable = usable && known[c.field]
		} else {
			walkExpr(c.expr, func(n mcpExprNode) {
				switch x := n.(type) {
				case mcpExprField:
					usable = usable && known[x.field]
				case mcpExprTextCompare:
					usable = usable && known[x.field]
				}
			})
		}
		if !usable {
			return false
		}
	}
	for i, row := range rows {
		kept[i] = kept[i] && matchConditions(row, conds, match == "any")
	}
	return true
}

// ownRows 返回 p 直接从数据集读取、经自身筛选后留下的源行，不含之后关联进来的行。
// 从其他结果接续，或筛选条件无法在源行上重算时返回 false。
func ownRows(p *processedDataset, src conclusionDatasetInput) (map[int]bool, bool) {
	if p.Input != "" && p.Input != p.Source {
		return nil, false
	}
	columns, known := append(slices.Clone(src.Columns), p.Columns...), map[string]bool{}
	for _, c := range src.Columns {
		known[c.Field] = true
	}
	rows, kept := make([]body, len(src.Rows)), make([]bool, len(src.Rows))
	for i, r := range src.Rows {
		rows[i], kept[i] = maps.Clone(r), true
	}
	for _, step := range expandSteps(p.Steps) {
		switch step.Op {
		case "derive":
			field, _ := step.Detail["field"].(string)
			known[field] = deriveOnRows(step, columns, rows, known)
			columns = withDerived(columns, step)
		case "filter":
			if !filterOnRows(step, columns, rows, known, kept) {
				return nil, false
			}
		case "sort", "select":
		case "window":
			// 窗口不增减行，但新列无法重算。
			windows, _ := step.Detail["windows"].([]body)
			for _, w := range windows {
				alias, _ := w["alias"].(string)
				known[alias] = false
			}
		case "aggregate", "join":
			// 汇总之后不再读取新的源行；关联只从另一份结果带入字段。
			out := map[int]bool{}
			for i, ok := range kept {
				if ok {
					out[i+1] = true
				}
			}
			return out, true
		default:
			return nil, false
		}
	}
	return nil, false
}

// upstreamRows 返回上一份结果中各源行的实际数值，下标与源行对应，没有进入上一份结果的源行为空行。
// 只适用于逐行加工的结果：每行恰好来自一个源行且互不重复；已经汇总或关联展开过、或不是 p 的输入时返回空。
func upstreamRows(p *processedDataset, size int, upstream []*processedDataset) ([]body, *processedDataset) {
	at := slices.IndexFunc(upstream, func(u *processedDataset) bool { return u != nil && u.ID == p.Input && u.Source == p.Source })
	if at < 0 || len(upstream[at].Rows) == 0 || len(upstream[at].Lineage) != len(upstream[at].Rows) {
		return nil, nil
	}
	from := upstream[at]
	rows, seen := make([]body, size), make([]bool, size)
	for i := range rows {
		rows[i] = body{}
	}
	for i, source := range from.Lineage {
		if len(source) != 1 || source[0] < 1 || source[0] > size || seen[source[0]-1] {
			return nil, nil
		}
		seen[source[0]-1], rows[source[0]-1] = true, maps.Clone(from.Rows[i])
	}
	return rows, from
}

// withDerived 登记派生步骤新增的字段，使之后引用它的条件与算式能够识别，即使最终结果没有保留这一列。
func withDerived(columns []engine.Column, step processedStepLog) []engine.Column {
	field, _ := step.Detail["field"].(string)
	if field == "" || slices.ContainsFunc(columns, func(c engine.Column) bool { return c.Field == field }) {
		return columns
	}
	kind := "string"
	if text, _ := step.Detail["expr"].(string); text != "" {
		kind = "decimal"
	}
	return append(slices.Clone(columns), engine.Column{Field: field, Type: kind})
}

// deriveOnRows 在源行上重算一个派生步骤并写回，返回是否能够重算。引用了未知字段、条件或取值无法判断时返回 false。
func deriveOnRows(step processedStepLog, columns []engine.Column, rows []body, known map[string]bool) bool {
	field, _ := step.Detail["field"].(string)
	usable := func(node mcpExprNode) bool {
		ok := node != nil
		if ok {
			walkExpr(node, func(n mcpExprNode) {
				switch x := n.(type) {
				case mcpExprField:
					ok = ok && known[x.field]
				case mcpExprTextCompare:
					ok = ok && known[x.field]
				}
			})
		}
		return ok
	}
	if text, _ := step.Detail["expr"].(string); text != "" {
		node := stepExpr(step, columns)
		if !usable(node) {
			return false
		}
		for _, row := range rows {
			row[field] = nil
			if v, ok := node.eval(row); ok && v.IsInt() {
				row[field] = json.Number(v.Num().String())
			} else if ok {
				row[field] = v
			}
		}
		return true
	}
	cases, _ := step.Detail["cases"].([]body)
	// valueOf 返回取值在某一行上的结果：固定值，或整段引用另一个已知字段。夹有文字或算式的取值不重算。
	valueOf := func(v any) (func(body) any, bool) {
		text := strings.TrimSpace(fmt.Sprint(v))
		if !strings.Contains(text, "{") {
			return func(body) any { return v }, true
		}
		parts, err := parseCaseValue(text, func(name string) (string, bool) { return resolveDatasetColumn(columns, nil, name) })
		if err != nil || len(parts) != 1 || parts[0].field == "" || !known[parts[0].field] {
			return nil, false
		}
		return func(row body) any { return row[parts[0].field] }, true
	}
	otherwise, ok := valueOf(step.Detail["default"])
	if len(cases) == 0 || !ok {
		return false
	}
	var whens [][]compiledCondition
	var picks []func(body) any
	for _, c := range cases {
		described, _ := c["when"].([]body)
		pick, ok := valueOf(c["value"])
		if len(described) == 0 || !ok {
			return false
		}
		filters := make([]mcpDatasetFilter, len(described))
		for i, d := range described {
			filters[i].Field, _ = d["field"].(string)
			filters[i].Op, _ = d["op"].(string)
			filters[i].Expr, _ = d["expr"].(string)
			filters[i].Value = d["value"]
		}
		conds, err := compileFilterConditions(columns, nil, filters)
		if err != nil || slices.ContainsFunc(conds, func(c compiledCondition) bool {
			return c.expr != nil && !usable(c.expr) || c.expr == nil && !known[c.field] || c.ref != "" && !known[c.ref]
		}) {
			return false
		}
		whens, picks = append(whens, conds), append(picks, pick)
	}
	values := make([]any, len(rows))
	for i, row := range rows {
		pick := otherwise
		for at, conds := range whens {
			// 说明中没有记录多个条件是全部满足还是任一满足；两种理解结果不同时不猜测。
			all, some := matchConditions(row, conds, false), matchConditions(row, conds, true)
			if all != some {
				return false
			}
			if all {
				pick = picks[at]
				break
			}
		}
		values[i] = pick(row)
	}
	for i, row := range rows {
		row[field] = values[i]
	}
	return true
}

// checkHierarchy 找出把上级与它的下级计入同一项指标的结果，返回是否发现。上级与下级分别计入不同指标的不算重复。
func checkHierarchy(p *processedDataset, src conclusionDatasetInput, report *verificationReport, upstream ...*processedDataset) bool {
	node, parent, ok := hierarchyColumns(src)
	if !ok {
		return false
	}
	parentOf := map[string]string{}
	for _, r := range src.Rows {
		parentOf[cellText(r[node])] = cellText(r[parent])
	}
	metrics := summedMetrics(p, src, upstream...)
	for i, lineage := range p.Lineage {
		if len(lineage) < 2 {
			continue
		}
		for _, metric := range metrics {
			var rows []int
			// in 记录各分组中已计入的节点。
			in := map[[2]string]bool{}
			for _, n := range lineage {
				if n >= 1 && n <= len(src.Rows) && metric.counts(n) {
					rows = append(rows, n)
					in[[2]string{metric.group(n), cellText(src.Rows[n-1][node])}] = true
				}
			}
			for _, n := range rows {
				child := cellText(src.Rows[n-1][node])
				// 逐级向上查找，限制层数以防数据中有循环。
				for up, steps := parentOf[child], 0; up != "" && steps < 64; up, steps = parentOf[up], steps+1 {
					if in[[2]string{metric.group(n), up}] {
						report.fail(invariantHierarchy, firstRuleRef(p), p.ID, "", fmt.Sprintf(
							"%s 第 %d 行的「%s」把「%s」与它的下级「%s」一起汇总（%s 是 %s 的层级字段），同一笔数会被重复计数；请先筛选到同一层级（例如只保留目标层级的行，或只保留叶子节点）再汇总，整体数值直接取上级行。",
							p.ID, i+1, metric.name, up, child, parent, node))
						return true
					}
				}
			}
		}
	}
	return false
}

// checkTotalRows 找出把汇总行（合计、小计等）与明细行计入同一项指标的结果；分别计入不同指标的不算重复。
func checkTotalRows(p *processedDataset, src conclusionDatasetInput, report *verificationReport, upstream ...*processedDataset) {
	metrics := summedMetrics(p, src, upstream...)
	for i, lineage := range p.Lineage {
		for _, metric := range metrics {
			var rows []int
			for _, n := range lineage {
				if n >= 1 && n <= len(src.Rows) && metric.counts(n) {
					rows = append(rows, n)
				}
			}
			size := map[string]int{}
			for _, n := range rows {
				size[metric.group(n)]++
			}
			for _, n := range rows {
				// 单独成组的合计行只是取它自己的数值。
				if size[metric.group(n)] < 2 {
					continue
				}
				for _, c := range src.Columns {
					if v := cellText(src.Rows[n-1][c.Field]); v != "" && totalRowPattern.MatchString(v) {
						report.fail(invariantTotalRow, firstRuleRef(p), p.ID, "", fmt.Sprintf(
							"%s 第 %d 行的「%s」把汇总行「%s」（%s）与明细行一起汇总，会重复计数；请先排除合计/小计行，或直接取汇总行的数值。", p.ID, i+1, metric.name, v, c.Field))
						return
					}
				}
			}
		}
	}
}

// firstRuleRef is the rule the dataset's aggregate step implements, or the
// first rule any of its steps names.
func firstRuleRef(p *processedDataset) string {
	for _, s := range expandSteps(p.Steps) {
		if refs := ruleRefs(s.RuleRef); s.Op == "aggregate" && len(refs) > 0 {
			return refs[0]
		}
	}
	for _, s := range p.Steps {
		if refs := ruleRefs(s.RuleRef); len(refs) > 0 {
			return refs[0]
		}
	}
	return ""
}

// constantRatio 找出分子与分母为同一字段的比率。它在每个分组中都等于倍数本身，常见于把「各类占全部的比例」误写成
// 分组内的比率，结果每行都是 100%。
func constantRatio(steps []mcpProcessStep) string {
	for i, step := range steps {
		for _, m := range step.Metrics {
			field := strings.TrimSpace(m.Field)
			if strings.EqualFold(strings.TrimSpace(m.Op), "ratio_of_sums") && field != "" && field == strings.TrimSpace(m.Denominator) {
				return fmt.Sprintf("第 %d 步的比率「%s」分子与分母都是「%s」，每个分组都会得到相同的值。各组占全部的比例请先用 sum 汇总，再用 window 的 share（不写 partitionBy，scale 为 100）计算。", i+1, m.Alias, field)
			}
		}
	}
	return ""
}

// checkConstantShares 提示占比列每一行都是 100%：多个对象各占全部，通常是分母取错。分区内只有一个对象时也会如此，
// 因此只提示，不判为失败。
func checkConstantShares(p *processedDataset, report *verificationReport) {
	if len(p.Rows) < 2 {
		return
	}
	for _, c := range p.Columns {
		if !shareField.MatchString(c.Field) && !shareField.MatchString(c.Label) {
			continue
		}
		full := !slices.ContainsFunc(p.Rows, func(r body) bool {
			v, ok := parseMCPRat(r[c.Field])
			return !ok || v.RatString() != "100" && v.RatString() != "1"
		})
		if full {
			report.warn(invariantShareFull, "", p.ID, "", fmt.Sprintf("%s 的「%s」在 %d 行中都是 100%%。占比的分母应是全部对象（或所在分区）的合计，请确认没有用本行自身作分母。", p.ID, c.Field, len(p.Rows)))
		}
	}
}
