package platform

import (
	"encoding/json"
	"math/big"
	"rulehub/internal/engine"
	"strings"
	"testing"
)

// conversionHandler 是一份只有一行金额的撰写任务：列名为 nd_sj，unit 是登记的单位，空文本表示没有登记。
func conversionHandler(value, unit string) *ruleConfigMCPHandler {
	table := engine.DetailTable{Total: 1, Columns: []engine.RelColumn{{ID: "org", Name: "org", Type: "string"}, {ID: "nd_sj", Name: "nd_sj", Type: "decimal"}},
		Rows: [][]any{{"华东", json.Number(value)}}}
	job := compiledWritingJob("产品收入", "", engine.RuleOptimization{}, topicConclusionBlock{}, []detailOutput{{Label: "收入", Dataset: "ds", Table: table}}, nil)
	for i := range job.inputs {
		for j := range job.inputs[i].Columns {
			if c := &job.inputs[i].Columns[j]; strings.Contains(c.Field+c.Label, "nd_sj") {
				c.Unit = unit
			}
		}
	}
	h := newRuleConfigMCPHandler(job)
	h.numberMode = numberCheckEnforce
	return h
}

// TestConvertedAmountUnit 复现元级金额误写成亿仍通过核对：10219600 元除以 10000 得 1021.96，应写 1,021.96 万元，
// 写成「1,021.96 亿元」时只因数字相同就被放行。所写单位须与换算过程相符；原列没有登记单位时须在名称中写明换算后的单位。
func TestConvertedAmountUnit(t *testing.T) {
	for _, c := range []struct {
		name, value, unit, label, expr, text string
		pass                                 bool
		want                                 string
	}{
		{"元级误写亿", "10219600", "元", "华东收入", "10219600 / 10000", "华东收入 1,021.96 亿元。", false, "1,021.96"},
		{"名称也写错时以登记单位为准", "10219600", "元", "华东收入（亿元）", "10219600 / 10000", "华东收入 1,021.96 亿元。", false, "1,021.96"},
		{"位数很少也不放行", "43000", "元", "华东收入", "43000 / 10000", "华东收入 4.3 亿元。", false, "4.3"},
		{"元级写万", "10219600", "元", "华东收入", "10219600 / 10000", "华东收入 1,021.96 万元。", true, ""},
		{"万元除以一万写亿", "43012.3", "万元", "华东收入", "43012.3 / 10000", "华东收入 4.3 亿元。", true, ""},
		{"取整后写亿", "43012.3", "万元", "华东收入", "round(43012.3 / 10000, 1)", "华东收入 4.3 亿元。", true, ""},
		{"未登记且没有写明单位", "10219600", "", "华东收入", "10219600 / 10000", "华东收入 1,021.96 亿元。", false, "名称（label）中写明"},
		{"未登记且写明万元却写亿", "10219600", "", "华东收入（万元）", "10219600 / 10000", "华东收入 1,021.96 亿元。", false, "1,021.96"},
		{"未登记且写明单位", "43012.3", "", "华东收入（亿元）", "43012.3 / 10000", "华东收入 4.3 亿元。", true, ""},
		{"名称中不带括号也算写明", "43012.3", "", "华东收入亿元", "43012.3 / 10000", "华东收入 4.3 亿元。", true, ""},
		{"数量换算不受影响", "1234500", "", "华东客流人次", "1234500 / 10000", "华东客流 123.45 万。", true, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := conversionHandler(c.value, c.unit)
			okBody(t, callTool(t, h, "compute", body{"items": []body{{"label": c.label, "expr": c.expr}}}))
			text, ok := submitItems(t, h, c.text)
			if ok && !c.pass {
				// 平台可以直接改正单位，但不能原样交付写错的金额。
				raw, _ := json.Marshal(h.acceptedReport().Sections)
				if strings.Contains(string(raw), "亿") {
					t.Fatalf("写错的单位被放行：%s", raw)
				}
				return
			}
			if ok != c.pass || !strings.Contains(text, c.want) {
				t.Fatalf("pass=%v，返回：%s", ok, text)
			}
		})
	}
	// 分两次换算时，单位随 {c1} 传递。
	h := conversionHandler("10219600", "元")
	okBody(t, callTool(t, h, "compute", body{"items": []body{{"label": "收入", "expr": "10219600 / 10000"}, {"label": "收入取整", "expr": "round({c1}, 1)"}}}))
	if text, ok := submitItems(t, h, "华东收入 1,022.0 亿元。"); ok && strings.Contains(text, "亿") {
		t.Fatalf("引用之前的结果时没有沿用单位：%s", text)
	}
}

// TestExpressionUnit 核对单位随表达式传递的结果；无法确定的一律不判断，避免误拒正确的金额。
func TestExpressionUnit(t *testing.T) {
	l := &numberLedger{}
	for _, c := range []struct {
		value string
		mark  columnMark
	}{{"10219600", columnMark{money: 1}}, {"5000300", columnMark{money: 1}}, {"43012.3", columnMark{money: 1e4}}, {"777123", columnMark{plain: true}}, {"88123", columnMark{money: 1}}, {"88123", columnMark{plain: true}}} {
		from := len(l.entries)
		v, _ := new(big.Rat).SetString(c.value)
		l.add(v, ledgerProcessed, c.value)
		l.mark(from, c.mark)
	}
	money := func(m int64) figureUnit { return figureUnit{kind: figureMoney, money: m} }
	for expr, want := range map[string]figureUnit{
		"10219600 / 10000":                money(1e4),
		"10219600 / 100000000":            money(1e8),
		"10219600 / 10000 / 10000":        money(1e8),
		"10219600 / (10000 * 1)":          money(1e4),
		"43012.3 * 10000":                 money(1),
		"10000 * 43012.3":                 money(1),
		"round(abs(-43012.3) / 10000, 2)": money(1e8),
		"(10219600 - 5000300) / 10000":    money(1e4),
		"(10219600 + 5000300) / 2":        money(1),
		"max(10219600, 5000300)":          money(1),
		"10219600 - 43012.3":              {},
		"10219600 / 5000300":              {},
		"10219600 / 5000300 * 10000":      {},
		"pct(10219600, 5000300)":          {},
		"growth(10219600, 5000300)":       {},
		"10219600 / 777123":               {},
		"43012.3 / 100000000":             {},
		"10219600 / 100":                  {},
		"777123 / 10000":                  {kind: figureRaw, factor: 1e4},
		"777123 / 10000 * 10000":          {kind: figureRaw, factor: 1},
		"88123 / 10000":                   {},
	} {
		node, _, err := compileMCPExpr(expr, func(string) (string, bool) { return "", false })
		if err != nil {
			t.Fatal(expr, err)
		}
		if got := l.expressionUnit(node, body{}, nil, "结果"); got != want {
			t.Errorf("%s 的单位应为 %+v，实际 %+v", expr, want, got)
		}
	}
	// 同一数字也出现在数量列时，名称写明是金额才按金额处理。
	node, _, _ := compileMCPExpr("88123 / 10000", func(string) (string, bool) { return "", false })
	if got := l.expressionUnit(node, body{}, nil, "华东收入"); got != money(1e4) {
		t.Errorf("名称写明是金额时应按金额处理：%+v", got)
	}
}

// TestDerivedUnitKeepsMagnitude 核对换算结果的单位不影响数据共同单位的判断：来源列都是元，另有一项换算为万元时，
// 差额与合计仍按元验算。
func TestDerivedUnitKeepsMagnitude(t *testing.T) {
	l := &numberLedger{}
	l.add(big.NewRat(10219600, 1), ledgerProcessed, "收入")
	l.mark(0, columnMark{money: 1})
	l.entries = append(l.entries, computedEntry(big.NewRat(102196, 100), "c1", "收入", figureUnit{kind: figureMoney, money: 1e4})...)
	if l.seal(); l.magnitude != 1 {
		t.Fatalf("共同单位应为元，实际 %d", l.magnitude)
	}
}
