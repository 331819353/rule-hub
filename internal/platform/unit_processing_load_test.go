package platform

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// sameTableJob 是 n 个指向同一张表、数据相同的数据集，各有一条只适用于自己的规则。
func sameTableJob(n int) (*unitAnalysisJob, map[string]engine.Dataset) {
	job := variedJob(n)
	configured := map[string]engine.Dataset{}
	for i := range job.inputs {
		job.inputs[i].Rows = job.inputs[0].Rows
		scope := job.inputs[i].Dataset
		configured[scope] = engine.Dataset{DatasetID: scope, Name: job.inputs[i].Name, SourceID: "src", TableID: "tbl"}
	}
	return job, configured
}

// TestFoldIdenticalDatasets: 相同的数据集只加工一次，适用于各数据集的规则都由代表者实现，发布链路只引用代表者。
func TestFoldIdenticalDatasets(t *testing.T) {
	job, configured := sameTableJob(3)
	job.foldIdentical(configured)
	if len(job.inputs) != 1 || len(job.folded) != 2 {
		t.Fatalf("inputs %d, folded %+v", len(job.inputs), job.folded)
	}
	h := newRuleConfigMCPHandler(job)
	entry := okBody(t, h.getUnitContext())["datasets"].([]body)[0]
	if fmt.Sprint(entry["aliases"]) != "[主题2表 主题3表]" {
		t.Fatalf("aliases = %v", entry["aliases"])
	}
	for _, selector := range []string{"d3", "s3", "主题3表"} {
		if in, ok := h.resolveDataset(selector); !ok || in.ID != "d1" {
			t.Fatalf("%s resolves to %+v", selector, in.ID)
		}
	}
	if out, ok := callProcess(h, monthly("d1", "L1、L2、L3")); !ok {
		t.Fatalf("process: %+v", out)
	}
	if report := h.runVerification(); slices.ContainsFunc(report.Failures, func(f verificationIssue) bool { return f.Code == "RULE_NOT_IMPLEMENTED" }) {
		t.Fatalf("one result should implement every rule: %+v", report.Failures)
	}
	if got := h.chainInputs(); len(got) != 1 || got["d1"] != "s1" {
		t.Fatalf("chain inputs = %v", got)
	}
}

// TestFoldKeepsDifferentDatasets: 取数条件、数据或样式适用范围有任何不同都不合并。
func TestFoldKeepsDifferentDatasets(t *testing.T) {
	for name, change := range map[string]func(*unitAnalysisJob, map[string]engine.Dataset){
		"table": func(_ *unitAnalysisJob, c map[string]engine.Dataset) { d := c["s2"]; d.TableID = "other"; c["s2"] = d },
		"filter": func(_ *unitAnalysisJob, c map[string]engine.Dataset) {
			d := c["s2"]
			d.Filter = &engine.Condition{}
			c["s2"] = d
		},
		"rows": func(j *unitAnalysisJob, _ map[string]engine.Dataset) { j.inputs[1].Rows = j.inputs[1].Rows[:1] },
		"style": func(j *unitAnalysisJob, _ map[string]engine.Dataset) {
			j.optimization.StyleCards = []engine.RuleCard{{Title: "标红", RuleDatasetScope: engine.RuleDatasetScope{DatasetIDs: []string{"s2"}}}}
		},
		"unconfigured": func(_ *unitAnalysisJob, c map[string]engine.Dataset) { delete(c, "s1"); delete(c, "s2") },
	} {
		job, configured := sameTableJob(2)
		change(job, configured)
		if job.foldIdentical(configured); len(job.inputs) != 2 || len(job.folded) != 0 {
			t.Errorf("%s: folded %+v", name, job.folded)
		}
	}
}

// TestRepeatedJoinIsReused: 含关联的步骤原样重交时沿用已有结果；关联键没有交集时说明原因，常量列写法可用。
func TestRepeatedJoinIsReused(t *testing.T) {
	h := newRuleConfigMCPHandler(variedJob(2))
	run := func(args string) body {
		out, ok := callProcess(h, args)
		if !ok {
			t.Fatalf("process = %v", out)
		}
		return out
	}
	run(`{"dataset":"d2","name":"次表","steps":[{"op":"sort","orderBy":[{"field":"金额","direction":"desc"}]},{"op":"limit","count":1},{"op":"derive","field":"关联键","expr":"1"}]}`)
	join := func(left string) body {
		return run(fmt.Sprintf(`{"dataset":"d1","name":"差额","steps":[{"op":"limit","count":1},{"op":"derive","field":"关联键","expr":"1"},
			{"op":"join","with":"p1","how":"inner","on":[{"left":%q,"right":"关联键"}],"fields":["金额"],"prefix":"对方_"}]}`, left))
	}
	if first := join("月份"); first["rowCount"] != 0 || !strings.Contains(fmt.Sprint(first["emptyJoin"]), "常量列") {
		t.Fatalf("empty join = %v", first)
	}
	if again := join("月份"); again["reused"] != true || again["dataset"] != "p2" || len(h.processed) != 2 {
		t.Fatalf("identical join was rebuilt: %v", again)
	}
	if fixed := join("关联键"); fixed["dataset"] != "p3" || fixed["rowCount"] != 1 || fixed["emptyJoin"] != nil {
		t.Fatalf("constant key join = %v", fixed)
	}
}
