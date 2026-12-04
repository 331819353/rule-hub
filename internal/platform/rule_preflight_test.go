package platform

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"rulehub/internal/dbconnection"
	"rulehub/internal/engine"
)

func preflightFixture(t *testing.T) (*Server, tenantState, *object) {
	t.Helper()
	table := engine.Table{ID: "inventory", SourceID: "warehouse", Name: "库存表", SortKeyFieldIDs: []string{"quantity"},
		Fields: []engine.Field{{ID: "quantity", Alias: "quantity", Type: "integer"}}}
	s := &Server{tables: map[string]engine.Table{table.ID: table}}
	scope := newTenant("test", "测试", "formal", "editor", map[string]grant{table.ID: {Usable: []string{"quantity"}, Readable: []string{"quantity"}}})
	unitConfig := json.RawMessage(`{"name":"库存","datasets":[{"datasetId":"warehouse","name":"门店库存","sourceId":"warehouse","tableId":"inventory"}]}`)
	unit := &object{Code: "stock", OwnerID: "editor", Config: unitConfig, Versions: map[int]*version{1: {Version: 1, Config: unitConfig}}}
	number := 1
	unit.CurrentVersion = &number
	scope.Resources["scenes"] = map[string]*object{unit.Code: unit}
	ruleConfig, err := mergeRuleConfiguration(unit.Code, number, unitConfig, json.RawMessage(`{"agentLogicRules":[{"ruleId":"stock","name":"库存提示","type":"comparison","weight":1,"enabled":true,"instruction":"当 quantity 小于 3 时，标记为 补货"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	rule := &object{Code: unit.Code, OwnerID: "editor", Config: ruleConfig, DraftRevision: 1, Versions: map[int]*version{}, Publications: map[string]publication{}}
	scope.Resources[ruleConfigurations] = map[string]*object{unit.Code: rule}
	return s, scope, rule
}

func TestPreflightReturnsSameRuleDiagnosticsBeforeBusinessReads(t *testing.T) {
	s, scope, rule := preflightFixture(t)
	original := string(rule.Config)
	for _, tc := range []struct {
		name   string
		config string
		grant  grant
		status int
	}{
		{"missing compute grant", original, grant{Usable: []string{}, Readable: []string{"quantity"}}, 403},
		{"invalid acceptance case on an unauthorized input", strings.Replace(original, `"type":"comparison"`, `"type":"comparison","testCases":[{"input":2,"expected":"no_match"}]`, 1),
			grant{Usable: []string{}, Readable: []string{"quantity"}}, 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rule.Config = json.RawMessage(tc.config)
			scope.MemberGrants["editor"]["inventory"] = tc.grant
			var diagnostic string
			for _, path := range []string{"execution-plan", "validate", "publish"} {
				payload := map[string]string{"execution-plan": "{}", "validate": `{"draftRevision":1}`, "publish": `{"draftRevision":1,"expectedCurrentVersion":null}`}[path]
				req := httptest.NewRequest("POST", "/", strings.NewReader(payload))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Idempotency-Key", "test-preflight")
				rq := &request{r: req, w: httptest.NewRecorder(), account: session{user: "editor"}, tenant: &scope}
				_, _, err := s.resources(rq, []string{ruleConfigurations, rule.Code, path})
				if err == nil {
					t.Fatalf("%s accepted invalid or unauthorized rule", path)
				}
				p := asProblem(err)
				if p.Status != tc.status {
					t.Fatalf("%s: %+v", path, p)
				}
				if tc.status == 422 {
					if p.Details["datasetId"] != "warehouse" || p.Details["datasetName"] != "门店库存" || p.Field != "/config/agentLogicRules/0/instruction" {
						t.Fatalf("%s: missing actionable location: %+v", path, p)
					}
				} else if p.Details != nil || p.Field != "" {
					t.Fatalf("%s disclosed denied dataset: %+v", path, p)
				}
				raw, _ := json.Marshal(p)
				if diagnostic != "" && diagnostic != string(raw) {
					t.Fatalf("different diagnostics for %s: %s versus %s", path, raw, diagnostic)
				}
				diagnostic = string(raw)
			}
			if rule.CurrentVersion != nil || len(rule.Versions) != 0 || len(scope.pendingAudit) != 0 {
				t.Fatal("failed preflight or release changed state")
			}
		})
	}
}

// Verify that group compilation waits until the data stage to resolve an
// implicit operand, exposes only usable fields, and passes the binding to the author.
func TestProcessingResolvesImplicitMetricUsingAuthorizedColumns(t *testing.T) {
	s, scope, _ := preflightFixture(t)
	table := s.tables["inventory"]
	table.Fields[0].ColumnName = "STOCK_QTY"
	table.Fields = append(table.Fields, engine.Field{ID: "cost", Alias: "cost", Type: "decimal"})
	s.tables[table.ID] = table
	scope.MemberGrants["editor"][table.ID] = grant{Usable: []string{"quantity"}, Readable: []string{"quantity", "cost"}}
	pi := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var input struct {
			Columns []ruleFieldCandidate
			Rules   []struct{ RuleID, Instruction, Polished string }
		}
		if err := json.NewDecoder(req.Body).Decode(&input); err != nil {
			t.Error(err)
		}
		if req.URL.Path != "/internal/v1/rules/bind-data-rules" || len(input.Columns) != 1 ||
			input.Columns[0].ID != "quantity" || input.Columns[0].SourceName != "STOCK_QTY" ||
			len(input.Rules) != 1 || input.Rules[0].Polished != "統計庫存量。" {
			t.Errorf("unexpected data-stage contract: %+v", input)
		}
		_, _ = w.Write([]byte(`{"rules":[{"ruleId":"stock","bindings":[{"term":"库存量","fieldId":"quantity","aggregation":"sum"}]}]}`))
	}))
	defer pi.Close()
	if err := s.ConfigurePiAgent(pi.URL, "fixture"); err != nil {
		t.Fatal(err)
	}
	cfg := engine.Config{Name: "库存", DataScope: engine.Scope{TableID: table.ID},
		Columns:         []engine.ConfigColumn{{FieldID: "quantity", Label: "库存数量", Visible: true}, {FieldID: "cost", Label: "成本", Visible: true}},
		AgentLogicRules: []engine.AgentRule{{RuleID: "stock", Enabled: true, Instruction: "统计库存量"}}}
	cfg.RuleOptimization = &engine.RuleOptimization{
		DraftFingerprint: (ruleDrafts{cfg.AgentLogicRules, nil}).fingerprint(),
		LogicCards:       []engine.RuleCard{{Title: "庫存", Instruction: "統計庫存量。", SourceRuleIDs: []string{"stock"}}},
		StyleCards:       []engine.RuleCard{}, Changes: []string{}, Conflicts: []engine.RuleConflict{},
	}
	rq := &request{tenant: &scope, account: session{user: "editor"}, r: httptest.NewRequest("POST", "/", nil)}
	raw, _ := json.Marshal(cfg)
	preflight, err := s.preflightRuleDatasets(rq, raw)
	if err != nil || len(preflight.datasets) != 1 {
		t.Fatal(preflight, err)
	}
	plan := preflight.datasets[0].Plan
	if len(plan.Group.Metrics) != 1 || plan.Group.Metrics[0].ID != "quantity" || len(plan.resolvedBindings) != 1 {
		t.Fatal(plan)
	}
	if len(cfg.RuleOptimization.LogicCards[0].FieldBindings) != 0 {
		t.Fatal("processing modified the saved polish")
	}
}

// An Oracle table with budget columns is no longer routed to a template: its
// rules, including budget colors, are implemented by an authored dataset script.
func TestOracleBudgetColumnsUseAuthoredPlanAtPreflight(t *testing.T) {
	s, scope, rule := preflightFixture(t)
	table := s.tables["inventory"]
	for _, field := range []struct{ name, kind string }{
		{"STAT_DATE", "date"}, {"CHANNEL_NAME", "string"}, {"NET_REVENUE", "decimal"}, {"BUDGET_REVENUE", "decimal"},
	} {
		table.Fields = append(table.Fields, engine.Field{ID: field.name, Alias: strings.ToLower(field.name), ColumnName: field.name, Type: field.kind})
	}
	scope.ResultRegistrations = map[string]resultRegistration{table.ID: {Table: table}}
	// No connection credentials, source or Pi client are configured.
	scope.Sources = map[string]sourceRegistration{table.SourceID: {ID: table.SourceID, Connection: &dbconnection.Config{ConnectorType: "oracle"}}}
	scope.MemberGrants["editor"][table.ID] = grant{}
	cfg := json.RawMessage(`{"agentStyleRules":[{"ruleId":"colors","name":"预算配色","type":"color","enabled":true,"instruction":"达标用绿色，未达标用红色"}]}`)
	var err error
	rule.Config, err = mergeRuleConfiguration(rule.Code, 1, scope.Resources["scenes"][rule.Code].Versions[1].Config, cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"execution-plan", "validate"} {
		bodyText := "{}"
		if path == "validate" {
			bodyText = `{"draftRevision":1}`
		}
		req := httptest.NewRequest("POST", "/", strings.NewReader(bodyText))
		req.Header.Set("Content-Type", "application/json")
		rq := &request{r: req, w: httptest.NewRecorder(), account: session{user: "editor"}, tenant: &scope}
		out, _, err := s.resources(rq, []string{ruleConfigurations, rule.Code, path})
		if err != nil {
			t.Fatal(path, err)
		}
		if path == "validate" {
			out = out.(body)["executionPlan"]
		}
		plans := out.(body)["datasets"].([]*datasetExecutionPlan)
		if len(plans) != 1 || plans[0].Contract != analysisContract {
			t.Fatal(path, plans)
		}
	}
}

// ruleEditorHTTPFixture prepares an authenticated rule editor with a private
// PostgreSQL session, tenant, audit log and publication tables for endpoint tests.
func ruleEditorHTTPFixture(t *testing.T) (*Server, tenantState, *object) {
	t.Helper()
	dsn := os.Getenv("RULEHUB_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set RULEHUB_TEST_DATABASE_URL to exercise authenticated rule editing")
	}
	ctx := t.Context()
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal("invalid test PostgreSQL configuration")
	}
	config.MaxConns = 1
	db, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	_, err = db.Exec(ctx, `CREATE TEMP TABLE rulehub_tenants (tenant_id text primary key, state jsonb);
	CREATE TEMP TABLE rulehub_sessions (user_id text, csrf text, digest text, login_issuer text, expires_at timestamptz);
	CREATE TEMP TABLE rulehub_local_identities (user_id text, issuer text, subject text, display_name text, disabled boolean, platform_admin boolean);
	CREATE TEMP TABLE rulehub_audit_events (scope_id text, request_id text, actor text, action text, object_code text, occurred_at timestamptz);
	CREATE TEMP TABLE rulehub_scene_effect_cards (tenant_id text, scene_code text, scene_version int, dataset_id text, config_hash text, scope_hash text, card jsonb, saved_at timestamptz,
		UNIQUE(tenant_id,scene_code,scene_version,config_hash,dataset_id,scope_hash));
	INSERT INTO rulehub_local_identities VALUES ('editor','haier-iam','editor','Editor',false,true)`)
	if err != nil {
		t.Fatal(err)
	}
	s, scope, rule := preflightFixture(t)
	s.store = store{db}
	raw, _ := json.Marshal(scope)
	if _, err = db.Exec(ctx, "INSERT INTO rulehub_tenants VALUES ($1,$2)", scope.ID, raw); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(ctx, "INSERT INTO rulehub_sessions VALUES ('editor','csrf',$1,'haier-iam',now()+interval '12 hours')", digest("session")); err != nil {
		t.Fatal(err)
	}
	return s, scope, rule
}

// Exercise the normal authenticated request and transaction paths. All database
// objects are connection-local, including audit and published preview storage.
func TestRulePreflightDoesNotWriteAndPublishedPlanMatches(t *testing.T) {
	s, scope, rule := ruleEditorHTTPFixture(t)
	s.source = fieldValuesTestSource{}
	authored := 0
	// The empty source still requires a real generation request before publishing
	// its simple threshold rule. The mock replays that candidate's empty final step.
	pi := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		const code = "({rows,state})=>({state,records:rows})"
		switch {
		case strings.HasSuffix(r.URL.Path, "generate-analysis"):
			var req struct{ Specification body }
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Specification["datasetId"] != "warehouse" || req.Specification["operations"] == nil {
				t.Errorf("missing dataset contract: %v", err)
			}
			authored++
			raw, _ := json.Marshal(body{"dataset": "warehouse", "script": code, "checks": []body{{"rows": []body{}, "expected": []body{}}}})
			_ = json.NewEncoder(w).Encode(body{"source": reducerPrefix + string(raw)})
		case strings.HasSuffix(r.URL.Path, "execute-step"):
			_ = json.NewEncoder(w).Encode(body{"state": nil, "records": []body{}, "sha256": scriptDigest(code)})
		default:
			t.Errorf("unexpected Pi operation %s", r.URL.Path)
			w.WriteHeader(400)
		}
	}))
	defer pi.Close()
	if err := s.ConfigurePiAgent(pi.URL, "test"); err != nil {
		t.Fatal(err)
	}
	ctx, db := t.Context(), s.store.db
	call := func(action, payload string, csrf string) (any, error) {
		req := httptest.NewRequest("POST", "http://localhost"+adminPath+"/records/test/rule-configurations/stock/"+action, strings.NewReader(payload))
		req.Header.Set("Origin", "http://localhost")
		req.Header.Set("X-CSRF-Token", csrf)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", "test-release")
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: "session"})
		data, _, err := s.adminRequest(&request{r: req, w: httptest.NewRecorder(), id: "preflight-test"})
		return data, err
	}
	state := func() (string, int) {
		var xmin string
		var count int
		if err := db.QueryRow(ctx, "SELECT xmin::text,(SELECT count(*) FROM rulehub_audit_events) FROM rulehub_tenants WHERE tenant_id=$1", scope.ID).Scan(&xmin, &count); err != nil {
			t.Fatal(err)
		}
		return xmin, count
	}
	before, _ := state()
	rendered, err := call("execution-plan", "{}", "csrf")
	if err != nil {
		t.Fatal(err)
	}
	validated, err := call("validate", `{"draftRevision":1}`, "csrf")
	if err != nil {
		t.Fatal(err)
	}
	response := validated.(body)
	if response["issues"] == nil || response["dependencies"] == nil || fingerprint(response["executionPlan"]) != fingerprint(rendered) {
		t.Fatal("preflight view differs", response)
	}
	if _, err = call("execution-plan", "{}", "wrong"); err == nil || asProblem(err).Status != 403 {
		t.Fatal("CSRF check lost", err)
	}
	if xmin, count := state(); xmin != before || count != 0 {
		t.Fatal("preflight changed tenant row or audit history", xmin, count)
	}
	_, err = call("publish", `{"draftRevision":1,"expectedCurrentVersion":null}`, "csrf")
	if err != nil {
		t.Fatal(err)
	}
	if xmin, count := state(); xmin == before || count != 1 {
		t.Fatal("publication did not commit exactly one audit event", xmin, count)
	}
	var saved tenantState
	if err = db.QueryRow(ctx, "SELECT state FROM rulehub_tenants WHERE tenant_id=$1", scope.ID).Scan(&saved); err != nil {
		t.Fatal(err)
	}
	plans := rendered.(body)["datasets"].([]*datasetExecutionPlan)
	pack := saved.Resources[ruleConfigurations][rule.Code].Versions[1].RulePackage
	if authored != 1 || len(plans) != 1 || !plans[0].isAnalysis() || pack == nil || pack.script("warehouse") == nil ||
		pack.script("warehouse").Source == "" || pack.script("warehouse").PlanSHA256 != jsonFingerprint(plans[0]) {
		t.Fatal("persisted package differs from preview", pack)
	}
}

// A trailing business clause routes the entire text rule to the script author.
// Preflight describes the contract without invoking Pi or reading business rows.
func TestUnsupportedClauseSelectsAnalysisScriptAtPreflight(t *testing.T) {
	s, scope, saved := preflightFixture(t)
	saved.Config = json.RawMessage(strings.Replace(string(saved.Config), "标记为 补货", "标记为 补货，然后加十", 1))
	for _, path := range []string{"execution-plan", "validate"} {
		payload := map[string]string{"execution-plan": "{}", "validate": `{"draftRevision":1}`}[path]
		req := httptest.NewRequest("POST", "/", strings.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		rendered, status, err := s.resources(&request{r: req, w: httptest.NewRecorder(), account: session{user: "editor"}, tenant: &scope},
			[]string{ruleConfigurations, saved.Code, path})
		if err != nil || status != 200 {
			t.Fatalf("%s blocked an unsupported clause: %v %d", path, err, status)
		}
		view := rendered.(body)
		if nested, ok := view["executionPlan"].(body); ok {
			view = nested
		}
		plans := view["datasets"].([]*datasetExecutionPlan)
		if len(plans) != 1 || !plans[0].isAnalysis() || view["capabilityGaps"] != nil {
			t.Fatalf("%s did not select a script for the complete rule: %+v", path, view)
		}
	}
}

func TestRuleCompilerDistinguishesBusinessQuestionsFromUnsupportedExecution(t *testing.T) {
	s, scope, saved := preflightFixture(t)
	unit := scope.Resources["scenes"][saved.Code]
	for _, tc := range []struct {
		name, instruction, responsibility string
		style                             bool
		cases                             []engine.RuleTestCase
	}{
		// Attribution is analysed by the Pi-authored script, not refused up front.
		{"bare attribution", "重点突出达成情况，分析未达成原因", "platform", false, nil},
		{"attribution criteria supplied", "当 quantity 小于 3 时，归因为库存不足", "platform", false, nil},
		{"source evidence supplied", "依据订单字段核验渠道，分析未达成原因", "platform", false, nil},
		{"unsupported statistic", "比较各门店库存的滚动中位数", "platform", false, nil},
		{"unsupported styling", "按地区对存货量绘制紫色热力图", "platform", true, nil},
		// A term the compiler cannot bind is handed to the Pi script; polishing
		// already reports it as a field note instead of blocking the release.
		{"unknown requested field", "当 missing 小于 3 时，标记为 补货", "platform", false, nil},
		{"inconsistent example", "当 quantity 小于 3 时，标记为 补货", "business", false, []engine.RuleTestCase{{Input: json.RawMessage("2"), Expected: "no_match"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rule := engine.AgentRule{RuleID: "rule", Name: "库存", Enabled: true, Type: "comparison", Instruction: tc.instruction, TestCases: tc.cases}
			key := "agentLogicRules"
			if tc.style {
				key = "agentStyleRules"
				rule.Type = "color"
			}
			rules, err := json.Marshal(map[string][]engine.AgentRule{key: {rule}})
			if err != nil {
				t.Fatal(err)
			}
			saved.Config, err = mergeRuleConfiguration(unit.Code, 1, unit.Config, rules)
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest("POST", "/", strings.NewReader(`{"draftRevision":1}`))
			req.Header.Set("Content-Type", "application/json")
			rendered, status, err := s.resources(&request{r: req, w: httptest.NewRecorder(), account: session{user: "editor"}, tenant: &scope}, []string{ruleConfigurations, unit.Code, "validate"})
			if tc.responsibility == "platform" {
				// A missing native capability selects the script contract. Invalid
				// business definitions are still diagnosed at their original field.
				if err != nil || status != 200 {
					t.Fatalf("platform capability gap blocked the release: %v %d", err, status)
				}
				plan := rendered.(body)["executionPlan"].(body)
				plans := plan["datasets"].([]*datasetExecutionPlan)
				if len(plans) != 1 || !plans[0].isAnalysis() {
					t.Fatal("expected an Agent script for the uncompiled rule")
				}
				return
			}
			if err == nil {
				t.Fatal("unverified rule passed")
			}
			p := asProblem(err)
			if p.Status != 422 || p.Code != "INVALID_CONFIGURATION" || p.Details["responsibility"] != tc.responsibility || p.Details["datasetName"] != "门店库存" || p.Field == "" {
				t.Fatalf("unexpected classification: %+v", p)
			}
		})
	}
}

func TestRetriedPublicationReportsItsVersionAndActualCurrentPointer(t *testing.T) {
	s, scope, _ := preflightFixture(t)
	scope.Members["other"] = "tenant_admin"
	scope.MemberGrants["other"] = scope.MemberGrants["editor"]
	topic := &object{Code: "report", OwnerID: "editor", DraftRevision: 1, Config: json.RawMessage(`{"name":"库存报告","sections":[{"sectionCode":"stock","title":"库存","sceneCode":"stock","sceneVersion":1}]}`), Versions: map[int]*version{}, Publications: map[string]publication{}}
	scope.Resources["topics"] = map[string]*object{topic.Code: topic}
	publish := func(user, key, expected string) string {
		t.Helper()
		req := httptest.NewRequest("POST", "/", strings.NewReader(`{"draftRevision":1,"expectedCurrentVersion":`+expected+`}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", key)
		rq := &request{r: req, w: httptest.NewRecorder(), tenant: &scope, account: session{user: user}}
		result, _, err := s.resources(rq, []string{"topics", topic.Code, "publish"})
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(result)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	if got := publish("editor", "original", "null"); got != `{"currentVersion":1,"version":1}` {
		t.Fatal(got)
	}
	if got := publish("other", "second", "1"); got != `{"currentVersion":2,"version":2}` {
		t.Fatal(got)
	}
	if got := publish("editor", "original", "null"); got != `{"currentVersion":2,"version":1}` {
		t.Fatal(got)
	}
	if len(topic.Versions) != 2 || len(scope.pendingAudit) != 2 {
		t.Fatal("duplicate publication changed release history")
	}
}
