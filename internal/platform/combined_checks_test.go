package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// channelFields 是四个渠道加预算的字段字典；渠道的编码各不相同，业务名称一致。
func channelFields() map[string]optimizationDataset {
	out := map[string]optimizationDataset{"budget": {Name: "预算目标", Fields: []optimizationField{{Field: "wan", Label: "收入预算", Type: "decimal"}, {Field: "st", Label: "数据状态", Type: "string"}}}}
	for id, name := range map[string]string{"dealer": "经销订单", "online": "电商订单", "project": "工程订单", "store": "门店零售"} {
		out[id] = optimizationDataset{Name: name, Fields: []optimizationField{{Field: id + "_amt", Label: "销售金额", Type: "decimal"},
			{Field: "st", Label: "数据状态", Type: "string"}, {Field: "late", Label: "是否超时", Type: "string"}}}
	}
	return out
}

// channelCheck 组成一条核对项；kind 为 total 时按 result 命名合计。
func channelCheck(id, kind, result string) engine.RuleAssertion {
	a := engine.RuleAssertion{Kind: kind, DatasetID: id, Description: id + kind, Conditions: []engine.AssertionCondition{{Field: "st", Op: "eq", Value: "有效"}}}
	if kind == engine.AssertionTotal {
		a.ResultField, a.SourceField = result, id+"_amt"
		if id == "budget" {
			a.SourceField = "wan"
		}
	}
	return a
}

// channelCard 是实际出错的规则：先合计四个渠道，再除以预算。
func channelCard(checks ...engine.RuleAssertion) engine.RuleCard {
	return engine.RuleCard{Title: "预算达成率", Category: engine.CardCalculation, SourceRuleIDs: []string{"r1"},
		RuleDatasetScope: engine.RuleDatasetScope{DatasetIDs: []string{"budget", "dealer", "online", "project", "store"}},
		Instruction:      "先把经销订单、电商订单、门店零售、工程订单四个渠道的销售金额合计为该区域销售金额，再除以预算目标中同一区域的收入预算。", Assertions: checks}
}

// channelTotals 返回待合计数据集中有「销售金额合计」的个数。
func channelTotals(card engine.RuleCard) int {
	n := 0
	for _, a := range card.Assertions {
		if a.Kind == engine.AssertionTotal && a.ResultField == "销售金额合计" {
			n++
		}
	}
	return n
}

// TestChecksLimitedPerDataset 重现线上错误：九条核对项按整张卡片截到八条，排在最后的门店合计被丢弃。
func TestChecksLimitedPerDataset(t *testing.T) {
	checks := []engine.RuleAssertion{}
	for _, id := range []string{"budget", "dealer"} {
		checks = append(checks, channelCheck(id, engine.AssertionRowsMatch, ""), channelCheck(id, engine.AssertionCovers, ""), channelCheck(id, engine.AssertionTotal, map[string]string{"budget": "收入预算", "dealer": "销售金额合计"}[id]))
	}
	for _, id := range []string{"online", "project", "store"} {
		checks = append(checks, channelCheck(id, engine.AssertionTotal, "销售金额合计"))
	}
	result := engine.RuleOptimization{LogicCards: []engine.RuleCard{channelCard(checks...)}}
	if dropped := result.DropInvalidAssertions(); dropped != 0 || channelTotals(result.LogicCards[0]) != 4 {
		t.Fatalf("丢弃 %d 条，剩余合计 %d 个", dropped, channelTotals(result.LogicCards[0]))
	}
	// 单个数据集仍受上限约束，编号连续。
	for range engine.MaxCardAssertions {
		result.LogicCards[0].Assertions = append(result.LogicCards[0].Assertions, channelCheck("store", engine.AssertionCovers, ""))
	}
	if dropped := result.DropInvalidAssertions(); dropped != 1 || result.LogicCards[0].Assertions[15].ID != "a16" {
		t.Fatalf("单个数据集的上限没有生效：丢弃 %d 条", dropped)
	}
}

// TestCombinedTotalNamesUnified 同一项合计在一个数据集上换了叫法时统一名称；统计内容不同的不能混用。
func TestCombinedTotalNamesUnified(t *testing.T) {
	ids := []string{"budget", "dealer", "online", "project", "store"}
	others := []engine.RuleAssertion{channelCheck("online", engine.AssertionTotal, "销售金额合计"), channelCheck("project", engine.AssertionTotal, "销售金额合计"), channelCheck("store", engine.AssertionTotal, "销售金额合计")}
	card := channelCard(append([]engine.RuleAssertion{channelCheck("dealer", engine.AssertionTotal, "销售金额")}, others...)...)
	if missing := completeCombinedTotals(&card, ids, channelFields(), nil); len(missing) > 0 || channelTotals(card) != 4 {
		t.Fatalf("叫法不同的合计没有统一：%v %+v", missing, card.Assertions)
	}
	late := channelCheck("dealer", engine.AssertionTotal, "超时金额")
	late.Conditions = append(late.Conditions, engine.AssertionCondition{Field: "late", Op: "eq", Value: "是"})
	card = channelCard(append([]engine.RuleAssertion{late}, others...)...)
	if missing := completeCombinedTotals(&card, ids, channelFields(), nil); !slices.Equal(missing, []string{"经销订单"}) || card.Assertions[0].ResultField != "超时金额" {
		t.Fatalf("条件不同的合计不能当作同一项：%v", missing)
	}
	// 缺少的从双方写过的核对项中补回。
	if missing := completeCombinedTotals(&card, ids, channelFields(), []engine.RuleAssertion{channelCheck("dealer", engine.AssertionTotal, "金额")}); len(missing) > 0 || channelTotals(card) != 4 {
		t.Fatalf("写过的合计没有补回：%v", missing)
	}
	// 各数据集分别统计的规则不受影响。
	each := channelCard(others[0])
	each.Instruction = "经销订单、电商订单分别按区域合计销售金额。"
	if missing := completeCombinedTotals(&each, ids, channelFields(), nil); missing != nil {
		t.Fatalf("分别统计的规则不应要求同名合计：%v", missing)
	}
}

// TestMissingCombinedTotalAskedOnce 双方都漏写某个数据集的合计时，请复核者补写，补齐后采纳。
func TestMissingCombinedTotalAskedOnce(t *testing.T) {
	some := []engine.RuleAssertion{channelCheck("dealer", engine.AssertionTotal, "销售金额合计"), channelCheck("online", engine.AssertionTotal, "销售金额合计"), channelCheck("project", engine.AssertionTotal, "销售金额合计")}
	result := engine.RuleOptimization{LogicCards: []engine.RuleCard{channelCard(some...)}}
	author := &scriptedAuthor{rounds: []map[string][]engine.RuleAssertion{{"L1": some}, {"L1": append(slices.Clone(some), channelCheck("store", engine.AssertionTotal, "销售金额合计"))}}}
	qualifyRuleAssertions(context.Background(), &result, channelFields(), nil, author, nil)
	if author.calls < 2 || !strings.Contains(strings.Join(author.feedback[1]["L1"], ""), "「门店零售」没有与其他数据集同名的 total") {
		t.Fatalf("没有请复核者补写：%d %v", author.calls, author.feedback)
	}
	if channelTotals(result.LogicCards[0]) != 4 {
		t.Fatalf("补写的合计没有采纳：%+v", result.LogicCards[0].Assertions)
	}
}

// TestDeclareLimitPerDataset 自行声明核对项的上限同样按数据集计算。
func TestDeclareLimitPerDataset(t *testing.T) {
	job := combinedJob()
	job.optimization.LogicCards[0].Assertions = nil
	job.optimization.LogicCards[0].Category = ""
	h := newRuleConfigMCPHandler(job)
	var list []string
	for i := range engine.MaxCardAssertions + 1 {
		list = append(list, fmt.Sprintf(`{"kind":"covers","datasetId":"d%d","description":"全部纳入"}`, i%3+1))
	}
	if r := h.declareAssertions(json.RawMessage(`{"ruleRef":"L1","assertions":[` + strings.Join(list, ",") + `]}`)); r.IsError || len(h.declared["L1"]) != engine.MaxCardAssertions+1 {
		t.Fatalf("%+v", r.Content)
	}
}

// TestUncheckedCombinedNamesDataset 无法核对时写明缺少哪个数据集。
func TestUncheckedCombinedNamesDataset(t *testing.T) {
	job := combinedJob()
	job.optimization.LogicCards[0].Assertions = job.optimization.LogicCards[0].Assertions[:1]
	h := newRuleConfigMCPHandler(job)
	plan := newProcessingPlanHandler(h)
	mustPlan(t, plan, combinedRecipes("金额合计", bothChannels, "d1", "d2"))
	okBody(t, plan.call(t.Context(), "submit_processing_plan", json.RawMessage(`{}`)))
	raw, _ := json.Marshal(h.runVerification())
	if !strings.Contains(string(raw), "规则缺少「电商订单」的合计核对项") {
		t.Fatalf("%s", raw)
	}
}

// TestMergedTotalKeepsName 重现线上误报：没有要求先合计的规则，结果把两个渠道相加且沿用原来的合计名称时，按并入的数据集
// 求和核对；漏加一个渠道仍不通过。
func TestMergedTotalKeepsName(t *testing.T) {
	const sum = `{"op":"filter","conditions":[{"field":"状态","op":"eq","value":"有效"}]},{"op":"aggregate","ruleRef":"L1","groupBy":["区域"],"metrics":[{"alias":"金额合计","op":"sum","field":"金额"}]}`
	run := func(expr string) verificationReport {
		job := combinedJob()
		job.optimization.LogicCards = job.optimization.LogicCards[:1]
		card := &job.optimization.LogicCards[0]
		card.Instruction, card.DatasetIDs = "按区域汇总有效金额。", []string{"dealer", "online"}
		h := newRuleConfigMCPHandler(job)
		for _, args := range []string{
			`{"dataset":"d2","name":"电商汇总","steps":[` + sum + `]}`,
			`{"dataset":"d1","name":"全渠道汇总","steps":[` + sum + `,{"op":"derive","field":"经销","expr":"{金额合计}"},{"op":"select","fields":["区域","经销"]},
				{"op":"join","ruleRef":"L1","with":"p1","on":[{"left":"区域"}],"prefix":"电商_"},{"op":"derive","ruleRef":"L1","field":"金额合计","expr":"` + expr + `"}]}`,
		} {
			if r := h.processDataset(json.RawMessage(args)); r.IsError {
				t.Fatalf("%+v", r.Content)
			}
		}
		return h.runVerification()
	}
	if v := run(`{经销} + if(is_null({电商_金额合计}), 0, {电商_金额合计})`); slices.Contains(issueCodes(v.Failures), "ASSERTION_FAILED:L1") {
		t.Fatalf("正确的合并结果被退回：%+v", v.Failures)
	}
	if v := run(`{经销} + {电商_金额合计}`); !slices.Contains(issueCodes(v.Failures), "ASSERTION_FAILED:L1") {
		t.Fatalf("留空的合并结果应不通过：%+v", v)
	}
}

// TestRenamedTotalCheckedByValue 合计列换了叫法时按数值核对；数值不符时仍标为无法检查，不能放行。
func TestRenamedTotalCheckedByValue(t *testing.T) {
	run := func(steps string) assertionResult {
		job := combinedJob()
		job.optimization.LogicCards = job.optimization.LogicCards[:1]
		card := &job.optimization.LogicCards[0]
		card.Instruction, card.DatasetIDs, card.Assertions = "按区域汇总有效金额。", []string{"dealer"}, card.Assertions[:1]
		h := newRuleConfigMCPHandler(job)
		if r := h.processDataset(json.RawMessage(`{"dataset":"d1","steps":[` + steps + `]}`)); r.IsError {
			t.Fatalf("%+v", r.Content)
		}
		return h.runVerification().Rules[0].Assertions[0]
	}
	const valid = `{"op":"filter","ruleRef":"L1","conditions":[{"field":"状态","op":"eq","value":"有效"}]}`
	const sum = `{"op":"aggregate","ruleRef":"L1","groupBy":["区域"],"metrics":[{"alias":"渠道收入","op":"sum","field":"金额"}]}`
	if got := run(valid + "," + sum); got.Status != assertionPassed || !strings.Contains(got.Detail, "渠道收入") {
		t.Fatalf("换了叫法的正确合计没有核对：%+v", got)
	}
	if got := run(sum); got.Status == assertionPassed {
		t.Fatalf("含作废金额的合计不应通过：%+v", got)
	}
	// 明细中源数据原有的金额列必然等于源数据之和，不能当作汇总已核对。
	if got := run(valid); got.Status == assertionPassed {
		t.Fatalf("只有明细时不应算作已核对合计：%+v", got)
	}
}
