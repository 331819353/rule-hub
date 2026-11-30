package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"rulehub/internal/engine"
)

func TestManagedServicePinsFollowingRuleAndUnitOnEachPublication(t *testing.T) {
	const code = "stock"
	currentUnit, currentRule := 1, 1
	storeUnit := func(n int) *version {
		return &version{Version: n, Config: json.RawMessage(fmt.Sprintf(`{"name":"Stock v%d","datasets":[{"datasetId":"stock","sourceId":"src","tableId":"inventory"}]}`, n))}
	}
	units := &object{Code: code, CurrentVersion: &currentUnit, Versions: map[int]*version{1: storeUnit(1), 2: storeUnit(2)}}
	storeRule := func(n int) *version {
		cfg, err := mergeRuleConfiguration(code, n, units.Versions[n].Config, json.RawMessage(`{"analysisUnitFollowCurrent":true,"agentLogicRules":[{"ruleId":"level"}]}`))
		if err != nil {
			t.Fatal(err)
		}
		return &version{Version: n, Config: cfg, RulePackage: &publishedRulePackage{Contract: rowPlanContract, Scripts: []publishedRuleScript{{packageSource: packageSource{DatasetID: "stock"}, RuleIDs: []string{"level"}, FieldIDs: []string{"amount"}}}}}
	}
	rules := &object{Code: code, CurrentVersion: &currentRule, Versions: map[int]*version{1: storeRule(1), 2: storeRule(2)}}
	topic := &object{Code: "inventory", OwnerID: "owner", Config: json.RawMessage(`{"name":"Inventory","sections":[{"sectionCode":"main","title":"Main","sceneCode":"stock","ruleConfiguration":true,"followCurrent":true}],"outputs":{"rules":true}}`),
		DraftRevision: 1, Versions: map[int]*version{}, Publications: map[string]publication{}}
	scope := newTenant("workspace", "工作区", "formal", "owner", map[string]grant{"inventory": {Usable: []string{"amount"}, Readable: []string{"amount"}}})
	scope.Resources["scenes"] = map[string]*object{code: units}
	scope.Resources[ruleConfigurations] = map[string]*object{code: rules}
	scope.Resources["topics"] = map[string]*object{topic.Code: topic}
	scope.Sources = map[string]sourceRegistration{"src": {ID: "src"}}
	scope.ResultRegistrations = map[string]resultRegistration{"inventory": {Table: engine.Table{ID: "inventory", SourceID: "src", Fields: []engine.Field{{ID: "amount", Alias: "amount", Type: "integer"}}}}}
	server := &Server{}
	publish := func(previous string) {
		t.Helper()
		req := httptest.NewRequest("POST", "/topics/inventory/publish", strings.NewReader(fmt.Sprintf(`{"draftRevision":%d,"expectedCurrentVersion":%s}`, topic.DraftRevision, previous)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", "publish-"+previous)
		rq := &request{tenant: &scope, account: session{user: "owner", subject: "emp-42", displayName: "发布人"}, r: req, w: httptest.NewRecorder()}
		if _, _, err := server.resources(rq, []string{"topics", topic.Code, "publish"}); err != nil {
			t.Fatal(err)
		}
	}
	publish("null")
	managed := scope.Resources["rule-services"][topic.Code].Versions[1]
	if topic.Versions[1].ByAccount != "emp-42" || managed.ByName != "发布人" || managed.ByAccount != "emp-42" || managed.By != "owner" {
		t.Fatalf("managed release lost authenticated publisher: %+v", managed)
	}
	if baseline := scope.Resources["rule-services"][topic.Code].LegacyKeyHistory[topic.Code]; baseline.First != 1 || baseline.ExistingThrough != 1 {
		t.Fatalf("topic publication failed to bind the first available legacy release: %+v", baseline)
	}
	entry := keyTopicRequest{Code: topic.Code, Outputs: []serviceOutput{outputRules}}
	binding, err := provisionKeyCaller(&request{}, &scope, topic, entry, "agent")
	if err != nil {
		t.Fatal(err)
	}
	key := apiKey{ID: "agent", Topics: map[string]string{topic.Code: scope.ID}, Bindings: map[string]keyBinding{topic.Code: binding}}
	currentUnit, currentRule = 2, 2
	topic.DraftRevision++
	publish("1")
	// Read back the persisted representation just as subsequent requests do.
	raw, err := json.Marshal(scope)
	if err != nil {
		t.Fatal(err)
	}
	raw = roundTripReleaseState(t, raw)
	var latest tenantState
	if err = json.Unmarshal(raw, &latest); err != nil {
		t.Fatal(err)
	}
	list := func(n int) (body, error) {
		rq := &request{tenant: &latest, r: httptest.NewRequest("GET", "/api/v1/topics/inventory/rules", nil)}
		c, svc, v, _, err := key.access(rq, &latest, topic.Code, "rule-services", n)
		if err != nil {
			return nil, err
		}
		return server.ruleList(rq, c, svc, []int{v.Version}, v.Version)
	}
	for _, number := range []int{1, 2} {
		response, err := list(number)
		if err != nil {
			t.Fatal(err)
		}
		items := response["items"].([]body)
		if len(items) != 1 || items[0]["sceneVersion"] != number || items[0]["name"] != fmt.Sprintf("Stock v%d", number) || response["topicVersion"] != number {
			t.Fatalf("wrong published rule or effective unit for v%d: %+v", number, response)
		}
	}
	service := latest.Resources["rule-services"][topic.Code]
	service.Disabled = true
	if _, err := list(1); err == nil {
		t.Fatal("disabled service served a pinned release")
	}
	service.Disabled = false
	for _, kind := range []string{"scenes", ruleConfigurations} {
		target := latest.Resources[kind][code].Versions[1]
		target.Retired = true
		if _, err := list(1); err == nil || asProblem(err).Code != "RELEASE_DEPENDENCY_UNAVAILABLE" {
			t.Fatalf("retired %s: %v", kind, err)
		}
		if _, err := list(2); err != nil {
			t.Fatalf("unrelated historical retirement disabled v2: %v", err)
		}
		target.Retired = false
	}
	latest.Resources[ruleConfigurations][code].Versions[1].RulePackage.Scripts[0].RuleIDs = []string{"changed"}
	if _, err := list(1); err == nil || asProblem(err).Code != "RELEASE_DEPENDENCY_UNAVAILABLE" {
		t.Fatalf("changed package hash: %v", err)
	}
}

func TestJSONDigestSurvivesPostgresNumberRepresentation(t *testing.T) {
	raw := json.RawMessage(`{"z":-0.0, "x":[1.230e2,9007199254740993123456]}`)
	fromDB := json.RawMessage(`{"x": [123.0, 9007199254740993123456], "z": 0.0}`)
	if jsonDigest(raw) != jsonDigest(fromDB) || jsonDigest(raw) == jsonDigest(json.RawMessage(`{"x":[123.0,9007199254740993123457],"z":0}`)) {
		t.Fatal("canonical JSON digest must preserve semantic numeric identity and significant digits")
	}
}

// When a test database is available, exercise the physical JSONB round trip.
// The temporary table is connection-local and disappears on rollback.
func roundTripReleaseState(t *testing.T, raw []byte) []byte {
	t.Helper()
	if dsn := os.Getenv("RULEHUB_TEST_DATABASE_URL"); dsn != "" {
		ctx := context.Background()
		conn, err := pgx.Connect(ctx, dsn)
		if err != nil {
			t.Fatal("could not connect to test PostgreSQL")
		}
		defer conn.Close(ctx)
		tx, err := conn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, err = tx.Exec(ctx, "CREATE TEMP TABLE manifest_roundtrip (state jsonb) ON COMMIT DROP"); err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(ctx, "INSERT INTO manifest_roundtrip VALUES ($1)", json.RawMessage(raw)); err != nil {
			t.Fatal(err)
		}
		if err = tx.QueryRow(ctx, "SELECT state FROM manifest_roundtrip").Scan(&raw); err != nil {
			t.Fatal(err)
		}
		return raw
	}
	var value any
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		t.Fatal(err)
	}
	reordered, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return reordered
}
