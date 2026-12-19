package platform

import (
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// TestIntermediateIDs 规则要求的结果被取去算辅助数字后仍是最终输出；被其他规则步骤使用的才是中间结果。
func TestIntermediateIDs(t *testing.T) {
	set := func(id, input, ref string, with ...string) processedDatasetSummary {
		p := processedDatasetSummary{ID: id, Input: input, Steps: []processedStepLog{{Op: "aggregate", RuleRef: ref}}}
		for _, w := range with {
			p.Steps = append(p.Steps, processedStepLog{Op: "join", RuleRef: ref, Detail: body{"with": w}})
		}
		return p
	}
	replaced := set("p9", "p2", "L9")
	replaced.SupersededBy = "p4"
	for name, tc := range map[string]struct {
		items []processedDatasetSummary
		want  []string
	}{
		"各月汇总又取最高月份":   {[]processedDatasetSummary{set("p2", "d1", "L1、L2"), set("p3", "p2", "M3"), set("p4", "p2", "")}, nil},
		"多源汇总后关联":      {[]processedDatasetSummary{set("p1", "d1", "L1"), set("p2", "d2", "L2"), set("p3", "p1", "L3", "p2")}, []string{"p1", "p2"}},
		"没有规则时沿用使用关系":  {[]processedDatasetSummary{set("p1", "d1", "M1"), set("p2", "p1", "M2")}, []string{"p1"}},
		"按规则筛选后统计":     {[]processedDatasetSummary{{ID: "p1", Input: "d1", Steps: []processedStepLog{{Op: "filter", RuleRef: "L1"}}}, set("p2", "p1", "")}, []string{"p1"}},
		"排好序的主表又被拆解引用": {[]processedDatasetSummary{{ID: "p1", Input: "d1", Steps: []processedStepLog{{Op: "aggregate", RuleRef: "L1"}, {Op: "sort", RuleRef: "L5"}}}, set("p2", "d1", "L4", "p1")}, nil},
		"排好序后只取字段":     {[]processedDatasetSummary{{ID: "p1", Input: "d1", Steps: []processedStepLog{{Op: "aggregate", RuleRef: "L1"}, {Op: "sort", RuleRef: "L5"}}}, {ID: "p2", Input: "p1", Steps: []processedStepLog{{Op: "select", RuleRef: "L5"}}}}, []string{"p1"}},
		"已被替换的不计入":     {[]processedDatasetSummary{set("p2", "d1", "L1"), replaced, set("p4", "d1", "L9")}, nil},
	} {
		got := intermediateIDs(tc.items)
		if len(got) != len(tc.want) {
			t.Errorf("%s: %v", name, got)
		}
		for _, id := range tc.want {
			if !got[id] {
				t.Errorf("%s: %s should be intermediate", name, id)
			}
		}
	}
}

// TestChartKeepsMainMeasure 占比不能挤掉它所依据的数值；元与万元、数值与展示副本只画一次。
func TestChartKeepsMainMeasure(t *testing.T) {
	number := func(name string) engine.Column { return engine.Column{Field: name, Label: name, Type: "decimal"} }
	in := conclusionDatasetInput{Name: "产品线", Columns: []engine.Column{{Field: "产品线", Label: "产品线", Type: "string"},
		number("本期营业收入"), number("本期营业收入展示"), number("去年同期营业收入"), number("收入占比")},
		Rows: []body{
			{"产品线": "空调", "本期营业收入": "600", "本期营业收入展示": "600", "去年同期营业收入": "500", "收入占比": "60"},
			{"产品线": "冰箱", "本期营业收入": "400", "本期营业收入展示": "400", "去年同期营业收入": "450", "收入占比": "40"}}}
	var names []string
	for _, chart := range groupedCharts(in) {
		for _, series := range chart.Series {
			names = append(names, series.Name)
		}
	}
	if strings.Join(names, "|") != "本期营业收入|去年同期营业收入|收入占比" {
		t.Fatal(names)
	}
}
