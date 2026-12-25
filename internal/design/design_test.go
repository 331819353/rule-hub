package design

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// sample 是一份两套步骤的设计：先按日汇总，再与固定数据集的结果关联。
func sample() *Design {
	return &Design{Unit: "门店销售",
		Inputs: []Input{{ID: "k1", Datasets: []Dataset{{ID: "d1", Scope: "a", Name: "华东"}, {ID: "d2", Scope: "b", Name: "华南"}}, Grain: []string{"门店", "日期"}},
			{ID: "k2", Datasets: []Dataset{{ID: "d3", Scope: "c", Name: "目标"}}}},
		Recipes: []Recipe{
			{Name: "每日金额", Datasets: []string{"k1"}, Vars: map[string]map[string]any{"k1": {"指标": "金额"}, "d2": {"指标": "净额"}},
				Steps: json.RawMessage(`[{"op":"aggregate","ruleRef":"L1","groupBy":["门店","日期"],"metrics":[{"alias":"当日金额","op":"sum","field":"[[指标]]"}]}]`)},
			{Name: "达成", Input: "每日金额", Steps: json.RawMessage(`[{"op":"join","ruleRef":"L2","with":"d3","on":[{"left":"门店","right":"门店"}]}]`)},
		},
		Outputs: []Output{{From: "达成", Grain: []string{"门店", "日期"}, Fields: []string{"门店", "日期", "当日金额"},
			UsedBy: []Use{{Type: UseChart, Intent: "各门店走势", Card: "line"}, {Type: UseConclusion, Focus: "门店差异：谁领先？"}}}},
		Waivers: []Waiver{{RuleRef: "L2", Datasets: []string{"d2"}, Reason: "没有目标"}}}
}

// TestProblems: 完整的设计没有问题；来源、用途与图形类型写错，或步骤没有去向时逐条指出。
func TestProblems(t *testing.T) {
	cards := []string{"line", "bar"}
	if got := sample().Problems(cards); len(got) > 0 {
		t.Fatalf("complete design: %v", got)
	}
	for want, change := range map[string]func(*Design){
		"没有列出 outputs": func(d *Design) { d.Outputs = nil },
		"没有对应的步骤":      func(d *Design) { d.Outputs[0].From = "不存在" },
		"重复列出":         func(d *Design) { d.Outputs = append(d.Outputs, d.Outputs[0]) },
		"没有写明用途":       func(d *Design) { d.Outputs[0].UsedBy = nil },
		"类型 \"pie\"":   func(d *Design) { d.Outputs[0].UsedBy[0].Card = "pie" },
		"没有写 intent":   func(d *Design) { d.Outputs[0].UsedBy[0].Intent = "" },
		"没有写 focus":    func(d *Design) { d.Outputs[0].UsedBy[1].Focus = " " },
		"步骤「多余」":       func(d *Design) { d.Recipes = append(d.Recipes, Recipe{Name: "多余", Steps: json.RawMessage(`[]`)}) },
	} {
		d := sample()
		change(d)
		if got := d.Problems(cards); !slices.ContainsFunc(got, func(p string) bool { return strings.Contains(p, want) }) {
			t.Errorf("%s: %v", want, got)
		}
	}
}

// TestRebind: 数据集与规则编号变化后换成新的编号；引用的数据集或规则被移除时，去掉受影响的步骤及其下游。
func TestRebind(t *testing.T) {
	got := sample().Rebind(map[string]string{"a": "d3", "b": "d1", "c": "d2"}, map[string]string{"L1": "L2", "L2": "L1"})
	if len(got.Recipes) != 2 || !slices.Equal(got.Recipes[0].Datasets, []string{"d3", "d1"}) {
		t.Fatalf("recipes = %+v", got.Recipes)
	}
	if vars := got.Recipes[0].Vars; vars["d3"]["指标"] != "金额" || vars["d1"]["指标"] != "净额" {
		t.Fatalf("vars = %v", vars)
	}
	if steps := string(got.Recipes[1].Steps); !strings.HasPrefix(steps, `[{"op":"join","ruleRef":"L1","with":"d2"`) {
		t.Fatalf("steps = %s", steps)
	}
	if w := got.Waivers; len(w) != 1 || w[0].RuleRef != "L1" || !slices.Equal(w[0].Datasets, []string{"d1"}) {
		t.Fatalf("waivers = %+v", w)
	}
	got = sample().Rebind(map[string]string{"a": "d1", "b": "d2"}, map[string]string{"L1": "L1", "L2": "L2"})
	if len(got.Recipes) != 1 || got.Recipes[0].Name != "每日金额" || len(got.Outputs) != 0 {
		t.Fatalf("dataset removed: %+v", got)
	}
	got = sample().Rebind(map[string]string{"a": "d1", "b": "d2", "c": "d3"}, map[string]string{"L2": "L1"})
	if len(got.Recipes) != 0 {
		t.Fatalf("upstream rule removed: %+v", got.Recipes)
	}
}

// TestYAML: 键的顺序与 JSON 一致，简短列表写成一行，含特殊字符的文字加引号。
func TestYAML(t *testing.T) {
	d := sample()
	d.Recipes, d.Waivers = d.Recipes[1:], nil
	d.Inputs = d.Inputs[:1]
	d.Outputs[0].UsedBy[0].Basis = "yes"
	got, err := d.YAML()
	if err != nil {
		t.Fatal(err)
	}
	want := `unit: 门店销售
inputs:
  - id: k1
    datasets:
      - id: d1
        scope: a
        name: 华东
      - id: d2
        scope: b
        name: 华南
    grain: [门店, 日期]
recipes:
  - name: 达成
    input: 每日金额
    steps:
      - op: join
        ruleRef: L2
        with: d3
        "on":
          - left: 门店
            right: 门店
outputs:
  - from: 达成
    grain: [门店, 日期]
    fields: [门店, 日期, 当日金额]
    usedBy:
      - type: chart
        intent: 各门店走势
        card: line
        basis: "yes"
      - type: conclusion
        focus: "门店差异：谁领先？"
`
	if got != want {
		t.Fatalf("yaml:\n%s", got)
	}
}
