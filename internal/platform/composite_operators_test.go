package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// compositeFixture 是设计稿中的「客户应收排名」：筛选、派生、汇总、排序、取前几，统一入参用在多个步骤。
func compositeFixture() engine.CustomOperator {
	var flow []map[string]any
	err := json.Unmarshal([]byte(`[
		{"op":"filter","conditions":[{"field":"{input:应收}","op":"gt","value":"{input:最低金额}"}]},
		{"op":"derive","field":"净应收","expr":"{input:应收} - {input:优惠}"},
		{"op":"aggregate","groupBy":["{input:客户}"],"metrics":[{"op":"sum","field":"净应收","alias":"净应收合计"}]},
		{"op":"sort","orderBy":[{"field":"净应收合计","direction":"desc"}]},
		{"op":"limit","count":"{input:前几名}"}]`), &flow)
	if err != nil {
		panic(err)
	}
	return engine.CustomOperator{Code: "customer_rank", Name: "客户应收排名", Description: "按客户汇总净应收并取前几名", Category: "order", Output: "每个客户一行，新增净应收合计", Flow: flow,
		Parameters: []engine.ScriptParameter{{Name: "客户", Type: "field"}, {Name: "应收", Type: "field"}, {Name: "优惠", Type: "field"}, {Name: "最低金额", Type: "number", Default: 0}, {Name: "前几名", Type: "number", Default: 10}}}
}

// compositeRows 是测试输入，金额含小数与空值。
func compositeRows() []body {
	var rows []body
	decoder := json.NewDecoder(strings.NewReader(`[{"客户名称":"甲","应收金额":100.10,"优惠金额":10},{"客户名称":"乙","应收金额":300,"优惠金额":0.05},{"客户名称":"甲","应收金额":50,"优惠金额":5},{"客户名称":"丙","应收金额":0,"优惠金额":0}]`))
	decoder.UseNumber()
	if err := decoder.Decode(&rows); err != nil {
		panic(err)
	}
	return rows
}

// TestCompositeOperator 确认组合算子按统一入参逐步执行，结果、血缘与逐步说明正确，换用默认值与其他取值都有效。
func TestCompositeOperator(t *testing.T) {
	d, err := normalizeOperator(compositeFixture(), nil)
	if err != nil || d.Script != "" || d.Example != `.customer_rank("客户", "应收", "优惠", 0, 10)` {
		t.Fatalf("%+v %v", d, err)
	}
	d.Version = 1
	rows := compositeRows()
	input := conclusionDatasetInput{ID: "d1", Columns: testColumns(rows), Rows: rows}
	run := func(args map[string]any) *processedDataset {
		set := &scriptSet{ctx: t.Context(), list: []engine.CustomOperator{d}}
		steps := []mcpProcessStep{{Op: "custom", Operator: d.Code, Version: 1, Args: args}}
		if err := set.bind(steps); err != nil {
			t.Fatal(err)
		}
		p, err := executeMCPProcess("p1", input, mcpProcessDatasetArgs{Steps: steps})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	fields := map[string]any{"客户": "客户名称", "应收": "应收金额", "优惠": "优惠金额"}
	p := run(fields)
	if len(p.Rows) != 2 || p.Rows[0]["客户名称"] != "乙" || fmt.Sprint(p.Rows[0]["净应收合计"]) != "299.95" || fmt.Sprint(p.Rows[1]["净应收合计"]) != "135.1" || fmt.Sprint(p.Lineage) != "[[2] [1 3]]" || p.trust() != "" {
		t.Fatalf("%+v %v", p.Rows, p.Lineage)
	}
	steps := p.Steps[0].Detail["steps"].([]body)
	if len(p.Steps) != 1 || len(steps) != 5 || steps[0]["inputRows"] != 4 || steps[0]["outputRows"] != 3 || steps[2]["name"] != "分组汇总" {
		t.Fatalf("%+v", p.Steps)
	}
	// 加工核验看到的是内部各步：截取使完整性无法核对，比率求和照样被拦下。
	if inner := expandSteps(p.Steps); len(inner) != 5 || inner[4].Op != "limit" || inner[4].Index != 1 || !truncatedSteps(p.Steps) || !aggregatesRows(p) {
		t.Fatalf("%+v", inner)
	}
	rate := *p
	rate.Columns = append([]engine.Column{{Field: "净应收", Label: "完成率(%)"}}, p.Columns...)
	var report verificationReport
	checkProcessingInvariants(&rate, input, &report)
	if len(report.Failures) != 1 || report.Failures[0].Code != invariantRateSummed {
		t.Fatalf("%+v", report.Failures)
	}
	fields["前几名"], fields["最低金额"] = 1, "60"
	if p = run(fields); len(p.Rows) != 1 || fmt.Sprint(p.Lineage) != "[[2]]" {
		t.Fatalf("%+v", p.Rows)
	}
	shown := compositeFlowSteps(d, map[string]any{"客户": "客户名称", "应收": "应收金额", "优惠": "优惠金额"})
	if len(shown) != 5 || shown[1].Detail["expr"] != "{应收金额} - {优惠金额}" || fmt.Sprint(shown[4].Detail["count"]) != "10" {
		t.Fatalf("%+v", shown)
	}
}

// TestCompositeSealsOperators 确认自订算子作为步骤时按版本封存，之后目录变化不影响执行；未保留行号的脚本使整个结果不能逐行追溯。
func TestCompositeSealsOperators(t *testing.T) {
	child := gradeOperator()
	d := compositeFixture()
	d.Parameters = []engine.ScriptParameter{{Name: "分界", Type: "number", Default: 100}}
	d.Flow = []map[string]any{{"op": "custom", "operator": "grade_sales", "version": 2, "args": map[string]any{"阈值": "{input:分界}"}}, {"op": "filter", "conditions": []any{map[string]any{"field": "等级", "op": "eq", "value": "达标"}}}}
	d, err := normalizeOperator(d, []engine.CustomOperator{child})
	if err != nil || len(d.Operators) != 1 || jsonFingerprint(d.Operators[0]) != jsonFingerprint(child) {
		t.Fatalf("%+v %v", d.Operators, err)
	}
	again, err := normalizeOperator(d, []engine.CustomOperator{child})
	if err != nil || jsonFingerprint(again) != jsonFingerprint(d) {
		t.Fatal("saving an unchanged definition must keep its fingerprint", err)
	}
	for _, drop := range []bool{false, true} {
		call := &scriptCall{definition: d, params: map[string]any{"分界": json.Number("100")}, set: &scriptSet{ctx: t.Context(), run: gradeRunner(t, drop)}}
		rows := []processedRow{{data: body{"城市": "杭州", "金额": json.Number("80")}, src: []int{1}}, {data: body{"城市": "上海", "金额": json.Number("120")}, src: []int{2}}}
		out, _, detail, err := processComposite(rows, []engine.Column{{Field: "城市", Label: "城市", Type: "string"}, {Field: "金额", Label: "金额", Type: "decimal"}}, call, nil)
		if err != nil || len(out) != 1 || detail["traced"] != !drop {
			t.Fatal(drop, out, detail, err)
		}
	}
	if _, err = normalizeOperator(d, nil); err == nil || !strings.Contains(err.Error(), "已停用") {
		t.Fatal(err)
	}
	nested := d
	nested.Code, nested.Version = "grade_sales", 2
	if _, err = normalizeOperator(d, []engine.CustomOperator{nested}); err == nil || !strings.Contains(err.Error(), "不能再放组合算子") {
		t.Fatal(err)
	}
}

// TestCompositeChecks 确认步骤数、入参类型、未使用或未声明的入参、关联与多余内容都被拒绝，并指出是哪一步。
func TestCompositeChecks(t *testing.T) {
	for want, change := range map[string]func(*engine.CustomOperator){
		"需要 2 至 8 个步骤":  func(d *engine.CustomOperator) { d.Flow = d.Flow[:1] },
		"「前几名」没有用在任何步骤": func(d *engine.CustomOperator) { d.Flow = d.Flow[:4] },
		"没有名为「门槛」":      func(d *engine.CustomOperator) { d.Flow[4]["count"] = "{input:门槛}" },
		"第 5 步「截取」：入参「客户」的类型不符，这里需要数字": func(d *engine.CustomOperator) { d.Flow[4]["count"] = "{input:客户}" },
		"这里需要字段":        func(d *engine.CustomOperator) { d.Flow[2]["groupBy"] = []any{"{input:前几名}"} },
		"不能关联其他数据集":     func(d *engine.CustomOperator) { d.Flow[3] = map[string]any{"op": "join", "with": "d2"} },
		"格式不正确":         func(d *engine.CustomOperator) { d.Flow[3]["sqlText"] = "select 1" },
		"不能直接引用分析单元的参数": func(d *engine.CustomOperator) { d.Flow[1]["expr"] = "{param:rate} * 2" },
		"这里需要固定内容": func(d *engine.CustomOperator) {
			d.Flow[0]["conditions"].([]any)[0].(map[string]any)["op"] = "{input:最低金额}"
		},
	} {
		d := compositeFixture()
		change(&d)
		if _, err := normalizeOperator(d, nil); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", want, err)
		}
	}
}

// TestLimitedCompleteness 确认「筛选后取前几名」能证明筛选没有漏行时核对通过，直接编排与组合算子一致；
// 不能证明或截取后再筛选时仍为无法核对，不产生新的失败。
func TestLimitedCompleteness(t *testing.T) {
	rows := compositeRows()
	input := conclusionDatasetInput{ID: "d1", Columns: testColumns(rows), Rows: rows}
	above := func(value int) []mcpDatasetFilter {
		return []mcpDatasetFilter{{Field: "应收金额", Op: "gt", Value: value}}
	}
	sorted := mcpProcessStep{Op: "sort", OrderBy: []mcpDatasetOrder{{Field: "应收金额", Direction: "desc"}}}
	d := compositeFixture()
	d.Parameters = []engine.ScriptParameter{{Name: "依据", Type: "field"}, {Name: "下限", Type: "number"}}
	d.Flow = []map[string]any{{"op": "filter", "conditions": []any{map[string]any{"field": "{input:依据}", "op": "gt", "value": "{input:下限}"}}}, {"op": "sort", "orderBy": []any{map[string]any{"field": "{input:依据}", "direction": "desc"}}}, {"op": "limit", "count": 1}}
	d, err := normalizeOperator(d, nil)
	if err != nil {
		t.Fatal(err)
	}
	d.Version = 1
	for name, tc := range map[string]struct {
		steps []mcpProcessStep
		want  string
	}{
		"direct":    {[]mcpProcessStep{{Op: "filter", Conditions: above(0)}, sorted, {Op: "limit", Count: 1}}, assertionPassed},
		"missed":    {[]mcpProcessStep{{Op: "filter", Conditions: above(60)}, sorted, {Op: "limit", Count: 1}}, assertionNotApplicable},
		"refined":   {[]mcpProcessStep{{Op: "filter", Conditions: above(0)}, sorted, {Op: "limit", Count: 2}, {Op: "filter", Conditions: above(200)}}, assertionNotApplicable},
		"composite": {[]mcpProcessStep{{Op: "custom", Operator: d.Code, Version: 1, Args: map[string]any{"依据": "应收金额", "下限": 0}}}, assertionPassed},
		"incorrect": {[]mcpProcessStep{{Op: "custom", Operator: d.Code, Version: 1, Args: map[string]any{"依据": "应收金额", "下限": 60}}}, assertionNotApplicable},
	} {
		if err := (&scriptSet{ctx: t.Context(), list: []engine.CustomOperator{d}}).bind(tc.steps); err != nil {
			t.Fatal(err)
		}
		p, err := executeMCPProcess("p1", input, mcpProcessDatasetArgs{Steps: tc.steps})
		if err != nil {
			t.Fatal(name, err)
		}
		if _, leaked := p.Steps[0].Detail[limitedRowsKey]; leaked {
			t.Fatal("the tracker must not be recorded")
		}
		got := evaluateAssertion(engine.RuleAssertion{ID: "a1", Kind: engine.AssertionCovers, Conditions: []engine.AssertionCondition{{Field: "应收金额", Op: "gt", Value: 0}}}, input, p)
		if got.Status != tc.want {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

// TestUseComposites 确认与组合算子逐步相同的内置步骤直接换成组合算子，取值与规则编号对应正确、结果不变；有任何差别时保持原样。
func TestUseComposites(t *testing.T) {
	d := compositeFixture()
	d.Parameters = []engine.ScriptParameter{{Name: "依据", Type: "field"}, {Name: "下限", Type: "number"}, {Name: "名次", Type: "number", Default: 10}}
	d.Flow = []map[string]any{{"op": "filter", "conditions": []any{map[string]any{"field": "{input:依据}", "op": "gte", "value": "{input:下限}"}}}, {"op": "sort", "orderBy": []any{map[string]any{"field": "{input:依据}", "direction": "desc"}}}, {"op": "limit", "count": "{input:名次}"}}
	d, err := normalizeOperator(d, nil)
	if err != nil {
		t.Fatal(err)
	}
	d.Version = 1
	rows := compositeRows()
	h := newRuleConfigMCPHandler(&unitAnalysisJob{inputs: []conclusionDatasetInput{{ID: "d1", Columns: testColumns(rows), Rows: rows}}, scripts: &scriptSet{ctx: t.Context(), list: []engine.CustomOperator{d}}})
	const same = `{"dataset":"d1","steps":[{"op":"filter","match":"all","ruleRef":"L1","conditions":[{"field":"应收金额","op":">=","value":50}]},{"op":"sort","ruleRef":"L2","orderBy":[{"field":"应收金额","direction":"desc"}]},{"op":"limit","ruleRef":"L2","count":2},{"op":"select","fields":["客户名称"]}]}`
	for _, other := range []string{strings.Replace(same, `"desc"`, `"asc"`, 1), strings.Replace(same, `{"field":"应收金额","direction"`, `{"field":"优惠金额","direction"`, 1), strings.Replace(same, `"match":"all"`, `"match":"any"`, 1)} {
		if raw, names := h.job.scripts.useComposites(json.RawMessage(other)); names != nil || string(raw) != other {
			t.Fatalf("%s: %v", other, names)
		}
	}
	plain := newRuleConfigMCPHandler(&unitAnalysisJob{inputs: h.job.inputs})
	direct, used := plain.processDataset(json.RawMessage(same)), h.processDataset(json.RawMessage(same))
	if direct.IsError || used.IsError || len(h.processed) != 1 {
		t.Fatalf("%+v %+v", direct, used)
	}
	got, want := h.processed[0], plain.processed[0]
	if len(got.Steps) != 2 || got.Steps[0].RuleRef != "L1、L2" || fmt.Sprint(got.Steps[0].Detail["args"]) != "map[下限:50 依据:应收金额 名次:2]" || got.Steps[1].Op != "select" {
		t.Fatalf("%+v", got.Steps)
	}
	if fmt.Sprint(got.Rows, got.Lineage, got.Columns) != fmt.Sprint(want.Rows, want.Lineage, want.Columns) || !strings.Contains(string(got.Call), `"operator":"customer_rank"`) {
		t.Fatalf("%+v %+v", got, want)
	}
	// 多出的并列次序不影响结果时同样换用，影响结果时保留原写法。
	tied := strings.Replace(same, `"direction":"desc"}]`, `"direction":"desc"},{"field":"客户名称","direction":"asc"}]`, 1)
	if r := h.processDataset(json.RawMessage(tied)); r.IsError || h.processed[1].Steps[0].Op != "custom" {
		t.Fatalf("%+v", h.processed[1].Steps)
	}
	rows[2]["应收金额"] = json.Number("100.10")
	rows[2]["客户名称"], rows[0]["客户名称"] = "丁", "戊"
	if r := h.processDataset(json.RawMessage(tied)); r.IsError || h.processed[2].Steps[0].Op != "filter" {
		t.Fatalf("%+v", h.processed[2])
	}
	// 一步标注多条规则时，每条规则都算已实现，且不会被当作不存在的编号。
	if len(implementations(h.processed[:1], "L1", "d1")) != 1 || len(implementations(h.processed[:1], "L2", "d1")) != 1 || len(implementations(h.processed[:1], "L3", "d1")) != 0 {
		t.Fatal("rule references")
	}
}

// TestTestComposite 确认测试逐步返回结果；写死输入字段、字段不存在与整数要求都指出出错的步骤。
func TestTestComposite(t *testing.T) {
	s := &Server{cursorKey: make([]byte, 32)}
	rq := &request{tenant: &tenantState{ID: "a"}, r: httptest.NewRequest("POST", "/", nil)}
	params := map[string]any{"客户": "客户名称", "应收": "应收金额", "优惠": "优惠金额"}
	test := func(change func(*engine.CustomOperator), extra map[string]any) body {
		d := compositeFixture()
		change(&d)
		d, err := normalizeOperator(d, nil)
		if err != nil {
			t.Fatal(err)
		}
		values := map[string]any{}
		for _, m := range []map[string]any{params, extra} {
			for key, value := range m {
				values[key] = value
			}
		}
		out, err := s.testComposite(rq, d, scriptTest{Rows: compositeRows(), Params: values}, func(context.Context, scriptTask) (scriptResult, error) { return scriptResult{}, nil })
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	out := test(func(*engine.CustomOperator) {}, nil)
	steps, _ := out["steps"].([]body)
	if out["ok"] != true || out["proof"] == "" || len(steps) != 5 || out["outputRows"] != 2 || fmt.Sprint(steps[1]["changes"]) != "map[added:[净应收] removed:[]]" {
		t.Fatalf("%+v", out)
	}
	for want, change := range map[string]func(*engine.CustomOperator){
		"第 2 步「派生字段」：直接使用了输入数据的字段「优惠金额」": func(d *engine.CustomOperator) {
			d.Flow[1]["expr"] = "{input:应收} - {优惠金额} - 0 * {input:优惠}"
		},
		"第 4 步「排序」：字段「不存在的」不存在": func(d *engine.CustomOperator) {
			d.Flow[3]["orderBy"].([]any)[0].(map[string]any)["field"] = "不存在的"
		},
	} {
		if out := test(change, nil); out["ok"] != false || !strings.Contains(out["message"].(string), want) {
			t.Errorf("%s: %v", want, out["message"])
		}
	}
	if out := test(func(*engine.CustomOperator) {}, map[string]any{"前几名": 1.5}); out["ok"] != false || out["step"] != 5 || !strings.Contains(out["message"].(string), "需要整数") {
		t.Errorf("%v", out["message"])
	}
	if out := test(func(*engine.CustomOperator) {}, map[string]any{"应收": "别的"}); out["ok"] != false || !strings.Contains(out["message"].(string), "不在数据中") {
		t.Errorf("%v", out["message"])
	}
}
