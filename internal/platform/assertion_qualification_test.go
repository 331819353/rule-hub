package platform

import (
	"context"
	"errors"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// scriptedAuthor returns one prepared answer per round and records feedback.
type scriptedAuthor struct {
	rounds   []map[string][]engine.RuleAssertion
	calls    int
	feedback []map[string][]string
	err      error
}

func (a *scriptedAuthor) author(_ context.Context, cards []qualifyCard, _ map[string]optimizationDataset, _ []body, feedback map[string][]string, _ map[string][]engine.RuleAssertion) (map[string][]engine.RuleAssertion, error) {
	if a.err != nil {
		return nil, a.err
	}
	a.feedback = append(a.feedback, feedback)
	out := a.rounds[min(a.calls, len(a.rounds)-1)]
	a.calls++
	return out, nil
}

// orderFields is a small order table's field dictionary.
func orderFields() map[string]optimizationDataset {
	return map[string]optimizationDataset{"ds_orders": {Name: "订单", Fields: []optimizationField{
		{Field: "STATUS", Label: "状态", Type: "string"},
		{Field: "AMOUNT", Label: "金额", Type: "decimal"},
		{Field: "CHANNEL", Label: "渠道", Type: "string"},
	}}}
}

// bigOrders reads "金额大于 1000 的已完成订单，排除测试渠道" with op for 大于.
func bigOrders(op string, covers bool) []engine.RuleAssertion {
	out := []engine.RuleAssertion{
		{Kind: engine.AssertionRowsMatch, DatasetID: "ds_orders", Description: "已完成且金额大于 1000", Conditions: []engine.AssertionCondition{
			{Field: "STATUS", Op: "eq", Value: "已完成"}, {Field: "AMOUNT", Op: op, Value: 1000.0}}},
		{Kind: engine.AssertionRowsExclude, DatasetID: "ds_orders", Description: "排除测试渠道", Conditions: []engine.AssertionCondition{
			{Field: "CHANNEL", Op: "eq", Value: "测试"}}},
	}
	if covers {
		out = append(out, engine.RuleAssertion{Kind: engine.AssertionCovers, DatasetID: "ds_orders", Description: "全部纳入", Conditions: []engine.AssertionCondition{
			{Field: "STATUS", Op: "eq", Value: "已完成"}, {Field: "AMOUNT", Op: op, Value: 1000.0}, {Field: "CHANNEL", Op: "ne", Value: "测试"}}})
	}
	return out
}

func orderResult(polisher []engine.RuleAssertion) *engine.RuleOptimization {
	return &engine.RuleOptimization{LogicCards: []engine.RuleCard{{Title: "大额订单", Instruction: "统计金额大于 1000 的已完成订单，排除测试渠道，全部纳入",
		RuleDatasetScope: engine.RuleDatasetScope{DatasetIDs: []string{"ds_orders"}}, Assertions: polisher}}}
}

func TestQualificationAdmitsAgreeingStrongReading(t *testing.T) {
	result := orderResult(bigOrders("gt", true))
	author := &scriptedAuthor{rounds: []map[string][]engine.RuleAssertion{{"L1": bigOrders("gt", true)}}}
	qualifyRuleAssertions(context.Background(), result, orderFields(), nil, author, nil)
	q := result.AssertionQualification
	if len(q) != 1 || q[0].Status != engine.QualificationQualified || q[0].Source != "independent" || q[0].Rounds != 1 {
		t.Fatalf("qualification %+v", q)
	}
	// Every non-equivalent mutant is killed: > vs >=, a dropped status or
	// exclusion, no filter, an empty result.
	if q[0].Mutants == 0 || q[0].Killed != q[0].Mutants || q[0].BoundaryRows < 6 {
		t.Fatalf("mutants %d killed %d rows %d survivors %v", q[0].Mutants, q[0].Killed, q[0].BoundaryRows, q[0].Survivors)
	}
	if len(result.LogicCards[0].Assertions) != 3 || result.LogicCards[0].Assertions[2].ID != "a3" {
		t.Fatalf("admitted %+v", result.LogicCards[0].Assertions)
	}
}

func TestQualificationRewritesBoundaryMisreading(t *testing.T) {
	// The author first reads 大于 as >=; the boundary row AMOUNT=1000
	// separates it from the polisher's reading, the feedback names that row
	// and the second round corrects it.
	result := orderResult(bigOrders("gt", true))
	author := &scriptedAuthor{rounds: []map[string][]engine.RuleAssertion{
		{"L1": bigOrders("gte", true)}, {"L1": bigOrders("gt", true)},
	}}
	qualifyRuleAssertions(context.Background(), result, orderFields(), nil, author, nil)
	if author.calls != 2 {
		t.Fatalf("calls = %d", author.calls)
	}
	fb := strings.Join(author.feedback[1]["L1"], "\n")
	if !strings.Contains(fb, "AMOUNT=1000") {
		t.Fatalf("feedback lacks the boundary row: %s", fb)
	}
	q := result.AssertionQualification[0]
	if q.Status != engine.QualificationQualified || q.Rounds != 2 {
		t.Fatalf("qualification %+v", q)
	}
}

func TestQualificationDropsPersistentDispute(t *testing.T) {
	result := orderResult(bigOrders("gt", true))
	author := &scriptedAuthor{rounds: []map[string][]engine.RuleAssertion{{"L1": bigOrders("gte", true)}}}
	qualifyRuleAssertions(context.Background(), result, orderFields(), nil, author, nil)
	q := result.AssertionQualification[0]
	if author.calls != qualifyMaxRounds || q.Status != engine.QualificationDisputed || len(q.Disagreements) == 0 {
		t.Fatalf("calls %d qualification %+v", author.calls, q)
	}
	// The polisher's reading holds on its own, so it is kept for checking.
	if len(result.LogicCards[0].Assertions) != 3 || q.Source != "polisher" || len(result.Advice) != 1 || result.Advice[0].Target != engine.AdviceLogic || !strings.Contains(result.Advice[0].Issue, "暂按润色时的理解核对") {
		t.Fatalf("assertions %+v notes %v", result.LogicCards[0].Assertions, result.Advice)
	}
}

func TestQualificationReportsWeakAssertions(t *testing.T) {
	// rows_match alone cannot see an implementation that drops valid rows
	// (> 1000 written as > 1001, or an empty result): the author is asked
	// once to add coverage.
	weak := bigOrders("gt", false)
	result := orderResult(weak)
	author := &scriptedAuthor{rounds: []map[string][]engine.RuleAssertion{{"L1": weak}}}
	qualifyRuleAssertions(context.Background(), result, orderFields(), nil, author, nil)
	q := result.AssertionQualification[0]
	if q.Status != engine.QualificationWeak || len(q.Survivors) == 0 || author.calls != 2 {
		t.Fatalf("calls %d qualification %+v", author.calls, q)
	}
	if !strings.Contains(strings.Join(author.feedback[1]["L1"], ""), "covers") {
		t.Fatalf("feedback %v", author.feedback[1])
	}
	// Weak assertions are still admitted.
	if len(result.LogicCards[0].Assertions) != 2 {
		t.Fatalf("admitted %+v", result.LogicCards[0].Assertions)
	}
}

func TestQualificationWithoutAuthorTestsPolisherAssertions(t *testing.T) {
	result := orderResult(bigOrders("gt", true))
	qualifyRuleAssertions(context.Background(), result, orderFields(), nil, &scriptedAuthor{err: errors.New("down")}, nil)
	q := result.AssertionQualification[0]
	if q.Status != engine.QualificationUnavailable || q.Source != "polisher" || q.Killed == 0 || len(result.LogicCards[0].Assertions) != 3 {
		t.Fatalf("qualification %+v", q)
	}
}

func TestQualificationRejectsSelfContradiction(t *testing.T) {
	// covers demands every 已完成 order, rows_match only the big ones: the
	// reference built from the reading breaks its own covers assertion.
	bad := []engine.RuleAssertion{
		{Kind: engine.AssertionRowsMatch, DatasetID: "ds_orders", Description: "金额大于 1000", Conditions: []engine.AssertionCondition{{Field: "AMOUNT", Op: "gt", Value: 1000.0}}},
		{Kind: engine.AssertionCovers, DatasetID: "ds_orders", Description: "全部已完成订单", Conditions: []engine.AssertionCondition{{Field: "STATUS", Op: "eq", Value: "已完成"}}},
	}
	q, fb := qualifyReading(orderFields()["ds_orders"], "ds_orders", bad, nil)
	if q.Status != engine.QualificationInvalid || len(fb) == 0 {
		t.Fatalf("qualification %+v", q)
	}
}

func TestQualificationIgnoresGuardsOnlyOneReadingAdds(t *testing.T) {
	// The author adds "AMOUNT > 0" and "CHANNEL not null" the rule never
	// states; the readings would differ only on degenerate rows. The guards
	// are removed instead of disputing the rule.
	guarded := bigOrders("gt", true)
	guarded[0].Conditions = append(guarded[0].Conditions,
		engine.AssertionCondition{Field: "CHANNEL", Op: "is_not_null"}, engine.AssertionCondition{Field: "AMOUNT", Op: "gt", Value: 0.0})
	guarded = append(guarded, engine.RuleAssertion{Kind: engine.AssertionRowsMatch, DatasetID: "ds_orders", Description: "金额有效",
		Conditions: []engine.AssertionCondition{{Field: "AMOUNT", Op: "gte", Value: 0.0}}})
	result := orderResult(bigOrders("gt", true))
	author := &scriptedAuthor{rounds: []map[string][]engine.RuleAssertion{{"L1": guarded}}}
	qualifyRuleAssertions(context.Background(), result, orderFields(), nil, author, nil)
	q := result.AssertionQualification[0]
	if q.Status != engine.QualificationQualified || author.calls != 1 || !strings.Contains(q.Note, "CHANNEL 不为空") {
		t.Fatalf("calls %d qualification %+v", author.calls, q)
	}
	// The guard-only assertion is gone, the others lost their guards.
	if as := result.LogicCards[0].Assertions; len(as) != 3 || len(as[0].Conditions) != 2 {
		t.Fatalf("admitted %+v", as)
	}
	// A guard both readings share is part of the rule and stays.
	shared := bigOrders("gt", true)
	shared[0].Conditions = append(shared[0].Conditions, engine.AssertionCondition{Field: "AMOUNT", Op: "gt", Value: 0.0})
	a, b, stripped := reconcileGuards(shared, shared)
	if len(stripped) != 0 || len(a[0].Conditions) != 3 || len(b[0].Conditions) != 3 {
		t.Fatalf("stripped %v", stripped)
	}
}

func TestQualificationRewritesGuessedFlagValue(t *testing.T) {
	fields := orderFields()
	ds := fields["ds_orders"]
	ds.Fields = append(ds.Fields, optimizationField{Field: "SAMESTORE", Type: "string", SampleValues: []string{"Y", "N"}})
	fields["ds_orders"] = ds
	flag := func(v string) []engine.RuleAssertion {
		return []engine.RuleAssertion{{Kind: engine.AssertionRowsMatch, DatasetID: "ds_orders", Description: "只看同店",
			Conditions: []engine.AssertionCondition{{Field: "SAMESTORE", Op: "eq", Value: v}}}}
	}
	result := orderResult(flag("Y"))
	author := &scriptedAuthor{rounds: []map[string][]engine.RuleAssertion{{"L1": flag("是")}, {"L1": flag("Y")}}}
	qualifyRuleAssertions(context.Background(), result, fields, nil, author, nil)
	if author.calls != 2 || !strings.Contains(strings.Join(author.feedback[1]["L1"], ""), "已知取值：Y、N") {
		t.Fatalf("calls %d feedback %v", author.calls, author.feedback)
	}
	if q := result.AssertionQualification[0]; q.Status == engine.QualificationDisputed || q.Status == engine.QualificationInvalid {
		t.Fatalf("qualification %+v", q)
	}
}

func TestQualificationEquatesComplementaryKnownValues(t *testing.T) {
	fields := map[string]optimizationDataset{"ds_channel": {Name: "渠道实绩", Fields: []optimizationField{
		{Field: "orderStatus", Type: "string", SampleValues: []string{"CANCELLED", "SETTLED"}},
		{Field: "regionCode", Type: "string", SampleValues: []string{"EAST", "INTERNAL", "NORTH", "SOUTH", "WEST"}},
		{Field: "isValid", Type: "boolean"},
		{Field: "revenueWan", Type: "decimal"},
	}}}
	polisher := []engine.RuleAssertion{
		{Kind: engine.AssertionRowsExclude, DatasetID: "ds_channel", Description: "剔除作废单",
			Conditions: []engine.AssertionCondition{{Field: "orderStatus", Op: "eq", Value: "CANCELLED"}}},
		{Kind: engine.AssertionRowsExclude, DatasetID: "ds_channel", Description: "剔除内部抵销",
			Conditions: []engine.AssertionCondition{{Field: "regionCode", Op: "eq", Value: "INTERNAL"}}},
		{Kind: engine.AssertionRowsMatch, DatasetID: "ds_channel", Description: "仅有效记录",
			Conditions: []engine.AssertionCondition{{Field: "isValid", Op: "eq", Value: true}}},
	}
	independent := []engine.RuleAssertion{
		{Kind: engine.AssertionRowsMatch, DatasetID: "ds_channel", Description: "仅已结算",
			Conditions: []engine.AssertionCondition{{Field: "orderStatus", Op: "eq", Value: "SETTLED"}}},
		{Kind: engine.AssertionRowsMatch, DatasetID: "ds_channel", Description: "仅四大外部大区",
			Conditions: []engine.AssertionCondition{{Field: "regionCode", Op: "in", Value: []any{"EAST", "NORTH", "SOUTH", "WEST"}}}},
		{Kind: engine.AssertionRowsExclude, DatasetID: "ds_channel", Description: "排除无效记录",
			Conditions: []engine.AssertionCondition{{Field: "isValid", Op: "eq", Value: false}}},
		{Kind: engine.AssertionCovers, DatasetID: "ds_channel", Description: "全部纳入",
			Conditions: []engine.AssertionCondition{
				{Field: "orderStatus", Op: "eq", Value: "SETTLED"},
				{Field: "regionCode", Op: "ne", Value: "INTERNAL"},
				{Field: "isValid", Op: "eq", Value: true},
			}},
	}
	result := &engine.RuleOptimization{LogicCards: []engine.RuleCard{{
		Title: "有效外部结算汇总", Instruction: "剔除作废单与内部抵销，仅保留已结算外部有效记录",
		RuleDatasetScope: engine.RuleDatasetScope{DatasetIDs: []string{"ds_channel"}},
		Assertions:       polisher,
	}}}
	author := &scriptedAuthor{rounds: []map[string][]engine.RuleAssertion{{"L1": independent}}}
	qualifyRuleAssertions(context.Background(), result, fields, nil, author, nil)
	q := result.AssertionQualification[0]
	if q.Status != engine.QualificationQualified || len(q.Disagreements) > 0 || author.calls != 1 {
		t.Fatalf("expected qualified in 1 round with 0 disagreements, got calls=%d q=%+v", author.calls, q)
	}
}

// overtimeFields 是工单表的字段字典。
func overtimeFields() map[string]optimizationDataset {
	return map[string]optimizationDataset{"tickets": {Name: "售后工单", Fields: []optimizationField{
		{Field: "status", Label: "数据状态", Type: "string", SampleValues: []string{"作废", "有效"}},
		{Field: "late", Label: "是否超时", Type: "string", SampleValues: []string{"否", "是"}},
		{Field: "cnt", Label: "工单数", Type: "decimal"},
	}}}
}

// overtimeTotals 是「工单数」与其中「超时工单数」两项合计；valid 为真时都限定有效记录。
func overtimeTotals(valid bool) []engine.RuleAssertion {
	var base []engine.AssertionCondition
	if valid {
		base = []engine.AssertionCondition{{Field: "status", Op: "eq", Value: "有效"}}
	}
	return []engine.RuleAssertion{
		{Kind: engine.AssertionTotal, DatasetID: "tickets", Description: "工单数合计", ResultField: "工单数", SourceField: "cnt", Conditions: base},
		{Kind: engine.AssertionTotal, DatasetID: "tickets", Description: "超时工单数合计", ResultField: "超时工单数", SourceField: "cnt",
			Conditions: append(append([]engine.AssertionCondition{}, base...), engine.AssertionCondition{Field: "late", Op: "eq", Value: "是"})},
	}
}

// TestPartialTotalsAreAdmitted 比率规则同时统计全部与其中一部分时，两项合计并不矛盾，都要保留；
// 统计漏掉自身条件的错误实现必须能被发现。
func TestPartialTotalsAreAdmitted(t *testing.T) {
	filter := engine.RuleAssertion{Kind: engine.AssertionRowsMatch, DatasetID: "tickets", Description: "只取有效", Conditions: []engine.AssertionCondition{{Field: "status", Op: "eq", Value: "有效"}}}
	for name, as := range map[string][]engine.RuleAssertion{
		"没有筛选":    overtimeTotals(false),
		"合计各带筛选":  overtimeTotals(true),
		"另有筛选核对项": append(overtimeTotals(true), filter),
	} {
		q, fb := qualifyReading(overtimeFields()["tickets"], "tickets", as, nil)
		if q.Status != engine.QualificationQualified || q.Killed != q.Mutants || len(fb) > 0 {
			t.Errorf("%s: %+v %v", name, q, fb)
		}
	}
	// 合计没有写明筛选条件，与筛选口径不一致，仍须退回。
	if q, _ := qualifyReading(overtimeFields()["tickets"], "tickets", append(overtimeTotals(false), filter), nil); q.Status != engine.QualificationInvalid {
		t.Errorf("a total that ignores the filter: %+v", q)
	}
}

// TestPartialTotalCatchesMissingCondition 超时工单数漏了条件、等于全部工单数时，加工核验不通过。
func TestPartialTotalCatchesMissingCondition(t *testing.T) {
	src := conclusionDatasetInput{ID: "d1", Columns: []engine.Column{{Field: "late", Type: "string"}, {Field: "cnt", Type: "decimal"}},
		Rows: []body{{"late": "是", "cnt": "3"}, {"late": "否", "cnt": "7"}}}
	p := &processedDataset{ID: "p1", Source: "d1", InputSource: []int{1, 2}, Lineage: [][]int{{1, 2}},
		Columns: []engine.Column{{Field: "工单数", Type: "decimal"}, {Field: "超时工单数", Type: "decimal"}}, Rows: []body{{"工单数": "10", "超时工单数": "10"}}}
	late := overtimeTotals(false)[1]
	if r := evaluateAssertion(late, src, p); r.Status != assertionFailed {
		t.Fatalf("%+v", r)
	}
	p.Rows[0]["超时工单数"] = "3"
	if r := evaluateAssertion(late, src, p); r.Status != assertionPassed {
		t.Fatalf("%+v", r)
	}
}

// TestMissingPartialTotalIsRequested 规则写明取值却没有核对项时，请复核者补写一次；补写后保留。
func TestMissingPartialTotalIsRequested(t *testing.T) {
	result := &engine.RuleOptimization{LogicCards: []engine.RuleCard{{Title: "超时率", Instruction: "按区域统计工单数合计，以及「是否超时」为「是」的工单数合计，超时率等于两者相除",
		RuleDatasetScope: engine.RuleDatasetScope{DatasetIDs: []string{"tickets"}}}}}
	author := &scriptedAuthor{rounds: []map[string][]engine.RuleAssertion{{"L1": overtimeTotals(false)[:1]}, {"L1": overtimeTotals(false)}}}
	qualifyRuleAssertions(context.Background(), result, overtimeFields(), nil, author, nil)
	if author.calls != 2 || !strings.Contains(strings.Join(author.feedback[1]["L1"], ""), "「是否超时」为「是」") {
		t.Fatalf("calls %d feedback %v", author.calls, author.feedback)
	}
	if len(result.LogicCards[0].Assertions) != 2 || result.AssertionQualification[0].Status != engine.QualificationQualified {
		t.Fatalf("%+v %+v", result.LogicCards[0].Assertions, result.AssertionQualification)
	}
	if got := uncheckedValues(overtimeFields()["tickets"], "按区域统计工单数，是否超时不影响结果", nil); len(got) != 0 {
		t.Fatal(got)
	}
}
