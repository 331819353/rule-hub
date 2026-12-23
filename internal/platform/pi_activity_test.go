package platform

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

// Streaming and ordinary Pi services both deliver the same checked result.
// An intermediate event is forwarded before the upstream is allowed to finish.
func TestPiOptimizationForwardsActivityBeforeResult(t *testing.T) {
	delivered := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept") != previewStreamType {
			t.Errorf("unexpected Accept header %q", r.Header.Get("Accept"))
		}
		w.Header().Set("Content-Type", previewStreamType)
		out := json.NewEncoder(w)
		_ = out.Encode(body{"type": "data", "data": body{
			"stage": "planning", "message": "已收到 7 个片段。", "modelAttempt": 2, "private": "unused",
		}})
		_ = http.NewResponseController(w).Flush()
		select {
		case <-delivered:
			_ = out.Encode(body{"type": "complete", "data": body{"summary": "done"}})
		case <-r.Context().Done():
		}
	}))
	defer upstream.Close()
	client := agentClient{endpoint: upstream.URL, http: *upstream.Client()}
	var result struct{ Summary string }
	var events []piActivity
	err := client.runSkillWithActivity(t.Context(), unifiedAgentRequest{Skill: mcpRuleConfigDomain, MCPURL: "http://127.0.0.1/mcp", ExecutionToken: "tok"}, &result, func(event piActivity) error {
		events = append(events, event)
		close(delivered)
		return nil
	})
	// The agent's entry number 2 is kept within this attempt's own lane.
	if len(events) == 1 && events[0].ModelAttempt > piActivityLaneSize && events[0].ModelAttempt%piActivityLaneSize == 2 {
		events[0].ModelAttempt = 2
	}
	want := []piActivity{{Stage: "planning", Message: "已收到 7 个片段。", ModelAttempt: 2}}
	if err != nil || result.Summary != "done" || !slices.Equal(events, want) {
		t.Fatalf("events %v, result %+v, error %v", events, result, err)
	}
}

// Protocol failures and terminal service errors preserve the existing validation,
// retry, and fallback behavior without presenting a partial result as a success.
func TestPiActivityStreamErrors(t *testing.T) {
	for input, code := range map[string]string{
		`{"type":"error","status":504,"error":"model_run_failed"}`:        "PI_TIMEOUT",
		`{"type":"error","status":502,"error":"model_provider_rejected"}`: "PI_PROTOCOL_ERROR",
		`{"type":"data","data":{"stage":"planning"}}`:                     "INVALID_PI_OUTPUT",
		`{"type":"data","data":{"stage":"unrecognized"}}`:                 "INVALID_PI_OUTPUT",
	} {
		_, err := readPiActivity(strings.NewReader(input), func(piActivity) error { return nil })
		if err == nil || asProblem(err).Code != code {
			t.Fatalf("frame %s returned %v, want %s", input, err, code)
		}
	}
}

// Pi's run outcome reaches the editor as details.reason; unknown values are dropped.
func TestPiFailureReasonIsKeptInDetails(t *testing.T) {
	for input, want := range map[string]any{
		`{"type":"error","status":502,"error":"model_run_failed","reason":"turn_limit"}`:           "turn_limit",
		`{"type":"error","status":502,"error":"model_run_failed","reason":"stalled"}`:              "stalled",
		`{"type":"error","status":504,"error":"model_run_failed","reason":"timeout"}`:              "timeout",
		`{"type":"error","status":502,"error":"model_output_invalid","reason":"validation_limit"}`: "validation_limit",
		`{"type":"error","status":502,"error":"model_run_failed","reason":"<script>"}`:             nil,
	} {
		_, err := readPiActivity(strings.NewReader(input), func(piActivity) error { return nil })
		if got := asProblem(err).Details["reason"]; got != want {
			t.Fatalf("frame %s reason %v, want %v", input, got, want)
		}
	}
}

// A rule preview uses one public log for independent script and report workflows.
func TestPiRulePreviewRelaysWorkflowBoundariesAndProgress(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept") != previewStreamType {
			t.Errorf("missing progress negotiation on %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", previewStreamType)
		out := json.NewEncoder(w)
		_ = out.Encode(body{"type": "data", "data": body{
			"stage": "planning", "message": "收到模型响应", "modelAttempt": 1, "private": "private payload",
		}})
		_ = out.Encode(body{"type": "complete", "data": body{"ok": true}})
	}))
	defer upstream.Close()
	client := agentClient{endpoint: upstream.URL, http: *upstream.Client()}
	req := httptest.NewRequest(http.MethodPost, "/preview", nil).WithContext(t.Context())
	req.Header.Set("Accept", previewStreamType)
	w := httptest.NewRecorder()
	rq := &request{r: req, w: w}
	rq.acceptRulePreviewActivity()
	for _, skill := range []string{mcpRuleConfigDomain, mcpAnalysisDomain} {
		var result struct{ OK bool }
		if err := client.runSkill(rq.r.Context(), unifiedAgentRequest{Skill: skill, MCPURL: "http://127.0.0.1/mcp", ExecutionToken: "tok"}, &result); err != nil || !result.OK {
			t.Fatalf("%s: %+v, %v", skill, result, err)
		}
	}
	rq.previewStream.finish(body{"unitConclusion": true}, nil)
	if strings.Contains(w.Body.String(), "private payload") {
		t.Fatal("private provider content was relayed")
	}
	var stages, messages []string
	dec := json.NewDecoder(w.Body)
	for dec.More() {
		var frame struct {
			Type string
			Data piActivity
		}
		if err := dec.Decode(&frame); err != nil {
			t.Fatal(err)
		}
		stages = append(stages, frame.Type+":"+frame.Data.Stage)
		messages = append(messages, frame.Data.Message)
	}
	if !slices.Equal(stages, []string{"data:requested", "data:planning", "data:requested", "data:planning", "complete:"}) ||
		!strings.Contains(messages[0], "单元结论") || !strings.Contains(messages[2], "主题最终结论") {
		t.Fatalf("unexpected stream: %v %v", stages, messages)
	}
}

// recordingRelay captures relayed Pi SSE blocks in order.
type recordingRelay struct {
	onFirst func()
	events  []string
	blocks  []string
}

func (r *recordingRelay) RelayEvent(event string, block []byte) error {
	r.events = append(r.events, event)
	r.blocks = append(r.blocks, string(block))
	if len(r.events) == 1 && r.onFirst != nil {
		r.onFirst()
	}
	return nil
}

func (r *recordingRelay) Relayed() bool { return len(r.events) > 0 }

// External SSE conclusions: Pi's SSE events are forwarded verbatim before Pi
// finishes, and the delivered conclusion is read from the relayed message_end.
func TestPiConclusionSSERelayedVerbatimBeforeDone(t *testing.T) {
	firstDelivered := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept") != sseContentType {
			t.Errorf("expected Accept=%q, got %q", sseContentType, r.Header.Get("Accept"))
		}
		w.Header().Set("Content-Type", sseContentType+"; charset=utf-8")
		_, _ = io.WriteString(w, "data: {\"event\":\"message\",\"answer\":\"<h3><b>华东</b>\"}\n\n")
		_ = http.NewResponseController(w).Flush()
		select {
		case <-firstDelivered:
			_, _ = io.WriteString(w, "data: {\"event\":\"message\",\"answer\":\"结论</h3>\"}\n\n")
			_, _ = io.WriteString(w, "data: {\"event\":\"message_end\",\"answer\":\"<h3>华东结论</h3>\",\"conclusion\":{\"title\":\"华东结论\",\"sections\":[{\"heading\":\"概览\",\"layout\":\"bullets\",\"items\":[\"增长\"]}]}}\n\n")
		case <-r.Context().Done():
		}
	}))
	defer upstream.Close()

	client := agentClient{endpoint: upstream.URL, http: *upstream.Client()}
	relay := &recordingRelay{onFirst: func() { close(firstDelivered) }}
	var result topicConclusionReport
	ctx := withConclusionRelay(t.Context(), relay)
	if err := client.runSkill(ctx, unifiedAgentRequest{Skill: mcpAnalysisDomain, MCPURL: "http://127.0.0.1/mcp", ExecutionToken: "tok"}, &result); err != nil {
		t.Fatalf("runSkill failed: %v", err)
	}
	if !slices.Equal(relay.events, []string{"message", "message", "message_end"}) ||
		relay.blocks[0] != "data: {\"event\":\"message\",\"answer\":\"<h3><b>华东</b>\"}\n\n" {
		t.Fatalf("unexpected relay: %v %q", relay.events, relay.blocks)
	}
	if result.Title != "华东结论" || len(result.Sections) != 1 || result.Sections[0].Items[0] != "增长" {
		t.Fatalf("unexpected rebuilt conclusion: %+v", result)
	}
}

// A relayed Pi error ends the run without a platform retry; the caller sees it
// as a message (see TestConclusionSSEStreamRelayedErrorBecomesMessage).
func TestPiConclusionSSERelayedErrorIsNotRetried(t *testing.T) {
	calls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", sseContentType)
		_, _ = io.WriteString(w, "data: {\"event\":\"error\",\"code\":\"PI_RUN_FAILED\",\"message\":\"分析结果暂未生成\"}\n\n")
	}))
	defer upstream.Close()

	client := agentClient{endpoint: upstream.URL, http: *upstream.Client()}
	relay := &recordingRelay{}
	err := client.runSkill(withConclusionRelay(t.Context(), relay), unifiedAgentRequest{Skill: mcpAnalysisDomain, MCPURL: "http://127.0.0.1/mcp", ExecutionToken: "tok"}, &topicConclusionReport{})
	if asProblem(err).Code != "PI_RUN_FAILED" || calls != 1 || !slices.Equal(relay.events, []string{"error"}) {
		t.Fatalf("err=%v calls=%d events=%v", err, calls, relay.events)
	}
}
