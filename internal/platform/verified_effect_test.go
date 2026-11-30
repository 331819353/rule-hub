package platform

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"rulehub/internal/dbconnection"
	"rulehub/internal/engine"
)

func TestBudgetVerificationRequiresEveryGroupAndEveryValue(t *testing.T) {
	dailyRate, incorrectRate := "9198", "9199"
	total := dbconnection.BudgetAggregate{Rows: 3, Actual: "20613084", Budget: "22411200",
		Gap: "-1798116", Attainment: &dailyRate}
	period := total
	period.Period = "2026-11-28"
	input := []*budgetScriptDataset{{ID: "1", Name: "华东日度预实差", expected: []dbconnection.BudgetAggregate{period, total}}}
	result := budgetScriptResult{ScriptSHA256: strings.Repeat("a", 64), Datasets: []budgetScriptDisplay{
		{ID: "1", Views: []string{"overview"}, Groups: []dbconnection.BudgetAggregate{total, period}},
	}}
	verified, err := verifyBudgetScript(input, result)
	if err != nil || len(verified.Datasets) != 1 || verified.Datasets[0].Groups[0].Gap != "-1798116" {
		t.Fatalf("matching values did not produce a verified preview: %v", err)
	}
	for _, test := range []struct {
		name   string
		change func(*dbconnection.BudgetAggregate)
	}{
		{"wrong daily gap previously shown", func(group *dbconnection.BudgetAggregate) { group.Gap = "-2798116" }},
		{"wrong rate", func(group *dbconnection.BudgetAggregate) { group.Attainment = &incorrectRate }},
		{"missing rate", func(group *dbconnection.BudgetAggregate) { group.Attainment = nil }},
		{"duplicate group", func(group *dbconnection.BudgetAggregate) { group.Period = period.Period }},
		{"wrong row count", func(group *dbconnection.BudgetAggregate) { group.Rows = 2 }},
	} {
		t.Run(test.name, func(t *testing.T) {
			result.Datasets[0].Groups[0] = total
			test.change(&result.Datasets[0].Groups[0])
			_, err := verifyBudgetScript(input, result)
			var rejected *problem
			if !errors.As(err, &rejected) || rejected.Code != "CALCULATION_MISMATCH" {
				t.Fatalf("expected mismatch rejection, got %v", err)
			}
		})
	}
}

func TestRulePreviewConclusionsUseVerifiedGroupsAndConfiguredViews(t *testing.T) {
	rates := []string{"10000", "8000", "12000"}
	rows := []dbconnection.BudgetAggregate{
		{Rows: 2, Actual: "20000", Budget: "20000", Gap: "0", Attainment: &rates[0]},
		{Period: "2026-01", Channel: "线上", Rows: 1, Actual: "8000", Budget: "10000", Gap: "-2000", Attainment: &rates[1]},
		{Period: "2026-02", Channel: "线上", Rows: 1, Actual: "12000", Budget: "10000", Gap: "2000", Attainment: &rates[2]},
	}
	colors := true
	preview := oracleOnlyBudgetPreview("月度", []*budgetScriptDataset{{Name: "月度", partial: true, expected: rows, frozenGapColors: &colors}})
	dataset := &preview.Verification.Datasets[0]
	// Oracle-only and generated cards share the rule projection after verification.
	dataset.setRulePreviewConclusions([]string{"overview", "largestGaps", "trend"})
	if len(dataset.Conclusions) != 3 || !dataset.Partial {
		t.Fatalf("wrong scope or findings: %+v", dataset)
	}
	gap := dataset.Conclusions[1]
	if gap["kind"] != "largestBudgetGap" || !strings.Contains(gap["summary"].(string), "线上") || gap["evidence"].(body)["budgetGap"] != "-20.00" ||
		!hasStyledText(gap["summaryParts"].([]conclusionPart)) {
		t.Fatalf("wrong gap: %+v", gap)
	}
	trend := dataset.Conclusions[2]
	if trend["kind"] != "attainmentTrend" || !strings.Contains(trend["summary"].(string), "80.00% 和 120.00%") || len(trend["evidence"].([]body)) != 2 {
		t.Fatalf("wrong trend: %+v", trend)
	}
	dataset.GapColors = false
	dataset.setRulePreviewConclusions([]string{"overview"})
	if len(dataset.Conclusions) != 1 || dataset.Conclusions[0]["kind"] != "budgetStatus" || dataset.Conclusions[0]["summaryParts"] != nil {
		t.Fatalf("ignored current presentation rules: %+v", dataset.Conclusions)
	}
}

func TestBudgetCentsPreservesDecimalPrecision(t *testing.T) {
	if cents, ok := budgetCents("90071992547409.991"); ok {
		t.Fatalf("sub-cent amount accepted: %s", cents)
	}
	if cents, ok := budgetCents("-90071992547409.990"); !ok || cents != "-9007199254740999" {
		t.Fatalf("lost amount precision: %q", cents)
	}
}

func TestOracleOnlyBudgetPreviewKeepsVerifiedValuesWithoutClaimingScriptExecution(t *testing.T) {
	rate := "7500"
	total := dbconnection.BudgetAggregate{Rows: 1, Actual: "150", Budget: "200", Gap: "-50", Attainment: &rate}
	period := total
	period.Period = "2026-11-29"
	preview := oracleOnlyBudgetPreview("预实差", []*budgetScriptDataset{
		{ID: "1", Unit: "日度", Name: "预算", Grain: "day", partial: true, expected: []dbconnection.BudgetAggregate{period, total}},
	})
	dataset := preview.Verification.Datasets[0]
	if preview.Verification.ScriptSHA256 != "" || dataset.GapColors || len(dataset.Views) != 3 ||
		len(dataset.Groups) != 2 || dataset.Groups[0].Gap != "-50" || !dataset.Partial ||
		len(dataset.Conclusions) != 1 || !strings.Contains(dataset.Conclusions[0]["summary"].(string), "75.00%") {
		t.Fatalf("Oracle-only preview changed the verified facts or overstated execution: %+v", preview.Verification)
	}
}

func TestBudgetScriptInputUsesShanghaiDates(t *testing.T) {
	sample := effectSample{
		Result: engine.Result{Rows: []engine.Row{
			{Data: map[string]any{"period": "2026-10-31T16:00:00Z", "channel": "直销", "actual": "9.99", "budget": "10.00", "through": "2026-11-28T16:00:00Z"},
				SourceKey: []any{"2026-10-31T16:00:00Z", "DIRECT"}},
			{Data: map[string]any{"period": "2026-11-01", "channel": "渠道", "actual": "8.00", "budget": "6.00"}},
		}},
		budget: &budgetProfile{period: "period", channel: "channel", actual: "actual", budget: "budget", through: "through"},
	}
	for _, test := range []struct {
		monthly bool
		period  string
	}{{false, "2026-11-01"}, {true, "2026-11"}} {
		sample.budget.columns.Monthly = test.monthly
		input, keys, err := budgetScriptInput(sample, "1")
		if err != nil {
			t.Fatal(err)
		}
		if input.Rows[0].Period != test.period || input.Rows[1].Period != test.period ||
			input.Rows[0].Through != "2026-11-29" || input.Rows[1].Through != "" || keys[0][0] != "2026-10-31T16:00:00Z" {
			t.Fatalf("wrong calendar labels or changed primary keys: %+v, %v", input.Rows, keys)
		}
	}
}

func TestVerifiedBudgetScriptReuseChecksCurrentOracleGroups(t *testing.T) {
	const source = `(input) => ({ datasets: input.datasets })`
	var modelCalls, reuseCalls atomic.Int32
	var staleReuse, staleModel, repairModel atomic.Bool
	pi := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			Datasets      []budgetScriptDataset `json:"datasets"`
			IncludeScript bool                  `json:"includeScript"`
			ReuseScript   string                `json:"reuseScript"`
		}
		if r.URL.Path != "/internal/v1/rules/calculate" || r.Header.Get("Authorization") != "Bearer test-token" ||
			json.NewDecoder(r.Body).Decode(&input) != nil || len(input.Datasets) != 1 {
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		dataset := input.Datasets[0]
		result := budgetScriptResult{ScriptSHA256: digest(source), Datasets: []budgetScriptDisplay{
			{ID: dataset.ID, Views: []string{"channels", "overview"}, GapColors: true, Groups: referenceBudgetFixture(dataset.Rows)},
		}}
		feedback := r.Header.Get(piFeedbackHeader)
		if input.ReuseScript == "" {
			modelCalls.Add(1)
			if input.IncludeScript {
				result.Script = source
			}
			if feedback != "" && feedback != "calculation_mismatch" {
				t.Errorf("unexpected calculation feedback %q", feedback)
			}
			if staleModel.Load() || (repairModel.Load() && feedback == "") {
				result.Datasets[0].Groups[0].Actual = "0"
			}
		} else {
			reuseCalls.Add(1)
			if input.ReuseScript != source || feedback != "" {
				t.Error("unexpected cached script")
			}
			if staleReuse.Load() {
				result.Datasets[0].Groups[0].Actual = "0"
			}
		}
		_ = json.NewEncoder(w).Encode(result)
	}))
	defer pi.Close()
	server := &Server{}
	if err := server.ConfigurePiAgent(pi.URL, "test-token"); err != nil {
		t.Fatal(err)
	}
	dataset := &budgetScriptDataset{ID: "1", Name: "日度结果", Grain: "day", cacheScope: "tenant-user-grants-dataset"}
	timing := &topicPreviewTiming{}
	ctx := context.WithValue(context.Background(), topicPreviewTimingKey{}, timing)
	run := func(scope, actual, expectedStatus string, expectedModel, expectedReuse int32) {
		t.Helper()
		dataset.Rows = []budgetScriptRow{{Period: "2026-11-29", Channel: "门店", Actual: actual, Budget: "500"}}
		dataset.expected = referenceBudgetFixture(dataset.Rows)
		preview, err := server.runVerifiedEffect(ctx, "预实差", "按渠道", []*budgetScriptDataset{dataset}, scope)
		if err != nil {
			t.Fatal(err)
		}
		verified := preview.Verification.Datasets[0]
		if verified.Groups[0].Actual != actual || verified.Views[0] != "channels" || !verified.GapColors ||
			modelCalls.Load() != expectedModel || reuseCalls.Load() != expectedReuse || timing.budgetScriptCacheStatus != expectedStatus {
			t.Fatalf("wrong preview, script path or timing: %+v, %d/%d calls, %s", verified,
				modelCalls.Load(), reuseCalls.Load(), timing.budgetScriptCacheStatus)
		}
	}
	run("draft-1", "250", "miss", 1, 0)
	run("draft-1", "300", "hit", 1, 1)
	staleReuse.Store(true)
	run("draft-1", "350", "invalidated", 2, 2)
	staleReuse.Store(false)
	run("draft-1", "400", "hit", 2, 3)
	run("published-1", "400", "miss", 3, 3)
	dataset.cacheScope = "another-tenant-or-grant"
	run("published-1", "400", "miss", 4, 3)
	dataset.Rule = body{"style": "按时间展示"}
	run("published-1", "400", "miss", 5, 3)

	staleModel.Store(true)
	if _, err := server.runVerifiedEffect(ctx, "预实差", "按渠道", []*budgetScriptDataset{dataset}, "mismatch"); err == nil {
		t.Fatal("initial Oracle mismatch was accepted")
	}
	staleModel.Store(false)
	repairModel.Store(true)
	run("mismatch", "400", "miss", 9, 3)
	run("mismatch", "500", "hit", 9, 4)
}

func TestBudgetScriptCacheBounds(t *testing.T) {
	var cache budgetScriptCache
	cache.save("expired", "one")
	cache.entries["expired"].expiresAt = time.Now().Add(-time.Second)
	if cache.get("expired") != nil {
		t.Fatal("expired calculation script was reused")
	}
	cache.save("oldest", "two")
	cache.entries["oldest"].expiresAt = time.Now().Add(time.Minute)
	for i := 0; i < budgetScriptCacheCapacity; i++ {
		cache.save(strconv.Itoa(i), "other")
	}
	if len(cache.entries) != budgetScriptCacheCapacity || cache.get("oldest") != nil {
		t.Fatal("calculation script cache exceeded its capacity or retained its oldest entry")
	}
}
