package platform

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

// Datasets processed in parallel share one progress stream; every frame must
// arrive whole.
func TestPreviewStreamSerializesConcurrentFrames(t *testing.T) {
	w := httptest.NewRecorder()
	stream := &previewStream{w: w, requestID: "req"}
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range 20 {
				_ = stream.sendPiActivity(piActivity{Stage: "executing", Message: fmt.Sprintf("数据集 %d 第 %d 条", i, j)})
			}
		}()
	}
	wg.Wait()
	lines := 0
	scanner := bufio.NewScanner(w.Body)
	for scanner.Scan() {
		var frame struct{ Type string }
		if err := json.Unmarshal(scanner.Bytes(), &frame); err != nil || frame.Type != "data" {
			t.Fatalf("broken frame %q", scanner.Text())
		}
		lines++
	}
	if lines != 400 {
		t.Fatalf("frames = %d, want 400", lines)
	}
}

// The same agent entry number from two attempts maps to two log lines.
func TestLaneActivityKeepsAttemptsApart(t *testing.T) {
	if laneActivity(nil) != nil {
		t.Fatal("no activity must stay nil")
	}
	var seen []piActivity
	record := func(event piActivity) error { seen = append(seen, event); return nil }
	first, second := laneActivity(record), laneActivity(record)
	_ = first(piActivity{Stage: "planning", ModelAttempt: 1})
	_ = second(piActivity{Stage: "planning", ModelAttempt: 1})
	_ = first(piActivity{Stage: "retrying"})
	if seen[0].ModelAttempt == seen[1].ModelAttempt || seen[0].ModelAttempt%piActivityLaneSize != 1 || seen[2].ModelAttempt != 0 {
		t.Fatalf("entries %+v", seen)
	}
}

// A retry tells Pi why the previous run failed: an operation retry after a
// turn limit, and a dataset retry from its first attempt.
func TestPiRetrySendsFailureFeedback(t *testing.T) {
	var mu sync.Mutex
	var headers []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		headers = append(headers, r.Header.Get(piFeedbackHeader))
		n := len(headers)
		mu.Unlock()
		if n == 1 {
			w.WriteHeader(http.StatusBadGateway)
			_ = json.NewEncoder(w).Encode(body{"error": "model_run_failed", "reason": "turn_limit"})
			return
		}
		_ = json.NewEncoder(w).Encode(body{"ok": true})
	}))
	defer upstream.Close()
	client := &piAgentClient{endpoint: upstream.URL, http: *upstream.Client()}
	var result struct{ OK bool }
	if err := client.run(t.Context(), "generate-analysis", body{}, &result); err != nil {
		t.Fatal(err)
	}
	ctx := context.WithValue(t.Context(), piRetryFeedbackKey{}, "retry_validation")
	if err := client.run(ctx, "generate-analysis", body{}, &result); err != nil {
		t.Fatal(err)
	}
	if want := []string{"", "retry_turn_limit", "retry_validation"}; fmt.Sprint(headers) != fmt.Sprint(want) {
		t.Fatalf("feedback headers %q, want %q", headers, want)
	}
}

// Only a dataset's own processing failure leaves it out of the conclusion;
// permission and conflict errors still stop the preview.
func TestDatasetFailureClassification(t *testing.T) {
	timeout := piResponseFailure(504, "model_run_failed", "timeout")
	cases := []struct {
		err             error
		skip, retryable bool
		summary         string
	}{
		{timeout, true, true, "模型超时"},
		{piResponseFailure(502, "model_output_invalid", "validation_limit"), true, true, "结果未通过校验"},
		{issue(503, "PI_NOT_CONFIGURED", "分析模型尚未配置", ""), true, false, "分析模型尚未配置"},
		{issue(504, "SOURCE_TIMEOUT", "数据源超时", ""), true, true, "数据源超时"},
		{denied(), false, false, ""},
		{issue(409, "VERSION_CONFLICT", "分析单元版本已更新", ""), false, false, ""},
	}
	for _, c := range cases {
		if datasetProcessingFailure(c.err) != c.skip || retryableDatasetFailure(c.err) != c.retryable {
			t.Fatalf("%v: skip %v retry %v", c.err, datasetProcessingFailure(c.err), retryableDatasetFailure(c.err))
		}
		if c.summary != "" && datasetFailureSummary(c.err) != c.summary {
			t.Fatalf("%v summary %q", c.err, datasetFailureSummary(c.err))
		}
	}
	if piReasonFeedback(timeout) != "retry_timeout" || piReasonFeedback(denied()) != "" {
		t.Fatal("reason feedback mapping")
	}
}

// One failed and one unconfigured dataset are reported while the processed
// dataset still reaches the conclusion writer.
func TestConclusionKeepsProcessedDatasetsWhenOthersFail(t *testing.T) {
	inputs := []conclusionDatasetInput{{Dataset: "a", Name: "订单"}, {Dataset: "b", Name: "退款"}, {Dataset: "c", Name: "库存"}}
	processed := ruleEffectResult{SampleKind: "processed", Sample: body{
		"columns": []body{{"field": "amount", "label": "金额", "type": "number"}},
		"rows":    []body{{"data": body{"amount": 210}}},
	}}
	outcomes := []previewDatasetOutcome{
		{value: processed},
		{err: piResponseFailure(502, "model_run_failed", "turn_limit")},
		{unconfigured: true},
	}
	included, statuses, missing, fallback, err := assembleConclusionInputs(inputs, outcomes, "req-1")
	if err != nil || fallback != nil {
		t.Fatal(err, fallback)
	}
	if len(included) != 1 || included[0].Dataset != "a" || len(included[0].Rows) != 1 {
		t.Fatalf("included %+v", included)
	}
	if statuses[0]["status"] != "processed" || statuses[1]["status"] != "failed" || statuses[1]["requestId"] != "req-1" ||
		statuses[1]["errorStatus"] != 502 || statuses[2]["status"] != "unconfigured" {
		t.Fatalf("statuses %+v", statuses)
	}
	if len(missing) != 2 || missing[0] != "「退款」（加工失败：模型轮次用完）" {
		t.Fatalf("missing %q", missing)
	}
}

// With nothing processed the first failure is returned, and a permission
// error stops the preview even when another dataset succeeded.
func TestConclusionStopsWithoutProcessedDatasets(t *testing.T) {
	inputs := []conclusionDatasetInput{{Dataset: "a"}, {Dataset: "b"}}
	timeout := piResponseFailure(504, "model_run_failed", "timeout")
	if _, _, _, _, err := assembleConclusionInputs(inputs, []previewDatasetOutcome{{err: timeout}, {unconfigured: true}}, ""); asProblem(err).Code != "PI_TIMEOUT" {
		t.Fatalf("error %v", err)
	}
	processed := ruleEffectResult{SampleKind: "processed", Sample: body{"columns": []body{}, "rows": []body{}}}
	if _, _, _, _, err := assembleConclusionInputs(inputs, []previewDatasetOutcome{{value: processed}, {err: denied()}}, ""); asProblem(err).Status != 403 {
		t.Fatalf("error %v", err)
	}
}
