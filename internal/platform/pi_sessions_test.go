package platform

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"
)

func TestPiSessionIsolatesActorAndBusinessScope(t *testing.T) {
	s := &Server{cursorKey: []byte("the local signing key used in this test")}
	stamp := func(agent string, scope ...string) piSession {
		return s.withPiSession(t.Context(), agent, scope...).Value(piSessionKey{}).(piSession)
	}
	baseline := stamp(piRulePreview, "tenant-a", "user-a", "rule-a")
	if baseline != stamp(piRulePreview, "tenant-a", "user-a", "rule-a") || !regexp.MustCompile(`^pi_[0-9a-f]{64}$`).MatchString(baseline.id) {
		t.Fatalf("session should be stable and opaque: %+v", baseline)
	}
	for _, changed := range []piSession{
		stamp(piTopicPreview, "tenant-a", "user-a", "rule-a"),
		stamp(piRulePreview, "tenant-b", "user-a", "rule-a"),
		stamp(piRulePreview, "tenant-a", "user-b", "rule-a"),
		stamp(piRulePreview, "tenant-a", "user-a", "rule-b"),
	} {
		if changed.id == baseline.id {
			t.Fatalf("different agent or business scope shared session %q", changed.id)
		}
	}
}

func TestPiClientSendsUnifiedAgentRunRequest(t *testing.T) {
	received := make(chan unifiedAgentRequest, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/internal/v1/agent/run" {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer test-token" {
			t.Errorf("unexpected auth header %q", r.Header.Get("Authorization"))
		}
		var bodyReq unifiedAgentRequest
		_ = json.NewDecoder(r.Body).Decode(&bodyReq)
		received <- bodyReq
		_, _ = w.Write([]byte(`{}`))
	}))
	defer upstream.Close()
	s := &Server{cursorKey: []byte("test key")}
	// This mock Pi only serves the main skills; independent recompute has its own tests (recompute_test.go).
	_ = s.ConfigureRecompute(recomputeOff)
	if err := s.ConfigurePiAgent(upstream.URL, "test-token"); err != nil {
		t.Fatal(err)
	}
	var output struct{}
	want := unifiedAgentRequest{
		Skill:          mcpAnalysisDomain,
		MCPURL:         "http://rulehub:8080/internal/v1/mcp/analysis-topic",
		ExecutionToken: "mcp_tok_123",
		Task:           &unifiedAgentTask{Title: "Demo Topic", Mode: "preview"},
	}
	if err := s.piAgent.runSkill(t.Context(), want, &output); err != nil {
		t.Fatal(err)
	}
	actual := <-received
	if actual.Skill != want.Skill || actual.MCPURL != want.MCPURL || actual.ExecutionToken != want.ExecutionToken || actual.Task == nil || actual.Task.Title != "Demo Topic" {
		t.Fatalf("unexpected request: %+v", actual)
	}
}
