package platform

import (
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

func machineKeyFixture(t *testing.T) (*tenantState, *object, apiKey) {
	t.Helper()
	scope := newTenant("org", "组织", "formal", "owner", map[string]grant{
		"source":    {Organizations: []string{"one"}, Usable: []string{"amount"}, Readable: []string{"amount"}},
		"unrelated": {Readable: []string{"other"}},
	})
	makeObject := func(code string, n int, cfg any) *object {
		raw, err := json.Marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		return &object{Code: code, OwnerID: "owner", CurrentVersion: &n, Versions: map[int]*version{n: {Version: n, Config: raw}}}
	}
	unit := makeObject("metrics", 1, map[string]any{"name": "指标", "dataScope": map[string]any{"tableId": "source"}})
	scope.Resources["scenes"] = map[string]*object{unit.Code: unit}
	topic := makeObject("topic", 1, topicConfig{Sections: []section{{Code: "main", Scene: unit.Code, Version: 1}}})
	scope.Resources["topics"] = map[string]*object{topic.Code: topic}
	service := makeObject("facts", 1, serviceConfig{Topic: topic.Code, Version: 1})
	scope.Resources["conclusion-services"] = map[string]*object{service.Code: service}
	binding, err := provisionKeyCaller(&request{}, &scope, topic, keyTopicRequest{Code: topic.Code, Outputs: []serviceOutput{outputConclusions}}, "agent")
	if err != nil {
		t.Fatal(err)
	}
	return &scope, service, apiKey{ID: "key", Topics: map[string]string{topic.Code: scope.ID}, Bindings: map[string]keyBinding{topic.Code: binding}}
}

func TestKeySubjectAndHistoricalRelease(t *testing.T) {
	scope, service, key := machineKeyFixture(t)
	binding := key.Bindings["topic"]
	machine := scope.Callers[binding.CallerID]
	if machine == nil || len(machine.Data) != 1 || len(machine.Data["source"].Organizations) != 1 {
		t.Fatal("machine account must receive only the topic's data tables")
	}
	delete(scope.MemberGrants["owner"], "source")
	read := func(kind string, number int) (*caller, *version, error) {
		c, _, v, _, err := key.access(&request{}, scope, "topic", kind, number)
		return c, v, err
	}
	c, v, err := read("conclusion-services", 0)
	if err != nil || v.Version != 1 || c.Data["source"].Organizations[0] != "one" {
		t.Fatalf("independent account access: %v", err)
	}
	if _, _, err := read("rule-services", 0); asProblem(err).Code != "OUTPUT_NOT_SUBSCRIBED" {
		t.Fatalf("unexpected output: %v", err)
	}
	two := 2
	service.CurrentVersion = &two
	service.Versions[two] = &version{Version: two, Config: service.Versions[1].Config}
	if _, v, err := read("conclusion-services", 1); err != nil || v.Version != 1 {
		t.Fatalf("historical release: %v", err)
	}
	if _, v, err := read("conclusion-services", 0); err != nil || v.Version != 2 {
		t.Fatalf("latest release: %v", err)
	}
	machine.Services["conclusionService/facts"] = []int{1}
	if _, _, err := read("conclusion-services", 2); err == nil {
		t.Fatal("ignored principal's version subscription")
	}
	service.Versions[1].Retired = true
	if _, _, err := read("conclusion-services", 1); err == nil {
		t.Fatal("retired release was accessible")
	}
	service.Versions[1].Retired = false
	machine.Status = "disabled"
	if _, _, err := read("conclusion-services", 1); err == nil {
		t.Fatal("disabled principal was accessible")
	}
}

func TestKeyExpiryAndCursorVersion(t *testing.T) {
	now := time.Now()
	key := apiKey{ExpiresAt: &now}
	if key.active(now) || !key.active(now.Add(-time.Second)) {
		t.Fatal("key expiry boundary")
	}
	server := Server{cursorKey: make([]byte, 32)}
	cursor := server.makeCursor(cursorState{Version: 4, Kind: "data"})
	rq := &request{r: httptest.NewRequest("POST", "/example", strings.NewReader(`{"params":{},"page":{"cursor":"`+cursor+`"}}`)), w: httptest.NewRecorder()}
	rq.r.Header.Set("Content-Type", "application/json")
	n, err := server.topicReadVersion(rq, "data-services")
	if err != nil || n != 4 {
		t.Fatalf("unversioned continuation: %d %v", n, err)
	}
	var full body
	if err := rq.decode(&full); err != nil || !reflect.DeepEqual(full["params"], map[string]any{}) {
		t.Fatal("cursor inspection consumed or altered request body")
	}
}

func TestKeyDoesNotOpenVersionsPredatingGrant(t *testing.T) {
	scope, service, key := machineKeyFixture(t)
	binding := key.Bindings["topic"]
	binding.Services[outputConclusions] = keyService{Code: service.Code, FromVersion: 2}
	_, _, _, _, err := key.access(&request{}, scope, "topic", "conclusion-services", 1)
	if err == nil {
		t.Fatal("opened version predating grant")
	}
}

func TestLegacyKeyRemembersFirstAvailableOutput(t *testing.T) {
	scope, service, key := machineKeyFixture(t)
	key.Bindings["topic"] = keyBinding{Services: map[serviceOutput]keyService{}}
	first := 4
	service.CurrentVersion = &first
	service.Versions[4] = &version{Version: 4, Config: service.Versions[1].Config}
	// A previous rollback left a higher, pre-upgrade version in storage.
	service.Versions[7] = &version{Version: 7, Config: service.Versions[1].Config}
	service.Disabled = true
	check := func(n int, allowed bool) {
		t.Helper()
		_, _, _, _, err := key.access(&request{}, scope, "topic", "conclusion-services", n)
		if (err == nil) != allowed {
			t.Fatalf("version %d, expected accessible=%t, error=%v", n, allowed, err)
		}
	}
	check(4, false)
	remember := topicKeyBaselineRecorder(scope, "conclusion-services", service)
	remember()
	service.Disabled = false
	remember()
	check(4, true)
	check(1, false)
	check(7, false)

	next := 8
	service.CurrentVersion = &next
	service.Versions[next] = &version{Version: next, Config: service.Versions[4].Config}
	remember()
	raw, err := json.Marshal(scope)
	if err != nil {
		t.Fatal(err)
	}
	var reloaded tenantState
	if err = json.Unmarshal(roundTripReleaseState(t, raw), &reloaded); err != nil {
		t.Fatal(err)
	}
	scope = &reloaded
	check(0, true)
	check(4, true)
	check(8, true)
	check(1, false)
	check(7, false)
	scope.Resources["conclusion-services"][service.Code].Disabled = true
	check(4, false)
}

func TestDiscoveryResolvesPublishedFollowingTopic(t *testing.T) {
	scope, service, _ := machineKeyFixture(t)
	topic := scope.Resources["topics"]["topic"]
	release := service.Versions[1]
	release.Config = json.RawMessage(`{"topicCode":"topic","topicFollowCurrent":true}`)
	var err error
	release.Manifest, err = buildReleaseManifest(scope, references("conclusion-services", release.Config))
	if err != nil {
		t.Fatal(err)
	}
	if _, found, _ := currentTopicService(scope, topic, "conclusion-services"); found != release {
		t.Fatal("newly published service disappeared from discovery")
	}
	two := 2
	topic.CurrentVersion = &two
	topic.Versions[two] = &version{Version: two, Config: topic.Versions[1].Config}
	if _, found, _ := currentTopicService(scope, topic, "conclusion-services"); found != nil {
		t.Fatal("discovery advertised a service frozen on the old topic")
	}
	// Services published before manifests existed preserve their follow-current behavior.
	release.Manifest = nil
	if _, found, _ := currentTopicService(scope, topic, "conclusion-services"); found != release {
		t.Fatal("legacy follow-current discovery lost its topic")
	}
}

func TestOpenAPICompactDateAndEpochTypes(t *testing.T) {
	params := parameterObject([]body{
		{"name": "day", "type": "date", "inputFormat": "YYYYMMDD"},
		{"name": "epoch", "type": "timestamp", "inputFormat": "epochSeconds"},
	})
	properties := params["properties"].(body)
	if properties["day"].(body)["type"] != "string" || !reflect.DeepEqual(properties["epoch"].(body)["type"], []string{"integer", "string"}) {
		t.Fatalf("incorrect date parameter schemas: %+v", properties)
	}
	if _, ok := parseSearchDate(json.Number("20261201"), "20060102"); ok {
		t.Fatal("a compact date number must be rejected by the decoder")
	}
	if day, ok := parseSearchDate("20261201", "20060102"); !ok || day != "2026-12-01" {
		t.Fatal("compact date strings must be accepted")
	}
}
