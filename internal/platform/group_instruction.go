package platform

import (
	"regexp"
	"slices"
	"strings"

	"rulehub/internal/engine"
)

const groupPlanContract = "group-aggregates-v1"

// groupPlan stores the bound fields. Preview, publication and documentation
// derive identical output columns from this persisted description.
type groupPlan struct {
	Keys    []planField      `json:"keys"`
	Metrics []groupMetric    `json:"metrics"`
	Sets    []groupingSet    `json:"sets,omitempty"`
	Having  []groupPredicate `json:"having,omitempty"`
	Across  string           `json:"acrossRuleId,omitempty"`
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

// resolveGroupField requires a unique binding in the projected columns. Never
// guess a key when two visible fields share a label or semantic role.
func resolveGroupField(name string, columns []engine.Column) (planField, bool) {
	name = ruleSpelling(name)
	name = strings.TrimSpace(strings.TrimSuffix(strings.TrimSuffix(strings.TrimSpace(name), "字段"), "栏位"))
	name = strings.Trim(name, "「」『』`\"'“” ")
	for _, literal := range []bool{true, false} {
		var matches []engine.Column
		for _, col := range columns {
			same := func(value string) bool {
				if literal {
					return strings.EqualFold(name, ruleSpelling(value))
				}
				return groupFieldName(name) == groupFieldName(value)
			}
			if name != "" && (same(col.FieldID) || same(col.Field) || same(col.Label)) {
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

// compileGroupInstruction consumes the entire grouping instruction. A general
// request counts records and sums visible numeric measures. Explicit metrics
// take precedence and unresolved fields are reported to the author.
func compileGroupInstruction(rule engine.AgentRule, parts []string, columns []engine.Column, path string, optimization *engine.RuleOptimization, datasetID string) (*groupPlan, *problem) {
	invalidGroup := func(message string) *problem {
		return invalidGroupRule(path+"/instruction", "规则「"+rule.Name+"」"+message)
	}
	group := &groupPlan{Metrics: []groupMetric{}}
	for _, word := range groupListSeparator.Split(parts[1], -1) {
		if parts[1] == "" {
			break
		}
		key, ok := resolveGroupField(word, columns)
		if !ok || key.Type == "stringList" || slices.Contains(group.Keys, key) {
			return nil, invalidGroup("的分组字段“" + word + "”须唯一对应一个可见标量字段")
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
		if err := group.usePolishedMetrics(optimization, rule.RuleID, datasetID, columns); err != nil {
			return nil, invalidGroup(err.Error())
		}
		return group, nil
	}
	// “总和” is an operation, even when “和” also separates two measures.
	var lastField planField
	for _, word := range metricTerms(groupOperationSpelling.Replace(metrics)) {
		word = strings.TrimSpace(word)
		for _, prefix := range []string{"统计", "计算", "汇总", "每个分组的", "各分组的", "每组的", "每组", "各组的", "各组"} {
			word = strings.TrimSpace(strings.TrimPrefix(word, prefix))
		}
		switch word {
		case "记录数", "笔数", "行数", "数量", "计数":
			lastField = planField{}
			continue
		}
		if strings.EqualFold(word, "COUNT(*)") {
			continue
		}
		// A bare operation can reuse the preceding measure in a list.
		if _, bare := groupOps[word]; bare && lastField.ID != "" {
			word = lastField.Alias + word
		}
		if metric, matched, err := extendedMetric(word, columns); matched {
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
		if expr == nil {
			return nil, invalidGroup("的聚合指标“" + word + "”无法识别，请指定记录数、字段及统计方式，例如 MEDIAN(金额) 或 WEIGHTED_AVG(单价,数量)")
		}
		field, ok := resolveGroupField(expr[1], columns)
		if !ok || field.Type != "integer" && field.Type != "decimal" {
			return nil, invalidGroup("的指标“" + expr[1] + "”须唯一对应一个可见数值字段")
		}
		lastField = field
		metric := groupMetric{planField: field, Op: groupOps[expr[2]]}
		if !slices.Contains(group.Metrics, metric) {
			group.Metrics = append(group.Metrics, metric)
		}
	}
	return group, nil
}
