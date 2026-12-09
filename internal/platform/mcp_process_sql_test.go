package platform

import (
	"strings"
	"testing"

	"rulehub/internal/engine"
)

func TestSQLStepComputesExactlyWithDowngradedLineage(t *testing.T) {
	// Median per channel: no declarative operator computes it.
	p := runSteps(t, channelWeeks(), mcpProcessStep{Op: "sql", RuleRef: "L1",
		SQL: `SELECT CHANNEL, median(GMV) AS 中位GMV, sum(PAYUSERS) / sum(VISITORS) * 100 AS 转化率 FROM input GROUP BY CHANNEL ORDER BY CHANNEL`})
	if len(p.Rows) != 2 || !p.sqlDowngraded() || p.trust() != "downgraded" {
		t.Fatalf("rows %v", p.Rows)
	}
	if got := cell(t, p, body{"CHANNEL": "直播"}, "中位GMV"); got != "120" {
		t.Fatalf("median = %s", got)
	}
	if got := cell(t, p, body{"CHANNEL": "搜索"}, "转化率"); !strings.HasPrefix(got, "2.5333") {
		t.Fatalf("rate = %s", got)
	}
	// Every row's lineage is the whole input: it cannot be traced further.
	for _, l := range p.Lineage {
		if len(l) != 6 {
			t.Fatalf("lineage %v", p.Lineage)
		}
	}
}

func TestSQLStepRefusesWritesAndOutsideAccess(t *testing.T) {
	for _, q := range []string{
		"DELETE FROM input",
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
	// A forbidden word inside a string literal is only a value.
	p := runSteps(t, channelWeeks(), mcpProcessStep{Op: "sql", SQL: `SELECT 'delete' AS 标记, count(*) AS n FROM input`})
	if cellText(p.Rows[0]["n"]) != "6" {
		t.Fatalf("rows %v", p.Rows)
	}
}

func TestSQLStepDowngradesVerification(t *testing.T) {
	in := channelWeeks()
	p := runSteps(t, in, mcpProcessStep{Op: "sql", RuleRef: "L1", SQL: `SELECT CHANNEL, sum(GMV) AS GMV FROM input WHERE CHANNEL = '直播' GROUP BY CHANNEL`})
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
