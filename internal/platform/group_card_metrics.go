package platform

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"rulehub/internal/engine"
)

var cardMetricOp = regexp.MustCompile(`平均值?|均值|合计|加总|求和|总计|最大值?|最小值?|中位数|去重计数|非空计数`)
var standaloneMetricOp = regexp.MustCompile(`^(?:分别|同时|计算|取|其|的|\s)*(?:平均值?|均值|合计|加总|求和|总计|最大值?|最小值?|中位数|去重计数|非空计数)(?:[（(].*[)）])?$`)
var metricNegation = regexp.MustCompile(`无需|无须|不(?:参与|需要|纳入|含|包括|计算|统计|求|取|做|作|提供|输出)|排除|仅作`)
var countOnly = regexp.MustCompile(`(?:只|仅)(?:统计|计算|输出|保留)?(?:各组|每组|分组|组内|的|\s)*(?:记录数|笔数|行数)`)
var englishTerm = regexp.MustCompile(`[a-z0-9_]+`)

// metricMentioned resolves a business name in an approved card only against
// the numeric fields already selected by its source draft and current grants.
func metricMentioned(clause string, column engine.Column) bool {
	words := englishTerm.FindAllString(clause, -1)
	for _, term := range []string{column.Field, column.FieldID, column.Label} {
		term = strings.ToLower(groupSpelling.Replace(term))
		if term == "" {
			continue
		}
		if englishTerm.FindString(term) == term {
			if slices.Contains(words, term) {
				return true
			}
		} else if strings.Contains(clause, term) {
			return true
		}
	}
	return (groupFieldName(column.Field) == "amount" || groupFieldName(column.Label) == "amount") && strings.Contains(clause, "金额")
}

// usePolishedMetrics reads the selected metrics when the original grouping
// merely asked for “all indicators”. Explicit draft formulas bypass this step.
// Scope and source IDs keep another dataset's or rule's metrics out of the plan.
func (group *groupPlan) usePolishedMetrics(opt *engine.RuleOptimization, ruleID, datasetID string, columns []engine.Column) error {
	if opt == nil {
		return nil
	}
	fields := filterColumns(columns, func(column engine.Column) bool {
		return slices.ContainsFunc(group.Metrics, func(m groupMetric) bool { return m.ID == column.FieldID })
	})
	metrics := []groupMetric{}
	onlyCount := false
	for _, card := range opt.LogicCards {
		if !slices.Contains(card.SourceRuleIDs, ruleID) || !card.AppliesToDataset(datasetID) {
			continue
		}
		text := strings.ToLower(ruleSpelling(card.Instruction))
		text = groupOperationSpelling.Replace(text)
		onlyCount = onlyCount || countOnly.MatchString(text)
		for _, sentence := range strings.FieldsFunc(text, func(r rune) bool { return strings.ContainsRune("。；;\n", r) }) {
			var err error
			metrics, err = appendCardMetrics(metrics, sentence, fields, columns)
			if err != nil {
				return err
			}
		}
	}
	if len(metrics) > 0 || onlyCount {
		group.Metrics = metrics
	}
	return nil
}

// appendCardMetrics binds operators to the fields in their clause. Consecutive
// fields may share an operator. A following bare “平均值” inherits the previous
// field, as in “金额指标的合计与平均值”.
func appendCardMetrics(metrics []groupMetric, sentence string, fields, columns []engine.Column) ([]groupMetric, error) {
	var selected []engine.Column
	pendingFields := false
	for _, clause := range metricTerms(sentence) {
		if negation := metricNegation.FindStringIndex(clause); negation != nil {
			clause = clause[:negation[0]]
		}
		// An explicit statistical function can reference a string for DISTINCT
		// or a second numeric column for a weight. Resolve both against visible
		// columns, avoiding a substring match of 加权平均 as an ordinary mean.
		phrase := strings.TrimSpace(clause)
		for _, prefix := range []string{"并", "另", "分别", "统计", "计算", "汇总"} {
			phrase = strings.TrimSpace(strings.TrimPrefix(phrase, prefix))
		}
		if metric, matched, err := extendedMetric(phrase, columns); matched && groupOps[phrase] == "" {
			if err != nil {
				return nil, err
			}
			if !slices.Contains(metrics, metric) {
				metrics = append(metrics, metric)
			}
			selected = filterColumns(columns, func(c engine.Column) bool { return c.FieldID == metric.ID })
			pendingFields = false
			continue
		}
		if strings.Contains(phrase, "加权平均") || strings.Contains(phrase, "weighted_avg(") {
			return nil, fmt.Errorf("润色中的加权平均须明确指标和权重字段，例如 WEIGHTED_AVG(单价,数量)")
		}
		named := filterColumns(fields, func(col engine.Column) bool { return metricMentioned(clause, col) })
		if strings.Contains(clause, "所有数值") || strings.Contains(clause, "各数值") || strings.Contains(clause, "全部数值") {
			named = fields
		}
		if len(named) > 0 {
			if !pendingFields {
				selected = nil
			}
			selected = append(selected, named...)
		} else if !standaloneMetricOp.MatchString(strings.TrimSpace(clause)) {
			selected = nil
		}
		ops := cardMetricOp.FindAllString(clause, -1)
		pendingFields = len(named) > 0 && len(ops) == 0
		for _, op := range ops {
			for _, col := range selected {
				metric := groupMetric{planField: planField{col.FieldID, col.Field, col.Type}, Op: groupOps[op]}
				if !slices.Contains(metrics, metric) {
					metrics = append(metrics, metric)
				}
			}
		}
	}
	return metrics, nil
}
