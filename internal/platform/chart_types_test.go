package platform

import (
	"slices"
	"strings"
	"testing"
)

// typedCharts 按给定的单元与主题设计思路生成一个单元的卡片。
func typedCharts(design, topicDesign string, inputs ...conclusionDatasetInput) ([]resultChartSpec, []string) {
	charts, notes := resultCharts([]topicUnitConclusion{{SectionCode: "s", Unit: "单元", design: design, material: &unitAnalysisJob{inputs: inputs}}}, nil, topicDesign)
	// 测试数据多数没有登记单位，相应的提示由 TestResultCharts 核对。
	return charts, slices.DeleteFunc(notes, func(note string) bool { return strings.Contains(note, "没有登记单位") })
}

// TestAutoCardType 确认按数据选择类型：单个对象、时间、构成、变动分解、数值与比率并存、长名称各有对应的图形。
func TestAutoCardType(t *testing.T) {
	for _, tc := range []struct {
		want string
		in   conclusionDatasetInput
	}{
		{cardStat, resultInput("整体", []string{"收入:decimal"}, []any{9})},
		{cardLine, resultInput("走势", []string{"月份:string", "收入:decimal", "毛利率:decimal"}, []any{"9", 7, 19}, []any{"10", 9, 20}, []any{"11", 8, 21})},
		{cardPie, resultInput("构成", []string{"费用类型:string", "金额:decimal", "占比:decimal"}, []any{"人工", 60, 60}, []any{"物流", 40, 40})},
		{cardCombo, resultInput("前两名", []string{"费用类型:string", "金额:decimal", "占比:decimal"}, []any{"人工", 60, 30}, []any{"物流", 40, 20})},
		{cardCombo, resultInput("品牌", []string{"品牌:string", "实际:decimal", "同比:decimal", "完成率:decimal"}, []any{"甲", 60, 6, 90}, []any{"乙", 40, -7, 80})},
		{cardWaterfall, resultInput("差额", []string{"区域:string", "预算差额:decimal"}, []any{"东", 5}, []any{"南", -3}, []any{"西", 2})},
		{cardWaterfall, resultInput("利润桥", []string{"项目:string", "利润:decimal"}, []any{"期初", 100}, []any{"收入", 30}, []any{"成本", -20}, []any{"期末", 110})},
		{cardColumn, resultInput("区域", []string{"区域:string", "收入:decimal"}, []any{"东", 5}, []any{"南", 3})},
		{cardBar, resultInput("门店", []string{"门店:string", "收入:decimal"}, []any{"上海徐汇区漕溪北路店", 5}, []any{"杭州西湖店", 3})},
	} {
		charts, notes := typedCharts("", "", tc.in)
		if len(charts) != 1 || charts[0].CardType != tc.want || len(notes) != 0 {
			t.Errorf("%s: got %s, want %s, notes %v", tc.in.Name, charts[0].CardType, tc.want, notes)
		}
		for _, banned := range []string{"NaN", "Inf", "%!", "<script"} {
			if strings.Contains(chartCard(charts[0]), banned) {
				t.Errorf("%s: card contains %q", tc.in.Name, banned)
			}
		}
	}
}

// TestDesignCardType 确认设计思路可指定类型：按类目或指标对应到卡片，笼统的要求适用于全部，主题优先于单元，
// 写明不要的不使用；数据不适合或找不到对应数据时说明原因。
func TestDesignCardType(t *testing.T) {
	region := resultInput("区域收入", []string{"区域:string", "营业收入:decimal", "去年同期营业收入:decimal", "同比:decimal"}, []any{"东", 60, 50, 20}, []any{"南", 40, 44, -9})
	fee := resultInput("费用", []string{"费用类型:string", "费用金额:decimal", "占比:decimal"}, []any{"人工", 60, 60}, []any{"物流", 40, 40})
	for _, tc := range []struct{ design, topic, want string }{
		{"", "", "combo pie"},
		{"各区域用柱状图，费用类型用条形图。", "", "column bar"},
		{"## 區域\n使用折線圖展示", "", "line pie"},
		{"## 区域\n使用折线图展示", "", "line pie"},
		{"## 品牌\n使用折线图", "", "combo pie"},
		{"## 展示要求\n使用条形图", "", "bar bar"},
		{"## 经营分析\n所有卡片使用条形图", "", "bar bar"},
		{"所有图形卡片统一使用条形图", "", "bar bar"},
		{"所有卡片用条形图。费用金额用瀑布图", "", "bar waterfall"},
		{"各区域用柱状图", "区域的营业收入用饼图", "pie pie"},
		{"不要使用饼图", "", "combo column"},
		{"按区域写明营业收入，重点说明同比", "", "combo pie"},
	} {
		charts, notes := typedCharts(tc.design, tc.topic, region, fee)
		if got := charts[0].CardType + " " + charts[1].CardType; got != tc.want {
			t.Errorf("%q %q: got %s, want %s, notes %v", tc.design, tc.topic, got, tc.want, notes)
		}
	}
	charts, _ := typedCharts("区域的营业收入、同比用组合图", "", region)
	if s := charts[0].Series; !s[0].Selected || s[1].Selected || !s[2].Selected || s[0].Kind != "bar" || s[2].Kind != "line" {
		t.Errorf("only the metrics named in the design are shown first: %+v", s)
	}
	loss := resultInput("利润", []string{"区域:string", "利润:decimal"}, []any{"东", 5}, []any{"南", -3})
	charts, _ = typedCharts("区域利润用饼图", "", loss)
	if charts[0].CardType != cardColumn || !strings.Contains(charts[0].Note, "没有负数") {
		t.Errorf("%+v", charts[0])
	}
	if _, notes := typedCharts("品牌用瀑布图", "", region, fee); len(notes) != 1 || !strings.Contains(notes[0], "没有找到对应的数据") {
		t.Error(notes)
	}
}

// TestLineLabelPlacement 确认同一类目上折线数值互不重叠：靠近时一上一下，没有空位时不显示。
func TestLineLabelPlacement(t *testing.T) {
	places, taken := placeLineLabels(map[int]float64{0: 60, 1: 64, 2: 62})
	if places[1] != "" || places[0] != "rh-below" || places[2] != "none" || len(taken) != 5 {
		t.Errorf("%v %v", places, taken)
	}
	if places, _ := placeLineLabels(map[int]float64{0: 20, 1: 80}); places[0] != "" || places[1] != "" {
		t.Error(places)
	}
}
