package platform

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"rulehub/internal/dbconnection"
	"rulehub/internal/engine"
)

type parsedSSEEvent struct {
	Event string
	Data  map[string]any
}

func parseSSEStream(t *testing.T, raw string) ([]parsedSSEEvent, int) {
	t.Helper()
	var events []parsedSSEEvent
	heartbeats := 0
	for _, chunk := range strings.Split(raw, "\n\n") {
		chunk = strings.TrimSpace(chunk)
		if chunk == "" {
			continue
		}
		if strings.HasPrefix(chunk, ":") {
			if strings.Contains(chunk, "keep-alive") {
				heartbeats++
			}
			continue
		}
		var ev parsedSSEEvent
		for _, line := range strings.Split(chunk, "\n") {
			if strings.HasPrefix(line, "event:") {
				ev.Event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			} else if strings.HasPrefix(line, "data:") {
				payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
				if err := json.Unmarshal([]byte(payload), &ev.Data); err != nil {
					t.Fatalf("invalid SSE data JSON %q: %v", payload, err)
				}
			}
		}
		if ev.Event != "" {
			events = append(events, ev)
		}
	}
	return events, heartbeats
}

func TestConclusionSSEStreamEventsHeartbeatAndNoLeakage(t *testing.T) {
	prevInterval := sseHeartbeatInterval
	sseHeartbeatInterval = 15 * time.Millisecond
	t.Cleanup(func() { sseHeartbeatInterval = prevInterval })

	rec := httptest.NewRecorder()
	sse := newConclusionSSEStream(rec)
	sse.start(5 * time.Second)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sse.startHeartbeat(ctx)
	time.Sleep(55 * time.Millisecond)

	report := &topicConclusionReport{
		Method: "unit-conclusions",
		Title:  "华东区域经营结论",
		Sections: []topicConclusionBlock{
			{
				Heading: "核心结论",
				Layout:  "paragraphs",
				Items:   []string{"整体达成率达 104.2%，超出目标。"},
			},
			{
				Heading: "分渠道表现",
				Layout:  "table",
				Columns: []string{"渠道", "实际收入", "达成率"},
				Rows:    [][]string{{"直营", "1200", "105%"}, {"分销", "800", "103%"}},
			},
		},
		StyledText: map[string][]conclusionPart{
			"/title": {{Text: "华东区域经营结论", Tone: "emphasis"}},
		},
		Evidence: []topicConclusionEvidence{
			{ID: "e1", DatasetID: "sales", SectionCode: "s1", Row: 3, Data: map[string]any{"secretRow": 123}},
		},
	}

	if err := sse.finishConclusion(conclusionPayloadFromReport(report)); err != nil {
		t.Fatalf("finishConclusion failed: %v", err)
	}

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "text/event-stream; charset=utf-8" {
		t.Fatalf("unexpected Content-Type: %q", ct)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-cache" {
		t.Fatalf("unexpected Cache-Control: %q", cc)
	}
	if xab := rec.Header().Get("X-Accel-Buffering"); xab != "no" {
		t.Fatalf("unexpected X-Accel-Buffering: %q", xab)
	}

	raw := rec.Body.String()
	for _, forbidden := range []string{
		"evidence", "datasets", "skills", "sourceRowCount", "serviceVersion",
		"topicCode", "topicVersion", "queriedAt", "styledText", "unitConclusion",
		"secretRow", "requestId", "executionId", "releaseEvidence",
	} {
		if strings.Contains(raw, forbidden) {
			t.Fatalf("SSE output leaked forbidden key %q in body:\n%s", forbidden, raw)
		}
	}

	events, heartbeats := parseSSEStream(t, raw)
	if heartbeats < 1 {
		t.Fatalf("expected at least 1 keep-alive heartbeat, got %d (raw=%q)", heartbeats, raw)
	}
	if len(events) != 4 {
		t.Fatalf("expected 4 events (title, 2 sections, done), got %d: %+v", len(events), events)
	}
	if events[0].Event != "conclusion" || events[0].Data["type"] != "title" || events[0].Data["title"] != "华东区域经营结论" {
		t.Fatalf("unexpected title event: %+v", events[0])
	}
	if events[1].Event != "conclusion" || events[1].Data["type"] != "section" || events[1].Data["index"] != float64(0) ||
		events[1].Data["heading"] != "核心结论" || events[1].Data["layout"] != "paragraphs" {
		t.Fatalf("unexpected first section event: %+v", events[1])
	}
	if events[2].Event != "conclusion" || events[2].Data["type"] != "section" || events[2].Data["index"] != float64(1) ||
		events[2].Data["heading"] != "分渠道表现" || events[2].Data["layout"] != "table" {
		t.Fatalf("unexpected second section event: %+v", events[2])
	}
	if _, hasItems := events[2].Data["items"]; hasItems {
		t.Fatalf("table section event must not include items key: %+v", events[2].Data)
	}
	if events[3].Event != "done" || events[3].Data["done"] != true {
		t.Fatalf("unexpected done event: %+v", events[3])
	}
}

func TestConclusionSSEStreamRuntimeError(t *testing.T) {
	rec := httptest.NewRecorder()
	sse := newConclusionSSEStream(rec)
	sse.start(5 * time.Second)
	sse.finishError(issue(503, "PI_UNAVAILABLE", "模型服务暂时不可用", ""))

	events, _ := parseSSEStream(t, rec.Body.String())
	if len(events) != 1 {
		t.Fatalf("expected exactly 1 error event, got %d: %+v", len(events), events)
	}
	if events[0].Event != "error" || events[0].Data["code"] != "PI_UNAVAILABLE" || events[0].Data["message"] != "模型服务暂时不可用" {
		t.Fatalf("unexpected error event: %+v", events[0])
	}
}

func TestExtractConclusionPayloadCurrentAndLegacy(t *testing.T) {
	currentRaw := json.RawMessage(`{"title":"新格式结论","sections":[{"heading":"总览","layout":"bullets","items":["A","B"]}]}`)
	got, ok := extractConclusionPayload(currentRaw)
	if !ok || got.Title != "新格式结论" || len(got.Sections) != 1 || got.Sections[0].Layout != "bullets" {
		t.Fatalf("failed to parse current format: ok=%v got=%+v", ok, got)
	}
	encoded, err := json.Marshal(got.asBody())
	if err != nil {
		t.Fatal(err)
	}
	var keys map[string]any
	if err := json.Unmarshal(encoded, &keys); err != nil {
		t.Fatal(err)
	}
	if len(keys) != 2 || keys["title"] != "新格式结论" {
		t.Fatalf("asBody must contain strictly title and sections, got %s", encoded)
	}

	legacyTopicRaw := json.RawMessage(`{
		"serviceVersion": 2,
		"sourceRowCount": 99,
		"skills": ["rule-configuration","analysis-topic"],
		"topicConclusion": {
			"method": "unit-conclusions",
			"title": "旧版归档结论",
			"sections": [{"heading":"摘要","layout":"paragraphs","items":["旧数据兼容"]}],
			"evidence": [{"id":"e1","row":1}]
		}
	}`)
	got, ok = extractConclusionPayload(legacyTopicRaw)
	if !ok || got.Title != "旧版归档结论" || len(got.Sections) != 1 {
		t.Fatalf("failed to parse legacy topicConclusion format: ok=%v got=%+v", ok, got)
	}

	legacyUnitRaw := json.RawMessage(`{
		"sections": [
			{"sectionCode":"s1","unitConclusion":{"title":"单元回退结论","sections":[{"heading":"明细","layout":"paragraphs","items":["单节"]}]}}
		]
	}`)
	got, ok = extractConclusionPayload(legacyUnitRaw)
	if !ok || got.Title != "单元回退结论" || len(got.Sections) != 1 {
		t.Fatalf("failed to parse legacy unitConclusion fallback: ok=%v got=%+v", ok, got)
	}

	if _, ok := extractConclusionPayload(json.RawMessage(`{"parameters":[]}`)); ok {
		t.Fatal("non-conclusion payload should not match extractConclusionPayload")
	}
}

func TestAcceptsSSE(t *testing.T) {
	cases := []struct {
		accept string
		want   bool
	}{
		{"text/event-stream", true},
		{"TEXT/EVENT-STREAM; charset=utf-8", true},
		{"application/json, text/event-stream", true},
		{"application/json", false},
		{"", false},
	}
	for _, tc := range cases {
		r := httptest.NewRequest(http.MethodGet, "http://localhost/test", nil)
		if tc.accept != "" {
			r.Header.Set("Accept", tc.accept)
		}
		if got := acceptsSSE(r); got != tc.want {
			t.Fatalf("acceptsSSE(%q) = %v, want %v", tc.accept, got, tc.want)
		}
	}
}

func TestOpenAPIAndTopicAPIDocumentDescribeSSEConclusionOnly(t *testing.T) {
	table := engine.Table{ID: "sales", SourceID: "src", Fields: []engine.Field{
		{ID: "period", Alias: "date", ColumnName: "STAT_DATE", Type: "date"},
		{ID: "actual", Alias: "actual", ColumnName: "NET_REVENUE", Type: "decimal"},
	}}
	unit := &version{Version: 1, Config: json.RawMessage(`{
		"name":"Sales","datasets":[{"datasetId":"day","sourceId":"src","tableId":"sales"}],
		"agentLogicRules":[{"ruleId":"r-one","enabled":true,"instruction":"按日汇总收入"}]
	}`)}
	topicRaw, err := json.Marshal(topicConfig{
		Name:     "营收结论",
		Outputs:  &topicOutputs{Conclusions: true},
		Sections: []section{{Code: "one", Title: "Sales", Scene: "sales", Version: 1}},
	})
	if err != nil {
		t.Fatal(err)
	}
	topicRelease := &version{Version: 1, Config: topicRaw}
	svcRaw := json.RawMessage(`{"name":"营收结论","topicCode":"rev","topicVersion":1,"sections":[{"sectionCode":"one","datasets":[{"datasetId":"day","publicFieldIds":["period","actual"]}]}]}`)
	svcRelease := &version{Version: 1, Config: svcRaw}
	v1 := 1
	tenant := &tenantState{
		ID:      "t1",
		Status:  "formal",
		Members: map[string]string{"admin": "tenant_admin"},
		Sources: map[string]sourceRegistration{"src": {Connection: &dbconnection.Config{ConnectorType: "oracle"}}},
		ResultRegistrations: map[string]resultRegistration{
			"sales": {Table: table},
		},
		Resources: map[string]map[string]*object{
			"scenes":              {"sales": {Code: "sales", CurrentVersion: &v1, Versions: map[int]*version{1: unit}}},
			"topics":              {"rev": {Code: "rev", CurrentVersion: &v1, Versions: map[int]*version{1: topicRelease}}},
			"conclusion-services": {"rev": {Code: "rev", ManagedTopic: "rev", CurrentVersion: &v1, Versions: map[int]*version{1: svcRelease}}},
		},
		Callers: map[string]*caller{
			"caller-1": {
				ID:       "caller-1",
				Status:   "active",
				Services: map[string][]int{"conclusionService/rev": {1}},
				Data:     map[string]grant{"sales": {Readable: []string{"period", "actual"}, Usable: []string{"period", "actual"}}},
			},
		},
	}

	var server Server
	doc, err := server.buildTopicAPIDocument(tenant, tenant.Resources["topics"]["rev"])
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.Operations) != 1 {
		t.Fatalf("expected 1 operation, got %d", len(doc.Operations))
	}
	docJSON, _ := json.Marshal(doc.Operations[0])
	docText := string(docJSON)
	if !strings.Contains(docText, "text/event-stream") || !strings.Contains(docText, "event: conclusion") || !strings.Contains(docText, "event: done") {
		t.Fatalf("API document must describe SSE conclusion events: %s", docText)
	}
	for _, legacy := range []string{"sourceRowCount", "unitConclusion", "failedDatasets", "partialDatasets", "topicConclusionStatus"} {
		if strings.Contains(docText, legacy) {
			t.Fatalf("API document still contains legacy field %q: %s", legacy, docText)
		}
	}

	rq := &request{tenant: tenant, r: httptest.NewRequest(http.MethodGet, "http://localhost/api/v1/topics/rev/openapi.json", nil)}
	key := apiKey{
		ID:     "key-1",
		Topics: map[string]string{"rev": "t1"},
		Bindings: map[string]keyBinding{
			"rev": {
				CallerID: "caller-1",
				Services: map[serviceOutput]keyService{
					outputConclusions: {Code: "rev", FromVersion: 1},
				},
			},
		},
	}
	spec, err := server.keyOpenAPI(rq, key, "rev")
	if err != nil {
		t.Fatalf("keyOpenAPI failed: %v", err)
	}
	paths := spec["paths"].(body)
	conclusionsOp := paths["/api/v1/topics/rev/conclusions"].(body)["post"].(body)
	resp200 := conclusionsOp["responses"].(body)["200"].(body)
	content200 := resp200["content"].(body)
	if _, ok := content200["text/event-stream"]; !ok {
		t.Fatalf("POST /conclusions 200 response must specify text/event-stream, got %+v", content200)
	}
	if _, hasJSON := content200["application/json"]; hasJSON {
		t.Fatalf("POST /conclusions 200 response must not advertise legacy application/json wrapper: %+v", content200)
	}

	execOp := paths["/api/v1/topics/rev/executions/{executionId}"].(body)["get"].(body)
	execContent := execOp["responses"].(body)["200"].(body)["content"].(body)
	if _, ok := execContent["text/event-stream"]; !ok {
		t.Fatalf("GET /executions/{executionId} 200 response must support text/event-stream")
	}
	execJSONSchema := execContent["application/json"].(body)["schema"].(body)
	execProps := execJSONSchema["properties"].(body)
	if len(execProps) != 2 || execProps["title"] == nil || execProps["sections"] == nil {
		t.Fatalf("GET /executions/{executionId} JSON schema must expose only title and sections, got %+v", execProps)
	}
}

func TestConclusionSSEStreamDeltasHTMLSanitizationAndReset(t *testing.T) {
	rec := httptest.NewRecorder()
	sse := newConclusionSSEStream(rec)
	sse.start(5 * time.Second)

	intPtr := func(v int) *int { return &v }

	// Reset before any deltas should be a no-op
	if err := sse.SendReset("retry"); err != nil {
		t.Fatal(err)
	}

	// Sanitized progress status events during pre-generation wait
	if err := sse.SendStatus(conclusionStatus{Stage: "loading_data", Message: "正在准备分析数据…"}); err != nil {
		t.Fatal(err)
	}
	if err := sse.SendStatus(conclusionStatus{Stage: "analyzing_units", Message: "已完成 1/2 个业务模块分析", Completed: 1, Total: 2}); err != nil {
		t.Fatal(err)
	}

	// Stream tentative draft then reset
	if err := sse.SendDelta(conclusionStreamDelta{Type: "title", Delta: "草稿"}); err != nil {
		t.Fatal(err)
	}
	if err := sse.SendReset("retry"); err != nil {
		t.Fatal(err)
	}

	// Stream final conclusion with split HTML tags, unsafe attributes, script injection, and literal '<'
	chunks := []conclusionStreamDelta{
		{Type: "title", Delta: "华东"},
		{Type: "title", Delta: "经营结论"},
		{Type: "section_heading", Index: intPtr(0), Delta: "核心"},
		{Type: "section_heading", Index: intPtr(0), Delta: "判断"},
		{Type: "section_layout", Index: intPtr(0), Layout: "paragraphs"},
		{Type: "section_item", Index: intPtr(0), ItemIndex: intPtr(0), Delta: "达成率 <span class=\"badge critical evil\" sty"},
		{Type: "section_item", Index: intPtr(0), ItemIndex: intPtr(0), Delta: "le=\"color:#d93025;position:fixed\">77.77%</sp"},
		{Type: "section_item", Index: intPtr(0), ItemIndex: intPtr(0), Delta: "an><script>alert(1)</script>，门店 < 90% 共 3 家"},
		{Type: "section_layout", Index: intPtr(1), Layout: "table"},
		{Type: "section_column", Index: intPtr(1), ColumnIndex: intPtr(0), Delta: "渠道"},
		{Type: "section_cell", Index: intPtr(1), RowIndex: intPtr(0), ColumnIndex: intPtr(0), Delta: "直营"},
	}
	for _, ch := range chunks {
		if err := sse.SendDelta(ch); err != nil {
			t.Fatal(err)
		}
	}

	report := &topicConclusionReport{
		Title: "华东经营结论",
		Sections: []topicConclusionBlock{
			{Heading: "核心判断", Layout: "paragraphs", Items: []string{`达成率 <span class="badge critical" style="color:#d93025">77.77%</span>，门店 < 90% 共 3 家`}},
			{Heading: "明细", Layout: "table", Columns: []string{"渠道"}, Rows: [][]string{{"直营"}}},
		},
	}
	if err := sse.finishConclusion(conclusionPayloadFromReport(report)); err != nil {
		t.Fatal(err)
	}

	raw := rec.Body.String()
	if strings.Contains(raw, "<script>") || strings.Contains(raw, "alert(1)") || strings.Contains(raw, "position:fixed") || strings.Contains(raw, "evil") {
		t.Fatalf("unsafe HTML leaked in SSE delta stream:\n%s", raw)
	}

	events, _ := parseSSEStream(t, raw)
	var statusStages []string
	resetIdx := -1
	for i, ev := range events {
		if ev.Event == "status" {
			statusStages = append(statusStages, ev.Data["stage"].(string))
		}
		if ev.Event == "reset" && resetIdx == -1 {
			resetIdx = i
		}
	}
	if resetIdx <= 0 {
		t.Fatalf("expected reset event after draft delta, got events: %+v", events)
	}
	wantStages := []string{"loading_data", "analyzing_units", "writing", "retrying", "writing"}
	if len(statusStages) != len(wantStages) {
		t.Fatalf("unexpected status stages %v, want %v", statusStages, wantStages)
	}
	for i := range wantStages {
		if statusStages[i] != wantStages[i] {
			t.Fatalf("status stage[%d] = %q, want %q (all=%v)", i, statusStages[i], wantStages[i], statusStages)
		}
	}

	var titleBuf, headingBuf, itemBuf, colBuf, cellBuf strings.Builder
	var layoutVal string
	for _, ev := range events[resetIdx+1:] {
		if ev.Event != "delta" {
			continue
		}
		switch ev.Data["type"] {
		case "title":
			titleBuf.WriteString(ev.Data["delta"].(string))
		case "section_heading":
			headingBuf.WriteString(ev.Data["delta"].(string))
		case "section_layout":
			if ev.Data["index"] == float64(0) {
				layoutVal = ev.Data["layout"].(string)
			}
		case "section_item":
			itemBuf.WriteString(ev.Data["delta"].(string))
		case "section_column":
			colBuf.WriteString(ev.Data["delta"].(string))
		case "section_cell":
			cellBuf.WriteString(ev.Data["delta"].(string))
		}
	}
	if titleBuf.String() != "华东经营结论" {
		t.Fatalf("unexpected title deltas: %q", titleBuf.String())
	}
	if headingBuf.String() != "核心判断" || layoutVal != "paragraphs" {
		t.Fatalf("unexpected heading/layout deltas: %q / %q", headingBuf.String(), layoutVal)
	}
	wantItem := `达成率 <span class="badge critical" style="color:#d93025">77.77%</span>，门店 < 90% 共 3 家`
	if itemBuf.String() != wantItem {
		t.Fatalf("unexpected item deltas: got %q, want %q", itemBuf.String(), wantItem)
	}
	if colBuf.String() != "渠道" || cellBuf.String() != "直营" {
		t.Fatalf("unexpected table deltas: col=%q cell=%q", colBuf.String(), cellBuf.String())
	}
}
