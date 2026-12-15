package platform

import (
	"encoding/json"
	"testing"

	"rulehub/internal/dbconnection"
	"rulehub/internal/engine"
)

// TestOracleTrialEligibility 修改规则、过滤条件、真实表或读取权限，都必须退出试点。
// 输入只构造授权和配置元数据，结果计算另由既有共享 Oracle 验收。
func TestOracleTrialEligibility(t *testing.T) {
	var definitions map[string][]engine.AgentRule
	if err := json.Unmarshal(pilotDefinitions, &definitions); err != nil {
		t.Fatal(err)
	}
	for profile, rules := range definitions {
		unit := engine.Config{AgentLogicRules: rules[:len(rules)-1], AgentStyleRules: rules[len(rules)-1:]}
		cfg := dbconnection.Config{Host: "mock-oracle", Port: 1521, ConnectorType: "oracle", Database: "FREEPDB1", Username: "MOCK_APP"}
		scope := newTenant("trial", "试算", "formal", "owner", map[string]grant{})
		scope.Sources = map[string]sourceRegistration{"src": {ID: "src", OwnerID: "owner", Connection: &cfg}}
		scope.ResultRegistrations = map[string]resultRegistration{}
		rq := &request{ownerMode: true, tenant: &scope, account: session{user: "owner"}}
		for id, table := range dbconnection.OraclePilotTables(profile) {
			unit.Datasets = append(unit.Datasets, engine.Dataset{DatasetID: id, TableID: id, SourceID: "src"})
			scope.ResultRegistrations[id] = resultRegistration{Table: engine.Table{ID: id, SourceID: "src", Fields: []engine.Field{{ID: "a"}}}, Relation: dbconnection.ResultTable{Relation: dbconnection.Relation{Schema: "MOCK_APP", Table: table}, Columns: []dbconnection.ResultColumn{{Name: "A"}}}}
		}
		// 与实际传输保持相同的配置白名单，避免额外字段掩盖试点判定。
		raw, err := json.Marshal(body{"datasets": unit.Datasets, "agentLogicRules": unit.AgentLogicRules, "agentStyleRules": unit.AgentStyleRules})
		if err != nil || oraclePilotProfile(raw, unit) != profile {
			t.Fatalf("unrecognized %s", profile)
		}
		if _, _, ok := oraclePilotBindings(rq, unit, profile); !ok {
			t.Fatal("fully visible pilot denied")
		}
		original := unit.AgentLogicRules[0].Instruction
		unit.AgentLogicRules[0].Instruction += "修改"
		if oraclePilotProfile(raw, unit) != "" {
			t.Fatal("changed requirements accepted")
		}
		unit.AgentLogicRules[0].Instruction = original
		unit.Datasets[0].Filter = &engine.Condition{}
		changed, _ := json.Marshal(body{"datasets": unit.Datasets})
		if oraclePilotProfile(changed, unit) != "" {
			t.Fatal("filter bypassed")
		}
		unit.Datasets[0].Filter = nil
		id := unit.Datasets[0].TableID
		scope.MemberGrants["owner"] = map[string]grant{id: {Usable: []string{"a"}}}
		if _, _, ok := oraclePilotBindings(rq, unit, profile); ok {
			t.Fatal("partial grant accepted")
		}
		delete(scope.MemberGrants["owner"], id)
		entry := scope.ResultRegistrations[id]
		entry.Relation.Table = "OTHER"
		scope.ResultRegistrations[id] = entry
		if _, _, ok := oraclePilotBindings(rq, unit, profile); ok {
			t.Fatal("wrong table accepted")
		}
	}
}

// TestRuleReviewFollowCurrent 同一规则跟随新单元时要求重新确认，固定清单仍可读取旧单元。
func TestRuleReviewFollowCurrent(t *testing.T) {
	n := 1
	u := &object{Code: "unit", CurrentVersion: &n, Versions: map[int]*version{
		1: {Version: 1, Config: json.RawMessage(`{"name":"一"}`)}, 2: {Version: 2, Config: json.RawMessage(`{"name":"二"}`)}}}
	raw, err := mergeRuleConfiguration("unit", 1, u.Versions[1].Config, json.RawMessage(`{"analysisUnitFollowCurrent":true}`))
	if err != nil {
		t.Fatal(err)
	}
	r := &version{Version: 1, Config: raw, RuleReview: &ruleReview{UnitVersion: 1}}
	state := &tenantState{Resources: map[string]map[string]*object{"scenes": {"unit": u}, ruleConfigurations: {"rule": {Code: "rule", Versions: map[int]*version{1: r}}}}}
	ref := reference{ruleConfigurations, "rule", 1}
	if ref.snapshot(state) == nil {
		t.Fatal("reviewed version unavailable")
	}
	n = 2
	if ref.snapshot(state) != nil {
		t.Fatal("silently followed unreviewed version")
	}
	state.release = &releaseManifest{Current: map[string]int{"scenes/unit": 1}}
	if ref.snapshot(state) == nil {
		t.Fatal("pinned version unavailable")
	}
}

// TestOracleTrialReportRejectsDrift 防止章节错配、缺失证据和不完整事实进入固定报告。
func TestOracleTrialReportRejectsDrift(t *testing.T) {
	plan := engine.CompiledTopicPlan{Format: "topic-plan/v1", Mode: "template", InputDigest: "digest", Sections: []string{"domestic"}}
	row := dbconnection.TrialRow{Name: "产业"}
	for _, metric := range []string{"month", "ytd", "rate"} {
		key := "domestic/BU01/2026-11/q_revenue/A/" + metric
		f := engine.VerifiedFact{ID: key, DecisionValue: "80", Section: "domestic", Block: "q_revenue", Object: "A", Period: "2026-11", Metric: metric, DisplayValue: "80万元", Unit: "万元", Complete: true, Evidence: []string{"revenue/" + key}}
		if metric == "rate" {
			f.DisplayValue, f.Unit, f.Branch = "80%", "%", "LOW"
		}
		row.Facts = append(row.Facts, f)
	}
	render := func() error {
		_, err := fixedTrialReport(plan, []dbconnection.TrialRow{row}, "2026-11", "BU01")
		return err
	}
	if err := render(); err != nil {
		t.Fatal(err)
	}
	original := row.Facts[1]
	for _, change := range []func(*engine.VerifiedFact){
		func(f *engine.VerifiedFact) { f.Object = "B" }, func(f *engine.VerifiedFact) { f.Period = "2026-10" },
		func(f *engine.VerifiedFact) { f.Evidence = nil }, func(f *engine.VerifiedFact) { f.DisplayValue = "79万元" }, func(f *engine.VerifiedFact) { f.Evidence = []string{"profit/" + f.ID} }, func(f *engine.VerifiedFact) { f.Complete = false },
	} {
		row.Facts[1] = original
		change(&row.Facts[1])
		if render() == nil {
			t.Fatal("invalid evidence accepted")
		}
	}
}
