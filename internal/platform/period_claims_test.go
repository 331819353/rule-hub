package platform

import (
	"encoding/json"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// TestPeriodClaims 确认数据、取数条件与规则都没有期间时，「本月」等用语被指出；任一处写明期间，或原文已写出年月时保留。
func TestPeriodClaims(t *testing.T) {
	plain := func() conclusionDatasetInput {
		return resultInput("门店汇总", []string{"门店:string", "销售额:decimal"}, []any{"金桥店", 60}, []any{"天河店", 40})
	}
	scoped, dated, labelled := plain(), plain(), plain()
	scoped.scope = "下单日期 从 2026-11-01"
	dated.Columns = append(dated.Columns, engine.Column{Field: "ordered_on", Type: "date"})
	labelled.Columns[1].Label = "当月销售额"
	for name, tc := range map[string]struct {
		text   string
		input  conclusionDatasetInput
		stated []string
		want   bool
	}{
		"month":           {"6 家门店本月销售额合计 100 元", plain(), nil, true},
		"year":            {"今年销售额 100 元", plain(), []string{"按门店汇总销售额"}, true},
		"other unit":      {"今年销售额 100 元", labelled, nil, true},
		"no period":       {"6 家门店销售额合计 100 元", plain(), nil, false},
		"explicit":        {"2026 年 11 月销售额 100 元，本月金桥店最高", plain(), nil, false},
		"rule":            {"本月销售额 100 元", plain(), []string{"只统计本月已完成的订单"}, false},
		"rule with dates": {"本月销售额 100 元", plain(), []string{"看十一月的订单"}, false},
		"parameter":       {"本月销售额 100 元", plain(), []string{"分析时间 2026-11"}, false},
		"scope":           {"本月销售额 100 元", scoped, nil, false},
		"date column":     {"本月销售额 100 元", dated, nil, false},
		"label":           {"本月销售额 100 元", labelled, nil, false},
	} {
		if got := periodProblem(tc.text, []conclusionDatasetInput{tc.input}, tc.stated); (got != "") != tc.want {
			t.Errorf("%s: %q", name, got)
		}
	}
	issues := interpretationIssues(items("6 家门店本月销售额合计 100 元。"), []conclusionDatasetInput{plain()})
	if len(issues) != 1 || !strings.Contains(issues[0].Problems[0], "「本月」没有依据") {
		t.Fatalf("%+v", issues)
	}
	job := &unitAnalysisJob{params: []unitParameter{{Code: "m", Name: "分析月份", Value: "2026-11"}}}
	if got := periodProblem("本月销售额 100 元", []conclusionDatasetInput{plain()}, job.statedText()); got != "" {
		t.Fatal("a parameter states the period:", got)
	}
}

// TestReplayedScope 确认重放得到的材料保留取数条件与入选说明，主题据此写明期间与范围。
func TestReplayedScope(t *testing.T) {
	p := &processedDataset{Name: "汇总", Columns: []engine.Column{{Field: "V", Type: "decimal"}}, Rows: []body{{"V": json.Number("1")}}, scope: "月份 为 2026-11", selection: "只含前 3 名"}
	in := replayedMaterial("单元", "", engine.RuleOptimization{}, []*processedDataset{p}, nil).inputs[0]
	if in.scope != p.scope || in.selection != p.selection {
		t.Fatalf("%+v", in)
	}
}
