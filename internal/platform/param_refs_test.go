package platform

import (
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// TestResolveParamRefsMapsNamesAndDropsUnknown checks that a parameter
// written by display name is rewritten to its code and that checks naming an
// undeclared parameter are dropped with a note instead of failing every row
// at run time.
func TestResolveParamRefsMapsNamesAndDropsUnknown(t *testing.T) {
	result := engine.RuleOptimization{LogicCards: []engine.RuleCard{{
		Title: "流失客户",
		Assertions: []engine.RuleAssertion{
			{ID: "a1", Conditions: []engine.AssertionCondition{{Field: "PERIOD", Op: "eq", Value: "{param:分析月份}"}}},
			{ID: "a2", Conditions: []engine.AssertionCondition{{Field: "PERIOD", Op: "eq", Value: "{param:上月}"}}},
			{ID: "a3", Conditions: []engine.AssertionCondition{{Field: "PERIOD", Op: "in", Value: []any{"{param:month}", "{param:分析月份-1}"}}}},
		},
		Statements: []engine.StatementAssertion{
			{Kind: engine.StatementKind, When: "{PERIOD} == '{param:分析月份}'"},
			{Kind: engine.StatementKind, When: "{PERIOD} == '{param:上月}'"},
		},
	}}}
	params := []body{{"code": "month", "name": "分析月份"}}
	if dropped := resolveParamRefs(&result, params); dropped != 3 {
		t.Fatalf("dropped %d, want 3", dropped)
	}
	card := result.LogicCards[0]
	if len(card.Assertions) != 1 || card.Assertions[0].Conditions[0].Value != "{param:month}" {
		t.Fatalf("assertions %+v", card.Assertions)
	}
	if len(card.Statements) != 1 || card.Statements[0].When != "{PERIOD} == '{param:month}'" {
		t.Fatalf("statements %+v", card.Statements)
	}
	if len(result.ValidationNotes) != 1 || !strings.Contains(result.ValidationNotes[0], "上月、分析月份-1") || !strings.Contains(result.ValidationNotes[0], "分析月份（month）") {
		t.Fatalf("notes %q", result.ValidationNotes)
	}
	// With no parameters at all every reference is unknown.
	none := engine.RuleOptimization{LogicCards: []engine.RuleCard{{Title: "x", Assertions: []engine.RuleAssertion{
		{ID: "a1", Conditions: []engine.AssertionCondition{{Field: "PERIOD", Op: "eq", Value: "{param:month}"}}}}}}}
	if resolveParamRefs(&none, nil) != 1 || !strings.Contains(none.ValidationNotes[0], "未声明任何参数") {
		t.Fatalf("no params: %+v", none)
	}
}

// TestResolveParamRefsKeepsParts checks that {param:code.part} survives and
// that a part of a parameter named by display name is mapped to its code.
func TestResolveParamRefsKeepsParts(t *testing.T) {
	result := engine.RuleOptimization{LogicCards: []engine.RuleCard{{Title: "x", Assertions: []engine.RuleAssertion{
		{ID: "a1", Conditions: []engine.AssertionCondition{{Field: "Y", Op: "eq", Value: "{param:month.year}"}}},
		{ID: "a2", Conditions: []engine.AssertionCondition{{Field: "Y", Op: "eq", Value: "{param:分析月份.year}"}}},
	}}}}
	if dropped := resolveParamRefs(&result, []body{{"code": "month", "name": "分析月份"}}); dropped != 0 {
		t.Fatalf("dropped %d", dropped)
	}
	if v := result.LogicCards[0].Assertions[1].Conditions[0].Value; v != "{param:month.year}" {
		t.Fatalf("got %v", v)
	}
}

// TestParamValueShiftsPeriods checks prev_month / prev_year on month and day
// values: year rollover, clamping to the month's end, kept widths and any
// text after the date.
func TestParamValueShiftsPeriods(t *testing.T) {
	cases := []struct{ value, ref, want string }{
		{"2026-11", "m.prev_month", "2026-10"},
		{"2026-01", "m.prevMonth", "2025-12"},
		{"2026-11", "m.prev_year", "2025-11"},
		{"2026-03-31", "m.prev_month", "2026-02-28"},
		{"2024-03-31", "m.prev-month", "2024-02-29"},
		{"2026-3", "m.prev_month", "2026-2"},
		{"2026-11-20T00:00:00Z", "m.prev_year", "2025-11-20T00:00:00Z"},
	}
	for _, c := range cases {
		v, err := paramValue([]unitParameter{{Code: "m", Value: c.value}}, c.ref)
		if err != nil || v != c.want {
			t.Errorf("%s %s = %v %v, want %s", c.value, c.ref, v, err, c.want)
		}
	}
	if _, err := paramValue([]unitParameter{{Code: "m", Value: "2026-11"}}, "m.last_month"); err == nil {
		t.Error("an unknown part must be an error")
	}
	// The polish-time resolver keeps known parts and drops unknown ones.
	result := engine.RuleOptimization{LogicCards: []engine.RuleCard{{Title: "流失", Assertions: []engine.RuleAssertion{
		{ID: "a1", Conditions: []engine.AssertionCondition{{Field: "PERIOD", Op: "eq", Value: "{param:month.prevMonth}"}}},
		{ID: "a2", Conditions: []engine.AssertionCondition{{Field: "PERIOD", Op: "eq", Value: "{param:month.lastMonth}"}}},
	}}}}
	if dropped := resolveParamRefs(&result, []body{{"code": "month", "name": "分析月份"}}); dropped != 1 || result.LogicCards[0].Assertions[0].ID != "a1" {
		t.Fatalf("dropped %d, kept %+v", dropped, result.LogicCards[0].Assertions)
	}
}
