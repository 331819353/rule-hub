package platform

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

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
	if err := s.applyPublishedPreview(t.Context(), cfg, "profit", &sample, pkg, nil); err != nil {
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
	if err := s.applyPublishedPreview(t.Context(), cfg, "profit", &sample, pkg, nil); err == nil {
		t.Fatal("missing source authorization allowed")
	}
}
