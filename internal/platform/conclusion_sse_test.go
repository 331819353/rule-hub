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
		// Every public event is one data line naming itself in data.event.
		var ev parsedSSEEvent
		for _, line := range strings.Split(chunk, "\n") {
			if strings.HasPrefix(line, "event:") {
				t.Fatalf("public SSE events must not use an event: line: %q", chunk)
			} else if strings.HasPrefix(line, "data:") {
				payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
				if err := json.Unmarshal([]byte(payload), &ev.Data); err != nil {
					t.Fatalf("invalid SSE data JSON %q: %v", payload, err)
				}
				ev.Event, _ = ev.Data["event"].(string)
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
	wantAnswer := "<h3>华东区域经营结论</h3>" +
		"<section><h4>核心结论</h4><p>整体达成率达 104.2%，超出目标。</p></section>" +
		"<section><h4>分渠道表现</h4><table><thead><tr><th>渠道</th><th>实际收入</th><th>达成率</th></tr></thead>" +
		"<tbody><tr><td>直营</td><td>1200</td><td>105%</td></tr><tr><td>分销</td><td>800</td><td>103%</td></tr></tbody></table></section>"
	if len(events) != 1 || events[0].Event != "message" || events[0].Data["answer"] != wantAnswer || len(events[0].Data) != 2 {
		t.Fatalf("expected exactly one message event with the full answer, got %+v", events)
	}
}

func TestConclusionAnswerHTMLKeepsLineBreaksAndBullets(t *testing.T) {
	got := conclusionAnswerHTML(conclusionPayload{Title: "结论", Sections: []topicConclusionBlock{
		{Heading: "建议", Layout: "bullets", Items: []string{"补货\n促销", "<span class=\"warning\">复盘</span>"}},
	}})
	want := `<h3>结论</h3><section><h4>建议</h4><ul><li>补货<br>促销</li><li><span class="warning">复盘</span></li></ul></section>`
	if got != want {
		t.Fatalf("conclusionAnswerHTML = %q, want %q", got, want)
	}
}

func TestConclusionSSEStreamRuntimeError(t *testing.T) {
	rec := httptest.NewRecorder()
	sse := newConclusionSSEStream(rec)
	sse.start(5 * time.Second)
	sse.finishError(issue(503, "PI_UNAVAILABLE", "模型服务暂时不可用", ""))

	events, _ := parseSSEStream(t, rec.Body.String())
	if len(events) != 1 || events[0].Event != "message" || events[0].Data["answer"] != "<p>模型服务暂时不可用，请稍后重试。</p>" {
		t.Fatalf("runtime errors must arrive as one message event, got %+v", events)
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
	if !strings.Contains(docText, "text/event-stream") || !strings.Contains(docText, "message") || !strings.Contains(docText, "answer") || strings.Contains(docText, "message_end") {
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

	// 未编制的发行版每次调用都重新撰写，没有结论成品：分享页文档与 OpenAPI 都不应出现 refresh 与核对时间响应头。
	specJSON, _ := json.Marshal(spec)
	for _, text := range []string{docText, string(specJSON)} {
		if strings.Contains(text, "refresh") || strings.Contains(text, productTimeHeader) {
			t.Fatalf("uncompiled release must not document products: %s", text)
		}
	}

	// 编制过的发行版保存结论成品：两处文档都要写明有效期、refresh 字段与核对时间响应头。
	compiled, err := configDecode[topicConfig](topicRaw)
	if err != nil {
		t.Fatal(err)
	}
	compiled.Compiled = &engine.CompiledTopicPlan{}
	if topicRelease.Config, err = json.Marshal(compiled); err != nil {
		t.Fatal(err)
	}
	doc, err = server.buildTopicAPIDocument(tenant, tenant.Resources["topics"]["rev"])
	if err != nil || len(doc.Operations) != 1 {
		t.Fatalf("compiled release document: %+v %v", doc, err)
	}
	notes := strings.Join(doc.Operations[0].Notes, "\n")
	for _, want := range []string{"1 小时内核对过数据的成品直接返回", productTimeHeader, "默认每次调用都重新撰写", `"refresh": false`} {
		if !strings.Contains(notes, want) {
			t.Fatalf("compiled release document must mention %q: %s", want, notes)
		}
	}
	// refresh 要列在请求参数表里（bodyFields），默认值与服务端实际行为一致，为 true。
	fields := doc.Operations[0].BodyFields
	if len(fields) != 1 || fields[0]["name"] != "refresh" || fields[0]["type"] != "boolean" || fields[0]["default"] != true ||
		!strings.Contains(fields[0]["description"].(string), "返回 400") {
		t.Fatalf("compiled release document must list refresh among body fields: %+v", fields)
	}
	if derived := doc.Operations[0].forOutput(outputData, "/api/v1/topics/rev"); len(derived.BodyFields) != 0 {
		t.Fatalf("data operation must not list refresh: %+v", derived.BodyFields)
	}
	if spec, err = server.keyOpenAPI(rq, key, "rev"); err != nil {
		t.Fatalf("keyOpenAPI for compiled release failed: %v", err)
	}
	conclusionsOp = spec["paths"].(body)["/api/v1/topics/rev/conclusions"].(body)["post"].(body)
	if description, _ := conclusionsOp["description"].(string); !strings.Contains(description, "1 小时内核对过数据的成品直接返回") {
		t.Fatalf("conclusions operation must describe product validity: %q", description)
	}
	requestProps := conclusionsOp["requestBody"].(body)["content"].(body)["application/json"].(body)["schema"].(body)["properties"].(body)
	if refresh, _ := requestProps["refresh"].(body); refresh["type"] != "boolean" || refresh["default"] != true {
		t.Fatalf("conclusions request must declare boolean refresh: %+v", requestProps["refresh"])
	}
	headers, _ := conclusionsOp["responses"].(body)["200"].(body)["headers"].(body)
	if header, _ := headers[productTimeHeader].(body); header["schema"].(body)["format"] != "date-time" {
		t.Fatalf("conclusions 200 response must declare %s: %+v", productTimeHeader, headers)
	}
}

// TestConclusionSSEStreamRelayIsVerbatimAndTerminal checks that relayed Pi
// message events reach the caller byte for byte (no HTML cleaning), that
// status and message_end stay internal, and that message_end closes the stream so the platform's own final events are suppressed.
func TestConclusionSSEStreamRelayIsVerbatimAndTerminal(t *testing.T) {
	rec := httptest.NewRecorder()
	sse := newConclusionSSEStream(rec)
	sse.start(5 * time.Second)
	if sse.Relayed() {
		t.Fatal("fresh stream must not report relayed events")
	}
	// Progress is accepted but never written: only message events are public.
	if err := sse.SendStatus(conclusionStatus{Stage: "loading_data", Message: "正在准备分析数据…"}); err != nil {
		t.Fatal(err)
	}
	delta := []byte("data: {\"event\":\"message\",\"answer\":\"<h3><script>x</script>华东\"}\n\n")
	done := []byte("data: {\"event\":\"message_end\",\"answer\":\"\",\"conclusion\":{\"title\":\"华东\",\"sections\":[]}}\n\n")
	if err := sse.RelayEvent("message", delta); err != nil {
		t.Fatal(err)
	}
	if !sse.Relayed() {
		t.Fatal("stream must report relayed events")
	}
	if err := sse.RelayEvent("message_end", done); err != nil {
		t.Fatal(err)
	}
	_ = sse.finishConclusion(conclusionPayload{Title: "平台结论"})
	sse.finishError(errors.New("late"))

	out := rec.Body.String()
	if out != string(delta) {
		t.Fatalf("only the relayed message must reach the caller (verbatim), got %q", out)
	}
}

// TestConclusionSSEStreamRelayedErrorBecomesMessage checks that a Pi runtime
// error reaches the caller as a message (the only public event type).
func TestConclusionSSEStreamRelayedErrorBecomesMessage(t *testing.T) {
	rec := httptest.NewRecorder()
	sse := newConclusionSSEStream(rec)
	sse.start(5 * time.Second)
	block := []byte("data: {\"event\":\"error\",\"code\":\"PI_TIMEOUT\",\"message\":\"分析结果<暂未>生成\"}\n\n")
	if err := sse.RelayEvent("error", block); err != nil {
		t.Fatal(err)
	}
	sse.finishError(errors.New("late"))
	events, _ := parseSSEStream(t, rec.Body.String())
	if len(events) != 1 || events[0].Event != "message" || events[0].Data["answer"] != "<p>分析结果&lt;暂未&gt;生成，请稍后重试。</p>" {
		t.Fatalf("unexpected events: %+v", events)
	}
}
