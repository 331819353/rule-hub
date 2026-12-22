package platform

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"
)

// TestListPublishedVersions 确认批量读取与逐个读取版本的内容一致，并排除无权访问、
// 已删除、未发布的资源和已下线的版本，停用的资源保留并标明。
func TestListPublishedVersions(t *testing.T) {
	config := json.RawMessage(`{"name":"工单量"}`)
	one, two := 1, 2
	unit := func(code, owner string, current *int) *object {
		return &object{Code: code, OwnerID: owner, CurrentVersion: current, Versions: map[int]*version{
			1: {Version: 1, Config: config}, 2: {Version: 2, Config: config}, 3: {Version: 3, Config: config, Retired: true},
		}}
	}
	disabled := unit("b_disabled", "me", &one)
	disabled.Disabled = true
	deleted := unit("deleted", "me", &one)
	now := time.Now()
	deleted.DeletedAt = &now
	units := map[string]*object{
		"a_mine": unit("a_mine", "me", &two), "b_disabled": disabled, "deleted": deleted,
		"draft": unit("draft", "me", nil), "other": unit("other", "someone", &one),
	}
	tenant := &tenantState{Resources: map[string]map[string]*object{"scenes": units}}
	s := &Server{}
	// call 以普通成员身份走真实路由，返回版本条目。
	call := func(url string, parts ...string) []body {
		t.Helper()
		rq := &request{r: httptest.NewRequest(http.MethodGet, url, nil), w: httptest.NewRecorder(), tenant: tenant,
			account: session{user: "me"}, ownerMode: true}
		result, status, err := s.resources(rq, parts)
		if err != nil || status != http.StatusOK {
			t.Fatal(status, err)
		}
		return result.(body)["items"].([]body)
	}

	items := call("/scenes?view=versions", "scenes")
	type row struct {
		code, status string
		version      int
		disabled     bool
	}
	got := []row{}
	for _, item := range items {
		got = append(got, row{item["code"].(string), item["status"].(string), item["version"].(int), item["disabled"].(bool)})
	}
	want := []row{{"a_mine", "current", 2, false}, {"a_mine", "historical", 1, false},
		{"b_disabled", "historical", 2, true}, {"b_disabled", "current", 1, true}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("unexpected versions: %+v", got)
	}

	single := []body{}
	for _, item := range call("/scenes/a_mine/versions", "scenes", "a_mine", "versions") {
		if item["status"] != "retired" {
			single = append(single, item)
		}
	}
	for i, item := range items[:2] {
		if item["kind"] != "scenes" {
			t.Fatalf("missing kind: %+v", item)
		}
		delete(item, "kind")
		delete(item, "disabled")
		if !reflect.DeepEqual(item, single[i]) {
			t.Fatalf("batch and single views differ:\n%+v\n%+v", item, single[i])
		}
	}
}
