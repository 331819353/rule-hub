package platform

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

type budgetClause uint8

const (
	budgetContext budgetClause = iota
	budgetGapFormula
	budgetRateFormula
	budgetOverview
	budgetPeriodsAndChannels
	budgetLargestGaps
	budgetMonthlyTrend
	budgetAllViews
)

var budgetPunctuation = strings.NewReplacer("。", "，", ".", "，", "；", "，", ";", "，", ",", "，", "、", "，")

// A clause consumes the entire phrase up to a delimiter. Lists of dimensions
// and views consume their delimiters internally and retain their meaning.
func budgetClausePattern(s string) *regexp.Regexp {
	return regexp.MustCompile("^(?:" + s + ")(?:，|$)")
}

type budgetClauseSpec struct {
	pattern *regexp.Regexp
	kind    budgetClause
}

var budgetClauses = []budgetClauseSpec{
	{budgetClausePattern("比较净收入(?:与|和)预算收入"), budgetContext},
	{budgetClausePattern("(?:月度(?:，|与|和|及)日度(?:，|与|和|及)品类明细|月度(?:，|与|和|及)日度)分别计算(?:预算预实差)?"), budgetContext},
	{budgetClausePattern("(?:按)?分期(?:和|与|及)渠道汇总"), budgetContext},
	{budgetClausePattern("净收入减(?:去)?预算收入(?:为|得到|等于)(?:预算)?差额|(?:预算)?差额(?:等于|为|=)净收入减(?:去)?预算收入"), budgetGapFormula},
	{budgetClausePattern("达成率(?:使用|等于|为|=)汇总净收入(?:除以|/)汇总预算收入"), budgetRateFormula},
	{budgetClausePattern("预算为(?:零|0)时达成率(?:为空|为null|不适用)"), budgetContext},
	{budgetClausePattern("(?:先)?展示(?:汇总|总览)"), budgetOverview},
	{budgetClausePattern("(?:再)?展示各期(?:与|和|及)各渠道"), budgetPeriodsAndChannels},
	{budgetClausePattern("突出(?:各期)?缺口最大的渠道"), budgetLargestGaps},
	{budgetClausePattern("月度(?:额外)?展示渠道达成率(?:走势|趋势)"), budgetMonthlyTrend},
	{budgetClausePattern("展示(?:总览|汇总)(?:，|及|和|与)期间(?:，|及|和|与)渠道(?:，|及|和|与)各期缺口最大的渠道"), budgetAllViews},
}

func unsupportedRule(field, message string) *problem {
	p := badConfig(field, message)
	p.Details = body{"responsibility": "platform"}
	return p
}

func causalInstruction(text string) bool {
	return strings.Contains(text, "原因") || strings.Contains(text, "归因") || strings.Contains(text, "成因")
}

// Attribute missing business input only for an unqualified request to
// explain a cause. Extra qualifiers may already be an evidence policy the
// compiler cannot interpret.
var bareAttributionRequest = regexp.MustCompile(`^(?:请|并|再|同时|进一步)*(?:(?:分析|说明|查找|找出|解释|查明)(?:(?:预算|指标)?(?:未达成|未达标|缺口|差额|差距|差异))?的?(?:主要)?(?:原因|成因)|(?:对)?(?:未达成|未达标)?(?:进行)?归因(?:分析)?)$`)
var attributionContext = regexp.MustCompile(`^(?:重点)?(?:突出|关注|展示)(?:预算)?(?:达成情况|达成率|差额|缺口)$`)

func unqualifiedAttribution(text string) bool {
	found := false
	for _, clause := range strings.Split(text, "，") {
		if bareAttributionRequest.MatchString(clause) {
			found = true
			continue
		}
		if clause == "" || attributionContext.MatchString(clause) || slices.ContainsFunc(budgetClauses, func(c budgetClauseSpec) bool { return c.pattern.FindString(clause) == clause }) {
			continue
		}
		return false
	}
	return found
}

// resolveBudgetInstruction handles new rules by meaning, independent of a
// rule's name, release history, or whether the source shares a known alias.
func resolveBudgetInstruction(text string, profile *budgetProfile) (views []string, matched bool, err *problem) {
	text = strings.Trim(budgetPunctuation.Replace(strings.Join(strings.Fields(text), "")), "，")
	if causalInstruction(text) {
		if unqualifiedAttribution(text) {
			return nil, true, badConfig("", "要求解释原因，但缺少可核验的归因条件。哪些业务数据和判定条件可以作为该原因的依据？")
		}
		return nil, true, unsupportedRule("", "包含归因要求，当前执行器尚不能验证这项归因表述")
	}
	if !strings.Contains(text, "预算") && !strings.Contains(text, "达成率") {
		return nil, false, nil
	}

	found := map[budgetClause]bool{}
	for text != "" {
		// One valid list can start with another valid clause ("展示总览").
		// Consume the longest whole match so the same word inside a list never
		// becomes an independent instruction.
		longest := 0
		var kind budgetClause
		for _, clause := range budgetClauses {
			if match := clause.pattern.FindStringIndex(text); match != nil && match[1] > longest {
				longest, kind = match[1], clause.kind
			}
		}
		if longest == 0 {
			clause, _, _ := strings.Cut(text, "，")
			if strings.Contains(clause, "达成率") && (strings.Contains(clause, "预算为零") || strings.Contains(clause, "预算为0")) {
				return nil, true, unsupportedRule("", fmt.Sprintf("子句“%s”超出当前预算模板支持的口径，预算为零时达成率为空", clause))
			}
			if strings.Contains(clause, "净收入") && strings.Contains(clause, "预算收入") {
				return nil, true, unsupportedRule("", fmt.Sprintf("平台尚不能验证子句“%s”。当前模板的差额按净收入减预算收入，达成率按汇总净收入除以汇总预算收入计算", clause))
			}
			return nil, true, unsupportedRule("", fmt.Sprintf("当前预算执行器尚不能验证子句“%s”", clause))
		}
		found[kind] = true
		text = strings.TrimLeft(text[longest:], "，")
	}
	if !found[budgetGapFormula] || !found[budgetRateFormula] {
		return nil, true, unsupportedRule("", "当前模板要求同时指定差额与达成率的公式。差额为净收入减预算收入，达成率为汇总净收入除以汇总预算收入")
	}
	if profile == nil {
		return nil, true, unsupportedRule("", "当前执行器无法对该数据集执行预算复算，需要受支持的 Oracle 来源及期间、渠道、净收入和预算收入字段")
	}
	if found[budgetAllViews] || found[budgetOverview] {
		views = append(views, "overview")
	}
	if found[budgetAllViews] || found[budgetPeriodsAndChannels] {
		views = append(views, "periods", "channels")
	}
	if profile.columns.Monthly && found[budgetMonthlyTrend] {
		views = append(views, "trend")
	}
	if found[budgetAllViews] || found[budgetLargestGaps] {
		views = append(views, "largestGaps")
	}
	return views, true, nil
}

func mergeBudgetViews(left, right []string) []string {
	var result []string
	for _, view := range []string{"overview", "periods", "channels", "trend", "largestGaps"} {
		if slices.Contains(left, view) || slices.Contains(right, view) {
			result = append(result, view)
		}
	}
	return result
}
