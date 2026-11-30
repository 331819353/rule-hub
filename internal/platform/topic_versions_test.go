package platform

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestTopicPinsLatestUnitOnlyAtPublish(t *testing.T) {
	raw := json.RawMessage(`{"name":"工单看板","sections":[
		{"sectionCode":"latest","title":"最新统计","sceneCode":"daily","sceneVersion":0},
		{"sectionCode":"fixed","title":"历史统计","sceneCode":"daily","sceneVersion":1}
	]}`)
	const unitCode = "daily"
	unitConfig := json.RawMessage(`{"name":"每日工单量"}`)
	current := 2
	unit := &object{Code: unitCode, CurrentVersion: &current, Versions: map[int]*version{
		1: {Version: 1, Config: unitConfig}, 2: {Version: 2, Config: unitConfig}, 3: {Version: 3, Config: unitConfig},
	}}
	topic := &object{Code: "tickets", DraftRevision: 1, Config: raw, Versions: map[int]*version{}, Publications: map[string]publication{}}
	tenant := &tenantState{Members: map[string]string{"admin": "tenant_admin"}, Resources: map[string]map[string]*object{
		"scenes": {unitCode: unit}, "topics": {topic.Code: topic},
	}}
	req := httptest.NewRequest(http.MethodPost, "/topics/tickets/publish",
		strings.NewReader(`{"draftRevision":1,"expectedCurrentVersion":null}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", "publish-topic")
	rq := &request{r: req, w: httptest.NewRecorder(), tenant: tenant, account: session{user: "admin"}}
	if _, _, err := (&Server{}).publish(rq, "topics", topic); err != nil {
		t.Fatal(err)
	}

	current = 3
	draft, err := configDecode[topicConfig](topic.Config)
	if err != nil || draft.Sections[0].Version != 0 {
		t.Fatalf("draft must retain its latest choice: %s (%v)", topic.Config, err)
	}
	if err := draft.pinUnitVersions(tenant); err != nil || draft.Sections[0].Version != 3 || draft.Sections[1].Version != 1 {
		t.Fatalf("draft did not resolve to the current and fixed versions: %+v (%v)", draft.Sections, err)
	}
	published, err := configDecode[topicConfig](topic.Versions[1].Config)
	if err != nil || published.Sections[0].Version != 2 || published.Sections[1].Version != 1 {
		t.Fatalf("publication did not retain resolved versions: %s (%v)", topic.Versions[1].Config, err)
	}
}

func TestTopicEffectPreviewResolvesPublishedSnapshot(t *testing.T) {
	draft := json.RawMessage(`{"name":"经营分析","designMarkdown":"草稿思路","sections":[{"sectionCode":"unit","title":"经营","sceneCode":"sales","sceneVersion":0}]}`)
	released := json.RawMessage(`{"name":"经营分析","designMarkdown":"发布思路","sections":[{"sectionCode":"unit","title":"经营","sceneCode":"sales","sceneVersion":1}]}`)
	current, old, retired := 2, 1, 3
	tenant := &tenantState{Members: map[string]string{"admin": "tenant_admin"}, Resources: map[string]map[string]*object{
		"scenes": {"sales": {Code: "sales", CurrentVersion: &current, Versions: map[int]*version{
			1: {Version: 1, Config: json.RawMessage(`{"name":"经营统计"}`)},
			2: {Version: 2, Config: json.RawMessage(`{"name":"经营统计"}`)},
		}}},
		"topics": {"operations": {Code: "operations", DraftRevision: 7, Config: draft, Versions: map[int]*version{
			1: {Version: 1, Config: released}, 3: {Version: 3, Config: released, Retired: true},
		}}},
	}}
	rq := &request{tenant: tenant, account: session{user: "admin"}}
	s := &Server{}
	for _, test := range []struct {
		name    string
		code    string
		input   topicEffectInput
		design  string
		unit    int
		problem string
	}{
		{name: "published", code: "operations", input: topicEffectInput{Version: &old}, design: "发布思路", unit: 1},
		{name: "draft", code: "operations", input: topicEffectInput{DraftRevision: 7}, design: "草稿思路", unit: 2},
		{name: "mixed", code: "operations", input: topicEffectInput{Version: &old, Config: draft}, problem: "INVALID_REQUEST"},
		{name: "retired", code: "operations", input: topicEffectInput{Version: &retired}, problem: "RESOURCE_NOT_FOUND"},
		{name: "unsaved", input: topicEffectInput{Version: &old}, problem: "INVALID_REQUEST"},
	} {
		t.Run(test.name, func(t *testing.T) {
			result, err := s.resolveEffectTopic(rq, test.code, test.input)
			if test.problem != "" {
				if err == nil || asProblem(err).Code != test.problem {
					t.Fatalf("expected %s, got %v", test.problem, err)
				}
			} else if err != nil || result.DesignMarkdown != test.design || len(result.Sections) != 1 || result.Sections[0].Version != test.unit {
				t.Fatalf("resolved the wrong preview inputs: %+v (%v)", result, err)
			}
		})
	}
}

func TestExplicitFollowPolicySurvivesPublication(t *testing.T) {
	unitCurrent, ruleCurrent := 1, 1
	first := json.RawMessage(`{"name":"营业统计","analysisMarkdown":"第一版设计"}`)
	second := json.RawMessage(`{"name":"营业统计","analysisMarkdown":"第二版设计"}`)
	unit := &object{Code: "sales", CurrentVersion: &unitCurrent, Versions: map[int]*version{
		1: {Version: 1, Config: first}, 2: {Version: 2, Config: second},
	}}
	following, err := mergeRuleConfiguration("sales", 1, first, json.RawMessage(`{"analysisUnitFollowCurrent":true}`))
	if err != nil {
		t.Fatal(err)
	}
	fixed, err := mergeRuleConfiguration("sales", 1, first, first)
	if err != nil {
		t.Fatal(err)
	}
	rules := &object{Code: unit.Code, CurrentVersion: &ruleCurrent, Config: following, DraftRevision: 8, Versions: map[int]*version{
		1: {Version: 1, Config: fixed}, 2: {Version: 2, Config: following},
	}}
	draft := json.RawMessage(`{"name":"经营主题","sections":[
		{"sectionCode":"live","title":"当前","sceneCode":"sales","sceneVersion":0,"ruleConfiguration":true,"followCurrent":true},
		{"sectionCode":"fixed","title":"指定","sceneCode":"sales","sceneVersion":1,"ruleConfiguration":true}
	]}`)
	topic := &object{Code: "operations", Config: draft, DraftRevision: 5, Versions: map[int]*version{}, Publications: map[string]publication{}}
	tenant := &tenantState{Members: map[string]string{"admin": "tenant_admin"}, Resources: map[string]map[string]*object{
		"scenes": {unit.Code: unit}, ruleConfigurations: {rules.Code: rules}, "topics": {topic.Code: topic},
	}}
	req := httptest.NewRequest(http.MethodPost, "/topics/operations/publish", strings.NewReader(`{"draftRevision":5,"expectedCurrentVersion":null}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", "explicit-follow")
	rq := &request{r: req, w: httptest.NewRecorder(), tenant: tenant, account: session{user: "admin"}}
	if _, _, err := (&Server{}).publish(rq, "topics", topic); err != nil {
		t.Fatal(err)
	}

	unitCurrent, ruleCurrent = 2, 2
	published, err := configDecode[topicConfig](topic.Versions[1].Config)
	if err != nil || !published.Sections[0].FollowCurrent {
		t.Fatalf("publication lost the follow policy: %s (%v)", topic.Versions[1].Config, err)
	}
	live := published.Sections[0].reference().snapshot(tenant)
	pinned := published.Sections[1].reference().snapshot(tenant)
	if live == nil || live.Version != 2 || ruleUnitBinding(live.Config).Version != 2 ||
		pinned == nil || pinned.Version != 1 || ruleUnitBinding(pinned.Config).Version != 1 {
		t.Fatalf("unexpected effective snapshots: %+v / %+v", live, pinned)
	}
	if topic.DraftRevision != 5 || string(topic.Config) != string(draft) ||
		rules.DraftRevision != 8 || string(rules.Config) != string(following) {
		t.Fatal("automatic following must not change either saved draft")
	}
}
