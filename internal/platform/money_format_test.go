package platform

import (
	"strings"
	"testing"
)

// moneyInputs 是带有金额、数量与占比的门店汇总。
func moneyInputs() []conclusionDatasetInput {
	in := resultInput("门店汇总", []string{"门店:string", "区域:string", "销售额:decimal", "订单数:integer", "占比:decimal"},
		[]any{"金桥店", "华东", 82878.6, 11, 22.93}, []any{"滨江店", "华东", 50690.6, 10, 14.03}, []any{"天河店", "华南", 74776.8, 1200, 20.69}, []any{"会员店", "华南", 1200, 9, 0.33})
	in.Columns[2].Unit, in.Columns[3].Unit, in.Columns[4].Unit = "元", "个", "%"
	return []conclusionDatasetInput{in}
}

// TestFormatMoney 确认漏写的单位与小数位得到补齐，其他指标、无法对应的数值与标签属性保持原样。
func TestFormatMoney(t *testing.T) {
	m := newMoneyFigures(moneyInputs(), nil)
	for text, want := range map[string]string{
		"金桥店销售额 82,878.6、占比 22.93%，为最高":                          "金桥店销售额 82,878.60 元、占比 22.93%，为最高",
		"滨江店 50,690.6（14.03%）":                                   "滨江店 50,690.60 元（14.03%）",
		"从 50,690.6 到 74,776.8 不等":                               "从 50,690.60 元 到 74,776.80 元 不等",
		"两店相差 32,188.0。":                                         "两店相差 32,188.00 元。",
		"华东合计 133,569.2，比华南多 57,592.4":                           "华东合计 133,569.20 元，比华南多 57,592.40 元",
		"金桥店 82,878.6 元":                                         "金桥店 82,878.60 元",
		"金桥店 82878.6":                                            "金桥店 82,878.60 元",
		`金桥店 <strong style="color:#828786">82,878.6</strong>，最高`: `金桥店 <strong style="color:#828786">82,878.60 元</strong>，最高`,
		"金桥店 <strong>82,878.6</strong> 元":                        "金桥店 <strong>82,878.60</strong> 元",
		"平均 52,386.5":                                            "平均 52,386.50 元",
		// 以下保持原样。
		"金桥店 82,878.60 元":       "金桥店 82,878.60 元",
		"天河店订单 1,200，会员店较低":     "天河店订单 1,200，会员店较低",
		"金桥店 82,878.6 件":        "金桥店 82,878.6 件",
		"金额 8.28786 万元":         "金额 8.28786 万元",
		"占比 22.93，订单 11，2026 年": "占比 22.93，订单 11，2026 年",
		"其他 99,999.9，未知":        "其他 99,999.9，未知",
	} {
		if got := m.format(text, "", false); got != want {
			t.Errorf("%s\n got %s\nwant %s", text, got, want)
		}
	}
	if got := m.format("销售额（元）：82,878.6", "", false); got != "销售额（元）：82,878.60" {
		t.Error("a noted unit must not be repeated:", got)
	}
}

// TestFormatMoneyRequirements 确认作者对单位和小数的要求优先，整数金额不补小数，没有金额列时不处理。
func TestFormatMoneyRequirements(t *testing.T) {
	const text = "金桥店 82,878.6，最高"
	for requirement, want := range map[string]string{
		"金额以元为单位，保留两位小数": "金桥店 82,878.60 元，最高",
		"金额保留一位小数":       "金桥店 82,878.6 元，最高",
		"正文不要写单位":        "金桥店 82,878.60，最高",
		"金额以万元为单位":       text,
	} {
		m := newMoneyFigures(moneyInputs(), []string{requirement})
		got := text
		if m != nil {
			got = m.format(text, "", false)
		}
		if got != want {
			t.Errorf("%s: %s", requirement, got)
		}
	}
	whole := moneyInputs()
	for i, v := range []int{82000, 50000, 74000, 9000} {
		whole[0].Rows[i]["销售额"] = v
	}
	if got := newMoneyFigures(whole, nil).format("金桥店 82,000，最高", "", false); got != "金桥店 82,000 元，最高" {
		t.Error(got)
	}
	none := moneyInputs()
	none[0].Columns = none[0].Columns[3:]
	if newMoneyFigures(none, nil) != nil {
		t.Error("no money column")
	}
}

// TestFormatMoneyReport 确认标题、板块标题与表格一并整理：表格按表头只统一小数，非金额列不变；提交后的文字与核对记录一致。
func TestFormatMoneyReport(t *testing.T) {
	h := &analysisTopicMCPHandler{data: &ruleConfigMCPHandler{job: &unitAnalysisJob{inputs: moneyInputs()}}}
	report := &topicConclusionReport{Title: "金桥店 82,878.6，居首", Sections: []topicConclusionBlock{
		{Heading: "两店相差 32,188", Layout: "paragraphs", Items: []string{"滨江店 50,690.6。"}},
		{Heading: "明细", Layout: "table", Columns: []string{"门店", "销售额（元）", "订单数"}, Rows: [][]string{{"会员店", "1,200", "9"}, {"天河店", "74,776.8", "1,200"}}},
	}}
	h.formatMoney(report)
	h.formatMoney(report)
	table := report.Sections[1].Rows
	if report.Title != "金桥店 82,878.60 元，居首" || report.Sections[0].Heading != "两店相差 32,188.00 元" || report.Sections[0].Items[0] != "滨江店 50,690.60 元。" ||
		table[1][1] != "74,776.80" || table[1][2] != "1,200" {
		t.Fatalf("%+v", report)
	}
	if strings.Contains(table[0][1], "元") {
		t.Fatal("the header already states the unit")
	}
}
