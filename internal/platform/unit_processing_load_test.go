package platform

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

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

// TestCompactResults: 数据集较多时只返回精简预览，保存的结果不变；数据集少时与以往一致。
func TestCompactResults(t *testing.T) {
	small := newRuleConfigMCPHandler(variedJob(2))
	out, _ := callProcess(small, monthly("d1", "L1"))
	if out["steps"] == nil || out["rows"].([]body)[0]["_src"] == nil {
		t.Fatalf("small unit changed: %v", out)
	}
	job := variedJob(6)
	for i := range 20 {
		job.inputs[0].Rows = append(job.inputs[0].Rows, body{"月份": fmt.Sprintf("2025-%02d", i), "金额": json.Number("1")})
	}
	h := newRuleConfigMCPHandler(job)
	out, ok := callProcess(h, monthly("d1", "L1"))
	rows := out["rows"].([]body)
	if !ok || len(rows) != compactRowLimit || out["rowCount"] != 22 || out["steps"] != nil || rows[0]["_src"] != nil || rows[0]["_row"] != 1 || out["rowsNotice"] == nil {
		t.Fatalf("compact = %v", out)
	}
	if p := h.processed[0]; len(p.Rows) != 22 || len(p.Lineage) != 22 || len(p.Steps) != 1 {
		t.Fatal("saved result must stay complete")
	}
	out, _ = callProcess(h, strings.Replace(monthly("d1", "L1"), `"name"`, `"limit":10,"name"`, 1))
	if len(out["rows"].([]body)) != 10 {
		t.Fatalf("explicit limit ignored: %v", out["returnedRows"])
	}
}

// TestBatchableHint: 逐个加工时列出适用同样规则的其余数据集；全部加工后不再提示。
func TestBatchableHint(t *testing.T) {
	job := variedJob(6)
	job.optimization.LogicCards = job.optimization.LogicCards[:1]
	job.optimization.LogicCards[0].DatasetIDs = []string{"s1", "s2", "s3", "s4"}
	h := newRuleConfigMCPHandler(job)
	out, _ := callProcess(h, monthly("d1", "L1"))
	if hint, _ := out["batchable"].(body); fmt.Sprint(hint["datasets"]) != "[d2 d3 d4]" {
		t.Fatalf("hint = %v", out["batchable"])
	}
	if _, ok := callProcess(h, `{"datasets":["d2","d3"],"steps":[{"op":"aggregate","ruleRef":"L1","groupBy":["月份"],"metrics":[{"alias":"合计","op":"sum","field":"金额"}]}]}`); !ok {
		t.Fatal("batch failed")
	}
	if out, _ = callProcess(h, monthly("d4", "L1")); out["batchable"] != nil {
		t.Fatalf("nothing left: %v", out["batchable"])
	}
}

// TestProcessingRelay: 返回内容过多且仍有规则未实现时才换会话；空提交只在给出 relay 后有效，新会话能看到已有结果并重新计数。
func TestProcessingRelay(t *testing.T) {
	submit := body{"title": "x", "sections": []any{}, "references": []any{}}
	process := func(h *ruleConfigMCPHandler, i int) body {
		return okBody(t, h.call(t.Context(), "process_dataset", json.RawMessage(monthly(fmt.Sprintf("d%d", i), fmt.Sprintf("L%d", i)))))
	}
	h := newRuleConfigMCPHandler(variedJob(3))
	okBody(t, callTool(t, h, "get_unit_context", body{}))
	if process(h, 1)["relay"] != nil {
		t.Fatal("short sessions do not relay")
	}
	if res := callTool(t, h, "submit_unit_conclusion", submit); !res.IsError || h.relayPending() {
		t.Fatal("an empty submission needs a relay offer")
	}
	h.served = relayRunes
	if process(h, 2)["relay"] == nil {
		t.Fatal("relay should be offered")
	}
	if out := okBody(t, callTool(t, h, "submit_unit_conclusion", submit)); out["accepted"] != true || !h.relayPending() || h.acceptedReport() != nil {
		t.Fatalf("relay submit = %v", out)
	}
	if h.startRelay() != 1 || h.startRelay() != 0 {
		t.Fatal("a relay is taken once")
	}
	if resume := okBody(t, callTool(t, h, "get_unit_context", body{}))["resume"].(body); len(resume["processedDatasets"].([]body)) != 2 || h.served >= relayRunes {
		t.Fatalf("resume = %v, served = %d", resume, h.served)
	}
	h.served = relayRunes
	if process(h, 3)["relay"] != nil {
		t.Fatal("no relay once every rule is implemented")
	}

	late := newRuleConfigMCPHandler(variedJob(3))
	late.served, late.unitDeadline = relayRunes, time.Now().Add(relayMinimum/2)
	if process(late, 1)["relay"] != nil {
		t.Fatal("no relay without enough time left")
	}
}

// TestRemainingRules: 每次加工后列出尚缺的规则与数据集，全部完成后提示核验；结果很多时续做说明合并列出。
func TestRemainingRules(t *testing.T) {
	job := variedJob(24)
	job.optimization.LogicCards = job.optimization.LogicCards[:2]
	var all []string
	for _, in := range job.inputs {
		all = append(all, in.Dataset)
	}
	job.optimization.LogicCards[0].DatasetIDs, job.optimization.LogicCards[1].DatasetIDs = all, all[:2]
	h := newRuleConfigMCPHandler(job)
	call := func(rule string, datasets ...string) body {
		return okBody(t, callTool(t, h, "process_dataset", body{"datasets": datasets, "name": rule, "steps": []body{
			{"op": "aggregate", "ruleRef": rule, "groupBy": []string{"月份"}, "metrics": []body{{"alias": "合计", "op": "sum", "field": "金额"}}}}}))
	}
	var ids []string
	for _, in := range job.inputs[:22] {
		ids = append(ids, in.ID)
	}
	out := call("L1", ids...)
	remaining := out["remaining"].([]body)
	if len(remaining) != 2 || remaining[0]["datasets"] != "d23、d24" || remaining[1]["datasets"] != "d1、d2" {
		t.Fatalf("remaining = %v", remaining)
	}
	if common := out["common"].(body); common["columns"] == nil || out["results"].([]body)[0]["columns"] != nil {
		t.Fatalf("shared content repeated: %v", out)
	}
	if size := encodedSize(out); size > 16<<10 {
		t.Fatalf("a batch of 22 returns %d bytes", size)
	}
	resume := okBody(t, h.getUnitContext())["resume"].(body)
	if groups := resume["processedGroups"].([]body); len(groups) != 1 || len(groups[0]["results"].([]string)) != 22 || resume["processedDatasets"] != nil {
		t.Fatalf("resume = %v", resume)
	}
	call("L1", "d23", "d24")
	if out = call("L2", "d1", "d2"); out["remaining"] != nil || !strings.Contains(fmt.Sprint(out["remainingNotice"]), "verify_processing") {
		t.Fatalf("nothing should remain: %v", out["remaining"])
	}
}

// TestRepeatedJoinIsReused: 含关联的步骤原样重交时沿用已有结果，不再逐次新建；关联键没有交集时说明原因，常量列写法可用。
func TestRepeatedJoinIsReused(t *testing.T) {
	h := newRuleConfigMCPHandler(variedJob(2))
	okBody(t, callTool(t, h, "process_dataset", body{"dataset": "d2", "name": "次表", "steps": []body{
		{"op": "sort", "orderBy": []body{{"field": "金额", "direction": "desc"}}}, {"op": "limit", "count": 1}, {"op": "derive", "field": "关联键", "expr": "1"}}}))
	join := func(left, right, replaces string) body {
		return okBody(t, callTool(t, h, "process_dataset", body{"dataset": "d1", "name": "差额", "replaces": replaces, "steps": []body{
			{"op": "limit", "count": 1}, {"op": "derive", "field": "关联键", "expr": "1"},
			{"op": "join", "with": "p1", "how": "inner", "on": []body{{"left": left, "right": right}}, "fields": []string{"金额"}, "prefix": "对方_"}}}))
	}
	first := join("月份", "关联键", "")
	if first["rowCount"] != 0 || !strings.Contains(fmt.Sprint(first["emptyJoin"]), "常量列") {
		t.Fatalf("empty join = %v", first)
	}
	if again := join("月份", "关联键", "p2"); again["reused"] != true || again["dataset"] != "p2" || len(h.processed) != 2 {
		t.Fatalf("identical join was rebuilt: %v", again)
	}
	if fixed := join("关联键", "关联键", "p2"); fixed["dataset"] != "p3" || fixed["rowCount"] != 1 || fixed["emptyJoin"] != nil {
		t.Fatalf("constant key join = %v", fixed)
	}
}

// TestBatchJoinPairsOwnResults: 批量加工的 join 写某个数据集的结果时，各数据集关联各自的同类结果；没有时提示，多份时退回。
func TestBatchJoinPairsOwnResults(t *testing.T) {
	h := newRuleConfigMCPHandler(variedJob(3))
	side := func(name string, datasets ...string) {
		okBody(t, callTool(t, h, "process_dataset", body{"datasets": datasets, "name": name, "steps": []body{
			{"op": "sort", "orderBy": []body{{"field": "金额", "direction": "desc"}}}, {"op": "limit", "count": 1}, {"op": "derive", "field": "关联键", "expr": "1"}}}))
	}
	join := func() mcpToolResult {
		return callTool(t, h, "process_dataset", body{"datasets": []string{"d1", "d2", "d3"}, "name": "差额", "steps": []body{
			{"op": "limit", "count": 1}, {"op": "derive", "field": "关联键", "expr": "1"},
			{"op": "join", "with": "p1", "on": []body{{"left": "关联键", "right": "关联键"}}, "fields": []string{"金额"}, "prefix": "对方_"}}})
	}
	withOf := func(p *processedDataset) string {
		var call struct{ Steps []struct{ With string } }
		if err := json.Unmarshal(p.Call, &call); err != nil {
			t.Fatal(err)
		}
		return call.Steps[2].With
	}
	side("最高", "d1", "d2") // p1、p2
	out := okBody(t, join())
	if withOf(h.processed[2]) != "p1" || withOf(h.processed[3]) != "p2" || withOf(h.processed[4]) != "p1" {
		t.Fatalf("with = %s %s %s", withOf(h.processed[2]), withOf(h.processed[3]), withOf(h.processed[4]))
	}
	if out["joinNotice"] == nil || out["sharedJoinNotice"] == nil {
		t.Fatalf("pairing should be explained: %v", out)
	}
	if h.processed[3].Rows[0]["对方_金额"] != h.processed[1].Rows[0]["金额"] {
		t.Fatalf("d2 joined another dataset's result: %v", h.processed[3].Rows)
	}
	side("最高", "d3")
	if out = okBody(t, join()); out["sharedJoinNotice"] != nil || withOf(h.processed[len(h.processed)-1]) != "p6" {
		t.Fatalf("d3 should use its own result: %v", out)
	}
}
