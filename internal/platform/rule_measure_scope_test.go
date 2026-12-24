package platform

import (
	"slices"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// trendDatasets 构造六系列数据集：收入/利润 × 实际/同比/完成率 × 全部/国内。名称与线上单元一致。
func trendDatasets() map[string]string {
	return map[string]string{
		"x1":  "产业收入实际趋势",
		"x2":  "产业收入实际趋势-国内",
		"x3":  "产业利润实际趋势",
		"x4":  "产业利润实际趋势-国内",
		"x7":  "产业收入同比趋势",
		"x8":  "产业收入同比趋势-国内",
		"x9":  "产业利润同比趋势",
		"x10": "产业利润同比趋势-国内",
		"x11": "产业收入完成率趋势",
		"x12": "产业收入完成率趋势-国内",
	}
}

// TestAlignRuleScopesToMeasure 规则文字写明取同比口径、卡片却绑在实际趋势数据集上时，
// 整组卡片（含同组的文案卡片）与卡片断言一起换到同比数据集：这正是线上单元五卡住的原因。
func TestAlignRuleScopesToMeasure(t *testing.T) {
	names := trendDatasets()
	opt := &engine.RuleOptimization{LogicCards: []engine.RuleCard{
		{
			Title: "收入连续负增长判定", Category: engine.CardCalculation, SourceRuleIDs: []string{"logic_1"},
			RuleDatasetScope: engine.RuleDatasetScope{DatasetIDs: []string{"x1", "x2"}},
			Instruction:      "以产业收入趋势数据集的同比口径，取各单月同比判断是否连续负增长",
			Assertions:       []engine.RuleAssertion{{ID: "a1", Kind: engine.AssertionRowsMatch, DatasetID: "x1", Description: "白名单"}},
		},
		{
			Title: "命中文案", Category: engine.CardDisplay, SourceRuleIDs: []string{"logic_1"},
			RuleDatasetScope: engine.RuleDatasetScope{DatasetIDs: []string{"x1", "x2"}},
			Instruction:      "命中时输出「{对象}收入连续负增长」",
		},
		{
			Title: "利润首次亏损判定", Category: engine.CardCalculation, SourceRuleIDs: []string{"logic_2"},
			Instruction: "判定产业利润趋势数据集中各对象的单月利润额是否首次为负",
		},
	}}
	// 只有文案卡片提到口径时整组不动：文案卡片常引用别的接口的口径，不是本组的取数要求。
	noteGroup := &engine.RuleOptimization{LogicCards: []engine.RuleCard{
		{
			Title: "增亏延续判定", Category: engine.CardCalculation, SourceRuleIDs: []string{"logic_3"},
			RuleDatasetScope: engine.RuleDatasetScope{DatasetIDs: []string{"x3", "x4"}},
			Instruction:      "以产业利润趋势数据集的单月利润额判定是否增亏延续",
		},
		{
			Title: "文案与颜色", Category: engine.CardDisplay, SourceRuleIDs: []string{"logic_3"},
			RuleDatasetScope: engine.RuleDatasetScope{DatasetIDs: []string{"x3", "x4"}},
			Instruction:      "不得从趋势数据集取年累值，同比只能取达成接口的年累合计与同比口径",
		},
	}}
	if notes := alignRuleScopes(noteGroup, names); len(notes) != 0 {
		t.Fatalf("仅文案卡片提到口径时不应调整数据集：%v", notes)
	}

	notes := alignRuleScopes(opt, names)
	if len(notes) == 0 {
		t.Fatalf("应当给出口径调整说明")
	}
	if got := opt.LogicCards[0].BoundDatasetIDs(); !slices.Equal(got, []string{"x7", "x8"}) {
		t.Fatalf("计算卡未换到同比数据集：%v", got)
	}
	if got := opt.LogicCards[0].Assertions[0].DatasetID; got != "x7" {
		t.Fatalf("断言未跟随换到同比数据集：%s", got)
	}
	if got := opt.LogicCards[1].BoundDatasetIDs(); !slices.Equal(got, []string{"x7", "x8"}) {
		t.Fatalf("同组文案卡未随计算卡换数据集：%v", got)
	}
	// 没写口径的卡片不按口径换数据集（避免把不该换的规则换掉），但会按主题收窄到利润系列。
	if got := sortedIDs(opt.LogicCards[2].BoundDatasetIDs()); !slices.Equal(got, []string{"x10", "x3", "x4", "x9"}) {
		t.Fatalf("未写明口径的卡片应按主题收窄：%v", got)
	}
	if !strings.Contains(strings.Join(notes, ""), "同比") {
		t.Fatalf("说明未写出口径：%v", notes)
	}
	// 同组换到同一批数据集只说明一次，避免上下文里重复同样的句子。
	var measureNotes []string
	for _, note := range notes {
		if strings.Contains(note, "同比口径") {
			measureNotes = append(measureNotes, note)
		}
	}
	if len(measureNotes) != 1 {
		t.Fatalf("同组调整应只说明一次：%v", notes)
	}
}

// TestConditionFieldHint 白名单断言常把字段写成 name（那里是产品线名），提示应指出真正装着对象的字段。
func TestConditionFieldHint(t *testing.T) {
	rows := []body{
		{"name": "制冷", "对象": "国内", "qn_hj": "-0.16"},
		{"name": "冰箱合计", "对象": "海尔海外", "qn_hj": "0.02"},
	}
	conds := []engine.AssertionCondition{{Field: "name", Op: "in", Value: []any{"国内", "海尔海外"}}}
	if got := conditionFieldHint(rows, conds); !strings.Contains(got, "「对象」") {
		t.Fatalf("未指出真正装着取值的字段：%q", got)
	}
	// 取值确实在断言的字段上时不提示，避免误导作者改字段。
	ok := []engine.AssertionCondition{{Field: "对象", Op: "in", Value: []any{"国内"}}}
	if got := conditionFieldHint(rows, ok); got != "" {
		t.Fatalf("字段正确时不应提示：%q", got)
	}
}

// sortedIDs 只用于比较数据集集合，调整顺序本身由 alignRuleScopes 保证稳定。
func sortedIDs(ids []string) []string {
	out := slices.Clone(ids)
	slices.Sort(out)
	return out
}

// TestAlignRuleScopesNarrowsUnboundBySubject 没写口径也没绑定数据集的卡片，按文字里的主题收窄：
// 不绑定等于在全部 18 个数据集上都要求实现，收入数据集上的「未实现」会反复打断编排。
func TestAlignRuleScopesNarrowsUnboundBySubject(t *testing.T) {
	names := map[string]string{
		"r1": "产业收入实际趋势", "r2": "产业收入同比趋势", "r3": "产业收入完成率趋势",
		"p1": "产业利润实际趋势", "p2": "产业利润同比趋势", "p3": "产业利润完成率趋势",
	}
	opt := &engine.RuleOptimization{LogicCards: []engine.RuleCard{
		{
			Title: "年内首次亏损判定", Category: engine.CardCalculation, SourceRuleIDs: []string{"logic_9"},
			Instruction: "以产业利润趋势数据集的单月利润额判定当月是否首次亏损",
		},
		{
			Title: "白名单对象行", Category: engine.CardCalculation, SourceRuleIDs: []string{"logic_9"},
			Instruction: "只对白名单内的标准对象行判定，产品线子行与合计行不判定",
		},
	}}
	notes := alignRuleScopes(opt, names)
	if got := sortedIDs(opt.LogicCards[0].BoundDatasetIDs()); !slices.Equal(got, []string{"p1", "p2", "p3"}) {
		t.Fatalf("应只收窄到利润数据集：%v", got)
	}
	if got := opt.LogicCards[1].BoundDatasetIDs(); len(got) != 0 {
		t.Fatalf("主题不明确的卡片不应收窄：%v", got)
	}
	if len(notes) != 1 || !strings.Contains(notes[0], "利润") {
		t.Fatalf("说明未写出收窄依据：%v", notes)
	}
}

// TestAlignRuleScopesKeepsUnresolvable 没有同口径数据集可用时保持原样，交给作者确认，不猜。
func TestAlignRuleScopesKeepsUnresolvable(t *testing.T) {
	names := map[string]string{"x1": "产业收入实际趋势"}
	opt := &engine.RuleOptimization{LogicCards: []engine.RuleCard{{
		Title: "同比判定", Category: engine.CardCalculation, Instruction: "按同比口径判断",
		RuleDatasetScope: engine.RuleDatasetScope{DatasetIDs: []string{"x1"}},
	}}}
	if notes := alignRuleScopes(opt, names); len(notes) != 0 {
		t.Fatalf("无法对齐时不应给出说明：%v", notes)
	}
	if got := opt.LogicCards[0].BoundDatasetIDs(); !slices.Equal(got, []string{"x1"}) {
		t.Fatalf("无法对齐时不应改动数据集：%v", got)
	}
}

// TestRequiredMeasuresIgnoresIncidentalMentions 规则里顺带提到的「不过同期」「海外口径行」不是口径要求。
func TestRequiredMeasuresIgnoresIncidentalMentions(t *testing.T) {
	for _, text := range []string{
		"命中时输出「{对象}各月收入均不过同期」",
		"海外口径行、区域按对象口径取数，以产业利润趋势数据集的单月利润额判定",
	} {
		if got := requiredMeasures(text); len(got) != 0 {
			t.Fatalf("%q 被误认为要求口径：%v", text, got)
		}
	}
	if got := requiredMeasures("以产业收入趋势数据集的同比口径取数"); !slices.Equal(got, []string{"S52"}) {
		t.Fatalf("未识别同比口径：%v", got)
	}
	if got := requiredMeasures("取口径=S05 的完成率单月列"); !slices.Equal(got, []string{"S05"}) {
		t.Fatalf("未识别口径编码：%v", got)
	}
}
