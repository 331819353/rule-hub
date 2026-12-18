package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"rulehub/internal/engine"
)

// searchCatalog 是检索测试用的几个算子。
func searchCatalog() []engine.CustomOperator {
	op := func(code, name, category, description, output string, params ...string) engine.CustomOperator {
		d := engine.CustomOperator{Code: code, Name: name, Category: category, Description: description, Output: output, Version: 1, Script: "x"}
		for _, p := range params {
			d.Parameters = append(d.Parameters, engine.ScriptParameter{Name: p, Type: "field"})
		}
		return d
	}
	return []engine.CustomOperator{
		op("abc_grade", "累计占比分级", "annotate", "按数值从高到低计算累计占比，划分 ABC 等级", "行数不变，新增等级", "数值字段"),
		op("top_rows", "达标记录排名", "order", "筛出达到下限的记录，从高到低取前几名", "只保留前几行", "依据"),
		op("text_split", "文本拆分", "reshape", "按分隔符把文本拆成多行", "一行变多行", "文本字段"),
	}
}

// TestRankOperators 确认按业务说法能找到对应算子，无关查询没有结果，类别可以限定；有语义相似度时能召回用词不同的算子。
func TestRankOperators(t *testing.T) {
	list := searchCatalog()
	for query, want := range map[string]string{"需要按金额累计占比划分 A、B、C 三级": "abc_grade", "取前十名": "top_rows", "把逗号分隔的标签拆成多行": "text_split", "text_split": "text_split"} {
		if got := rankOperators(list, query, "", nil, 3); len(got) == 0 || got[0].definition.Code != want {
			t.Errorf("%s: %+v", query, got)
		}
	}
	if got := rankOperators(list, "同比增长率", "", nil, 3); len(got) != 0 {
		t.Errorf("unrelated: %+v", got)
	}
	if got := rankOperators(list, "按金额累计占比划分等级", "排序排名", nil, 3); len(got) > 0 && got[0].definition.Code != "top_rows" {
		t.Errorf("category: %+v", got)
	}
	semantic := func([]engine.CustomOperator, string) map[string]float64 {
		return map[string]float64{"abc_grade": 0.9, "top_rows": 0.3}
	}
	if got := rankOperators(list, "帕累托二八法则", "", semantic, 3); len(got) != 1 || got[0].definition.Code != "abc_grade" || got[0].score < operatorNearScore {
		t.Errorf("semantic: %+v", got)
	}
}

// TestSuggestedOperators 确认算子不多时全部给出，较多时只附与规则相关的。
func TestSuggestedOperators(t *testing.T) {
	list := searchCatalog()
	h := newRuleConfigMCPHandler(&unitAnalysisJob{scripts: &scriptSet{list: list}, optimization: &engine.RuleOptimization{LogicCards: []engine.RuleCard{{Title: "分级", Instruction: "按金额从高到低计算累计占比并划分等级"}}}})
	if cards, total := h.suggestedOperators(); len(cards) != 3 || total != 3 {
		t.Fatal(cards, total)
	}
	for i := range 30 {
		list = append(list, engine.CustomOperator{Code: fmt.Sprintf("other_%d", i), Name: "其他", Description: "无关内容", Version: 1, Script: "x"})
	}
	h.job.scripts = &scriptSet{list: list}
	cards, total := h.suggestedOperators()
	if total != 33 || len(cards) == 0 || len(cards) > operatorSuggestLimit || cards[0]["operator"] != "abc_grade" {
		t.Fatal(cards, total)
	}
}

// demandJSON 是一份完整的需求，字段对应测试数据。
const demandJSON = `{"name":"连续段编号","purpose":"按排序字段依次扫描，数值与上一行相差不超过间隔的归为同一段，逐段编号","inputs":[{"name":"数值字段","type":"decimal","field":"金额"}],"adjustable":[{"name":"间隔","type":"number","value":10},{"name":"结果名称","type":"text","value":"段号"}],"output":"行数不变，新增段号","dataset":"d1","ruleRef":"L1"}`

// demandOperator 是满足上述需求的算子定义，脚本内容由测试的执行器代替。
func demandOperator(script string) engine.CustomOperator {
	return engine.CustomOperator{Code: "segment_rows", Name: "连续段编号", Category: "window", Description: "按间隔划分连续段", Output: "行数不变，新增段号", Script: script,
		Parameters: []engine.ScriptParameter{{Name: "数值字段", Type: "field", Required: true}, {Name: "间隔", Type: "number", Default: 10}, {Name: "结果名称", Type: "text", Default: "段号"}}}
}

// demandHandler 准备一次编排。behave 决定执行器怎样处理每一行，用来模拟脚本是否依赖字段名。
func demandHandler(behave func(params map[string]any, row body) body) *ruleConfigMCPHandler {
	rows := []body{{"金额": json.Number("10.5"), "客户": "华东商贸"}, {"金额": json.Number("30"), "客户": "北方物流"}}
	run := func(_ context.Context, task scriptTask) (scriptResult, error) {
		out := scriptResult{}
		for _, row := range task.Rows {
			next := behave(task.Params, row)
			if next == nil {
				return scriptResult{Failure: &scriptFailure{Type: "KeyError", Message: "北方物流", Line: 4}}, nil
			}
			out.Rows = append(out.Rows, next)
			for key := range next {
				out.Columns = append(out.Columns, key)
			}
		}
		return out, nil
	}
	return newRuleConfigMCPHandler(&unitAnalysisJob{inputs: []conclusionDatasetInput{{ID: "d1", Columns: []engine.Column{{Field: "金额", Label: "金额", Type: "decimal"}, {Field: "客户", Label: "客户", Type: "string"}}, Rows: rows}},
		scripts: &scriptSet{ctx: context.Background(), list: searchCatalog(), run: run}})
}

// generalRow 只经参数读取字段，保留其他内容。
func generalRow(params map[string]any, row body) body {
	if _, ok := row[fmt.Sprint(params["数值字段"])]; !ok {
		return nil
	}
	next := cloneBody(row)
	next[fmt.Sprint(params["结果名称"])] = json.Number("1")
	return next
}

// TestVerifyGeneral 确认通用的算子通过，参数缺失、写死字段名或取值、依赖字段名、处理实际数据出错时退回，且不泄露数据取值。
func TestVerifyGeneral(t *testing.T) {
	var demand operatorDemand
	if err := json.Unmarshal([]byte(demandJSON), &demand); err != nil {
		t.Fatal(err)
	}
	fixed := func(_ map[string]any, row body) body {
		next := cloneBody(row)
		next["段号"] = json.Number("1")
		if row["客户"] == nil {
			next["段号"] = json.Number("2")
		}
		return next
	}
	missing := demandOperator("pass")
	missing.Parameters = missing.Parameters[:1]
	for name, tc := range map[string]struct {
		d      engine.CustomOperator
		behave func(map[string]any, body) body
		want   string
	}{
		"general":   {demandOperator("def run(rows, params):\n    \"\"\"例如金额\"\"\"\n    f = params[\"数值字段\"]  # '客户'\n"), generalRow, ""},
		"parameter": {missing, generalRow, "可调参数「间隔」"},
		"field":     {demandOperator(`x = row["客户"]`), generalRow, "写死了「客户」"},
		"value":     {demandOperator(`if v == '华东商贸': pass`), generalRow, "写死了「华东商贸」"},
		"renamed":   {demandOperator("pass"), fixed, "字段全部改名后结果不同"},
		"failure":   {demandOperator("pass"), func(map[string]any, body) body { return nil }, "第 4 行出现 KeyError"},
	} {
		h := demandHandler(tc.behave)
		problem, err := h.verifyGeneral(t.Context(), demand, h.job.inputs[0], tc.d)
		if err != nil || (tc.want == "") != (problem == "") || !strings.Contains(problem, tc.want) || strings.Contains(problem, "北方物流") {
			t.Errorf("%s: %q %v", name, problem, err)
		}
	}
}

// TestRequestOperator 确认需求经查重后下发，发布的算子立即可用；字段不存在、相近算子未说明、失败与超出次数时给出下一步。
func TestRequestOperator(t *testing.T) {
	h := demandHandler(generalRow)
	calls := 0
	var fail error
	h.job.develop = func(ctx context.Context, demand operatorDemand, budget time.Duration, verify func(engine.CustomOperator) (string, error)) (*engine.CustomOperator, error) {
		calls++
		if fail != nil {
			return nil, fail
		}
		d := demandOperator("pass")
		if problem, err := verify(d); problem != "" || err != nil || budget < operatorDevelopMinimum {
			t.Fatal(problem, err, budget)
		}
		d.Code = fmt.Sprintf("segment_rows_%d", calls)
		d.Version = 1
		return &d, nil
	}
	request := func(text string) mcpToolResult { return h.call(t.Context(), "request_operator", json.RawMessage(text)) }
	if r := request(strings.Replace(demandJSON, `"field":"金额"`, `"field":"不存在"`, 1)); !r.IsError || !strings.Contains(r.Content[0].Text, "没有字段") || calls != 0 {
		t.Fatal(r.Content[0].Text)
	}
	near := `{"name":"累计占比分级","purpose":"按数值从高到低计算累计占比，划分等级","inputs":[{"name":"数值字段","type":"decimal","field":"金额"}],"output":"新增等级","dataset":"d1"`
	if r := request(near + "}"); !r.IsError || !strings.Contains(r.Content[0].Text, "abc_grade") || calls != 0 {
		t.Fatal(r.Content[0].Text)
	}
	fail = errors.New("boom")
	if r := request(near + `,"rejected":[{"operator":"abc_grade","reason":"需要四级"}]}`); !r.IsError || !strings.Contains(r.Content[0].Text, "不要编造结果") || calls != 1 {
		t.Fatal(r.Content[0].Text)
	}
	fail = nil
	r := request(demandJSON)
	if r.IsError || calls != 2 || len(h.developed) != 1 {
		t.Fatal(r.Content[0].Text)
	}
	step, _ := r.StructuredContent.(body)["step"].(body)
	raw, _ := json.Marshal(body{"dataset": "d1", "steps": []body{step}})
	if used := h.call(t.Context(), "process_dataset", raw); used.IsError || h.processed[0].Rows[0]["段号"] != json.Number("1") || h.usedScripts()[0].Code != "segment_rows_2" {
		t.Fatal(used.Content[0].Text)
	}
	other := strings.Replace(strings.Replace(demandJSON, "连续段编号", "最近邻匹配", 1), "按排序字段依次扫描，数值与上一行相差不超过间隔的归为同一段，逐段编号", "为每一行找出距离最近的另一行并给出差值大小", 1)
	if r = request(other); !r.IsError || !strings.Contains(r.Content[0].Text, "不能再提交") || calls != 2 {
		t.Fatal(r.Content[0].Text)
	}
	// 对外服务等没有开发能力的任务不提供这个工具。
	h.job.develop = nil
	for _, tool := range h.tools() {
		if tool.Name == "request_operator" {
			t.Fatal("request_operator must not be offered")
		}
	}
	if r = request(demandJSON); !r.IsError {
		t.Fatal("development must be refused")
	}
}
