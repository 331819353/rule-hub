package engine

import (
	"testing"
)

// TestOperatorCustomChain 验证组合算子的每一步都读取上一步的原值，版本和内容均参与标识，原分支保持不变。
func TestOperatorCustomChain(t *testing.T) {
	in := MeasureInput{Dataset: "a", Op: "sum", Field: "x"}
	base := Measure{Left: in, Formula: "value", Precision: 2, Unit: "天"}
	d := CustomOperator{Code: "delta_days", Name: "差值", Version: 1, Unit: "天", Steps: []OperatorStep{
		{Op: "compute", Expression: "max(0, value - 8)"},
		{Op: "compute", Expression: "min(abs(-value) * 3, 100)"},
		{Op: "threshold", Compare: "gt", Value: "0.99", Notice: "复核"},
	}}
	branch := base
	branch.Steps = []OperatorStep{{Op: "compute", Expression: "value / 12"}, {Op: "custom", Custom: &d}}
	run, e := NewOperatorRun([]Measure{base, branch})
	if e != nil {
		t.Fatal(e)
	}
	rows, err := run.Finish(t.Context(), map[string][]Rollup{in.InputKey(): {{Count: 1, Value: "100"}}})
	if err != nil || len(rows) != 2 || rows[0].Value != "100.00" || rows[1].Value != "1.00" || rows[1].Notice != "复核" {
		t.Fatal(rows, err)
	}
	before := run.graph.Roots[1]
	d.Version++
	next, err := BuildOperatorGraph([]Measure{base, branch})
	if err != nil || next.Roots[1] == before {
		t.Fatal("version is not pinned")
	}
	d.Unit = "元"
	if _, err := BuildOperatorGraph([]Measure{branch}); err == nil {
		t.Fatal("incompatible units accepted")
	}
	d.Unit = "天"
	d.Steps = []OperatorStep{{Op: "custom", Custom: &d}}
	if _, err := BuildOperatorGraph([]Measure{branch}); err == nil {
		t.Fatal("recursive definition accepted")
	}
}

// TestOperatorExpressionLimits 只有 value 和规定的纯数值运算可进入表达式，禁止指令、外部访问与零分母。
func TestOperatorExpressionLimits(t *testing.T) {
	for _, bad := range []string{"", "1", "run(value)", "value.x", "value + price", "value /*x*/ + 1", "value+1e9", "max(value)", "value << 1", "abs(value,1)"} {
		if _, e := parseExpression(bad); e == nil {
			t.Fatal("accepted", bad)
		}
	}
	in := MeasureInput{Dataset: "a", Field: "x", Op: "sum"}
	run, e := NewOperatorRun([]Measure{{Left: in, Formula: "value", Steps: []OperatorStep{{Op: "compute", Expression: "value / (value - 5)"}}}})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = run.Finish(t.Context(), map[string][]Rollup{in.InputKey(): {{Count: 1, Value: "5"}}}); e == nil {
		t.Fatal("zero divisor accepted")
	}
}

// TestOperatorFactDisplay 严格区分旧文本事实和新版有理数，防止错用舍入结果或篡改单位。
func TestOperatorFactDisplay(t *testing.T) {
	precision := 2
	fact := VerifiedFact{DecisionValue: "25/3", DisplayValue: "8.33天", Unit: "天", Precision: &precision}
	if !fact.ValidDisplay() {
		t.Fatal("valid rational rejected")
	}
	for _, bad := range []string{"25/3天", "8.3天", "8.34天", "8.33元"} {
		fact.DisplayValue = bad
		if fact.ValidDisplay() {
			t.Fatal("incorrect display", bad)
		}
	}
	fact.Precision = nil
	fact.DisplayValue = "8.33天"
	if fact.ValidDisplay() {
		t.Fatal("unverified rounding")
	}
	fact.DecisionValue = "8.33"
	if !fact.ValidDisplay() {
		t.Fatal("legacy display")
	}
}

// TestRatioFactDisplaysAsPercent 检查比值公式以 % 为单位时展示乘以 100，判定值仍保留比值，
// 直接拼接百分号的旧写法不再通过核对。
func TestRatioFactDisplaysAsPercent(t *testing.T) {
	if !RatioAsPercent("ratio", "%") || RatioAsPercent("percent", "%") || RatioAsPercent("ratio", "") {
		t.Fatal("ratio-as-percent detection")
	}
	precision := 4
	fact := VerifiedFact{DecisionValue: "17/20", Unit: "%", Precision: &precision, Ratio: true}
	fact.DisplayValue = FormatDisplay("0.8500", "%", true)
	if fact.DisplayValue != "85.00%" || !fact.ValidDisplay() {
		t.Fatal("ratio display", fact.DisplayValue)
	}
	fact.DisplayValue = "0.8500%"
	if fact.ValidDisplay() {
		t.Fatal("bare ratio with percent sign accepted")
	}
	if got := FormatDisplay("0.8523", "%", true); got != "85.23%" {
		t.Fatal(got)
	}
	if got := FormatDisplay("1", "%", true); got != "100%" {
		t.Fatal(got)
	}
	legacy := VerifiedFact{DecisionValue: "0.85", DisplayValue: "85%", Unit: "%", Ratio: true}
	if !legacy.ValidDisplay() {
		t.Fatal("legacy ratio display")
	}
}
