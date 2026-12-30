package platform

import (
	"context"
	"testing"

	"rulehub/internal/engine"
)

// detailTypes 把测试字典的字段类型整理为 CheckMeasures 需要的结构。
func detailTypes(d chainDictionary) map[string]map[string]string {
	types := map[string]map[string]string{}
	for id, cols := range d.Fields {
		types[id] = map[string]string{}
		for _, f := range cols {
			types[id][f.ID] = f.Type
		}
	}
	return types
}

// TestDetailOutputChain 检查只筛选、排序、截取而不聚合的规则链编译为明细输出：
// 通过规则校验、清空数值格式，并在数据上按链交付筛选后的行；明细链不能再接结果算子。
func TestDetailOutputChain(t *testing.T) {
	d := chainTestDictionary()
	d.types = detailTypes(d)
	rules := []engine.RuleCoverage{{RuleID: "r", Kind: "logic", Applied: []string{"sales"}}}
	for _, chain := range []string{
		`datasource("sales").filter("field","華東")`,
		`datasource("sales").where("金额 < 10").select("城市","金额").orderBy("金额 DESC").limitRows(2)`,
	} {
		m, err := d.compileChain(chain, engine.Measure{Rules: []string{"r"}, Label: "明细", Unit: "元", Precision: 2})
		if err != nil {
			t.Fatal(chain, err)
		}
		if !m.Detail() || m.Unit != "" || m.Precision != 0 {
			t.Fatalf("%s 未编译为明细输出: %+v", chain, m.Left)
		}
		if err = engine.CheckMeasures([]engine.Measure{m}, rules, d.types); err != nil {
			t.Fatal(chain, err)
		}
		if _, err = engine.BuildOperatorGraph([]engine.Measure{m}); err != nil {
			t.Fatal(chain, err)
		}
	}
	// 明细输出不能再接数值结果算子或阈值。
	m, err := d.compileChain(`datasource("sales").where("金额 < 10")`, engine.Measure{Rules: []string{"r"}, Label: "明细"})
	if err != nil {
		t.Fatal(err)
	}
	bad := m
	bad.Steps = []engine.OperatorStep{{Op: "compute", Expression: "value * 2"}}
	if engine.CheckMeasures([]engine.Measure{bad}, rules, d.types) == nil {
		t.Fatal("明细输出接受了结果算子")
	}

	// 在数据上执行：只保留金额小于 10 的行，按金额降序取前 2 行，完整行数为 3。
	m, err = d.compileChain(`datasource("sales").where("金额 < 10").select("城市","金额").orderBy("金额 DESC").limitRows(2)`, engine.Measure{Rules: []string{"r"}, Label: "低额明细"})
	if err != nil {
		t.Fatal(err)
	}
	unfiltered, _ := d.compileChain(`datasource("sales").where("金额 < 10")`, engine.Measure{Rules: []string{"r"}, Label: "全部低额"})
	// 明细来源投影数据集的全部授权字段，读取结果须带齐这些列。
	var cols []engine.Column
	for _, f := range d.Fields["sales"] {
		cols = append(cols, engine.Column{FieldID: f.ID, Field: f.ID, Label: f.Name, Type: f.Type})
	}
	data := map[string]engine.Result{"sales": {Columns: cols, Rows: []engine.Row{
		{Data: map[string]any{"city": "杭州", "amount": "5"}}, {Data: map[string]any{"city": "上海", "amount": "12"}},
		{Data: map[string]any{"city": "南京", "amount": "8"}}, {Data: map[string]any{"city": "苏州", "amount": "1"}},
	}}}
	// 真实读取为每一行带齐全部列，未取值的列为空值。
	for _, row := range data["sales"].Rows {
		for _, c := range cols {
			if _, ok := row.Data[c.FieldID]; !ok {
				row.Data[c.FieldID] = nil
			}
		}
	}
	tables, err := engine.EvaluateDetails(context.Background(), []engine.Measure{m, unfiltered}, data)
	if err != nil {
		t.Fatal(err)
	}
	if len(tables) != 2 || tables[0].Metric != 0 || tables[1].Metric != 1 {
		t.Fatalf("明细输出顺序错误: %+v", tables)
	}
	got := tables[0]
	if got.Total != 2 || len(got.Columns) != 2 || got.Rows[0][0] != "南京" || got.Rows[1][0] != "杭州" {
		t.Fatalf("明细执行结果错误: %+v", got)
	}
	if tables[1].Total != 3 {
		t.Fatalf("筛选后应有 3 行，得到 %d", tables[1].Total)
	}
	section := detailSection(detailOutput{Label: "低额明细", Table: got}, nil, amountStyle{commas: true})
	if section.Layout != "table" || len(section.Rows) != 2 || section.Columns[0] != "城市" {
		t.Fatalf("明细章节错误: %+v", section)
	}
	// 双路核对：同一明细的指纹一致，取值不同时指纹不同。
	same := compareMeasures([]engine.Measure{m}, nil, got)
	if same != compareMeasures([]engine.Measure{m}, nil, got) {
		t.Fatal("同一明细指纹不稳定")
	}
	changed := got
	changed.Rows = [][]any{{"南京", "9"}, got.Rows[1]}
	if same == compareMeasures([]engine.Measure{m}, nil, changed) {
		t.Fatal("明细取值不同但指纹相同")
	}
}
