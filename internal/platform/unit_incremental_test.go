package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// orchestrated 模拟一次已完成并保存的编排：逐个数据集加工，经 JSON 存取后作为下次的依据。
func orchestrated(t *testing.T, job *unitAnalysisJob) *incrementalBase {
	t.Helper()
	h := newRuleConfigMCPHandler(job)
	for i, in := range job.inputs {
		if out, ok := callProcess(h, monthly(in.ID, fmt.Sprintf("L%d", i+1))); !ok {
			t.Fatalf("process %s: %v", in.ID, out)
		}
	}
	verification := h.runVerification()
	report := &topicConclusionReport{Title: "上次", Verification: &verification, ProcessedDatasets: h.processedSummaries(), ChainInputs: h.chainInputs()}
	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	var stored *topicConclusionReport
	if err := json.Unmarshal(raw, &stored); err != nil {
		t.Fatal(err)
	}
	return &incrementalBase{state: newRuleState(job, nil), report: stored}
}

// rerun 为新的编排准备状态并尝试沿用。
func rerun(job *unitAnalysisJob, base *incrementalBase) (*ruleConfigMCPHandler, int) {
	job.previous, job.ruleState = base, newRuleState(job, nil)
	h := newRuleConfigMCPHandler(job)
	return h, h.seedUnchanged(context.Background())
}

// TestIncrementalReusesUnchangedDatasets: 只改一条规则时，其余数据集沿用步骤并在最新数据上重新计算，只剩改动的数据集待加工。
func TestIncrementalReusesUnchangedDatasets(t *testing.T) {
	base := orchestrated(t, variedJob(4))
	job := variedJob(4)
	job.optimization.LogicCards[1].Instruction = "按月份汇总并只保留金额大于 5 的明细"
	job.inputs[0].Rows[0]["金额"] = json.Number("777") // 数据已更新
	h, n := rerun(job, base)
	if n != 3 || len(h.processed) != 3 || h.seeded["d2"] {
		t.Fatalf("reused %d, results %d, seeded %v", n, len(h.processed), h.seeded)
	}
	if got := fmt.Sprint(h.processed[0].Rows[0]["合计"]); got != "777" {
		t.Fatalf("reused steps must run on current data, got %s", got)
	}
	reused := okBody(t, h.getUnitContext())["reusedResults"].(body)
	if len(reused["results"].([]body)) != 3 || !strings.Contains(reused["notice"].(string), "只需加工 d2，") {
		t.Fatalf("context = %v", reused["notice"])
	}
	if failures := verify(t, h, `{}`)["failures"].([]verificationIssue); len(failures) != 1 || failures[0].RuleRef != "L2" {
		t.Fatalf("only the changed rule is left: %+v", failures)
	}
	if out, ok := callProcess(h, monthly("d2", "L2")); !ok || out["dataset"] != "p4" {
		t.Fatalf("new result = %v", out)
	}
	if got := verify(t, h, `{}`); got["status"] == verificationFailed {
		t.Fatalf("failures = %v", got["failures"])
	}
}

// TestIncrementalFollowsRenumbering: 删除规则与数据集后编号前移，沿用的步骤改用新的编号，保存的调用同样可重放。
func TestIncrementalFollowsRenumbering(t *testing.T) {
	base := orchestrated(t, variedJob(4))
	job := variedJob(4)
	job.inputs, job.optimization.LogicCards = job.inputs[1:], job.optimization.LogicCards[1:]
	job.ids = map[string]string{}
	for i := range job.inputs {
		job.inputs[i].ID = fmt.Sprintf("d%d", i+1)
		job.ids[job.inputs[i].Dataset] = job.inputs[i].ID
	}
	h, n := rerun(job, base)
	if n != 3 || h.processed[0].Source != "d1" || !h.processed[0].citesRule("L1") || !strings.Contains(string(h.processed[0].Call), `"dataset":"d1"`) {
		t.Fatalf("reused %d: %+v", n, h.processed)
	}
	if got := verify(t, h, `{}`); got["status"] == verificationFailed {
		t.Fatalf("failures = %v", got["failures"])
	}
}

// TestIncrementalFallsBackToFullRun: 没有变化、上次未通过核验、规则适用于全部数据集或步骤不再可行时，都完整编排且不留下状态。
func TestIncrementalFallsBackToFullRun(t *testing.T) {
	change := func(job *unitAnalysisJob) { job.optimization.LogicCards[1].Instruction = "改动" }
	for name, prepare := range map[string]func(*unitAnalysisJob, *incrementalBase){
		"没有变化": func(*unitAnalysisJob, *incrementalBase) {},
		"上次有疑问": func(job *unitAnalysisJob, base *incrementalBase) {
			change(job)
			base.report.Verification.Status = verificationUnverified
		},
		"没有摘要": func(job *unitAnalysisJob, base *incrementalBase) { change(job); base.state = nil },
		"新增通用规则": func(job *unitAnalysisJob, base *incrementalBase) {
			job.optimization.LogicCards = append(job.optimization.LogicCards, engine.RuleCard{Title: "剔除", Instruction: "剔除空值"})
		},
		"字段已改名": func(job *unitAnalysisJob, base *incrementalBase) {
			for i := range job.inputs {
				job.inputs[i].Columns[1].Field = "总额"
			}
		},
		"断言不再通过": func(job *unitAnalysisJob, base *incrementalBase) {
			change(job)
			job.optimization.LogicCards[0].Assertions = []engine.RuleAssertion{{ID: "a1", Kind: engine.AssertionRowsMatch, DatasetID: "s1", Description: "只含一月",
				Conditions: []engine.AssertionCondition{{Field: "月份", Op: "eq", Value: "2026-01"}}}}
		},
	} {
		base, job := orchestrated(t, variedJob(3)), variedJob(3)
		prepare(job, base)
		if h, n := rerun(job, base); n != 0 || len(h.processed) != 0 || len(h.seeded) != 0 {
			t.Errorf("%s: reused %d, results %d", name, n, len(h.processed))
		}
	}
}
