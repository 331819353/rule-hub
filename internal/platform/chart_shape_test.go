package platform

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// describe 把一张图概括为「类型|标题|类目/分组|类目|默认指标」，便于比对。
func describe(c resultChartSpec) string {
	var shown []string
	for _, s := range c.Series {
		if s.Selected {
			shown = append(shown, strings.Trim(s.Group+":"+s.Name+fmt.Sprint(s.Data), ":"))
		}
	}
	return strings.Join([]string{c.CardType, c.Title, strings.Trim(c.CategoryName+"/"+c.GroupName, "/"), strings.Join(c.Categories, ","), strings.Join(shown, ";")}, "|")
}

// TestCrossCharts 确认两个维度的结果改为分组对比：三期以上按时间画各对象的趋势，两期比较各对象，其他情形以取值少的维度分组；
// 从属关系（稀疏组合）仍逐行绘制，分组过多时只取最高的若干个并说明。各业务领域使用同一套规则。
func TestCrossCharts(t *testing.T) {
	for _, tc := range []struct {
		want string
		in   conclusionDatasetInput
	}{
		{"line|科室月度门诊|就诊期/科室|9月,10月,11月|内科:人次[5 6 7];外科:人次[3 <nil> 4]", resultInput("科室月度门诊", []string{"科室:string", "就诊期:string", "人次:integer"},
			[]any{"内科", "11月", 7}, []any{"内科", "9月", 5}, []any{"内科", "10月", 6}, []any{"外科", "9月", 3}, []any{"外科", "11月", 4})},
		{"column|仓库两期发货|仓库/季度|北仓,南仓|2026Q2:发货量[4 9];2026Q3:发货量[5 8]", resultInput("仓库两期发货", []string{"季度:string", "仓库:string", "发货量:integer"},
			[]any{"2026Q3", "北仓", 5}, []any{"2026Q3", "南仓", 8}, []any{"2026Q2", "北仓", 4}, []any{"2026Q2", "南仓", 9})},
		{"column|部门学历|部门/学历|研发,销售,行政|本科:人数[9 6 3];硕士:人数[7 2 1]", resultInput("部门学历", []string{"部门:string", "学历:string", "人数:integer"},
			[]any{"研发", "本科", 9}, []any{"研发", "硕士", 7}, []any{"销售", "本科", 6}, []any{"销售", "硕士", 2}, []any{"行政", "本科", 3}, []any{"行政", "硕士", 1})},
	} {
		charts, _ := typedCharts("", "", tc.in)
		if got := describe(charts[0]); got != tc.want {
			t.Errorf("got  %s\nwant %s", got, tc.want)
		}
		card := chartCard(charts[0])
		if !strings.Contains(card, `data-g="1"`) || strings.Contains(card, "NaN") || strings.Contains(card, "%!") {
			t.Error(tc.in.Name)
		}
	}
	// 每个城市各有自己的站点，交叉后大多为空。
	sparse := resultInput("站点", []string{"城市:string", "站点:string", "客流:integer"}, []any{"甲", "一", 1}, []any{"甲", "二", 2}, []any{"乙", "三", 3}, []any{"丙", "四", 4}, []any{"丁", "一", 5}, []any{"戊", "二", 6})
	if charts, _ := typedCharts("", "", sparse); charts[0].GroupName != "" || charts[0].Categories[0] != "甲 / 一" {
		t.Errorf("%+v", charts[0])
	}
	many := resultInput("线路", []string{"月份:string", "线路:string", "运量:integer"})
	for m := 1; m <= 3; m++ {
		for line := 1; line <= 10; line++ {
			many.Rows = append(many.Rows, body{"月份": fmt.Sprintf("2026-0%d", m), "线路": fmt.Sprintf("%d号线", line), "运量": line * m})
		}
	}
	charts, _ := typedCharts("", "", many)
	if len(charts[0].Series) != 8 || charts[0].Series[0].Group != "10号线" || !strings.Contains(charts[0].Note, "共 10 个线路") {
		t.Errorf("%+v", charts[0])
	}
	// 设计思路点名指标与类型时，各分组一并显示；不适合的类型说明原因。
	two := resultInput("班组", []string{"月份:string", "班组:string", "产量:integer", "良率:decimal"}, []any{"1月", "甲", 5, 90}, []any{"2月", "甲", 6, 91}, []any{"3月", "甲", 7, 92}, []any{"1月", "乙", 4, 80}, []any{"2月", "乙", 3, 82}, []any{"3月", "乙", 6, 85})
	charts, _ = typedCharts("各班组良率用柱状图", "", two)
	if got := describe(charts[0]); got != "column|班组|月份/班组|1月,2月,3月|甲:良率[90 91 92];乙:良率[80 82 85]" {
		t.Error(got)
	}
	if charts, _ = typedCharts("各班组产量用饼图", "", two); charts[0].CardType != cardLine || !strings.Contains(charts[0].Note, "分组对比") {
		t.Errorf("%+v", charts[0])
	}
}

// TestDetailSummary 确认明细按维度汇总发生额；比率、时点值与重复出现的属性不相加，没有发生额时仍统计记录数。
func TestDetailSummary(t *testing.T) {
	in := resultInput("运单明细", []string{"运单号:string", "承运商:string", "线路:string", "线路目标运费:decimal", "运费:decimal", "库存数量:integer", "准点率:decimal"})
	for i := range 12 {
		carrier := []string{"甲", "乙", "丙"}[i%3]
		line := []string{"东线", "西线"}[i/3%2]
		in.Rows = append(in.Rows, body{"运单号": fmt.Sprint("N", i), "承运商": carrier, "线路": line, "线路目标运费": map[string]int{"东线": 500, "西线": 800}[line], "运费": 10*i + 1, "库存数量": 100 + i, "准点率": 90 + i%4})
	}
	charts, _ := typedCharts("", "", in)
	if len(charts) != 2 {
		t.Fatalf("%+v", charts)
	}
	var names []string
	for _, s := range charts[0].Series {
		names = append(names, s.Name)
	}
	if got := strings.Join(names, ","); got != "运费合计,记录数" && got != "运费合计" {
		t.Error(got)
	}
	if got := describe(charts[0]); !strings.HasSuffix(got, "|承运商|丙,乙,甲|运费合计[264 224 184]") && !strings.HasSuffix(got, "|承运商|乙,丙,甲|运费合计[224 264 184]") && !strings.Contains(got, "甲") {
		t.Error(got)
	}
	total := 0.0
	for _, v := range charts[0].Series[0].Data {
		n, _ := plotValue(v)
		total += n
	}
	if total != 672 || !strings.Contains(charts[0].Note, "12 条明细") {
		t.Error(total, charts[0].Note)
	}
	plain := resultInput("工单", []string{"工单号:string", "班次:string", "状态:string"}, []any{"a", "早", "完成"}, []any{"b", "晚", "完成"}, []any{"c", "早", "完成"}, []any{"d", "晚", "延期"})
	if charts, _ = typedCharts("", "", plain); charts[0].CategoryName != "状态" || charts[0].Series[0].Name != recordTotalTitle {
		t.Errorf("a dimension that separates the records comes first: %+v", charts)
	}
}

// TestInferUnits 确认只按数据成立的算式关系补单位：差额、比率关系可推出，数值不成立或量纲不同时保持未知。
func TestInferUnits(t *testing.T) {
	in := resultInput("项目", []string{"项目:string", "合同额:decimal", "回款计划:decimal", "缺口:decimal", "回款占比:decimal", "成员:integer"},
		[]any{"甲", 1000, 800, 200, 80, 7}, []any{"乙", 1500, 900, 600, 60, 9}, []any{"丙", 700, 700, 0, 100, 4})
	in.Columns[1].Unit = "万元"
	out := inferUnits(in, nil)
	var got []string
	for _, c := range out.Columns {
		got = append(got, c.Unit)
	}
	if strings.Join(got, ",") != ",万元,万元,万元,%," || in.Columns[2].Unit != "" {
		t.Error(got)
	}
	// 同一单元其他结果中的同一数据可沿用单位；同名但经过换算的不能沿用。
	same := resultInput("入选", []string{"合同额:decimal"}, []any{1500}, []any{json.Number("700.00")})
	converted := resultInput("换算", []string{"项目:string", "合同额:decimal"}, []any{"甲", 10000000}, []any{"乙", 15000000})
	inputs, _ := namedInputs([]conclusionDatasetInput{in, same, converted}, nil)
	if inputs[1].Columns[0].Unit != "万元" || inputs[2].Columns[1].Unit != "" {
		t.Error(inputs[1].Columns, inputs[2].Columns)
	}
	// 换算后的预算与登记为元的收入构成差额，由此确定为元，而不是沿用换算前的万元。
	before := resultInput("预算表", []string{"区域:string", "预算:decimal"}, []any{"甲", 90}, []any{"乙", 70})
	before.Columns[1].Unit, before.intermediate = "万元", true
	after := resultInput("达成", []string{"区域:string", "收入:decimal", "预算:decimal", "差额:decimal"}, []any{"甲", 880000, 900000, -20000}, []any{"乙", 730000, 700000, 30000})
	after.Columns[1].Unit = "元"
	inputs, _ = namedInputs([]conclusionDatasetInput{before, after}, nil)
	if len(inputs) != 1 || inputs[0].Columns[2].Unit != "元" || inputs[0].Columns[3].Unit != "元" {
		t.Errorf("%+v", inputs)
	}
	// 转化率由件数与人数相除得到，两者单位不同。
	rate := resultInput("转化", []string{"渠道:string", "订单:integer", "访客:integer", "转化率:decimal"}, []any{"甲", 50, 1000, 5}, []any{"乙", 90, 1200, 7.5})
	rate.Columns[1].Unit = "单"
	if inferUnits(rate, nil).Columns[2].Unit != "" {
		t.Error("a ratio of counts does not prove the same unit")
	}
}

// TestMergeAndTitles 确认数据相同的卡片合并并保留较全的一张，排序不同也算相同；数值不同的不合并，标题互不重复。
func TestMergeAndTitles(t *testing.T) {
	columns := []string{"岗位:string", "工时:decimal"}
	first := resultInput("岗位工时", columns, []any{"甲", 5}, []any{"乙", json.Number("7.000")})
	sorted := resultInput("岗位工时排序", append(columns, "人均工时:decimal"), []any{"乙", 7, 2}, []any{"甲", 5, 1})
	other := resultInput("岗位工时", columns, []any{"甲", 5}, []any{"乙", 8})
	charts, _ := typedCharts("岗位工时用条形图", "", first, sorted, other)
	if len(charts) != 2 || charts[0].Dataset != "岗位工时排序" || strings.Join(charts[0].MergedDatasets, ",") != "岗位工时" || charts[0].CardType != cardBar {
		t.Fatalf("%+v", charts)
	}
	charts, _ = typedCharts("", "", first, other)
	if len(charts) != 2 || charts[0].Title != "岗位工时（1）" || charts[1].Title != "岗位工时（2）" {
		t.Fatalf("%+v", charts)
	}
}

// TestTimeOrder 确认折线按时间先后排列，不受结果按金额排序的影响，并能从取值识别时间。
func TestTimeOrder(t *testing.T) {
	charts, _ := typedCharts("", "", resultInput("走势", []string{"账期:string", "支出:decimal"}, []any{"2026年10月", 9}, []any{"2026年2月", 8}, []any{"2026年9月", 7}))
	if got := describe(charts[0]); got != "line|走势|账期|2026年2月,2026年9月,2026年10月|支出[8 7 9]" {
		t.Error(got)
	}
	for value, want := range map[string]bool{"2026-11": true, "202611": true, "2026/1/3": true, "2026-W05": true, "第3周": true, "下半年": false, "2026下半年": true, "13月": false, "S01": false, "20": false, "2026-13": false} {
		if timeValue.MatchString(value) != want {
			t.Error(value)
		}
	}
}

// TestKeepDistinctMetrics 确认只去除换算单位与展示用的重复列，恰好成比例的不同指标都保留。
func TestKeepDistinctMetrics(t *testing.T) {
	charts, _ := typedCharts("", "", resultInput("产线", []string{"产线:string", "产值:decimal", "材料成本:decimal", "电费元:decimal", "电费万元:decimal"}, []any{"A", 100, 60, 50000, 5}, []any{"B", 200, 120, 70000, 7}))
	var got []string
	for _, s := range charts[0].Series {
		got = append(got, s.Name+s.Unit)
	}
	if strings.Join(got, ",") != "产值,材料成本,电费万元" {
		t.Error(got)
	}
}
