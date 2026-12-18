package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"rulehub/internal/engine"
)

func gradeOperator() engine.CustomOperator {
	return engine.CustomOperator{Code: "grade_sales", Name: "销售分级", Version: 2, Description: "按阈值分级", Category: "annotate", Example: "阈值 100", Script: "def run(rows, params):\n    return rows",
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
	out, err := normalizeScript(d)
	if err != nil || out.Version != 0 || out.Steps != nil || out.Parameters[1].Default != "达标" {
		t.Fatalf("%+v %v", out, err)
	}
	for name, change := range map[string]func(*engine.CustomOperator){
		"name":        func(d *engine.CustomOperator) { d.Name = " " },
		"description": func(d *engine.CustomOperator) { d.Description = "" },
		"example":     func(d *engine.CustomOperator) { d.Example = "" },
		"script":      func(d *engine.CustomOperator) { d.Script = "\n" },
		"category":    func(d *engine.CustomOperator) { d.Category = "其他" },
		"code":        func(d *engine.CustomOperator) { d.Code = "Grade" },
		"parameters":  func(d *engine.CustomOperator) { d.Parameters = []engine.ScriptParameter{{Name: "a b", Type: "text"}} },
	} {
		bad := gradeOperator()
		change(&bad)
		if _, err := normalizeScript(bad); err == nil || !strings.HasSuffix(asProblem(err).Field, name) {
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
