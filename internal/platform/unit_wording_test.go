package platform

import (
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// TestRequiresYuan 只有明确要求以元为单位、且没有提到更大单位时才核对。
func TestRequiresYuan(t *testing.T) {
	for text, want := range map[string]bool{
		"按区域汇总销售额，金额以元为单位，保留两位小数。": true,
		"金额单位：元":                   true,
		"金额单位为元，从高到低排列":            true,
		"按区域汇总销售额":                 false,
		"单价单位为元/件":                 false,
		"明细以元为单位，合计换算成万元展示":        false,
		"预算单位是万元，换算成元后汇总；金额以元为单位。": true,
		"收入预算以万元为单位，先乘以 10000 换算为元，再按区域求和。\n金额一律以元为单位展示。": true,
		"以万元为单位，保留一位小数":    false,
		"各门店销售 100 元以上的订单": false,
	} {
		if got := requiresYuan(text); got != want {
			t.Errorf("%s: %t", text, got)
		}
	}
}

// TestMoneyUnitFeedback 标题、要点与表格中的万元都要指出；停用的规则不构成要求，非金额的「万」不受影响。
func TestMoneyUnitFeedback(t *testing.T) {
	rule := engine.AgentRule{Enabled: true, Instruction: "金额以元为单位，保留两位小数"}
	report := &topicConclusionReport{Title: "合计 <b>36.14</b> 万元", Sections: []topicConclusionBlock{
		{Heading: "概况", Items: []string{"销量 12 万件，合计 361,399.00 元", "仅和平店低于 5 万元"}},
		{Heading: "明细", Columns: []string{"区域", "销售额（万元）"}, Rows: [][]string{{"华东", "13.36"}}},
	}}
	feedback := moneyUnitFeedback(report, (&unitAnalysisJob{logic: []engine.AgentRule{rule}}).unitTexts())
	for _, want := range []string{"36.14 万元", "低于 5 万元", "销售额（万元"} {
		if !strings.Contains(feedback, want) {
			t.Errorf("%q missing in %s", want, feedback)
		}
	}
	if strings.Contains(feedback, "万件") {
		t.Error(feedback)
	}
	rule.Enabled = false
	if feedback := moneyUnitFeedback(report, (&unitAnalysisJob{logic: []engine.AgentRule{rule}}).unitTexts()); feedback != "" {
		t.Error(feedback)
	}
}
