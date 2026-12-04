package platform

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

func TestDraftRowPreviewUsesOneBoundedEvaluationForDataAndConclusions(t *testing.T) {
	table := engine.Table{ID: "stock", SourceID: "inventory", SortKeyFieldIDs: []string{"id"}, Fields: []engine.Field{
		{ID: "id", Alias: "id", Type: "integer"}, {ID: "qty", Alias: "decision", Type: "integer", Nullable: true},
	}}
	drafts := []engine.AgentRule{
		{RuleID: "random-decision-id", Name: "补货提示", Type: "comparison", Enabled: true, Instruction: "当 数量 小于 3 时，标记为 补货"},
		{RuleID: "other-id", Name: "剔除零库存", Type: "comparison", Enabled: true, Instruction: "当 数量 等于 0 时，剔除该行"},
	}
	cfg := engine.Config{Name: "库存", DataScope: engine.Scope{TableID: table.ID}, AgentLogicRules: drafts,
		Columns:    []engine.ConfigColumn{{FieldID: "id", Label: "编号", Visible: true}, {FieldID: "qty", Label: "数量", Visible: true}},
		LogicRules: []engine.Rule{{RuleID: "discard", Name: "剔除负数", Enabled: true, Order: 1, Condition: engine.Condition{FieldID: "qty", Operator: "lt", Value: int64(0)}, Action: engine.Action{Type: "dropRow"}}},
		StyleRules: []engine.Rule{{RuleID: "style", Name: "库存警示", Enabled: true, Order: 1, Condition: engine.Condition{FieldID: "qty", Operator: "lt", Value: int64(3)},
			Action: engine.Action{Type: "setCellStyle", FieldID: "qty", Style: engine.Highlight{Highlight: "warning"}}}},
	}
	input := []engine.RawRow{{"id": int64(1), "qty": int64(-1)}, {"id": int64(2), "qty": int64(0)}, {"id": int64(3), "qty": int64(2)}, {"id": int64(4), "qty": nil}}
	for _, tc := range []struct {
		name     string
		input    []engine.RawRow
		wantKept int
	}{{"mixed", input, 2}, {"all dropped", input[:2], 0}, {"empty", nil, 0}} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := engine.Execute(t.Context(), cfg, table, tc.input, nil, engine.Options{Limit: 50})
			if err != nil {
				t.Fatal(err)
			}
			plan, err := compileDatasetPlan(cfg, "", result.Columns, table)
			if err != nil {
				t.Fatal(err)
			}
			sample := effectSample{Result: result, table: table, textRules: drafts, name: cfg.Name}
			if err := sample.applyPlan(plan); err != nil {
				t.Fatal(err)
			}
			server := &Server{tables: map[string]engine.Table{table.ID: table}}
			scope := newTenant("test", "库存", "formal", "editor", map[string]grant{table.ID: {}})
			rq := &request{r: httptest.NewRequest("POST", "/preview", nil), tx: &effectPreviewTestTx{}, tenant: &scope, account: session{user: "editor"}}
			reply, err := server.renderDatasetEffect(rq, sample, cfg.Name, "", nil, "", true, false, func() error { return nil })
			if err != nil {
				t.Fatal(err)
			}
			r := reply.RowResult
			if reply.SampleKind != "processed" || reply.Fallback != nil || r == nil || r.SourceRowCount != len(tc.input) ||
				r.ResultRowCount != tc.wantKept || r.DroppedRowCount != len(tc.input)-tc.wantKept || len(r.Conclusions) != tc.wantKept || len(sample.Rows) != tc.wantKept {
				t.Fatalf("inconsistent projections: %#v %#v", reply, r)
			}
			raw, err := json.Marshal(reply)
			if err != nil || strings.Contains(string(raw), `"rows":null`) || strings.Contains(string(raw), `"conclusions":null`) {
				t.Fatalf("invalid empty collection: %s %v", raw, err)
			}
			if tc.wantKept == 0 {
				return
			}
			for i, status := range []string{"match", "unknown"} {
				row := sample.Rows[i]
				evidence := r.Conclusions[i]["evidence"].(body)
				if evidence["id"] != row.Data["id"] || evidence["decision"] != row.Data["decision"] ||
					evidence["decision_"] != nil || !strings.Contains(row.Data["decision_"].(string), "补货提示") {
					t.Fatalf("synthetic decision overwrote or escaped into the evidence: %v %v", row.Data, evidence)
				}
				verdicts := r.Conclusions[i]["decisions"].([]body)
				at := slices.IndexFunc(verdicts, func(v body) bool { return v["ruleName"] == "补货提示" })
				if at < 0 || verdicts[at]["status"] != status {
					t.Fatal(verdicts)
				}
			}
			if r.Conclusions[0]["style"].(engine.RowStyle).Cells["decision"].Highlight != "warning" || r.Conclusions[1]["style"] != nil ||
				!strings.Contains(reply.Preview.HTML, "保留行中，库存警示") || strings.Contains(reply.Preview.HTML, "random-decision-id") {
				t.Fatal(reply.Preview, r.Conclusions)
			}
		})
	}
}

func TestLegacyDraftNarrativeKeepsAuthorizedSourceSample(t *testing.T) {
	pi := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"title":"经营观察","html":"<span>描述样本</span>","sampleRows":[1],"notes":[]}`)
	}))
	defer pi.Close()
	table := engine.Table{ID: "stock", SourceID: "inventory"}
	s := &Server{tables: map[string]engine.Table{table.ID: table}}
	if err := s.ConfigurePiAgent(pi.URL, "test"); err != nil {
		t.Fatal(err)
	}
	scope := newTenant("test", "库存", "formal", "editor", map[string]grant{table.ID: {}})
	rq := &request{r: httptest.NewRequest("POST", "/preview", nil), tx: &effectPreviewTestTx{}, tenant: &scope, account: session{user: "editor"}}
	sample := effectSample{table: table, name: "库存", Result: engine.Result{Rows: []engine.Row{{Data: map[string]any{"available": int64(1)}}}}}
	got, err := s.renderDatasetEffect(rq, sample, sample.name, "经营说明", nil, "", false, false, func() error { return nil })
	if err != nil || got.SampleKind != "source" || got.RowResult != nil || got.Preview == nil || got.Preview.HTML != "<span>描述样本</span>" || got.Fallback != nil {
		t.Fatal(got, err)
	}
}

// Field inference can legitimately narrow a global draft to one dataset. Verify
// that the preview, saved config and published reader accept the same cards.
func TestRulePreviewAcceptsInferredScopeAcrossReaders(t *testing.T) {
	drafts := ruleDrafts{Logic: []engine.AgentRule{{RuleID: "stock", Enabled: true, Name: "库存", Instruction: "复核低库存"}}}
	cfg := engine.Config{Datasets: []engine.Dataset{{DatasetID: "stock"}, {DatasetID: "orders"}}, AgentLogicRules: drafts.Logic}
	result := &engine.RuleOptimization{DraftFingerprint: drafts.fingerprint(), LogicCards: []engine.RuleCard{{
		Title: "库存", Instruction: "复核低库存", SourceRuleIDs: []string{"stock"}, RuleDatasetScope: engine.RuleDatasetScope{DatasetIDs: []string{"stock"}},
	}}, StyleCards: []engine.RuleCard{}, Changes: []string{}, Conflicts: []engine.RuleConflict{},
		Summary: "库存口径的初稿", ValidationNotes: []string{"请核对库存范围。"}}
	if !result.ResolveDatasetScopes(cfg.RuleDatasetIDs(), drafts.Logic, drafts.Style) ||
		!currentRuleOptimization(*result, drafts.Logic, drafts.Style, cfg.RuleDatasetIDs()) {
		t.Fatal("a fresh dataset-specific card was rejected for its original global draft")
	}
	cfg.RuleOptimization = result
	encoded, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := new(Server).configShape(ruleConfigurations, encoded); err != nil {
		t.Fatal(err)
	}
	published := publishedEffectRules(cfg)
	rule := effectRule(published, "stock")
	if rule == nil || rule["summary"] != nil || !slices.Equal(rule["logic"].([]string), []string{"复核低库存"}) || effectRule(published, "orders") != nil {
		t.Fatal("the published preview must use the scoped cards when the polish has outstanding advice")
	}
}

// A stale polish result is still refused before sampling, so the editor can
// regenerate it. A current one runs as polished even with conflicts: conflicts
// are comments, and a draft covered only by a conflict runs as written.
func TestDraftPreviewRunsPolishedCardsDespiteConflicts(t *testing.T) {
	cfg := engine.Config{Name: "库存"}
	drafts := ruleDrafts{Logic: []engine.AgentRule{
		{RuleID: "stock", Name: "补货", Enabled: true, Instruction: "当 数量 小于 3 时，标记为 补货"},
		{RuleID: "rank", Name: "排序", Enabled: true, Instruction: "按数量升序"},
	}}
	stale := engine.RuleOptimization{DraftFingerprint: "old", LogicCards: []engine.RuleCard{}, StyleCards: []engine.RuleCard{},
		Changes: []string{}, Conflicts: []engine.RuleConflict{}}
	got, _, err := new(Server).previewSceneRules(nil, ruleConfigurations, nil, cfg, ruleAgentInput{Drafts: drafts, Optimization: &stale, SampleOnly: true})
	if err == nil || got != nil || asProblem(err).Details["reason"] != "STALE_RULE_OPTIMIZATION" {
		t.Fatalf("an outdated result must be reported: %v %v", got, err)
	}
	polished := engine.RuleOptimization{DraftFingerprint: drafts.fingerprint(), Summary: "先补货再排序",
		LogicCards: []engine.RuleCard{{Title: "补货", Instruction: "数量小于 3 的商品标记为「补货」", SourceRuleIDs: []string{"stock"}}},
		StyleCards: []engine.RuleCard{}, Changes: []string{"统一了补货口径"},
		Conflicts: []engine.RuleConflict{{SourceRuleIDs: []string{"rank"}, Message: "排序方向需要确认"}}}
	if !currentRuleOptimization(polished, drafts.Logic, drafts.Style, cfg.RuleDatasetIDs()) {
		t.Fatal("fixture must be a valid polish result")
	}
	adopted := adoptedRuleOptimization(ruleAgentInput{Drafts: drafts, Optimization: &polished})
	if adopted == nil || len(adopted.Conflicts) != 0 || len(adopted.LogicCards) != 2 || adopted.Summary != "" ||
		adopted.LogicCards[0].Instruction != polished.LogicCards[0].Instruction || adopted.LogicCards[1].Instruction != "按数量升序" ||
		!currentRuleOptimization(*adopted, drafts.Logic, drafts.Style, cfg.RuleDatasetIDs()) {
		t.Fatalf("polished cards must run, with the conflicted draft appended as written: %+v", adopted)
	}
	if len(polished.Conflicts) != 1 || len(polished.LogicCards) != 1 {
		t.Fatal("the submitted result must not change in place")
	}
	clean := polished
	clean.Conflicts = []engine.RuleConflict{}
	clean.LogicCards = append(slices.Clone(polished.LogicCards), engine.RuleCard{Title: "排序", Instruction: "按数量升序排列", SourceRuleIDs: []string{"rank"}})
	if got := adoptedRuleOptimization(ruleAgentInput{Drafts: drafts, Optimization: &clean}); got.Summary != "先补货再排序" || len(got.LogicCards) != 2 {
		t.Fatalf("a conflict-free result runs exactly as polished: %+v", got)
	}
	if got := adoptedRuleOptimization(ruleAgentInput{Drafts: drafts, UseDrafts: true}); len(got.LogicCards) != 2 || got.LogicCards[0].Instruction != drafts.Logic[0].Instruction {
		t.Fatalf("without a polish result the drafts run as written: %+v", got)
	}
}

// Published rules follow the same rule: a current polish result runs as
// polished despite conflicts, and a stale one is removed on save.
func TestPublishedRulesUsePolishAndDropStaleResults(t *testing.T) {
	drafts := ruleDrafts{Logic: []engine.AgentRule{{RuleID: "threshold", Enabled: true, Name: "差额", Instruction: "复核差额"}}}
	cfg := engine.Config{Name: "对账", AgentLogicRules: drafts.Logic, RuleOptimization: &engine.RuleOptimization{
		DraftFingerprint: drafts.fingerprint(), StyleCards: []engine.RuleCard{}, Changes: []string{},
		LogicCards: []engine.RuleCard{{Title: "差额", Instruction: "差额超过 100 元时标记为「待复核」", SourceRuleIDs: []string{"threshold"}}},
		Conflicts:  []engine.RuleConflict{{SourceRuleIDs: []string{"threshold"}, Message: "请确认差额阈值"}}}}
	published := publishedEffectRules(cfg)
	if len(published.LogicCards) != 1 || published.LogicCards[0].Instruction != "差额超过 100 元时标记为「待复核」" || len(published.Conflicts) != 0 {
		t.Fatalf("the polished rule must run despite the comment: %+v", published)
	}
	cfg.RuleOptimization.DraftFingerprint = "old"
	if got := publishedEffectRules(cfg); got.LogicCards[0].Instruction != "复核差额" {
		t.Fatalf("a stale result falls back to the drafts: %+v", got)
	}
	raw, _ := json.Marshal(cfg)
	if err := new(Server).configShape(ruleConfigurations, raw); err != nil {
		t.Fatalf("a stale polish result must not block saving: %v", err)
	}
	stripped := dropStaleRuleOptimization(ruleConfigurations, raw)
	if strings.Contains(string(stripped), "ruleOptimization") || !strings.Contains(string(stripped), "复核差额") {
		t.Fatalf("saving must drop only the stale result: %s", stripped)
	}
}

func TestDraftPreviewCountsSameNamedRulesSeparately(t *testing.T) {
	field := planField{ID: "qty", Alias: "qty", Type: "integer"}
	step := executionStep{RuleID: "a", planField: field, Operator: "lt", Value: "3", Action: "label", Label: "补货"}
	second := step
	second.RuleID = "b"
	plan := &datasetExecutionPlan{Contract: rowPlanContract, Fields: []planField{field}, Steps: []executionStep{step, second}}
	sample := effectSample{Result: engine.Result{Columns: []engine.Column{{FieldID: "qty", Field: "qty", Type: "integer"}}, Rows: []engine.Row{{Data: map[string]any{"qty": int64(1)}}}},
		textRules: []engine.AgentRule{{RuleID: "a", Name: "低库存"}, {RuleID: "b", Name: "低库存"}}}
	if err := sample.applyPlan(plan); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"低库存（1）", "低库存（2）"} {
		if !strings.Contains(sample.plannedPreview.HTML, name+" · 补货：1 条") || !strings.Contains(sample.Rows[0].Data["decision"].(string), name) {
			t.Fatalf("same-named rules merged: %s, %v", sample.plannedPreview.HTML, sample.Rows)
		}
	}
}
