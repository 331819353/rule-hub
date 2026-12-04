package platform

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// Every input gets its own author contract, including a source with no text
// rules. Use the preflight and editor paths with the same two-table unit.
func TestEveryDatasetRequiresItsOwnAuthor(t *testing.T) {
	s, scope, _ := preflightFixture(t)
	cfg := engine.Config{Name: "库存比较", Datasets: []engine.Dataset{
		{DatasetID: "open", Name: "原始库存", SourceID: "warehouse", TableID: "inventory"},
		{DatasetID: "ranked", Name: "排序库存", SourceID: "warehouse", TableID: "inventory"},
		{DatasetID: "count", Name: "汇总库存", SourceID: "warehouse", TableID: "inventory"},
	}}
	for i, text := range []string{"当 quantity 小于 3 时，剔除该行", "按 quantity 降序排序", "统计全表的记录数"} {
		id := "ranked"
		if i == 2 {
			id = "count"
		}
		cfg.AgentLogicRules = append(cfg.AgentLogicRules, engine.AgentRule{RuleID: text, Name: text, Instruction: text,
			Type: "comparison", Enabled: true, RuleDatasetScope: engine.RuleDatasetScope{DatasetIDs: []string{id}}})
	}
	rq := &request{r: httptest.NewRequest("POST", "/", nil), tenant: &scope, account: session{user: "editor"}}
	raw, _ := json.Marshal(cfg)
	checked, err := s.preflightRuleDatasets(rq, raw)
	if err != nil || len(checked.datasets) != 3 {
		t.Fatal("missing per-dataset plans", err)
	}
	for i, dataset := range cfg.Datasets {
		table := s.tables["inventory"]
		sample := effectSample{table: table, name: dataset.Name, access: scope.MemberGrants["editor"][table.ID],
			Result: engine.Result{Columns: []engine.Column{{FieldID: "quantity", Field: "quantity", Type: "integer"}}}}
		plan, err := s.configureDatasetAuthor(t.Context(), cfg, dataset.DatasetID, "比较三个数据集", &sample)
		if err != nil || !plan.isAnalysis() || jsonFingerprint(plan) != checked.datasets[i].PlanSHA256 {
			t.Fatal(dataset.DatasetID, plan, err)
		}
		spec := sample.analysisSpec
		if spec["datasetId"] != dataset.DatasetID || spec["design"] != "比较三个数据集" || len(spec["logic"].([]body)) != []int{0, 2, 1}[i] || !sample.analysis.DataOnly {
			t.Fatal("unexpected author scope", spec)
		}
		if (i == 1 && (len(plan.Sort) != 1 || len(plan.Steps) != 1)) || (i == 2 && spec["groupColumns"] == nil) {
			t.Fatal("recognized business instructions lost", spec)
		}
	}
}

// A long-running author or writer is bound to every contributing source. Edits
// to an unrelated registration must not interrupt a verified result in flight.
func TestDatasetPreviewGrantsTrackOnlyContributors(t *testing.T) {
	s, scope, _ := preflightFixture(t)
	rq := &request{tenant: &scope, account: session{user: "editor"}}
	used := []engine.Dataset{{TableID: "inventory"}}
	before := s.previewGrantScope(rq, used)
	scope.MemberGrants["editor"]["unrelated"] = grant{Readable: []string{"x"}}
	if s.previewGrantScope(rq, used) != before {
		t.Fatal("unrelated grant invalidated the running preview")
	}
	scope.MemberGrants["editor"]["inventory"] = grant{Revoked: true}
	if s.previewGrantScope(rq, used) == before {
		t.Fatal("revoked contributor allowed a stale result")
	}
}

// Joint reducers consume the rows the dataset script actually emitted. Dropped
// rows stay out when two sources contribute their cached operands.
func TestJointGroupUsesAuthoredOperands(t *testing.T) {
	plan, columns := groupFixture(t, "按 region 分组，统计记录数")
	plan.Group.Across = "joint"
	authored, err := authoredDatasetPlan("a", plan, columns, engine.Table{})
	if err != nil {
		t.Fatal(err)
	}
	cfg := engine.Config{}
	spec := analysisSpecification(cfg, "", effectSample{}, authored)
	if spec["outputMode"] != "joint-operands" || len(spec["operandFields"].([]string)) == 0 {
		t.Fatal("missing joint input contract", spec)
	}
	_, part, err := authored.groupOperands([]body{{"region": "east"}, {"region": "east"}}, 3)
	if err != nil {
		t.Fatal(err)
	}
	groups := map[string]*combinedGroup{}
	for _, id := range []string{"a", "b"} {
		if err := part.collect(groups, conclusionDatasetInput{Dataset: id, Name: id}, 0); err != nil {
			t.Fatal(err)
		}
	}
	rows := groups["joint"].data.rows()
	if len(rows) != 1 || rows[0].Data["row_count"] != 4 {
		t.Fatal("wrong joint count", rows)
	}
	if _, _, err := authored.groupOperands([]body{{"wrong": "east"}}, 1); err == nil {
		t.Fatal("missing operand alias was accepted")
	}
}

// Exercise publication, a versioned preview and a query over two source pages.
// Only the separate Pi sandbox may return script output, and Go attaches evidence
// from the authorized input rather than accepting business values in a citation.
func TestPublishedAnalysisScriptUsesAuthorizedRowsAcrossPages(t *testing.T) {
	const source = "({rows}) => ({records:rows,conclusions:[]})"
	authored := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Source        string
			Rows          []body
			Specification body
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Error(err)
			return
		}
		for _, row := range in.Rows {
			if _, exists := row["secret"]; exists {
				t.Error("unprojected column reached Pi")
			}
		}
		switch r.URL.Path {
		case "/internal/v1/rules/generate-analysis":
			authored++
			if in.Specification["design"] != "按组织核对完成率" || in.Specification["dataset"] != "全球利润" {
				t.Errorf("missing business goal: %v", in.Specification)
			}
			json.NewEncoder(w).Encode(body{"source": source})
		case "/internal/v1/rules/execute-analysis":
			if in.Source != source {
				t.Error("published source changed")
			}
			findings := []analysisFinding{}
			for i, row := range in.Rows {
				if row["rate"] == "80" {
					findings = append(findings, analysisFinding{row["org"].(string) + "整体完成率仅80%", []int{i + 1}, "warning"})
				}
			}
			json.NewEncoder(w).Encode(analysisResult{scriptDigest(source), in.Rows, findings})
		default:
			t.Error(r.URL.Path)
		}
	}))
	defer server.Close()
	s := new(Server)
	if err := s.ConfigurePiAgent(server.URL, "fixture"); err != nil {
		t.Fatal(err)
	}
	columns := []engine.Column{{FieldID: "r", Field: "rate", Type: "decimal"}, {FieldID: "o", Field: "org", Type: "string"}}
	table := engine.Table{Fields: []engine.Field{{ID: "r"}, {ID: "o"}, {ID: "secret"}}}
	cfg := engine.Config{AgentLogicRules: []engine.AgentRule{{RuleID: "rate", Enabled: true, Instruction: "收入或利润完成率≤80% 则判断该组织完成率仅**%，显示具体数值"}}}
	native, err := compileDatasetPlan(cfg, "profit", columns, table, nil)
	if err != nil || !native.needsAnalysis() {
		t.Fatalf("expected script authoring: %v, %+v", err, native)
	}
	p := analysisPlan("profit", native.Native, columns, table)
	sample := effectSample{name: "全球利润", table: table, Result: engine.Result{Columns: columns, Rows: []engine.Row{{Data: body{"rate": "80", "org": "<样本>", "secret": "hidden"}}}}}
	spec := publishedRuleScript{packageSource: packageSource{DatasetID: "profit"}, Plan: p, PlanSHA256: jsonFingerprint(p), Grain: "dataset", FieldIDs: p.fieldIDs()}
	input := packageReleaseInput{spec: spec, sample: sample, rule: analysisSpecification(cfg, "按组织核对完成率", sample, p), scope: "isolated-grant"}
	pkg, err := s.generatePublishedPackage(t.Context(), []packageReleaseInput{input})
	if err != nil {
		t.Fatal(err)
	}
	release := pkg.script("profit")
	if release == nil || release.SHA256 != scriptDigest(source) {
		t.Fatal("script was not frozen")
	}
	if err := s.applyPublishedPreview(t.Context(), "profit", &sample, pkg); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(sample.plannedPreview.HTML, "&lt;样本&gt;整体完成率仅80%") || strings.Contains(sample.plannedPreview.HTML, "<样本>") {
		t.Fatal("preview did not render escaped findings", sample.plannedPreview)
	}
	query := pagesOf([]engine.Row{{Data: body{"rate": "81", "org": "甲"}}}, []engine.Row{{Data: body{"rate": "80", "org": "乙", "secret": "hidden"}}, {Data: body{"rate": nil, "org": "丙"}}})
	result, n, err := s.completeAnalysis(t.Context(), query, *release, "全球利润", outputConclusions)
	if err != nil || n != 3 || result["records"] != nil || result["verification"] != "script_executed" {
		t.Fatal(result, n, err)
	}
	found := result["conclusions"].([]body)
	if len(found) != 1 || found[0]["summary"] != "乙整体完成率仅80%" || found[0]["evidence"].([]body)[0]["org"] != "乙" || found[0]["sourceRows"].([]int)[0] != 2 || authored != 1 {
		t.Fatal(found, authored)
	}
	sample.access = grant{Readable: []string{"o"}, Usable: []string{"o"}}
	if err := s.applyPublishedPreview(t.Context(), "profit", &sample, pkg); err == nil {
		t.Fatal("missing source authorization allowed")
	}
}
