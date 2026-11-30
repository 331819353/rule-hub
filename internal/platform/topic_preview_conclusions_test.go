package platform

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"rulehub/internal/dbconnection"
	"rulehub/internal/engine"
)

func TestTopicEffectParamsApplyDefaultsAndAcceptOmittedRequiredValues(t *testing.T) {
	topic := topicConfig{
		SearchParameters: []topicSearchParameter{
			{Name: "day", Type: "date", Required: true, InputFormat: "YYYYMMDD"},
			{Name: "regions", ParameterID: "region", Type: "string", Shape: "list", Required: true},
		},
		AutomaticSearch: &topicAutomaticSearch{UnitParameters: []engine.Parameter{
			{Name: "count", Type: "integer", Default: 0, Required: true},
			{Name: "active", Type: "boolean", Default: false, Required: true},
			{Name: "category", Type: "string", Required: true},
		}},
	}
	defaults, err := topic.normalizeEffectParams(nil)
	if err != nil || !reflect.DeepEqual(defaults, map[string]any{"count": int64(0), "active": false}) {
		t.Fatalf("unexpected preview defaults: %v, %v", defaults, err)
	}
	override, err := topic.normalizeEffectParams(map[string]any{"day": "20261129", "regions": []any{"east"}, "active": true})
	if err != nil || override["day"] != "2026-11-29" || !reflect.DeepEqual(override["regions"], []any{"east"}) || override["active"] != true {
		t.Fatalf("unexpected preview overrides: %v, %v", override, err)
	}
	if _, err := topic.normalizeEffectParams(map[string]any{"day": "bad"}); err == nil {
		t.Fatal("an explicitly supplied invalid value should be rejected")
	}
	if _, err := topic.normalizeSearch(nil, nil, nil); err == nil || asProblem(err).Field != "params.regions" ||
		!topic.SearchParameters[0].Required || !topic.AutomaticSearch.UnitParameters[2].Required {
		t.Fatalf("preview changed the required external contract: %v", err)
	}
}

func TestTopicEmptySampleDistinguishesLimitedReadAndRuleFiltering(t *testing.T) {
	for _, tc := range []struct {
		result     engine.Result
		sourceRows int
		want       string
	}{
		{engine.Result{ScanLimited: true}, 0, "在本次已扫描的范围内没有匹配记录。"},
		{engine.Result{Truncated: true}, 0, "在本次已扫描的范围内没有匹配记录。"},
		{engine.Result{Truncated: true}, 4, "的本次样本经规则处理后没有保留记录。"},
	} {
		sample := effectSample{name: "渠道库存", Result: tc.result}
		if got := sample.emptyPreviewNotice("库存复核", tc.sourceRows); got != "库存复核 · 渠道库存"+tc.want {
			t.Errorf("unexpected notice for %+v: %s", tc, got)
		}
	}
}

func TestTopicPreviewSynthesizesUnitConclusionsWithVerifiedEvidence(t *testing.T) {
	var synthesisAttempts atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/internal/v1/rules/conclusions":
			var request struct {
				Skill    string              `json:"skill"`
				Design   serviceSkillDesign  `json:"design"`
				Datasets []conclusionDataset `json:"datasets"`
			}
			if json.NewDecoder(r.Body).Decode(&request) != nil {
				t.Error("could not decode unit conclusion request")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if request.Skill != budgetConclusionSkillID || request.Design.TopicDesign != "" ||
				len(request.Design.Units) != 2 || request.Design.Units[1].Design != "关注单日缺口" ||
				len(request.Datasets) != 2 || request.Datasets[0].Section != "monthly" || request.Datasets[1].Section != "daily" {
				t.Errorf("wrong unit scope or unit designs: %+v", request)
			}
			_, _ = w.Write([]byte(`{"evidenceIds":[]}`))
		case "/internal/v1/rules/topic-conclusion":
			var request struct {
				Topic    string                  `json:"topicDesign"`
				Datasets []topicConclusionSource `json:"datasets"`
			}
			if json.NewDecoder(r.Body).Decode(&request) != nil {
				t.Error("could not decode topic conclusion request")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if request.Topic != "突出直营门店的单日达成，请使用表格" || len(request.Datasets) != 2 {
				t.Errorf("wrong topic design or missing unit inputs: %+v", request)
			} else if len(request.Datasets[1].UnitConclusions) != 1 ||
				!strings.Contains(request.Datasets[1].UnitConclusions[0], "-20.00") ||
				len(request.Datasets[1].Rows) != 2 || request.Datasets[1].Rows[1][2] != "直营门店" {
				t.Errorf("did not include the unit's published facts and conclusions: %+v", request.Datasets[1])
			}
			feedback := r.Header.Get(piFeedbackHeader)
			if synthesisAttempts.Add(1) == 1 {
				if feedback != "" {
					t.Errorf("unexpected feedback on the initial topic request: %q", feedback)
				}
				_, _ = w.Write([]byte(`{"title":"直营门店经营亮点","sections":[{"heading":"单日达成","layout":"table","columns":["渠道","达成率","预算差额"],"rows":[["{{r3.channel}}","100.00%","{{r3.budgetGap}}"]]}]}`))
				return
			}
			if feedback != "topic_evidence" {
				t.Errorf("expected topic evidence feedback, got %q", feedback)
			}
			_, _ = w.Write([]byte(`{"title":"直营门店经营亮点","sections":[{"heading":"单日达成","layout":"table","columns":["渠道","达成率","预算差额"],"rows":[["{{r3.channel}}","{{r3.attainmentRate}}","{{r3.budgetGap}}"]]}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	s := &Server{}
	if err := s.ConfigurePiAgent(upstream.URL, "test-token"); err != nil {
		t.Fatal(err)
	}
	rate := "10367"
	effect := &verifiedBudgetEffect{Datasets: []verifiedBudgetDataset{
		{Name: "预算", Unit: "月度经营", SectionCode: "monthly", Grain: "month", Views: []string{"overview"},
			Groups: []dbconnection.BudgetAggregate{{Rows: 1, Actual: "10000", Budget: "10000", Gap: "0"}}},
		{Name: "预算", Unit: "日度经营", SectionCode: "daily", Grain: "day", Views: []string{"overview"}, Partial: true,
			Groups: []dbconnection.BudgetAggregate{
				{Rows: 1, Actual: "8000", Budget: "10000", Gap: "-2000"},
				{Rows: 1, Period: "2026-11-28", Channel: "直营门店", Actual: "7744648", Budget: "7470400", Gap: "274248", Attainment: &rate},
			}},
	}}
	design := serviceSkillDesign{TopicDesign: "突出直营门店的单日达成，请使用表格", Units: []serviceUnitDesign{
		{SectionCode: "monthly", Design: "对比累计预算"}, {SectionCode: "daily", Design: "关注单日缺口"},
	}}
	report, unitErr, topicErr := s.addTopicPreviewConclusions(t.Context(), "华东预实差", effect, design)
	if unitErr != nil || topicErr != nil {
		t.Fatalf("unit error: %v, topic error: %v", unitErr, topicErr)
	}
	want := [][]string{{"直营门店", "103.67%", "2742.48"}}
	if report == nil || len(report.Sections) != 1 || !reflect.DeepEqual(report.Sections[0].Rows, want) ||
		len(report.Evidence) != 1 || !report.Evidence[0].Partial || synthesisAttempts.Load() != 2 {
		t.Fatalf("topic report lost its requested form or verified evidence: %+v", report)
	}
	daily := effect.Datasets[1]
	if len(daily.Conclusions) != 1 || !strings.Contains(daily.Conclusions[0]["summary"].(string), "-20.00") ||
		daily.Groups[0].Gap != "-2000" || !daily.Partial {
		t.Fatalf("unit data and conclusion changed during topic synthesis: %+v", effect)
	}
}

func TestTopicConclusionRejectsUnverifiedValues(t *testing.T) {
	evidence := map[string]topicConclusionEvidence{"r1": {ID: "r1", Values: map[string]string{"attainmentRate": "91.98%"}}}
	for _, item := range []string{"达成率为 101%", "达成率为{{r2.attainmentRate}}", "达成率为{{r1.difference}}"} {
		report := topicConclusionReport{Title: "经营摘要", Sections: []topicConclusionBlock{
			{Heading: "达成情况", Layout: "bullets", Items: []string{item}},
		}}
		if report.resolve(evidence) {
			t.Fatalf("accepted unverified report text %q", item)
		}
	}
}

func TestTopicReportPreservesPartialMonthCoverage(t *testing.T) {
	evidence := map[string]topicConclusionEvidence{
		"r1": {ID: "r1", Values: map[string]string{"grain": "月度", "period": "2024-02", "dataThrough": "2024-02-28", "budgetGap": "-11.00"}},
		"r2": {ID: "r2", Values: map[string]string{"grain": "月度", "period": "2024-03", "dataThrough": "2024-03-31", "budgetGap": "-12.00"}},
	}
	for _, explicit := range []bool{true, false} {
		block := topicConclusionBlock{Heading: "月度", Layout: "table", Columns: []string{"期间", "差额"},
			Rows: [][]string{{"{{r1.period}}", "{{r1.budgetGap}}"}, {"{{r2.period}}", "{{r2.budgetGap}}"}}}
		if explicit {
			block.Columns = append(block.Columns, "统计截至")
			block.Rows[0] = append(block.Rows[0], "{{r1.dataThrough}}")
			block.Rows[1] = append(block.Rows[1], "{{r2.dataThrough}}")
		}
		report := topicConclusionReport{Title: "预算执行", Sections: []topicConclusionBlock{block}}
		if !report.resolve(evidence) {
			t.Fatal("report with verified dates must resolve")
		}
		rows := report.Sections[0].Rows
		if strings.Count(strings.Join(rows[0], " "), "2024-02-28") != 1 || rows[1][0] != "2024-03" {
			t.Fatalf("missing or duplicate cutoff for explicit=%v: %v", explicit, rows)
		}
	}
}
