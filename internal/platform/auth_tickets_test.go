package platform

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"rulehub/internal/dbconnection"
	"rulehub/internal/engine"
)

func TestPasswordHashAndVerify(t *testing.T) {
	pw := generateAPIPassword()
	if len(pw) < 32 {
		t.Fatalf("generated password too short: %d", len(pw))
	}
	hash1, err := hashPassword(pw)
	if err != nil {
		t.Fatal(err)
	}
	hash2, err := hashPassword(pw)
	if err != nil {
		t.Fatal(err)
	}
	if hash1 == hash2 {
		t.Fatal("salted hashes for the same password must differ")
	}
	if !strings.HasPrefix(hash1, "pbkdf2-sha256$") {
		t.Fatalf("unexpected password hash format: %q", hash1)
	}
	if !verifyPassword(hash1, pw) || !verifyPassword(hash2, pw) {
		t.Fatal("verifyPassword rejected valid password")
	}
	if verifyPassword(hash1, pw+"x") {
		t.Fatal("verifyPassword accepted wrong password")
	}
	if verifyPassword("invalid-hash", pw) {
		t.Fatal("verifyPassword accepted malformed hash")
	}
	if err := validateCustomPassword("short"); err == nil {
		t.Fatal("expected short custom password to fail validation")
	}
	if err := validateCustomPassword("StrongPass_2026!"); err != nil {
		t.Fatalf("expected valid custom password to pass, got %v", err)
	}
	autoUser := generateAPIUsername()
	if !strings.HasPrefix(autoUser, "ak_") || !apiUsernamePattern.MatchString(autoUser) {
		t.Fatalf("unexpected generated username: %q", autoUser)
	}
}

func TestTicketIssueParseExpiryAndTamper(t *testing.T) {
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 1)
	}
	s := &Server{cursorKey: key}
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

	ticket, exp, err := s.issueTicket("key_abc123", 3, now)
	if err != nil {
		t.Fatalf("issueTicket failed: %v", err)
	}
	if !strings.HasPrefix(ticket, ticketPrefix) {
		t.Fatalf("expected ticket prefix %q, got %q", ticketPrefix, ticket)
	}
	if !exp.Equal(now.Add(ticketLifetime)) {
		t.Fatalf("expected expiry %v, got %v", now.Add(ticketLifetime), exp)
	}

	claims, err := s.parseTicket(ticket, now.Add(30*time.Minute))
	if err != nil {
		t.Fatalf("parseTicket failed for valid ticket: %v", err)
	}
	if claims.KeyID != "key_abc123" || claims.TokenVersion != 3 {
		t.Fatalf("unexpected claims: %+v", claims)
	}

	// Expired ticket returns 401 TICKET_EXPIRED.
	_, err = s.parseTicket(ticket, now.Add(ticketLifetime))
	p := asProblem(err)
	if p.Status != http.StatusUnauthorized || p.Code != "TICKET_EXPIRED" || !strings.Contains(p.Message, authTokenPath) {
		t.Fatalf("expected 401 TICKET_EXPIRED pointing to %s, got %+v", authTokenPath, p)
	}

	// Tampered ticket returns 401 INVALID_TICKET.
	mid := len(ticket) / 2
	replacement := byte('A')
	if ticket[mid] == 'A' {
		replacement = 'B'
	}
	tampered := ticket[:mid] + string(replacement) + ticket[mid+1:]
	_, err = s.parseTicket(tampered, now)
	p = asProblem(err)
	if p.Status != http.StatusUnauthorized || p.Code != "INVALID_TICKET" {
		t.Fatalf("expected 401 INVALID_TICKET for tampered ticket, got %+v", p)
	}

	// Ticket signed with another key returns 401 INVALID_TICKET.
	other := &Server{cursorKey: make([]byte, 32)}
	_, err = other.parseTicket(ticket, now)
	if asProblem(err).Code != "INVALID_TICKET" {
		t.Fatalf("expected INVALID_TICKET under different server key, got %v", err)
	}

	// Raw legacy rh_ credential is rejected with INVALID_TICKET guiding to /api/v1/auth/token.
	_, err = s.parseTicket("rh_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", now)
	p = asProblem(err)
	if p.Status != http.StatusUnauthorized || p.Code != "INVALID_TICKET" || !strings.Contains(p.Message, authTokenPath) {
		t.Fatalf("expected 401 INVALID_TICKET for legacy rh_ key, got %+v", p)
	}
}

func TestExtractBearerOrAPIKey(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "http://localhost/api/v1/topics/demo/conclusions", nil)
	r.Header.Set("Authorization", "Bearer rht_from_bearer")
	r.Header.Set("X-API-Key", "rht_from_header")
	if got := extractBearerOrAPIKey(r); got != "rht_from_bearer" {
		t.Fatalf("expected Bearer token to take precedence, got %q", got)
	}

	r2 := httptest.NewRequest(http.MethodPost, "http://localhost/api/v1/topics/demo/conclusions", nil)
	r2.Header.Set("X-API-Key", "rht_from_header")
	if got := extractBearerOrAPIKey(r2); got != "rht_from_header" {
		t.Fatalf("expected X-API-Key fallback, got %q", got)
	}

	r3 := httptest.NewRequest(http.MethodPost, "http://localhost/api/v1/topics/demo/conclusions", nil)
	if got := extractBearerOrAPIKey(r3); got != "" {
		t.Fatalf("expected empty credential, got %q", got)
	}
}

func TestAuthTokenEndpointValidationAndMethod(t *testing.T) {
	s := &Server{cursorKey: make([]byte, 32)}

	// GET is rejected with 405.
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "http://localhost"+authTokenPath, nil)
	s.ServeHTTP(w, r)
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for GET %s, got %d (%s)", authTokenPath, w.Code, w.Body.String())
	}

	// Missing password returns 400.
	w = httptest.NewRecorder()
	r = httptest.NewRequest(http.MethodPost, "http://localhost"+authTokenPath, bytes.NewBufferString(`{"username":"ak_demo"}`))
	r.Header.Set("Content-Type", "application/json")
	s.ServeHTTP(w, r)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for missing password, got %d (%s)", w.Code, w.Body.String())
	}

	// Non-ticket credential on /api/v1/topics/... returns 401 INVALID_TICKET.
	w = httptest.NewRecorder()
	r = httptest.NewRequest(http.MethodPost, "http://localhost/api/v1/topics/demo/conclusions", bytes.NewBufferString(`{"params":{}}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-API-Key", "rh_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	s.ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), "INVALID_TICKET") || !strings.Contains(w.Body.String(), authTokenPath) {
		t.Fatalf("expected 401 INVALID_TICKET guiding to %s, got %d (%s)", authTokenPath, w.Code, w.Body.String())
	}
}

func TestAuthTokenLimiter(t *testing.T) {
	var lim authTokenLimiter
	now := time.Now().UTC()
	for i := range authTokenMaxUserFails {
		if !lim.allow("10.0.0.1", "ak_target", now) {
			t.Fatalf("unexpected deny before limit at attempt %d", i)
		}
		lim.recordFailure("ak_target", now)
	}
	if lim.allow("10.0.0.2", "ak_target", now) {
		t.Fatal("expected per-username failure rate limit to block")
	}
	lim.clearFailure("ak_target")
	if !lim.allow("10.0.0.2", "ak_target", now) {
		t.Fatal("expected clearFailure to lift per-username block")
	}

	for i := range authTokenMaxIPPerWindow {
		if !lim.allow("10.0.0.99", "ak_user", now) {
			t.Fatalf("unexpected IP deny before limit at %d", i)
		}
	}
	if lim.allow("10.0.0.99", "ak_user", now) {
		t.Fatal("expected per-IP rate limit to block")
	}
	if !lim.allow("10.0.0.99", "ak_user", now.Add(authTokenWindow+time.Second)) {
		t.Fatal("expected window expiry to lift IP rate limit")
	}
}

func TestOpenAPIAndDocIncludeAuthTokenAndBearerAuth(t *testing.T) {
	table := engine.Table{ID: "sales", SourceID: "src", Fields: []engine.Field{
		{ID: "actual", Alias: "actual", ColumnName: "NET_REVENUE", Type: "decimal"},
	}}
	unit := &version{Version: 1, Config: json.RawMessage(`{
		"name":"Sales","datasets":[{"datasetId":"day","sourceId":"src","tableId":"sales"}],
		"agentLogicRules":[{"ruleId":"r-one","enabled":true,"instruction":"汇总收入"}]
	}`)}
	topicRaw, err := json.Marshal(topicConfig{
		Name:     "营收结论",
		Outputs:  &topicOutputs{Conclusions: true},
		Sections: []section{{Code: "one", Title: "Sales", Scene: "sales", Version: 1}},
	})
	if err != nil {
		t.Fatal(err)
	}
	v1 := 1
	tenant := &tenantState{
		ID:      "t1",
		Status:  "formal",
		Members: map[string]string{"admin": "tenant_admin"},
		Sources: map[string]sourceRegistration{"src": {Connection: &dbconnection.Config{ConnectorType: "oracle"}}},
		ResultRegistrations: map[string]resultRegistration{
			"sales": {Table: table},
		},
		Resources: map[string]map[string]*object{
			"scenes": {"sales": {Code: "sales", CurrentVersion: &v1, Versions: map[int]*version{1: unit}}},
			"topics": {"rev": {Code: "rev", CurrentVersion: &v1, Versions: map[int]*version{1: {Version: 1, Config: topicRaw}}}},
			"conclusion-services": {"rev": {Code: "rev", ManagedTopic: "rev", CurrentVersion: &v1, Versions: map[int]*version{1: {
				Version: 1,
				Config:  json.RawMessage(`{"name":"营收结论","topicCode":"rev","topicVersion":1,"sections":[{"sectionCode":"one","datasets":[{"datasetId":"day","publicFieldIds":["actual"]}]}]}`),
			}}}},
		},
		Callers: map[string]*caller{
			"caller-1": {
				ID:       "caller-1",
				Status:   "active",
				Services: map[string][]int{"conclusionService/rev": {1}},
				Data:     map[string]grant{"sales": {Readable: []string{"actual"}, Usable: []string{"actual"}}},
			},
		},
	}

	var server Server
	rq := &request{tenant: tenant, r: httptest.NewRequest(http.MethodGet, "http://localhost/api/v1/topics/rev/openapi.json", nil)}
	key := apiKey{
		ID:       "key-1",
		Username: "ak_demo_user",
		Topics:   map[string]string{"rev": "t1"},
		Bindings: map[string]keyBinding{
			"rev": {
				CallerID: "caller-1",
				Services: map[serviceOutput]keyService{
					outputConclusions: {Code: "rev", FromVersion: 1},
				},
			},
		},
	}
	spec, err := server.keyOpenAPI(rq, key, "rev")
	if err != nil {
		t.Fatalf("keyOpenAPI failed: %v", err)
	}
	paths := spec["paths"].(body)
	tokenPath, ok := paths[authTokenPath].(body)
	if !ok || tokenPath["post"] == nil {
		t.Fatalf("OpenAPI must expose POST %s, got %+v", authTokenPath, paths)
	}
	schemes := spec["components"].(body)["securitySchemes"].(body)
	if _, ok := schemes["bearerAuth"]; !ok {
		t.Fatalf("OpenAPI must define bearerAuth security scheme, got %+v", schemes)
	}
	doc, err := server.buildTopicAPIDocument(tenant, tenant.Resources["topics"]["rev"])
	if err != nil {
		t.Fatal(err)
	}
	docJSON, _ := json.Marshal(doc)
	if !strings.Contains(string(docJSON), authTokenPath) || !strings.Contains(string(docJSON), "Authorization: Bearer") {
		t.Fatalf("Topic API document must explain 2-step ticket exchange via %s: %s", authTokenPath, docJSON)
	}
}
