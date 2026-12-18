package platform

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// topicMaterialUnits 是两个已完成的单元：一个带指标表，一个带超过随上下文行数的明细。
func topicMaterialUnits() []topicUnitConclusion {
	report := func(text string) *topicConclusionReport {
		return &topicConclusionReport{Title: text, Method: "compiled", Sections: []topicConclusionBlock{{Heading: "概况", Layout: "paragraphs", Items: []string{text}}}}
	}
	orders := &processedDataset{Name: "订单明细", Dataset: "ds", Columns: []engine.Column{{Field: "AMT", Label: "金额", Type: "decimal"}}}
	for i := range 60 {
		orders.Rows = append(orders.Rows, body{"AMT": json.Number([]string{"1000.5", "2000.5"}[i%2])})
	}
	return []topicUnitConclusion{
		{SectionCode: "store", Unit: "门店", Status: unitStatusComplete, Report: report("华东完成率 95.2%"), material: compiledWritingFixture()},
		{SectionCode: "order", Unit: "订单", Status: unitStatusComplete, Report: report("订单共 60 笔"), material: replayedMaterial("订单", "", engine.RuleOptimization{}, []*processedDataset{orders}, nil)},
	}
}

// TestTopicMaterials 确认主题综合可读取每个单元加工后的数据集合，只开放查询与换算；结论数字须取自单元结论、
// 数据集合或其查询结果，找不到出处时退回。
func TestTopicMaterials(t *testing.T) {
	units := topicMaterialUnits()
	h := newAnalysisTopicMCPHandler(nil, "经营总览", "先写总体判断", units, nil)
	h.data, h.owners = newTopicMaterials("经营总览", "先写总体判断", units)
	var names []string
	for _, tool := range h.tools() {
		names = append(names, tool.Name)
	}
	if got := strings.Join(names, ","); got != "get_topic_context,get_unit_conclusions,get_unit_conclusion_detail,compute,query_dataset,submit_topic_conclusion" {
		t.Fatal(got)
	}
	payload, _ := h.call(t.Context(), "get_topic_context", nil).StructuredContent.(body)
	datasets, _ := payload["datasets"].([]body)
	if len(datasets) != 3 || datasets[0]["unit"] != "u1" || datasets[2]["unit"] != "u2" || datasets[2]["rowCount"] != 60 || datasets[2]["name"] != "订单 · 订单明细" {
		t.Fatalf("%+v", datasets)
	}
	if h.call(t.Context(), "get_unit_conclusions", nil).IsError {
		t.Fatal("unit conclusions unavailable")
	}
	submit := func(item string, final bool) bool {
		raw, _ := json.Marshal(body{"title": "经营总览", "references": []string{}, "platformFinalSubmission": final, "sections": []body{{"heading": "总体", "layout": "paragraphs", "items": []string{item}}}})
		return !h.call(t.Context(), "submit_topic_conclusion", raw).IsError
	}
	if submit("大额订单合计 60015 元", false) {
		t.Fatal("a figure never read from the materials must be sent back")
	}
	if res := h.call(t.Context(), "query_dataset", json.RawMessage(`{"dataset":"d3","filters":[{"field":"AMT","op":"gt","value":1500}],"metrics":[{"op":"sum","field":"AMT","alias":"合计"}]}`)); res.IsError {
		t.Fatal(res.StructuredContent)
	}
	if !submit("华东完成率 95.2%，订单共 60 笔，大额订单合计 60015 元", false) || len(unverifiedReasons(h.acceptedReport())) != 0 {
		t.Fatal("traceable conclusion refused")
	}
	if !submit("大额订单合计 77777 元", true) || len(unverifiedReasons(h.acceptedReport())) == 0 {
		t.Fatal("the last submission must be kept but marked unverified")
	}
	if data, _ := newTopicMaterials("旧主题", "", []topicUnitConclusion{{Unit: "a"}}); data != nil {
		t.Fatal("legacy topics have no materials")
	}
}

// TestComposeDeep 确认综合成功时交付主题结论并保留净化过的样式；综合失败或数字未核对时按单元结论展示；章节不完整时不交付。
func TestComposeDeep(t *testing.T) {
	topic := topicConfig{Name: "<经营>", Compiled: &engine.CompiledTopicPlan{Format: topicPlanDeep, Mode: topicModeDeep, InputDigest: "x", Sections: []string{"store", "order"}}}
	compose := func(units []topicUnitConclusion, report *topicConclusionReport, err error) (*topicConclusionReport, error) {
		return (&Server{}).composeCompiled(t.Context(), nil, topic, units, false, func(context.Context, []topicUnitConclusion) (*topicConclusionReport, error) { return report, err })
	}
	written := func() *topicConclusionReport {
		return &topicConclusionReport{Title: "<strong>总览</strong>", Sections: []topicConclusionBlock{{Heading: "总体", Layout: "paragraphs", Items: []string{"<strong>95.2%</strong>"}}}}
	}
	report, err := compose(topicMaterialUnits(), written(), nil)
	if err != nil || report.Method != topicAnalysisMethod {
		t.Fatal(report, err)
	}
	if payload := compiledPayload(report); payload.Title != "<strong>总览</strong>" || payload.Sections[0].Items[0] != "<strong>95.2%</strong>" {
		t.Fatal(payload)
	}
	unverified := written()
	unverified.NumberCheck = &numberCheckReport{Status: numberCheckUnverified}
	for name, tc := range map[string]struct {
		report *topicConclusionReport
		err    error
	}{"failed": {nil, errors.New("timeout")}, "unverified": {unverified, nil}} {
		report, err := compose(topicMaterialUnits(), tc.report, tc.err)
		if err != nil || len(report.Sections) != 3 || report.Sections[0].Items[0] != topicFallbackNotice || compiledPayload(report).Title != "&lt;经营&gt;" {
			t.Fatal(name, report, err)
		}
	}
	if _, err := compose(topicMaterialUnits()[:1], written(), nil); err == nil {
		t.Fatal("a missing section must not be delivered")
	}
}
