package platform

import (
	"context"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// storeFields is the field dictionary of a store completion table.
func storeFields() map[string]optimizationDataset {
	return map[string]optimizationDataset{"ds_store": {Name: "门店", Fields: []optimizationField{
		{Field: "STORE", Label: "门店", Type: "string"}, {Field: "RATE", Label: "完成率", Type: "decimal"},
		{Field: "PROFIT", Label: "利润", Type: "decimal"},
		{Field: "SALES", Label: "销售额", Type: "decimal"}, {Field: "TARGET", Label: "目标", Type: "decimal"},
		{Field: "FLAG", Label: "同店标志", Type: "string", SampleValues: []string{"Y", "N"}},
	}}}
}

// rateStatements is "销售额/目标 低于 90% 写「未达标」，其余不输出" for
// same-store objects (FLAG = Y), with the rate rounded to two decimals.
func rateStatements() []engine.StatementAssertion {
	obj := []engine.StatementObject{{Name: "{STORE}", Conditions: []engine.AssertionCondition{{Field: "FLAG", Op: "eq", Value: "Y"}}}}
	rate := "round({SALES} / {TARGET} * 100, 2)"
	return []engine.StatementAssertion{
		{ID: "s1", Kind: engine.StatementKind, Description: "未达标", Objects: obj, When: rate + " < 90", Group: "完成", Priority: 1,
			Keywords: []string{"未达标"}, Values: []engine.StatementValue{{Expr: rate, Unit: "%"}}},
		{ID: "s2", Kind: engine.StatementKind, Description: "其余不输出", Objects: obj, When: rate + " >= 90", Group: "完成", Priority: 2,
			Expect: engine.StatementAbsent, Keywords: []string{"未达标"}},
	}
}

func TestStatementQualificationIgnoresDegenerateRowsGuardsAndRounding(t *testing.T) {
	// The independent reading compares the unrounded rate, adds a TARGET > 0
	// guard and only reads same-store rows: none of it is a disagreement,
	// and rows with TARGET <= 0 are no gap.
	spec := []statementBranchSpec{
		{Group: "g", Priority: 1, When: `{同店标志} == "Y" and {目标} > 0 and {销售额} / {目标} * 100 < 90`, Description: "未达标"},
		{Group: "g", Priority: 2, Expect: "absent"},
	}
	q, findings := qualifyStatements(rateStatements(), spec, storeResolve(), 1)
	if q.Status != engine.QualificationQualified || len(findings) != 0 {
		t.Fatalf("q %+v", q)
	}
}

func TestStatementQualificationUsesKnownValuesAndObjectScope(t *testing.T) {
	// The rule also says new stores (N) get 「新店不考核」; the statements
	// have no branch for them. Rows are sampled from the known values Y/N
	// only, and the statements' Y scope keeps them off N rows.
	spec := []statementBranchSpec{
		{Group: "g", Priority: 1, When: `{FLAG} == "N"`, Description: "新店不考核"},
		{Group: "g", Priority: 2, When: "{SALES} / {TARGET} * 100 < 90", Description: "未达标"},
		{Group: "g", Priority: 3, Expect: "absent"},
	}
	q, _ := qualifyStatements(rateStatements(), spec, storeResolve(), 1)
	all := strings.Join(q.Disagreements, "")
	if q.Status != engine.QualificationDisputed || !strings.Contains(all, "FLAG=N") || strings.Contains(all, "其他") {
		t.Fatalf("q %+v", q)
	}
}

func TestStatementQualificationRejectsUnknownSpecFieldsAndSkipsSameChecks(t *testing.T) {
	spec := []statementBranchSpec{{Group: "g", Priority: 1, When: "{月累计完成率} < 90"}, {Group: "g", Priority: 2, Expect: "absent"}}
	q, _ := qualifyStatements(rateStatements(), spec, storeResolve(), 1)
	if q.Status != engine.QualificationUnavailable || len(q.Disagreements) != 0 || !strings.Contains(q.Note, "月累计完成率") {
		t.Fatalf("q %+v", q)
	}
	// The same branch listed twice (once per object list) is no mutant.
	dup := append(rateStatements(), rateStatements()...)
	q, _ = qualifyStatements(dup, nil, storeResolve(), 1)
	if q.Killed != q.Mutants || len(q.Survivors) != 0 {
		t.Fatalf("q %+v", q)
	}
	// An undeclared {ctx:…} metric is off the dictionary too; a declared
	// one and a 数据集名称.字段 reference resolve.
	spec = []statementBranchSpec{{Group: "g", Priority: 1, When: "{ctx:完成率} < 90"}, {Group: "g", Priority: 2, Expect: "absent"}}
	if q, _ = qualifyStatements(rateStatements(), spec, storeResolve(), 1); q.Status != engine.QualificationUnavailable {
		t.Fatalf("q %+v", q)
	}
	env := newStmtEnv(storeFields(), []string{"ds_store"}, []engine.StatementContextVar{{Name: "完成率"}})
	if _, ok := env.strict("ctx:完成率"); !ok {
		t.Fatal("declared ctx rejected")
	}
	if f, ok := env.strict("门店.销售额"); !ok || f != "SALES" {
		t.Fatalf("qualified field %q %v", f, ok)
	}
}

func TestStatementQualificationComparesOnlyObjectRowsAndConditionalOutput(t *testing.T) {
	// The reader ignores the Y scope (reads total and N rows as stores) and
	// lists an always-written headline: no disagreement, since neither is
	// a claim about the statements' objects or a decision.
	spec := []statementBranchSpec{
		{Group: "head", Priority: 1, Description: "全部门店销售额合计"},
		{Group: "g", Priority: 1, When: "{SALES} / {TARGET} * 100 < 90", Description: "未达标"},
		{Group: "g", Priority: 2, Expect: "absent"},
	}
	q, _ := qualifyStatements(rateStatements(), spec, storeResolve(), 1)
	if q.Status != engine.QualificationQualified {
		t.Fatalf("q %+v", q)
	}
}

// completion is "完成率低于 90% 写「未达标」，否则不输出", with op for 低于.
func completion(op string) []engine.StatementAssertion {
	obj := []engine.StatementObject{{Name: "{STORE}", Conditions: []engine.AssertionCondition{{Field: "STORE", Op: "is_not_null"}}}}
	return []engine.StatementAssertion{
		{ID: "s1", Kind: engine.StatementKind, DatasetID: "ds_store", Description: "完成率低于90%写未达标", Objects: obj,
			When: "{RATE} " + op + " 90", Group: "达标", Priority: 1, Keywords: []string{"未达标"}, Values: []engine.StatementValue{{Expr: "{RATE}", Unit: "%"}}},
		{ID: "s2", Kind: engine.StatementKind, DatasetID: "ds_store", Description: "其余不输出", Objects: obj,
			Group: "达标", Priority: 2, Expect: engine.StatementAbsent, Keywords: []string{"未达标"}},
	}
}

// completionSpec is the independent reading of the same rule.
func completionSpec(op string) []statementBranchSpec {
	return []statementBranchSpec{
		{Group: "完成", Priority: 1, When: "{完成率} " + op + " 90", Expect: "present", Description: "未达标"},
		{Group: "完成", Priority: 2, Expect: "absent", Description: "不输出"},
	}
}

func storeResult(sts []engine.StatementAssertion) *engine.RuleOptimization {
	return &engine.RuleOptimization{LogicCards: []engine.RuleCard{{Title: "门店达标", Instruction: "完成率低于 90% 的门店写「未达标」并展示完成率，其余不输出",
		RuleDatasetScope: engine.RuleDatasetScope{DatasetIDs: []string{"ds_store"}}, Statements: sts}}}
}

func storeResolve() stmtEnv {
	return newStmtEnv(storeFields(), []string{"ds_store"}, nil)
}

func TestStatementQualificationAgreement(t *testing.T) {
	q, findings := qualifyStatements(completion("<"), completionSpec("<"), storeResolve(), 1)
	if q.Status != engine.QualificationQualified || len(findings) != 0 || q.Killed != q.Mutants || q.SampleRows < 10 {
		t.Fatalf("q %+v findings %v", q, findings)
	}
}

func TestStatementQualificationFindsShiftedThreshold(t *testing.T) {
	// 低于 read as <= : the row RATE=90 separates the readings. The spec
	// uses the label 完成率 for the same field; it resolves to RATE.
	q, findings := qualifyStatements(completion("<"), completionSpec("<="), storeResolve(), 1)
	if q.Status != engine.QualificationDisputed || len(findings) == 0 || !strings.Contains(strings.Join(q.Disagreements, ""), "RATE=90）") {
		t.Fatalf("q %+v", q)
	}
}

func TestStatementQualificationAcceptsFinerSplit(t *testing.T) {
	// The statements split 未达标 by profit sign (two wordings); the
	// independent reading has one branch. One refines the other: no dispute.
	sts := completion("<")
	loss := sts[0]
	loss.ID, loss.When, loss.Keywords, loss.Priority = "s3", "{RATE} < 90 and {PROFIT} < 0", []string{"未达标", "亏损"}, 0
	sts = append([]engine.StatementAssertion{loss}, sts...)
	q, _ := qualifyStatements(sts, completionSpec("<"), storeResolve(), 1)
	if len(q.Disagreements) != 0 {
		t.Fatalf("q %+v", q)
	}
}

func TestStatementQualificationFindsGapsAndUndetectableBranches(t *testing.T) {
	// No "otherwise" branch: rows with RATE >= 90 get no decision.
	gap := completion("<")[:1]
	q, _ := qualifyStatements(gap, nil, storeResolve(), 1)
	if len(q.Gaps) != 1 || q.Status != engine.QualificationUnavailable {
		t.Fatalf("q %+v", q)
	}
	// An absent branch whose keywords miss the present wording cannot see
	// 未达标 written where nothing is due.
	weak := completion("<")
	weak[1].Keywords = []string{"不达标"}
	q, findings := qualifyStatements(weak, completionSpec("<"), storeResolve(), 1)
	if q.Status != engine.QualificationWeak || len(q.Survivors) == 0 || !strings.Contains(strings.Join(findings, ""), "keywords") {
		t.Fatalf("q %+v", q)
	}
}

func TestStatementQualificationSupportsAggregatesAndParams(t *testing.T) {
	sts := completion("<")
	sts[0].When = "sum({PROFIT}) < 0 and {param:month.month} > 1"
	spec := []statementBranchSpec{{Group: "g", Priority: 1, When: "sum({利润}) < 0 and {param:month.month} > 1"}, {Group: "g", Priority: 2, Expect: "absent"}}
	q, _ := qualifyStatements(sts, spec, storeResolve(), 1)
	if q.Status == engine.QualificationInvalid || len(q.Disagreements) != 0 {
		t.Fatalf("q %+v", q)
	}
}

// scriptedReviser answers revisions in order.
type scriptedReviser struct {
	spec      []statementBranchSpec
	revisions [][]engine.StatementAssertion
	calls     int
	findings  [][]string
}

func (r *scriptedReviser) readBranches(context.Context, []qualifyCard, map[string]optimizationDataset, []body, []engine.StatementContextVar) (map[string][]statementBranchSpec, error) {
	return map[string][]statementBranchSpec{"L1": r.spec}, nil
}

func (r *scriptedReviser) reviseStatements(_ context.Context, _ qualifyCard, _ []engine.StatementAssertion, findings []string, _ map[string]optimizationDataset, _ []body, _ []engine.StatementContextVar) ([]engine.StatementAssertion, error) {
	r.findings = append(r.findings, findings)
	out := r.revisions[min(r.calls, len(r.revisions)-1)]
	r.calls++
	return out, nil
}

func TestStatementQualificationAdoptsBetterRevision(t *testing.T) {
	// The polisher wrote <= for 低于; the independent reading says <; the
	// reviser corrects it and the revision is adopted.
	result := storeResult(completion("<="))
	reviser := &scriptedReviser{spec: completionSpec("<"), revisions: [][]engine.StatementAssertion{completion("<")}}
	qualifyRuleStatements(context.Background(), result, storeFields(), nil, reviser, nil)
	q := result.StatementQualification[0]
	if !q.Revised || q.Status != engine.QualificationQualified || reviser.calls != 1 || result.LogicCards[0].Statements[0].When != "{RATE} < 90" {
		t.Fatalf("q %+v when %q", q, result.LogicCards[0].Statements[0].When)
	}
	if !strings.Contains(strings.Join(reviser.findings[0], ""), "RATE=90") {
		t.Fatalf("findings %v", reviser.findings)
	}
}

func TestStatementQualificationKeepsOriginalWhenRevisionIsNotBetter(t *testing.T) {
	// The reviser keeps <= (it judges the statements right): the dispute
	// stays, the statements are kept and a validation note is written.
	result := storeResult(completion("<="))
	dropped := completion("<")
	dropped[0].Objects = []engine.StatementObject{{Name: "华东店", Conditions: []engine.AssertionCondition{{Field: "STORE", Op: "eq", Value: "华东店"}}}}
	dropped[1].Objects = dropped[0].Objects
	reviser := &scriptedReviser{spec: completionSpec("<"), revisions: [][]engine.StatementAssertion{completion("<="), dropped}}
	qualifyRuleStatements(context.Background(), result, storeFields(), nil, reviser, nil)
	q := result.StatementQualification[0]
	if q.Revised || q.Status != engine.QualificationDisputed || reviser.calls != stmtMaxRevisions || result.LogicCards[0].Statements[0].When != "{RATE} <= 90" {
		t.Fatalf("q %+v", q)
	}
	if len(result.ValidationNotes) != 1 || !strings.Contains(result.ValidationNotes[0], "表述判定存在两种理解") {
		t.Fatalf("notes %v", result.ValidationNotes)
	}
}

func TestStatementQualificationFlagsBranchesWithTheSameCheck(t *testing.T) {
	// The ≥ 90 branch was given the < 90 branch's keyword (a polisher slip):
	// different conditions, same check — writing either passes both.
	sts := rateStatements()
	sts[1].Expect, sts[1].Values = engine.StatementPresent, sts[0].Values
	q, findings := qualifyStatements(sts, nil, storeResolve(), 1)
	if q.Killed == q.Mutants || len(findings) == 0 {
		t.Fatalf("q %+v", q)
	}
}

// TestDropUnconditionalAgainstReading checks the guard for a condition the
// polisher could not express: a lone conditional present branch (or present
// plus absent branches) in the reading removes a stand-alone unconditional
// present statement; several conditional present branches without absent
// ones, an unconditional reader branch, grouped and absent statements are
// left alone.
func TestDropUnconditionalAgainstReading(t *testing.T) {
	sts := []engine.StatementAssertion{
		{ID: "s1", Kind: engine.StatementKind, Description: "升级客户输出升级文案", Expect: "present"},
		{ID: "s2", Kind: engine.StatementKind, Description: "分组分支", Group: "g", Expect: "present"},
		{ID: "s3", Kind: engine.StatementKind, Description: "不输出", Expect: "absent"},
	}
	upgrade := []statementBranchSpec{{When: "nth_last(1, {P}, {L}) > nth_last(2, {P}, {L})", Expect: "present"}}
	kept, dropped := dropUnconditionalAgainstReading(sts, upgrade)
	if len(kept) != 2 || len(dropped) != 1 || dropped[0] != "升级客户输出升级文案" {
		t.Fatalf("kept=%+v dropped=%v", kept, dropped)
	}
	withAbsent := []statementBranchSpec{{When: "{x} > 1", Expect: "present"}, {When: "{x} > 2", Expect: "present"}, {When: "{x} <= 1", Expect: "absent"}}
	if _, dropped := dropUnconditionalAgainstReading(sts, withAbsent); len(dropped) != 1 {
		t.Fatalf("present+absent reading: dropped=%v", dropped)
	}
	for name, spec := range map[string][]statementBranchSpec{
		"split cover":   {{When: "{x} >= 90", Expect: "present"}, {When: "{x} < 90", Expect: "present"}},
		"unconditional": {{When: "", Expect: "present"}, {When: "{x} < 90", Expect: "present"}},
		"absent only":   {{When: "{x} < 90", Expect: "absent"}},
	} {
		if kept, dropped := dropUnconditionalAgainstReading(sts, spec); len(dropped) != 0 || len(kept) != 3 {
			t.Fatalf("%s: dropped=%v", name, dropped)
		}
	}
}

func TestQualifyStatementsMultiPeriodConditionalSum(t *testing.T) {
	fields := map[string]optimizationDataset{
		"ds_actual": {Name: "实绩", Fields: []optimizationField{
			{Field: "periodYm", Type: "string", SampleValues: []string{"2025-10", "2026-10"}},
			{Field: "orderStatus", Type: "string", SampleValues: []string{"CANCELLED", "SETTLED"}},
			{Field: "regionCode", Type: "string", SampleValues: []string{"EAST", "INTERNAL", "SOUTH"}},
			{Field: "regionName", Type: "string"},
			{Field: "revenueWan", Type: "decimal"},
			{Field: "profitWan", Type: "decimal"},
		}},
		"ds_target": {Name: "目标", Fields: []optimizationField{
			{Field: "regionCode", Type: "string"},
			{Field: "targetRevenueWan", Type: "decimal"},
		}},
	}
	env := newStmtEnv(fields, []string{"ds_actual", "ds_target"}, nil)
	spec := []statementBranchSpec{
		{Group: "分级", Priority: 1, Expect: "present", Description: "亏损预警",
			When: `sum(if({periodYm} == "2026-10", {profitWan}, 0)) < 0`},
		{Group: "分级", Priority: 2, Expect: "present", Description: "规模未达标",
			When: `sum(if({periodYm} == "2026-10", {profitWan}, 0)) >= 0 and sum(if({periodYm} == "2026-10", {revenueWan}, 0)) / {targetRevenueWan} * 100 < 100`},
		{Group: "分级", Priority: 3, Expect: "present", Description: "增收不增利",
			When: `sum(if({periodYm} == "2026-10", {profitWan}, 0)) >= 0 and sum(if({periodYm} == "2026-10", {revenueWan}, 0)) / {targetRevenueWan} * 100 >= 100 and (sum(if({periodYm} == "2026-10", {profitWan}, 0)) - sum(if({periodYm} == "2025-10", {profitWan}, 0))) / abs(sum(if({periodYm} == "2025-10", {profitWan}, 0))) * 100 <= 0`},
		{Group: "分级", Priority: 4, Expect: "present", Description: "高质量达标",
			When: `sum(if({periodYm} == "2026-10", {profitWan}, 0)) >= 0 and sum(if({periodYm} == "2026-10", {revenueWan}, 0)) / {targetRevenueWan} * 100 >= 100 and (sum(if({periodYm} == "2026-10", {profitWan}, 0)) - sum(if({periodYm} == "2025-10", {profitWan}, 0))) / abs(sum(if({periodYm} == "2025-10", {profitWan}, 0))) * 100 > 0`},
	}
	// Broken polisher statements filtering only 2026-10 and checking sum({profitWan}) <= 0 must be caught.
	brokenObj := []engine.StatementObject{{Name: "{regionName}", Conditions: []engine.AssertionCondition{
		{Field: "periodYm", Op: "eq", Value: "2026-10"},
		{Field: "orderStatus", Op: "eq", Value: "SETTLED"},
	}}}
	broken := []engine.StatementAssertion{
		{ID: "s1", Kind: engine.StatementKind, DatasetID: "ds_actual", Group: "分级", Priority: 1, Expect: "present",
			When: "sum({profitWan}) < 0", Objects: brokenObj, Keywords: []string{"亏损红线预警"}, Forbidden: []string{"规模未达标", "增收不增利", "高质量达标"}},
		{ID: "s2", Kind: engine.StatementKind, DatasetID: "ds_actual", Group: "分级", Priority: 2, Expect: "present",
			When: "sum({profitWan}) >= 0 and sum({revenueWan}) / {ds_target:targetRevenueWan} * 100 < 100", Objects: brokenObj, Keywords: []string{"规模未达标"}, Forbidden: []string{"亏损红线预警", "增收不增利", "高质量达标"}},
		{ID: "s3", Kind: engine.StatementKind, DatasetID: "ds_actual", Group: "分级", Priority: 3, Expect: "present",
			When: "sum({profitWan}) >= 0 and sum({revenueWan}) / {ds_target:targetRevenueWan} * 100 >= 100 and sum({profitWan}) <= 0", Objects: brokenObj, Keywords: []string{"增收不增利"}, Forbidden: []string{"亏损红线预警", "规模未达标", "高质量达标"}},
		{ID: "s4", Kind: engine.StatementKind, DatasetID: "ds_actual", Group: "分级", Priority: 4, Expect: "present",
			When: "sum({profitWan}) >= 0 and sum({revenueWan}) / {ds_target:targetRevenueWan} * 100 >= 100 and sum({profitWan}) > 0", Objects: brokenObj, Keywords: []string{"高质量达标"}, Forbidden: []string{"亏损红线预警", "规模未达标", "增收不增利"}},
	}
	bq, _ := qualifyStatements(broken, spec, env, 1)
	if bq.Status != engine.QualificationDisputed || len(bq.Disagreements) == 0 {
		t.Fatalf("expected broken single-period statement to be disputed, got %+v", bq)
	}

	// Correct two-period statements must qualify cleanly with 0 disagreements and 0 gaps.
	twoPeriodObj := []engine.StatementObject{{Name: "{regionName}", Conditions: []engine.AssertionCondition{
		{Field: "periodYm", Op: "in", Value: []any{"2026-10", "2025-10"}},
		{Field: "orderStatus", Op: "eq", Value: "SETTLED"},
	}}}
	good := []engine.StatementAssertion{
		{ID: "s1", Kind: engine.StatementKind, DatasetID: "ds_actual", Group: "分级", Priority: 1, Expect: "present",
			When: `sum(if({periodYm} == "2026-10", {profitWan}, 0)) < 0`, Objects: twoPeriodObj, Keywords: []string{"亏损红线预警"}, Forbidden: []string{"规模未达标", "增收不增利", "高质量达标"}},
		{ID: "s2", Kind: engine.StatementKind, DatasetID: "ds_actual", Group: "分级", Priority: 2, Expect: "present",
			When: `sum(if({periodYm} == "2026-10", {profitWan}, 0)) >= 0 and round(sum(if({periodYm} == "2026-10", {revenueWan}, 0)) / {ds_target:targetRevenueWan} * 100, 2) < 100`, Objects: twoPeriodObj, Keywords: []string{"规模未达标"}, Forbidden: []string{"亏损红线预警", "增收不增利", "高质量达标"}},
		{ID: "s3", Kind: engine.StatementKind, DatasetID: "ds_actual", Group: "分级", Priority: 3, Expect: "present",
			When: `sum(if({periodYm} == "2026-10", {profitWan}, 0)) >= 0 and round(sum(if({periodYm} == "2026-10", {revenueWan}, 0)) / {ds_target:targetRevenueWan} * 100, 2) >= 100 and round((sum(if({periodYm} == "2026-10", {profitWan}, 0)) - sum(if({periodYm} == "2025-10", {profitWan}, 0))) / abs(sum(if({periodYm} == "2025-10", {profitWan}, 0))) * 100, 2) <= 0`, Objects: twoPeriodObj, Keywords: []string{"增收不增利"}, Forbidden: []string{"亏损红线预警", "规模未达标", "高质量达标"}},
		{ID: "s4", Kind: engine.StatementKind, DatasetID: "ds_actual", Group: "分级", Priority: 4, Expect: "present",
			When: `sum(if({periodYm} == "2026-10", {profitWan}, 0)) >= 0 and round(sum(if({periodYm} == "2026-10", {revenueWan}, 0)) / {ds_target:targetRevenueWan} * 100, 2) >= 100 and round((sum(if({periodYm} == "2026-10", {profitWan}, 0)) - sum(if({periodYm} == "2025-10", {profitWan}, 0))) / abs(sum(if({periodYm} == "2025-10", {profitWan}, 0))) * 100, 2) > 0`, Objects: twoPeriodObj, Keywords: []string{"高质量达标"}, Forbidden: []string{"亏损红线预警", "规模未达标", "增收不增利"}},
	}
	gq, gfindings := qualifyStatements(good, spec, env, 1)
	if gq.Status != engine.QualificationQualified || len(gfindings) > 0 {
		t.Fatalf("expected good multi-period statements to qualify cleanly, got q=%+v findings=%v", gq, gfindings)
	}
}

