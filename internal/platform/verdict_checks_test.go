package platform

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"rulehub/internal/design"
	"rulehub/internal/engine"
)

// TestVerdictProblems 判断门槛须用未取整的数值，文案中的百分数与规则要求的金额须带单位；正常写法不受影响。
func TestVerdictProblems(t *testing.T) {
	processSocket(t)
	const (
		silentRule = "剔除后同比四舍五入取整并保留正负号，小于 0 时输出文案，金额单位随值带出。"
		plainRule  = "同比小于 0 时输出文案。"
		roundFirst = "同比取整后再判断，小于 0 时输出文案。"
	)
	ratio := `{"op":"derive","field":"变动","expr":"({yl_sj} - {yl_tq}) / abs({yl_tq}) * 100","ruleRef":"L1"},{"op":"derive","field":"取整","expr":"round({变动}, 0)","ruleRef":"L1"}`
	direct := `{"op":"derive","field":"取整","expr":"round(({yl_sj} - {yl_tq}) / abs({yl_tq}) * 100, 0)","ruleRef":"L1"}`
	text := func(when, value string) string {
		return `,{"op":"derive","field":"文案","ruleRef":"L1","cases":[{"when":[` + when + `],"value":"` + value + `"}],"default":""}`
	}
	for name, tc := range map[string]struct{ rule, steps, want string }{
		"取整后判断":     {plainRule, direct + text(`{"field":"取整","op":"lt","value":0}`, "同比{取整}%"), "取整后的「取整」"},
		"表达式中判断":    {plainRule, direct + text(`{"expr":"{tb} < 1 and {取整} < 0"}`, "同比{取整}%"), "取整后的「取整」"},
		"条件里直接取整":   {plainRule, ratio + text(`{"expr":"round({变动}, 0) < 0"}`, "同比{取整}%"), "取整后的"},
		"筛选用取整值":    {plainRule, direct + `,{"op":"filter","ruleRef":"L1","conditions":[{"field":"取整","op":"lt","value":0}]}`, "取整后的「取整」"},
		"取整值取绝对值":   {plainRule, direct + `,{"op":"derive","field":"幅度","expr":"abs({取整})","ruleRef":"L1"}` + text(`{"field":"幅度","op":"gte","value":1}`, "同比{取整}%"), "取整后的「幅度」"},
		"规则要求先取整":   {roundFirst, direct + text(`{"field":"取整","op":"lt","value":0}`, "同比{取整}%"), ""},
		"未取整判断":     {plainRule, ratio + text(`{"field":"变动","op":"lt","value":0}`, "同比{取整}%"), ""},
		"百分数缺单位":    {plainRule, ratio + text(`{"field":"变动","op":"lt","value":0}`, "利润同比{取整}"), "是百分数"},
		"百分点":       {plainRule, ratio + text(`{"field":"变动","op":"lt","value":0}`, "下降{取整}个百分点"), ""},
		"单位写在前面":    {plainRule, ratio + text(`{"field":"变动","op":"lt","value":0}`, "同比(%)：{取整}"), ""},
		"规则不要单位":    {plainRule + "数值不带单位。", ratio + text(`{"field":"变动","op":"lt","value":0}`, "利润同比{取整}"), ""},
		"金额缺单位":     {silentRule, ratio + text(`{"field":"变动","op":"lt","value":0}`, "负统筹{yl_tq}，同比{取整}%"), "要求带出单位"},
		"金额算式缺单位":   {silentRule, ratio + text(`{"field":"变动","op":"lt","value":0}`, "负统筹{round(abs({yl_tq}), 0)}"), "要求带出单位"},
		"金额有单位":     {silentRule, ratio + text(`{"field":"变动","op":"lt","value":0}`, "负统筹{yl_tq}万元，同比{取整}%"), ""},
		"规则未要求金额单位": {plainRule, ratio + text(`{"field":"变动","op":"lt","value":0}`, "得分{yl_tq}，同比{取整}%"), ""},
		"文字字段":      {silentRule, ratio + text(`{"field":"变动","op":"lt","value":0}`, "对象{entity_name}，同比{取整}%"), ""},
		"元换算为分":     {plainRule, `{"op":"derive","field":"分","expr":"{yl_sj} * 100","ruleRef":"L1"}` + text(`{"field":"分","op":"lt","value":0}`, "合计{分}"), ""},
		"比率之差":      {plainRule + "降幅按百分点计。", `{"op":"derive","field":"降幅","expr":"({yl_tq} - {yl_sj}) * 100","ruleRef":"L1"}` + text(`{"field":"降幅","op":"gt","value":0}`, "毛利率↓{降幅}"), "是百分数"},
		"整段引用":      {plainRule, ratio + text(`{"field":"变动","op":"lt","value":0}`, "{取整}"), ""},
	} {
		p, err := executeMCPProcess("p1", profitInput(), mcpProcessDatasetArgs{Dataset: "d1", Name: "判定", Steps: parseSteps(t, tc.steps)})
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		got := strings.Join(verdictProblems([]*processedDataset{p}, []logicCardRef{{ID: "L1", Card: engine.RuleCard{Instruction: tc.rule}}}, nil), "\n")
		if tc.want == "" && got != "" || !strings.Contains(got, tc.want) {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// TestVerdictProblemsFollowJoins 取整与百分数的性质随汇总、关联带到后面的结果。
func TestVerdictProblemsFollowJoins(t *testing.T) {
	processSocket(t)
	cards := []logicCardRef{{ID: "L1", Card: engine.RuleCard{Instruction: "同比小于 0 时输出文案。"}}}
	first, err := executeMCPProcess("p1", profitInput(), mcpProcessDatasetArgs{Dataset: "d1", Name: "基础", Steps: parseSteps(t,
		`{"op":"derive","field":"取整","expr":"round(growth({yl_sj}, {yl_tq}), 0)"},{"op":"aggregate","groupBy":["entity"],"metrics":[{"op":"max","field":"取整","alias":"同比"}]}`)})
	if err != nil {
		t.Fatal(err)
	}
	resolve := func(string) (conclusionDatasetInput, bool) { return first.asInput(), true }
	second, err := executeProcessPlan("p2", profitInput(), mcpProcessDatasetArgs{Dataset: "d1", Name: "判定", Steps: parseSteps(t,
		`{"op":"join","with":"p1","prefix":"基_","on":[{"left":"entity","right":"entity"}]},{"op":"derive","field":"文案","ruleRef":"L1","cases":[{"when":[{"field":"基_同比","op":"lt","value":0}],"value":"同比{基_同比}"}]}`)}, resolve, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(verdictProblems([]*processedDataset{first, second}, cards, nil), "\n")
	if !strings.Contains(got, "取整后的「基_同比」") || !strings.Contains(got, "是百分数") {
		t.Fatalf("%q", got)
	}
}

// TestVerdictProblemsReportAll 一句文案中的多处问题一次报齐，互斥分支的重复问题只报一次。
func TestVerdictProblemsReportAll(t *testing.T) {
	processSocket(t)
	p, err := executeMCPProcess("p1", profitInput(), mcpProcessDatasetArgs{Dataset: "d1", Name: "判定", Steps: parseSteps(t,
		`{"op":"derive","field":"变动","expr":"round(growth({yl_sj}, {yl_tq}), 0)"},{"op":"derive","field":"文案","ruleRef":"L1","cases":[{"when":[{"field":"变动","op":"lt","value":0}],"value":"同比{变动}"},{"when":[{"field":"变动","op":"gt","value":0}],"value":"负统筹{yl_tq}，同比{变动}"}]}`)})
	if err != nil {
		t.Fatal(err)
	}
	if got := verdictProblems([]*processedDataset{p}, []logicCardRef{{ID: "L1", Card: engine.RuleCard{Instruction: "同比小于 0 时输出，金额单位随值带出。"}}}, nil); len(got) != 3 {
		t.Fatalf("%q", got)
	}
}

// TestVerdictProblemsFindDeadJoins 关联一行也不匹配时要求改键，对方本来没有数据或有匹配时不报告；文字 null 同样指出。
func TestVerdictProblemsFindDeadJoins(t *testing.T) {
	processSocket(t)
	other := profitInput()
	other.ID, other.Name = "d2", "费用"
	for i := range other.Rows {
		other.Rows[i]["entity_name"] = fmt.Sprint("费用", i)
	}
	run := func(keys string, right conclusionDatasetInput) string {
		p, err := executeProcessPlan("p1", profitInput(), mcpProcessDatasetArgs{Dataset: "d1", Name: "合并", Steps: parseSteps(t,
			`{"op":"join","with":"d2","prefix":"费用_","on":[`+keys+`]},{"op":"derive","field":"文案","cases":[{"when":[{"field":"费用_yl_sj","op":"lt","value":0}],"value":"亏损"}],"default":"null"}`)},
			func(string) (conclusionDatasetInput, bool) { return right, true }, nil)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(verdictProblems([]*processedDataset{p}, nil, []conclusionDatasetInput{right}), "\n")
	}
	const code, name = `{"left":"entity"}`, `{"left":"entity_name"}`
	if got := run(code+","+name, other); !strings.Contains(got, "「entity、entity_name」关联，3 行没有一行匹配") || !strings.Contains(got, "文字 null") {
		t.Errorf("%q", got)
	}
	if got := run(code, other); strings.Contains(got, "没有一行匹配") {
		t.Errorf("%q", got)
	}
	other.Rows = nil
	if got := run(code, other); strings.Contains(got, "没有一行匹配") {
		t.Errorf("%q", got)
	}
}

// TestVerdictProblemsFindMisappliedMetric 甲指标的计算套用到乙指标的数据集时退回；用对数据集、标签列与只差范围的数据集不受影响。
func TestVerdictProblemsFindMisappliedMetric(t *testing.T) {
	processSocket(t)
	cost, material, abroad := profitInput(), profitInput(), profitInput()
	cost.ID, cost.Name = "d1", "费用率-国内"
	material.ID, material.Name = "d2", "材料毛利率-国内"
	abroad.ID, abroad.Name = "d3", "费用率-海外"
	inputs := []conclusionDatasetInput{cost, material, abroad}
	cards := []logicCardRef{{ID: "L1", Datasets: []string{"d1", "d2", "d3"}, Card: engine.RuleCard{Instruction: "费用率降幅大于 2 且材料毛利率未改善时输出文案。"}}}
	drop := `{"op":"derive","ruleRef":"L1","field":"费用率降幅","expr":"{yl_tq} - {yl_sj}"}`
	for name, tc := range map[string]struct {
		in    conclusionDatasetInput
		steps string
		want  string
	}{
		"套错指标":  {material, drop, "应取自「费用率-国内」"},
		"条件套错":  {cost, `{"op":"derive","ruleRef":"L1","field":"材料毛利率未改善","cases":[{"when":[{"expr":"{yl_sj} <= {yl_tq}"}],"value":"是"}],"default":"否"}`, "应取自「材料毛利率-国内」"},
		"用对国内":  {cost, drop, ""},
		"用对海外":  {abroad, drop, ""},
		"通用名称":  {material, `{"op":"derive","ruleRef":"L1","field":"降幅","expr":"{yl_tq} - {yl_sj}"}`, ""},
		"占比同名":  {material, `{"op":"derive","ruleRef":"L1","field":"材料毛利率与费用率之差","expr":"{yl_tq} - {yl_sj}"}`, ""},
		"常量标签":  {material, `{"op":"derive","ruleRef":"L1","field":"费用率键","expr":"1"}`, ""},
		"未标注规则": {material, `{"op":"derive","field":"费用率降幅","expr":"{yl_tq} - {yl_sj}"}`, ""},
	} {
		p, err := executeMCPProcess("p1", tc.in, mcpProcessDatasetArgs{Dataset: tc.in.ID, Name: "判定", Steps: parseSteps(t, tc.steps)})
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		got := strings.Join(verdictProblems([]*processedDataset{p}, cards, inputs), "\n")
		if tc.want == "" && got != "" || !strings.Contains(got, tc.want) {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// TestRuleWordingInTables 表格中的「无提示」与「不输出…提示」同样是规则内部表述，业务描述不受影响。
func TestRuleWordingInTables(t *testing.T) {
	for text, want := range map[string]bool{"无提示": true, "未超过 2 个百分点，不输出持续性提示": true, "系统无提示音": false, "费用率上升 1.7 个百分点": false} {
		if got := ruleWordingPattern.MatchString(text); got != want {
			t.Errorf("%s: %v", text, got)
		}
	}
}

// TestPlanRejectsRoundedVerdict 编排提交含取整判断的步骤时不通过，改正后通过。
func TestPlanRejectsRoundedVerdict(t *testing.T) {
	processSocket(t)
	step := func(field string) string {
		return `{"name":"高额判定","input":"按月合计","datasets":["k1"],"steps":[{"op":"derive","ruleRef":"L2","field":"整数","expr":"round({合计}, 0)"},{"op":"derive","ruleRef":"L2","field":"等级","cases":[{"when":[{"field":"` + field + `","op":"gt","value":20}],"value":"高额"}],"default":"正常"}]}`
	}
	h := newProcessingPlanHandler(newRuleConfigMCPHandler(planJob(2)))
	if out, _ := runPlan(h, planTotals, step("整数")); out["status"] != "failed" || len(out["outputIssues"].([]string)) != 1 {
		t.Fatalf("%v", out)
	}
	if out, _ := runPlan(h, step("合计")); out["status"] != "passed" {
		t.Fatalf("%v", out)
	}
}

// disprovedCase 是断言把数据集范围写成名称列取值的润色结果，以及相应的核验提示。
func disprovedCase() (engine.RuleOptimization, verificationReport, map[string]optimizationDataset) {
	cond := func(v string) []engine.AssertionCondition {
		return []engine.AssertionCondition{{Field: "entity_name", Op: "eq", Value: v}}
	}
	saved := engine.RuleOptimization{LogicCards: []engine.RuleCard{{Title: "毛利率", Instruction: "仅对国内判定",
		Assertions: []engine.RuleAssertion{
			{ID: "a1", Kind: engine.AssertionRowsMatch, DatasetID: "ds", Description: "只含国内", Conditions: cond("国内")},
			{ID: "a2", Kind: engine.AssertionCovers, DatasetID: "ds", Description: "国内必须纳入", Conditions: cond("国内")},
			{ID: "a3", Kind: engine.AssertionRowsMatch, DatasetID: "other", Description: "其他数据集", Conditions: cond("国内")}},
		Statements: []engine.StatementAssertion{
			{ID: "s1", Kind: engine.StatementKind, DatasetID: "ds", Description: "输出降幅", Objects: []engine.StatementObject{{Name: "国内", Conditions: cond("国内")}}},
			{ID: "s2", Kind: engine.StatementKind, DatasetID: "ds", Description: "整份数据", Objects: []engine.StatementObject{{Name: "国内"}}}}}}}
	report := verificationReport{Warnings: []verificationIssue{
		{Code: "ASSERTION_UNSATISFIABLE", RuleRef: "L1", Assertion: "a1", Message: "规则 L1 断言 a1「只含国内」的条件一行都不满足：字段「entity_name」的实际取值是 销售毛利率。这多半是写错了"},
		{Code: "STATEMENT_UNCHECKED", RuleRef: "L1", Assertion: "s1", Message: "规则 L1 表述断言 s1「输出降幅」无法检查：" + locatorMissed + "（entity_name eq 国内）"},
	}}
	return saved, report, map[string]optimizationDataset{"ds": {Name: "销售毛利率-国内", Fields: []optimizationField{{Field: "entity_name"}}}}
}

// TestDisprovedChecks 预览证实失效的条件从基线与新结果中去掉，实际取值写进数据集说明。
func TestDisprovedChecks(t *testing.T) {
	saved, report, fields := disprovedCase()
	set := collectDisproved(saved, report, fields)
	got := set.strip(saved)
	card := got.LogicCards[0]
	if len(card.Assertions) != 1 || card.Assertions[0].ID != "a3" || len(card.Statements) != 1 || card.Statements[0].ID != "s2" || card.Instruction != "仅对国内判定" {
		t.Fatalf("%+v", card)
	}
	if len(saved.LogicCards[0].Assertions) != 3 || len(saved.LogicCards[0].Statements) != 2 {
		t.Fatal("不能改动已保存的润色")
	}
	notes := strings.Join(set.annotate(fields)["ds"].DataNotes, "\n")
	if !strings.Contains(notes, "实际取值是 销售毛利率") || !strings.Contains(notes, "没有找到任何对象") || fields["ds"].DataNotes != nil {
		t.Fatalf("%q", notes)
	}
	raw, _ := json.Marshal(polishBaseline(got))
	if strings.Contains(string(raw), "只含国内") {
		t.Fatalf("%s", raw)
	}
}

// TestDisprovedChecksKeepsSoundOnes 登记过的取值、引用入参的条件，以及已改写的断言都不受旧预览影响。
func TestDisprovedChecksKeepsSoundOnes(t *testing.T) {
	saved, report, fields := disprovedCase()
	known := map[string]optimizationDataset{"ds": {Fields: []optimizationField{{Field: "entity_name", SampleValues: []string{"国内", "海外"}}}}}
	if set := collectDisproved(saved, report, known); len(set.conditions) != 0 {
		t.Errorf("登记过的取值只是本期没有数据：%v", set.conditions)
	}
	saved.LogicCards[0].Assertions[0].Conditions[0].Value = "{param:BU}"
	if set := collectDisproved(saved, report, fields); len(set.conditions) != 0 {
		t.Errorf("入参条件随请求变化：%v", set.conditions)
	}
	saved, _, _ = disprovedCase()
	saved.LogicCards[0].Assertions[0].Description = "已改写"
	if set := collectDisproved(saved, report, fields); len(set.conditions) != 0 {
		t.Errorf("旧预览不适用于改写后的断言：%v", set.conditions)
	}
}

// TestSilentGaps 规则要求零文字的缺口不写进结论，其余缺口照常说明。
func TestSilentGaps(t *testing.T) {
	gap := design.Gap{Basis: "费用率优化{X}%但需关注持续性｜利润增量主要来自市场费用降低，需关注其持续性", Reason: "没有市场费用金额字段，该分支不计算。"}
	handler := func(rule, text string) *ruleConfigMCPHandler {
		job := planJob(2)
		job.design = text
		job.optimization.LogicCards[0].Instruction = rule
		h := newRuleConfigMCPHandler(job)
		h.design = &design.Design{Unmet: []design.Gap{gap}}
		return h
	}
	const wording = "市场费用降低时输出「利润增量主要来自市场费用降低，需关注其持续性」。"
	sections := func() *topicConclusionReport {
		return &topicConclusionReport{Sections: []topicConclusionBlock{
			{Layout: "paragraphs", Items: []string{"【国内】销售毛利率↓5%", "国内市场费用下降，缺少明细但费用率为 26%"}},
			{Heading: "数据缺口", Layout: "paragraphs", Items: []string{"归因分支需判断市场费用降低，现有数据不含市场费用金额，该分支无法核对。"}},
		}}
	}
	h := handler(wording+"未命中时零文字。", "输出判定文案")
	if silent, open := h.splitGaps(); len(silent) != 1 || len(open) != 0 {
		t.Fatalf("%v %v", silent, open)
	}
	report := sections()
	h.dropSilentGaps(report)
	if len(report.Sections) != 1 || len(report.Sections[0].Items) != 2 {
		t.Fatalf("%+v", report.Sections)
	}
	only := &topicConclusionReport{Sections: sections().Sections[1:]}
	if h.dropSilentGaps(only); len(only.Sections) != 1 {
		t.Fatal("结论不能为空")
	}
	// 设计思路要求静默时约束整个单元，规则卡片没有重复这项要求也一样。
	if silent, _ := handler(wording, "沉默原则：未命中的规则不输出任何文字").splitGaps(); len(silent) != 1 {
		t.Fatal("设计思路要求静默时不写缺口")
	}
	for name, h := range map[string]*ruleConfigMCPHandler{
		"规则没有要求静默": handler(wording, "输出判定文案"), "作者要求注明缺口": handler(wording+"未命中时零文字。", "缺少数据时注明暂缺"),
	} {
		report := sections()
		if h.dropSilentGaps(report); len(report.Sections) != 2 {
			t.Errorf("%s：缺口说明应保留", name)
		}
	}
}

// TestPlanDropsInvalidWaivers 写法无效的豁免只移除并说明，不中断执行，也不影响之后的执行；没有落实的规则仍会列出。
func TestPlanDropsInvalidWaivers(t *testing.T) {
	processSocket(t)
	h := newProcessingPlanHandler(newRuleConfigMCPHandler(planJob(4)))
	args := func(waivers string) json.RawMessage {
		return json.RawMessage(strings.TrimSuffix(planArgs(planTotals), "}") + `,"waivers":[` + waivers + `]}`)
	}
	res := h.call(t.Context(), "run_processing_plan", args(`{"ruleRef":"L99","reason":"编号写错"},{"ruleRef":"L2","datasets":["不存在"],"reason":"数据集写错"},{"ruleRef":"L2","reason":""}`))
	out := res.StructuredContent.(body)
	if res.IsError || len(out["waiverNotes"].([]string)) != 3 || len(h.waivers) != 0 {
		t.Fatalf("%v %+v", out, h.waivers)
	}
	if out["status"] != "failed" || !strings.Contains(fmt.Sprint(out["missing"]), "L2") {
		t.Fatalf("没有落实的规则须照常列出：%v", out)
	}
	if out, ok := runPlan(h, planTotals, planLevels); !ok || out["status"] != "passed" {
		t.Fatalf("改正后应能通过：%v", out)
	}
}

// TestStatementNamesSingleRow 名称写成 {字段} 且只匹配到一行时，按该行的名称核对，不要求写出占位符本身。
func TestStatementNamesSingleRow(t *testing.T) {
	in := conclusionDatasetInput{ID: "d1", Dataset: "income", Name: "收入", Columns: []engine.Column{{Field: "entityName", Type: "string"}, {Field: "ylTb", Type: "decimal"}},
		Rows: []body{{"entityName": "制冷", "ylTb": json.Number("-9")}}}
	cards := []logicCardRef{{ID: "L1", Datasets: []string{"d1"}, StatementSource: "polish", Statements: []engine.StatementAssertion{{ID: "s1", Kind: engine.StatementKind, DatasetID: "d1",
		Description: "负增长产业写降幅", Objects: []engine.StatementObject{{Name: "{entityName}"}}, Values: []engine.StatementValue{{Label: "降幅", Expr: "{ylTb}", Unit: "%", Signed: true}}}}}}
	for text, want := range map[string]int{"国内：制冷-9%": 0, "国内：制冷-5%": 1} {
		sc := &statementScope{inputs: map[string]conclusionDatasetInput{"d1": in}}
		_, failures, _ := checkConclusionStatements(cards, sc, &topicConclusionReport{Sections: []topicConclusionBlock{{Layout: "paragraphs", Items: []string{text}}}})
		if len(failures) != want || strings.Contains(fmt.Sprint(failures), "{entityName}") {
			t.Errorf("%s: %+v", text, failures)
		}
	}
}

// TestStatementAcceptsUnscaledRatio 核对式漏乘 100 时，按百分数正确书写的结论应通过，其他数值仍退回；已换算与本来就是百分数的照原值核对。
func TestStatementAcceptsUnscaledRatio(t *testing.T) {
	for name, tc := range map[string]struct {
		tb, expr, text string
		failures       int
	}{
		"取整后正确":  {"-0.0544", "round(abs({ylTb}), 0)", "国内毛利率↓5%", 0},
		"两位小数":   {"-0.0544", "abs({ylTb})", "国内毛利率↓5.44%", 0},
		"数值错误":   {"-0.0544", "round(abs({ylTb}), 0)", "国内毛利率↓8%", 1},
		"已乘 100": {"-0.0544", "round(abs({ylTb}) * 100, 0)", "国内毛利率↓5%", 0},
		"已乘仍写错":  {"-0.0544", "round(abs({ylTb}) * 100, 0)", "国内毛利率↓0%", 1},
		"本来是百分数": {"-5.44", "round(abs({ylTb}), 0)", "国内毛利率↓544%", 1},
	} {
		in := conclusionDatasetInput{ID: "d1", Dataset: "margin", Name: "毛利率", Columns: []engine.Column{{Field: "entityName", Type: "string"}, {Field: "ylTb", Type: "decimal"}},
			Rows: []body{{"entityName": "国内", "ylTb": json.Number(tc.tb)}}}
		cards := []logicCardRef{{ID: "L1", Datasets: []string{"d1"}, StatementSource: "polish", Statements: []engine.StatementAssertion{{ID: "s1", Kind: engine.StatementKind, DatasetID: "d1",
			Description: "降幅", Objects: []engine.StatementObject{{Name: "国内"}}, Values: []engine.StatementValue{{Label: "降幅", Expr: tc.expr, Unit: "%"}}}}}}
		_, failures, _ := checkConclusionStatements(cards, &statementScope{inputs: map[string]conclusionDatasetInput{"d1": in}}, &topicConclusionReport{Sections: []topicConclusionBlock{{Layout: "paragraphs", Items: []string{tc.text}}}})
		if len(failures) != tc.failures || name == "数值错误" && !strings.Contains(fmt.Sprint(failures), "5.44%") {
			t.Errorf("%s: %+v", name, failures)
		}
	}
}

// TestSignedArrow 箭头后的数值须取绝对值：设计时指出，结论中仍出现的「↓-」由平台改正。
func TestSignedArrow(t *testing.T) {
	step := func(up, down string) processedStepLog {
		return processedStepLog{Op: "derive", Detail: body{"field": "文案", "cases": []body{{"value": up}, {"value": down}}, "default": ""}}
	}
	derived := func(expr string) processedStepLog {
		return processedStepLog{Op: "derive", Detail: body{"field": "同比", "expr": expr}}
	}
	for name, tc := range map[string]struct {
		expr, up, down, shown, want string
	}{
		"两个方向用同一数值": {"round({ylTb} * 100, 2)", "毛利率↑{同比}%", "毛利率↓{同比}%", "毛利率↑3%", "同比"},
		"已取绝对值":     {"abs(round({ylTb} * 100, 2))", "毛利率↑{同比}%", "毛利率↓{同比}%", "毛利率↓3%", ""},
		"结果出现负号":    {"round({ylTb} * 100, 2)", "", "毛利率↓{同比}%", "毛利率↓-3%", "同比"},
		"差额本来为正":    {"({ylTq} - {ylSj}) * 100", "", "毛利率↓{同比}%", "毛利率↓3%", ""},
		"没有箭头":      {"round({ylTb} * 100, 2)", "", "利润同比{同比}%", "利润同比-3%", ""},
	} {
		p := &processedDataset{Steps: []processedStepLog{derived(tc.expr)}, Rows: []body{{"文案": tc.shown}}}
		if got := signedArrow(step(tc.up, tc.down), p); got != tc.want {
			t.Errorf("%s: %q", name, got)
		}
	}
	report := &topicConclusionReport{Sections: []topicConclusionBlock{{Layout: "paragraphs", Items: []string{"毛利率↓-1.95%，费用率↓<strong>-2%</strong>，利润同比-3%，收入↑-1%"}}}}
	tidyAmounts(report, &numberLedger{}, amountStyle{})
	if got := report.Sections[0].Items[0]; got != "毛利率↓1.95%，费用率↓<strong>2%</strong>，利润同比-3%，收入↑-1%" {
		t.Fatal(got)
	}
}

// TestStatementKeywordNamesOtherObject 关键词中含有其他规则的对象名时，不在该处切断句子；数值写错的仍退回，其他对象的句子也不借用。
func TestStatementKeywordNamesOtherObject(t *testing.T) {
	row := func(id, name, tb string) conclusionDatasetInput {
		return conclusionDatasetInput{ID: id, Dataset: id, Name: id, Columns: []engine.Column{{Field: "entityName", Type: "string"}, {Field: "ylTb", Type: "decimal"}},
			Rows: []body{{"entityName": name, "ylTb": json.Number(tb)}}}
	}
	inputs := map[string]conclusionDatasetInput{"all": row("all", "智家定制", "-0.03"), "home": row("home", "智家定制", "-0.09"), "margin": row("margin", "销售毛利率", "-0.02")}
	value := func(ds, label string) engine.StatementValue {
		return engine.StatementValue{DatasetID: ds, Label: label, Expr: "round({ylTb} * 100, 0)", Unit: "%", Signed: true}
	}
	cards := []logicCardRef{
		{ID: "L1", Datasets: []string{"all", "home"}, StatementSource: "polish", Statements: []engine.StatementAssertion{{ID: "s1", Kind: engine.StatementKind, DatasetID: "all", Description: "总评",
			Objects: []engine.StatementObject{{Name: "智家定制"}}, Keywords: []string{"收入", "其中国内"}, Values: []engine.StatementValue{value("", "全球"), value("home", "国内")}}}},
		{ID: "L4", Datasets: []string{"margin"}, StatementSource: "polish", Statements: []engine.StatementAssertion{{ID: "s1", Kind: engine.StatementKind, DatasetID: "margin", Description: "毛利率",
			Objects: []engine.StatementObject{{Name: "国内"}}, Keywords: []string{"毛利率"}}}},
	}
	for name, tc := range map[string]struct {
		text     string
		failures int
	}{
		"写法正确":    {"智家定制收入-3%，其中国内-9%", 0},
		"国内数值写错":  {"智家定制收入-3%，其中国内-5%", 1},
		"没有写其中国内": {"智家定制收入-3%；国内-9%", 1},
	} {
		_, failures, _ := checkConclusionStatements(cards, &statementScope{inputs: inputs}, &topicConclusionReport{Sections: []topicConclusionBlock{{Layout: "paragraphs", Items: []string{tc.text, "国内毛利率下降"}}}})
		if len(failures) != tc.failures {
			t.Errorf("%s: %+v", name, failures)
		}
	}
}

// TestSilentGapsWithoutRecord 编排没有登记缺口时，撰写者自行加上的数据不足说明也要删去；有数值的句子与不谈数据的结论保留。
func TestSilentGapsWithoutRecord(t *testing.T) {
	handler := func(rule, text string) *ruleConfigMCPHandler {
		job := planJob(2)
		job.design = text
		job.optimization.LogicCards[0].Instruction = rule
		h := newRuleConfigMCPHandler(job)
		h.design = &design.Design{}
		return h
	}
	const rule = "市场费用降低时输出「利润增量主要来自市场费用降低，需关注其持续性」。"
	const note = `<span class="muted">费用率分支中「利润增量主要来自市场费用降低」一项，因现有数据不含市场费用，暂无法判定。</span>`
	const mixed = "海外：收入同比-3%；大区明细当前无符合要求的记录，海外收入结构无法进一步下钻。"
	for name, tc := range map[string]struct {
		h    *ruleConfigMCPHandler
		want []string
	}{
		"规则要求静默": {handler(rule+"未命中时零文字。", "输出判定文案"), []string{"毛利率↓5%", mixed, "华东无法达成目标"}},
		"整个单元静默": {handler(rule, "未命中的规则不输出任何文字"), []string{"毛利率↓5%", "海外：收入同比-3%", "华东无法达成目标"}},
		"没有要求静默": {handler(rule, "输出判定文案"), []string{"毛利率↓5%", note, mixed, "华东无法达成目标"}},
	} {
		report := &topicConclusionReport{Sections: []topicConclusionBlock{{Layout: "bullets", Items: []string{"毛利率↓5%", note, mixed, "华东无法达成目标"}}}}
		if tc.h.dropSilentGaps(report); !slices.Equal(report.Sections[0].Items, tc.want) {
			t.Errorf("%s: %q", name, report.Sections[0].Items)
		}
	}
}

// TestNoEmptyBrackets 去掉对象名后不留下空括号作关键词；早先留下的不要求写出，结论中的空括号去掉。
func TestNoEmptyBrackets(t *testing.T) {
	merged := engine.MergeObjectStatements([]engine.StatementAssertion{{Kind: engine.StatementKind, DatasetID: "d1", Description: "写【国内】降幅",
		Objects: []engine.StatementObject{{Name: "国内"}}, Keywords: []string{"【国内】", "毛利率↓"}}})
	if got := merged[0].Keywords; !slices.Equal(got, []string{"毛利率↓"}) {
		t.Fatalf("%q", got)
	}
	in := conclusionDatasetInput{ID: "d1", Dataset: "d1", Name: "毛利率", Columns: []engine.Column{{Field: "name", Type: "string"}}, Rows: []body{{"name": "国内"}}}
	cards := []logicCardRef{{ID: "L1", Datasets: []string{"d1"}, StatementSource: "polish", Statements: []engine.StatementAssertion{{ID: "s1", Kind: engine.StatementKind, DatasetID: "d1",
		Description: "降幅", Objects: []engine.StatementObject{{Name: "国内"}}, Keywords: []string{"【】", "毛利率↓"}}}}}
	report := &topicConclusionReport{Sections: []topicConclusionBlock{{Layout: "bullets", Items: []string{"【国内】【】毛利率↓5%"}}}}
	tidyAmounts(report, &numberLedger{}, amountStyle{})
	if got := report.Sections[0].Items[0]; got != "【国内】毛利率↓5%" {
		t.Fatal(got)
	}
	if _, failures, _ := checkConclusionStatements(cards, &statementScope{inputs: map[string]conclusionDatasetInput{"d1": in}}, report); len(failures) != 0 {
		t.Fatalf("%+v", failures)
	}
}

// TestSplitCoverage 同一批源行分成互不重叠的几份再合并，不算漏行；真正遗漏、只用全量合计作分母、或没有合并时仍判为遗漏。
func TestSplitCoverage(t *testing.T) {
	src := conclusionDatasetInput{ID: "d1", Rows: []body{{"n": "a"}, {"n": "b"}, {"n": "c"}}}
	join := func(with string) []processedStepLog {
		return []processedStepLog{{Op: "join", Detail: body{"with": with}}}
	}
	part := func(id, input string, steps []processedStepLog, rows ...int) *processedDataset {
		return &processedDataset{ID: id, Input: input, Source: "d1", Steps: steps, Lineage: [][]int{rows}, InputSource: []int{1, 2, 3}}
	}
	covers := engine.RuleAssertion{ID: "a1", Kind: engine.AssertionCovers}
	for name, tc := range map[string]struct {
		all  []*processedDataset
		want bool
	}{
		"分开后合并":    {[]*processedDataset{part("p1", "d1", nil, 1, 2), part("p2", "d1", nil, 3), part("p3", "p1", join("p2"), 1, 2, 3)}, true},
		"合起来仍漏一行":  {[]*processedDataset{part("p1", "d1", nil, 1), part("p2", "d1", nil, 3), part("p3", "p1", join("p2"), 1, 3)}, false},
		"全量只是分母":   {[]*processedDataset{part("p1", "d1", nil, 1, 2), part("p2", "d1", nil, 1, 2, 3), part("p3", "p1", join("p2"), 1, 2, 3)}, false},
		"关联没有匹配":   {[]*processedDataset{part("p1", "d1", nil, 1, 2), part("p2", "d1", nil, 3), part("p3", "p1", join("p2"), 1, 2)}, false},
		"两份各自没有合并": {[]*processedDataset{part("p1", "d1", nil, 1, 2), part("p2", "d1", nil, 3)}, false},
	} {
		byID := map[string]*processedDataset{}
		for _, p := range tc.all {
			byID[p.ID] = p
		}
		if evaluateAssertionWithin(covers, src, tc.all[0], nil).Status != assertionFailed {
			t.Fatalf("%s: 单独一份应判为遗漏", name)
		}
		if got := splitCoverage(covers, src, tc.all[0], tc.all, byID, nil); (got != "") != tc.want {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// TestGrowthAmountIsNotRate 只做加减的「同比增量」是金额，数值再大也不提示增幅异常；相除得到的同比仍提示。
func TestGrowthAmountIsNotRate(t *testing.T) {
	for expr, want := range map[string]int{"{并购区增量} + {海尔海外增量}": 0, "{本期} - {同期}": 0, "({本期} - {同期}) / {同期} * 100": 1, "pct({本期}, {同期})": 1} {
		p := &processedDataset{ID: "p1", Rows: []body{{"利润同比增量": json.Number("19900")}}}
		report := &verificationReport{}
		checkGrowthRange(p, processedStepLog{Detail: body{"field": "利润同比增量", "expr": expr}}, report)
		if len(report.Warnings) != want {
			t.Errorf("%s: %+v", expr, report.Warnings)
		}
	}
}

// TestRowsJoinedAfterSum 先汇总下级、再关联上级行的结果没有重复计数，分开的各份也没有漏行；真正把上级与下级相加、
// 或下级漏取时仍须报出。
func TestRowsJoinedAfterSum(t *testing.T) {
	processSocket(t)
	src := conclusionDatasetInput{ID: "d1", Dataset: "d1", Name: "海外利润", Columns: []engine.Column{{Field: "编码", Type: "string"}, {Field: "上级编码", Label: "parentId", Type: "string"}, {Field: "名称", Type: "string"}, {Field: "增量", Type: "decimal"}},
		Rows: []body{{"编码": "C01", "上级编码": nil, "名称": "海外", "增量": json.Number("11000")}, {"编码": "C0101", "上级编码": "C01", "名称": "欧白", "增量": json.Number("2000")}, {"编码": "C0102", "上级编码": "C01", "名称": "GEA", "增量": json.Number("2500")}}}
	card := engine.RuleCard{Title: "利润拆分", Instruction: "海外利润增量拆分", RuleDatasetScope: engine.RuleDatasetScope{DatasetIDs: []string{"d1"}},
		Assertions: []engine.RuleAssertion{{ID: "a1", Kind: engine.AssertionCovers, DatasetID: "d1", Description: "全部行纳入"}}}
	sum := func(filter string) string {
		return filter + `{"op":"aggregate","ruleRef":"L1","groupBy":[],"metrics":[{"op":"sum","field":"增量","alias":"区域增量"}]},{"op":"derive","ruleRef":"L1","field":"键","expr":"1"},{"op":"join","ruleRef":"L1","with":"p1","on":[{"left":"键"}],"fields":["根行增量"]}`
	}
	root := `{"op":"filter","ruleRef":"L1","conditions":[{"field":"编码","op":"eq","value":"C01"}]},{"op":"aggregate","ruleRef":"L1","groupBy":[],"metrics":[{"op":"max","field":"增量","alias":"根行增量"}]},{"op":"derive","ruleRef":"L1","field":"键","expr":"1"}`
	for name, tc := range map[string]struct{ second, code string }{
		"分开汇总后关联": {sum(`{"op":"filter","ruleRef":"L1","conditions":[{"field":"名称","op":"in","value":["欧白","GEA"]}]},`), ""},
		"上级与下级相加": {sum(""), invariantHierarchy},
		"下级漏了一个":  {sum(`{"op":"filter","ruleRef":"L1","conditions":[{"field":"名称","op":"eq","value":"欧白"}]},`), "ASSERTION_FAILED"},
	} {
		opt := engine.RuleOptimization{LogicCards: []engine.RuleCard{card}}
		h := newRuleConfigMCPHandler(&unitAnalysisJob{title: "单元", optimization: &opt, inputs: []conclusionDatasetInput{src}, ids: map[string]string{"d1": "d1"}})
		process(t, h, mcpProcessDatasetArgs{Dataset: "d1", Name: "根行", Steps: processSteps(t, root)})
		process(t, h, mcpProcessDatasetArgs{Dataset: "d1", Name: "拆分", Steps: processSteps(t, tc.second)})
		raw, _ := json.Marshal(h.runVerification().Failures)
		if tc.code == "" && string(raw) != "null" && string(raw) != "[]" || !strings.Contains(string(raw), tc.code) {
			t.Errorf("%s: %s", name, raw)
		}
	}
}

// TestQuotedLists 被整体加上引号的数组照常读取，内容与直接写数组相同；不是有效数组的文字保持原样。
func TestQuotedLists(t *testing.T) {
	quoted := `{"recipes":"[{\"name\":\"甲\",\"steps\":\"[{\\\"op\\\":\\\"limit\\\",\\\"count\\\":10000000000000001}]\"}]","outputs":"不是数组"}`
	var got struct {
		Recipes []struct {
			Name  string `json:"name"`
			Steps []body `json:"steps"`
		} `json:"recipes"`
		Outputs string `json:"outputs"`
	}
	if err := decodeNumbers(unquoteLists([]byte(quoted), "recipes", "steps", "outputs"), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Recipes) != 1 || got.Recipes[0].Name != "甲" || fmt.Sprint(got.Recipes[0].Steps[0]["count"]) != "10000000000000001" || got.Outputs != "不是数组" {
		t.Fatalf("%+v", got)
	}
	plain := []byte(`{"recipes":[{"name":"[1]"}]}`)
	if string(unquoteLists(plain, "recipes")) != string(plain) {
		t.Fatal("没有加引号的参数不应改动")
	}
}

// TestGroupedHierarchy 上级与下级分在不同组、再转成不同列时没有相加；分在同一组时仍判为重复计数。
func TestGroupedHierarchy(t *testing.T) {
	processSocket(t)
	src := conclusionDatasetInput{ID: "d1", Dataset: "d1", Name: "海外利润", Columns: []engine.Column{{Field: "编码", Type: "string"}, {Field: "上级编码", Label: "parentId", Type: "string"}, {Field: "增量", Type: "decimal"}},
		Rows: []body{{"编码": "C01", "上级编码": nil, "增量": json.Number("11000")}, {"编码": "C0101", "上级编码": "C01", "增量": json.Number("2000")}, {"编码": "C0102", "上级编码": "C01", "增量": json.Number("2500")}}}
	for root, want := range map[string]bool{"根行": false, "区域": true} {
		steps := `{"op":"derive","field":"分组","cases":[{"when":[{"field":"编码","op":"eq","value":"C01"}],"value":"` + root + `"}],"default":"区域"},` +
			`{"op":"aggregate","groupBy":["分组"],"metrics":[{"op":"sum","field":"增量","alias":"增量"}]},{"op":"derive","field":"键","expr":"1"},` +
			`{"op":"pivot","groupBy":["键"],"field":"分组","metrics":[{"op":"sum","field":"增量"}]}`
		got, err, _ := processOnce(t, processSocket(t), src, mcpProcessDatasetArgs{Dataset: "d1", Steps: processSteps(t, steps)}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if found := checkHierarchy(got, src, &verificationReport{}); found != want {
			t.Errorf("%s: %v", root, found)
		}
	}
}

// TestDeclaredCoverage 自己声明的全部纳入：辅助结果只提供名称时看最终结果；提供数值、最终结果没有取全、
// 或断言来自规则整理时，仍按遗漏处理。
func TestDeclaredCoverage(t *testing.T) {
	src := conclusionDatasetInput{ID: "d1", Columns: []engine.Column{{Field: "n", Type: "string"}}, Rows: []body{{"n": "a"}, {"n": "b"}, {"n": "c"}}}
	helper := &processedDataset{ID: "p1", Input: "d1", Source: "d1", Role: roleIntermediate, Lineage: [][]int{{1, 2}}, InputSource: []int{1, 2, 3}, Rows: []body{{"名称": "甲", "合计": json.Number("5")}}}
	final := func(used string, first ...processedStepLog) *processedDataset {
		return &processedDataset{ID: "p2", Input: "d1", Source: "d1", Role: roleOutput, Steps: append(first, processedStepLog{Op: "aggregate", Detail: body{}},
			processedStepLog{Op: "join", Detail: body{"with": "p1", "fields": map[string]string{"名称": "辅_名称", "合计": "辅_合计"}}},
			processedStepLog{Op: "derive", Detail: body{"field": "文案", "expr": "{" + used + "}"}})}
	}
	partial := processedStepLog{Op: "filter", Detail: body{"match": "all", "conditions": []body{{"field": "n", "op": "ne", "value": "c"}}}}
	covers := engine.RuleAssertion{ID: "x1", Kind: engine.AssertionCovers}
	for name, tc := range map[string]struct {
		source string
		final  *processedDataset
		want   bool
	}{
		"只取名称":    {"agent", final("辅_名称"), true},
		"用到数值":    {"agent", final("辅_合计"), false},
		"最终没有取全":  {"agent", final("辅_名称", partial), false},
		"规则整理的断言": {"polish", final("辅_名称"), false},
	} {
		if got := declaredCoverage(logicCardRef{ID: "L1", AssertionSource: tc.source}, covers, src, helper, []*processedDataset{helper, tc.final}, nil); (got != "") != tc.want {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// TestMergedByMetric 收入与利润各自合并齐全时只提示；同一指标没有合并齐全仍是漏了合并。
func TestMergedByMetric(t *testing.T) {
	names := map[string]string{"d1": "全球收入", "d2": "全球收入-国内", "d3": "全球利润-全球", "d4": "全球利润-国内"}
	group := []string{"d1", "d2", "d3", "d4"}
	card := logicCardRef{ID: "L1", Datasets: group, Merge: [][]string{group}}
	result := func(id, source, joined string) *processedDataset {
		return &processedDataset{ID: id, Source: source, JoinedNames: map[string]string{joined: names[joined]}, Rows: []body{{"a": 1}}, Steps: []processedStepLog{{Op: "join", RuleRef: "L1", Detail: body{"with": joined}}}}
	}
	income, profit, crossed := result("p1", "d1", "d2"), result("p2", "d3", "d4"), result("p3", "d1", "d4")
	for name, tc := range map[string]struct {
		active []*processedDataset
		failed bool
	}{
		"各指标分别齐全": {[]*processedDataset{income, profit}, false},
		"只有收入":    {[]*processedDataset{income}, true},
		"跨指标各取一半": {[]*processedDataset{income, crossed}, true},
	} {
		report := &verificationReport{}
		checkMerged(card, tc.active, map[string]bool{}, names, report, &ruleVerification{Implementations: []string{"p1"}})
		if (len(report.Failures) > 0) != tc.failed || !tc.failed && len(report.Warnings) == 0 {
			t.Errorf("%s: %+v %+v", name, report.Failures, report.Warnings)
		}
	}
}

// TestUnlabeledItems 并列各项中只剩数值的一项要求补上名称；统一在前面说明、每个分支都有名称或本来就是名称的写法不受影响。
func TestUnlabeledItems(t *testing.T) {
	processSocket(t)
	amount := `{"op":"derive","field":"甲额","expr":"{yl_sj} - {yl_tq}","ruleRef":"L1"},`
	branch := func(positive string) string {
		return amount + `{"op":"derive","field":"乙段","ruleRef":"L1","cases":[{"when":[{"field":"甲额","op":"lt","value":0}],"value":"乙负贡献{abs({甲额})}万"},{"when":[{"field":"甲额","op":"gte","value":0}],"value":"` + positive + `"}],"default":""},`
	}
	plain := amount + `{"op":"derive","field":"乙段","ruleRef":"L1","cases":[{"when":[{"field":"甲额","op":"is_not_null"}],"value":"{round({甲额}, 0)}万"}],"default":""},`
	sentence := func(value string) string {
		return `{"op":"derive","field":"句子","ruleRef":"L1","cases":[{"when":[{"field":"甲额","op":"is_not_null"}],"value":"` + value + `"}],"default":""}`
	}
	relay := `{"op":"derive","field":"转引","ruleRef":"L1","cases":[{"when":[{"field":"甲额","op":"is_not_null"}],"value":"{乙段}"}],"default":""},`
	for name, tc := range map[string]struct{ steps, want string }{
		"只有负值分支写名称":  {branch("{round({甲额}, 0)}万") + sentence("其中甲增量{甲额}万、{乙段}、丙{甲额}万"), "「乙段」会只写出数值"},
		"逗号之后":       {branch("{round({甲额}, 0)}万") + sentence("利润增长，{乙段}"), "「乙段」会只写出数值"},
		"经另一字段转引":    {branch("{round({甲额}, 0)}万") + relay + sentence("其中甲增量{甲额}万、{转引}、丙{甲额}万"), "「转引」会只写出数值"},
		"夹在有名称的两项之间": {plain + sentence("其中甲增量{甲额}万、{乙段}、丙{甲额}万"), "「乙段」会只写出数值"},
		"算式夹在中间":     {plain + sentence("其中甲增量{甲额}万、{round({甲额}, 0)}万、丙{甲额}万"), "「算式」会只写出数值"},
		"两个分支都有名称":   {branch("乙贡献{round({甲额}, 0)}万") + sentence("其中甲增量{甲额}万、{乙段}、丙{甲额}万"), ""},
		"引用处写了名称":    {plain + sentence("其中甲增量{甲额}万、乙贡献{乙段}、丙{甲额}万"), ""},
		"前面统一说明":     {plain + sentence("甲乙丙分别为{甲额}万、{乙段}、其余{甲额}万"), ""},
		"连续列出数值":     {plain + sentence("近三期为{甲额}万、{乙段}、{乙段}"), ""},
		"列出名称":       {plain + sentence("主要由甲{甲额}万、{entity_name}、丙{甲额}万贡献"), ""},
	} {
		p, err := executeMCPProcess("p1", profitInput(), mcpProcessDatasetArgs{Dataset: "d1", Name: "判定", Steps: parseSteps(t, tc.steps)})
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		got := strings.Join(verdictProblems([]*processedDataset{p}, []logicCardRef{{ID: "L1", Card: engine.RuleCard{Instruction: "列出各项增量。"}}}, nil), "\n")
		if tc.want == "" && got != "" || !strings.Contains(got, tc.want) {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// TestSeparatedParts 上级按 0 计入、只合计下级的写法不算重复计数，接在上一份逐行结果之后、分类字段没有保留到最后时同样适用；
// 上级的金额真正计入时仍须指出。
func TestSeparatedParts(t *testing.T) {
	processSocket(t)
	src := conclusionDatasetInput{ID: "d1", Dataset: "d1", Name: "海外利润", Columns: []engine.Column{{Field: "编码", Type: "string"}, {Field: "上级编码", Label: "parentId", Type: "string"}, {Field: "增量", Type: "decimal"}},
		Rows: []body{{"编码": "C01", "上级编码": nil, "增量": json.Number("11000")}, {"编码": "C0101", "上级编码": "C01", "增量": json.Number("2000")}, {"编码": "C0102", "上级编码": "C01", "增量": json.Number("2500")}}}
	group := `{"op":"derive","field":"分组","cases":[{"when":[{"field":"编码","op":"eq","value":"C01"}],"value":"整体"}],"default":"区域"},`
	split := func(value string) string {
		return group + `{"op":"derive","field":"区域增量","cases":[{"when":[{"field":"分组","op":"eq","value":"区域"}],"value":"{增量}"}],"default":"` + value + `"}`
	}
	both := group + `{"op":"derive","field":"区域增量","cases":[{"when":[{"field":"分组","op":"eq","value":"区域"},{"field":"增量","op":"gt","value":0}],"value":"{增量}"}],"default":"0"}`
	sum := `{"op":"derive","field":"键","expr":"1"},{"op":"aggregate","groupBy":["键"],"metrics":[{"op":"sum","field":"区域增量","alias":"区域合计"}]}`
	run := func(id string, in conclusionDatasetInput, steps string) *processedDataset {
		out, err := executeMCPProcess(id, in, mcpProcessDatasetArgs{Dataset: in.ID, Name: id, Steps: parseSteps(t, steps)})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	for name, tc := range map[string]struct {
		first, second string
		want          bool
	}{
		"一次完成":        {split("0") + "," + sum, "", false},
		"接在上一份之后":     {split("0"), sum, false},
		"上一份只留下金额":    {split("0") + `,{"op":"select","fields":["区域增量"]}`, sum, false},
		"上级也计入":       {split("{增量}") + "," + sum, "", true},
		"接续时上级也计入":    {split("{增量}"), sum, true},
		"多个条件无法判断时提示": {both + "," + sum, "", true},
		"多个条件接续时取实际值": {both, sum, false},
	} {
		got := run("p1", src, tc.first)
		first := got
		if tc.second != "" {
			got = run("p2", got.asInput(), tc.second)
		}
		if found := checkHierarchy(got, src, &verificationReport{}, first); found != tc.want {
			t.Errorf("%s：%v，应为 %v", name, found, tc.want)
		}
	}
	// 从编排入口执行时，核验同样取得上一份结果的数值。
	for value, want := range map[string]bool{"0": false, "{增量}": true} {
		h := newRuleConfigMCPHandler(&unitAnalysisJob{title: "单元", inputs: []conclusionDatasetInput{src}, ids: map[string]string{"d1": "d1"}})
		process(t, h, mcpProcessDatasetArgs{Dataset: "d1", Name: "拆分", Steps: processSteps(t, split(value))})
		process(t, h, mcpProcessDatasetArgs{Dataset: "p1", Name: "合计", Steps: processSteps(t, sum)})
		raw, _ := json.Marshal([]any{h.runVerification().Failures, h.immediateInvariants(h.processed[1])})
		if strings.Contains(string(raw), invariantHierarchy) != want {
			t.Errorf("默认值 %s：%s", value, raw)
		}
	}
}
