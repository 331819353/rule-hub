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
func (h *ruleConfigMCPHandler) process(t *testing.T, steps, replaces string) {
	t.Helper()
	if r := h.processDataset(json.RawMessage(`{"dataset":"d1","replaces":"` + replaces + `","steps":[` + steps + `]}`)); r.IsError {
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
	h.process(t, scopeFilter+scopeSum, "")
	if v := h.runVerification(); v.Status != verificationPassed {
		t.Fatalf("正确链路被退回：%+v %+v", v.Failures, v.Warnings)
	}
}

// TestUnfilteredOutputRejected 漏掉筛选的最终输出必须被发现，即使另一份结果落实了该筛选。撤下多余结果后恢复通过。
func TestUnfilteredOutputRejected(t *testing.T) {
	h := scopedRulesHandler(t)
	h.process(t, scopeSum, "")
	h.process(t, scopeFilter+scopeSum, "")
	if got := issueCodes(h.runVerification().Failures); !slices.Contains(got, "FILTER_NOT_APPLIED:L1") {
		t.Fatalf("重复累计的结果未被发现：%v", got)
	}
	// 以相同步骤取代多余结果：沿用 p2，不新建也不重算。
	h.process(t, scopeFilter+scopeSum, "p1")
	if len(h.processed) != 2 || h.processed[0].SupersededBy != "p2" || h.runVerification().Status != verificationPassed {
		t.Fatalf("多余结果未撤下：%d %+v", len(h.processed), h.runVerification().Failures)
	}
	// 说明理由后放行，但保留提示。
	w := scopedRulesHandler(t)
	w.process(t, scopeSum, "")
	w.process(t, scopeFilter+scopeSum, "")
	w.waivers = map[string]processingWaiver{"L1|d1": {RuleRef: "L1", DatasetID: "d1", Reason: "另需全部期次对照"}}
	v := w.runVerification()
	if v.Status != verificationWarnings || !slices.Contains(issueCodes(v.Warnings), "FILTER_WAIVED:L1") {
		t.Fatalf("理由未作为提示保留：%+v", v)
	}
}

// TestOverFilteringStillFails 取交集只排除规则要求排除的行。智能体自行多筛的行、写错的筛选条件仍须被发现。
func TestOverFilteringStillFails(t *testing.T) {
	for name, filter := range map[string]string{
		"多筛一个月": `{"op":"filter","ruleRef":"L1","conditions":[{"field":"报表","op":"eq","value":"2026-03"},{"field":"月份","op":"ne","value":"2026-02"}]},`,
		"期次写错":  `{"op":"filter","ruleRef":"L1","conditions":[{"field":"报表","op":"eq","value":"2026-02"}]},`,
	} {
		h := scopedRulesHandler(t)
		h.process(t, filter+scopeSum, "")
		if v := h.runVerification(); v.Status != verificationFailed {
			t.Errorf("%s 未被发现：%s", name, v.Status)
		}
	}
}

// TestAggregateFilterNotConflicting 汇总后的筛选没有逐行条件，合计如实标为无法判定，不作为须修正的问题，也不要求另造全量结果。
func TestAggregateFilterNotConflicting(t *testing.T) {
	h := scopedRulesHandler(t)
	h.job.optimization.LogicCards[0].Assertions = nil
	h.process(t, `{"op":"aggregate","ruleRef":"L2","groupBy":["月份"],"metrics":[{"op":"sum","field":"收入","alias":"收入合计"}]},{"op":"filter","ruleRef":"L1","conditions":[{"field":"收入合计","op":"gt","value":25}]},{"op":"sort","ruleRef":"L3","orderBy":[{"field":"月份"}]}`, "")
	v := h.runVerification()
	total := v.Rules[1].Assertions[1]
	if v.Status != verificationPassed || total.Status != assertionNotApplicable {
		t.Fatalf("%+v", v)
	}
}

// TestVerifyStalls 相同未通过项连续出现时停止要求返工；有改善或通过后重新计数。
func TestVerifyStalls(t *testing.T) {
	h := scopedRulesHandler(t)
	h.process(t, scopeSum, "")
	var last string
	for range 3 {
		raw, _ := json.Marshal(h.verifyProcessing(nil).Content)
		last = string(raw)
	}
	if !strings.Contains(last, "stalled") {
		t.Fatalf("未识别停滞：%s", last)
	}
	h.process(t, scopeFilter+scopeSum, "p1")
	if raw, _ := json.Marshal(h.verifyProcessing(nil).Content); strings.Contains(string(raw), "stalled") || h.verifyRepeats != 0 {
		t.Fatal("修正后没有重新计数")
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
	h.process(t, scopeFilter+scopeSum+threshold, "")
	if v := h.runVerification(); len(v.Failures) != 0 || len(h.processed[0].Rows) != 2 {
		t.Fatalf("正确的筛选被退回：%+v", v.Failures)
	}
	missing := scopedRulesHandler(t)
	missing.process(t, strings.Replace(scopeFilter, `"value":"2026-03"}]`, `"value":"2026-03"},{"field":"月份","op":"ne","value":"2026-02"}]`, 1)+scopeSum+threshold, "")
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
