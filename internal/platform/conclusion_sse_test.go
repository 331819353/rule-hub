package platform

import (
	"context"
	"encoding/json"
	"errors"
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

// TestConclusionSSEStreamRelayIsVerbatimAndTerminal checks that relayed Pi
// events reach the caller byte for byte (no HTML cleaning) and that a relayed
// done closes the stream so the platform's own final events are suppressed.
func TestConclusionSSEStreamRelayIsVerbatimAndTerminal(t *testing.T) {
	rec := httptest.NewRecorder()
	sse := newConclusionSSEStream(rec)
	sse.start(5 * time.Second)
	if sse.Relayed() {
		t.Fatal("fresh stream must not report relayed events")
	}
	if err := sse.SendStatus(conclusionStatus{Stage: "loading_data", Message: "正在准备分析数据…"}); err != nil {
		t.Fatal(err)
	}
	delta := []byte("event: delta\ndata: {\"type\":\"title\",\"delta\":\"<script>x</script>华东\"}\n\n")
	done := []byte("event: done\ndata: {\"done\":true}\n\n")
	if err := sse.RelayEvent("delta", delta); err != nil {
		t.Fatal(err)
	}
	if !sse.Relayed() {
		t.Fatal("stream must report relayed events")
	}
	if err := sse.RelayEvent("done", done); err != nil {
		t.Fatal(err)
	}
	_ = sse.finishConclusion(conclusionPayload{Title: "平台结论"})
	sse.finishError(errors.New("late"))

	out := rec.Body.String()
	if !strings.Contains(out, string(delta)) || !strings.HasSuffix(out, string(done)) {
		t.Fatalf("relayed events must be written verbatim and last, got %q", out)
	}
	if strings.Contains(out, "平台结论") || strings.Contains(out, "event: error") {
		t.Fatalf("platform events after a relayed done must be suppressed, got %q", out)
	}
}
