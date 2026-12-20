package platform

import (
	"encoding/json"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// TestBriefScopeAndTies 同值并列、不等值的不同名次、独立核对、实体转义与自定义设计分流。
func TestBriefScopeAndTies(t *testing.T) {
	h := chainHandler(t)
	h.job.title = "渠道经营"
	h.job.orchestrating = true
	h.job.optimization = &engine.RuleOptimization{LogicCards: []engine.RuleCard{{Instruction: "按区域汇总收入与预算"}}}
	h.job.inputs[0].Rows[2]["收入"] = "89"
	h.job.inputs[0].Rows[2]["区域"] = "<西>"
	const call = `{"dataset":"d1","steps":[{"op":"aggregate","ruleRef":"L1","groupBy":["区域"],"metrics":[{"op":"sum","field":"收入","alias":"收入合计"},{"op":"sum","field":"预算","alias":"预算合计"}]}]}`
	if r := h.processDataset([]byte(call)); r.IsError {
		t.Fatal(r.Content)
	}
	v := &topicConclusionReport{Verification: &verificationReport{}}
	report := h.boundUnitBrief(t.Context(), v)
	if report == nil || report.NumberCheck.Status != numberCheckPassed || report.ClaimCheck.Checked < 4 {
		t.Fatalf("无法写出默认分析 %+v, processing=%+v", report, h.runVerification())
	}
	if !strings.Contains(report.Sections[2].Items[0], "各项均为 89") || strings.Contains(report.Sections[1].Rows[1][0], "<西>") {
		t.Fatal(report.Sections)
	}
	h.job.design = "只列关键异常"
	if h.boundUnitBrief(t.Context(), v) != nil {
		t.Fatal("不应覆盖自定义要求")
	}
	h.job.design = ""
	h.processed[0].Partial = true
	if h.boundUnitBrief(t.Context(), v) != nil {
		t.Fatal("截断结果不可用于整体比较")
	}
}

// TestBriefTemporalAlignment 时间次序与行次序分离。跨表只对齐明示期间、字段和单位；不推断同口径。
func TestBriefTemporalAlignment(t *testing.T) {
	source := chainHandler(t, `{"op":"aggregate","ruleRef":"L1","groupBy":["区域"],"metrics":[{"op":"sum","field":"收入","alias":"本期收入"}]}`)
	a := source.processed[0]
	a.Columns[1].Unit = "元"
	a.Steps = append([]processedStepLog{{Op: "filter", Detail: body{"conditions": []body{{"field": "月份", "op": "eq", "value": "2026-02"}}}}}, a.Steps...)
	b := &processedDataset{ID: "p1", Input: "d1", Columns: []engine.Column{{Field: "月份", Type: "string"}, {Field: "收入", Type: "decimal", Unit: "元"}}, Rows: []body{{"月份": "2026-02", "收入": "209"}, {"月份": "2026-01", "收入": "200"}}, Lineage: [][]int{{1}, {2}}}
	units := []topicUnitConclusion{}
	for i, entry := range []*processedDataset{a, b} {
		title := []string{"区域账", "月账"}[i]
		material := replayedMaterial(title, "", engine.RuleOptimization{}, []*processedDataset{entry}, nil)
		units = append(units, topicUnitConclusion{Status: unitStatusComplete, Report: &topicConclusionReport{}, material: material, Unit: title})
	}
	h := newAnalysisTopicMCPHandler(nil, "核对", "", units, nil)
	h.data, h.owners = newTopicMaterials(h.title, "", units)
	report := h.boundTopicBrief(t.Context())
	if report == nil {
		t.Fatal("未能形成双单元简报")
	}
	text := ""
	for _, item := range conclusionTexts(report) {
		text += item[1]
	}
	if !strings.Contains(text, "数值相符") || !strings.Contains(text, "增加 9") || strings.Contains(text, "口径一致") {
		t.Fatal(text)
	}
	b.Columns[1].Unit = "万元"
	report = h.boundTopicBrief(t.Context())
	if report == nil {
		t.Fatal("应分别呈现不同单位")
	}
	for _, item := range conclusionTexts(report) {
		if strings.Contains(item[1], "数值相符") {
			t.Fatal("跨单位误比")
		}
	}
}

// TestVerifiedResultFallback 写好正文又带了 verifiedResult 时按正文核对；只引用且不成立时，反馈须说明去掉该字段。
func TestVerifiedResultFallback(t *testing.T) {
	h := chainHandler(t, overallSteps)
	h.job.optimization = &engine.RuleOptimization{LogicCards: []engine.RuleCard{{Title: "汇总", Instruction: "按区域汇总收入与预算并计算达成率"}}}
	text := func(args string) string {
		raw, _ := json.Marshal(h.submitUnitConclusion(t.Context(), json.RawMessage(args)))
		return string(raw)
	}
	if got := text(`{"title":"核对","sections":[],"verifiedResult":"p1"}`); !strings.Contains(got, "去掉 verifiedResult") {
		t.Fatal(got)
	}
	if got := text(`{"title":"区域收入","verifiedResult":"p1","sections":[{"heading":"概况","layout":"bullets","items":["华东收入 120 元"]}]}`); !strings.Contains(got, `"accepted":true`) && !strings.Contains(got, `\"accepted\":true`) {
		t.Fatal(got)
	}
}
