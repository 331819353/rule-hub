package platform

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestTopicVersionsFollowLatestUnits 确认主题的内部版本不固定单元：草稿中指定过的版本也改为跟随最新版本，草稿本身不改动。
func TestTopicVersionsFollowLatestUnits(t *testing.T) {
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
	if string(topic.Config) != string(raw) {
		t.Fatalf("publishing must not change the draft: %s", topic.Config)
	}
	published, err := configDecode[topicConfig](topic.Versions[1].Config)
	if err != nil || len(published.Sections) != 2 {
		t.Fatal(published, err)
	}
	for _, unit := range published.Sections {
		if live := unit.reference().snapshot(tenant); !unit.FollowCurrent || live == nil || live.Version != 3 {
			t.Fatalf("a topic version must follow the latest unit: %+v %+v", unit, live)
		}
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
		{name: "published", code: "operations", input: topicEffectInput{Version: &old}, design: "发布思路", unit: 2},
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
