package platform

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// TestAnalysisRulesKeepAuthoredWordsAndScopes checks that the analysis agent
// receives enabled rules as written, with dataset scopes translated to the ids
// it sees, and that a rule scoped only to unread datasets is left out.
func TestAnalysisRulesKeepAuthoredWordsAndScopes(t *testing.T) {
	ids := map[string]string{"orders": "d1", "refunds": "d2", "stock": "d10"}
	rule := func(name, text string, enabled bool, scope engine.RuleDatasetScope) engine.AgentRule {
		r := engine.AgentRule{Name: name, Instruction: text, Enabled: enabled}
		r.RuleDatasetScope = scope
		return r
	}
	got := analysisRules([]engine.AgentRule{
		rule("全部", "按種類分組", true, engine.RuleDatasetScope{}),
		rule("停用", "忽略", false, engine.RuleDatasetScope{}),
		rule("空白", "  ", true, engine.RuleDatasetScope{}),
		rule("排除", "只看金額", true, engine.RuleDatasetScope{ExcludedDatasetIDs: []string{"refunds"}}),
		rule("未讀", "庫存", true, engine.RuleDatasetScope{DatasetIDs: []string{"missing"}}),
	}, ids)
	want := []unitAnalysisRule{
		{Name: "全部", Instruction: "按種類分組"},
		{Name: "排除", Instruction: "只看金額", Datasets: []string{"d1", "d10"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
}

// TestTransportRowKeepsNumbersExact checks that numbers travel as decimal text
// so JavaScript never rounds large identifiers or amounts.
func TestTransportRowKeepsNumbersExact(t *testing.T) {
	row := transportRow(map[string]any{"id": json.Number("9007199254740993"), "n": 2, "name": "東", "empty": nil})
	if row["id"] != "9007199254740993" || row["n"] != "2" || row["name"] != "東" || row["empty"] != nil {
		t.Fatalf("got %+v", row)
	}
}

// TestTopicUnitsUseTheAnalysisAgent checks that a topic unit carrying an
// analysis job sends its raw rows, design and authored rules to unit-analysis,
// that the citation resolves to the raw row, and that a unit without rows is
// reported missing without a model call.
func TestTopicUnitsUseTheAnalysisAgent(t *testing.T) {
	var calls []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.URL.Path)
		var in struct {
			Design   string
			Datasets []unitAnalysisDataset
			Rules    struct{ Logic []unitAnalysisRule }
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		if !strings.HasSuffix(r.URL.Path, "unit-analysis") || in.Design != "## 地區" || len(in.Datasets) != 1 ||
			in.Datasets[0].Rows[1]["amount"] != "300" || len(in.Rules.Logic) != 1 || in.Rules.Logic[0].Instruction != "按地區" {
			t.Errorf("unexpected request %s %+v", r.URL.Path, in)
		}
		report := processedReportCandidate{Title: "訂單", Sections: []topicConclusionBlock{{Heading: "地區", Layout: "bullets", Items: []string{"east 300"}}},
			References: []processedCitation{{"d1", 2}}}
		_ = json.NewEncoder(w).Encode(report)
	}))
	defer server.Close()
	s := new(Server)
	if err := s.ConfigurePiAgent(server.URL, "test"); err != nil {
		t.Fatal(err)
	}
	job := &unitAnalysisJob{title: "訂單", design: "## 地區", logic: []engine.AgentRule{{Name: "分組", Instruction: "按地區", Enabled: true}}}
	job.add("u", "訂單", "orders", "訂單", effectSample{Result: engine.Result{Rows: []engine.Row{
		{Data: map[string]any{"region": "west", "amount": json.Number("50")}},
		{Data: map[string]any{"region": "east", "amount": json.Number("300")}},
	}}})
	units := []topicUnitConclusion{{Unit: "訂單", analysis: job}, {Unit: "空", analysis: &unitAnalysisJob{title: "空"}}}
	if err := s.writeUnitConclusions(t.Context(), units); err != nil {
		t.Fatal(err)
	}
	report := units[0].Report
	if len(calls) != 1 || report == nil || report.Method != "unit-analysis" || len(report.Evidence) != 1 || report.Evidence[0].Data["region"] != "east" {
		t.Fatalf("calls %v report %+v", calls, report)
	}
	if units[1].Status != unitStatusMissing || units[1].Report != nil {
		t.Fatalf("empty unit %+v", units[1])
	}
}
