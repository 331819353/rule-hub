package platform

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSwitchingTopicDoesNotReusePublishedVersionNumbers(t *testing.T) {
	const code = "operations"
	first := json.RawMessage(`{"name":"经营分析","sections":[{"sectionCode":"summary","title":"经营汇总","sceneCode":"sales","sceneVersion":1}]}`)
	second := json.RawMessage(`{"name":"经营分析第二版","sections":[{"sectionCode":"summary","title":"经营汇总","sceneCode":"sales","sceneVersion":1}]}`)
	draft := json.RawMessage(`{"name":"未发布的经营分析","sections":[{"sectionCode":"summary","title":"经营汇总","sceneCode":"sales","sceneVersion":1}]}`)
	current, unitVersion := 2, 1
	topic := &object{Code: code, Config: draft, DraftRevision: 4, CurrentVersion: &current, Publications: map[string]publication{}, Versions: map[int]*version{
		1: {Version: 1, Config: first}, 2: {Version: 2, Config: second}, 3: {Version: 3, Retired: true},
	}}
	tenant := &tenantState{Members: map[string]string{"admin": "tenant_admin"}, Resources: map[string]map[string]*object{
		"topics": {code: topic},
		"scenes": {"sales": {Code: "sales", CurrentVersion: &unitVersion, Versions: map[int]*version{1: {
			Version: 1, Config: json.RawMessage(`{"name":"销售数据"}`),
		}}}},
	}}
	post := func(payload string) *request {
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(payload))
		r.Header.Set("Content-Type", "application/json")
		return &request{r: r, w: httptest.NewRecorder(), tenant: tenant, account: session{user: "admin"}}
	}
	s := &Server{}
	rq := post(`{"expectedCurrentVersion":2,"expectedDraftRevision":3}`)
	if _, _, err := s.versions(rq, "topics", topic, []string{"1", "switch"}); err == nil || asProblem(err).Code != "DRAFT_CONFLICT" {
		t.Fatalf("switching with a stale draft revision should fail: %v", err)
	}
	rq = post(`{"expectedCurrentVersion":2,"expectedDraftRevision":4}`)
	if _, _, err := s.versions(rq, "topics", topic, []string{"1", "switch"}); err != nil {
		t.Fatal(err)
	}
	if *topic.CurrentVersion != 1 || topic.DraftRevision != 5 || string(topic.Config) != string(first) {
		t.Fatalf("version switch must reset the draft to the chosen version: %+v", topic)
	}
	if len(topic.DraftBackups) != 1 || string(topic.DraftBackups[0].Config) != string(draft) || topic.DraftBackups[0].BaseVersion != 2 {
		t.Fatalf("version switch must back up the previous draft: %+v", topic.DraftBackups)
	}

	rq = post(`{"draftRevision":5,"expectedCurrentVersion":1}`)
	rq.r.Header.Set("Idempotency-Key", "publish-after-switch")
	if _, _, err := s.publish(rq, "topics", topic); err != nil {
		t.Fatal(err)
	}
	if *topic.CurrentVersion != 4 || string(topic.Versions[2].Config) != string(second) || !topic.Versions[3].Retired {
		t.Fatalf("publication must allocate a new number and keep existing releases: %+v", topic.Versions)
	}
}
