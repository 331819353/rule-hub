package platform

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// profitInput 是编码列与名称列分开的利润表，同比为比率。
func profitInput() conclusionDatasetInput {
	n := func(s string) json.Number { return json.Number(s) }
	return conclusionDatasetInput{ID: "d1", Name: "利润", Columns: []engine.Column{
		{Field: "entity", Label: "对象", Type: "string"}, {Field: "entity_name", Label: "对象名称", Type: "string"},
		{Field: "yl_sj", Label: "当月实际", Type: "decimal"}, {Field: "yl_tq", Label: "当月同期", Type: "decimal"}, {Field: "tb", Label: "同比", Type: "decimal"},
	}, Rows: []body{
		{"entity": "BU01", "entity_name": "Haier-制冷", "yl_sj": n("-120"), "yl_tq": n("-100"), "tb": n("-0.35")},
		{"entity": "BU02", "entity_name": "GEA-制冷", "yl_sj": n("80"), "yl_tq": n("90"), "tb": n("-0.26")},
		{"entity": "BU03", "entity_name": "FPA-制冷", "yl_sj": nil, "yl_tq": n("90"), "tb": nil},
	}}
}

// steps 解析一段步骤。
func parseSteps(t *testing.T, text string) []mcpProcessStep {
	t.Helper()
	var out []mcpProcessStep
	if err := decodeNumbers([]byte("["+text+"]"), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestCaseTextFillsFields 文案夹用字段与算式时写出实际取值，所引用的值为空时整段为空，后续筛选也按拼接后的文字判断。
func TestCaseTextFillsFields(t *testing.T) {
	processSocket(t)
	run := func(steps string) (*processedDataset, error) {
		return executeMCPProcess("p1", profitInput(), mcpProcessDatasetArgs{Dataset: "d1", Steps: parseSteps(t, steps)})
	}
	text := `{"op":"derive","field":"降幅","expr":"round(abs({tb}) * 100, 0)"},
		{"op":"derive","field":"文案","cases":[{"when":[{"field":"tb","op":"is_null"}],"value":"利润{当月实际}"},{"when":[{"field":"tb","op":"lt","value":-0.3}],"value":"{entity_name}同比-{降幅}%"}],"default":"差额{round({yl_sj} - {yl_tq}, 0)}万元"}`
	p, err := run(text)
	if err != nil {
		t.Fatal(err)
	}
	got := []any{p.Rows[0]["文案"], p.Rows[1]["文案"], p.Rows[2]["文案"]}
	if want := []any{"Haier-制冷同比-35%", "差额-10万元", nil}; !slices.Equal(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
	if p.Steps[1].Detail["nullRows"] != 1 {
		t.Fatalf("detail %v", p.Steps[1].Detail)
	}
	// 拼接后的文案继续参与筛选、分组、排序与再次引用。
	for cond, want := range map[string]int{
		`"op":"eq","value":"Haier-制冷同比-35%"`: 1, `"op":"starts_with","value":"HAIER"`: 1, `"op":"contains","value":"万元"`: 1,
		`"op":"is_null"`: 1, `"op":"in","value":["差额-10万元","无"]`: 1, `"op":"ne","value":"差额-10万元"`: 2, `"op":"gt","value":100`: 2,
	} {
		p, err := run(text + `,{"op":"filter","conditions":[{"field":"文案",` + cond + `}]}`)
		if err != nil || len(p.Rows) != want {
			t.Errorf("%s: %v %v", cond, err, p)
		}
	}
	p, err = run(text + `,{"op":"derive","field":"整句","cases":[{"when":[{"field":"文案","op":"is_not_null"}],"value":"其中{文案}"}],"default":"无"},
		{"op":"aggregate","groupBy":["整句"],"metrics":[{"op":"count","alias":"n"},{"op":"max","field":"文案","alias":"末"}]},{"op":"sort","orderBy":[{"field":"整句","direction":"desc"}]}`)
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, row := range p.Rows {
		lines = append(lines, fmt.Sprint(row["整句"], row["末"]))
	}
	slices.Sort(lines)
	if want := []string{"其中Haier-制冷同比-35%Haier-制冷同比-35%", "其中差额-10万元差额-10万元", "无<nil>"}; !slices.Equal(lines, want) {
		t.Fatalf("lines %v", lines)
	}
	p, err = run(text + `,{"op":"window","orderBy":[{"field":"entity","direction":"asc"}],"windows":[{"fn":"lag","field":"文案","alias":"上一条"}]}`)
	if err != nil || p.Rows[0]["上一条"] != nil || p.Rows[1]["上一条"] != "Haier-制冷同比-35%" {
		t.Errorf("lag: %v %v", err, p)
	}
	for _, bad := range []string{"同比{没有的字段}%", "同比{降幅", "-{yl_sj}", "{round({没有}, 0)}万元"} {
		if _, err := run(`{"op":"derive","field":"文案","cases":[{"when":[{"field":"tb","op":"lt","value":0}],"value":"` + bad + `"}]}`); err == nil {
			t.Errorf("%s 应报错", bad)
		}
	}
}

// TestConditionComparesFields 比较值写成「{字段}」时与同一行的另一字段比较，且引擎与逐行判断的结果一致。
func TestConditionComparesFields(t *testing.T) {
	processSocket(t)
	input, _ := processInputs(7, 60)
	for _, pair := range [][2]string{{"金额", "目标"}, {"编码", "混合"}, {"城市", "产品"}, {"细率", "月1"}, {"期间", "月份"}} {
		for _, op := range []string{"eq", "ne", "gt", "gte", "lt", "lte"} {
			cond := mcpDatasetFilter{Field: pair[0], Op: op, Value: "{" + pair[1] + "}"}
			conds, err := compileFilterConditions(input.Columns, input.Rows, []mcpDatasetFilter{cond})
			if err != nil {
				t.Fatal(err)
			}
			want := 0
			for _, row := range input.Rows {
				if matchConditions(row, conds, false) {
					want++
				}
			}
			p, err := executeMCPProcess("p1", input, mcpProcessDatasetArgs{Dataset: "d1", Steps: []mcpProcessStep{{Op: "filter", Conditions: []mcpDatasetFilter{cond}}}})
			if err != nil || len(p.Rows) != want {
				t.Errorf("%v %s: want %d, got %v %v", pair, op, want, err, p)
			}
		}
	}
	for _, bad := range []mcpDatasetFilter{{Field: "金额", Op: "gt", Value: "{没有}"}, {Field: "城市", Op: "contains", Value: "{产品}"}, {Field: "城市", Op: "in", Value: []any{"{产品}"}}} {
		if _, err := compileFilterConditions(input.Columns, input.Rows, []mcpDatasetFilter{bad}); err == nil {
			t.Errorf("%v 应报错", bad)
		}
	}
}

// TestZeroResultInvariants 同一字段自减、比率按金额取整、用名称筛选编码列都会被指出，正常写法不受影响。
func TestZeroResultInvariants(t *testing.T) {
	processSocket(t)
	for name, tc := range map[string]struct{ steps, fail, warn string }{
		"自减":     {`{"op":"derive","field":"剔除后","expr":"round({yl_sj} - {当月实际}, 0)"}`, invariantSelfDiff, ""},
		"自除":     {`{"op":"derive","field":"比","expr":"growth({yl_sj}, {yl_sj})"}`, invariantSelfDiff, ""},
		"两期相减":   {`{"op":"derive","field":"差","expr":"{yl_sj} - {yl_tq}"}`, "", ""},
		"比率当金额":  {`{"op":"derive","field":"额","expr":"round(abs({tb}), 0)"}`, "", invariantRoundZero},
		"比率转百分数": {`{"op":"derive","field":"幅度","expr":"round(abs({tb}) * 100, 0)"}`, "", ""},
		"编码列":    {`{"op":"filter","conditions":[{"field":"entity","op":"starts_with","value":"Haier-"}]}`, invariantWrongField, ""},
		"编码列分类":  {`{"op":"derive","field":"类","cases":[{"when":[{"field":"entity","op":"eq","value":"GEA-制冷"}],"value":"海外"}]}`, invariantWrongField, ""},
		"名称列":    {`{"op":"filter","conditions":[{"field":"entity_name","op":"starts_with","value":"Haier-"}]}`, "", ""},
		"本期没有":   {`{"op":"filter","conditions":[{"field":"entity_name","op":"eq","value":"Candy-制冷"}]}`, "", ""},
	} {
		fails, warns := invariantCodes(t, profitInput(), parseSteps(t, tc.steps)...)
		if strings.Join(fails, ",") != tc.fail || strings.Join(warns, ",") != tc.warn {
			t.Errorf("%s: fails %v warns %v", name, fails, warns)
		}
	}
}

// TestZeroResultChecksAreGeneric 同类问题换一个业务、换一种写法同样能发现：另起名字后自减、各自汇总同一字段、排除条件与表达式写错列。
func TestZeroResultChecksAreGeneric(t *testing.T) {
	processSocket(t)
	n := func(s string) json.Number { return json.Number(s) }
	stock := conclusionDatasetInput{ID: "d1", Name: "库存", Columns: []engine.Column{{Field: "wh", Label: "仓库", Type: "string"}, {Field: "wh_name", Label: "仓库名称", Type: "string"}, {Field: "in_qty", Label: "入库数量", Type: "integer"}, {Field: "out_qty", Label: "出库数量", Type: "integer"}},
		Rows: []body{{"wh": "W1", "wh_name": "青岛仓", "in_qty": n("9"), "out_qty": n("4")}, {"wh": "W2", "wh_name": "合肥仓", "in_qty": n("7"), "out_qty": n("7")}}}
	clinic := conclusionDatasetInput{ID: "d1", Name: "门诊", Columns: []engine.Column{{Field: "dept", Label: "科室", Type: "string"}, {Field: "dept_name", Label: "科室名称", Type: "string"}, {Field: "visits", Label: "人次", Type: "integer"}},
		Rows: []body{{"dept": "01", "dept_name": "心内科", "visits": n("30")}, {"dept": "02", "dept_name": "骨科", "visits": n("20")}}}
	for name, tc := range map[string]struct {
		in                conclusionDatasetInput
		steps, fail, warn string
	}{
		"另起名字":    {stock, `{"op":"derive","field":"入","expr":"{in_qty}"},{"op":"derive","field":"出","expr":"{in_qty}"},{"op":"derive","field":"结余","expr":"{入} - {出}"}`, invariantSelfDiff, ""},
		"各自汇总":    {clinic, `{"op":"aggregate","groupBy":["dept_name"],"metrics":[{"op":"sum","field":"visits","alias":"门诊"},{"op":"sum","field":"visits","alias":"急诊"}]},{"op":"derive","field":"差","expr":"{门诊} - {急诊}"}`, "", invariantAllEqual},
		"正常相减":    {stock, `{"op":"derive","field":"结余","expr":"{in_qty} - {out_qty}"}`, "", ""},
		"排除写错列":   {clinic, `{"op":"filter","conditions":[{"field":"dept","op":"ne","value":"骨科"}]}`, invariantWrongField, ""},
		"表达式写错列":  {stock, `{"op":"filter","conditions":[{"expr":"{wh} == \"青岛仓\" and {in_qty} > 1"}]}`, invariantWrongField, ""},
		"多值写错列":   {clinic, `{"op":"filter","conditions":[{"field":"dept","op":"in","value":["心内科","骨科"]}]}`, invariantWrongField, ""},
		"排除本期没有的": {clinic, `{"op":"filter","conditions":[{"field":"dept_name","op":"ne","value":"儿科"}]}`, "", ""},
	} {
		fails, warns := invariantCodes(t, tc.in, parseSteps(t, tc.steps)...)
		if strings.Join(fails, ",") != tc.fail || strings.Join(warns, ",") != tc.warn {
			t.Errorf("%s: fails %v warns %v", name, fails, warns)
		}
	}
}
