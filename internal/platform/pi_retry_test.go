package platform

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

// shortPiBudget shortens every Pi attempt budget for the duration of a test.
func shortPiBudget(t *testing.T, budget time.Duration) {
	original := piSkillBudget
	piSkillBudget = func(string) time.Duration { return budget }
	t.Cleanup(func() { piSkillBudget = original })
}

// slowPiService fails its first call after delay and succeeds afterwards, so a
// retry only succeeds when it gets a fresh budget of its own.
func slowPiService(t *testing.T, delay time.Duration, calls *atomic.Int32) *piAgentClient {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		select {
		case <-time.After(delay):
		case <-r.Context().Done():
			return
		}
		if n == 1 {
			w.WriteHeader(http.StatusBadGateway)
			_ = json.NewEncoder(w).Encode(body{"error": "model_run_failed", "reason": "turn_limit"})
			return
		}
		_ = json.NewEncoder(w).Encode(body{"ok": true})
	}))
	t.Cleanup(upstream.Close)
	return &piAgentClient{endpoint: upstream.URL, http: *upstream.Client()}
}

// A retry gets the full attempt budget instead of what the first attempt left.
func TestPiRetryGetsItsOwnBudget(t *testing.T) {
	shortPiBudget(t, 400*time.Millisecond)
	var calls atomic.Int32
	client := slowPiService(t, 250*time.Millisecond, &calls)
	var result struct{ OK bool }
	req := unifiedAgentRequest{Skill: mcpRuleConfigDomain, MCPURL: "http://127.0.0.1/mcp", ExecutionToken: "tok"}
	if err := client.runSkill(t.Context(), req, &result); err != nil || !result.OK {
		t.Fatalf("retry result %+v, error %v", result, err)
	}
	if calls.Load() != 2 {
		t.Fatalf("calls = %d, want 2", calls.Load())
	}
}

// With less than half a budget left in the request, the first failure is
// reported at once rather than starting a retry that cannot finish.
func TestPiRetrySkippedWhenRequestTimeIsShort(t *testing.T) {
	shortPiBudget(t, 2*time.Second)
	var calls atomic.Int32
	client := slowPiService(t, 50*time.Millisecond, &calls)
	ctx, cancel := context.WithTimeout(t.Context(), 600*time.Millisecond)
	defer cancel()
	var result struct{ OK bool }
	req := unifiedAgentRequest{Skill: mcpRuleConfigDomain, MCPURL: "http://127.0.0.1/mcp", ExecutionToken: "tok"}
	err := client.runSkill(ctx, req, &result)
	if err == nil || asProblem(err).Code != "PI_RUN_FAILED" || asProblem(err).Details["reason"] != "turn_limit" {
		t.Fatalf("error %v, want PI_RUN_FAILED with reason turn_limit", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("calls = %d, want 1", calls.Load())
	}
}

// The request context ends shortly before the response write deadline.
func TestRequestDeadlineBoundsContext(t *testing.T) {
	rq := &request{r: httptest.NewRequest(http.MethodPost, "/preview", nil).WithContext(t.Context()), w: httptest.NewRecorder()}
	defer requestDeadline(rq, time.Minute)()
	deadline, ok := rq.r.Context().Deadline()
	if left := time.Until(deadline); !ok || left > time.Minute-requestResponseMargin || left < time.Minute-requestResponseMargin-time.Second {
		t.Fatalf("deadline in %v, ok %v", time.Until(deadline), ok)
	}
}

// An operation may tighten its own attempt budget through the request context.
// The conclusion writer no longer does: dataset sub-agents measured slower than
// writing alone, so the whole conclusion runs inside the topic report budget.
func TestPiBudgetOverrideExtendsAttempt(t *testing.T) {
	shortPiBudget(t, 100*time.Millisecond)
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		select {
		case <-time.After(300 * time.Millisecond):
			_ = json.NewEncoder(w).Encode(body{"ok": true})
		case <-r.Context().Done():
		}
	}))
	defer upstream.Close()
	client := &piAgentClient{endpoint: upstream.URL, http: *upstream.Client()}
	var result struct{ OK bool }
	ctx := context.WithValue(t.Context(), piBudgetKey{}, time.Second)
	req := unifiedAgentRequest{Skill: mcpAnalysisDomain, MCPURL: "http://127.0.0.1/mcp", ExecutionToken: "tok"}
	if err := client.runSkill(ctx, req, &result); err != nil || !result.OK || calls.Load() != 1 {
		t.Fatalf("result %+v, error %v, calls %d", result, err, calls.Load())
	}
}

// TestPiAttemptBudget: a unit-level run's first attempt gets the longer
// budget, its retry the standard one; topic-level runs are unchanged.
func TestPiAttemptBudget(t *testing.T) {
	if got := piAttemptBudget("rule-configuration", 1); got != piFirstAttemptBudget {
		t.Fatalf("first attempt = %s", got)
	}
	if got := piAttemptBudget("rule-configuration", 2); got != piTopicReportBudget {
		t.Fatalf("retry = %s", got)
	}
	if got := piAttemptBudget(mcpAnalysisDomain, 1); got != piAnalysisTopicBudget {
		t.Fatalf("topic first attempt = %s", got)
	}
	if unitAnalysisBudget < piFirstAttemptBudget+piTopicReportBudget {
		t.Fatalf("preview budget %s cannot hold both attempts", unitAnalysisBudget)
	}
	if piAnalysisTopicBudget < unitAnalysisBudget || conclusionServiceBudget < piAnalysisTopicBudget {
		t.Fatalf("topic/service budget (%s / %s) cannot hold full unit retry budget %s", piAnalysisTopicBudget, conclusionServiceBudget, unitAnalysisBudget)
	}
}

// TestPiBudgetHeaderSent: each attempt tells Pi its budget, short of the
// platform's own deadline by the margin.
func TestPiBudgetHeaderSent(t *testing.T) {
	got := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got <- r.Header.Get(piBudgetHeader)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()
	client := &piAgentClient{endpoint: server.URL, token: "t", http: *server.Client()}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var out body
	_ = client.runOnce(ctx, "", "", []byte(`{}`), &out, nil, nil)
	ms, err := strconv.Atoi(<-got)
	if err != nil || ms > 55_000 || ms < 50_000 {
		t.Fatalf("budget header = %d (%v), want about 55000", ms, err)
	}
}
