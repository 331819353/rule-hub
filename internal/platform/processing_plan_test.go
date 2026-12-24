package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"rulehub/internal/engine"
)

// planJob 是 n 个字段相同的数据集：L1 适用于全部，L2 只适用于前半，因此恰好归为两类。
func planJob(n int) *unitAnalysisJob {
	job := variedJob(n)
	half := make([]string, 0, n/2)
	for i := 1; i <= n/2; i++ {
		half = append(half, fmt.Sprintf("s%d", i))
	}
	job.optimization.LogicCards = []engine.RuleCard{
		{Title: "按月汇总", Category: engine.CardCalculation, Instruction: "按月份汇总金额"},
		{Title: "高额判定", Category: engine.CardCalculation, Instruction: "合计大于 20 判定为高额，否则为正常", RuleDatasetScope: engine.RuleDatasetScope{DatasetIDs: half}},
	}
	return job
}

const (
	planTotals = `{"name":"按月合计","datasets":["k1","k2"],"steps":[{"op":"aggregate","ruleRef":"L1","groupBy":["月份"],"metrics":[{"alias":"合计","op":"sum","field":"金额"}]}]}`
	planLevels = `{"name":"高额判定","input":"按月合计","datasets":["k1"],"steps":[{"op":"derive","ruleRef":"L2","field":"等级","cases":[{"when":[{"field":"合计","op":"gt","value":20}],"value":"高额"}],"default":"正常"}]}`
)

// runPlan 执行方案，返回内容与是否报错。
func runPlan(h *processingPlanHandler, recipes ...string) (body, bool) {
	res := h.call(context.Background(), "run_processing_plan", json.RawMessage(`{"recipes":[`+strings.Join(recipes, ",")+`]}`))
	return res.StructuredContent.(body), !res.IsError
}

// TestPlanContextDoesNotGrow: 上下文按类给出，数据集增加只多出名称与行数。
func TestPlanContextDoesNotGrow(t *testing.T) {
	size := func(n int) int {
		h := newProcessingPlanHandler(newRuleConfigMCPHandler(planJob(n)))
		out := okBody(t, h.call(t.Context(), "get_unit_context", nil))
		if classes := out["datasetClasses"].([]body); len(classes) != 2 || out["datasets"] != nil || out["datasetRules"] != nil {
			t.Fatalf("%d datasets: classes = %v", n, classes)
		}
		return encodedSize(out)
	}
	small, large := size(18), size(100)
	if perDataset := (large - small) / 82; perDataset > 90 {
		t.Fatalf("context grows %d bytes per dataset (%d → %d)", perDataset, small, large)
	}
}

// TestPlanRunsOnEveryDataset: 两套步骤套用到 50 个数据集，数值与逐个加工一致，并入后可重放、可撰写。
func TestPlanRunsOnEveryDataset(t *testing.T) {
	const n = 50
	inner := newRuleConfigMCPHandler(planJob(n))
	h := newProcessingPlanHandler(inner)
	out, ok := runPlan(h, planLevels, planTotals) // 先后次序由引用决定
	if !ok || out["status"] != "passed" || out["results"] != n+n/2 {
		t.Fatalf("plan = %v", out)
	}
	if size := encodedSize(out); size > 4000 {
		t.Fatalf("result takes %d bytes", size)
	}
	if len(inner.processed) != 0 {
		t.Fatal("nothing is stored before the plan is confirmed")
	}
	okBody(t, h.call(t.Context(), "submit_processing_plan", json.RawMessage(`{}`)))
	if !h.finished() || len(inner.processed) != n+n/2 {
		t.Fatalf("adopted %d results", len(inner.processed))
	}
	if report := inner.runVerification(); report.Status == verificationFailed {
		t.Fatalf("verification = %+v", report.Failures)
	}
	// 逐个加工作对照，数值须完全相同。
	manual := newRuleConfigMCPHandler(planJob(n))
	for i := 1; i <= n; i++ {
		if out, ok := callProcess(manual, monthly(fmt.Sprintf("d%d", i), "L1")); !ok {
			t.Fatalf("process d%d: %v", i, out)
		}
	}
	for _, want := range manual.processed {
		at := slices.IndexFunc(inner.processed, func(p *processedDataset) bool { return p.Source == want.Source && p.citesRule("L1") })
		if got := inner.processed[at]; fmt.Sprint(got.Rows) != fmt.Sprint(want.Rows) || fmt.Sprint(got.Lineage) != fmt.Sprint(want.Lineage) {
			t.Fatalf("%s: %v, want %v", want.Source, got.Rows, want.Rows)
		}
	}
	// 发布重放依赖原始调用：上游编号须先于下游出现。
	seen := map[string]bool{}
	for _, p := range inner.processed {
		if strings.HasPrefix(p.Input, "p") && !seen[p.Input] {
			t.Fatalf("%s uses %s before it exists", p.ID, p.Input)
		}
		seen[p.ID] = true
	}
	// 并入之后仍可用原有工具补充加工。
	if out, ok := callProcess(inner, monthly("d1", "L1")); !ok {
		t.Fatalf("stepwise processing after the plan: %v", out)
	}
}

// TestPlanSamplesEachVerdict: 抽样为每种判定结果各附一行，靠后的行也不遗漏。
func TestPlanSamplesEachVerdict(t *testing.T) {
	job := planJob(6)
	job.inputs[0].Rows = nil
	for i, amount := range []string{"1", "2", "3", "99"} {
		job.inputs[0].Rows = append(job.inputs[0].Rows, body{"月份": fmt.Sprintf("2026-%02d", i+1), "金额": json.Number(amount)})
	}
	h := newProcessingPlanHandler(newRuleConfigMCPHandler(job))
	out, _ := runPlan(h, planTotals, planLevels)
	rows := out["recipes"].([]body)[1]["sample"].(body)["rows"].([]body)
	if len(rows) != 3 || rows[2]["等级"] != "高额" {
		t.Fatalf("sample = %v", rows)
	}
}

// TestPlanReportsProblems: 漏掉的规则列为 missing；同一错误只报一次并列出类；只重交要改的步骤即可通过。
func TestPlanReportsProblems(t *testing.T) {
	h := newProcessingPlanHandler(newRuleConfigMCPHandler(planJob(20)))
	out, ok := runPlan(h, planTotals)
	missing, _ := out["missing"].([]body)
	if !ok || out["status"] != "failed" || len(missing) != 1 || missing[0]["rule"] != "L2" || missing[0]["datasets"] != "k1" {
		t.Fatalf("missing = %v", out)
	}
	if res := h.call(t.Context(), "submit_processing_plan", json.RawMessage(`{}`)); !res.IsError || h.finished() {
		t.Fatal("an unverified plan must not be accepted")
	}
	out, ok = runPlan(h, strings.Replace(planLevels, `"field":"合计"`, `"field":"总计"`, 1))
	errors, _ := out["errors"].([]body)
	if ok || len(errors) != 1 || errors[0]["recipe"] != "高额判定" || errors[0]["datasets"] != "d1" {
		t.Fatalf("errors = %v", out)
	}
	out, ok = runPlan(h, planLevels)
	if !ok || out["status"] != "passed" {
		t.Fatalf("fixed = %v", out)
	}
	if first := out["recipes"].([]body)[0]; first["unchanged"] != true {
		t.Fatalf("unchanged recipes are not repeated: %v", first)
	}
	h.call(t.Context(), "declare_assertions", json.RawMessage(`{"ruleRef":"L2","assertions":[]}`))
	if res := h.call(t.Context(), "submit_processing_plan", json.RawMessage(`{}`)); !res.IsError {
		t.Fatal("new assertions need another run")
	}
}

// TestPlanJoinsOwnResults: with 写步骤名称时各数据集关联自己的结果，写「名称@d1」时都关联 d1 的结果。
func TestPlanJoinsOwnResults(t *testing.T) {
	join := func(with string) string {
		return fmt.Sprintf(`{"name":"占比","datasets":["k1","k2"],"steps":[{"op":"aggregate","ruleRef":"L1","groupBy":["月份"],"metrics":[{"alias":"金额合计","op":"sum","field":"金额"}]},{"op":"join","with":%q,"on":[{"left":"月份","right":"月份"}],"fields":["合计"],"prefix":"对照"}]}`, with)
	}
	for with, own := range map[string]bool{"按月合计": true, "按月合计@d1": false} {
		h := newProcessingPlanHandler(newRuleConfigMCPHandler(planJob(6)))
		if out, ok := runPlan(h, join(with), planTotals, planLevels); !ok || out["status"] != "passed" {
			t.Fatalf("%s: %v", with, out)
		}
		for source, id := range h.built["占比"] {
			at := slices.IndexFunc(h.last.processed, func(p *processedDataset) bool { return p.ID == id })
			row := h.last.processed[at].Rows[0]
			var joined any
			for field, value := range row {
				if strings.HasPrefix(field, "对照") {
					joined = value
				}
			}
			if same := fmt.Sprint(joined) == fmt.Sprint(row["金额合计"]); same != (own || source == "d1") {
				t.Fatalf("%s on %s: %v", with, source, row)
			}
		}
	}
}

// TestPlanRejectsBadReferences: 引用不存在、互相引用与编号式名称在执行前指出。
func TestPlanRejectsBadReferences(t *testing.T) {
	step := `"steps":[{"op":"limit","ruleRef":"L1","count":1}]`
	for name, c := range map[string]struct{ recipes, want string }{
		"unknown": {`{"name":"甲","input":"乙",` + step + `}`, "不在方案中"},
		"cycle":   {`{"name":"甲","input":"乙",` + step + `},{"name":"乙","input":"甲",` + step + `}`, "互相引用"},
		"id":      {`{"name":"p1",` + step + `}`, "业务名称"},
		"class":   {`{"name":"甲","datasets":["k9"],` + step + `}`, "k9"},
		"with":    {`{"name":"甲","datasets":["k1"],"steps":[{"op":"join","ruleRef":"L1","with":"p3","on":[{"left":"月份","right":"月份"}]}]}`, "既不是方案中的步骤名称"},
	} {
		h := newProcessingPlanHandler(newRuleConfigMCPHandler(planJob(6)))
		out, ok := runPlan(h, c.recipes)
		if raw, _ := json.Marshal(out); ok || !strings.Contains(string(raw), c.want) {
			t.Errorf("%s: %s", name, raw)
		}
	}
}

// TestPlanFallback: 方案没有完成时保留最近一次执行的结果，逐步加工从中继续；数据集少或已有结果时不启用。
func TestPlanFallback(t *testing.T) {
	inner := newRuleConfigMCPHandler(planJob(20))
	if !inner.planEligible() || newRuleConfigMCPHandler(planJob(4)).planEligible() {
		t.Fatal("plans are for units with many datasets")
	}
	h := newProcessingPlanHandler(inner)
	if h.salvage() != 0 {
		t.Fatal("nothing to keep yet")
	}
	runPlan(h, planTotals)
	if h.salvage() != 20 || inner.planEligible() {
		t.Fatalf("kept %d results", len(inner.processed))
	}
	resume, _ := okBody(t, inner.getUnitContext())["resume"].(body)
	if fmt.Sprint(resume["missingRules"]) != "[L2]" {
		t.Fatalf("resume = %v", resume["missingRules"])
	}
	// 接着补齐缺少的规则。
	if out, ok := callProcess(inner, `{"datasets":["d1","d2"],"steps":[{"op":"derive","ruleRef":"L2","field":"等级","cases":[{"when":[{"field":"金额","op":"gt","value":20}],"value":"高额"}],"default":"正常"}]}`); !ok {
		t.Fatalf("continue: %v", out)
	}
}

// TestPlanTools: 方案会话只提供编排与核对所需的工具。
func TestPlanTools(t *testing.T) {
	var names []string
	for _, tool := range newProcessingPlanHandler(newRuleConfigMCPHandler(planJob(6))).tools() {
		names = append(names, tool.Name)
	}
	for _, name := range []string{"get_unit_context", "query_dataset", "run_processing_plan", "submit_processing_plan"} {
		if !slices.Contains(names, name) {
			t.Errorf("missing %s in %v", name, names)
		}
	}
	for _, name := range []string{"process_dataset", "submit_unit_conclusion", "verify_processing"} {
		if slices.Contains(names, name) {
			t.Errorf("%s must not be offered", name)
		}
	}
}

// TestConfigureProcessingPlan: 默认启用，off 沿用逐步加工，其他取值报错。
func TestConfigureProcessingPlan(t *testing.T) {
	for mode, off := range map[string]bool{"": false, "on": false, "off": true} {
		s := &Server{}
		if err := s.ConfigureProcessingPlan(mode); err != nil || s.stepwiseProcessing != off {
			t.Errorf("%q: %v %v", mode, err, s.stepwiseProcessing)
		}
	}
	if (&Server{}).ConfigureProcessingPlan("maybe") == nil {
		t.Error("unknown modes are rejected")
	}
}

// TestRunProcessingPlan: 经由智能体服务与 MCP 入口走完全程。提交后采用；智能体没有提交时不报错，保留结果并回退；停用或时间不足时不发起会话。
func TestRunProcessingPlan(t *testing.T) {
	submit, sessions := true, 0
	s := new(Server)
	platform := httptest.NewServer(s)
	defer platform.Close()
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sessions++
		var req unifiedAgentRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Skill != mcpProcessingPlanDomain || !strings.HasSuffix(req.MCPURL, mcpProcessingPlanPath) {
			t.Errorf("agent request = %+v (%v)", req, err)
		}
		call := func(name, args string) {
			payload := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, name, args)
			next, _ := http.NewRequestWithContext(r.Context(), http.MethodPost, req.MCPURL, bytes.NewReader([]byte(payload)))
			next.Header.Set("Content-Type", "application/json")
			next.Header.Set("Authorization", "Bearer "+req.ExecutionToken)
			res, err := http.DefaultClient.Do(next)
			if err != nil || res.StatusCode != http.StatusOK {
				t.Errorf("%s: %v %v", name, res, err)
				return
			}
			res.Body.Close()
		}
		if !submit {
			call("run_processing_plan", `{"recipes":[`+planTotals+`]}`)
			http.Error(w, `{"error":"model_run_failed","reason":"stalled"}`, http.StatusBadGateway)
			return
		}
		call("run_processing_plan", `{"recipes":[`+planTotals+","+planLevels+`]}`)
		call("submit_processing_plan", `{}`)
		_, _ = w.Write([]byte(`{"submitted":true}`))
	}))
	defer agent.Close()
	if err := s.ConfigureInternalURL(platform.URL); err != nil {
		t.Fatal(err)
	}
	if err := s.ConfigureAgent(agent.URL, "test"); err != nil {
		t.Fatal(err)
	}
	run := func(timeout time.Duration) (bool, *ruleConfigMCPHandler) {
		ctx, cancel := context.WithTimeout(t.Context(), timeout)
		defer cancel()
		job := planJob(20)
		job.meta = mcpSessionMeta{TenantID: "t1", Actor: "u1", Mode: "preview"}
		handler := newRuleConfigMCPHandler(job)
		adopted, err := s.runProcessingPlan(ctx, job, handler)
		if err != nil {
			t.Fatal(err)
		}
		return adopted, handler
	}
	if adopted, h := run(20 * time.Minute); !adopted || len(h.processed) != 30 || sessions != 1 {
		t.Fatalf("adopted = %v, %d results, %d sessions", adopted, len(h.processed), sessions)
	}
	// 采用后不再开放加工，平台要求补做计算时除外。
	locked := func(h *ruleConfigMCPHandler) bool {
		res := callTool(t, h, "process_dataset", json.RawMessage(monthly("d1", "L1")))
		offered := slices.ContainsFunc(h.tools(), func(tool mcpToolDefinition) bool { return tool.Name == "process_dataset" })
		if offered == res.IsError {
			t.Errorf("offered = %v but error = %v", offered, res.IsError)
		}
		return res.IsError
	}
	_, planned := run(20 * time.Minute)
	if !locked(planned) {
		t.Fatal("processing stays open after the plan is adopted")
	}
	planned.repairing = []calculationGap{{Ref: "L1"}}
	if locked(planned) {
		t.Fatal("repairs need processing")
	}
	submit = false
	if adopted, h := run(20 * time.Minute); adopted || len(h.processed) != 20 || locked(h) {
		t.Fatalf("fallback: adopted = %v, %d results", adopted, len(h.processed))
	}
	before := sessions
	if adopted, _ := run(3 * time.Minute); adopted || sessions != before {
		t.Fatal("too little time for a plan")
	}
	s.stepwiseProcessing = true
	if adopted, _ := run(20 * time.Minute); adopted || sessions != before {
		t.Fatal("plans are switched off")
	}
}

// TestWriteWholeAfterPlan: 结果表很多时由一个会话撰写，核验不再提示分批；数量适中时照常分批。
func TestWriteWholeAfterPlan(t *testing.T) {
	for n, whole := range map[int]bool{12: false, 60: true} {
		h := newProcessingPlanHandler(newRuleConfigMCPHandler(planJob(n)))
		runPlan(h, planTotals, planLevels)
		okBody(t, h.call(t.Context(), "submit_processing_plan", json.RawMessage(`{}`)))
		if got := h.inner.writeWholeAfterPlan(); got != whole {
			t.Errorf("%d datasets: whole = %v", n, got)
		}
		if offered := verify(t, h.inner, `{}`)["batchWriting"] != nil; offered == whole {
			t.Errorf("%d datasets: batches offered = %v", n, offered)
		}
		// 撰写会话直接看到结果行，不必逐份查询；体积有上限。
		ctx := okBody(t, h.inner.getUnitContext())
		groups, _ := ctx["planResults"].([]body)
		if (len(groups) > 0) != whole {
			t.Errorf("%d datasets: plan results = %d groups", n, len(groups))
		}
		if raw, _ := json.Marshal(ctx); utf8.RuneCount(raw) > planContextRunes+1000 {
			t.Errorf("%d datasets: context takes %d characters", n, utf8.RuneCount(raw))
		}
		if whole {
			if first := groups[0]["results"].([]body)[0]; len(first["rows"].([][]any)) != 2 || first["dataset"] == nil {
				t.Errorf("result = %v", first)
			}
		}
		// 由一个会话撰写时，提交的结论不能被当作「加工完成」而丢弃。
		callTool(t, h.inner, "submit_unit_conclusion", draftOf("总体", "主题1表 2026-02 合计 15"))
		if handed := h.inner.handedOver() != nil; handed == whole {
			t.Errorf("%d datasets: handed off = %v", n, handed)
		}
	}
}

// TestLongRunsKeepTheirResult: 进度日志累计超过单份结果的上限时，仍能读到最后的结果。
func TestLongRunsKeepTheirResult(t *testing.T) {
	frame := `{"type":"data","data":{"stage":"executing","message":"` + strings.Repeat("x", 1000) + `"}}` + "\n"
	stream := strings.Repeat(frame, piOutputLimit/len(frame)*2) + `{"type":"complete","data":{"ok":true}}` + "\n"
	seen := 0
	out, err := readPiStream(strings.NewReader(stream), func(piActivity) error { seen++; return nil })
	if err != nil || string(out) != `{"ok":true}` || seen < piOutputLimit/1024 {
		t.Fatalf("out = %s, err = %v, %d logs", out, err, seen)
	}
}
