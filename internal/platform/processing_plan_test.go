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

// planFields 是测试步骤的输出字段，第一个为粒度。
var planFields = map[string]string{"按月合计": "月份,合计", "高额判定": "月份,合计,等级", "占比": "月份,金额合计"}

// planArgs 组成一次执行的参数，为设计中已知的步骤各写一份输出。
func planArgs(recipes ...string) string {
	var outputs []string
	for _, name := range []string{"按月合计", "高额判定", "占比"} {
		if slices.ContainsFunc(recipes, func(r string) bool { return strings.Contains(r, `"name":"`+name+`"`) }) {
			outputs = append(outputs, name+":"+planFields[name])
		}
	}
	return `{"recipes":[` + strings.Join(recipes, ",") + `],"outputs":` + planOutputs(outputs...) + `}`
}

// runPlan 执行设计，返回内容与是否报错。
func runPlan(h *processingPlanHandler, recipes ...string) (body, bool) {
	res := h.call(context.Background(), "run_processing_plan", json.RawMessage(planArgs(recipes...)))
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
	// 设计随执行状态保存，撰写会话直接看到结果行。
	if inner.design == nil || inner.processed[0].Role != roleOutput {
		t.Fatalf("design = %+v", inner.design)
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
	out, ok = runPlan(h, planTotals, strings.Replace(planLevels, `"field":"合计"`, `"field":"总计"`, 1))
	errors, _ := out["errors"].([]body)
	if ok || len(errors) != 1 || errors[0]["recipe"] != "高额判定" || errors[0]["datasets"] != "d1" {
		t.Fatalf("errors = %v", out)
	}
	out, ok = runPlan(h, planTotals, planLevels)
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
		"unknown": {`{"name":"甲","input":"乙",` + step + `}`, "不在设计中"},
		"cycle":   {`{"name":"甲","input":"乙",` + step + `},{"name":"乙","input":"甲",` + step + `}`, "互相引用"},
		"id":      {`{"name":"p1",` + step + `}`, "业务名称"},
		"class":   {`{"name":"甲","datasets":["k9"],` + step + `}`, "k9"},
		"with":    {`{"name":"甲","datasets":["k1"],"steps":[{"op":"join","ruleRef":"L1","with":"p3","on":[{"left":"月份","right":"月份"}]}]}`, "既不是设计中的步骤名称"},
	} {
		h := newProcessingPlanHandler(newRuleConfigMCPHandler(planJob(6)))
		out, ok := runPlan(h, c.recipes)
		if raw, _ := json.Marshal(out); ok || !strings.Contains(string(raw), c.want) {
			t.Errorf("%s: %s", name, raw)
		}
	}
}

// TestPlanTools: 设计会话只提供编排与核对所需的工具。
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

// planAgent 模拟智能体服务：设计会话依次执行 plan 中的调用，撰写会话依次执行 write 中的调用。
type planAgent struct {
	t           *testing.T
	plan, write [][2]string
	sessions    []unifiedAgentRequest
}

// newPlanServer 启动平台与模拟的智能体服务。
func newPlanServer(t *testing.T, agent *planAgent) *Server {
	t.Helper()
	agent.t = t
	s := new(Server)
	platform := httptest.NewServer(s)
	t.Cleanup(platform.Close)
	service := httptest.NewServer(agent)
	t.Cleanup(service.Close)
	if err := s.ConfigureInternalURL(platform.URL); err != nil {
		t.Fatal(err)
	}
	if err := s.ConfigureAgent(service.URL, "test"); err != nil {
		t.Fatal(err)
	}
	return s
}

// ServeHTTP 执行一次会话，返回最后一次提交被接受的内容；没有被接受时按模型运行失败返回。
func (a *planAgent) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var req unifiedAgentRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		a.t.Errorf("agent request: %v", err)
		return
	}
	if req.Skill == mcpChainRecomputeDomain { // 独立重算与设计并行，另有测试
		http.Error(w, `{"error":"model_run_failed"}`, http.StatusBadGateway)
		return
	}
	a.sessions = append(a.sessions, req)
	calls := a.write
	if req.Skill == mcpProcessingPlanDomain {
		calls = a.plan
	} else if req.Skill != mcpRuleConfigDomain {
		a.t.Errorf("unexpected skill %s", req.Skill)
	}
	var conclusion any
	for _, call := range calls {
		payload := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, call[0], call[1])
		next, _ := http.NewRequestWithContext(r.Context(), http.MethodPost, req.MCPURL, bytes.NewReader([]byte(payload)))
		next.Header.Set("Content-Type", "application/json")
		next.Header.Set("Authorization", "Bearer "+req.ExecutionToken)
		res, err := http.DefaultClient.Do(next)
		if err != nil {
			a.t.Errorf("%s: %v", call[0], err)
			return
		}
		var answer struct {
			Result struct {
				StructuredContent map[string]any `json:"structuredContent"`
			} `json:"result"`
		}
		_ = json.NewDecoder(res.Body).Decode(&answer)
		res.Body.Close()
		conclusion = answer.Result.StructuredContent["conclusion"]
	}
	if conclusion == nil {
		http.Error(w, `{"error":"model_run_failed","reason":"stalled"}`, http.StatusBadGateway)
		return
	}
	_ = json.NewEncoder(w).Encode(conclusion)
}

// TestDesignThenWrite: 每个单元都先设计再撰写。会话没有提交时，计算齐全的结果仍予采用；缺少计算时说明原因，不启动撰写。
func TestDesignThenWrite(t *testing.T) {
	complete, partial := planArgs(planTotals, planLevels), planArgs(planTotals)
	write := [][2]string{{"submit_unit_conclusion", `{"title":"合计","platformFinalSubmission":true,"sections":[{"heading":"概览","layout":"bullets","items":["主题1表 2026-02 合计 15"]}],"references":[]}`}}
	for name, c := range map[string]struct {
		n      int
		plan   [][2]string
		writes bool
		code   string
	}{
		"小单元":  {2, [][2]string{{"run_processing_plan", complete}, {"submit_processing_plan", `{}`}}, true, ""},
		"没有提交": {4, [][2]string{{"run_processing_plan", complete}}, true, ""},
		"缺少计算": {4, [][2]string{{"run_processing_plan", partial}, {"submit_processing_plan", `{"platformFinalSubmission":true}`}}, false, "CALCULATION_INCOMPLETE"},
		"没有设计": {4, nil, false, "PI_RUN_FAILED"},
	} {
		t.Run(name, func(t *testing.T) {
			agent := &planAgent{plan: c.plan, write: write}
			s := newPlanServer(t, agent)
			job := planJob(c.n)
			job.meta = mcpSessionMeta{TenantID: "t1", Actor: "u1", Mode: "preview"}
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Minute)
			defer cancel()
			report, err := s.runUnitAnalysisStages(ctx, job)
			wrote := slices.ContainsFunc(agent.sessions, func(r unifiedAgentRequest) bool { return r.Skill == mcpRuleConfigDomain })
			if agent.sessions[0].Skill != mcpProcessingPlanDomain || wrote != c.writes {
				t.Fatalf("sessions = %+v", agent.sessions)
			}
			if !c.writes {
				if report != nil || err == nil || asProblem(err).Code != c.code {
					t.Fatalf("report = %+v err = %v", report, err)
				}
				return
			}
			if err != nil || report.Design == nil || len(report.Design.Outputs) != 2 || report.Verification.Status != verificationPassed {
				t.Fatalf("report = %+v err = %v", report, err)
			}
		})
	}
}

// TestWritingContext: 撰写会话直接看到各输出的结果行、粒度与用途，不列中间结果；结果很多时体积仍有上限。
func TestWritingContext(t *testing.T) {
	for _, n := range []int{4, 60} {
		h := newProcessingPlanHandler(newRuleConfigMCPHandler(planJob(n)))
		mustPlan(t, h, `{"recipes":[`+planTotals+","+planLevels+`],"outputs":`+planOutputs("高额判定:月份,合计,等级", "按月合计:月份,合计")+`}`)
		okBody(t, h.call(t.Context(), "submit_processing_plan", json.RawMessage(`{}`)))
		ctx := okBody(t, h.inner.getUnitContext())
		groups, _ := ctx["results"].([]body)
		if len(groups) != 2 || groups[0]["usedBy"] == nil || groups[0]["grain"] == nil {
			t.Fatalf("%d datasets: results = %v", n, groups)
		}
		if first := groups[0]["results"].([]body)[0]; len(first["rows"].([][]any)) != 2 || first["dataset"] == nil {
			t.Fatalf("result = %v", first)
		}
		if raw, _ := json.Marshal(ctx); utf8.RuneCount(raw) > writingContextRunes+1000 {
			t.Fatalf("%d datasets: context takes %d characters", n, utf8.RuneCount(raw))
		}
	}
	h := newProcessingPlanHandler(newRuleConfigMCPHandler(planJob(2)))
	h.inner.job.optimization.LogicCards[1].DatasetIDs = nil
	h.classes = h.inner.planClasses()
	mustPlan(t, h, `{"recipes":[`+strings.Replace(planTotals, `["k1","k2"]`, `["k1"]`, 1)+","+strings.Replace(planLevels, `"datasets":["k1"],`, "", 1)+`],"outputs":`+planOutputs("高额判定:月份,合计,等级")+`}`)
	okBody(t, h.call(t.Context(), "submit_processing_plan", json.RawMessage(`{}`)))
	if groups := okBody(t, h.inner.getUnitContext())["results"].([]body); len(groups) != 1 || groups[0]["name"] != "高额判定" {
		t.Fatalf("intermediate results are not for writing: %v", groups)
	}
}

// TestOutputProblems: 输出与用途不成立时逐项指出：漏列末端步骤、字段不存在、粒度重复、图形要求没有落实。
func TestOutputProblems(t *testing.T) {
	job := planJob(2)
	job.design = "## 走势\n用折线图展示每月合计。"
	recipes := `"recipes":[` + planTotals + "," + planLevels + `]`
	chart := func(from, grain, fields, use string) string {
		return fmt.Sprintf(`{"from":%q,"grain":[%s],"fields":[%s],"usedBy":[%s]}`, from, grain, fields, use)
	}
	const conclusion = `{"type":"conclusion","focus":"说明等级"}`
	const line = `{"type":"chart","intent":"每月合计走势","card":"line","basis":"用折线图展示每月合计"}`
	levels := chart("高额判定", `"月份"`, `"月份","合计","等级"`, conclusion)
	for name, c := range map[string]struct{ outputs, want string }{
		"没有输出":   {``, "输出"},
		"漏列末端步骤": {chart("按月合计", `"月份"`, `"月份","合计"`, line), "高额判定"},
		"字段不存在":  {levels + "," + chart("按月合计", `"月份"`, `"月份","总额"`, line), "没有字段「总额」"},
		"粒度不足":   {levels + "," + chart("按月合计", ``, `"月份","合计"`, line), "一行代表什么"},
		"缺少图形":   {levels + "," + chart("按月合计", `"月份"`, `"月份","合计"`, conclusion), "没有安排设计思路要求的"},
		"完整":     {levels + "," + chart("按月合计", `"月份"`, `"月份","合计"`, line), ""},
	} {
		h := newProcessingPlanHandler(newRuleConfigMCPHandler(job))
		out := okBody(t, h.call(t.Context(), "run_processing_plan", json.RawMessage(`{`+recipes+`,"outputs":[`+c.outputs+`]}`)))
		if issues := fmt.Sprint(out["outputIssues"]); c.want == "" && out["status"] != "passed" || c.want != "" && !strings.Contains(issues, c.want) {
			t.Errorf("%s: %v %s", name, out["status"], issues)
		}
	}
	// 现有数据做不到的要求写入 unmet：第一次请智能体确认，确认后通过并随设计保存。
	h := newProcessingPlanHandler(newRuleConfigMCPHandler(job))
	args := json.RawMessage(`{` + recipes + `,"outputs":[` + levels + "," + chart("按月合计", `"月份"`, `"月份","合计"`, conclusion) + `],"unmet":[{"basis":"用折线图展示每月合计","reason":"缺少日期"}]}`)
	if out := okBody(t, h.call(t.Context(), "run_processing_plan", args)); out["status"] != "failed" || !strings.Contains(fmt.Sprint(out["outputIssues"]), "再确认一次") {
		t.Fatalf("unmet = %v", out)
	}
	mustPlan(t, h, string(args))
	if len(h.ran.Unmet) != 1 {
		t.Fatalf("design = %+v", h.ran)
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
