package platform

import (
	"fmt"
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
func checkProcessingInvariants(p *processedDataset, src conclusionDatasetInput, report *verificationReport) {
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
		if !checkHierarchy(p, src, report) {
			checkTotalRows(p, src, report)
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

// checkGrowthRange 提示幅度异常的增幅，请智能体核对同期取数与单位。基数很小时确实可能出现，因此只提示不阻止。
func checkGrowthRange(p *processedDataset, step processedStepLog, report *verificationReport) {
	field, _ := step.Detail["field"].(string)
	expr, _ := step.Detail["expr"].(string)
	if expr == "" || !growthColumn.MatchString(field) {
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

// checkHierarchy fails p when one of its rows was aggregated from a node and
// one of that node's descendants. It reports whether it failed.
func checkHierarchy(p *processedDataset, src conclusionDatasetInput, report *verificationReport) bool {
	node, parent, ok := hierarchyColumns(src)
	if !ok {
		return false
	}
	parentOf := map[string]string{}
	for _, r := range src.Rows {
		parentOf[cellText(r[node])] = cellText(r[parent])
	}
	for i, lineage := range p.Lineage {
		if len(lineage) < 2 {
			continue
		}
		in := map[string]bool{}
		for _, n := range lineage {
			if n >= 1 && n <= len(src.Rows) {
				in[cellText(src.Rows[n-1][node])] = true
			}
		}
		for _, n := range lineage {
			if n < 1 || n > len(src.Rows) {
				continue
			}
			child := cellText(src.Rows[n-1][node])
			// Walk up the parents (bounded, in case the data has a cycle).
			for up, steps := parentOf[child], 0; up != "" && steps < 64; up, steps = parentOf[up], steps+1 {
				if in[up] {
					report.fail(invariantHierarchy, firstRuleRef(p), p.ID, "", fmt.Sprintf(
						"%s 第 %d 行把「%s」与它的下级「%s」一起汇总（%s 是 %s 的层级字段），同一笔数会被重复计数；请先筛选到同一层级（例如只保留目标层级的行，或只保留叶子节点）再汇总。",
						p.ID, i+1, up, child, parent, node))
					return true
				}
			}
		}
	}
	return false
}

// checkTotalRows fails p when one of its rows was aggregated from a summary
// row (合计、小计…) together with other rows.
func checkTotalRows(p *processedDataset, src conclusionDatasetInput, report *verificationReport) {
	for i, lineage := range p.Lineage {
		if len(lineage) < 2 {
			continue
		}
		for _, n := range lineage {
			if n < 1 || n > len(src.Rows) {
				continue
			}
			for _, c := range src.Columns {
				if v := cellText(src.Rows[n-1][c.Field]); v != "" && totalRowPattern.MatchString(v) {
					report.fail(invariantTotalRow, firstRuleRef(p), p.ID, "", fmt.Sprintf(
						"%s 第 %d 行把汇总行「%s」（%s）与明细行一起汇总，会重复计数；请先排除合计/小计行，或直接取汇总行的数值。", p.ID, i+1, v, c.Field))
					return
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
