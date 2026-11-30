package platform

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"
)

type topicPreviewTimingKey struct{}

type previewOperationTiming struct {
	elapsed  time.Duration
	attempts int
}

type topicPreviewTiming struct {
	query, oracle, processing time.Duration
	firstData                 time.Duration
	datasets, rows, verified  int
	mu                        sync.Mutex
	pi                        map[string]previewOperationTiming
	budgetScriptCacheStatus   string
}

func (timing *topicPreviewTiming) recordBudgetScriptCache(status string) {
	timing.mu.Lock()
	defer timing.mu.Unlock()
	timing.budgetScriptCacheStatus = status
}

func (timing *topicPreviewTiming) recordPi(operation string, elapsed time.Duration) {
	timing.mu.Lock()
	defer timing.mu.Unlock()
	if timing.pi == nil {
		timing.pi = make(map[string]previewOperationTiming)
	}
	measurement := timing.pi[operation]
	measurement.elapsed += elapsed
	measurement.attempts++
	timing.pi[operation] = measurement
}

func (timing *topicPreviewTiming) report(ctx context.Context, headers http.Header, requestID string, started time.Time) {
	total := time.Since(started)
	metrics := []slog.Attr{
		slog.String("request_id", requestID), slog.Int("datasets", timing.datasets),
		slog.Int("sample_rows", timing.rows), slog.Int("verified_datasets", timing.verified),
	}
	if timing.budgetScriptCacheStatus != "" {
		metrics = append(metrics, slog.String("budget_script_cache", timing.budgetScriptCacheStatus))
	}
	add := func(name string, elapsed time.Duration) {
		ms := float64(elapsed) / float64(time.Millisecond)
		if headers != nil {
			headers.Add("Server-Timing", fmt.Sprintf("%s;dur=%.2f", name, ms))
		}
		metrics = append(metrics, slog.Float64(name+"_ms", ms))
	}
	add("total", total)
	add("query", timing.query)
	add("oracle", timing.oracle)
	add("processing", timing.processing)
	if timing.firstData > 0 {
		add("data-ready", timing.firstData)
	}
	for _, name := range []string{"calculate", "conclusions", "topic-conclusion", "topic-preview"} {
		if measurement, ok := timing.pi[name]; ok {
			add("pi-"+name, measurement.elapsed)
			metrics = append(metrics, slog.Int("pi-"+name+"_attempts", measurement.attempts))
		}
	}
	slog.LogAttrs(ctx, slog.LevelInfo, "topic effect preview timing", metrics...)
}
