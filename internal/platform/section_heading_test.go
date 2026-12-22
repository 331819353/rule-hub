package platform

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestLayoutHeading 确认只描述版式的标题（含繁体与样式）被识别，带业务内容的标题不受影响。
func TestLayoutHeading(t *testing.T) {
	for heading, want := range map[string]bool{
		"对象行列表": true, "對象行列表": true, "<strong>对象行</strong>": true, "一、逐行输出": true, "列表": true, "明细行": true,
		"": false, "产品明细": false, "明细": false, "数据说明": false, "对象行为分析": false, "重点客户清单": false, "关键发现": false,
	} {
		if got := isLayoutHeading(heading); got != want {
			t.Errorf("%q: got %v", heading, got)
		}
	}
}

// TestBlankSectionHeading 确认单元与主题都接受没有标题的板块，正文不丢失，对外 HTML 不出现空标题。
func TestBlankSectionHeading(t *testing.T) {
	design := "每个对象固定输出为一行。"
	units := topicMaterialUnits()[:1] // 只检验板块标题，单元覆盖另见 topic_coverage_test.go
	for name, submit := range map[string]func(json.RawMessage) (mcpToolResult, *topicConclusionReport){
		"unit": func() func(json.RawMessage) (mcpToolResult, *topicConclusionReport) {
			job := compiledWritingFixture()
			job.design, job.optimization = design, nil
			h := newRuleConfigMCPHandler(job)
			return func(raw json.RawMessage) (mcpToolResult, *topicConclusionReport) {
				return h.call(t.Context(), "submit_unit_conclusion", raw), h.acceptedReport()
			}
		}(),
		"topic": func() func(json.RawMessage) (mcpToolResult, *topicConclusionReport) {
			h := newAnalysisTopicMCPHandler(nil, "经营", design, units, nil)
			h.data, h.owners = newTopicMaterials("经营", design, units)
			return func(raw json.RawMessage) (mcpToolResult, *topicConclusionReport) {
				return h.call(t.Context(), "submit_topic_conclusion", raw), h.acceptedReport()
			}
		}(),
	} {
		payload := func(section body) json.RawMessage {
			section["layout"], section["items"] = "paragraphs", []string{"华东未达标"}
			raw, _ := json.Marshal(body{"title": "结论", "references": []string{}, "sections": []body{section}})
			return raw
		}
		// 版式名称先退回一次，改为留空后交付。
		if res, _ := submit(payload(body{"heading": "对象行列表"})); !res.IsError {
			t.Fatal(name, "layout heading accepted")
		}
		res, report := submit(payload(body{}))
		if res.IsError || report == nil || len(report.Sections) != 1 || report.Sections[0].Heading != "" || report.Sections[0].Items[0] != "华东未达标" {
			t.Fatal(name, res.StructuredContent)
		}
		if html := conclusionAnswerHTML(conclusionPayloadFromReport(report)); strings.Contains(html, "<h4>") || !strings.Contains(html, "华东未达标") {
			t.Fatal(name, html)
		}
	}
}

// TestSectionHeadingFallback 确认退回次数用完后清空版式标题，声明的标题在留空时补上，作者声明的名称不受限制。
func TestSectionHeadingFallback(t *testing.T) {
	one := func(heading, basis string) *topicConclusionReport {
		r := &topicConclusionReport{Title: "结论", Sections: []topicConclusionBlock{{Heading: heading, DesignBasis: basis, Layout: "paragraphs", Items: []string{"正文"}}}}
		r.setStyledText("/sections/0/heading", []conclusionPart{{Text: heading, Tone: "info"}})
		return r
	}
	r := one("对象行列表", "")
	if applyDesignRule(r, "分析各产业", designGateMaxRejects, false) != "" || r.Sections[0].Heading != "" || r.StyledText["/sections/0/heading"] != nil {
		t.Fatalf("%+v", r)
	}
	r = one("", "总体判断")
	if got := applyDesignRule(r, "## 展示标题\n- 总体判断", 0, false); got != "" || r.Sections[0].Heading != "总体判断" {
		t.Fatalf("%q %+v", got, r)
	}
	r = one("对象行列表", "")
	if got := applyDesignRule(r, "## 展示标题\n- 对象行列表", 0, false); got != "" || r.Sections[0].Heading != "对象行列表" {
		t.Fatalf("%q %+v", got, r)
	}
}
