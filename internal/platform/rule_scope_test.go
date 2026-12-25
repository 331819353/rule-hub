package platform

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// scopedRulesHandler 构造「多期快照」数据：同一统计月份在各期报表中重复出现，漏掉期次筛选就会重复累计。
// L1 筛选、L2 汇总、L3 排序分属三张规则卡片，L2 的完整性断言只描述本条规则，与真实润色结果一致。
func scopedRulesHandler(t *testing.T) *ruleConfigMCPHandler {
	t.Helper()
	text := func(name, kind string) engine.Column { return engine.Column{Field: name, Label: name, Type: kind} }
	in := conclusionDatasetInput{ID: "d1", Name: "走势", Dataset: "x", Columns: []engine.Column{text("报表", "string"), text("月份", "string"), text("收入", "decimal")}}
	for _, report := range []string{"2026-02", "2026-03"} {
		for _, r := range [][2]string{{"2026-01", "10"}, {"2026-02", "20"}, {"2026-03", "30"}} {
			if r[0] <= report {
				in.Rows = append(in.Rows, body{"报表": report, "月份": r[0], "收入": r[1]})
			}
		}
	}
	match := []engine.AssertionCondition{{Field: "报表", Op: "eq", Value: "2026-03"}}
	opt := &engine.RuleOptimization{LogicCards: []engine.RuleCard{
		{Title: "只取三月报表", Instruction: "以 2026-03 报表为准，其他期次不参与", Category: engine.CardFilter, Assertions: []engine.RuleAssertion{
			{ID: "a1", Kind: engine.AssertionRowsMatch, DatasetID: "x", Description: "只含三月报表", Conditions: match},
			{ID: "a2", Kind: engine.AssertionCovers, DatasetID: "x", Description: "三月报表全部纳入", Conditions: match}}},
		{Title: "逐月汇总", Instruction: "逐月汇总收入", Category: engine.CardCalculation, Assertions: []engine.RuleAssertion{
			{ID: "a1", Kind: engine.AssertionCovers, DatasetID: "x", Description: "每个月份都纳入"},
			{ID: "a2", Kind: engine.AssertionTotal, DatasetID: "x", Description: "收入合计", SourceField: "收入", ResultField: "收入合计"}}},
		{Title: "按月排序", Instruction: "按月份升序", Category: engine.CardDisplay},
	}}
	return newRuleConfigMCPHandler(&unitAnalysisJob{ids: map[string]string{"x": "d1"}, inputs: []conclusionDatasetInput{in}, optimization: opt, orchestrating: true})
}

const (
	scopeFilter = `{"op":"filter","ruleRef":"L1","conditions":[{"field":"报表","op":"eq","value":"2026-03"}]},`
	scopeSum    = `{"op":"aggregate","ruleRef":"L2","groupBy":["月份"],"metrics":[{"op":"sum","field":"收入","alias":"收入合计"}]},{"op":"sort","ruleRef":"L3","orderBy":[{"field":"月份"}]}`
)

// process 执行一次加工，失败即终止测试。
func (h *ruleConfigMCPHandler) process(t *testing.T, steps string) {
	t.Helper()
	if r := h.processDataset(json.RawMessage(`{"dataset":"d1","steps":[` + steps + `]}`)); r.IsError {
		t.Fatalf("%+v", r.Content)
	}
}

// issueCodes 返回未通过项的编号，便于比对。
func issueCodes(issues []verificationIssue) []string {
	var out []string
	for _, f := range issues {
		out = append(out, f.Code+":"+f.RuleRef)
	}
	return out
}

// TestScopedRulesAgree 正确的单一链路一次通过：汇总规则的完整性与合计在筛选规则的范围内核对，无需返工或拆成两份。
func TestScopedRulesAgree(t *testing.T) {
	h := scopedRulesHandler(t)
	h.process(t, scopeFilter+scopeSum)
	if v := h.runVerification(); v.Status != verificationPassed {
		t.Fatalf("正确链路被退回：%+v %+v", v.Failures, v.Warnings)
	}
}

// TestUnfilteredOutputRejected 漏掉筛选的最终输出必须被发现，即使另一份结果落实了该筛选。撤下多余结果后恢复通过。
func TestUnfilteredOutputRejected(t *testing.T) {
	h := scopedRulesHandler(t)
	h.process(t, scopeSum)
	h.process(t, scopeFilter+scopeSum)
	if got := issueCodes(h.runVerification().Failures); !slices.Contains(got, "FILTER_NOT_APPLIED:L1") {
		t.Fatalf("重复累计的结果未被发现：%v", got)
	}
	// 只保留落实了筛选的结果后恢复通过。
	h.processed = nil
	h.process(t, scopeFilter+scopeSum)
	if h.runVerification().Status != verificationPassed {
		t.Fatalf("%+v", h.runVerification().Failures)
	}
	// 智能体自己写的理由不能放行。
	w := scopedRulesHandler(t)
	w.process(t, scopeSum)
	w.process(t, scopeFilter+scopeSum)
	w.waivers = map[string]processingWaiver{"L1|d1": {RuleRef: "L1", DatasetID: "d1", Reason: "另需全部期次对照"}}
	if v := w.runVerification(); v.Status != verificationFailed || !slices.Contains(issueCodes(v.Failures), "FILTER_NOT_APPLIED:L1") {
		t.Fatalf("自拟的理由不应放行：%+v", v)
	}
}

// channelHandler 是四渠道占比的缩小版：L1 有效记录约束两个渠道，M 类指标汇总后合并成一份结果。
func channelHandler(t *testing.T) *ruleConfigMCPHandler {
	t.Helper()
	column := func(name, kind string) engine.Column { return engine.Column{Field: name, Label: name, Type: kind} }
	job := &unitAnalysisJob{ids: map[string]string{"x": "d1", "y": "d2"}, orchestrating: true}
	for i, id := range []string{"x", "y"} {
		job.inputs = append(job.inputs, conclusionDatasetInput{ID: []string{"d1", "d2"}[i], Name: []string{"经销订单", "电商订单"}[i], Dataset: id,
			Columns: []engine.Column{column("状态", "string"), column("金额", "decimal")},
			Rows:    []body{{"状态": "有效", "金额": "10"}, {"状态": "作废", "金额": "3"}, {"状态": "有效", "金额": "20"}}})
	}
	both := engine.RuleDatasetScope{DatasetIDs: []string{"x", "y"}}
	match := []engine.AssertionCondition{{Field: "状态", Op: "eq", Value: "有效"}}
	job.optimization = &engine.RuleOptimization{LogicCards: []engine.RuleCard{
		{Title: "只统计有效数据", Instruction: "只统计状态为有效的记录", Category: engine.CardFilter, RuleDatasetScope: both, Assertions: []engine.RuleAssertion{
			{ID: "a1", Kind: engine.AssertionRowsMatch, DatasetID: "x", Description: "只含有效", Conditions: match},
			{ID: "a2", Kind: engine.AssertionRowsMatch, DatasetID: "y", Description: "只含有效", Conditions: match}}},
		{Title: "渠道贡献", Instruction: "汇总两个渠道的金额", Category: engine.CardCalculation, RuleDatasetScope: both},
	}}
	return newRuleConfigMCPHandler(job)
}

const channelValid = `{"op":"filter","ruleRef":"L1","conditions":[{"field":"状态","op":"eq","value":"有效"}]},`

// channelTotal 汇总一个渠道并补上关联键。
func channelTotal(ref string) string {
	return `{"op":"aggregate","ruleRef":"` + ref + `","metrics":[{"op":"sum","field":"金额","alias":"渠道金额"}]},{"op":"derive","ruleRef":"` + ref + `","field":"键","expr":"1"}`
}

// channelShare 先算 d2 的合计，再把它合并到 d1 的合计中；left、right 是各自的筛选步骤。结果按加工设计标注中间与输出。
func channelShare(t *testing.T, h *ruleConfigMCPHandler, ref, left, right string) *verificationReport {
	t.Helper()
	for _, args := range []string{
		`{"dataset":"d2","name":"电商合计","steps":[` + right + channelTotal(ref) + `]}`,
		`{"dataset":"d1","name":"渠道贡献","steps":[` + left + channelTotal(ref) + `,{"op":"join","ruleRef":"` + ref + `","with":"p1","on":[{"left":"键"}],"prefix":"电商_"}]}`,
	} {
		if r := h.processDataset(json.RawMessage(args)); r.IsError {
			t.Fatalf("%+v", r.Content)
		}
	}
	h.processed[0].Role, h.processed[1].Role = roleIntermediate, "output"
	v := h.runVerification()
	return &v
}

// TestJoinedDatasetMustBeFiltered 重现线上错误：经销筛了有效记录，合并进来的渠道没有筛，占比口径混用却通过了核验。
func TestJoinedDatasetMustBeFiltered(t *testing.T) {
	v := channelShare(t, channelHandler(t), "L2", channelValid, "")
	at := slices.IndexFunc(v.Failures, func(f verificationIssue) bool { return f.Code == "FILTER_NOT_APPLIED" })
	if at < 0 || !strings.Contains(v.Failures[at].Message, "合并进来的数据集 d2「电商订单」") || !strings.Contains(v.Failures[at].Message, "3 行源数据中有 1 行") {
		t.Fatalf("合并进来的渠道漏筛未被发现：%+v", v.Failures)
	}
	if v := channelShare(t, channelHandler(t), "L2", channelValid, channelValid); slices.Contains(issueCodes(v.Failures), "FILTER_NOT_APPLIED:L1") {
		t.Fatalf("两边都筛选后不应退回：%+v", v.Failures)
	}
	// 两个数据集都漏掉时一次列全。
	both := channelShare(t, channelHandler(t), "L2", "", "")
	at = slices.IndexFunc(both.Failures, func(f verificationIssue) bool { return f.Code == "FILTER_NOT_APPLIED" })
	if at < 0 || !strings.Contains(both.Failures[at].Message, "d1「经销订单」") || !strings.Contains(both.Failures[at].Message, "d2「电商订单」") {
		t.Fatalf("漏筛的数据集没有列全：%+v", both.Failures)
	}
	// 筛选条件在数据中一行也对不上时，重做加工改不好，标为未核对而不退回。
	wrong := channelHandler(t)
	wrong.job.optimization.LogicCards[0].Assertions[1].Conditions = []engine.AssertionCondition{{Field: "状态", Op: "eq", Value: "已生效"}}
	if v := channelShare(t, wrong, "L2", channelValid, ""); slices.Contains(issueCodes(v.Failures), "FILTER_NOT_APPLIED:L1") || !slices.Contains(v.Unchecked, "只统计有效数据") {
		t.Fatalf("条件写错时应标为未核对：%+v %+v", v.Failures, v.Unchecked)
	}
	// 只落实指标需求、没有标注任何规则的输出同样核对。
	h := channelHandler(t)
	h.job.optimization.Metrics = []engine.MetricDemand{{Name: "渠道占比", Instruction: "各渠道金额占比", Basis: engine.MetricByField, DatasetIDs: []string{"x", "y"}}}
	if v := channelShare(t, h, "M1", "", ""); !slices.Contains(issueCodes(v.Failures), "FILTER_NOT_APPLIED:L1") {
		t.Fatalf("指标结果漏筛未被发现：%+v", v.Failures)
	}
}

// TestRowsReturningThroughJoin 主数据集的行经另一数据集绕回来时，规则自己的断言看不到，仍须核对。
func TestRowsReturningThroughJoin(t *testing.T) {
	h := channelHandler(t)
	channelShare(t, h, "L2", channelValid, channelValid)
	p := h.processed[1]
	p.JoinedLineage[0] = map[string][]int{"d1": {1, 2, 3}, "d2": {1, 3}}
	if v := h.runVerification(); !p.citesRule("L1") || !slices.Contains(issueCodes(v.Failures), "FILTER_NOT_APPLIED:L1") {
		t.Fatalf("绕回来的作废记录未被发现：%+v", v.Failures)
	}
}

// TestFullDataNeedsRuleText 只有规则原文写明用全部数据才放行，放行时留下依据；同一结果还含普通口径的计算时不放行。
func TestFullDataNeedsRuleText(t *testing.T) {
	h := channelHandler(t)
	h.job.optimization.LogicCards[1].Instruction = "使用全部记录汇总两个渠道的金额，作废记录也计入"
	v := channelShare(t, h, "L2", "", "")
	if slices.Contains(issueCodes(v.Failures), "FILTER_NOT_APPLIED:L1") || !slices.Contains(issueCodes(v.Warnings), "FILTER_EXEMPT:L1") {
		t.Fatalf("规则写明用全部数据时应放行并留下依据：%+v %+v", v.Failures, v.Warnings)
	}
	// 指标需求来自设计思路，它的说明不是规则依据。
	metric := channelHandler(t)
	metric.job.optimization.Metrics = []engine.MetricDemand{{Name: "渠道占比", Instruction: "使用全部记录计算占比", Basis: engine.MetricByField, DatasetIDs: []string{"x", "y"}}}
	if v := channelShare(t, metric, "M1", "", ""); !slices.Contains(issueCodes(v.Failures), "FILTER_NOT_APPLIED:L1") {
		t.Fatalf("指标说明不应放行：%+v", v)
	}
	mixed := channelHandler(t)
	mixed.job.optimization.LogicCards[1].Instruction = "使用全部记录汇总两个渠道的金额"
	mixed.job.optimization.LogicCards = append(mixed.job.optimization.LogicCards, engine.RuleCard{Title: "金额合计", Instruction: "合计金额", Category: engine.CardCalculation,
		RuleDatasetScope: engine.RuleDatasetScope{DatasetIDs: []string{"x", "y"}}})
	if v := channelShare(t, mixed, "L2、L3", "", ""); !slices.Contains(issueCodes(v.Failures), "FILTER_NOT_APPLIED:L1") {
		t.Fatalf("混合口径的结果不应放行：%+v", v)
	}
}

// TestFullDataClause 例外只认明确的说法，近似的写法与否定句不算。
func TestFullDataClause(t *testing.T) {
	for text, want := range map[string]bool{
		"使用全部记录计算渠道贡献": true, "按所有数据汇总": true, "基于全部原始数据计算": true, "汇总金额，不做筛选": true, "不受「只统计有效数据」约束": true,
		"使用全部有效记录": false, "按全部数据集合计": false, "不得使用全部记录": false, "不按区域筛选": false, "不做期间筛选": false,
		"汇总全部区域的金额": false, "汇总两个渠道的金额": false, "按只统计有效数据的结果汇总": false,
	} {
		card := logicCardRef{ID: "L2", Card: engine.RuleCard{Title: "渠道贡献", Instruction: text}}
		filter := logicCardRef{ID: "L1", Card: engine.RuleCard{Title: "只统计有效数据", Instruction: "只统计有效记录，作废记录不参与任何计算"}}
		if got := fullDataClause(card, filter) != ""; got != want {
			t.Errorf("%q → %v，应为 %v", text, got, want)
		}
	}
	filter := logicCardRef{Card: engine.RuleCard{Title: "只统计有效数据", Instruction: "只统计有效记录；渠道贡献除外"}}
	if fullDataClause(logicCardRef{Card: engine.RuleCard{Title: "渠道贡献"}}, filter) == "" || fullDataClause(logicCardRef{Card: engine.RuleCard{Title: "库存汇总"}}, filter) != "" {
		t.Error("筛选规则点名除外时只对被点名的计算有效")
	}
}

// TestOverFilteringStillFails 取交集只排除规则要求排除的行。智能体自行多筛的行、写错的筛选条件仍须被发现。
func TestOverFilteringStillFails(t *testing.T) {
	for name, filter := range map[string]string{
		"多筛一个月": `{"op":"filter","ruleRef":"L1","conditions":[{"field":"报表","op":"eq","value":"2026-03"},{"field":"月份","op":"ne","value":"2026-02"}]},`,
		"期次写错":  `{"op":"filter","ruleRef":"L1","conditions":[{"field":"报表","op":"eq","value":"2026-02"}]},`,
	} {
		h := scopedRulesHandler(t)
		h.process(t, filter+scopeSum)
		if v := h.runVerification(); v.Status != verificationFailed {
			t.Errorf("%s 未被发现：%s", name, v.Status)
		}
	}
}

// TestAggregateFilterNotConflicting 汇总后的筛选没有逐行条件，合计如实标为无法判定，不作为须修正的问题，也不要求另造全量结果。
func TestAggregateFilterNotConflicting(t *testing.T) {
	h := scopedRulesHandler(t)
	h.job.optimization.LogicCards[0].Assertions = nil
	h.process(t, `{"op":"aggregate","ruleRef":"L2","groupBy":["月份"],"metrics":[{"op":"sum","field":"收入","alias":"收入合计"}]},{"op":"filter","ruleRef":"L1","conditions":[{"field":"收入合计","op":"gt","value":25}]},{"op":"sort","ruleRef":"L3","orderBy":[{"field":"月份"}]}`)
	v := h.runVerification()
	total := v.Rules[1].Assertions[1]
	if v.Status != verificationPassed || total.Status != assertionNotApplicable {
		t.Fatalf("%+v", v)
	}
}

// TestRoundedColumnKeepsIdentity 取整不改变指标：同名取整直接更新原列，改名取整仍能与另一条链的原指标比对。
// 改变口径的同名计算仍被拒绝，避免覆盖已算出的值。
func TestRoundedColumnKeepsIdentity(t *testing.T) {
	const sum = `{"op":"aggregate","ruleRef":"L1","groupBy":["区域"],"metrics":[{"op":"sum","field":"收入","alias":"收入"}]}`
	same := chainHandler(t, sum+`,{"op":"derive","ruleRef":"L1","field":"收入","expr":"round({收入}, 2)"}`)
	if len(same.processed[0].Columns) != 2 || same.processed[0].Rows[0]["收入"] != "89" {
		t.Fatalf("%+v", same.processed[0])
	}
	renamed := chainHandler(t, `{"op":"derive","field":"金额","expr":"{收入}"},{"op":"aggregate","ruleRef":"L1","groupBy":["区域"],"metrics":[{"op":"sum","field":"收入","alias":"收入原值"}]},{"op":"derive","ruleRef":"L1","field":"当期流水","expr":"round({收入原值}, 2)"},{"op":"select","ruleRef":"L1","fields":["区域","当期流水"]}`)
	if got := compareChains(same, renamed); got.Status != recomputeAgree || got.Compared != 1 {
		t.Fatalf("改名后无法比对：%+v", got)
	}
	h := chainHandler(t)
	if !h.processDataset(json.RawMessage(`{"dataset":"d1","steps":[` + sum + `,{"op":"derive","field":"收入","expr":"{收入} * 2"}]}`)).IsError {
		t.Fatal("同名列被改变口径的计算覆盖")
	}
}

// TestGroupThresholdVerification 按汇总结果筛选后，完整性按筛选之前核对，合计不再与全量比较；筛选前漏取的行仍被发现。
func TestGroupThresholdVerification(t *testing.T) {
	const threshold = `,{"op":"filter","ruleRef":"L2","conditions":[{"field":"收入合计","op":"gt","value":15}]}`
	h := scopedRulesHandler(t)
	h.process(t, scopeFilter+scopeSum+threshold)
	if v := h.runVerification(); len(v.Failures) != 0 || len(h.processed[0].Rows) != 2 {
		t.Fatalf("正确的筛选被退回：%+v", v.Failures)
	}
	missing := scopedRulesHandler(t)
	missing.process(t, strings.Replace(scopeFilter, `"value":"2026-03"}]`, `"value":"2026-03"},{"field":"月份","op":"ne","value":"2026-02"}]`, 1)+scopeSum+threshold)
	if v := missing.runVerification(); v.Status != verificationFailed {
		t.Fatal("汇总前漏取的月份未被发现")
	}
}

// TestRepairConditionValue 断言中的简称换成字段的唯一实际取值；有歧义、是编码或数据不完整时保持原样。
func TestRepairConditionValue(t *testing.T) {
	in := conclusionDatasetInput{Rows: []body{{"渠道": "工程渠道", "码": "A10"}, {"渠道": "电商平台", "码": "A1x"}, {"渠道": "电商直营", "码": "B"}}}
	for _, c := range []struct {
		field, op string
		value     any
		want      any
	}{{"渠道", "ne", "工程", "工程渠道"}, {"渠道", "eq", "电商", "电商"}, {"渠道", "eq", "电商平台", "电商平台"}, {"码", "eq", "A1", "A1"}, {"渠道", "contains", "工程", "工程"}} {
		if got := repairConditionValue(in, engine.AssertionCondition{Field: c.field, Op: c.op, Value: c.value}); got != c.want {
			t.Errorf("%s %s %v → %v，应为 %v", c.field, c.op, c.value, got, c.want)
		}
	}
	in.Partial = true
	if got := repairConditionValue(in, engine.AssertionCondition{Field: "渠道", Op: "ne", Value: "工程"}); got != "工程" {
		t.Fatal("部分数据不能推断取值")
	}
}

// TestVocabularyMonths 月份按字段统一的写法改写，暂时没有数据的月份同样改写；写法不统一或不是月份时保持原样。
func TestVocabularyMonths(t *testing.T) {
	for _, c := range []struct {
		known      []string
		text, want string
	}{
		{[]string{"2026-01", "2026-02"}, "2026年3月", "2026-03"},
		{[]string{"202601"}, "2026-3", "202603"},
		{[]string{"2026年1月"}, "2026-01", "2026年1月"},
		{[]string{"2026-01", "合计"}, "2026年3月", "2026年3月"},
		{[]string{"2026-01"}, "{param:month}", "{param:month}"},
		{[]string{"2026-01"}, "2026年13月", "2026年13月"},
	} {
		if got := vocabularyValue(c.text, c.known, true); got != c.want {
			t.Errorf("%v %s → %s，应为 %s", c.known, c.text, got, c.want)
		}
	}
	if got := vocabularyCondition("in", []any{"2026年1月", "2026-02"}, []string{"2026-01"}, false).([]any); got[0] != "2026-01" || got[1] != "2026-02" {
		t.Fatal(got)
	}
}

// TestReviewedRuleNeedsNoAssertions 独立复核确认没有逐行条件的规则不再要求自拟断言；有分歧或未润色的规则仍须声明。
func TestReviewedRuleNeedsNoAssertions(t *testing.T) {
	source := func(h *ruleConfigMCPHandler) any { return h.logicCardEntry(h.logicCardRefs()[2])["assertionSource"] }
	declare := json.RawMessage(`{"ruleRef":"L3","assertions":[{"kind":"covers","description":"全部月份"}]}`)
	h := scopedRulesHandler(t)
	if source(h) != "reviewed" || h.declareAssertions(declare).IsError || len(h.declared) != 0 {
		t.Fatal("已复核的规则仍要求自拟断言")
	}
	h.job.optimization.AssertionQualification = []engine.AssertionQualification{{Card: "L3", Status: engine.QualificationDisputed}}
	if source(h) != "none" || h.declareAssertions(declare).IsError || len(h.declared["L3"]) != 1 {
		t.Fatal("有分歧的规则应由加工者声明")
	}
	draft := scopedRulesHandler(t)
	draft.job.optimization.LogicCards[2].Category = ""
	if source(draft) != "none" {
		t.Fatal("未润色的规则没有经过复核")
	}
}
