package platform

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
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

type effectPreviewTestTx struct {
	pgx.Tx
	committed bool
}

func (tx *effectPreviewTestTx) Commit(context.Context) error {
	tx.committed = true
	return nil
}

func TestDatasetEffectFallbackRemainsSampleOnlyAndChecksAccess(t *testing.T) {
	table := engine.Table{ID: "tbl_fixture", SourceID: "src_fixture"}
	access := grant{Readable: []string{"field"}}
	sample := effectSample{table: table, access: access, name: "测试数据", Result: engine.Result{
		Rows: []engine.Row{{Data: map[string]any{"field": "已授权样本"}}},
	}}
	s := &Server{tables: map[string]engine.Table{table.ID: table}}
	for _, tc := range []struct {
		name        string
		sampleOnly  bool
		processOnly bool
		revoked     bool
	}{
		{name: "Pi unavailable"},
		{name: "explicit sample-only skips processing", sampleOnly: true},
		{name: "process-only writes no dataset conclusion", processOnly: true},
		{name: "revoked access rejects fallback", revoked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := sample
			tenant := newTenant("tenant_fixture", "样本", "formal", "analyst", map[string]grant{table.ID: access})
			tx := &effectPreviewTestTx{}
			rq := &request{r: httptest.NewRequest(http.MethodPost, "/preview", nil), tx: tx, tenant: &tenant, account: session{user: "analyst"}}
			binding, _ := s.resolveTable(&tenant, table.ID)
			data.scope = effectCardScope(binding.Table, access)
			rechecked := false
			result, err := s.renderDatasetEffect(rq, data, "场景", "预览设计", nil, "", tc.sampleOnly, tc.processOnly, func() error {
				rechecked = true
				if tc.revoked {
					delete(tenant.MemberGrants["analyst"], table.ID)
				}
				return nil
			})
			if !tx.committed || !rechecked {
				t.Fatalf("preview skipped transaction commit or access recheck: %v", err)
			}
			if tc.revoked {
				if err == nil || asProblem(err).Status != http.StatusForbidden || result.Sample != nil {
					t.Fatalf("revoked access exposed degraded data: %+v, %v", result, err)
				}
				return
			}
			if tc.processOnly {
				// No Pi call is made, so there is no fallback and no per-dataset text.
				if err != nil || result.Fallback != nil || result.Preview != nil || result.SampleCount != 1 || result.Sample["rows"] == nil {
					t.Fatalf("process-only must return the rows without a dataset conclusion: %+v, %v", result, err)
				}
				return
			}
			if err != nil || result.Fallback == nil || result.Fallback.Mode != "sample-only" || result.RowResult != nil || result.SampleKind != "source" ||
				result.Preview != nil || result.SampleCount != 1 || result.Sample["rows"] == nil {
				t.Fatalf("missing labeled sample-only result: %+v, %v", result, err)
			}
		})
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
}
