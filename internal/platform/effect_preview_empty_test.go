package platform

import "testing"

// A rendering without text, cited rows or notes is detected, so the platform
// asks the writer instead of showing the author a blank panel.
func TestEmptyRenderingIsDetected(t *testing.T) {
	for _, test := range []struct {
		name    string
		preview *ruleAgentPreview
		empty   bool
	}{
		{"nothing at all", &ruleAgentPreview{Title: "海外经营-小V", HTML: "", SampleRows: []int{}, Notes: []string{}}, true},
		{"blank html", &ruleAgentPreview{Title: "海外经营-小V", HTML: "   ", SampleRows: []int{}, Notes: []string{}}, true},
		{"body text", &ruleAgentPreview{Title: "海外经营-小V", HTML: "<span>收入 +8%</span>", SampleRows: []int{1}, Notes: []string{}}, false},
		{"cited rows only", &ruleAgentPreview{Title: "海外经营-小V", HTML: "", SampleRows: []int{1}, Notes: []string{}}, false},
		{"notes only", &ruleAgentPreview{Title: "海外经营-小V", HTML: "", SampleRows: []int{}, Notes: []string{"本月无符合规则的记录"}}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := test.preview.empty(); got != test.empty {
				t.Fatalf("empty=%v, want %v", got, test.empty)
			}
		})
	}
}

// The platform never writes the conclusion itself: an empty model answer is
// retried with feedback, then reported.
func TestEmptyModelAnswerIsRetriedThenReported(t *testing.T) {
	err := emptyPiResult()
	p := asProblem(err)
	if p.Code != "PI_EMPTY_RESULT" || p.Status != 502 || p.Message == "" {
		t.Fatalf("empty result problem = %+v", p)
	}
	if p.Details["responsibility"] != "platform" || !datasetProcessingFailure(err) || !retryableDatasetFailure(err) {
		t.Fatalf("an empty result must fail only its dataset and be retried: %+v", p)
	}
	if recoverablePiFailure(err) {
		t.Fatalf("an empty model answer must be reported, not replaced by a fallback: %+v", p)
	}
	if got := piValidationFeedback("preview", err); got != "preview_contract" {
		t.Fatalf("retry feedback = %q, want preview_contract", got)
	}
}

// A dataset with rows always gets a model-written conclusion: the writer is
// asked when the script only processed data. Only data-free or rule-free cards
// skip that call.
func TestProcessedRowsWithoutTextAskTheWriter(t *testing.T) {
	for _, test := range []struct {
		name        string
		planned     *ruleAgentPreview
		rows        int
		sampleOnly  bool
		processOnly bool
		asksWriter  bool
	}{
		{"data-only script without text", &ruleAgentPreview{Title: "全球利润", SampleRows: []int{}, Notes: []string{}}, 16, false, false, true},
		{"data-only script inside a rule configuration", &ruleAgentPreview{Title: "全球利润", SampleRows: []int{}, Notes: []string{}}, 16, false, true, false},
		{"script with its own text", &ruleAgentPreview{Title: "全球利润", HTML: "<span>收入 +8%</span>", SampleRows: []int{}, Notes: []string{}}, 16, false, false, false},
		{"no rules applied", nil, 16, true, false, false},
		{"no rows", &ruleAgentPreview{Title: "全球利润", SampleRows: []int{}, Notes: []string{}}, 0, false, false, false},
		{"source rows without a script", nil, 16, false, false, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := datasetEffectNeedsWriter(test.planned, test.rows, test.sampleOnly, test.processOnly); got != test.asksWriter {
				t.Fatalf("asksWriter=%v, want %v", got, test.asksWriter)
			}
		})
	}
}
