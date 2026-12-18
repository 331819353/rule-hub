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
	all, err := completeDatasets(topicMaterialUnits())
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
	if _, err := completeDatasets(units); err == nil {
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

// TestResultCharts 确认分组结果按维度绘制、比率单独成图，明细按取值较少的字段计数，标识与中间结果不绘制，
// 指标表取出数值与单位；没有合适分组时说明原因。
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
	}}}}
	charts, notes := resultCharts(units)
	var got []string
	for _, c := range charts {
		raw, _ := json.Marshal(c.Series[0].Data)
		got = append(got, strings.Join([]string{c.Dataset, c.Kind, c.Title, strings.Join(c.Categories, ","), string(raw), c.Series[0].Unit}, "|"))
	}
	want := []string{
		"月度|line|各月份的金额|10,11|[1.5,null]|", "月度|line|各月份的完成率|10,11|[95,80]|", "按代次|bar|各代次的任务数|2,3|[4,3]|",
		"明细|bar|各代次的记录数|2,10|[2,1]|条", "按包|bar|各包哈希的任务数|x,y|[7,1]|", "指标结果|bar|各对象的完成率|东,西|[95.2,1080]|%",
		"指标结果|bar|各对象的当月收入完成率|制冷,洗涤|[78.4,85]|%",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if len(notes) != 1 || !strings.Contains(notes[0], "截断") {
		t.Fatal(notes)
	}
}

// TestTypedResultPreview 确认平台内预览的数据保留全部加工结果并标明完整行数；执行记录只有数据与图表按新结构识别。
func TestTypedResultPreview(t *testing.T) {
	result := typedResult(resultData, "经营", topicMaterialUnits())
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

// TestUnitPreviewCharts 确认单元预览由在用的最终加工结果生成图表，从历史记录读出时同样可用，且不改动原记录；
// 没有加工结果时不附图表。
func TestUnitPreviewCharts(t *testing.T) {
	record, _ := previewedUnit(t)
	out := withUnitCharts(record.Result)
	charts, _ := out["charts"].([]resultChartSpec)
	if len(charts) != 1 || charts[0].Dataset != "各代次任务数" || strings.Join(charts[0].Categories, ",") != "1,2" || fmt.Sprint(charts[0].Series[0].Data) != "[1 2]" {
		t.Fatalf("%+v %v", charts, out["chartNotes"])
	}
	if record.Result["charts"] != nil {
		t.Fatal("the saved record must stay unchanged")
	}
	if out := withUnitCharts(body{"unitConclusion": nil}); out["charts"] != nil {
		t.Fatal(out)
	}
}

// TestWideTableCharts 确认宽表只用能区分各行的最少维度，优先名称而非编码；排名、恒定值与换算单位的重复列不绘制，
// 数值过多时保留靠后的几个。
func TestWideTableCharts(t *testing.T) {
	in := resultInput("门店", []string{"PERIOD:string", "STORECODE:string", "STORENAME:string", "REGION:string", "面积:decimal", "品类数:integer", "销售额元:decimal", "销售额万元:decimal", "毛利:decimal", "客流:integer", "差额:decimal", "坪效排名:integer", "完成率:decimal"},
		[]any{"10", "S1", "徐汇店", "华东", 12, 3, 3840000, "384.00", 85, 42, -16, 2, "96.0"},
		[]any{"10", "S2", "西湖店", "华东", 9, 3, 1920000, "192.00", 40, 22, -58, 5, "76.8"},
		[]any{"11", "S1", "徐汇店", "华东", 12, 3, 4000000, "400.00", 88, 44, 0, 2, "100.0"},
		[]any{"11", "S2", "西湖店", "华东", 9, 3, 2000000, "200.00", 42, 23, -50, 5, "80.0"})
	charts := groupedCharts(in)
	if len(charts) != 2 || charts[0].CategoryName != "PERIOD / STORENAME" || charts[0].Categories[1] != "10 / 西湖店" {
		t.Fatalf("%+v", charts)
	}
	var names []string
	for _, s := range charts[0].Series {
		names = append(names, s.Name)
	}
	if strings.Join(names, ",") != "销售额万元,毛利,客流,差额" || charts[1].Series[0].Name != "完成率" {
		t.Fatal(names, charts[1])
	}
	codes := groupedCharts(resultInput("目标", []string{"REGION:string", "STORECODE:string", "目标:decimal"}, []any{"华东", "S1", 4}, []any{"华东", "S2", 3}))
	if len(codes) != 1 || codes[0].CategoryName != "STORECODE" {
		t.Fatalf("%+v", codes)
	}
}
