package platform

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// coverageUnits 是三个单元：两个有结论，第三个本次没有数据。
func coverageUnits() []topicUnitConclusion {
	unit := func(code, name, label string, values ...string) topicUnitConclusion {
		p := &processedDataset{Name: name + "汇总", Dataset: "ds", Columns: []engine.Column{{Field: "R", Label: "区域", Type: "string"}, {Field: "V", Label: label, Type: "decimal"}}}
		block := topicConclusionBlock{Heading: name + "汇总", Layout: "table", Columns: []string{"区域", label}}
		for i, v := range values {
			region := []string{"华东", "<华南>"}[i]
			p.Rows = append(p.Rows, body{"R": region, "V": json.Number(v)})
			block.Rows = append(block.Rows, []string{region, v})
		}
		report := &topicConclusionReport{Title: name, Method: "compiled", Sections: []topicConclusionBlock{block}, Evidence: []topicConclusionEvidence{{ID: code + "/p1", SectionCode: code}}}
		return topicUnitConclusion{SectionCode: code, Unit: name, Status: unitStatusComplete, Report: report, material: replayedMaterial(name, "", engine.RuleOptimization{}, []*processedDataset{p}, nil)}
	}
	return []topicUnitConclusion{unit("sales", "销售", "销售净额", "1250.5", "980"), unit("stock", "库存", "周转天数", "45.2", "61.8"), unit("refund", "退货", "退货金额")}
}

func paragraph(text string) *topicConclusionReport {
	return &topicConclusionReport{Title: "总览", Sections: []topicConclusionBlock{{Heading: "总体", Layout: "paragraphs", Items: []string{text}}}}
}

// TestOmittedUnits 确认按正文判断单元是否写到：名称、专属指标或专属数字任一出现即可，共有的区域名称不算，没有数据的单元不要求。
func TestOmittedUnits(t *testing.T) {
	for text, want := range map[string]int{
		"华东销售净额 1,250.50 元":                1,
		"华东销售净额 1,250.50 元，库存偏高":           0,
		"华东销售净额 1,250.50 元，周转天数偏长":         0,
		"华东销售净额 1,250.50 元，最慢的区域需要 61.8 天": 0,
		"华东表现较好，华南需要关注":                    2,
	} {
		if got := omittedUnits(paragraph(text), coverageUnits()); len(got) != want {
			t.Errorf("%s: %v", text, got)
		}
	}
	if omittedUnits(paragraph("无"), coverageUnits()[:1]) != nil {
		t.Fatal("a single unit topic needs no coverage check")
	}
}

// TestTopicCoverageFeedback 确认漏写单元只退回一次，最后一次提交不退回。
func TestTopicCoverageFeedback(t *testing.T) {
	submit := func(h *analysisTopicMCPHandler, text string, final bool) mcpToolResult {
		raw, _ := json.Marshal(body{"title": "总览", "references": []string{"u1", "u2"}, "platformFinalSubmission": final, "sections": []body{{"heading": "总体", "layout": "paragraphs", "items": []string{text}}}})
		return h.call(t.Context(), "submit_topic_conclusion", raw)
	}
	open := func() *analysisTopicMCPHandler {
		h := newAnalysisTopicMCPHandler(nil, "总览", "", coverageUnits(), nil)
		h.data, h.owners = newTopicMaterials("总览", "", h.units)
		return h
	}
	const partial = "华东销售净额 1,250.50 元"
	h := open()
	first := submit(h, partial, false)
	raw, _ := json.Marshal(first.StructuredContent)
	if !first.IsError || !strings.Contains(string(raw), "库存") || strings.Contains(string(raw), "退货") {
		t.Fatal(string(raw))
	}
	if second := submit(h, partial, false); second.IsError {
		t.Fatal(second.StructuredContent)
	}
	if last := submit(open(), partial, true); last.IsError {
		t.Fatal(last.StructuredContent)
	}
	if clipped := clippedContent([]topicConclusionBlock{{Layout: "table", Rows: make([][]string, 61)}, {Layout: "bullets", Items: make([]string, 24)}}); len(clipped) != 1 {
		t.Fatal(clipped)
	}
}

// TestRestoreOmittedUnits 确认仍漏写的单元附在末尾并已转义；设计思路限定输出时只提示，不增加板块。
func TestRestoreOmittedUnits(t *testing.T) {
	report := paragraph("华东销售净额 1,250.50 元")
	report.restoreOmittedUnits(t.Context(), "", coverageUnits())
	if len(report.Sections) != 2 || report.Sections[1].Heading != "库存 · 库存汇总" || report.Sections[1].Rows[1][0] != "&lt;华南&gt;" ||
		report.Sections[1].markup != markupAll || len(report.Evidence) != 1 || len(report.coverageNotices()) != 1 {
		t.Fatalf("%+v", report)
	}
	if left := omittedUnits(report, coverageUnits()); len(left) != 0 {
		t.Fatal(left)
	}
	limited := paragraph("华东销售净额 1,250.50 元")
	limited.restoreOmittedUnits(t.Context(), "## 展示标题\n- 总体", coverageUnits())
	if len(limited.Sections) != 1 || len(limited.OmittedUnits) != 1 || !strings.Contains(limited.coverageNotices()[0], "库存") {
		t.Fatalf("%+v", limited)
	}
	if (*topicConclusionReport)(nil).coverageNotices() != nil {
		t.Fatal("no conclusion, no notice")
	}
}

// TestSynthesisRestoresOmittedUnit 走完整的综合流程：智能体被退回后仍只写一个单元，交付的主题结论须带有另一个单元的数据。
func TestSynthesisRestoresOmittedUnit(t *testing.T) {
	s := new(Server)
	platform := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { s.ServeHTTP(w, r) }))
	defer platform.Close()
	if err := s.ConfigureInternalURL(platform.URL); err != nil {
		t.Fatal(err)
	}
	rejected := 0
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req unifiedAgentRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Skill != mcpAnalysisDomain {
			http.Error(w, "unexpected skill", http.StatusBadRequest)
			return
		}
		call := func(name string, args body) map[string]any {
			raw, _ := json.Marshal(body{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": body{"name": name, "arguments": args}})
			rpc, _ := http.NewRequestWithContext(r.Context(), http.MethodPost, req.MCPURL, bytes.NewReader(raw))
			rpc.Header.Set("Content-Type", "application/json")
			rpc.Header.Set("Authorization", "Bearer "+req.ExecutionToken)
			resp, err := http.DefaultClient.Do(rpc)
			if err != nil {
				t.Error(err)
				return nil
			}
			defer resp.Body.Close()
			var out struct {
				Result map[string]any `json:"result"`
			}
			_ = json.NewDecoder(resp.Body).Decode(&out)
			return out.Result
		}
		call("get_unit_conclusions", body{})
		conclusion := body{"title": "总览", "references": []string{"u1"}, "sections": []body{{"heading": "总体", "layout": "paragraphs", "items": []string{"华东销售净额 1,250.50 元"}}}}
		out := call("submit_topic_conclusion", conclusion)
		if out["isError"] == true {
			rejected++
			out = call("submit_topic_conclusion", conclusion)
		}
		_ = json.NewEncoder(w).Encode(out["structuredContent"].(map[string]any)["conclusion"])
	}))
	defer agent.Close()
	if err := s.ConfigureAgent(agent.URL, "secret"); err != nil {
		t.Fatal(err)
	}
	report, err := s.synthesizeTopicFromUnits(t.Context(), mcpSessionMeta{TenantID: "t1", Actor: "u1", Mode: "service"}, "总览", "概括各单元的经营情况", coverageUnits())
	if err != nil || report == nil || rejected != 1 {
		t.Fatal(report, err, rejected)
	}
	if len(report.Sections) != 2 || report.Sections[1].Rows[0][1] != "45.2" || len(report.AppendedUnits) != 1 {
		t.Fatalf("%+v", report)
	}
}
