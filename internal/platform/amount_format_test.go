package platform

import (
	"encoding/json"
	"math/big"
	"slices"
	"testing"

	"rulehub/internal/engine"
)

// TestGrowthNegativeBase 同期为负时，同比须除以同期的绝对值：减亏、扭亏为正，增亏为负，与指标同环比及 compare_period 一致。
// 按数据执行的加工步骤由 process_engine_test.go 的公式用例与这里的直接求值逐一比对。
func TestGrowthNegativeBase(t *testing.T) {
	node, _, err := compileMCPExpr("round(growth({本期}, {同期}), 0)", func(f string) (string, bool) { return f, true })
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ now, base, want string }{
		{"100", "-93", "208"}, {"-28000", "-13000", "-115"}, {"-50", "-100", "50"}, {"110", "100", "10"}, {"-10", "100", "-110"},
	} {
		got, ok := node.eval(map[string]any{"本期": json.Number(c.now), "同期": json.Number(c.base)})
		want, _ := new(big.Rat).SetString(c.want)
		if !ok || got.Cmp(want) != 0 {
			t.Errorf("本期 %s 同期 %s：%v，应为 %s", c.now, c.base, got, c.want)
		}
	}
	if _, ok := node.eval(map[string]any{"本期": json.Number("1"), "同期": json.Number("0")}); ok {
		t.Error("同期为 0 时不应有同比")
	}
}

// TestRateWhole 规则要求完成率取整时由平台改正；没有要求或另有小数要求的保持原样。
func TestRateWhole(t *testing.T) {
	for _, c := range []struct{ rule, text, want string }{
		{"完成率/增幅类取整", "完成率85.42%", "完成率85%"},
		{"完成率/增幅类取整", "完成率 2,731.52%", "完成率 2,732%"},
		{"完成率、增幅取整，禁止千分位", "完成率 2,731.52%", "完成率 2732%"},
		{"完成率/增幅类取整", "完成率0.4%", "完成率0%"},
		{"完成率/增幅类取整", "同比+0.4%", "同比+0.4%"},
		{"完成率/增幅类取整", "同比-71.18%", "同比-71%"},
		{"完成率/增幅类取整", "毛利率35.42%", "毛利率35.42%"},
		{"完成率取整", "同比-71.18%", "同比-71.18%"},
		{"增幅类取整", "完成率85.42%", "完成率85.42%"},
		{"完成率保留2位小数、增幅取整", "完成率85.42%", "完成率85.42%"},
	} {
		if got := (&numberLedger{}).tidyText(c.text, "", true, amountStyleOf([]string{c.rule})); got != c.want {
			t.Errorf("%s｜%s：%s，应为 %s", c.rule, c.text, got, c.want)
		}
	}
}

// TestFoldFormat 折亿后的小数位数与千分位按规则文字执行，没有写明时保持原有写法。
func TestFoldFormat(t *testing.T) {
	strict := "≥1亿折亿，|X|≥10不保留小数，禁止千分位"
	for _, c := range []struct{ rule, text, want string }{
		{strict, "收入136,904,825万元", "收入13690亿元"},
		{strict, "收入137000万元", "收入14亿元"},
		{strict, "利润-28000万", "利润-2.8亿"},
		{strict, "收入13.7亿元", "收入14亿元"},
		{strict, "收入8,447万元", "收入8447万元"},
		{`≥10000万折"亿"（保留1位小数）`, "收入137000万元", "收入13.7亿元"},
		{"≥10000万折亿保留2位小数", "收入136,904万元", "收入13.69亿元"},
		{"折亿=÷10000", "收入137000万元", "收入13.7亿元"},
		{"金额保留原值", "收入137000万元", "收入137,000万元"},
	} {
		if got := (&numberLedger{}).tidyText(c.text, "", true, amountStyleOf([]string{c.rule})); got != c.want {
			t.Errorf("%s｜%s：%s，应为 %s", c.rule, c.text, got, c.want)
		}
	}
}

// TestFallbackTableFolds 撰写未通过而改用的结果表须与结论同样折亿；没有满 1 亿的列仍在表头注明单位。
func TestFallbackTableFolds(t *testing.T) {
	columns := []engine.Column{{Field: "o", Label: "对象", Type: "string"}, {Field: "a", Label: "收入（万元）", Type: "decimal", Unit: "万元"}, {Field: "b", Label: "费用", Type: "decimal", Unit: "万元"}}
	rows := []map[string]any{{"o": "甲", "a": json.Number("1212500.84"), "b": json.Number("8447.3")}, {"o": "乙", "a": json.Number("-867.8"), "b": nil}}
	all, _ := replayedOutputs([]*processedDataset{{ID: "p1", Name: "收入", Dataset: "x", Rows: rows, Columns: columns}})
	for rule, want := range map[string][]string{
		"≥1亿折亿，|X|≥10不保留小数，禁止千分位": {"收入", "费用（万元）", "121亿元", "8447.3", "-867.8万元"},
		"≥10000万折亿保留1位小数":         {"收入", "费用（万元）", "121.3亿元", "8,447.3", "-867.8万元"},
		"":                        {"收入（万元）", "费用（万元）", "1,212,500.84", "8,447.3", "-867.8"},
	} {
		s := detailSection(all[0], nil, amountStyleOf([]string{rule}))
		if got := []string{s.Columns[1], s.Columns[2], s.Rows[0][1], s.Rows[0][2], s.Rows[1][1]}; !slices.Equal(got, want) {
			t.Errorf("%s：%q，应为 %q", rule, got, want)
		}
	}
	source := [][]string{{"甲", "", "收入", "1212500.84万元", ""}, {"甲", "", "收入完成率", "95.26%", ""}}
	got := amountStyleOf([]string{"≥10000万折亿保留1位小数；完成率取整"}).tidyMetrics(source)
	if got[0][3] != "121.3亿元" || got[1][3] != "95%" || source[0][3] != "1212500.84万元" {
		t.Errorf("%q %q", got, source)
	}
}
