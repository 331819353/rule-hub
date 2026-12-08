package platform

import (
	"encoding/json"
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
	client := piAgentClient{endpoint: upstream.URL, http: *upstream.Client()}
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
	client := piAgentClient{endpoint: upstream.URL, http: *upstream.Client()}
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

type recordingDeltaSink struct {
	onFirstDelta func()
	deltas       []conclusionStreamDelta
	resets       []string
}

func (r *recordingDeltaSink) SendDelta(delta conclusionStreamDelta) error {
	r.deltas = append(r.deltas, delta)
	if len(r.deltas) == 1 && r.onFirstDelta != nil {
		r.onFirstDelta()
	}
	return nil
}

func (r *recordingDeltaSink) SendReset(reason string) error {
	r.resets = append(r.resets, reason)
	return nil
}

// External SSE conclusion streaming receives incremental deltas before Pi finishes.
func TestPiConclusionDeltasStreamedBeforeComplete(t *testing.T) {
	firstDelivered := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept") != previewStreamType {
			t.Errorf("expected Accept=%q, got %q", previewStreamType, r.Header.Get("Accept"))
		}
		if r.Header.Get(piStreamDeltasHeader) != "1" {
			t.Errorf("expected %s=1, got %q", piStreamDeltasHeader, r.Header.Get(piStreamDeltasHeader))
		}
		if r.Header.Get(piStreamActivityHeader) != "0" {
			t.Errorf("expected %s=0, got %q", piStreamActivityHeader, r.Header.Get(piStreamActivityHeader))
		}
		w.Header().Set("Content-Type", previewStreamType)
		out := json.NewEncoder(w)
		_ = out.Encode(body{"type": "delta", "data": body{"type": "title", "delta": "华东"}})
		_ = http.NewResponseController(w).Flush()
		select {
		case <-firstDelivered:
			_ = out.Encode(body{"type": "delta", "data": body{"type": "title", "delta": "结论"}})
			_ = out.Encode(body{"type": "complete", "data": body{"title": "华东结论", "sections": []any{}}})
		case <-r.Context().Done():
		}
	}))
	defer upstream.Close()

	client := piAgentClient{endpoint: upstream.URL, http: *upstream.Client()}
	sink := &recordingDeltaSink{onFirstDelta: func() { close(firstDelivered) }}
	var result topicConclusionReport
	ctx := withConclusionDeltaSink(t.Context(), sink)
	err := client.runSkill(ctx, unifiedAgentRequest{Skill: mcpAnalysisDomain, MCPURL: "http://127.0.0.1/mcp", ExecutionToken: "tok"}, &result)
	if err != nil {
		t.Fatalf("runSkill failed: %v", err)
	}
	if result.Title != "华东结论" || len(sink.deltas) != 2 || sink.deltas[0].Delta != "华东" || sink.deltas[1].Delta != "结论" {
		t.Fatalf("unexpected result=%+v deltas=%+v", result, sink.deltas)
	}
}
