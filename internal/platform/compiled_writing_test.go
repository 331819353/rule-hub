package platform

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// compiledWritingFixture 是一份带指标表与一张明细的撰写任务：明细按渲染规则把小于 5 的行标红。
func compiledWritingFixture() *unitAnalysisJob {
	metrics := topicConclusionBlock{Columns: []string{"对象", "期间", "指标", "结果", "业务提示"}, Rows: [][]string{{"华东", "2026-11", "完成率", "95.2%", "未达标"}}}
	tables := []detailOutput{{Label: "任务清单", Dataset: "ds", Table: engine.DetailTable{Total: 2,
		Columns: []engine.RelColumn{{ID: "GEN", Name: "生成代次", Type: "integer"}}, Rows: [][]any{{json.Number("2")}, {json.Number("9")}}}}}
	opt := engine.RuleOptimization{LogicCards: []engine.RuleCard{{Title: "过滤", Category: engine.CardFilter}},
		StyleCards: []engine.RuleCard{{Title: "标红", Category: engine.CardRender, Renders: []engine.RenderRule{{Target: engine.RenderRow, Color: "red", Conditions: []engine.AssertionCondition{{Field: "GEN", Op: "lt", Value: "5"}}}}}}}
	return compiledWritingJob("门店", "先写总体判断，再列表", opt, metrics, tables, nil)
}

// TestCompiledWritingJob 确认撰写任务只读取算子链结果：不开放加工工具，数字须取自结果，渲染规则仍须落实。
func TestCompiledWritingJob(t *testing.T) {
	h := newRuleConfigMCPHandler(compiledWritingFixture())
	h.numberMode = numberCheckEnforce
	for _, tool := range h.tools() {
		if !compiledTool(tool.Name) {
			t.Fatalf("tool %s must not be offered", tool.Name)
		}
	}
	if res := h.processDataset(json.RawMessage(`{"dataset":"d1","steps":[]}`)); !res.IsError {
		t.Fatal("processing must be refused")
	}
	if payload, _ := h.call(t.Context(), "get_unit_context", nil).StructuredContent.(body); payload["dataStage"] != "compiled" {
		t.Fatalf("missing data stage: %v", payload["dataStage"])
	}
	submit := func(item, cell string) bool {
		raw, _ := json.Marshal(body{"title": "门店完成情况", "sections": []body{{"heading": "总体", "layout": "paragraphs", "items": []string{item}},
			{"heading": "清单", "layout": "table", "columns": []string{"生成代次"}, "rows": [][]string{{cell}, {"9"}}}}})
		return !h.call(t.Context(), "submit_unit_conclusion", raw).IsError
	}
	red := `<span style="color:#d93025">2</span>`
	if submit("华东完成率 88.8%，未达标", red) {
		t.Fatal("untraceable figure accepted")
	}
	if submit("华东完成率 95.2%，未达标", "2") {
		t.Fatal("missing render style accepted")
	}
	if !submit("华东完成率 95.2%，未达标", red) || len(unverifiedReasons(h.acceptedReport())) != 0 {
		t.Fatal("valid conclusion refused")
	}
}

// TestWriteCompiled 确认撰写成功才替换指标表；失败、未通过核对时保留指标表并注明，没有设计思路的单元不调用智能体。
func TestWriteCompiled(t *testing.T) {
	table := func() *topicConclusionReport { return &topicConclusionReport{Title: "表", Method: "compiled"} }
	units := []topicUnitConclusion{
		{Unit: "ok", Report: table(), analysis: &unitAnalysisJob{title: "ok"}}, {Unit: "error", Report: table(), analysis: &unitAnalysisJob{title: "error"}},
		{Unit: "unverified", Report: table(), analysis: &unitAnalysisJob{title: "unverified"}}, {Unit: "blank", Report: table()},
	}
	(&Server{}).writeCompiled(t.Context(), units, compiledWritingReserve, func(_ context.Context, job *unitAnalysisJob) (*topicConclusionReport, error) {
		report := &topicConclusionReport{Title: "结论", Method: "unit-analysis", Sections: []topicConclusionBlock{{Heading: "<strong>总体</strong>"}}}
		switch job.title {
		case "error":
			return nil, errors.New("timeout")
		case "unverified":
			report.NumberCheck = &numberCheckReport{Status: numberCheckUnverified}
		case "blank":
			t.Error("unit without a design must not be written")
		}
		return report, nil
	})
	for _, u := range units {
		written := u.Report.Title == "结论"
		if written != (u.Unit == "ok") || (len(u.Notes) > 0) != (u.Unit == "error" || u.Unit == "unverified") {
			t.Fatalf("%s: %+v", u.Unit, u)
		}
	}
	if got := compiledPayload(units[0].Report).Sections[0].Heading; got != "<strong>总体</strong>" {
		t.Fatalf("sanitized markup escaped again: %s", got)
	}
}

// TestCompiledMarkup 确认对外交付保留明细单元格按渲染规则套用的样式，来源文本仍转义；样式路径随章节位置平移。
func TestCompiledMarkup(t *testing.T) {
	d := detailOutput{Label: "<清单>", Table: engine.DetailTable{Total: 1, Columns: []engine.RelColumn{{ID: "n", Name: "名称"}}, Rows: [][]any{{"<b>x</b>"}}}}
	sets := []renderRuleSet{{Rules: []engine.RenderRule{{Target: engine.RenderRow, Color: "red"}}}}
	section := compiledPayload(&topicConclusionReport{Sections: []topicConclusionBlock{detailSection(d, sets, amountStyle{commas: true})}}).Sections[0]
	if cell := section.Rows[0][0]; !strings.Contains(cell, `<span style="color:#d93025`) || strings.Contains(cell, "<b>") || strings.Contains(section.Heading, "<清单>") {
		t.Fatal(section)
	}
	if got, ok := shiftSectionPath("/sections/2/items/1", 3); !ok || got != "/sections/5/items/1" {
		t.Fatal(got)
	}
	if _, ok := shiftSectionPath("/title", 3); ok {
		t.Fatal("title style must not move into a section")
	}
}

// TestNaturalGroupOrder 确认分组值按数值大小展示，指定了结果排序的指标保持算子链给出的顺序。
func TestNaturalGroupOrder(t *testing.T) {
	value := func(metric int, key string) engine.MeasureValue {
		return engine.MeasureValue{Metric: metric, Object: []string{key}}
	}
	vs := []engine.MeasureValue{value(0, "10"), value(0, "2"), value(0, "9"), value(1, "10"), value(1, "2")}
	got := naturalGroupOrder(vs, []engine.Measure{{}, {Steps: []engine.OperatorStep{{Op: "sort", Order: "asc"}}}})
	var keys []string
	for _, v := range got {
		keys = append(keys, v.Object[0])
	}
	if strings.Join(keys, ",") != "2,9,10,10,2" || vs[0].Object[0] != "10" {
		t.Fatal(keys)
	}
}

// TestComparableMeasures 确认两路只有计数量词、展示规则归属不同时视为一致；筛选、过滤规则归属或金额单位不同仍判分歧并说明方面。
func TestComparableMeasures(t *testing.T) {
	rules := []engine.RuleCoverage{{RuleID: "f", Kind: "logic", Steps: []engine.CoverageStep{{Category: engine.CardFilter}}}, {RuleID: "s", Kind: "style"}}
	base := engine.Measure{Label: "任务数", Formula: "value", Unit: "条", Rules: []string{"s", "f"}, Left: engine.MeasureInput{Dataset: "ds", Op: "count"}}
	same := func(m engine.Measure) bool {
		return compareMeasures(comparableMeasures([]engine.Measure{base}, rules), nil) == compareMeasures(comparableMeasures([]engine.Measure{m}, rules), nil)
	}
	other := base
	other.Unit, other.Rules = "个", []string{"f"}
	if !same(other) {
		t.Fatal("wording difference reported as disagreement")
	}
	for name, mutate := range map[string]func(*engine.Measure){
		"对应规则": func(m *engine.Measure) { m.Rules = []string{"s"} }, "取数": func(m *engine.Measure) { m.Left.By = []string{"gen"} }, "单位": func(m *engine.Measure) { m.Unit = "万" },
	} {
		changed := base
		mutate(&changed)
		if same(changed) || !strings.Contains(measureDifferences([]engine.Measure{base}, []engine.Measure{changed}, rules), name) {
			t.Errorf("%s difference missed", name)
		}
	}
}

// TestReleasedWritingKeepsAmountUnit 发布后按锁定规则撰写时，「以元为单位」的要求仍然生效，单元与主题结论一致。
func TestReleasedWritingKeepsAmountUnit(t *testing.T) {
	opt := engine.RuleOptimization{StyleCards: []engine.RuleCard{{Title: "金额", Instruction: "金额以元为单位，保留两位小数。", Category: engine.CardDisplay}}}
	job := compiledWritingJob("区域", "", opt, topicConclusionBlock{}, nil, nil)
	topic := &analysisTopicMCPHandler{units: []topicUnitConclusion{{analysis: job}}}
	plain := &analysisTopicMCPHandler{units: []topicUnitConclusion{{material: job}}}
	for name, texts := range map[string][]string{"单元": job.unitTexts(), "主题": topic.amountTexts(), "含无设计思路单元的主题": plain.amountTexts()} {
		if moneyUnitFeedback(&topicConclusionReport{Title: "收入 1,964.91 万元"}, texts) == "" {
			t.Errorf("%s结论使用万元未被发现", name)
		}
	}
}
