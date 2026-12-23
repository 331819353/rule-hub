package platform

import (
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// TestReleasedOutputs 确认只开放发行版选择的接口，旧版本与没有执行计划的主题只有结论；三个接口不再通过 type 互相切换，
// 分页字段只用于数据接口。
func TestReleasedOutputs(t *testing.T) {
	released := topicConfig{Compiled: &engine.CompiledTopicPlan{}, Outputs: &topicOutputs{Conclusions: true, Types: []string{"conclusion", "data"}}}
	old := topicConfig{Compiled: &engine.CompiledTopicPlan{}, Outputs: &topicOutputs{Conclusions: true, Data: true}}
	for _, tc := range []struct {
		topic  topicConfig
		output serviceOutput
		open   bool
	}{{released, outputConclusions, true}, {released, outputData, true}, {released, outputCharts, false}, {old, outputConclusions, true}, {old, outputData, false}, {topicConfig{}, outputConclusions, true}, {topicConfig{}, outputData, false}} {
		err := tc.topic.requireOutput(tc.output)
		if (err == nil) != tc.open || err != nil && asProblem(err).Code != "OUTPUT_TYPE_UNAVAILABLE" {
			t.Errorf("%s: %v", tc.output, err)
		}
	}
	two := 2
	for _, tc := range []struct {
		query  conclusionQuery
		output serviceOutput
		valid  bool
	}{{conclusionQuery{Type: "conclusion"}, outputConclusions, true}, {conclusionQuery{Type: "data"}, outputConclusions, false}, {conclusionQuery{Page: &two}, outputConclusions, false},
		{conclusionQuery{PageSize: &two}, outputCharts, false}, {conclusionQuery{Page: &two, PageSize: &two, ResultID: "a.1"}, outputData, true}} {
		if _, err := tc.query.resultPage(tc.output); (err == nil) != tc.valid {
			t.Errorf("%s %+v: %v", tc.output, tc.query, err)
		}
	}
}

// TestResultPages 确认每页行数、末页与越界页正确，各集合独立分页，指定编号只返回该集合，编号或范围无效时拒绝；
// 完整结果被截断时不交付。
func TestResultPages(t *testing.T) {
	all, err := completeDatasets(topicMaterialUnits(), nil)
	if err != nil || len(all) != 3 || all[2].ResultID != "order.1" || all[2].Total != 60 {
		t.Fatalf("%+v %v", all, err)
	}
	number, size := 3, 25
	for want, n := range map[int]int{25: 2, 10: 3, 0: 4} {
		number = n
		page, err := newResultPage("order.1", &number, &size)
		if err != nil {
			t.Fatal(err)
		}
		out, err := page.pageOf(all)
		if err != nil || len(out) != 1 || len(out[0].Rows) != want || out[0].Total != 60 || out[0].TotalPages != 3 || out[0].Page != n {
			t.Fatalf("page %d: %+v %v", n, out, err)
		}
	}
	page, _ := newResultPage("", nil, nil)
	if out, err := page.pageOf(all); err != nil || len(out) != 3 || len(out[2].Rows) != 60 || out[2].PageSize != defaultResultPageSize {
		t.Fatalf("%+v %v", out, err)
	}
	page.ResultID = "order.9"
	if _, err := page.pageOf(all); err == nil || asProblem(err).Status != 404 {
		t.Fatal(err)
	}
	for _, query := range []string{"page=0", "page=x", "pageSize=0", "pageSize=1001"} {
		values, _ := url.ParseQuery(query)
		if _, err := resultPageFromQuery(values); err == nil || asProblem(err).Code != "INVALID_PARAMETERS" {
			t.Errorf("%s: %v", query, err)
		}
	}
	units := topicMaterialUnits()
	units[1].material.inputs[0].total = 61
	if _, err := completeDatasets(units, nil); err == nil {
		t.Fatal("an incomplete dataset must not be delivered as complete")
	}
}

// resultInput 由列定义（名称:类型）与行构造一个数据集合。
func resultInput(name string, columns []string, rows ...[]any) conclusionDatasetInput {
	in := conclusionDatasetInput{Name: name}
	for _, c := range columns {
		field, kind, _ := strings.Cut(c, ":")
		in.Columns = append(in.Columns, engine.Column{Field: field, Type: kind})
	}
	for _, cells := range rows {
		row := body{}
		for i, c := range in.Columns {
			row[c.Field] = cells[i]
		}
		in.Rows = append(in.Rows, row)
	}
	return in
}

// TestResultCharts 确认分组结果按维度绘制、数值与比率同图，明细按取值较少的字段计数，中间结果不绘制，
// 指标表取出数值与单位；单行、只保留部分行的结果同样有图，只有没有数据时才说明原因。
func TestResultCharts(t *testing.T) {
	middle := resultInput("中间", []string{"区域:string", "金额:decimal"}, []any{"东", 1}, []any{"西", 2})
	middle.intermediate = true
	partial := resultInput("截断", []string{"代次:integer"}, []any{2}, []any{2}, []any{3})
	partial.total = 9
	units := []topicUnitConclusion{{SectionCode: "s", Unit: "单元", material: &unitAnalysisJob{inputs: []conclusionDatasetInput{
		resultInput("月度", []string{"月份:string", "金额:decimal", "完成率:decimal"}, []any{"10", json.Number("1.50"), 95}, []any{"11", nil, 80}),
		resultInput("按代次", []string{"代次:integer", "任务数:integer"}, []any{2, 4}, []any{3, 3}),
		resultInput("明细", []string{"任务标识:string", "操作类型:string", "代次:integer", "过期时间:integer"}, []any{"a", "import", 10, 100}, []any{"b", "import", 2, 102}, []any{"c", "import", 2, 101}),
		resultInput("按包", []string{"包哈希:string", "任务数:integer"}, []any{"x", 7}, []any{"y", 1}),
		resultInput(compiledMetricDataset, []string{"对象:string", "期间:string", "指标:string", "结果:string"}, []any{"东", "", "完成率", "完成率 95.2%"}, []any{"西", "", "完成率", "完成率 1,080%"}),
		resultInput(compiledMetricDataset, []string{"对象:string", "期间:string", "指标:string", "结果:string"}, []any{"制冷", "2026-11", "当月收入 1250000.00万元 · 年累计 13337500.00万元", "完成率 78.40%"}, []any{"洗涤", "2026-11", "当月收入 980000.00万元 · 年累计 1.00万元", "完成率 85.00%"}),
		middle, partial,
		resultInput("整体", []string{"收入:decimal", "完成率:decimal"}, []any{json.Number("120"), json.Number("96")}),
		resultInput("空", []string{"收入:decimal"}),
	}}}}
	charts, notes := resultCharts(units, nil, "", nil)
	var got []string
	for _, c := range charts {
		line := []string{c.Dataset, c.Kind, c.Title, strings.Join(c.Categories, ",")}
		for _, s := range c.Series {
			raw, _ := json.Marshal(s.Data)
			line = append(line, s.Name+string(raw)+s.Unit+" "+s.Axis)
		}
		got = append(got, strings.Join(line, "|"))
	}
	want := []string{
		"月度|bar|月度|10,11|金额[1.5,null] left|完成率[95,80]% right", "按代次|bar|按代次|2,3|任务数[4,3] left",
		"明细|bar|明细|2,10|记录数[2,1]条 left", "按包|bar|按包|x,y|任务数[7,1] left", "指标结果|bar|各对象的完成率|东,西|完成率[95.2,1080]% left",
		"指标结果|bar|各对象的当月收入完成率|制冷,洗涤|当月收入完成率[78.4,85]% left", "截断|bar|截断|第 1 行,第 2 行,第 3 行|代次[2,2,3] left", "整体|bar|整体|整体|收入[120] left|完成率[96]% right",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if len(notes) != 2 || !strings.Contains(notes[0], "空") || !strings.Contains(notes[1], "收入") {
		t.Fatal(notes)
	}
}

// TestTypedResultPreview 确认平台内预览的数据保留全部加工结果并标明完整行数；执行记录只有数据与图形卡片按新结构识别。
func TestTypedResultPreview(t *testing.T) {
	result := typedResult(resultData, "经营", topicMaterialUnits(), nil, "", nil)
	datasets := result["datasets"].([]resultDataset)
	if len(datasets) != 3 || datasets[2].Total != 60 || len(datasets[2].Rows) != 60 || datasets[2].Truncated || datasets[2].SectionCode != "order" || datasets[2].Columns[0].Name != "金额" {
		t.Fatalf("%+v", datasets)
	}
	raw, _ := json.Marshal(body{"type": resultData, "title": "经营", "datasets": resultHeaders(datasets)})
	stored, ok := storedTypedResult(raw)
	if !ok || len(stored.Datasets) != 3 || stored.Datasets[2].Total != 60 || len(stored.Datasets[2].Rows) != 0 {
		t.Fatalf("%+v", stored)
	}
	if _, ok := storedTypedResult([]byte(`{"title":"结论","sections":[]}`)); ok {
		t.Fatal("a conclusion is not a typed result")
	}
}

// TestUnitPreviewCharts 确认单元预览由在用的最终加工结果生成图形卡片，从历史记录读出时同样可用，且不改动原记录；
// 没有加工结果时不附图形卡片。
func TestUnitPreviewCharts(t *testing.T) {
	record, _ := previewedUnit(t)
	out := (&Server{}).withUnitCharts(nil, nil, record.Result)
	charts, _ := out["charts"].([]resultChartSpec)
	if len(charts) != 1 || charts[0].Dataset != "各代次任务数" || strings.Join(charts[0].Categories, ",") != "1,2" || fmt.Sprint(charts[0].Series[0].Data) != "[1 2]" {
		t.Fatalf("%+v %v", charts, out["chartNotes"])
	}
	if record.Result["charts"] != nil {
		t.Fatal("the saved record must stay unchanged")
	}
	if out := (&Server{}).withUnitCharts(nil, nil, body{"unitConclusion": nil}); out["charts"] != nil {
		t.Fatal(out)
	}
}

// TestWideTableCharts 确认宽表只用能区分各行的最少维度，优先名称而非编码；排名与换算单位的重复列不绘制，
// 全部指标在同一张图中：比率用右轴折线，量纲不同的另设绘图区，恒定值可选但默认不显示。
func TestWideTableCharts(t *testing.T) {
	in := resultInput("门店", []string{"PERIOD:string", "STORECODE:string", "STORENAME:string", "REGION:string", "销售额元:decimal", "销售额万元:decimal", "目标万元:decimal", "客流:integer", "坪效排名:integer", "完成率:decimal"},
		[]any{"2026-10", "S1", "徐汇店", "华东", 3840000, "384.00", 400, 42000, 2, "96.0"},
		[]any{"2026-10", "S2", "西湖店", "华东", 1920000, "192.00", 400, 22000, 5, "76.8"},
		[]any{"2026-11", "S1", "徐汇店", "华东", 4000000, "400.00", 400, 44000, 2, "100.0"},
		[]any{"2026-11", "S2", "西湖店", "华东", 2000000, "200.00", 400, 23000, 5, "80.0"})
	charts := groupedCharts(in)
	if len(charts) != 1 || charts[0].CategoryName != "STORENAME" || charts[0].GroupName != "PERIOD" || charts[0].Categories[1] != "西湖店" {
		t.Fatalf("%+v", charts)
	}
	// 各指标的分组按单一期间核对；分组对比见 TestCrossCharts。
	in.Rows = in.Rows[:2]
	charts = groupedCharts(in)
	var got []string
	for _, s := range charts[0].Series {
		got = append(got, fmt.Sprint(s.Name, s.Unit, " ", s.Kind, " ", s.Axis, " ", s.Panel, " ", s.Selected))
	}
	want := []string{"销售额万元万元 bar left 0 true", "目标万元万元 bar left 0 true", "客流 bar left 1 false", "完成率% line right 0 true"}
	if !slices.Equal(got, want) {
		t.Fatalf("%q", got)
	}
	// 实际登记了单位而预算没有时仍可直接对比；量级悬殊的不共用坐标轴。
	mixed := resultInput("达成", []string{"区域:string", "收入:decimal", "收入预算:decimal", "费用:decimal"}, []any{"华东", 7000000, 7280000, 900}, []any{"华南", 5000000, 5560000, 800})
	mixed.Columns[1].Unit = "元"
	if s := groupedCharts(mixed)[0].Series; s[0].Panel != 0 || s[1].Panel != 0 || s[2].Panel != 1 || !s[0].Selected || !s[1].Selected {
		t.Fatalf("%+v", s)
	}
	codes := groupedCharts(resultInput("目标", []string{"REGION:string", "STORECODE:string", "目标:decimal"}, []any{"华东", "S1", 4}, []any{"华东", "S2", 3}))
	if len(codes) != 1 || codes[0].CategoryName != "STORECODE" {
		t.Fatalf("%+v", codes)
	}
}

// TestChartNames 确认英文字段依次按登记名称、来源注释与业务词汇译为中文，单位一并带出；翻译不出的保留原名并提示。
func TestChartNames(t *testing.T) {
	names := chartNames{}
	for field, comment := range map[string]string{"YLWCL": "月累计完成率(%)", "SALESTARGET": "月销售目标(万元)", "YLSJ": "当月实际(万元)"} {
		names[strings.ToLower(field)], _ = commentName(comment)
	}
	for field, want := range map[string]string{
		"YLWCL": "月累计完成率|%", "目标_SALESTARGET": "月销售目标|万元", "YLSJ_同比": "当月实际同比|%", "STORENAME": "门店名称|", "storeId": "门店编号|", "orderDate": "订单日期|",
		"SAMESTOREFLAG": "同店标识|", "SALES_AMT": "销售金额|", "SKU数": "SKU数|", "营业收入": "营业收入|", "XQZ": "XQZ|", "销售额万元": "销售额|万元", "业务单元": "业务单元|",
	} {
		n, ok := names.of(engine.Column{Field: field})
		if n.Name+"|"+n.Unit != want || ok != (field != "XQZ") {
			t.Errorf("%s: %+v %v", field, n, ok)
		}
	}
	if n, ok := commentName("门店经营面积(平方米，门店属性，每个品类行重复)"); !ok || n != (chartName{"门店经营面积", "平方米"}) {
		t.Error(n)
	}
	in := resultInput("各店", []string{"STORENAME:string", "XQZ:decimal"}, []any{"甲", 1}, []any{"乙", 2})
	charts, notes := resultCharts([]topicUnitConclusion{{material: &unitAnalysisJob{inputs: []conclusionDatasetInput{in}}}}, names, "", nil)
	if charts[0].CategoryName != "门店名称" || len(notes) != 1 || !strings.Contains(notes[0], "XQZ") || in.Columns[0].Label != "" {
		t.Fatalf("%+v %v", charts, notes)
	}
}

// TestDataColumnNames 确认数据表头译为中文并保留单位说明，译名重复时附上原字段名，字段编号与原数据不变。
func TestDataColumnNames(t *testing.T) {
	in := resultInput("各店", []string{"category:string", "storeName:string", "STORE_NAME:string", "XQZ:decimal", "销售额(万元):decimal", "目标_SALESTARGET:decimal"}, []any{"空调", "甲", "乙", 1, 2, 3})
	names := chartNames{"salestarget": {Name: "月销售目标", Unit: "万元"}}
	got := resultDatasets([]topicUnitConclusion{{material: &unitAnalysisJob{inputs: []conclusionDatasetInput{in}}}}, names, 10, 10)[0]
	var columns []string
	for _, c := range got.Columns {
		columns = append(columns, c.Field+"="+c.Name)
	}
	if want := "category=品类,storeName=门店名称,STORE_NAME=门店名称（STORE_NAME）,XQZ=XQZ,销售额(万元)=销售额(万元),目标_SALESTARGET=目标月销售目标"; strings.Join(columns, ",") != want {
		t.Fatal(columns)
	}
	if got.Rows[0]["category"] != "空调" || in.Columns[0].Label != "" {
		t.Fatal(got.Rows, in.Columns)
	}
}

// TestSharedTotalUnits 确认不同单元的同名指标合计完全相等时沿用已知单位；合计不同、数据不完整或单位有冲突时不推断。
func TestSharedTotalUnits(t *testing.T) {
	unit := func(measure string, a, b any) conclusionDatasetInput {
		in := resultInput("结果", []string{"对象:string", "销售额合计:decimal"}, []any{"甲", a}, []any{"乙", b})
		in.Columns[1].Unit = measure
		return in
	}
	run := func(inputs ...conclusionDatasetInput) string {
		units := make([]topicUnitConclusion, len(inputs))
		for i, in := range inputs {
			units[i] = topicUnitConclusion{SectionCode: string(rune('a' + i)), material: &unitAnalysisJob{inputs: []conclusionDatasetInput{in}}}
		}
		charts, _ := resultCharts(units, nil, "", nil)
		return charts[0].Series[0].Unit
	}
	known, partial := unit("元", json.Number("30.5"), 70), unit("", 60, json.Number("40.5"))
	if got := run(partial, known); got != "元" {
		t.Fatal(got)
	}
	if got := run(unit("", 60, 41), known); got != "" {
		t.Fatal("different totals:", got)
	}
	if got := run(partial, known, unit("万元", json.Number("50.5"), 50)); got != "" {
		t.Fatal("conflicting units:", got)
	}
	partial.Partial = true
	if got := run(partial, known); got != "" {
		t.Fatal("partial data:", got)
	}
}

// TestReportTableCharts 确认没有保存加工结果的预览由结论表格出图：去除标记、千分位与单位，不计合计行。
func TestReportTableCharts(t *testing.T) {
	report := topicConclusionReport{Title: "收入", Sections: []topicConclusionBlock{{Heading: "说明", Layout: "paragraphs"}, {Heading: "各区域", Layout: "table", Columns: []string{"区域", "收入（万元）", "同比"},
		Rows: [][]string{{"华东", "<strong>1,523.69</strong>", "+7.78%"}, {"华南", "1,213.62", "—"}, {"合计", "2,737.31", "7.1%"}}}}}
	charts := (&Server{}).withUnitCharts(nil, nil, body{"unitConclusion": report})["charts"].([]resultChartSpec)
	if len(charts) != 1 || charts[0].Title != "各区域" || fmt.Sprint(charts[0].Categories, charts[0].Series[0].Data, charts[0].Series[1].Data) != "[华东 华南] [1523.69 1213.62] [7.78 <nil>]" || charts[0].Series[0].Unit != "万元" || charts[0].Series[1].Unit != "%" {
		t.Fatalf("%+v", charts)
	}
}

// TestChartCard 确认每张图都有独立完整的卡片：不含脚本与外部资源，文字已转义，指标可逐一选择，
// 正负值与两侧坐标轴的零点对齐；从执行记录读回的图形卡片能生成相同的卡片。
func TestChartCard(t *testing.T) {
	in := resultInput("<img src=x>", []string{"品牌:string", "实际万元:decimal", "同期万元:decimal", "同比:decimal", "完成率:decimal"},
		[]any{"<script>甲</script>", 120, 100, 20, 96}, []any{"乙", 80, 100, -20, 70})
	single := resultInput("合计", []string{"实际万元:decimal"}, []any{200})
	charts, _ := resultCharts([]topicUnitConclusion{{Unit: "品牌", material: &unitAnalysisJob{inputs: []conclusionDatasetInput{in, single}}}}, nil, "", nil)
	cards := withCards(charts)
	if len(cards) != 2 || charts[0].HTML != "" {
		t.Fatal("each chart carries its own card, and the stored chart does not")
	}
	card := cards[0].HTML
	for _, banned := range []string{"<script", "<img", "http://", "https://", "url(", "@import", "NaN", "Inf", "%!"} {
		if strings.Contains(card, banned) {
			t.Errorf("card contains %q", banned)
		}
	}
	if strings.Count(card, `type="checkbox"`) != 4 || strings.Count(card, " checked>") != 4 || !strings.HasPrefix(card, "<section") || !strings.HasSuffix(card, "</section>") || !strings.Contains(card, "<table>") {
		t.Error(card[len(chartCardCSS):])
	}
	raw, _ := json.Marshal(body{"type": resultChart, "charts": charts})
	stored, ok := storedTypedResult(raw)
	if !ok || withCards(stored.Charts)[0].HTML != card {
		t.Error("a stored chart must render the same card")
	}
	// 早期执行记录的指标没有坐标轴与选中标记，仍能完整显示。
	old := withCards([]resultChartSpec{{Kind: "line", Title: "旧", Categories: []string{"1", "2"}, Series: []resultSeries{{Name: "金额", Data: []any{1.0, nil}}, {Name: "数量", Data: []any{nil, nil}}}}})[0].HTML
	if strings.Count(old, " checked>") != 2 || strings.Contains(old, "NaN") {
		t.Error(old[len(chartCardCSS):])
	}
}
