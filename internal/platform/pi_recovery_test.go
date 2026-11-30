package platform

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"rulehub/internal/dbconnection"
)

func TestPiAutomaticallyRecoversTransientFailures(t *testing.T) {
	for _, tc := range []struct {
		name         string
		status       int
		firstBody    string
		deadline     time.Duration
		wantRequest  int32
		wantCode     string
		wantFeedback string
	}{
		{"validation exhausted", 502, `{"error":"model_output_invalid"}`, 0, 2, "", "optimization_scope"},
		{"rate limited", 429, `{}`, 0, 2, "", ""},
		{"invalid response", 200, `{"first":"invalid","unknown":1}`, 0, 2, "", "optimization_scope"},
		{"platform validation feedback", 200, `{"first":"invalid"}`, 0, 2, "", "optimization_scope"},
		{"service credentials rejected", 403, `{}`, 0, 1, "PI_PROTOCOL_ERROR", ""},
		{"model provider rejected request", 502, `{"error":"model_provider_rejected"}`, 0, 1, "PI_PROTOCOL_ERROR", ""},
		{"model not configured", 503, `{"error":"model_not_configured"}`, 0, 1, "PI_NOT_CONFIGURED", ""},
		{"too little time to attempt again", 504, `{}`, time.Second, 1, "PI_TIMEOUT", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int32
			pi := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("X-Request-ID") != "req-local-test" {
					t.Error("request ID was not propagated to Pi")
				}
				feedback := r.Header.Get(piFeedbackHeader)
				if calls.Add(1) == 1 {
					if feedback != "" {
						t.Errorf("initial request contains feedback %q", feedback)
					}
					w.WriteHeader(tc.status)
					_, _ = fmt.Fprint(w, tc.firstBody)
					return
				}
				if feedback != tc.wantFeedback {
					t.Errorf("want feedback %q, got %q", tc.wantFeedback, feedback)
				}
				_, _ = fmt.Fprint(w, `{"final":"recovered"}`)
			}))
			defer pi.Close()
			s := &Server{}
			if err := s.ConfigurePiAgent(pi.URL, "test-token"); err != nil {
				t.Fatal(err)
			}
			ctx := context.WithValue(t.Context(), piRequestIDKey{}, "req-local-test")
			if tc.deadline > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, tc.deadline)
				defer cancel()
			}
			var output struct{ First, Final string }
			err := s.piAgent.run(ctx, "optimize", body{}, &output, func() error {
				if output.First == "invalid" {
					return invalidPiOutput()
				}
				return nil
			})
			if tc.wantCode != "" {
				var problem *problem
				if !errors.As(err, &problem) || problem.Code != tc.wantCode {
					t.Fatalf("want %s, got %v", tc.wantCode, err)
				}
			} else if err != nil || output.First != "" || output.Final != "recovered" {
				t.Fatalf("expected fresh recovered output, got %+v, %v", output, err)
			}
			if calls.Load() != tc.wantRequest {
				t.Fatalf("want %d Pi requests, got %d", tc.wantRequest, calls.Load())
			}
		})
	}
}

func TestUnitConclusionsKeepVerifiedTotalsWhenAnalysisUnavailable(t *testing.T) {
	groups := []dbconnection.BudgetAggregate{{Rows: 1, Actual: "1200", Budget: "1000", Gap: "200"}}
	views := []string{"overview"}
	dataset := body{"name": "经营概览", "groups": groups, "conclusions": budgetConclusions(groups, views)}
	sections := []body{{"sectionCode": "summary", "datasets": []body{dataset}}}
	server := &Server{}
	_, unitErr, _ := server.produceTopicConclusions(t.Context(), "经营分析", serviceSkillDesign{}, budgetConclusionSkillID, sections)
	if !recoverablePiFailure(unitErr) {
		t.Fatalf("expected an unavailable analysis service, got %v", unitErr)
	}
	conclusions := dataset["conclusions"].([]body)
	if len(conclusions) != 1 || conclusions[0]["kind"] != "budgetStatus" || conclusions[0]["summary"] == "" {
		t.Fatalf("lost verified summary: %v", conclusions)
	}
}
