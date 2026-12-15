package platform

import (
	"encoding/json"
	"math/big"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// metamorphicRun executes steps on in and returns the metamorphic findings.
func metamorphicRun(t *testing.T, in conclusionDatasetInput, steps ...mcpProcessStep) []metamorphicFinding {
	t.Helper()
	args := mcpProcessDatasetArgs{Steps: steps}
	p, err := executeMCPProcess("p1", in, args)
	if err != nil {
		t.Fatal(err)
	}
	return metamorphicCheck(in, args, nil, p)
}

func TestMetamorphicFlagsTopNOverTies(t *testing.T) {
	// Two stores tie on sales; taking the top 2 depends on input order.
	in := conclusionDatasetInput{ID: "d1", Columns: []engine.Column{{Field: "STORE", Type: "string"}, {Field: "SALES", Type: "decimal"}},
		Rows: []body{{"STORE": "A", "SALES": json.Number("100")}, {"STORE": "B", "SALES": json.Number("80")},
			{"STORE": "C", "SALES": json.Number("80")}, {"STORE": "D", "SALES": json.Number("50")}}}
	findings := metamorphicRun(t, in,
		mcpProcessStep{Op: "sort", OrderBy: []mcpDatasetOrder{{Field: "SALES", Direction: "desc"}}},
		mcpProcessStep{Op: "limit", Count: 2})
	if len(findings) != 1 || findings[0].Relation != "permutation" {
		t.Fatalf("findings %+v", findings)
	}
	// A tie-breaking key makes it order independent.
	if f := metamorphicRun(t, in,
		mcpProcessStep{Op: "sort", OrderBy: []mcpDatasetOrder{{Field: "SALES", Direction: "desc"}, {Field: "STORE"}}},
		mcpProcessStep{Op: "limit", Count: 2}); len(f) != 0 {
		t.Fatalf("findings %+v", f)
	}
}

// TestMetamorphicRelationsHoldForEveryOperator is the engine self-test: a
// pipeline over every operator must satisfy every applicable relation.
func TestMetamorphicRelationsHoldForEveryOperator(t *testing.T) {
	week := mcpDatasetFilter{Field: "WEEK", Op: "eq", Value: "2026-W01"}
	pipelines := map[string][]mcpProcessStep{
		"filter+aggregate": {{Op: "filter", Conditions: []mcpDatasetFilter{{Field: "CHANNEL", Op: "eq", Value: "直播"}}},
			{Op: "aggregate", GroupBy: []string{"WEEK"}, Metrics: []mcpDatasetMetric{{Alias: "gmv", Op: "sum", Field: "GMV"}, {Alias: "n", Op: "count"},
				{Alias: "cvr", Op: "ratio_of_sums", Field: "PAYUSERS", Denominator: "VISITORS", Scale: 100}, {Alias: "top", Op: "max", Field: "GMV"}}}},
		"pivot":          {{Op: "pivot", GroupBy: []string{"CHANNEL"}, Field: "WEEK", Metrics: []mcpDatasetMetric{{Op: "sum", Field: "GMV"}}}},
		"window":         {{Op: "window", PartitionBy: []string{"CHANNEL"}, OrderBy: []mcpDatasetOrder{{Field: "WEEK"}}, Windows: []mcpWindowFunc{{Alias: "cum", Fn: "cumsum", Field: "GMV"}, {Alias: "prev", Fn: "lag", Field: "GMV"}, {Alias: "share", Fn: "share", Field: "GMV"}}}},
		"compare_period": {{Op: "compare_period", Period: "WEEK", Mode: "mom", PartitionBy: []string{"CHANNEL"}, Fields: []string{"GMV"}}, {Op: "filter", Conditions: []mcpDatasetFilter{week}}},
		"derive+sort":    {{Op: "derive", Field: "客单价", Expr: "round({GMV} / {PAYUSERS}, 2)"}, {Op: "sort", OrderBy: []mcpDatasetOrder{{Field: "客单价", Direction: "desc"}, {Field: "CHANNEL"}, {Field: "WEEK"}}}, {Op: "limit", Count: 3}},
		"group":          {{Op: "aggregate", GroupBy: []string{"CHANNEL"}, Metrics: []mcpDatasetMetric{{Op: "sum", Field: "GMV", Alias: "GMV"}}}},
	}
	for name, steps := range pipelines {
		if f := metamorphicRun(t, channelWeeks(), steps...); len(f) != 0 {
			t.Errorf("%s: %+v", name, f)
		}
	}
}

func TestMetamorphicScalingChecksLinearPipelines(t *testing.T) {
	steps := []mcpProcessStep{{Op: "aggregate", GroupBy: []string{"CHANNEL"}, Metrics: []mcpDatasetMetric{{Alias: "gmv", Op: "sum", Field: "GMV"}, {Alias: "avg", Op: "avg", Field: "GMV"}}}}
	if !linearPipeline(steps) {
		t.Fatal("aggregate should be linear")
	}
	if linearPipeline([]mcpProcessStep{{Op: "filter", Conditions: []mcpDatasetFilter{{Field: "GMV", Op: "gt", Value: 100}}}}) {
		t.Fatal("a numeric threshold is not linear")
	}
	// A broken result (one column neither scaled nor unchanged) is caught.
	in := channelWeeks()
	args := mcpProcessDatasetArgs{Steps: steps}
	p, err := executeMCPProcess("p1", in, args)
	if err != nil {
		t.Fatal(err)
	}
	p.Rows[0]["avg"] = "1"
	f, ok := scalingFinding(in, p, func(rows []body) (*processedDataset, error) {
		next := in
		next.Rows = rows
		return executeMCPProcess("p1", next, args)
	})
	if !ok || !strings.Contains(f.Message, "avg") {
		t.Fatalf("finding %+v %v", f, ok)
	}
}

func TestIrrelevantRowFailsFirstFilter(t *testing.T) {
	in := channelWeeks()
	args := mcpProcessDatasetArgs{Steps: []mcpProcessStep{{Op: "filter", Conditions: []mcpDatasetFilter{{Field: "GMV", Op: "gte", Value: 120}}}}}
	row, ok := irrelevantRow(in, args)
	if !ok || matchMCPFilter(row["GMV"], "gte", 120) {
		t.Fatalf("row %v", row)
	}
}

func TestRuleCoverageCountsApplicableRowsUsed(t *testing.T) {
	in := channelWeeks()
	// The rule applies to 直播 rows (3); the implementation used 2 of them.
	p := runSteps(t, in, mcpProcessStep{Op: "filter", RuleRef: "L1", Conditions: []mcpDatasetFilter{
		{Field: "CHANNEL", Op: "eq", Value: "直播"}, {Field: "WEEK", Op: "ne", Value: "2025-W52"}}})
	card := logicCardRef{ID: "L1", Datasets: []string{"d1"}, Assertions: []engine.RuleAssertion{
		{ID: "a1", Kind: engine.AssertionRowsMatch, DatasetID: "d1", Conditions: []engine.AssertionCondition{{Field: "CHANNEL", Op: "eq", Value: "直播"}}}}}
	report := verifyProcessing([]logicCardRef{card}, []conclusionDatasetInput{in}, []*processedDataset{p}, nil)
	cov := report.Rules[0].Coverage
	if len(cov) != 1 || cov[0].Basis != "assertions" || cov[0].ApplicableRows != 3 || cov[0].CoveredRows != 2 {
		t.Fatalf("coverage %+v", cov)
	}
	s := report.Coverage
	if s == nil || s.Rules != 1 || s.Implemented != 1 || s.Assertions != 1 || s.Passed != 1 || s.ApplicableRows != 3 || s.CoveredRows != 2 {
		t.Fatalf("summary %+v", s)
	}
}

func TestScaledCloseAllowsStorageRounding(t *testing.T) {
	// avg(1.0833, 2.0833, 0.4167) is stored as 1.194433; the scaled run
	// stores avg(7.5831, 14.5831, 2.9169) = 8.361033.
	a, _ := new(big.Rat).SetString("1.194433")
	b, _ := new(big.Rat).SetString("8.361033")
	if !scaledClose(a, big.NewRat(7, 1), b) {
		t.Fatal("rounding of stored averages must not count as non-linear")
	}
	c, _ := new(big.Rat).SetString("8.3611")
	if scaledClose(a, big.NewRat(7, 1), c) {
		t.Fatal("a real difference must still be caught")
	}
}
