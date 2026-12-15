package engine

import "testing"

// TestScopedMeasureAgreement 验证授权明细与下推分组在舍入边界上一致，空值、重复键和期间错位必须阻断。
func TestScopedMeasureAgreement(t *testing.T) {
	in := MeasureInput{Dataset: "d", Field: "amount", By: []string{"store"}, Month: "month", Op: "sum"}
	m := Measure{Rules: []string{"r", "s"}, Label: "环比", Formula: "mom", Left: in, Precision: 2, Unit: "%", Decisions: []Decision{{Op: "gte", Value: "10", Notice: "达标", Tone: "positive"}}}
	fields := map[string]map[string]string{"d": {"amount": "decimal", "store": "string", "month": "string"}}
	rules := []RuleCoverage{{RuleID: "r", Kind: "logic", Applied: []string{"d"}}, {RuleID: "s", Kind: "style", Applied: []string{"d"}}}
	if err := CheckMeasures([]Measure{m}, rules, fields); err != nil {
		t.Fatal(err)
	}
	columns := []Column{{FieldID: "amount", Field: "a", Type: "decimal"}, {FieldID: "store", Field: "s", Type: "string"}, {FieldID: "month", Field: "m", Type: "string"}}
	row := func(period string, value any) Row {
		return Row{Data: map[string]any{"s": "A", "m": period, "a": value}}
	}
	run := func(rows ...Row) ([]MeasureValue, error) {
		return ExecuteMeasures([]Measure{m}, map[string]Result{"d": {Columns: columns, Rows: rows}})
	}
	base := row("2026-10", "100")
	current := row("2026-11", "109.995")
	got, err := run(base, current)
	if err != nil || len(got) != 1 || got[0].Value != "10.00" || got[0].Notice != "达标" {
		t.Fatal(got, err)
	}
	groups := map[string][]Rollup{in.InputKey(): {{Keys: []string{"A"}, Month: "2026-10", Value: "100", Count: 1}, {Keys: []string{"A"}, Month: "2026-11", Value: "109.995", Count: 1}}}
	out, err := Evaluate([]Measure{m}, nil, groups)
	if err != nil || len(out) != 1 || out[0].Value != got[0].Value || out[0].Notice != got[0].Notice {
		t.Fatal(out, err)
	}
	for _, r := range [][]Row{nil, {current}, {row("2026-10", "0"), current}, {base, row("2026-11", nil)}, {row("2026-09", "100"), current}} {
		if _, e := run(r...); e == nil {
			t.Fatal("incomplete or zero input accepted")
		}
	}
	m.Left.Op = "unique"
	if _, e := run(base, base, current); e == nil {
		t.Fatal("duplicate key")
	}
	m.Left.Op = "sum"
	m.Formula = "yoy"
	if rows, e := run(row("2025-11", "100"), current); e != nil || rows[0].Value != "10.00" {
		t.Fatal(rows, e)
	}
	m.Decisions[0].Value = "unknown"
	if _, e := run(base, current); e == nil {
		t.Fatal("invalid threshold")
	}
}

// TestMeasureScopeGuard 针对越权、遗漏、纯样式查询及不确定分母进行静态拦截。
func TestMeasureScopeGuard(t *testing.T) {
	d := MeasureInput{Dataset: "d", Field: "x", Op: "sum"}
	m := Measure{Label: "合计", Left: d, Rules: []string{"a"}, Formula: "value"}
	rules := []RuleCoverage{{RuleID: "a", Kind: "logic", Applied: []string{"d"}, Excluded: []string{"e"}}}
	fields := map[string]map[string]string{"d": {"x": "integer"}, "e": {"x": "integer"}}
	for _, fn := range []func(*Measure){
		func(v *Measure) { v.Left.Dataset = "e" }, func(v *Measure) { v.Left.Field = "missing" }, func(v *Measure) { v.Formula = "ratio" },
		func(v *Measure) { v.Left.Op = "raw" }, func(v *Measure) { v.Rules = nil }, func(v *Measure) { v.Precision = 10 },
	} {
		x := m
		fn(&x)
		if CheckMeasures([]Measure{x}, rules, fields) == nil {
			t.Fatal(x)
		}
	}
	rules[0].Kind = "style"
	if CheckMeasures([]Measure{m}, rules, fields) == nil {
		t.Fatal("style-only computation")
	}
}
