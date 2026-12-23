package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"rulehub/internal/engine"
)

func gradeOperator() engine.CustomOperator {
	return engine.CustomOperator{Code: "grade_sales", Name: "销售分级", Version: 2, Description: "按阈值分级", Category: "annotate", Output: "只保留达标的行，新增字段等级", Script: "def run(rows, params):\n    return rows",
		Parameters: []engine.ScriptParameter{{Name: "阈值", Type: "number", Required: true}, {Name: "标签", Type: "text", Default: "达标"}}}
}

// gradeRunner 代替执行器：筛出金额不低于阈值的行并加上等级；drop 为真时不保留行号。
func gradeRunner(t *testing.T, drop bool) scriptRunner {
	return func(_ context.Context, task scriptTask) (scriptResult, error) {
		if task.Params["阈值"] != json.Number("100") || task.Params["标签"] != "达标" || len(task.Decimals) != 1 || task.Decimals[0] != "金额" {
			t.Fatalf("%+v", task)
		}
		out := scriptResult{Columns: []string{"城市", "金额", "等级"}, Millis: 3}
		for _, row := range task.Rows {
			if amount, _ := row["金额"].(json.Number).Float64(); amount >= 100 {
				next := body{"城市": row["城市"], "金额": row["金额"], "等级": "达标"}
				if !drop {
					next["_row"] = json.Number(fmt.Sprint(row["_row"]))
				}
				out.Rows = append(out.Rows, next)
			}
		}
		return out, nil
	}
}

// TestCustomOperatorStep 核对脚本算子在加工步骤中的输入输出：业务名称与字段标识互换、血缘、参数、类型与后续步骤衔接。
func TestCustomOperatorStep(t *testing.T) {
	input := conclusionDatasetInput{ID: "d1", Columns: []engine.Column{{Field: "f_city", Label: "城市", Type: "string"}, {Field: "f_amt", Label: "金额", Type: "decimal"}},
		Rows: []body{{"f_city": "杭州", "f_amt": json.Number("80.5")}, {"f_city": "上海", "f_amt": json.Number("120.10")}, {"f_city": "北京", "f_amt": json.Number("300")}}}
	run := func(drop bool, args map[string]any, version int) (*processedDataset, error) {
		set := &scriptSet{ctx: context.Background(), list: []engine.CustomOperator{gradeOperator()}, run: gradeRunner(t, drop)}
		steps := []mcpProcessStep{{Op: "custom", Operator: "grade_sales", Version: version, Args: args}, {Op: "sort", OrderBy: []mcpDatasetOrder{{Field: "金额", Direction: "desc"}}}}
		if err := set.bind(steps); err != nil {
			return nil, err
		}
		return executeMCPProcess("p1", input, mcpProcessDatasetArgs{Steps: steps})
	}
	p, err := run(false, map[string]any{"阈值": "100"}, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Rows) != 2 || p.Rows[0]["f_city"] != "北京" || p.Rows[0]["等级"] != "达标" || fmt.Sprint(p.Lineage) != "[[3] [2]]" || p.trust() != "" {
		t.Fatalf("%+v %v", p.Rows, p.Lineage)
	}
	if len(p.Columns) != 3 || p.Columns[1].Field != "f_amt" || p.Columns[1].Type != "decimal" || p.Columns[2].Type != "string" {
		t.Fatalf("%+v", p.Columns)
	}
	p, err = run(true, map[string]any{"阈值": 100}, 2)
	if err != nil || fmt.Sprint(p.Lineage) != "[[1 2 3] [1 2 3]]" || p.trust() != "downgraded" {
		t.Fatal(err, p)
	}
	for _, bad := range []struct {
		args    map[string]any
		version int
		want    string
	}{{map[string]any{}, 2, "缺少参数「阈值」"}, {map[string]any{"阈值": "很多"}, 2, "应为数字"}, {map[string]any{"阈值": 1, "其他": 1}, 2, "没有名为「其他」"}, {map[string]any{"阈值": 1}, 1, "不存在或已停用"}} {
		if _, err := run(false, bad.args, bad.version); err == nil || !strings.Contains(err.Error(), bad.want) {
			t.Fatal(bad.want, err)
		}
	}
	// 没有绑定算子时（例如请求伪造 custom 步骤），步骤被拒绝。
	if _, err := executeMCPProcess("p1", input, mcpProcessDatasetArgs{Steps: []mcpProcessStep{{Op: "custom", Operator: "grade_sales", Version: 2}}}); err == nil {
		t.Fatal("unbound custom step must fail")
	}
	var none *scriptSet
	if none.bind([]mcpProcessStep{{Op: "filter"}}) != nil || none.bind([]mcpProcessStep{{Op: "custom"}}) == nil || none.cards() != nil {
		t.Fatal("no operators available")
	}
}

// TestCustomOperatorRelease 链路封存算子定义，重放与流程图只依赖封存内容。
func TestCustomOperatorRelease(t *testing.T) {
	d := gradeOperator()
	chain := &previewChain{Format: previewChainFormat, Inputs: map[string]string{"d1": "sales"}, Operators: []engine.CustomOperator{d},
		Calls: []previewCall{{ID: "p1", Args: json.RawMessage(`{"dataset":"d1","steps":[{"op":"custom","operator":"grade_sales","version":2,"args":{"阈值":100},"ruleRef":"L1"}]}`)}}}
	job := &unitAnalysisJob{scripts: &scriptSet{ctx: context.Background(), list: chain.Operators, run: gradeRunner(t, false)}}
	job.ids = map[string]string{"sales": "d1"}
	job.inputs = []conclusionDatasetInput{{ID: "d1", Dataset: "sales", Columns: []engine.Column{{Field: "城市", Label: "城市", Type: "string"}, {Field: "金额", Label: "金额", Type: "decimal"}}, Rows: []body{{"城市": "上海", "金额": json.Number("150")}}}}
	processed, err := replayPreviewChain(job, chain)
	if err != nil || len(processed) != 1 || processed[0].Rows[0]["等级"] != "达标" {
		t.Fatal(processed, err)
	}
	if _, err := replayPreviewChain(&unitAnalysisJob{inputs: job.inputs, ids: job.ids}, chain); err == nil {
		t.Fatal("a chain without its sealed operators must not run")
	}
	flow := chainFlow{Names: map[string]string{}}
	flow.addCalls(chain, chainDictionary{Datasets: map[string]string{"sales": "销售"}})
	if step := flow.Datasets[0].Steps[0]; step.Title != "销售分级 v2" || step.Summary != "阈值 100" {
		t.Fatalf("%+v", step)
	}
}

// TestNormalizeScript 校验必填信息、参数声明与夹带字段。
func TestNormalizeScript(t *testing.T) {
	d := gradeOperator()
	d.Steps = []engine.OperatorStep{{Op: "sort"}}
	out, err := normalizeOperator(d, nil)
	if err != nil || out.Version != 0 || out.Steps != nil || out.Parameters[1].Default != "达标" {
		t.Fatalf("%+v %v", out, err)
	}
	for name, change := range map[string]func(*engine.CustomOperator){
		"name":        func(d *engine.CustomOperator) { d.Name = " " },
		"description": func(d *engine.CustomOperator) { d.Description = "" },
		"output":      func(d *engine.CustomOperator) { d.Output = "" },
		"script":      func(d *engine.CustomOperator) { d.Script = "\n" },
		"category":    func(d *engine.CustomOperator) { d.Category = "其他" },
		"code":        func(d *engine.CustomOperator) { d.Code = "Grade" },
		"parameters":  func(d *engine.CustomOperator) { d.Parameters = []engine.ScriptParameter{{Name: "a b", Type: "text"}} },
	} {
		bad := gradeOperator()
		change(&bad)
		if _, err := normalizeOperator(bad, nil); err == nil || !strings.HasSuffix(asProblem(err).Field, name) {
			t.Fatal(name, err)
		}
	}
}

// TestScriptProof 凭证只对同一账号、同一内容在有效期内成立。
func TestScriptProof(t *testing.T) {
	s := &Server{cursorKey: []byte("test-key")}
	tenant := &tenantState{ID: "workspace"}
	rq := &request{tenant: tenant, account: session{user: "owner"}}
	d := gradeOperator()
	proof := s.scriptProof(rq, d, time.Now())
	if !s.proven(rq, d, proof) {
		t.Fatal("fresh proof")
	}
	changed := d
	changed.Script += "\n"
	if s.proven(rq, changed, proof) || s.proven(&request{tenant: tenant, account: session{user: "other"}}, d, proof) || s.proven(rq, d, s.scriptProof(rq, d, time.Now().Add(-time.Hour))) || s.proven(rq, d, "") {
		t.Fatal("proof must be bound to the definition, the account and its age")
	}
}

// TestScriptUsage 用法由编码与参数生成，交给编排智能体的步骤可以直接绑定；field 参数须是数据中的字段。
func TestScriptUsage(t *testing.T) {
	d := gradeOperator()
	d.Example = "任意文字"
	d.Parameters = []engine.ScriptParameter{{Name: "金额字段", Type: "field", Default: "金额"}, {Name: "阈值", Type: "number", Required: true}, {Name: "标签", Type: "text", Default: "达标"}}
	out, err := normalizeOperator(d, nil)
	if err != nil || out.Example != `.grade_sales("金额", "阈值", "达标")` {
		t.Fatal(out.Example, err)
	}
	d.Parameters[0].Default = nil
	if out, err = normalizeOperator(d, nil); err != nil || !out.Parameters[0].Required {
		t.Fatal("a field without default must be required", err)
	}
	d.Parameters[0].Default = "金额"
	d.Parameters[1].Default = json.Number("100.50")
	d.Parameters[1].Required = false
	if out, err = normalizeOperator(d, nil); err != nil || out.Example != `.grade_sales("金额", 100.5, "达标")` {
		t.Fatal(out.Example, err)
	}
	out.Version = 4
	card := scriptCard(out)
	raw, _ := json.Marshal([]any{card["step"]})
	var steps []mcpProcessStep
	if json.Unmarshal(raw, &steps) != nil || steps[0].Version != 4 || card["output"] != out.Output || card["category"] != "结果标注" || card["script"] != nil {
		t.Fatalf("%+v", card)
	}
	set := &scriptSet{ctx: context.Background(), list: []engine.CustomOperator{out}, run: func(_ context.Context, task scriptTask) (scriptResult, error) {
		if task.Params["金额字段"] != "金额" {
			t.Fatal(task.Params)
		}
		return scriptResult{}, nil
	}}
	for field, label := range map[string]string{"f_amt": "金额", "金额": "金额", "不存在": ""} {
		steps[0].Args["金额字段"] = field
		if err := set.bind(steps); err != nil {
			t.Fatal(err)
		}
		_, _, _, err := processCustom(nil, []engine.Column{{Field: "f_amt", Label: "金额", Type: "decimal"}}, steps[0])
		if errors.As(err, new(missingFieldError)) != (label == "") {
			t.Fatal(field, err)
		}
	}
}

// TestTrimHistory 只保留最近几轮并限制长度。
func TestTrimHistory(t *testing.T) {
	var history []scriptTurn
	for i := range 12 {
		history = append(history, scriptTurn{fmt.Sprint(i), strings.Repeat("长", 1200)})
	}
	got := trimHistory(history, 8)
	if len(got) != 8 || got[0].Requirement != "4" || len([]rune(got[7].Reply)) > 1001 || trimHistory(nil, 8) == nil {
		t.Fatal(len(got), got[0].Requirement)
	}
}

// TestScriptColumnType 覆盖整数、小数混用与类型不一致的推断。
func TestScriptColumnType(t *testing.T) {
	for want, values := range map[string][]any{
		"": {nil}, "integer": {json.Number("1"), nil}, "decimal": {json.Number("1"), json.Number("1.50")}, "boolean": {true}, "string": {json.Number("1"), "a"},
	} {
		rows := []processedRow{}
		for _, v := range values {
			rows = append(rows, processedRow{data: body{"x": v}})
		}
		if got := scriptColumnType(rows, "x"); got != want {
			t.Fatal(values, got, want)
		}
	}
}

// TestScriptAuthorHandler 编写技能经工具测试与提交：继续修改时编码不变，用户数据的取值不返回，未通过的提交退回，
// 最后一次照样交付，缺少口径时可以只提问题。
func TestScriptAuthorHandler(t *testing.T) {
	submission := func(extra string) json.RawMessage {
		return json.RawMessage(`{"name":"销售分级","code":"other_code","category":"annotate","description":"按阈值分级","output":"只保留达标的行，新增字段等级","parameters":[{"name":"阈值","type":"number","default":100}],"script":"def run(rows, params): return rows","test":{"rows":[{"金额":1}]}` + extra + `}`)
	}
	passed := true
	var tested scriptTest
	h := &scriptAuthorHandler{normalize: func(d engine.CustomOperator) (engine.CustomOperator, error) { return normalizeOperator(d, nil) }, request: body{"requirement": "分级"}, code: "grade_sales", rows: []body{{"金额": json.Number("88"), "客户": "机密客户"}}, test: func(d engine.CustomOperator, test scriptTest) (body, error) {
		tested = test
		if d.Code != "grade_sales" || d.Origin != "agent" {
			t.Fatalf("%+v", d)
		}
		if !passed {
			failure := &scriptFailure{Type: "ValueError", Message: "机密客户 无法转换", Line: 3}
			return body{"ok": false, "error": failure, "message": failure.Error(), "log": "机密客户"}, nil
		}
		return body{"ok": true, "inputRows": 1, "outputRows": 1, "rows": [][]any{{"机密客户"}}, "log": "机密客户"}, nil
	}}
	text := func(r mcpToolResult) string { return r.Content[0].Text }
	result := h.call(t.Context(), "test_operator", submission(""))
	if result.IsError || strings.Contains(text(result), "机密客户") || tested.Rows[0]["客户"] != "机密客户" {
		t.Fatal(text(result))
	}
	passed = false
	result = h.call(t.Context(), "test_operator", submission(""))
	if !result.IsError || strings.Contains(text(result), "机密客户") || !strings.Contains(text(result), "第 3 行出现 ValueError") {
		t.Fatal(text(result))
	}
	if result = h.call(t.Context(), "submit_operator", submission("")); !result.IsError || h.accepted() != nil {
		t.Fatal("a failing operator must be returned for repair")
	}
	if result = h.call(t.Context(), "submit_operator", submission(`,"summary":"已改","platformFinalSubmission":true`)); result.IsError || h.accepted().Summary != "已改" || h.accepted().Result["ok"] != false {
		t.Fatal(text(result))
	}
	passed = true
	if result = h.call(t.Context(), "submit_operator", submission("")); result.IsError || h.accepted().Definition.Code != "grade_sales" || len(h.accepted().Test.Rows) != 1 {
		t.Fatal(text(result))
	}
	if result = h.call(t.Context(), "submit_operator", json.RawMessage(`{"questions":["分界是否包含 100？"]}`)); result.IsError || len(h.accepted().Questions) != 1 {
		t.Fatal(text(result))
	}
	for range scriptAuthorTests {
		result = h.call(t.Context(), "test_operator", submission(""))
	}
	if !result.IsError || !strings.Contains(text(result), "次数已用完") {
		t.Fatal(text(result))
	}
}

// TestEveryMCPDomainReachable 各技能的 MCP 地址都能经内部地址到达对应的处理器；漏登记入口时返回 403 而不是要求令牌。
func TestEveryMCPDomainReachable(t *testing.T) {
	s := &Server{internalURL: "http://rulehub:8080"}
	for _, domain := range []string{mcpRuleConfigDomain, mcpAnalysisDomain, mcpRulePolishDomain, mcpRuleReviewDomain, mcpOutputPlanDomain, mcpScriptAuthorDomain, mcpComposeDomain} {
		r := httptest.NewRequest("POST", s.mcpEndpointURL(domain), strings.NewReader("{}"))
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != 401 || !strings.Contains(w.Body.String(), "missing execution token") {
			t.Errorf("%s: %d %s", domain, w.Code, w.Body.String())
		}
	}
}
