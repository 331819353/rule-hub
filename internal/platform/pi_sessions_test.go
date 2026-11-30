package platform

import (
	"context"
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

func TestPiClientSendsOnlyServerDerivedSession(t *testing.T) {
	headers := make(chan piSession, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		headers <- piSession{agent: r.Header.Get("X-RuleHub-Pi-Agent"), id: r.Header.Get("X-RuleHub-Pi-Session")}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer upstream.Close()
	s := &Server{cursorKey: []byte("test key")}
	if err := s.ConfigurePiAgent(upstream.URL, "test-token"); err != nil {
		t.Fatal(err)
	}
	parent, cancel := context.WithCancel(t.Context())
	defer cancel()
	ctx := s.withPiSession(parent, piTopicPreview, "tenant", "user", "topic")
	var output struct{}
	if err := s.piAgent.run(ctx, "topic-preview", body{}, &output); err != nil {
		t.Fatal(err)
	}
	want := ctx.Value(piSessionKey{}).(piSession)
	if actual := <-headers; actual != want {
		t.Fatalf("upstream received %+v, expected the scoped session", actual)
	}
	if err := s.piAgent.run(parent, "topic-preview", body{}, &output); err != nil {
		t.Fatal(err)
	}
	if actual := <-headers; actual != (piSession{}) {
		t.Fatal("unscoped client call inherited a previous session")
	}
}
