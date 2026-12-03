package platform

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"rulehub/internal/engine"
)

const groupPlanContract = "group-aggregates-v1"

// groupPlan stores the bound fields. Preview, publication and documentation
// derive identical output columns from this persisted description.
type groupPlan struct {
	Keys           []planField       `json:"keys"`
	Metrics        []groupMetric     `json:"metrics"`
	Sets           []groupingSet     `json:"sets,omitempty"`
	Having         []groupPredicate  `json:"having,omitempty"`
	Across         string            `json:"acrossRuleId,omitempty"`
	BusinessLabels map[string]string `json:"businessLabels,omitempty"`
}

type groupMetric struct {
	planField
	Op       string `json:"op"`
	WeightID string `json:"weightFieldId,omitempty"`
	Weight   string `json:"weight,omitempty"`
}

var groupSpelling = strings.NewReplacer("組", "组", "統", "统", "計", "计", "個", "个", "種", "种", "類", "类", "標", "标",
	"況", "况", "實", "实", "際", "际", "額", "额", "數", "数", "總", "总", "匯", "汇", "錄", "录", "筆", "笔", "欄", "栏",
	"據", "据", "與", "与", "區", "区", "狀", "状", "態", "态", "進", "进", "並", "并", "紀", "记", "僅", "仅", "參", "参", "無", "无")
var groupInstruction = regexp.MustCompile(`^(?:按(?:照)?|依(?:照)?|根据|以)\s*(.+?)\s*(?:进行)?分组\s*[，,；;]?\s*(.*)$`)
var groupAllMetrics = regexp.MustCompile(`^(?:统计|汇总|计算|聚合)?(?:每个|各个|各|每)?(?:分组|组)?的?(?:(?:所有|全部|各项|各个)?(?:数值)?指标(?:的)?(?:实际)?(?:情况)?|实际情况)?$`)
var groupListSeparator = regexp.MustCompile(`\s*(?:[、，,]|以及|和|与|及)\s*`)
var groupMetricExpr = regexp.MustCompile(`^(.+?)(?:的)?(合计|总计|加总|平均值?|均值|最大值?|最小值?)$`)
var groupOperationSpelling = strings.NewReplacer("总和", "合计", "求和", "合计", "平均数", "平均值")
var groupOps = map[string]string{"合计": "sum", "总和": "sum", "总计": "sum", "加总": "sum", "求和": "sum", "平均值": "avg", "平均": "avg", "均值": "avg", "最大值": "max", "最大": "max", "最小值": "min", "最小": "min", "中位数": "median", "非空计数": "count", "去重计数": "distinct"}
var groupOpLabels = map[string]string{"sum": "合计", "avg": "平均值", "min": "最小值", "max": "最大值", "count": "非空计数", "distinct": "去重计数", "median": "中位数", "weighted_avg": "加权平均"}

// isTablePlan identifies typed platform plans that run directly on projected
// columns. Budget plans instead run their independently verified script.
func (plan *datasetExecutionPlan) isTablePlan() bool {
	return plan != nil && (plan.Contract == rowPlanContract || plan.Contract == groupPlanContract)
}

// usesField pins only the inputs needed to compute this grouping in a release.
func (group *groupPlan) usesField(id string) bool {
	return slices.ContainsFunc(group.Keys, func(f planField) bool { return f.ID == id }) ||
		slices.ContainsFunc(group.Metrics, func(m groupMetric) bool { return m.ID == id || m.WeightID == id })
}

// useBusinessLabels preserves authors' words for the fields actually used by
// this plan. Source order selects a stable caption if two terms name one input.
func (group *groupPlan) useBusinessLabels(opt *engine.RuleOptimization, ruleID, datasetID string) {
	if opt == nil {
		return
	}
	for _, card := range opt.LogicCards {
		if !card.AppliesToDataset(datasetID) || !slices.Contains(card.SourceRuleIDs, ruleID) {
			continue
		}
		for _, binding := range card.FieldBindings {
			if binding.DatasetID == datasetID && binding.FieldID != "" && group.usesField(binding.FieldID) {
				group.addBusinessLabel(binding.FieldID, binding.Term)
			}
		}
	}
}

// addBusinessLabel keeps the highest-priority term when multiple rules share a field.
func (group *groupPlan) addBusinessLabel(id, term string) {
	if group.BusinessLabels == nil {
		group.BusinessLabels = map[string]string{}
	}
	if group.BusinessLabels[id] == "" {
		group.BusinessLabels[id] = term
	}
}

// groupRuleApplies respects a verified narrowing proposed by Pi. Drafts without
// a saved card still run in their own explicitly configured scope.
func groupRuleApplies(opt *engine.RuleOptimization, ruleID, datasetID string) bool {
	if opt == nil {
		return true
	}
	cited := false
	for _, card := range opt.LogicCards {
		if slices.Contains(card.SourceRuleIDs, ruleID) {
			cited = true
			if card.AppliesToDataset(datasetID) {
				return true
			}
		}
	}
	return !cited
}

// invalidGroupRule keeps an unexecutable grouping visible in the draft preview
// as well as publication, before individual rows could be presented as groups.
func invalidGroupRule(path, message string) *problem {
	p := badConfig(path, message)
	p.Details = body{"reason": "INVALID_GROUP_RULE"}
	return p
}

// groupFieldName maps common business names to canonical aliases after exact
// labels have been considered, including labels in either Chinese script.
func groupFieldName(name string) string {
	word := strings.ToLower(groupSpelling.Replace(name))
	switch word {
	case "种类", "类别", "分类", "品类":
		return "category"
	case "金额":
		return "amount"
	case "地区", "区域":
		return "region"
	case "状态":
		return "status"
	}
	return word
}

// groupTerm compares rule operands and model-supplied terms in the same script
// while preserving the actual column aliases in the execution plan.
func groupTerm(name string) string {
	name = strings.TrimSpace(ruleSpelling(name))
	name = strings.TrimSpace(strings.TrimSuffix(strings.TrimSuffix(name, "字段"), "栏位"))
	return strings.ToLower(strings.Trim(name, "「」『』`\"'“” "))
}

// groupFieldMatches separates explicit names from the legacy synonym fallback.
// A verified interpretation of a business word takes precedence over a synonym.
func groupFieldMatches(term string, col engine.Column, literal bool) bool {
	for _, value := range []string{col.FieldID, col.Field, col.Label} {
		if literal && strings.EqualFold(term, ruleSpelling(value)) || !literal && groupFieldName(term) == groupFieldName(value) {
			return true
		}
	}
	return false
}

// resolveGroupField requires a unique binding in the projected columns. Never
// guess a key when two visible fields share a label or semantic role.
func resolveGroupField(name string, columns []engine.Column) (planField, bool) {
	name = groupTerm(name)
	for _, literal := range []bool{true, false} {
		var matches []engine.Column
		for _, col := range columns {
			if name != "" && groupFieldMatches(name, col, literal) {
				matches = append(matches, col)
			}
		}
		if len(matches) == 1 {
			col := matches[0]
			return planField{col.FieldID, col.Field, col.Type}, true
		}
		if len(matches) > 1 {
			break
		}
	}
	return planField{}, false
}

type groupFieldBindings map[string]engine.RuleFieldBinding

// bindingsForGroup collects only this draft's applicable interpretations. Two
// cards assigning different meanings to the same term cannot decide a report.
func bindingsForGroup(opt *engine.RuleOptimization, ruleID, datasetID string) (groupFieldBindings, error) {
	bindings := groupFieldBindings{}
	if opt != nil {
		for _, card := range opt.LogicCards {
			if !card.AppliesToDataset(datasetID) || !slices.Contains(card.SourceRuleIDs, ruleID) {
				continue
			}
			for _, binding := range card.FieldBindings {
				if binding.DatasetID != datasetID {
					continue
				}
				term := groupTerm(binding.Term)
				if prev, ok := bindings[term]; ok && (prev.FieldID != binding.FieldID || prev.Aggregation != binding.Aggregation) {
					return nil, fmt.Errorf("中「%s」有两种统计口径，请确认希望观察哪一种", binding.Term)
				}
				bindings[term] = binding
			}
		}
	}
	return bindings, nil
}

// resolve honors explicit names and resolves inferred terms by stable ID against
// the current projection. A stale binding cannot silently select a different input.
func (bindings groupFieldBindings) resolve(term string, columns []engine.Column) (planField, bool) {
	name := groupTerm(term)
	b, inferred := bindings[name]
	if !inferred {
		return resolveGroupField(term, columns)
	}
	hasLiteral := slices.ContainsFunc(columns, func(col engine.Column) bool { return groupFieldMatches(name, col, true) })
	for _, col := range columns {
		if col.FieldID == b.FieldID && (!hasLiteral || groupFieldMatches(name, col, true)) && b.AcceptsType(col.Type) {
			return planField{col.FieldID, col.Field, col.Type}, true
		}
	}
	return planField{}, false
}

// groupMetricWords uses the same operands for the optimizer and execution.
// Function arguments stay together, including the two inputs of a weighted mean.
func groupMetricWords(metrics string) []string {
	words := metricTerms(groupOperationSpelling.Replace(metrics))
	for i, word := range words {
		for _, prefix := range []string{"统计", "计算", "汇总", "每个分组的", "各分组的", "每组的", "每组", "各组的", "各组"} {
			word = strings.TrimSpace(strings.TrimPrefix(word, prefix))
		}
		words[i] = word
	}
	return words
}

// implicitMetricTerms tells Pi exactly which business operands need a
// statistical interpretation before a polished card can be executed.
func implicitMetricTerms(rules []engine.AgentRule) map[string][]string {
	terms := map[string][]string{}
	for _, rule := range rules {
		parts, _, _, _, _ := parseGroupText(strings.TrimSuffix(strings.TrimSpace(rule.Instruction), "。"))
		if parts == nil {
			continue
		}
		metrics := strings.TrimSpace(strings.TrimPrefix(parts[2], "并"))
		if groupAllMetrics.MatchString(metrics) || !simpleMetricList(metrics) {
			continue
		}
		for _, word := range groupMetricWords(metrics) {
			switch word {
			case "", "记录数", "笔数", "行数", "数量", "计数":
				continue
			}
			if !strings.EqualFold(word, "COUNT(*)") && groupOps[word] == "" && !groupMetricExpr.MatchString(word) &&
				!metricFunction.MatchString(word) && !weightedMetric.MatchString(word) && !extraMetric.MatchString(word) {
				terms[rule.RuleID] = append(terms[rule.RuleID], word)
			}
		}
	}
	return terms
}

// compileGroupInstruction consumes the entire grouping instruction. A general
// request counts records and sums visible numeric measures. Explicit metrics
// take precedence and unresolved fields are reported to the author.
func compileGroupInstruction(rule engine.AgentRule, parts []string, columns []engine.Column, path string, optimization *engine.RuleOptimization, datasetID string) (*groupPlan, *problem) {
	invalidGroup := func(message string) *problem {
		return invalidGroupRule(path+"/instruction", "规则「"+rule.Name+"」"+message)
	}
	group := &groupPlan{Metrics: []groupMetric{}}
	bindings, err := bindingsForGroup(optimization, rule.RuleID, datasetID)
	if err != nil {
		return nil, invalidGroup(err.Error())
	}
	for _, word := range groupListSeparator.Split(parts[1], -1) {
		if parts[1] == "" {
			break
		}
		key, ok := bindings.resolve(word, columns)
		if !ok || key.Type == "stringList" || slices.Contains(group.Keys, key) {
			return nil, invalidGroup("暂时无法按「" + word + "」区分各组，请确认希望按什么业务维度比较")
		}
		group.Keys = append(group.Keys, key)
	}
	if len(rule.TestCases) != 0 {
		return nil, invalidGroup("使用分组聚合，无法应用逐行阈值样例")
	}
	metrics := strings.TrimSpace(strings.TrimPrefix(parts[2], "并"))
	if groupAllMetrics.MatchString(metrics) {
		for _, col := range columns {
			if col.Type != "integer" && col.Type != "decimal" {
				continue
			}
			field := planField{col.FieldID, col.Field, col.Type}
			alias := strings.ToLower(col.Field)
			if !slices.Contains(group.Keys, field) && alias != "id" && !strings.HasSuffix(alias, "_id") {
				group.Metrics = append(group.Metrics, groupMetric{planField: field, Op: "sum"})
			}
		}
		if err := group.usePolishedMetrics(optimization, rule.RuleID, datasetID, columns, bindings); err != nil {
			return nil, invalidGroup(err.Error())
		}
		return group, nil
	}
	// “总和” is an operation, even when “和” also separates two measures.
	var lastField planField
	for _, word := range groupMetricWords(metrics) {
		binding := bindings[groupTerm(word)]
		switch word {
		case "记录数", "笔数", "行数", "计数":
			lastField = planField{}
			continue
		}
		if strings.EqualFold(word, "COUNT(*)") || word == "数量" && binding.FieldID == "" {
			lastField = planField{}
			continue
		}
		// A bare operation can reuse the preceding measure in a list.
		if _, bare := groupOps[word]; bare && lastField.ID != "" {
			word = lastField.Alias + word
		}
		if metric, matched, err := extendedMetric(word, columns, bindings); matched {
			if err != nil {
				return nil, invalidGroup(err.Error())
			}
			if !slices.Contains(group.Metrics, metric) {
				group.Metrics = append(group.Metrics, metric)
			}
			lastField = metric.planField
			continue
		}
		expr := groupMetricExpr.FindStringSubmatch(word)
		if expr == nil && !simpleMetricList(word) {
			return nil, invalidGroup("中的筛选或计算条件需要与统计口径分别处理")
		}
		if expr == nil && binding.Aggregation == "rows" && binding.FieldID == "" {
			lastField = planField{}
			continue
		}
		name := word
		op := binding.Aggregation
		if expr != nil {
			name, op = expr[1], groupOps[expr[2]]
		}
		field, ok := bindings.resolve(name, columns)
		if !ok {
			return nil, invalidGroup("暂时无法从当前数据确定「" + name + "」的业务含义")
		}
		if op == "" {
			return nil, invalidGroup("需要确认「" + name + "」的统计口径，例如看合计还是平均值")
		}
		if !(engine.RuleFieldBinding{Aggregation: op}).AcceptsType(field.Type) {
			return nil, invalidGroup("在当前数据中无法计算「" + name + "」的" + groupOpLabels[op])
		}
		lastField = field
		metric := groupMetric{planField: field, Op: op}
		if !slices.Contains(group.Metrics, metric) {
			group.Metrics = append(group.Metrics, metric)
		}
	}
	return group, nil
}
