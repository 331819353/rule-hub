package platform

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"rulehub/internal/engine"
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

func followedField(alias, kind string) engine.Field {
	return engine.Field{ID: "fld_" + alias, Alias: alias, ColumnName: alias, Type: kind}
}

// followedReleaseFixture prepares an analysis unit whose rule configuration
// follows the current release and already published a package for one dataset.
// The target version may point the dataset at another table and add datasets.
func followedReleaseFixture(t *testing.T, oldFields, newFields []engine.Field, planFields []planField, targetDatasets string) (*Server, *request, *object, *version) {
	t.Helper()
	registration := func(id string, fields []engine.Field) resultRegistration {
		return resultRegistration{Table: engine.Table{ID: id, SourceID: "src", Name: id, Kind: "table", Fields: fields}}
	}
	unit := func(datasets string) json.RawMessage {
		return json.RawMessage(`{"name":"达成","datasets":` + datasets + `}`)
	}
	old := `[{"datasetId":"ds_trend","name":"产业利润趋势","sourceId":"src","tableId":"tbl_old"}]`
	current := 1
	rules := json.RawMessage(`{"name":"达成","analysisUnitCode":"sales","analysisUnitFollowCurrent":true,` +
		`"agentLogicRules":[{"ruleId":"logic_1","name":"首亏","type":"other","enabled":true,"instruction":"按 yl_sj 判断亏损"}]}`)
	packageScripts := []publishedRuleScript{{packageSource: packageSource{DatasetID: "ds_trend"}, Plan: &datasetExecutionPlan{DatasetID: "ds_trend", Fields: planFields}}}
	tenant := &tenantState{
		Sources: map[string]sourceRegistration{"src": {ID: "src"}},
		ResultRegistrations: map[string]resultRegistration{
			"tbl_old": registration("tbl_old", oldFields),
			"tbl_new": registration("tbl_new", newFields),
		},
		Resources: map[string]map[string]*object{
			"scenes": {"sales": {Code: "sales", CurrentVersion: &current, Versions: map[int]*version{1: {Version: 1, Config: unit(old)}}}},
			ruleConfigurations: {"sales": {Code: "sales", CurrentVersion: &current, Versions: map[int]*version{1: {
				Version: 1, Config: rules, RulePackage: &publishedRulePackage{Contract: plannedPackageContract, Scripts: packageScripts},
			}}}},
		},
	}
	target := &version{Version: 2, Config: unit(targetDatasets)}
	rq := &request{tenant: tenant, account: session{user: "admin"}, r: httptest.NewRequest(http.MethodGet, "/", nil), w: httptest.NewRecorder()}
	return &Server{}, rq, tenant.Resources["scenes"]["sales"], target
}

func followedImpact(t *testing.T, s *Server, rq *request, unit *object, target *version) releaseImpact {
	t.Helper()
	affected := s.releaseImpact(rq, "scenes", unit, target)
	if len(affected) != 1 {
		t.Fatalf("the following rule configuration must be listed: %+v", affected)
	}
	return affected[0]
}

// Changing datasets, fields or field types never blocks the unit release: reads
// keep checking the published plan, so the notice only asks for a new release.
func TestFollowedRuleFieldChangesWarnInsteadOfBlocking(t *testing.T) {
	old := []engine.Field{followedField("bz1", "string"), followedField("yl_sj", "decimal"), followedField("cunit", "string")}
	next := []engine.Field{followedField("bz1", "integer"), followedField("cunit", "string")}
	plan := []planField{{ID: "fld_bz1", Alias: "bz1", Type: "string"}, {ID: "fld_yl_sj", Alias: "yl_sj", Type: "decimal"}}
	s, rq, unit, target := followedReleaseFixture(t, old, next, plan,
		`[{"datasetId":"ds_trend","name":"产业利润趋势","sourceId":"src","tableId":"tbl_new"}]`)
	impact := followedImpact(t, s, rq, unit, target)
	if !strings.Contains(impact.Warning, "数据集「产业利润趋势」缺少已发布规则使用的字段 yl_sj") {
		t.Fatalf("the missing field must be named: %s", impact.Warning)
	}
	if !strings.Contains(impact.Warning, "字段类型已变化 bz1（文本→整数）") {
		t.Fatalf("the retype must be reported as a type change: %s", impact.Warning)
	}
	if strings.Contains(impact.Warning, "缺少已发布规则使用的字段 bz1") {
		t.Fatalf("a retype must not be reported as a missing field: %s", impact.Warning)
	}
	if notices := releaseNotices([]releaseImpact{impact}); len(notices) != 1 {
		t.Fatalf("the release response must carry the notice: %+v", notices)
	}
}

// A downstream configuration that is no longer valid under the target version
// only produces a notice: publishing and switching must stay possible.
func TestFollowedReleaseNeverBlocks(t *testing.T) {
	fields := []engine.Field{followedField("yl_sj", "decimal")}
	plan := []planField{{ID: "fld_yl_sj", Alias: "yl_sj", Type: "decimal"}}
	s, rq, unit, target := followedReleaseFixture(t, fields, fields, plan,
		`[{"datasetId":"ds_trend","name":"产业利润趋势","sourceId":"src","tableId":"tbl_missing"}]`)
	if warning := followedImpact(t, s, rq, unit, target).Warning; !strings.Contains(warning, "请选择当前数据源下已登记的表") {
		t.Fatalf("an unresolvable target table must only warn the downstream release: %s", warning)
	}
}

// Only what the published plan really reads matters: columns it never touches
// may change without asking for a new rule release.
func TestFollowedRulePackageIgnoresUnusedColumnChanges(t *testing.T) {
	old := []engine.Field{followedField("bz1", "string"), followedField("yl_sj", "decimal")}
	next := []engine.Field{followedField("bz1", "integer"), followedField("yl_sj", "decimal")}
	plan := []planField{{ID: "fld_yl_sj", Alias: "yl_sj", Type: "decimal"}}
	s, rq, unit, target := followedReleaseFixture(t, old, next, plan,
		`[{"datasetId":"ds_trend","name":"产业利润趋势","sourceId":"src","tableId":"tbl_new"}]`)
	if impact := followedImpact(t, s, rq, unit, target); impact.Warning != "" {
		t.Fatalf("an unused column change needs no new rule release: %s", impact.Warning)
	}

	same := []engine.Field{followedField("bz1", "string"), followedField("yl_sj", "decimal")}
	s, rq, unit, target = followedReleaseFixture(t, same, same,
		[]planField{{ID: "fld_bz1", Alias: "bz1", Type: "string"}, {ID: "fld_yl_sj", Alias: "yl_sj", Type: "decimal"}},
		`[{"datasetId":"ds_trend","name":"产业利润趋势","sourceId":"src","tableId":"tbl_new"}]`)
	if impact := followedImpact(t, s, rq, unit, target); impact.Warning != "" {
		t.Fatalf("identical columns need no new rule release: %s", impact.Warning)
	}
}

// A dataset the target version adds has no published script, and a dataset it
// removes can no longer be read. Both only require a new rule release.
func TestFollowedRuleDatasetChangesWarnInsteadOfBlocking(t *testing.T) {
	fields := []engine.Field{followedField("yl_sj", "decimal")}
	plan := []planField{{ID: "fld_yl_sj", Alias: "yl_sj", Type: "decimal"}}
	s, rq, unit, target := followedReleaseFixture(t, fields, fields, plan,
		`[{"datasetId":"ds_trend","name":"产业利润趋势","sourceId":"src","tableId":"tbl_old"},{"datasetId":"ds_added","name":"新增数据集","sourceId":"src","tableId":"tbl_old"}]`)
	if warning := followedImpact(t, s, rq, unit, target).Warning; !strings.Contains(warning, "数据集「新增数据集」没有已发布的加工脚本") {
		t.Fatalf("an added dataset must ask for a new rule release: %s", warning)
	}

	s, rq, unit, target = followedReleaseFixture(t, fields, fields, plan, `[{"datasetId":"ds_other","name":"其他数据集","sourceId":"src","tableId":"tbl_old"}]`)
	if warning := followedImpact(t, s, rq, unit, target).Warning; !strings.Contains(warning, "数据集「产业利润趋势」在目标版本中不可用") {
		t.Fatalf("a removed dataset must ask for a new rule release: %s", warning)
	}
}
