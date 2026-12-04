package platform

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// shortPiBudget shortens every Pi attempt budget for the duration of a test.
func shortPiBudget(t *testing.T, budget time.Duration) {
	original := piOperationBudget
	piOperationBudget = func(string) time.Duration { return budget }
	t.Cleanup(func() { piOperationBudget = original })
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
	if err := client.run(t.Context(), "generate-analysis", body{}, &result); err != nil || !result.OK {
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
	err := client.run(ctx, "generate-analysis", body{}, &result)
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

// Sub-agents are offered only for several datasets with time for the longer attempt.
func TestDelegateConclusionNeedsDatasetsAndTime(t *testing.T) {
	if delegateConclusion(t.Context(), 1) || !delegateConclusion(t.Context(), 2) {
		t.Fatal("delegation must depend on the dataset count")
	}
	short, cancel := context.WithTimeout(t.Context(), piDelegatedReportBudget-time.Second)
	defer cancel()
	long, cancelLong := context.WithTimeout(t.Context(), piDelegatedReportBudget+time.Second)
	defer cancelLong()
	if delegateConclusion(short, 3) || !delegateConclusion(long, 3) {
		t.Fatal("delegation must fit the request deadline")
	}
}

// A delegated conclusion runs with its longer attempt budget.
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
	if err := client.run(ctx, "processed-conclusion", body{}, &result); err != nil || !result.OK || calls.Load() != 1 {
		t.Fatalf("result %+v, error %v, calls %d", result, err, calls.Load())
	}
}
