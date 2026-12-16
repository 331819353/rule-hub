package platform

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"
	"time"
)

// TestTopicUnitRuleAvailabilityRefresh 验证启停单元或规则时，即使版本号未变，
// 主题页也能通过发布状态修订感知候选列表的变化。
func TestTopicUnitRuleAvailabilityRefresh(t *testing.T) {
	n := 1
	unit := &object{Code: "cost", Config: json.RawMessage(`{"name":"费用"}`), CurrentVersion: &n}
	rule := &object{Code: "invoice", Config: json.RawMessage(`{"name":"账单","analysisUnitCode":"cost","analysisUnitVersion":1}`), CurrentVersion: &n}
	tenant := &tenantState{Members: map[string]string{"admin": "tenant_admin"}, Resources: map[string]map[string]*object{
		"scenes": {unit.Code: unit}, ruleConfigurations: {rule.Code: rule},
	}}
	rq := &request{tenant: tenant, account: session{user: "admin"}, r: httptest.NewRequest(http.MethodPost, "/", nil)}
	for kind, item := range map[string]*object{"scenes": unit, ruleConfigurations: rule} {
		item.Versions = map[int]*version{n: {Version: n, Config: item.Config}}
		for _, action := range []string{"disable", "enable"} {
			before := tenant.ReleaseRevision
			_, status, err := (&Server{}).resources(rq, []string{kind, item.Code, action})
			if err != nil || status != http.StatusOK || item.Disabled != (action == "disable") || tenant.ReleaseRevision != before+1 {
				t.Fatalf("%s %s: status %d, revision %d, error %v", kind, action, status, tenant.ReleaseRevision, err)
			}
		}
	}
}

// TestRuleUnitOccupancy 检查自定义编码、改绑期间的双向占用以及软删除释放。
// 只使用资源元数据验证约束，不读取或创建业务数据源。
func TestRuleUnitOccupancy(t *testing.T) {
	current := 2
	rule := &object{Code: "billing", CurrentVersion: &current, Disabled: true,
		Config: json.RawMessage(`{"analysisUnitCode":"new"}`), Versions: map[int]*version{
			1: {Version: 1, Config: json.RawMessage(`{"analysisUnitCode":"previous"}`)},
			2: {Version: 2, Config: json.RawMessage(`{"analysisUnitCode":"live"}`)},
		}}
	tenant := &tenantState{Resources: map[string]map[string]*object{ruleConfigurations: {rule.Code: rule}}}
	for _, code := range []string{"new", "live"} {
		if err := checkRuleUnitAvailable(tenant, "another", code); err == nil || asProblem(err).Code != "ANALYSIS_UNIT_ALREADY_BOUND" {
			t.Fatalf("second configuration accepted for %s: %v", code, err)
		}
		if err := checkRuleUnitAvailable(tenant, "billing", code); err != nil {
			t.Fatal(err)
		}
	}
	if err := checkRuleUnitAvailable(tenant, "another", "previous"); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	rule.DeletedAt = &now
	if err := checkRuleUnitAvailable(tenant, "another", "live"); err != nil {
		t.Fatal(err)
	}
}

// TestTopicUnitRuleResolution 验证多单元主题按已发布的真实绑定执行。单元与规则
// 编码、版本号都不同，改绑中的草稿不能影响已发布的规则或旧主题。
func TestTopicUnitRuleResolution(t *testing.T) {
	current, ruleVersion := 1, 3
	raw := json.RawMessage(`{"name":"业务分析","sections":[{"sectionCode":"a","title":"费用","sceneCode":"cost","sceneVersion":0},{"sectionCode":"b","title":"数量","sceneCode":"qty","sceneVersion":1}]}`)
	config := json.RawMessage(`{"name":"费用","analysisUnitCode":"cost","analysisUnitVersion":1}`)
	rule := &object{Code: "invoice", CurrentVersion: &ruleVersion, Config: json.RawMessage(`{"analysisUnitCode":"qty"}`),
		Versions: map[int]*version{3: {Version: 3, Config: config}, 4: {Version: 4, Config: config}}}
	tenant := &tenantState{Members: map[string]string{"admin": "tenant_admin"}, Resources: map[string]map[string]*object{
		"scenes": {
			"cost": {Code: "cost", CurrentVersion: &current, Versions: map[int]*version{1: {Version: 1, Config: json.RawMessage(`{"name":"费用"}`)}}},
			"qty":  {Code: "qty", CurrentVersion: &current, Versions: map[int]*version{1: {Version: 1, Config: json.RawMessage(`{"name":"数量"}`)}}},
		},
		ruleConfigurations: {rule.Code: rule},
	}}
	rq := &request{tenant: tenant, account: session{user: "admin"}}
	topic, err := configDecode[topicConfig](raw)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := topic.releaseConfig(tenant, raw)
	if err != nil {
		t.Fatal(err)
	}
	want := []reference{{"scenes", "cost", 1}, {ruleConfigurations, "invoice", 3}, {"scenes", "qty", 1}}
	if got := references("topics", snapshot); !reflect.DeepEqual(got, want) {
		t.Fatalf("wrong release dependencies: %+v", got)
	}
	if err := (&Server{}).configShape("topics", snapshot); err == nil {
		t.Fatal("server-only binding accepted from client")
	}
	restored, err := topicDraftConfig(snapshot)
	if err != nil || len(references("topics", restored)) != 2 {
		t.Fatalf("restored draft must keep only unit references: %s, %v", restored, err)
	}
	// 两次读取的章节比较方式与预览返回前的权限复核一致。
	first, _ := configDecode[topicConfig](snapshot)
	second, _ := configDecode[topicConfig](snapshot)
	if !slices.Equal(first.Sections, second.Sections) {
		t.Fatal("unchanged rule binding should pass preview recheck")
	}
	second.Sections[0].BoundRule.Version++
	if slices.Equal(first.Sections, second.Sections) {
		t.Fatal("rule version changes must invalidate the preview")
	}
	ruleVersion = 4
	for _, tc := range []struct {
		data  json.RawMessage
		draft bool
		ref   reference
	}{
		{snapshot, false, want[1]},
		{raw, false, want[0]},
		{restored, true, reference{ruleConfigurations, "invoice", 4}},
	} {
		read, err := configDecode[topicConfig](tc.data)
		if err != nil {
			t.Fatal(err)
		}
		if err := read.preparePreviewUnits(rq, tc.draft); err != nil || read.Sections[0].reference() != tc.ref {
			t.Fatalf("unexpected preview binding: %+v, %v", read.Sections, err)
		}
	}
}

// TestTopicUnitRuleConflicts 防止规则与单元版本错配或历史重复绑定时静默降级为计数。
func TestTopicUnitRuleConflicts(t *testing.T) {
	n := 1
	config := json.RawMessage(`{"analysisUnitCode":"cost","analysisUnitVersion":1}`)
	rule := &object{Code: "invoice", CurrentVersion: &n, Config: config, Versions: map[int]*version{1: {Version: 1, Config: config}}}
	tenant := &tenantState{Resources: map[string]map[string]*object{ruleConfigurations: {rule.Code: rule}}}
	topic := topicConfig{Sections: []section{{Code: "a", Scene: "cost", Version: 2}}}
	if _, err := topic.bindUnitRules(tenant); err == nil || asProblem(err).Details["sectionCode"] != "a" {
		t.Fatalf("missing version error: %v", err)
	}
	topic.Sections[0].Version = 1
	other := *rule
	other.Code = "alternate"
	tenant.Resources[ruleConfigurations][other.Code] = &other
	if _, err := topic.bindUnitRules(tenant); err == nil {
		t.Fatal("ambiguous rule must not be selected")
	}
	topic.Sections[0] = section{Scene: rule.Code, Version: 1, RuleConfiguration: true}
	if changed, err := topic.bindUnitRules(tenant); err != nil || changed {
		t.Fatalf("legacy direct reference must remain unchanged: %v", err)
	}
}
