package platform

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// orchestrated 模拟一次已完成并保存的编排：每个数据集一套步骤，经 JSON 存取后作为下次的依据。
func orchestrated(t *testing.T, job *unitAnalysisJob) *incrementalBase {
	t.Helper()
	h := newProcessingPlanHandler(newRuleConfigMCPHandler(job))
	var recipes, outputs []string
	for i, in := range job.inputs {
		name := fmt.Sprintf("合计%d", i+1)
		recipes = append(recipes, fmt.Sprintf(`{"name":%q,"datasets":[%q],"steps":[{"op":"aggregate","ruleRef":"L%d","groupBy":["月份"],"metrics":[{"alias":"合计","op":"sum","field":"金额"}]}]}`, name, in.ID, i+1))
		outputs = append(outputs, name+":月份,合计")
	}
	mustPlan(t, h, `{"recipes":[`+strings.Join(recipes, ",")+`],"outputs":`+planOutputs(outputs...)+`}`)
	okBody(t, h.call(t.Context(), "submit_processing_plan", json.RawMessage(`{}`)))
	verification := h.inner.runVerification()
	report := &topicConclusionReport{Title: "上次", Verification: &verification}
	h.inner.attachChain(report)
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

// rerun 用新的任务运行设计阶段，返回执行状态与智能体会话数。
func rerun(t *testing.T, job *unitAnalysisJob, base *incrementalBase, plan ...[2]string) (*ruleConfigMCPHandler, *planAgent) {
	t.Helper()
	job.previous, job.ruleState = base, newRuleState(job, nil)
	agent := &planAgent{plan: plan}
	s := newPlanServer(t, agent)
	h := newRuleConfigMCPHandler(job)
	if err := s.runProcessingDesign(t.Context(), job, h); err != nil {
		t.Fatal(err)
	}
	return h, agent
}

// TestInheritedDesignIsRepaired: 原有步骤不再通过核验、增加了数据集或改了设计思路时，由智能体在上次设计的基础上修改。
func TestInheritedDesignIsRepaired(t *testing.T) {
	added := `{"recipes":[{"name":"合计5","datasets":["d5"],"steps":[{"op":"aggregate","ruleRef":"L5","groupBy":["月份"],"metrics":[{"alias":"合计","op":"sum","field":"金额"}]}]}],"outputs":` +
		planOutputs("合计1:月份,合计", "合计2:月份,合计", "合计3:月份,合计", "合计4:月份,合计", "合计5:月份,合计") + `}`
	h, agent := rerun(t, variedJob(5), orchestrated(t, variedJob(4)), [2]string{"run_processing_plan", added}, [2]string{"submit_processing_plan", `{}`})
	if len(agent.sessions) != 1 || len(h.processed) != 5 {
		t.Fatalf("sessions %d, results %d", len(agent.sessions), len(h.processed))
	}

	reworded := variedJob(4)
	reworded.design += "\n另外说明整体情况。"
	if h, agent = rerun(t, reworded, orchestrated(t, variedJob(4)), [2]string{"run_processing_plan", `{"recipes":[]}`}, [2]string{"submit_processing_plan", `{}`}); len(agent.sessions) != 1 || len(h.processed) != 4 {
		t.Fatalf("a new design text needs the agent: %d sessions", len(agent.sessions))
	}
}

// TestInheritedDesignSettles: 删除规则与数据集后，其余步骤换成新的编号，在最新数据上重新执行并通过核验，不启动智能体。
func TestInheritedDesignSettles(t *testing.T) {
	base := orchestrated(t, variedJob(4))
	job := variedJob(4)
	job.inputs, job.optimization.LogicCards = job.inputs[1:], job.optimization.LogicCards[1:]
	job.ids = map[string]string{}
	for i := range job.inputs {
		job.inputs[i].ID = fmt.Sprintf("d%d", i+1)
		job.ids[job.inputs[i].Dataset] = job.inputs[i].ID
	}
	job.inputs[0].Rows[0]["金额"] = json.Number("777") // 数据已更新
	h, agent := rerun(t, job, base)
	if len(agent.sessions) != 0 || fmt.Sprint(h.processed[0].Rows[0]["合计"]) != "777" {
		t.Fatalf("%d sessions, rows = %v", len(agent.sessions), h.processed[0].Rows)
	}
	if len(h.processed) != 3 || h.processed[0].Source != "d1" || !h.processed[0].citesRule("L1") || !strings.Contains(string(h.processed[0].Call), `"dataset":"d1"`) {
		t.Fatalf("results = %+v", h.processed)
	}
	if got := verify(t, h, `{}`); got["status"] == verificationFailed {
		t.Fatalf("failures = %v", got["failures"])
	}
}

// TestDesignIsNotInherited: 没有变化、上次未通过核验或没有保存设计时，重新设计。
func TestDesignIsNotInherited(t *testing.T) {
	change := func(job *unitAnalysisJob) { job.optimization.LogicCards[1].Instruction = "改动" }
	for name, prepare := range map[string]func(*unitAnalysisJob, *incrementalBase){
		"没有变化": func(*unitAnalysisJob, *incrementalBase) {},
		"上次有疑问": func(job *unitAnalysisJob, base *incrementalBase) {
			change(job)
			base.report.Verification.Status = verificationUnverified
		},
		"没有摘要": func(job *unitAnalysisJob, base *incrementalBase) { change(job); base.state = nil },
		"没有设计": func(job *unitAnalysisJob, base *incrementalBase) { change(job); base.report.Design = nil },
	} {
		base, job := orchestrated(t, variedJob(3)), variedJob(3)
		prepare(job, base)
		job.previous, job.ruleState = base, newRuleState(job, nil)
		if d, notes, _ := job.inheritedDesign(); d != nil {
			t.Errorf("%s: inherited %d recipes (%s)", name, len(d.Recipes), notes)
		}
	}
	base, job := orchestrated(t, variedJob(3)), variedJob(3)
	change(job)
	job.previous, job.ruleState = base, newRuleState(job, nil)
	if d, notes, settled := job.inheritedDesign(); d == nil || !settled || !strings.Contains(notes, "d2") || !slices.ContainsFunc(d.Recipes, func(r planRecipe) bool { return r.Name == "合计1" }) {
		t.Fatalf("design = %+v notes = %s settled = %v", d, notes, settled)
	}
}
