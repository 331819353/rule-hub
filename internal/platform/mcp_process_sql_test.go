package platform

import (
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// 任何新 SQL 步骤都要被拒绝，包括只读查询。历史证据仍按旧降级语义展示。
func TestSQLStepRefusesWritesAndOutsideAccess(t *testing.T) {
	for _, q := range []string{
		"SELECT * FROM input", "DELETE FROM input",
		"SELECT * FROM input; DROP TABLE input",
		"SELECT * FROM read_csv('/etc/passwd')",
		"COPY input TO '/tmp/x.csv'",
		"SELECT * FROM '/etc/passwd'",
		"WITH x AS (SELECT 1) SELECT getenv('HOME')",
		"ATTACH 'x.db'",
	} {
		_, err := executeMCPProcess("p1", channelWeeks(), mcpProcessDatasetArgs{Steps: []mcpProcessStep{{Op: "sql", SQL: q}}})
		if err == nil {
			t.Errorf("accepted %q", q)
		}
	}
}

// TestSQLStepDowngradesVerification 使用同一批输入通过 Go 求和，重放已归档的降级标记。
func TestSQLStepDowngradesVerification(t *testing.T) {
	in := channelWeeks()
	p := runSteps(t, in, mcpProcessStep{Op: "filter", Conditions: []mcpDatasetFilter{{Field: "CHANNEL", Op: "eq", Value: "直播"}}},
		mcpProcessStep{Op: "aggregate", RuleRef: "L1", GroupBy: []string{"CHANNEL"}, Metrics: []mcpDatasetMetric{{Op: "sum", Field: "GMV", Alias: "GMV"}}})
	p.Steps[len(p.Steps)-1].Op = "sql"
	card := logicCardRef{ID: "L1", Datasets: []string{"d1"}, AssertionSource: "polisher", Assertions: []engine.RuleAssertion{
		{ID: "a1", Kind: engine.AssertionRowsMatch, Conditions: []engine.AssertionCondition{{Field: "CHANNEL", Op: "eq", Value: "直播"}}},
		{ID: "a2", Kind: engine.AssertionTotal, ResultField: "GMV", Metric: "sum", SourceField: "GMV", Conditions: []engine.AssertionCondition{{Field: "CHANNEL", Op: "eq", Value: "直播"}}},
	}}
	report := verifyProcessing([]logicCardRef{card}, []conclusionDatasetInput{in}, []*processedDataset{p}, nil)
	if report.Downgraded != 1 {
		t.Fatalf("downgraded = %d", report.Downgraded)
	}
	statuses := map[string]string{}
	for _, a := range report.Rules[0].Assertions {
		statuses[a.ID] = a.Status
	}
	// The row check cannot run; the total (370 = 100+150+120) still can.
	if statuses["a1"] != assertionNotApplicable || statuses["a2"] != assertionPassed {
		t.Fatalf("statuses %v", statuses)
	}
	r := &topicConclusionReport{Verification: &report}
	if reasons := unverifiedReasons(r); len(reasons) != 1 || !strings.Contains(reasons[0], "SQL") {
		t.Fatalf("reasons %v", reasons)
	}
}
