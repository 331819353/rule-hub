package platform

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

func TestRulePreviewSpanHTML(t *testing.T) {
	input := `<span class='line' style='color: #2457c5; font-weight: bold'>工单 &amp; 分析 <span class="warning">P1</span></span><span>50 条</span>`
	want := `<span class="line" style="color:#2457c5;font-weight:bold">工单 &amp; 分析 <span class="warning">P1</span></span><span>50 条</span>`
	if output, ok := sanitizeRulePreviewHTML(input); !ok || output != want {
		t.Fatalf("styled preview was not preserved: %v %s", ok, output)
	}
	for _, input := range []string{
		`<div>Wrong element</div>`,
		`<span data-unknown="value">Unknown attribute</span>`,
		`<span style="position:fixed">Unsupported style</span>`,
		`<span style="color:unknown">Unsupported color</span>`,
		`<span class="rule-flow-preview">Unsupported class</span>`,
		`<span><span>Unclosed</span>`,
		`Preview outside <span>span</span>`,
	} {
		if _, ok := sanitizeRulePreviewHTML(input); ok {
			t.Errorf("accepted invalid preview HTML: %s", input)
		}
	}
	if output, ok := sanitizeRulePreviewHTML(`<span>&lt;case&gt;</span>`); !ok || output != `<span>&lt;case&gt;</span>` {
		t.Fatalf("escaped source text was changed: %v %s", ok, output)
	}
}

func TestRulePreviewUsesSavedAnalysisAndParameterDefaults(t *testing.T) {
	cfg := engine.FixtureConfig(engine.TicketListTable)
	if got := rulePreviewAnalysis(cfg, nil); !strings.Contains(got, "排除测试工单") {
		t.Fatalf("legacy notes were not passed to Pi: %q", got)
	}
	if got := rulePreviewAnalysis(cfg, json.RawMessage(`{"analysisMarkdown":""}`)); got != "" {
		t.Fatalf("cleared analysis was replaced by older notes: %q", got)
	}
	if got := rulePreviewAnalysis(cfg, json.RawMessage(`{"analysisMarkdown":"## 统计优先级"}`)); got != "## 统计优先级" {
		t.Fatalf("current analysis missing: %q", got)
	}

	cfg.ParameterBindings[0].Default = "east"
	selected, err := rulePreviewDefaultParameters(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	params, err := engine.NormalizeParams(selected.Parameters(), selected.ParameterConstraints, nil)
	if err != nil || params["region"] != "east" || len(params) != 1 || !cfg.ParameterBindings[1].Required {
		t.Fatalf("preview did not apply defaults independently of the saved configuration: %v, %v", params, err)
	}

	cfg.DataScope.FixedFilter = &engine.Condition{
		All: []engine.Condition{{FieldID: "fld_created_at", Operator: "gte", Parameter: "startDate"}},
	}
	if _, err := rulePreviewDefaultParameters(cfg, nil); err == nil {
		t.Fatal("preview must not silently skip a parameterized filter without a default")
	}

	// Verify verifyEffectSample denies when grant is revoked.
	table := engine.Table{ID: "tbl_fixture", SourceID: "src_fixture"}
	access := grant{Readable: []string{"field"}}
	s := &Server{tables: map[string]engine.Table{table.ID: table}}
	tenant := newTenant("tenant_fixture", "样本", "formal", "analyst", map[string]grant{table.ID: access})
	rq := &request{r: httptest.NewRequest(http.MethodPost, "/preview", nil), tenant: &tenant, account: session{user: "analyst"}}
	sample := effectSample{table: table, access: access}
	if err := s.verifyEffectSample(rq, sample); err != nil {
		t.Fatalf("valid sample rejected: %v", err)
	}
	delete(tenant.MemberGrants["analyst"], table.ID)
	if err := s.verifyEffectSample(rq, sample); err == nil || asProblem(err).Status != http.StatusForbidden {
		t.Fatalf("revoked grant was not rejected: %v", err)
	}
}
