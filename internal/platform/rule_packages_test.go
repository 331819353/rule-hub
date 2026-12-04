package platform

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"rulehub/internal/dbconnection"
)

func TestVerifiedBudgetBatchesRecomputeRateFromAmounts(t *testing.T) {
	rows := []budgetScriptRow{
		{Period: "2026-11", Channel: "甲", Actual: "1", Budget: "1", Through: "2026-11-20"},
		{Period: "2026-11", Channel: "甲", Actual: "49", Budget: "99", Through: "2026-11-28"},
		{Period: "2026-11", Channel: "乙", Actual: "-1", Budget: "32", Through: "2026-11-25"},
	}
	batches := [][]budgetScriptRow{rows[:1], rows[1:]}
	merged := budgetTotals{}
	for _, batch := range batches {
		for _, group := range referenceBudgetFixture(batch) {
			merged.add(budgetGroupKey{group.Period, group.Channel}, group.Actual, group.Budget, group.Through, group.Rows)
		}
	}
	result := merged.groups()
	if len(result) != 4 || result[0].Rows != 3 || result[0].Gap != "-83" ||
		result[0].Attainment == nil || *result[0].Attainment != "3712" || result[0].Through != "2026-11-28" {
		t.Fatalf("wrong totals across batches: %+v", result)
	}
	channel := slices.IndexFunc(result, func(group dbconnection.BudgetAggregate) bool { return group.Channel == "乙" })
	if channel < 0 || result[channel].Attainment == nil || *result[channel].Attainment != "-313" {
		t.Fatalf("wrong signed half rounding in channel results: %+v", result)
	}
}

func TestLargePublishedBudgetPageChecksEveryBatchBeforeMerging(t *testing.T) {
	var calls int
	const source = "verified budget fixture"
	pi := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Source  string
			Dataset budgetScriptDataset
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.Source != source || r.URL.Path != "/internal/v1/rules/execute-package" {
			t.Errorf("unexpected package request")
			http.Error(w, "bad package", 400)
			return
		}
		calls++
		result := budgetScriptResult{ScriptSHA256: scriptDigest(source), Datasets: []budgetScriptDisplay{{ID: in.Dataset.ID, Views: budgetViews, Groups: referenceBudgetFixture(in.Dataset.Rows)}}}
		raw, err := json.Marshal(result)
		if err != nil || len(raw) > 120<<10 {
			t.Errorf("oversized Pi response %d", len(raw))
		}
		w.Write(raw)
	}))
	defer pi.Close()
	s := &Server{}
	if err := s.ConfigurePiAgent(pi.URL, "test"); err != nil {
		t.Fatal(err)
	}
	script := publishedRuleScript{packageSource: packageSource{DatasetID: "day", Source: source}, Grain: "day", Views: budgetViews, SHA256: scriptDigest(source)}
	rows := []budgetScriptRow{}
	repeat := func(n int, month, channel, actual, budget, through string) {
		for range n {
			rows = append(rows, budgetScriptRow{Period: month, Channel: channel, Actual: actual, Budget: budget, Through: through})
		}
	}
	repeat(600, "2026-01", "A", "1", "1", "2026-01-15")
	repeat(600, "2026-01", "A", "49", "99", "2026-01-30")
	repeat(1, "2026-01", "B", "1", "32", "")
	repeat(101, "2026-02", "B", "-1", "0", "")
	repeat(1, "2026-02", "A", "3", "4", "2026-02-28")
	totals := budgetTotals{}
	n, err := s.verifyBudgetPage(t.Context(), script, "day", rows, referenceBudgetFixture(rows), totals)
	if err != nil || n != 1303 || calls < 6 {
		t.Fatalf("page verification rows=%d, calls=%d, error=%v", n, calls, err)
	}
	groups := totals.groups()
	var rate, zeroRate *string
	for _, g := range groups {
		if g.Period == "2026-01" && g.Channel == "A" {
			rate = g.Attainment
		}
		if g.Period == "2026-02" && g.Channel == "B" {
			zeroRate = g.Attainment
		}
	}
	if len(groups) != 7 || groups[0].Rows != 1303 || groups[0].Actual != "29903" || groups[0].Budget != "60036" || groups[0].Gap != "-30133" ||
		*groups[0].Attainment != "4981" || groups[0].Through != "2026-02-28" || rate == nil || *rate != "5000" || zeroRate != nil {
		t.Fatalf("global aggregates: %+v", groups)
	}
	findings := budgetConclusions(groups, budgetViews)
	var trends, gaps int
	for _, f := range findings {
		switch f["kind"] {
		case "attainmentTrend":
			trends++
			if f["direction"] != "up" || f["evidence"].([]dbconnection.BudgetAggregate)[1].Channel != "A" {
				t.Fatalf("wrong trend %+v", f)
			}
		case "largestBudgetGap":
			gaps++
			g := f["evidence"].(dbconnection.BudgetAggregate)
			if (g.Period == "2026-01" && g.Channel != "A") || (g.Period == "2026-02" && g.Channel != "B") {
				t.Fatalf("wrong largest gap %+v", f)
			}
		}
	}
	if trends != 1 || gaps != 2 {
		t.Fatalf("lost a global conclusion: %+v", findings)
	}
	out := body{}
	renderBudgetData(out, groups, budgetDataPlan{ID: "day", FirstLevel: "channel", OrderBy: "largestGap"})
	first := out["records"].([]body)[0]
	if first["channel"] != "A" || first["budgetGap"] != "-300.00" {
		t.Fatalf("wrong global order %+v", first)
	}

	// A source discrepancy in the final window must not publish any part of it.
	bad := referenceBudgetFixture(rows)
	bad[0].Rows--
	if _, err := s.verifyBudgetPage(t.Context(), script, "day", rows, bad, totals); err == nil || totals.groups()[0].Rows != 1303 {
		t.Fatal("merged a partially verified page")
	}

	// High-cardinality, long channel text requires smaller VM outputs even when
	// the source page contains fewer than 256 rows.
	rows = nil
	for i := range 170 {
		repeat(1, "2026-01", strings.Repeat("甲", 300)+strconv.Itoa(i), "1", "3", "")
	}
	before := calls
	if _, err := s.verifyBudgetPage(t.Context(), script, "day", rows, referenceBudgetFixture(rows), budgetTotals{}); err != nil || calls-before < 2 {
		t.Fatalf("adaptive Pi windows: %d %v", calls-before, err)
	}
}

func TestLargeBudgetTopicSummaryKeepsCompleteVerifiedTotals(t *testing.T) {
	rows := make([]budgetScriptRow, 1600)
	for i := range rows {
		rows[i] = budgetScriptRow{Period: "2026-01", Channel: strings.Repeat("渠", 130) + strconv.Itoa(i), Actual: "1", Budget: "3"}
	}
	groups := referenceBudgetFixture(rows)
	source := body{"name": "预算", "grain": "month", "groups": groups, "conclusions": budgetConclusions(groups, budgetViews)}
	sections := []body{{"sectionCode": "sales", "title": "销售", "datasets": []body{source}}}
	report, unitErr, reportErr := (&Server{}).produceTopicConclusions(t.Context(), "月报", serviceSkillDesign{TopicDesign: "汇总"}, budgetConclusionSkillID, sections)
	if reportErr != nil || !recoverableBudgetPresentationFailure(unitErr) || report == nil || report.Method != "verified-summary" ||
		len(report.Evidence) != 1 || report.Evidence[0].Values["sourceRowCount"] != "1600" || report.Evidence[0].Values["budgetRevenue"] != "48.00" {
		t.Fatalf("missing deterministic verified summary: %+v, %v, %v", report, unitErr, reportErr)
	}
}

func TestBudgetReleaseCorrectsGeneratedScriptWithoutChangingBusinessDraft(t *testing.T) {
	for _, alwaysWrong := range []bool{false, true} {
		t.Run(map[bool]string{false: "recovered", true: "repeated invalid script"}[alwaysWrong], func(t *testing.T) {
			rows := []budgetScriptRow{{Period: "2026-11", Channel: "直营", Actual: "90", Budget: "100"}}
			views := []string{"overview", "channels"}
			presentation := &budgetPresentation{GapColors: true, Views: views}
			inputs := []packageReleaseInput{{spec: publishedRuleScript{packageSource: packageSource{DatasetID: "sales"}, Grain: "month", Plan: &datasetExecutionPlan{Contract: budgetPackageContract, Budget: presentation}},
				input: &budgetScriptDataset{ID: "sales", Grain: "month", Rows: rows, expected: referenceBudgetFixture(rows)}, rule: body{"presentation": presentation}}}
			var attempts atomic.Int32
			pi := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/internal/v1/rules/generate-package":
					var in struct {
						Correction string
						Datasets   []struct {
							ID   string
							Rule struct{ Presentation *budgetPresentation }
						}
					}
					if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
						t.Error(err)
						return
					}
					attempt := attempts.Add(1)
					if len(in.Datasets) != 1 || in.Datasets[0].ID != "sales" || in.Datasets[0].Rule.Presentation == nil || !in.Datasets[0].Rule.Presentation.GapColors ||
						!slices.Equal(in.Datasets[0].Rule.Presentation.Views, views) || attempt == 1 && in.Correction != "" || attempt > 1 && !strings.Contains(in.Correction, "复算") {
						t.Errorf("incorrect retry contract: %+v", in)
					}
					source := "corrected"
					if alwaysWrong || attempt == 1 {
						source = "wrong"
					}
					_ = json.NewEncoder(w).Encode(body{"scripts": []packageSource{{DatasetID: "sales", Source: source}}})
				case "/internal/v1/rules/execute-package":
					var in struct {
						Source  string
						Dataset budgetScriptDataset
					}
					if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
						t.Error(err)
						return
					}
					groups := referenceBudgetFixture(in.Dataset.Rows)
					if in.Source == "wrong" && len(groups) > 0 {
						groups[0].Gap = "100000"
					}
					_ = json.NewEncoder(w).Encode(budgetScriptResult{ScriptSHA256: scriptDigest(in.Source), Datasets: []budgetScriptDisplay{{ID: in.Dataset.ID, GapColors: true, Views: views, Groups: groups}}})
				default:
					t.Error("unexpected service operation", r.URL.Path)
				}
			}))
			defer pi.Close()
			s := new(Server)
			if err := s.ConfigurePiAgent(pi.URL, "test"); err != nil {
				t.Fatal(err)
			}
			result, err := s.generateBudgetPackage(t.Context(), inputs)
			if alwaysWrong {
				if result != nil || err == nil || attempts.Load() != 2 {
					t.Fatalf("unverified result: %v, %v (%d attempts)", result, err, attempts.Load())
				}
				p := asProblem(err)
				if p.Code != "CALCULATION_MISMATCH" || p.Details["responsibility"] != "platform" {
					t.Fatal(p)
				}
			} else if err != nil || result == nil || result.script("sales").Source != "corrected" || attempts.Load() != 2 {
				t.Fatal(result, err, attempts.Load())
			}
		})
	}
}
