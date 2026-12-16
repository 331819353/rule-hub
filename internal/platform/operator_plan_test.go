package platform

import (
	"encoding/json"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// TestOperatorCandidateChanges 使用真实的授权字典和编制流程检查共享节点、隔离、旧版本及依赖变更。不调用外部端点。
func TestOperatorCandidateChanges(t *testing.T) {
	s := &Server{}
	table := engine.Table{ID: "tbl_daily", SourceID: "src_daily", Kind: "apiResult", Fields: []engine.Field{
		{ID: "id", Alias: "业务编号", Type: "string"}, {ID: "amount", Alias: "金额", Type: "decimal"}, {ID: "month", Alias: "月份", Type: "string"},
	}}
	cfg := apiInputDatasetFilterConfig(nil)
	raw, _ := json.Marshal(cfg)
	rq := &request{tenant: apiInputTenant(table), ownerMode: true}
	review := &ruleReview{Rules: []engine.RuleCoverage{{RuleID: "r", Kind: "logic", Applied: []string{"daily"}}}, Datasets: map[string]string{"daily": "日报"}}
	m := engine.Measure{Label: "月报", Rules: []string{"r"}, Left: engine.MeasureInput{Dataset: "daily", Op: "sum", Field: "amount", By: []string{"id"}, Month: "month"}, Formula: "value"}
	other := m
	other.Label = "销售额"
	c := compilationCandidate{Package: executionPackage{Measures: []engine.Measure{m}}, Independent: []engine.Measure{other}}
	freeze := func() {
		t.Helper()
		if err := s.freezeOperators(rq, cfg, raw, review, &c); err != nil {
			t.Fatal(err)
		}
		payload, _ := json.Marshal(c)
		var copy compilationCandidate
		if json.Unmarshal(payload, &copy) != nil || !s.validExecutionPlan(rq.tenant, cfg, raw, copy.Package, review.Rules) || jsonFingerprint(copy) != jsonFingerprint(c) {
			t.Fatal("round trip changed candidate")
		}
	}
	freeze()
	initial := c.Package
	c.Package.Measures[0].SameSnapshot = true
	if s.freezeOperators(rq, cfg, raw, review, &c) == nil {
		t.Fatal("unproven snapshot accepted")
	}
	c.Package.Measures[0].SameSnapshot = false
	legacy := initial
	legacy.Plan.Format, legacy.Plan.Compiler, legacy.Plan.Graph, legacy.Plan.InputDigest = "rule-plan/v1", "measures/v1", nil, s.planDependencies(rq.tenant, cfg, raw)
	if !s.validExecutionPlan(rq.tenant, cfg, raw, legacy, review.Rules) || !initial.Plan.QueryBlocks[0].Scoped || initial.Plan.QueryBlocks[0].SQL != "" {
		t.Fatal("legacy compatibility or API route")
	}
	index := 0
	if err := applyOperatorEdit(&c, operatorEdit{Metric: &index, Fork: "预警", Step: &engine.OperatorStep{Op: "rank", Order: "asc"}}); err != nil {
		t.Fatal(err)
	}
	freeze()
	index = 1
	if err := applyOperatorEdit(&c, operatorEdit{Metric: &index, Step: &engine.OperatorStep{Op: "limit", N: 5}}); err != nil {
		t.Fatal(err)
	}
	freeze()
	p := c.Package
	if len(p.Plan.QueryBlocks) != 1 || initial.Plan.InputDigest == p.Plan.InputDigest || p.Plan.Graph.Roots[0] != initial.Plan.Graph.Roots[0] || len(initial.Measures[0].Steps) != 0 || len(c.Independent[1].Steps) != 2 || len(p.Measures[0].Steps) != 0 {
		t.Fatal("unexpected branch mutation")
	}
	if !strings.Contains(s.businessChecks(rq, cfg, review, p)[1], "前 5 项") || s.operatorView(rq, cfg, review, p)["shared"].(int) != 1 {
		t.Fatal("review does not match plan")
	}
	filter := &engine.Predicate{Field: "id", Op: "ne", Value: "退货"}
	if err := applyOperatorEdit(&c, operatorEdit{Metric: &index, Filter: filter, Shared: true}); err != nil {
		t.Fatal(err)
	}
	freeze()
	if len(c.Package.Measures[0].Left.Where) != 1 || len(c.Independent[1].Left.Where) != 1 || len(p.Measures[1].Left.Where) != 0 || len(c.Package.Plan.QueryBlocks) != 1 {
		t.Fatal("shared edit")
	}
	if err := applyOperatorEdit(&c, operatorEdit{Metric: &index, Filter: filter}); err != nil {
		t.Fatal(err)
	}
	freeze()
	if len(c.Package.Measures[0].Left.Where) != 1 || len(c.Package.Plan.QueryBlocks) != 2 {
		t.Fatal("filter leaked to monthly report")
	}
	if err := applyOperatorEdit(&c, operatorEdit{Metric: &index, Filter: filter, Step: &engine.OperatorStep{Op: "rank", Order: "asc"}}); err == nil {
		t.Fatal("ambiguous edit accepted")
	}
	if !s.validExecutionPlan(rq.tenant, cfg, raw, initial, review.Rules) {
		t.Fatal("old candidate was mutated")
	}
	c.Package.Measures[1].Steps[1].N = 2
	if s.validExecutionPlan(rq.tenant, cfg, raw, c.Package, review.Rules) {
		t.Fatal("modified definition accepted")
	}
	rq.tenant.ResultRegistrations[table.ID].API.RecordsPath = "/changed"
	for _, old := range []executionPackage{initial, legacy} {
		if s.validExecutionPlan(rq.tenant, cfg, raw, old, review.Rules) {
			t.Fatal("stale source accepted")
		}
	}
	rq.ownerMode = false
	if s.freezeOperators(rq, cfg, raw, review, &c) == nil {
		t.Fatal("field revocation ignored")
	}
}

// TestOperatorMonthRequests 只拆分已绑定的参数，每月读取时核对月份，保留其他条件与原参数。
func TestOperatorMonthRequests(t *testing.T) {
	table := engine.Table{ID: "tbl_daily", SourceID: "src_daily", Kind: "apiResult", Fields: []engine.Field{{ID: "month", Type: "string"}}}
	b, ok := (&Server{}).resolveTable(apiInputTenant(table), table.ID)
	if !ok {
		t.Fatal("no registration")
	}
	ds := apiInputDatasetFilterConfig([]engine.DatasetAPIInputFilter{{Input: "/area"}}).Datasets[0]
	in := engine.MeasureInput{Dataset: ds.DatasetID, Op: "sum", Field: "x", Month: "month", SplitMonthInput: "/area"}
	blocks := []engine.QueryBlock{{Input: &in}, {Input: &in}}
	read, err := planOperatorRead(ds, b, blocks)
	if err != nil {
		t.Fatal(err)
	}
	params := map[string]any{"/area": "2026-11,2025-11,2026-11", "/org": "A"}
	requests, err := read.monthRequests(params)
	if err != nil || len(requests) != 2 || requests[1]["/org"] != "A" || requests[0]["/area"] != "2026-11" || requests[1]["/area"] != "2025-11" || params["/area"] == requests[0]["/area"] {
		t.Fatal("incorrect authorized month requests", err)
	}
	if !read.matchesMonth(engine.RawRow{"month": "2026-11-15"}, requests[0]) || read.matchesMonth(engine.RawRow{"month": "2025-11"}, requests[0]) {
		t.Fatal("returned month mismatch")
	}
	for _, bad := range []string{"", "2026-13", "2026-11,"} {
		if _, err = read.monthRequests(map[string]any{"/area": bad}); err == nil {
			t.Fatal("invalid month", bad)
		}
	}
	blocks[0].Input = &engine.MeasureInput{Dataset: ds.DatasetID}
	if _, err = planOperatorRead(ds, b, blocks); err == nil {
		t.Fatal("mixed split and whole-dataset scan")
	}
	in.SplitMonthInput = "/other"
	if _, err = planOperatorRead(ds, b, blocks[1:]); err == nil {
		t.Fatal("unbound input")
	}
}

// TestOperatorInsertAndPin 位置变化不得修改其他候选，伪造版本不能绕过服务器注册流程。
func TestOperatorInsertAndPin(t *testing.T) {
	m := engine.Measure{Label: "原分支", Formula: "value", Steps: []engine.OperatorStep{{Op: "compute", Expression: "value + 1"}}}
	c := compilationCandidate{Package: executionPackage{Measures: []engine.Measure{m}}, Independent: []engine.Measure{m}}
	zero := 0
	edit := operatorEdit{Metric: &zero, At: &zero, Step: &engine.OperatorStep{Op: "compute", Expression: "value * 2"}}
	if e := applyOperatorEdit(&c, edit); e != nil || c.Independent[0].Steps[0].Expression != "value * 2" || m.Steps[0].Expression != "value + 1" {
		t.Fatal("insert", e)
	}
	if e := applyOperatorEdit(&c, operatorEdit{Metric: &zero, Remove: &zero}); e != nil || len(c.Package.Measures[0].Steps) != 1 {
		t.Fatal("remove", e)
	}
	d := engine.CustomOperator{Code: "profit_guard", Name: "差额复核", Steps: m.Steps}
	v := d
	v.Version = 1
	edit = operatorEdit{Metric: &zero, Step: &engine.OperatorStep{Op: "custom", Custom: &v}}
	if (&Server{}).resolveOperatorEdit(nil, &c, &edit, nil) == nil {
		t.Fatal("forged implementation accepted")
	}
	edit = operatorEdit{Metric: &zero, Use: &operatorRef{Code: v.Code, Version: 2}}
	if (&Server{}).resolveOperatorEdit(nil, &c, &edit, operatorCatalog{v}) == nil {
		t.Fatal("wrong version accepted")
	}
	edit.Use.Version = 1
	if e := (&Server{}).resolveOperatorEdit(nil, &c, &edit, operatorCatalog{v}); e != nil || edit.Step.Custom.Version != 1 {
		t.Fatal("registered step", e)
	}
	c.Package.Measures[0].Steps = []engine.OperatorStep{{Op: "custom", Custom: &d}}
	if (&request{}).checkPublished(c.Package.Measures) == nil {
		t.Fatal("unreleased operator accepted")
	}
	if e := pinOperator(c.Package.Measures, &d, &v); e != nil || draftOperator(c.Package.Measures) != nil {
		t.Fatal("failed to pin definition", e)
	}
}
