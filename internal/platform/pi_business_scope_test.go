package platform

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAdminPiBusinessScopeBindsActorTenantAndPermissions(t *testing.T) {
	s := &Server{cursorKey: []byte("pi-scope-test-key")}
	tenant := newTenant("tenant_a", "项目", "formal", "user_a", nil)
	rq := &request{r: httptest.NewRequest(http.MethodPost, "/", nil), tenant: &tenant, ownerMode: true,
		account: session{issuer: iamIssuer, user: "user_a"}}
	read := func(agent, kind, code string, qualifiers ...string) piSession {
		return s.withAdminPiSession(rq, agent, kind, code, qualifiers...).Value(piSessionKey{}).(piSession)
	}
	first := read(piRulePreview, ruleConfigurations, "configuration_a", "draft")
	if first != read(piRulePreview, ruleConfigurations, "configuration_a", "draft") ||
		first.agent != piRulePreview || !strings.HasPrefix(first.id, "pi_") || strings.Contains(first.id, rq.account.user) {
		t.Fatalf("expected a stable, opaque scope for the same actor and resource: %+v", first)
	}
	for _, other := range []piSession{
		read(piRulePublish, ruleConfigurations, "configuration_a"),
		read(piRulePreview, "scenes", "configuration_a", "draft"),
		read(piRulePreview, ruleConfigurations, "configuration_b", "draft"),
		read(piRulePreview, ruleConfigurations, "configuration_a", "published", "1"),
	} {
		if other.id == first.id {
			t.Fatal("different operation, resource or preview version shares a Pi scope")
		}
	}
	for name, change := range map[string]func(*request){
		"tenant": func(rq *request) { rq.tenant.ID = "tenant_b" },
		"actor":  func(rq *request) { rq.account.user = "user_b" },
		"issuer": func(rq *request) { rq.account.issuer = "rulehub-local" },
		"admin":  func(rq *request) { rq.account.platformAdmin = true },
		"data grant": func(rq *request) {
			rq.tenant.MemberGrants[rq.account.user] = map[string]grant{"table": {Organizations: []string{"org_b"}}}
		},
	} {
		rq.tenant, rq.account = &tenantState{ID: "tenant_a", MemberGrants: map[string]map[string]grant{}}, session{issuer: iamIssuer, user: "user_a"}
		change(rq)
		if other := read(piRulePreview, ruleConfigurations, "configuration_a", "draft"); other.id == first.id {
			t.Fatalf("different %s shares a Pi scope", name)
		}
	}
}

func TestNewTopicPiScopeUsesOnlyCanonicalEditorIdentifier(t *testing.T) {
	const editorID = "a213e698-55f5-4c5f-8ba4-9196d905500a"
	s := &Server{cursorKey: []byte("pi-scope-test-key")}
	rq := &request{r: httptest.NewRequest(http.MethodPost, "/", nil), tenant: &tenantState{ID: "tenant_a"},
		ownerMode: true, account: session{issuer: iamIssuer, user: "user_a"}}
	read := func(code string, version *int) piSession {
		return s.withTopicPreviewPiSession(rq, code, version).Value(piSessionKey{}).(piSession)
	}
	if read("", nil) == read("", nil) {
		t.Fatal("unsaved requests without an editor ID share a Pi scope")
	}
	rq.r.Header.Set(topicPreviewEditorHeader, editorID)
	first := read("", nil)
	if first != read("", nil) || first.agent != piTopicPreview || strings.Contains(first.id, editorID) {
		t.Fatalf("canonical editor ID did not resolve to a stable, opaque topic scope: %+v", first)
	}
	version := 1
	persisted, published := read("topic_a", nil), read("topic_a", &version)
	if persisted == published || persisted == first || published == first {
		t.Fatal("draft, published and unsaved topic previews share a Pi scope")
	}
	rq.r.Header.Set(topicPreviewEditorHeader, "b53c9a6f-e697-4cab-af25-090c11660cd1")
	if read("", nil) == first || read("topic_a", nil) != persisted {
		t.Fatal("new editor ID did not isolate unsaved scope, or altered existing topic scope")
	}
	rq.r.Header.Set(topicPreviewEditorHeader, strings.ToUpper(editorID))
	if read("", nil) == read("", nil) {
		t.Fatal("noncanonical editor ID was accepted")
	}
	rq.r.Header.Set(topicPreviewEditorHeader, editorID)
	rq.r.Header.Add(topicPreviewEditorHeader, editorID)
	if read("", nil) == read("", nil) {
		t.Fatal("ambiguous editor header was accepted")
	}
	rq.r.Header.Set(topicPreviewEditorHeader, editorID)
	rq.account.user = "user_b"
	if read("", nil) == first {
		t.Fatal("same editor ID lets another user enter a prior Pi scope")
	}
}

func TestServiceOutputPiScopeIsolatesCallerServiceAndAccess(t *testing.T) {
	s := &Server{cursorKey: []byte("pi-scope-test-key")}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rq := &request{r: httptest.NewRequest(http.MethodPost, "/", nil).WithContext(ctx), tenant: &tenantState{ID: "tenant_a"}}
	c := &caller{ID: "caller_a"}
	read := func(service, topic string, serviceVersion, topicVersion int, output serviceOutput) context.Context {
		return s.withServiceOutputPiSession(rq, c, resultServiceKind(output), service, serviceVersion, topic, topicVersion, output)
	}
	firstContext := read("service_a", "topic_a", 1, 1, outputData)
	first := firstContext.Value(piSessionKey{}).(piSession)
	if first.agent != piServiceOutput || read("service_a", "topic_a", 1, 1, outputData).Value(piSessionKey{}) != first {
		t.Fatal("same external actor and output did not reuse the Pi scope")
	}
	for _, other := range []context.Context{
		read("service_b", "topic_a", 1, 1, outputData),
		read("service_a", "topic_b", 1, 1, outputData),
		read("service_a", "topic_a", 2, 1, outputData),
		read("service_a", "topic_a", 1, 2, outputData),
		read("service_a", "topic_a", 1, 1, outputConclusions),
	} {
		if other.Value(piSessionKey{}) == first {
			t.Fatal("different resource, version or output shares a Pi scope")
		}
	}
	rq.apiKeyID = c.ID
	if read("service_a", "topic_a", 1, 1, outputData).Value(piSessionKey{}) == first {
		t.Fatal("API key principal shares a Pi scope with an equal caller ID")
	}
	rq.apiKeyID = ""
	c.Data = map[string]grant{"table": {Organizations: []string{"org_b"}}}
	if read("service_a", "topic_a", 1, 1, outputData).Value(piSessionKey{}) == first {
		t.Fatal("different data grant shares a Pi scope")
	}
	cancel()
	if firstContext.Err() != context.Canceled {
		t.Fatal("Pi scope lost the request's cancellation")
	}
}
