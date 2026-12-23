package platform

import (
	"encoding/json"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// renderTestCard 是「生成代次小于 5 标红，其余标黄」的样式渲染卡片。
func renderTestCard() engine.RuleCard {
	return engine.RuleCard{Title: "按生成代次标色", Instruction: "生成代次小于 5 标红，其余标黄", Category: engine.CardRender, SourceRuleIDs: []string{"s1"},
		Renders: []engine.RenderRule{
			{Conditions: []engine.AssertionCondition{{Field: "生成代次", Op: "lt", Value: 5}}, Target: engine.RenderRow, Color: "red"},
			{Target: engine.RenderRow, Color: "yellow", Badge: "关注"},
		}}
}

// TestRenderRuleValidation 检查渲染规则的结构校验：作用对象、样式与颜色，以及只有渲染卡片能带 renders。
func TestRenderRuleValidation(t *testing.T) {
	for _, c := range []struct {
		rule engine.RenderRule
		ok   bool
	}{
		{engine.RenderRule{Target: "row", Color: "red"}, true},
		{engine.RenderRule{Target: "field", Field: "金额", Bold: true}, true},
		{engine.RenderRule{Target: "field", Color: "red"}, false},
		{engine.RenderRule{Target: "row"}, false},
		{engine.RenderRule{Target: "row", Color: "pink"}, false},
		{engine.RenderRule{Target: "cell", Color: "red"}, false},
		{engine.RenderRule{Target: "row", Color: "red", Conditions: []engine.AssertionCondition{{Field: "x", Op: "like"}}}, false},
	} {
		if c.rule.Valid() != c.ok {
			t.Errorf("%+v: want %v", c.rule, c.ok)
		}
	}
	logic := []engine.AgentRule{{RuleID: "l1", Name: "a", Enabled: true, Instruction: "x"}}
	style := []engine.AgentRule{{RuleID: "s1", Name: "b", Enabled: true, Instruction: "y"}}
	build := func(card engine.RuleCard) engine.RuleOptimization {
		return engine.RuleOptimization{Changes: []string{}, Conflicts: []engine.RuleConflict{},
			LogicCards: []engine.RuleCard{{Title: "t", Instruction: "i", Category: "filter", SourceRuleIDs: []string{"l1"}}},
			StyleCards: []engine.RuleCard{card}}
	}
	if !engine.ValidateRuleOptimization(build(renderTestCard()), logic, style) {
		t.Fatal("valid render card rejected")
	}
	empty := renderTestCard()
	empty.Renders = nil
	display := renderTestCard()
	display.Category = engine.CardDisplay
	for _, bad := range []engine.RuleCard{empty, display} {
		if engine.ValidateRuleOptimization(build(bad), logic, style) {
			t.Errorf("accepted %+v", bad)
		}
	}
}

// TestRenderedRulesNeedNoChain 全部润色为样式渲染规则的样式草稿不要求算子链覆盖，其余规则仍须覆盖。
func TestRenderedRulesNeedNoChain(t *testing.T) {
	cfg := engine.Config{
		Datasets:        []engine.Dataset{{DatasetID: "sales"}},
		AgentLogicRules: []engine.AgentRule{{RuleID: "l1", Name: "a", Enabled: true, Instruction: "x"}},
		AgentStyleRules: []engine.AgentRule{{RuleID: "s1", Name: "b", Enabled: true, Instruction: "y"}},
	}
	opt := engine.RuleOptimization{
		LogicCards: []engine.RuleCard{{Title: "t", Instruction: "i", Category: "filter", SourceRuleIDs: []string{"l1"}}},
		StyleCards: []engine.RuleCard{renderTestCard()},
	}
	rows, issues := cfg.CompileRuleCoverage(opt)
	if len(issues) > 0 || len(rows) != 2 || rows[0].Rendered || !rows[1].Rendered {
		t.Fatalf("coverage %+v %+v", rows, issues)
	}
	d := chainTestDictionary()
	d.types = detailTypes(d)
	m, err := d.compileChain(`datasource("sales").where("金额 < 10")`, engine.Measure{Rules: []string{"l1"}, Label: "明细"})
	if err != nil {
		t.Fatal(err)
	}
	rows[0].Applied, rows[1].Applied = []string{"sales"}, []string{"sales"}
	if err := engine.CheckMeasures([]engine.Measure{m}, rows, d.types); err != nil {
		t.Fatalf("rendered style rule still required: %v", err)
	}
	rows[1].Rendered = false
	if engine.CheckMeasures([]engine.Measure{m}, rows, d.types) == nil {
		t.Fatal("unrendered style rule not required")
	}
}

// TestRenderDetailRows 发布后的明细表按条件逐行套用颜色：生成代次 3 标红，7 标黄并在首列加标签，文字先转义。
func TestRenderDetailRows(t *testing.T) {
	opt := engine.RuleOptimization{StyleCards: []engine.RuleCard{renderTestCard()}}
	columns := []engine.RelColumn{{ID: "fld_name", Name: "任务"}, {ID: "fld_gen", Name: "生成代次"}}
	raw := [][]any{{"A<1>", int64(3)}, {"B", int64(7)}}
	rows := renderDetailRows(columns, [][]string{{"A<1>", "3"}, {"B", "7"}}, raw, renderSetsFor(opt, "sales"))
	if !strings.Contains(rows[0][0], "color:#d93025") || !strings.Contains(rows[0][0], "A&lt;1&gt;") || !strings.Contains(rows[0][1], "#d93025") {
		t.Fatalf("red row %q", rows[0])
	}
	if !strings.Contains(rows[1][0], "#b58105") || !strings.Contains(rows[1][0], `class="badge warning">关注`) || strings.Contains(rows[1][1], "关注") {
		t.Fatalf("yellow row %q", rows[1])
	}
	plain := renderDetailRows(columns, [][]string{{"A<1>", "3"}}, raw[:1], nil)
	if plain[0][0] != "A&lt;1&gt;" {
		t.Fatalf("plain %q", plain[0])
	}
}

// TestCheckConclusionRenders 核对智能体结论表格：按表中取值判断应有样式，缺失时指出行与要求；
// 没有条件字段列的表格不核对；颜色可以是十六进制、颜色名或语义样式类。
func TestCheckConclusionRenders(t *testing.T) {
	sets := renderSetsFor(engine.RuleOptimization{StyleCards: []engine.RuleCard{renderTestCard()}}, "")
	aliases := map[string][]string{"生成代次": {"代次"}}
	report := &topicConclusionReport{Sections: []topicConclusionBlock{
		{Heading: "任务明细", Layout: "table", Columns: []string{"任务", "代次"}, Rows: [][]string{
			{`<span style="color:#c5221f">A</span>`, "3"},
			{"B", "2"},
			{`<span class="badge warning">关注</span> C`, "8"},
			{`<span style="color:orange">D</span>`, "9"},
		}},
		{Heading: "汇总", Layout: "table", Columns: []string{"类型", "数量"}, Rows: [][]string{{"import", "3"}}},
	}}
	issues := checkConclusionRenders(report, sets, aliases)
	if len(issues) != 2 || !strings.Contains(issues[0].Message, "第 2 行（B）") || !strings.Contains(issues[0].Message, "红色") ||
		!strings.Contains(issues[1].Message, "第 4 行") || !strings.Contains(issues[1].Message, "关注") {
		t.Fatalf("issues %+v", issues)
	}
	if hexRenderColor("#d93025") != "red" || hexRenderColor("#067647") != "green" || hexRenderColor("#596579") != "gray" || hexRenderColor("#b58105") != "yellow" {
		t.Fatal("hex classification")
	}
}

// TestPolishRenderIssues 润色提交的渲染卡片须写 renders、字段须在字典中；其他类别不能写 renders。
func TestPolishRenderIssues(t *testing.T) {
	fields := map[string]optimizationDataset{"ds": {Name: "任务", Fields: []optimizationField{{Field: "生成代次", Label: "generation", Type: "integer"}}}}
	sent := ruleDrafts{Style: []engine.AgentRule{{RuleID: "s1", Name: "标色", Enabled: true, Instruction: "小于5标红"}}}
	submit := func(cards []body) []string {
		raw, _ := json.Marshal(body{"logicCards": []body{}, "styleCards": cards, "changes": []string{}, "conflicts": []body{}})
		return polishSubmissionIssues(raw, sent, fields)
	}
	errs := submit([]body{{"title": "标色", "category": "render", "instruction": "x", "sourceRuleIds": []string{"s1"}}})
	if len(errs) != 1 || !strings.Contains(errs[0], "须在 renders 中写明") {
		t.Fatalf("missing renders: %v", errs)
	}
	errs = submit([]body{{"title": "标色", "category": "render", "instruction": "x", "sourceRuleIds": []string{"s1"},
		"renders": []body{{"target": "row", "color": "red", "conditions": []body{{"field": "批次数量", "op": "lt", "value": 5}}}}}})
	if len(errs) != 1 || !strings.Contains(errs[0], "字段「批次数量」不在字段字典中") {
		t.Fatalf("unknown field: %v", errs)
	}
	errs = submit([]body{{"title": "标色", "category": "display", "instruction": "x", "sourceRuleIds": []string{"s1"},
		"renders": []body{{"target": "row", "color": "red"}}}})
	if len(errs) != 1 || !strings.Contains(errs[0], "只有样式渲染规则") {
		t.Fatalf("renders on display: %v", errs)
	}
	ok := submit([]body{{"title": "标色", "category": "render", "instruction": "x", "sourceRuleIds": []string{"s1"},
		"renders": []body{{"target": "row", "color": "red", "conditions": []body{{"field": "generation", "op": "lt", "value": 5}}}}}})
	if len(ok) != 0 {
		t.Fatalf("label should resolve: %v", ok)
	}
	opt := engine.RuleOptimization{StyleCards: []engine.RuleCard{{Category: engine.CardRender, Renders: []engine.RenderRule{{Target: "row", Color: "red", Conditions: []engine.AssertionCondition{{Field: "generation", Op: "lt", Value: 5}}}}}}}
	normalizeRenderFields(&opt, fields)
	if r := opt.StyleCards[0].Renders[0]; r.DatasetID != "ds" || r.Conditions[0].Field != "生成代次" || r.Field != "" {
		t.Fatalf("normalize %+v", r)
	}
	// 整行规则没有作用字段，规范化后仍为空（字段字典中有未填业务标签的字段时也不能被误配）。
	unlabeled := map[string]optimizationDataset{"ds": {Fields: []optimizationField{{Field: "生成代次", Type: "integer"}}}}
	whole := engine.RuleOptimization{StyleCards: []engine.RuleCard{{Category: engine.CardRender, Renders: []engine.RenderRule{{Target: "row", Color: "yellow"}}}}}
	normalizeRenderFields(&whole, unlabeled)
	if r := whole.StyleCards[0].Renders[0]; r.Field != "" || !r.Valid() {
		t.Fatalf("row rule picked a field: %+v", r)
	}
}

// TestPolishBaseline 确认重新润色的基线只带总结、四类规则卡片、指标需求、数据集写法与冲突，不带来源草稿、准入记录与修改建议。
func TestPolishBaseline(t *testing.T) {
	saved := engine.RuleOptimization{
		Summary:          "只保留 import",
		Suggestion:       "把代次阈值改为 8",
		LogicCards:       []engine.RuleCard{{Title: "过滤", Instruction: "只保留 import", Category: engine.CardFilter, SourceRuleIDs: []string{"l1"}}},
		StyleCards:       []engine.RuleCard{},
		Conflicts:        []engine.RuleConflict{},
		SourceLogicRules: []engine.AgentRule{{RuleID: "l1", Instruction: "只保留 import"}},
	}
	got := polishBaseline(saved)
	if len(got) != 6 || got["summary"] != "只保留 import" {
		t.Fatalf("unexpected baseline %#v", got)
	}
	for _, key := range []string{"suggestion", "sourceLogicRules", "assertionQualification"} {
		if _, ok := got[key]; ok {
			t.Fatalf("baseline must not carry %s", key)
		}
	}
}

// TestDisplayRulesJoinTheChain 确认展示规则须进入算子链路：样式卡片中的展示规则没有加工步骤时核验不通过，
// 以 ruleRef=S1 实现或说明理由后通过；样式渲染规则（不论在哪组）不要求加工步骤，分组阶段不核对样式卡片。
func TestDisplayRulesJoinTheChain(t *testing.T) {
	render := []engine.RenderRule{{Target: engine.RenderRow, Color: "red"}}
	job := &unitAnalysisJob{
		optimization: &engine.RuleOptimization{
			LogicCards: []engine.RuleCard{{Title: "标红", Category: engine.CardRender, Renders: render}},
			StyleCards: []engine.RuleCard{{Title: "按代次排序", Category: engine.CardDisplay}, {Title: "标黄", Category: engine.CardRender, Renders: render}},
		},
		inputs: []conclusionDatasetInput{{ID: "d1", Columns: []engine.Column{{Field: "n", Type: "integer"}}, Rows: []body{{"n": 2}, {"n": 1}}}},
		ids:    map[string]string{"ds": "d1"},
	}
	h := newRuleConfigMCPHandler(job)
	report := h.runVerification()
	if len(report.Failures) != 1 || report.Failures[0].RuleRef != "S1" || len(report.Rules) != 2 {
		t.Fatalf("only the display rule should be missing: %+v", report)
	}
	group := *h
	group.stage, group.focus = unitStageGroup, map[string]bool{"L1": true}
	if got := group.runVerification(); len(got.Failures) != 0 {
		t.Fatalf("group stages do not own style cards: %+v", got.Failures)
	}
	if res := h.call(t.Context(), "process_dataset", []byte(`{"dataset":"d1","steps":[{"op":"sort","ruleRef":"S1","orderBy":[{"field":"n","direction":"asc"}]}]}`)); res.IsError {
		t.Fatalf("sort failed: %+v", res.StructuredContent)
	}
	if got := h.runVerification(); len(got.Failures) != 0 {
		t.Fatalf("implemented display rule should pass: %+v", got.Failures)
	}
}

// TestConditionalBadge 复现聚合别名导致的多标与漏标。阈值相等、低于、高于须分别验证，
// 同一标签不能影响未命中的对象。可识别的业务名应与字段编号等价，合计行不当作对象。
func TestConditionalBadge(t *testing.T) {
	rule := engine.RenderRule{Target: engine.RenderRow, Badge: "关注", Color: "red", Conditions: []engine.AssertionCondition{{Field: "销量", Op: "gt", Value: "12"}}}
	opt := engine.RuleOptimization{LogicCards: []engine.RuleCard{{Category: engine.CardRender, Renders: []engine.RenderRule{rule, {Target: engine.RenderRow, Color: "gray"}}}}}
	block := topicConclusionBlock{Layout: "table", Heading: "按渠道", Columns: []string{"渠道", "销量合计（件）"}, Rows: [][]string{{"关注 甲", "13"}, {"乙", "12"}, {"丙", "10"}, {"合计", "35"}}}
	report := &topicConclusionReport{Title: "核对", Sections: []topicConclusionBlock{block}}
	if issue := conditionalBadgeIssue(report, &opt, nil); issue != "" {
		t.Fatal(issue)
	}
	for i := 0; i < 3; i++ {
		original := block.Rows[i][0]
		if i == 0 {
			block.Rows[i][0] = "甲"
		} else {
			block.Rows[i][0] = `<span class="badge critical">关注</span> ` + original
		}
		if issue := conditionalBadgeIssue(report, &opt, nil); !strings.Contains(issue, "关注") {
			t.Fatalf("第 %d 行未检出标签错误 %q", i+1, issue)
		}
		raw, _ := json.Marshal(engine.Config{RuleOptimization: &opt})
		if !strings.Contains(previewCalculationIssue(raw, report), "条件标签") {
			t.Fatal("历史链路没有拒绝标签错误")
		}
		h := &analysisTopicMCPHandler{units: []topicUnitConclusion{{material: &unitAnalysisJob{optimization: &opt}}}}
		if h.topicBadgeIssue(report) == "" {
			t.Fatal("单元的条件标签没有传递到主题")
		}
		h.units = append(h.units, topicUnitConclusion{})
		if h.topicBadgeIssue(report) != "" {
			t.Fatal("不能跨单元套用")
		}
		block.Rows[i][0] = original
	}
	block.Columns[1] = "数量合计（件）"
	block.Rows[1][0] = "关注 乙"
	if conditionalBadgeIssue(report, &opt, map[string][]string{"销量": {"数量"}}) == "" {
		t.Fatal("未匹配业务别名")
	}
	for _, name := range []string{"销量（万元）", "销量占比", "平均销量"} {
		block.Columns[1] = name
		if issue := conditionalBadgeIssue(report, &opt, nil); issue != "" {
			t.Fatal(issue)
		}
	}
}

// TestStatementBadgeHandoff 逻辑卡中的互补分支必须传至主题。综合删去标注列、错贴标签均应被拒绝，
// 逐对象标注正确才可接受。不同阈值、不同对象、不同来源与停用规则均不转换。
func TestStatementBadgeHandoff(t *testing.T) {
	yes := engine.StatementAssertion{Group: "提醒", Expect: engine.StatementPresent, When: "sum({数量}) > 15", Objects: []engine.StatementObject{{Name: "{门店}"}}, Keywords: []string{"跟踪"}, DatasetID: "ds"}
	no := engine.StatementAssertion{Group: "提醒", Expect: engine.StatementAbsent, When: "sum({数量}) <= 15", Objects: []engine.StatementObject{{Name: "{门店}"}}, Keywords: []string{"跟踪", "不作标注"}, DatasetID: "ds"}
	opt := engine.RuleOptimization{LogicCards: []engine.RuleCard{{Title: "标注", Instruction: "汇总数量超过十五时标注跟踪", Category: engine.CardDisplay, Statements: []engine.StatementAssertion{yes, no}}}}
	job := compiledWritingJob("汇总", "", opt, topicConclusionBlock{}, nil, nil)
	unit := topicUnitConclusion{material: job}
	if len(unitStyleRules(unit)) != 1 || len(opt.StyleCards) != 0 {
		t.Fatal("未保留表述要求或意外改变原规则")
	}
	h := &analysisTopicMCPHandler{units: []topicUnitConclusion{unit}}
	block := topicConclusionBlock{Heading: "明细", Layout: "table", Columns: []string{"门店", "数量合计（件）"}, Rows: [][]string{{"甲", "16"}, {"乙", "15"}}}
	report := &topicConclusionReport{Title: "结果", Sections: []topicConclusionBlock{block}}
	if !strings.Contains(h.topicBadgeIssue(report), "应标注") {
		t.Fatal("漏标没有退回")
	}
	payload, _ := json.Marshal(body{"title": "结果", "sections": report.Sections, "platformFinalSubmission": true})
	if res := h.submitTopicConclusion(payload); !res.IsError || !strings.Contains(res.Content[0].Text, "跟踪") {
		t.Fatalf("最后一次提交放行漏标 %+v", res)
	}
	block.Rows[0][0] = "跟踪 甲"
	if issue := h.topicBadgeIssue(report); issue != "" {
		t.Fatal(issue)
	}
	block.Rows[1][0] = "跟踪 乙"
	if !strings.Contains(h.topicBadgeIssue(report), "不应标注") {
		t.Fatal("边界多标")
	}
	// 分别打破边界互补、数据源、对象和生效状态约束，确认不会放宽到整表。
	boundary, source, object, disabled := no, no, no, no
	boundary.When = "sum({数量}) < 15"
	source.DatasetID = "other"
	object.Objects = []engine.StatementObject{{Name: "{区域}"}}
	disabled.Disabled = true
	for _, b := range []engine.StatementAssertion{boundary, source, object, disabled} {
		opt.LogicCards[0].Statements[1] = b
		if len(statementBadgeCards(opt)) != 0 {
			t.Fatal("错误地扩展了条件的作用范围")
		}
	}
}
