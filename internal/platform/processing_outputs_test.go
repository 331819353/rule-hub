package platform

import (
	"slices"
	"strings"
	"testing"

	"rulehub/internal/design"
)

// designedInput 是一份附有用途说明的月度结果。
func designedInput(name string, uses ...design.Use) conclusionDatasetInput {
	in := resultInput(name, []string{"月份", "收入", "利润"}, []any{"2026-01", "120", "12"}, []any{"2026-02", "150", "9"}, []any{"2026-03", "90", "15"})
	in.output = &design.Output{From: name, Grain: []string{"月份"}, Fields: []string{"月份", "收入", "利润"}, UsedBy: uses}
	return in
}

// chartUse 是一处图形用途。
func chartUse(intent, card string) design.Use {
	return design.Use{Type: design.UseChart, Intent: intent, Card: card}
}

// TestDesignedCharts: 图形按设计的用途绘制，标题写明意图；同一份数据可有多张；没有安排图形的结果不再自动绘制，主题点名时才使用。
func TestDesignedCharts(t *testing.T) {
	designed := designedInput("月度经营", chartUse("各月收入走势", "line"), chartUse("各月利润对比", "bar"))
	other := designedInput("季度明细", design.Use{Type: design.UseConclusion, Focus: "说明季度情况"})
	other.Rows = other.Rows[:2] // 数据不同，不会并入其他图
	charts, _ := typedCharts("", "", designed, other)
	if len(charts) != 2 || charts[0].Title != "各月收入走势" || charts[0].CardType != "line" || charts[1].Title != "各月利润对比" || charts[1].CardType != "bar" {
		t.Fatalf("charts = %+v", charts)
	}
	if charts, _ = typedCharts("", "「季度明细」用折线图展示收入。", designed, other); !slices.ContainsFunc(charts, func(c resultChartSpec) bool { return c.Dataset == "季度明细" }) {
		t.Fatalf("the topic names this result: %+v", charts)
	}
	// 设计完全没有安排图形时，仍按数据给出图形。
	if charts, _ = typedCharts("", "", other); len(charts) == 0 {
		t.Fatal("a unit without designed charts still gets cards")
	}
}

// TestOutputPlanTellsDesignedChartsApart: 计划以设计的意图区分同一份数据的两张图；单元已在设计时落实的要求不再向主题追问。
func TestOutputPlanTellsDesignedChartsApart(t *testing.T) {
	units := []topicUnitConclusion{{SectionCode: "s1", Unit: "经营", design: "收入用折线图，利润用柱状图。",
		material: &unitAnalysisJob{inputs: []conclusionDatasetInput{designedInput("月度经营", chartUse("各月收入走势", "line"), chartUse("各月利润对比", "bar"))}}}}
	catalog, ok := newOutputCatalog("利润改用折线图。", units, nil)
	if !ok || len(catalog.charts) != 2 {
		t.Fatalf("catalog = %+v", catalog.charts)
	}
	draft := outputPlanDraft{Sections: []plannedSection{{Heading: "利润", Focus: "说明利润", Basis: "利润改用折线图", Units: []string{"u1"}}}}
	draft.Charts = append(draft.Charts, struct {
		Chart   string   `json:"chart"`
		Type    string   `json:"type"`
		Avoid   bool     `json:"avoid"`
		Metrics []string `json:"metrics"`
		Basis   string   `json:"basis"`
	}{Chart: "c2", Type: "line", Basis: "利润改用折线图"})
	plan, problems := catalog.resolve(draft)
	if len(problems) > 0 || len(plan.Charts) != 1 || plan.Charts[0].Title != "各月利润对比" {
		t.Fatalf("plan = %+v problems = %s", plan, strings.Join(problems, "\n"))
	}
	charts, _ := resultCharts(units, nil, "利润改用折线图。", &plan)
	if len(charts) != 2 || charts[0].CardType != "line" || charts[1].CardType != "line" {
		t.Fatalf("charts = %+v", charts)
	}
}
