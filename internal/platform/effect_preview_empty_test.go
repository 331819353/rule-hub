package platform

import "testing"

// A rendering the author cannot read must be reported, not stored as a card.
func TestEmptyRenderingIsAFailure(t *testing.T) {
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

// The empty result is retryable and tells the model what was wrong, so one more
// attempt can still produce a usable card.
func TestEmptyRenderingIsReportedAndRetryable(t *testing.T) {
	err := emptyPiResult()
	p := asProblem(err)
	if p.Code != "PI_EMPTY_RESULT" || p.Status != 502 || p.Message == "" {
		t.Fatalf("empty result problem = %+v", p)
	}
	if p.Details["responsibility"] != "platform" || !datasetProcessingFailure(err) || !retryableDatasetFailure(err) {
		t.Fatalf("an empty result must fail only its dataset and be retried: %+v", p)
	}
	if got := piValidationFeedback("preview", err); got != "preview_contract" {
		t.Fatalf("retry feedback = %q, want preview_contract", got)
	}
}
