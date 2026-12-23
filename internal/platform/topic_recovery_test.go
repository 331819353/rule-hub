package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// recoveryHandler 建立带有数据集合的主题综合会话。
func recoveryHandler(design string) *analysisTopicMCPHandler {
	h := newAnalysisTopicMCPHandler(nil, "总览", design, coverageUnits(), nil)
	h.data, h.owners = newTopicMaterials("总览", design, h.units)
	h.reviewing = true
	return h
}

// callTopicTool 以 JSON 参数调用会话工具。
func callTopicTool(t *testing.T, h *analysisTopicMCPHandler, name string, args body) mcpToolResult {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return h.call(t.Context(), name, raw)
}

// TestSaveTopicSection 确认板块逐个保存、可重写，有数字问题时提示但仍保留，最后只填标题即可提交整份结论。
func TestSaveTopicSection(t *testing.T) {
	h := recoveryHandler("")
	save := func(args body) body {
		out, _ := callTopicTool(t, h, "save_topic_section", args).StructuredContent.(body)
		return out
	}
	if out := save(body{"heading": "销售", "layout": "bullets", "items": []string{"华东销售净额 1,250.50 元"}}); out["saved"] != true || out["problems"] != nil {
		t.Fatal(out)
	}
	if out := save(body{"heading": "库存", "layout": "bullets", "items": []string{"库存周转天数 99.7 天"}}); out["saved"] != true || out["section"] != 2 || !strings.Contains(out["problems"].(string), "99.7") {
		t.Fatal(out)
	}
	if out := save(body{"section": 2, "heading": "库存", "layout": "bullets", "items": []string{"库存周转天数最长 61.8 天"}}); out["total"] != 2 || out["problems"] != nil {
		t.Fatal(out)
	}
	for _, bad := range []body{
		{"section": 9, "layout": "bullets", "items": []string{"x"}},
		{"layout": "bullets"},
		{"layout": "table", "columns": []string{"区域", "净额"}, "rows": [][]string{{"华东"}}},
	} {
		if out := save(bad); out["saved"] != false {
			t.Fatal(bad, out)
		}
	}
	if payload, _ := h.call(t.Context(), "get_topic_context", nil).StructuredContent.(body); len(payload["savedSections"].([]any)) != 2 {
		t.Fatal("a retry must see what was already written")
	}
	callTopicTool(t, h, "get_unit_conclusions", body{})
	if res := callTopicTool(t, h, "submit_topic_conclusion", body{"title": "经营总览", "references": []string{"u1"}, "sections": []any{}}); res.IsError {
		t.Fatal(res.StructuredContent)
	}
	if got := h.acceptedReport(); len(got.Sections) != 2 || got.Sections[1].Items[0] != "库存周转天数最长 61.8 天" {
		t.Fatalf("%+v", got)
	}
}

// TestSaveNarrativeSection 确认保存时就指出只有表格的说明板块，改为文字后不再提示。
func TestSaveNarrativeSection(t *testing.T) {
	h := recoveryHandler("先说明销售表现，再分析库存。")
	save := func(args body) body {
		out, _ := callTopicTool(t, h, "save_topic_section", args).StructuredContent.(body)
		return out
	}
	if out := save(body{"heading": "销售", "designBasis": "先说明销售表现", "layout": "table", "columns": []string{"区域", "净额"}, "rows": [][]string{{"华东", "1,250.50"}}}); out["saved"] != true || !strings.Contains(fmt.Sprint(out["problems"]), "只有表格") {
		t.Fatal(out)
	}
	if out := save(body{"section": 1, "heading": "销售", "designBasis": "先说明销售表现", "layout": "paragraphs", "items": []string{"华东销售净额 1,250.50 元"}}); out["saved"] != true || out["problems"] != nil {
		t.Fatal(out)
	}
}

// TestRecoverDraft 确认没有提交时用已保存的板块组成结论，格式有误的板块不影响其他板块；没有草稿时返回 nil。
func TestRecoverDraft(t *testing.T) {
	h := recoveryHandler("")
	if h.recoverDraft(t.Context()) != nil {
		t.Fatal("nothing was written")
	}
	h.draft.save(json.RawMessage(`{"sections":[{"heading":"销售","layout":"bullets","items":["华东销售净额 1,250.50 元"]},{"heading":"错位","layout":"table","columns":["区域","净额"],"rows":[["华东"]]}]}`))
	// 运行超时后上下文已到期，仍须能够整理。
	ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	got := h.recoverDraft(ctx)
	if got == nil || !got.Recovered || got.Title != "总览" || len(got.Sections) != 1 || len(got.Evidence) == 0 {
		t.Fatalf("%+v", got)
	}
}

// TestSettleTopic 确认没有依据的数字只删去所在的句子、单元格、标题或板块，其余内容保留且全部通过核对。
func TestSettleTopic(t *testing.T) {
	h := recoveryHandler("")
	report := &topicConclusionReport{Title: "净额 77777 元", Sections: []topicConclusionBlock{
		{Heading: "增长 88.8%", Layout: "paragraphs", Items: []string{"华东销售净额 1,250.50 元。预计可达 99999 元。", "目标 66666 元"}},
		{Heading: "只有错误", Layout: "bullets", Items: []string{"合计 55555 元"}},
		{Heading: "明细", Layout: "table", Columns: []string{"区域", "销售净额"}, Rows: [][]string{{"华东", "1250.5"}, {"华南", "44444"}}},
	}, StyledText: map[string][]conclusionPart{"/sections/2/rows/0/1": {{Text: "1250.5", Tone: "met"}}, "/sections/1/items/0": {{Text: "合计 55555 元", Tone: "critical"}}}}
	got := h.settle(t.Context(), report)
	if got == nil || len(unverifiedReasons(got)) != 0 {
		t.Fatalf("%+v", got)
	}
	if got.Title != "总览" || len(got.Sections) != 2 || got.Sections[0].Heading != "" || len(got.Sections[0].Items) != 1 || got.Sections[0].Items[0] != "华东销售净额 1,250.50 元。" {
		t.Fatalf("%+v", got)
	}
	if rows := got.Sections[1].Rows; len(rows) != 1 || rows[0][1] != "1250.5" || len(got.StyledText["/sections/1/rows/0/1"]) != 1 || len(got.StyledText) != 1 {
		t.Fatalf("%+v", got)
	}
	if got.Trimmed != 6 || len(got.coverageNotices()) != 1 || report.Title != "净额 77777 元" {
		t.Fatal(got.Trimmed, got.coverageNotices(), report.Title)
	}
	if h.settle(t.Context(), paragraph("合计 55555 元")) != nil {
		t.Fatal("a conclusion without any supported text must not be delivered")
	}
	clean := h.settle(t.Context(), paragraph("华东销售净额 1,250.50 元"))
	if clean.Trimmed != 0 || len(clean.coverageNotices()) != 0 || clean.Sections[0].Heading != "总体" {
		t.Fatalf("%+v", clean)
	}
}

// TestSettleClaims 确认仍不成立的比较只删去所在句子；只是金额写法不合要求时保留内容并注明。
func TestSettleClaims(t *testing.T) {
	h := recoveryHandler("")
	report := paragraph("华东销售净额 1,250.50 元。华东低于华南。")
	report.ClaimCheck = &claimCheckReport{Status: claimsUnverified, Remaining: []string{"「华东低于华南」：不成立"}, disputed: []disputedText{{path: "/sections/0/items/0", quote: "华东低于华南"}}}
	if got := h.settle(t.Context(), report); got.Sections[0].Items[0] != "华东销售净额 1,250.50 元。" || len(unverifiedReasons(got)) != 0 || len(got.Unverified) != 0 {
		t.Fatalf("%+v %+v", got, got.ClaimCheck)
	}
	worded := paragraph("华东销售净额 1,250.50 元")
	worded.ClaimCheck = &claimCheckReport{Status: claimsUnverified, Remaining: []string{yuanProblem}, disputed: disputedTextsOf([]conclusionIssue{{Path: "/sections/0/items/0", Problems: []string{yuanProblem + "，改写"}}}, nil)}
	if got := h.settle(t.Context(), worded); got.Trimmed != 0 || len(unverifiedReasons(got)) != 0 || len(got.Unverified) != 1 {
		t.Fatalf("%+v", got)
	}
}

// TestTopicAttempts 确认重试时限足够短，剩余时间不多时仍能续写。
func TestTopicAttempts(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 205*time.Second)
	defer cancel()
	plan, _ := topicAttempts(ctx).Value(piAttemptPlanKey{}).(piAttemptPlan)
	if plan.First < 160*time.Second || plan.First > 165*time.Second || plan.Retry != topicRetryBudget {
		t.Fatal(plan)
	}
	expired, stop := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer stop()
	if topicAttempts(expired) != expired {
		t.Fatal("an expired context needs no plan")
	}
}

// TestSynthesisSurvivesInterruptedRuns 走完整流程：首次运行保存一个板块后中断，重试沿用已保存的板块并提交；
// 两次都中断时，由平台用已保存的内容交付。
func TestSynthesisSurvivesInterruptedRuns(t *testing.T) {
	for name, resumes := range map[string]bool{"resumed": true, "recovered": false} {
		t.Run(name, func(t *testing.T) {
			s := new(Server)
			platform := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { s.ServeHTTP(w, r) }))
			defer platform.Close()
			if err := s.ConfigureInternalURL(platform.URL); err != nil {
				t.Fatal(err)
			}
			runs := 0
			agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req unifiedAgentRequest
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Skill != mcpAnalysisDomain {
					http.Error(w, "unexpected skill", http.StatusBadRequest)
					return
				}
				runs++
				call := func(tool string, args body) map[string]any {
					raw, _ := json.Marshal(body{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": body{"name": tool, "arguments": args}})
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
				saved, _ := call("get_topic_context", body{})["structuredContent"].(map[string]any)["savedSections"].([]any)
				if runs == 1 {
					call("save_topic_section", body{"heading": "总体", "layout": "bullets", "items": []string{"华东销售净额 1,250.50 元", "库存周转天数最长 61.8 天"}})
				}
				if runs == 1 || !resumes {
					w.WriteHeader(http.StatusBadGateway)
					_, _ = w.Write([]byte(`{"error":"model_run_failed","reason":"incomplete"}`))
					return
				}
				if len(saved) != 1 {
					t.Error("the retry did not see the saved section")
				}
				call("get_unit_conclusions", body{})
				out := call("submit_topic_conclusion", body{"title": "续写完成", "references": []string{"u1", "u2"}})
				_ = json.NewEncoder(w).Encode(out["structuredContent"].(map[string]any)["conclusion"])
			}))
			defer agent.Close()
			if err := s.ConfigureAgent(agent.URL, "secret"); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 200*time.Second)
			defer cancel()
			report, err := s.synthesizeTopicFromUnits(ctx, mcpSessionMeta{TenantID: "t1", Actor: "u1", Mode: "service"}, "总览", "概括各单元的经营情况", coverageUnits())
			if err != nil || report == nil || runs != 2 || len(report.Sections) != 1 || len(report.Sections[0].Items) != 2 {
				t.Fatalf("%+v %v runs=%d", report, err, runs)
			}
			if report.Recovered == resumes || resumes && report.Title != "续写完成" {
				t.Fatalf("%+v", report)
			}
		})
	}
}

// TestAssembledTopic 确认没有任何综合内容时仍交付各单元结论，正文不含运行说明，原因只出现在提示中。
func TestAssembledTopic(t *testing.T) {
	report := assembledTopic("总览", coverageUnits())
	if len(report.Sections) < 2 || report.Sections[0].Heading != "销售 · 销售汇总" || len(report.Evidence) != 3 {
		t.Fatalf("%+v", report)
	}
	raw, _ := json.Marshal(compiledPayload(report))
	if strings.Contains(string(raw), "未能") || len(report.coverageNotices()) != 1 {
		t.Fatal(string(raw))
	}
}
