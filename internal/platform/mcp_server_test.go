package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"rulehub/internal/engine"
)

func TestMCPQueryDatasetDeterministicAggregationAndFiltering(t *testing.T) {
	ds := conclusionDatasetInput{
		ID:      "d1",
		Dataset: "sales",
		Name:    "销售明细",
		Columns: []engine.Column{
			{Field: "region", Label: "大区", Type: "string"},
			{Field: "channel", Label: "渠道", Type: "string"},
			{Field: "amount", Label: "金额", Type: "decimal"},
			{Field: "qty", Label: "数量", Type: "integer"},
		},
		Rows: []body{
			{"region": "华东", "channel": "线上", "amount": json.Number("100.1"), "qty": 2},
			{"region": "华东", "channel": "线下", "amount": json.Number("200.2"), "qty": 3},
			{"region": "华东", "channel": "线上", "amount": json.Number("50.0"), "qty": 1},
			{"region": "华南", "channel": "线上", "amount": json.Number("300.0"), "qty": 5},
			{"region": "华北", "channel": "线下", "amount": json.Number("20.0"), "qty": 1},
		},
	}

	// Test exact big.Rat sum/avg/min/max/count_distinct + groupBy + orderBy desc
	res, err := executeMCPDatasetQuery(ds, mcpQueryDatasetArgs{
		Dataset: "d1",
		Filters: []mcpDatasetFilter{{Field: "amount", Op: "gte", Value: 50}},
		GroupBy: []string{"大区"}, // resolve by label
		Metrics: []mcpDatasetMetric{
			{Alias: "totalAmount", Op: "sum", Field: "amount"},
			{Alias: "avgAmount", Op: "avg", Field: "amount"},
			{Alias: "maxAmount", Op: "max", Field: "amount"},
			{Alias: "channelCount", Op: "count_distinct", Field: "channel"},
			{Alias: "rows", Op: "count"},
		},
		OrderBy: []mcpDatasetOrder{{Field: "totalAmount", Direction: "desc"}},
	})
	if err != nil {
		t.Fatalf("aggregate query failed: %v", err)
	}
	if res["matchedRows"] != 4 || res["totalGroups"] != 2 {
		t.Fatalf("unexpected counts: %+v", res)
	}
	rows := res["rows"].([]body)
	if rows[0]["region"] != "华东" || rows[0]["totalAmount"] != "350.3" || rows[0]["channelCount"] != 2 || rows[0]["rows"] != 3 {
		t.Fatalf("unexpected first group (华东): %+v", rows[0])
	}
	if rows[1]["region"] != "华南" || rows[1]["totalAmount"] != "300" || rows[1]["avgAmount"] != "300" {
		t.Fatalf("unexpected second group (华南): %+v", rows[1])
	}
	sampleRefs := rows[0]["_sampleRows"].([]int)
	if len(sampleRefs) != 3 || sampleRefs[0] != 1 || sampleRefs[1] != 2 || sampleRefs[2] != 3 {
		t.Fatalf("expected 1-based _sampleRows [1,2,3], got %v", sampleRefs)
	}

	// Test detail mode with 1-based _row numbers, filter, orderBy and sample
	sampleLimit := 2
	detail, err := executeMCPDatasetQuery(ds, mcpQueryDatasetArgs{
		Dataset: "d1",
		Filters: []mcpDatasetFilter{{Field: "channel", Op: "eq", Value: "线上"}},
		OrderBy: []mcpDatasetOrder{{Field: "amount", Direction: "desc"}},
		Sample:  &sampleLimit,
	})
	if err != nil {
		t.Fatalf("detail query failed: %v", err)
	}
	detailRows := detail["rows"].([]body)
	if detail["matchedRows"] != 3 || len(detailRows) != 2 || detailRows[0]["_row"] != 4 || detailRows[1]["_row"] != 3 {
		t.Fatalf("unexpected sampled detail rows: %+v", detailRows)
	}
}

func TestMCPDualDomainProtocolAndTokenIsolation(t *testing.T) {
	s := new(Server)
	mcpHTTP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.ServeHTTP(w, r)
	}))
	defer mcpHTTP.Close()
	if err := s.ConfigureInternalURL(mcpHTTP.URL); err != nil {
		t.Fatal(err)
	}

	callRPC := func(endpoint, token string, payload body) (int, map[string]any) {
		t.Helper()
		raw, _ := json.Marshal(payload)
		req, _ := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}

	// Setup a rule-configuration MCP session
	job := &unitAnalysisJob{
		title:  "华东销售",
		design: "按渠道分析销售额",
		logic:  []engine.AgentRule{{RuleID: "r1", Name: "汇总", Enabled: true, Instruction: "汇总各渠道金额"}},
	}
	job.add("s1", "华东销售", "sales", "销售表", effectSample{Result: engine.Result{
		Columns: []engine.Column{{Field: "channel", Label: "渠道", Type: "string"}, {Field: "amount", Label: "金额", Type: "decimal"}},
		Rows:    []engine.Row{{Data: map[string]any{"channel": "线上", "amount": json.Number("120")}}},
	}})
	handler := newRuleConfigMCPHandler(job)
	token, cleanup := s.mcp.register(mcpRuleConfigDomain, mcpSessionMeta{TenantID: "t1", Actor: "u1", Mode: "preview"}, handler, mcpDefaultTokenTTL)

	// Missing token -> 401
	if status, _ := callRPC(s.mcpEndpointURL(mcpRuleConfigDomain), "", body{"jsonrpc": "2.0", "id": 1, "method": "initialize"}); status != http.StatusUnauthorized {
		t.Fatalf("missing token status = %d, want 401", status)
	}
	// Wrong domain -> 401
	if status, _ := callRPC(s.mcpEndpointURL(mcpAnalysisDomain), token, body{"jsonrpc": "2.0", "id": 1, "method": "initialize"}); status != http.StatusUnauthorized {
		t.Fatalf("wrong domain status = %d, want 401", status)
	}
	// initialize + notifications/initialized + tools/list
	if status, out := callRPC(s.mcpEndpointURL(mcpRuleConfigDomain), token, body{"jsonrpc": "2.0", "id": 1, "method": "initialize"}); status != 200 || out["result"] == nil {
		t.Fatalf("initialize failed: %d %+v", status, out)
	}
	if status, _ := callRPC(s.mcpEndpointURL(mcpRuleConfigDomain), token, body{"jsonrpc": "2.0", "method": "notifications/initialized"}); status != http.StatusAccepted {
		t.Fatalf("notifications/initialized status = %d, want 202", status)
	}
	status, listResp := callRPC(s.mcpEndpointURL(mcpRuleConfigDomain), token, body{"jsonrpc": "2.0", "id": 2, "method": "tools/list"})
	if status != 200 || len(listResp["result"].(map[string]any)["tools"].([]any)) != 5 {
		t.Fatalf("tools/list unexpected: %d %+v", status, listResp)
	}
	// submit_unit_conclusion with no renderable section -> isError: true + feedback
	_, badSubmit := callRPC(s.mcpEndpointURL(mcpRuleConfigDomain), token, body{
		"jsonrpc": "2.0", "id": 3, "method": "tools/call",
		"params": body{
			"name": "submit_unit_conclusion",
			"arguments": body{
				"title":      "销售结论",
				"sections":   []body{{"heading": "概况", "layout": "bullets", "items": []string{}}},
				"references": []body{{"dataset": "d1", "row": 99}},
			},
		},
	})
	badResult := badSubmit["result"].(map[string]any)
	if badResult["isError"] != true {
		t.Fatalf("expected isError=true for a submission without content, got %+v", badResult)
	}
	// Valid submit_unit_conclusion -> accepted: true
	_, okSubmit := callRPC(s.mcpEndpointURL(mcpRuleConfigDomain), token, body{
		"jsonrpc": "2.0", "id": 4, "method": "tools/call",
		"params": body{
			"name": "submit_unit_conclusion",
			"arguments": body{
				"title":      "销售结论",
				"sections":   []body{{"heading": "概况", "layout": "bullets", "items": []string{"线上渠道销售额 120 元"}}},
				"references": []body{{"dataset": "d1", "row": 1}},
				"tones":      body{"/sections/0/items/0": "emphasis"},
			},
		},
	})
	okResult := okSubmit["result"].(map[string]any)
	if okResult["isError"] == true || handler.acceptedReport() == nil || len(handler.acceptedReport().Evidence) != 1 {
		t.Fatalf("expected accepted unit conclusion, got %+v", okResult)
	}
	// Cleanup revokes token immediately -> 401
	cleanup()
	if status, _ := callRPC(s.mcpEndpointURL(mcpRuleConfigDomain), token, body{"jsonrpc": "2.0", "id": 5, "method": "tools/list"}); status != http.StatusUnauthorized {
		t.Fatalf("revoked token status = %d, want 401", status)
	}
}

func TestAnalysisTopicMCPEndToEndWithNestedUnitMCP(t *testing.T) {
	s := new(Server)
	mcpHTTP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.ServeHTTP(w, r)
	}))
	defer mcpHTTP.Close()
	if err := s.ConfigureInternalURL(mcpHTTP.URL); err != nil {
		t.Fatal(err)
	}

	// Mock unified Pi Agent handling both analysis-topic and rule-configuration skills via MCP!
	piServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req unifiedAgentRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad", http.StatusBadRequest)
			return
		}
		rpc := func(name string, args body) map[string]any {
			raw, _ := json.Marshal(body{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": body{"name": name, "arguments": args}})
			httpReq, _ := http.NewRequestWithContext(r.Context(), http.MethodPost, req.MCPURL, bytes.NewReader(raw))
			httpReq.Header.Set("Content-Type", "application/json")
			httpReq.Header.Set("Authorization", "Bearer "+req.ExecutionToken)
			resp, err := http.DefaultClient.Do(httpReq)
			if err != nil {
				t.Fatalf("mcp %s: %v", name, err)
			}
			defer resp.Body.Close()
			var out map[string]any
			_ = json.NewDecoder(resp.Body).Decode(&out)
			return out["result"].(map[string]any)
		}
		switch req.Skill {
		case mcpProcessingPlanDomain:
			_ = rpc("run_processing_plan", body{
				"recipes": []body{{"name": "销售合计", "datasets": []string{"d1"}, "steps": []body{{"op": "aggregate", "metrics": []body{{"alias": "合计", "op": "sum", "field": "amount"}}}}}},
				"outputs": []body{{"from": "销售合计", "grain": []string{}, "fields": []string{"合计"}, "usedBy": []body{{"type": "conclusion", "focus": "销售总额"}}}},
			})
			sub := rpc("submit_processing_plan", body{})
			_ = json.NewEncoder(w).Encode(sub["structuredContent"].(map[string]any)["conclusion"])
		case mcpRuleConfigDomain:
			q := rpc("query_dataset", body{
				"dataset": "d1",
				"metrics": []body{{"alias": "total", "op": "sum", "field": "amount"}},
			})
			sumVal := q["structuredContent"].(map[string]any)["rows"].([]any)[0].(map[string]any)["total"]
			sub := rpc("submit_unit_conclusion", body{
				"title":      "销售单元结论",
				"sections":   []body{{"heading": "汇总", "layout": "bullets", "items": []string{"总销售额 " + sumVal.(string)}}},
				"references": []body{{"dataset": "d1", "row": 1}},
			})
			_ = json.NewEncoder(w).Encode(sub["structuredContent"].(map[string]any)["conclusion"])
		case mcpAnalysisDomain:
			_ = rpc("get_topic_context", body{})
			unitsRes := rpc("get_unit_conclusions", body{})
			unitsList := unitsRes["structuredContent"].(map[string]any)["units"].([]any)
			if len(unitsList) != 2 {
				t.Errorf("expected 2 units, got %d", len(unitsList))
			}
			sub := rpc("submit_topic_conclusion", body{
				"title":      "经营主题最终结论",
				"sections":   []body{{"heading": "总体判断", "layout": "bullets", "items": []string{"销售总计 350，库存单元暂无数据"}}},
				"references": []string{"u1.e1"},
				"tones":      body{"/sections/0/items/0": "info"},
			})
			_ = json.NewEncoder(w).Encode(sub["structuredContent"].(map[string]any)["conclusion"])
		default:
			t.Errorf("unexpected skill %q", req.Skill)
			http.Error(w, "unknown skill", http.StatusBadRequest)
		}
	}))
	defer piServer.Close()
	// This mock Pi only serves the main skills; independent recompute has its own tests (recompute_test.go).
	_ = s.ConfigureRecompute(recomputeOff)
	if err := s.ConfigureAgent(piServer.URL, "secret"); err != nil {
		t.Fatal(err)
	}

	salesJob := &unitAnalysisJob{
		title: "销售",
		meta:  mcpSessionMeta{TenantID: "t1", Actor: "u1", Mode: "service"},
	}
	salesJob.add("sales", "销售", "orders", "订单表", effectSample{Result: engine.Result{
		Columns: []engine.Column{{Field: "amount", Label: "金额", Type: "decimal"}},
		Rows: []engine.Row{
			{Data: map[string]any{"amount": json.Number("150")}},
			{Data: map[string]any{"amount": json.Number("200")}},
		},
	}})
	units := []topicUnitConclusion{
		{SectionCode: "sales", Unit: "销售", Status: unitStatusComplete, inputs: salesJob.inputs, analysis: salesJob},
		{SectionCode: "stock", Unit: "库存", Status: unitStatusMissing, Notes: []string{"当前条件下没有数据"}, analysis: &unitAnalysisJob{title: "库存"}},
	}

	report, err := s.synthesizeTopicFromUnits(t.Context(), mcpSessionMeta{TenantID: "t1", Actor: "u1", Mode: "service"}, "经营总览", "汇总各单元", units)
	if err != nil {
		t.Fatalf("synthesizeTopicFromUnits failed: %v", err)
	}
	if report == nil || report.Title != "经营主题最终结论" || len(report.Evidence) != 1 || report.Evidence[0].SectionCode != "sales" {
		t.Fatalf("unexpected topic report: %+v", report)
	}
	if units[0].Report == nil || units[0].Report.Title != "销售单元结论" || units[1].Status != unitStatusMissing {
		t.Fatalf("unexpected unit outcomes: %+v", units)
	}
}

func TestAnalysisTopicMCPAllowsAgentChosenSections(t *testing.T) {
	units := []topicUnitConclusion{
		{
			SectionCode: "sales",
			Unit:        "销售",
			Status:      unitStatusComplete,
			Report: &topicConclusionReport{
				Title:    "销售单元结论",
				Sections: []topicConclusionBlock{{Heading: "概况", Layout: "bullets", Items: []string{"销售额 350 万元"}}},
				Evidence: []topicConclusionEvidence{{ID: "d1.1", SectionCode: "sales", Data: body{"amount": "350"}}},
			},
		},
	}

	customDesign := "## 经营概况\n总结各渠道表现\n## 区域对比\n对比华东与华南"
	handler := newAnalysisTopicMCPHandler(nil, "经营总览", customDesign, units, nil)

	// get_topic_context should carry structureRequirement and omit defaultUnitDesign for blank unit design
	ctxRes := handler.call(t.Context(), "get_topic_context", nil)
	ctxBody := ctxRes.StructuredContent.(body)
	if ctxBody["defaultDesign"] != false || ctxBody["structureRequirement"] == "" {
		t.Fatalf("expected custom design structureRequirement, got %+v", ctxBody)
	}
	ctxUnits := ctxBody["units"].([]body)
	if _, hasDesign := ctxUnits[0]["design"]; hasDesign {
		t.Fatalf("expected blank unit design to be omitted in topic context, got %+v", ctxUnits[0])
	}

	// get_unit_conclusions should echo topicDesign and structureRequirement
	unitRes := handler.call(t.Context(), "get_unit_conclusions", nil)
	unitBody := unitRes.StructuredContent.(body)
	if unitBody["topicDesign"] != customDesign || unitBody["defaultDesign"] != false || unitBody["structureRequirement"] == "" {
		t.Fatalf("expected topicDesign echoed in get_unit_conclusions, got %+v", unitBody)
	}

	// Plain Markdown headings in the design are guidance, so the agent may
	// choose its own sections, including risk or advice sections.
	for _, heading := range []string{"关键推论与风险提示", "口径与数据局限", "管理洞察与行动建议"} {
		h := newAnalysisTopicMCPHandler(nil, "经营总览", customDesign, units, nil)
		_ = h.call(t.Context(), "get_unit_conclusions", nil)
		args, _ := json.Marshal(body{
			"title": "经营总览",
			"sections": []body{
				{"heading": "经营概况", "layout": "bullets", "items": []string{"销售额 350 万元"}},
				{"heading": heading, "layout": "bullets", "items": []string{"附加说明"}},
			},
			"references": []string{"u1.e1"},
		})
		if res := h.call(t.Context(), "submit_topic_conclusion", args); res.IsError {
			t.Fatalf("expected heading %q to be accepted, got %+v", heading, res)
		}
	}

	// Accepts sections aligned with customDesign
	okArgs, _ := json.Marshal(body{
		"title": "经营总览",
		"sections": []body{
			{"heading": "经营概况", "layout": "bullets", "items": []string{"销售额 350 万元"}},
			{"heading": "区域对比", "layout": "bullets", "items": []string{"华东领先"}},
		},
		"references": []string{"u1.e1"},
	})
	if res := handler.call(t.Context(), "submit_topic_conclusion", okArgs); res.IsError || handler.acceptedReport() == nil {
		t.Fatalf("expected aligned sections to be accepted, got %+v", res)
	}

	// Allows risk/limitation sections when explicitly requested in topicDesign
	explicitHandler := newAnalysisTopicMCPHandler(nil, "经营总览", "## 经营概况\n## 风险提示\n## 口径与数据局限", units, nil)
	_ = explicitHandler.call(t.Context(), "get_unit_conclusions", nil)
	explicitArgs, _ := json.Marshal(body{
		"title": "经营总览",
		"sections": []body{
			{"heading": "经营概况", "layout": "bullets", "items": []string{"销售额 350 万元"}},
			{"heading": "关键推论与风险提示", "layout": "bullets", "items": []string{"关注库存波动"}},
			{"heading": "口径与数据局限", "layout": "bullets", "items": []string{"口径一致"}},
		},
		"references": []string{"u1.e1"},
	})
	if res := explicitHandler.call(t.Context(), "submit_topic_conclusion", explicitArgs); res.IsError || explicitHandler.acceptedReport() == nil {
		t.Fatalf("expected explicitly requested risk/limitation sections to be accepted, got %+v", res)
	}

	// Allows default sections when topicDesign is blank (defaultDesign=true)
	defaultHandler := newAnalysisTopicMCPHandler(nil, "经营总览", "", units, nil)
	_ = defaultHandler.call(t.Context(), "get_unit_conclusions", nil)
	if res := defaultHandler.call(t.Context(), "submit_topic_conclusion", explicitArgs); res.IsError || defaultHandler.acceptedReport() == nil {
		t.Fatalf("expected default design to allow risk/limitation sections, got %+v", res)
	}
}

func TestInlineHTMLStylesPropagateFromUnitToTopicAndSSE(t *testing.T) {
	styleCards := []engine.RuleCard{{
		Title:       "异常警示标注",
		Instruction: "达成率低于90%使用红色加粗与警示标签标出",
	}}
	salesJob := &unitAnalysisJob{
		title:        "销售达成",
		optimization: &engine.RuleOptimization{StyleCards: styleCards},
	}
	salesJob.add("sales", "销售达成", "orders", "销售表", effectSample{Result: engine.Result{
		Columns: []engine.Column{{Field: "region", Label: "大区", Type: "string"}, {Field: "rate", Label: "达成率", Type: "decimal"}},
		Rows:    []engine.Row{{Data: map[string]any{"region": "华北", "rate": json.Number("77.77")}}},
	}})

	// 1. Unit conclusion preserves allowlisted inline HTML and strips XSS.
	unitHandler := newRuleConfigMCPHandler(salesJob)
	unitSubmitArgs, _ := json.Marshal(body{
		"title": `销售达成：<span class="badge critical">低达成预警</span>`,
		"sections": []body{{
			"heading": "核心发现",
			"layout":  "bullets",
			"items":   []string{`**华北**：达成率 <span style="color:#d93025;font-weight:bold">77.77%</span><script>alert(1)</script>`},
		}},
		"references": []body{{"dataset": "d1", "row": 1}},
	})
	unitRes := unitHandler.call(t.Context(), "submit_unit_conclusion", unitSubmitArgs)
	if unitRes.IsError || unitHandler.acceptedReport() == nil {
		t.Fatalf("unit submission failed: %+v", unitRes)
	}
	unitReport := unitHandler.acceptedReport()
	wantItem := `<strong>华北</strong>：达成率 <span style="color:#d93025;font-weight:bold">77.77%</span>`
	if unitReport.Sections[0].Items[0] != wantItem {
		t.Fatalf("unit inline HTML = %q, want %q", unitReport.Sections[0].Items[0], wantItem)
	}

	// 2. Topic MCP exposes unit styleRules and unit inline HTML, blocks styled boilerplate heading, and preserves inline HTML through SSE.
	units := []topicUnitConclusion{{
		SectionCode: "sales",
		Unit:        "销售达成",
		Status:      unitStatusComplete,
		Report:      unitReport,
		analysis:    salesJob,
	}}
	topicHandler := newAnalysisTopicMCPHandler(nil, "经营总览", "## 执行摘要\n展示整体达成与异常标红", units, nil)
	ctxBody := topicHandler.call(t.Context(), "get_topic_context", nil).StructuredContent.(body)
	ctxUnits := ctxBody["units"].([]body)
	if ctxUnits[0]["styleRules"] == nil {
		t.Fatalf("expected unit styleRules in get_topic_context, got %+v", ctxUnits[0])
	}
	conclBody := topicHandler.call(t.Context(), "get_unit_conclusions", nil).StructuredContent.(body)
	conclUnits := conclBody["units"].([]body)
	if conclUnits[0]["styleRules"] == nil {
		t.Fatalf("expected unit styleRules in get_unit_conclusions, got %+v", conclUnits[0])
	}

	// Valid styled topic conclusion passes and flows into SSE payload intact.
	okTopicArgs, _ := json.Marshal(body{
		"title": `经营总览：<span class="badge critical">需关注</span>`,
		"sections": []body{{
			"heading": "执行摘要",
			"layout":  "table",
			"columns": []string{"大区", "达成率", "状态"},
			"rows":    [][]string{{"<strong>华北</strong>", `<span style="color:#d93025;font-weight:bold">77.77%</span>`, `<span class="badge critical">低达成</span>`}},
		}},
		"references": []string{"u1.e1"},
	})
	if res := topicHandler.call(t.Context(), "submit_topic_conclusion", okTopicArgs); res.IsError || topicHandler.acceptedReport() == nil {
		t.Fatalf("valid styled topic submission failed: %+v", res)
	}
	ssePayload := conclusionPayloadFromReport(topicHandler.acceptedReport())
	if !strings.Contains(ssePayload.Title, `<span class="badge critical">需关注</span>`) ||
		!strings.Contains(ssePayload.Sections[0].Rows[0][1], `color:#d93025;font-weight:bold`) {
		t.Fatalf("SSE payload lost inline HTML styles: %+v", ssePayload)
	}
}

type slowTestMCPHandler struct {
	delay time.Duration
}

func (h slowTestMCPHandler) tools() []mcpToolDefinition {
	return []mcpToolDefinition{{Name: "slow_tool", Description: "slow tool", InputSchema: body{"type": "object"}}}
}

func (h slowTestMCPHandler) call(ctx context.Context, name string, _ json.RawMessage) mcpToolResult {
	select {
	case <-time.After(h.delay):
		return mcpToolOK(body{"tool": name, "status": "completed"})
	case <-ctx.Done():
		return mcpToolError(body{"error": ctx.Err().Error()})
	}
}

func TestServeMCPToolsCallStreamsSSEKeepalive(t *testing.T) {
	s := &Server{mcpKeepaliveInterval: 10 * time.Millisecond}
	mcpHTTP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.ServeHTTP(w, r)
	}))
	defer mcpHTTP.Close()
	if err := s.ConfigureInternalURL(mcpHTTP.URL); err != nil {
		t.Fatal(err)
	}

	token, cleanup := s.mcp.register(mcpAnalysisDomain, mcpSessionMeta{TenantID: "t1", Actor: "u1", Mode: "service"}, slowTestMCPHandler{delay: 45 * time.Millisecond}, mcpDefaultTokenTTL)
	defer cleanup()

	rawReq, _ := json.Marshal(body{
		"jsonrpc": "2.0",
		"id":      7,
		"method":  "tools/call",
		"params":  body{"name": "slow_tool", "arguments": body{}},
	})
	req, err := http.NewRequest(http.MethodPost, s.mcpEndpointURL(mcpAnalysisDomain), bytes.NewReader(rawReq))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("Content-Type = %q, want text/event-stream", ct)
	}
	rawBody, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	bodyStr := string(rawBody)
	if count := strings.Count(bodyStr, ": keepalive\n\n"); count < 2 {
		t.Fatalf("expected at least 2 SSE keepalive frames, got %d in %q", count, bodyStr)
	}
	var dataLine string
	for _, block := range strings.Split(bodyStr, "\n\n") {
		for _, line := range strings.Split(block, "\n") {
			if after, ok := strings.CutPrefix(line, "data:"); ok {
				dataLine = strings.TrimSpace(after)
			}
		}
	}
	if dataLine == "" {
		t.Fatalf("missing SSE data line in %q", bodyStr)
	}
	var envelope struct {
		JSONRPC string `json:"jsonrpc"`
		ID      int    `json:"id"`
		Result  struct {
			IsError           bool           `json:"isError"`
			StructuredContent map[string]any `json:"structuredContent"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(dataLine), &envelope); err != nil {
		t.Fatalf("invalid JSON-RPC SSE payload %q: %v", dataLine, err)
	}
	if envelope.JSONRPC != "2.0" || envelope.ID != 7 || envelope.Result.IsError || envelope.Result.StructuredContent["status"] != "completed" {
		t.Fatalf("unexpected decoded SSE envelope: %+v", envelope)
	}
}
