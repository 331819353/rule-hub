package platform

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// regionIncomeHandler 复现线上「海外到大区」单元：各金额列没有登记单位，列名只是字段含义，实际以万元存放。
// 每行依次为大区、当期、同期、数量。
func regionIncomeHandler(rows ...[]any) *ruleConfigMCPHandler {
	table := engine.DetailTable{Total: len(rows), Rows: rows, Columns: []engine.RelColumn{{ID: "name", Name: "大区", Type: "string"},
		{ID: "dy_sj", Name: "当期", Type: "decimal"}, {ID: "dy_tq", Name: "同期", Type: "decimal"}, {ID: "qty", Name: "数量", Type: "decimal"}}}
	h := newRuleConfigMCPHandler(compiledWritingJob("大区", "", engine.RuleOptimization{}, topicConclusionBlock{}, []detailOutput{{Label: "收入", Dataset: "ds", Table: table}}, nil))
	h.numberMode = numberCheckEnforce
	return h
}

// TestSharedReading 核对同列、同行已写明口径时其余金额的判定：漏算的正确金额通过，量级、单位或对象写错的仍被拦下。
func TestSharedReading(t *testing.T) {
	num := func(s string) any { return json.Number(s) }
	normal := [][]any{{"北美", num("-92078.44"), num("265684.61"), num("48123")}, {"欧洲", num("36012.5"), num("48077.2"), num("51")}, {"亚洲", num("1.2"), num("59012.6"), num("7")}}
	type item struct{ label, expr string }
	north := item{"北美同期（亿元）", "265684.61 / 10000"}
	for name, c := range map[string]struct {
		rows    [][]any
		compute []item
		text    string
		want    bool
	}{
		"没有任何换算":         {normal, nil, "北美当期 -9.2 亿元。", false},
		"同行已换算":          {normal, []item{north}, "北美当期 -9.2 亿元、同期 27 亿元。", true},
		"同列已换算":          {normal, []item{north}, "欧洲同期 4.8 亿元。", true},
		"取整后再换算":         {normal, []item{{"北美同期（亿元）", "round(265684.61 / 10000, 1)"}}, "欧洲同期 4.8 亿元。", true},
		"另一行另一列没有依据":     {normal, []item{north}, "欧洲当期 3.6 亿元。", false},
		"名称没有写明单位":       {normal, []item{{"北美同期", "265684.61 / 10000"}}, "北美当期 -9.2 亿元。", false},
		"量级大十倍":          {normal, []item{north}, "北美当期 -92 亿元。", false},
		"量级小十倍":          {normal, []item{north}, "北美当期 -0.92 亿元。", false},
		"万元写成亿元":         {normal, []item{north}, "北美当期 -92,078.44 亿元。", false},
		"换算表明以元存放":       {normal, []item{{"北美同期（万元）", "265684.61 / 10000"}}, "北美当期 -9.2 亿元。", false},
		"同列口径矛盾":         {normal, []item{north, {"欧洲同期（万元）", "48077.2 / 10000"}}, "亚洲同期 5.9 亿元。", false},
		"原值照抄为万元":        {normal, []item{north}, "北美当期 -92,078.44 万元。", true},
		"数量列不是金额":        {normal, []item{north}, "北美收入 4.8123 亿元。", false},
		"七位整数可能以元存放":     {[][]any{{"北美", num("-1250000"), num("265684.61"), num("1")}}, []item{north}, "北美当期 -125 亿元。", false},
		"七位整数的换算不作依据":    {[][]any{{"北美", num("1250000"), num("1")}, {"欧洲", num("480772"), num("1")}}, []item{{"北美当期（亿元）", "1250000 / 10000"}}, "欧洲当期 48 亿元。", false},
		"列中有以元存放的大数":     {[][]any{{"北美", num("1"), num("265684.61")}, {"欧洲", num("1"), num("980772000")}, {"亚洲", num("1"), num("48077.2")}}, []item{north}, "亚洲同期 4.8 亿元。", false},
		"同行相差悬殊的列单位可能不同": {[][]any{{"北美", num("9213.5"), num("265684.61"), num("1")}}, []item{north}, "北美当期 0.92 亿元。", false},
	} {
		h := regionIncomeHandler(c.rows...)
		if len(c.compute) > 0 {
			items := make([]body, len(c.compute))
			for i, it := range c.compute {
				items[i] = body{"label": it.label, "expr": it.expr}
			}
			okBody(t, callTool(t, h, "compute", body{"items": items}))
		}
		if text, ok := submitItems(t, h, c.text); ok != c.want {
			t.Errorf("%s：通过=%v，应为 %v：%s", name, ok, c.want, text)
		}
	}
}

// TestSharedReadingFromQuery 核对经查询读到的行同样适用；查询中自拟的汇总别名只在本次查询内视为同一列。
func TestSharedReadingFromQuery(t *testing.T) {
	entry := func(table, field string, block *int, row int, v float64) ledgerEntry {
		return ledgerEntry{abs: v, kind: ledgerQuery, label: field, cell: true, row: row, column: &cellColumn{table: table, field: field, name: field, block: block}}
	}
	first, second := new(int), new(int)
	reading := ledgerEntry{abs: 26.568461, kind: ledgerCompute, money: 1e8, derived: true, reading: &amountReading{money: 1e4, values: []float64{265684.61}}}
	for name, c := range map[string]struct {
		table string
		want  bool
	}{"同一数据列": {"d1", true}, "不同查询的同名别名": {"", false}} {
		l := &numberLedger{entries: []ledgerEntry{entry(c.table, "v", first, 0, 265684.61), entry(c.table, "v", second, 0, 48077.2), reading}}
		if _, ok := l.sharedReading(extractNumbers("4.8 亿元", true)[0]); ok != c.want {
			t.Errorf("%s：%v，应为 %v", name, ok, c.want)
		}
	}
}

// TestUnmarkedAmountHintIsReady 核对退回说明给出可以照抄的计算项，照抄后原文不改即可通过。
func TestUnmarkedAmountHintIsReady(t *testing.T) {
	h := regionIncomeHandler([]any{"北美", json.Number("-92078.44"), json.Number("265684.61"), json.Number("1")})
	text, _ := submitItems(t, h, "北美当期 -9.2 亿元。")
	var res struct{ Error string }
	_ = json.Unmarshal([]byte(text), &res)
	m := regexp.MustCompile(`\{"label":"[^"]+","expr":"[^"]+"\}`).FindString(strings.ReplaceAll(text, `\"`, `"`))
	var item body
	if err := json.Unmarshal([]byte(m), &item); err != nil {
		t.Fatalf("没有可照抄的计算项：%s", text)
	}
	okBody(t, callTool(t, h, "compute", body{"items": []body{item}}))
	if text, ok := submitItems(t, h, "北美当期 -9.2 亿元。"); !ok {
		t.Fatalf("照抄计算后应通过：%s", text)
	}
}

// TestFindingForms 核对删句日志写明类别与列名，不含业务数值。
func TestFindingForms(t *testing.T) {
	h := regionIncomeHandler([]any{"北美", json.Number("-92078.44"), json.Number("265684.61"), json.Number("1")})
	report := &topicConclusionReport{Title: "大区", Sections: []topicConclusionBlock{{Layout: "paragraphs", Items: []string{"北美当期 -9.2 亿元。", "欧洲增长 37.5%。", "北美利润 7.77 亿元。"}}}}
	got := strings.Join(findingForms(h.checkNumbersAndOwners(report, numberCheckEnforce)), " ")
	for _, want := range []string{"unregistered_unit:#亿@dy_sj 当期", "no_source:#%", "no_source:#亿"} {
		if !strings.Contains(got, want) {
			t.Errorf("缺少 %q：%s", want, got)
		}
	}
	if regexp.MustCompile(`[0-9]`).MatchString(got) {
		t.Errorf("日志不应含数值：%s", got)
	}
}

// TestNearestSubmissionText 复现把改后的文字填进 find：说明须给出现有原文；没有相近文字时不给。
func TestNearestSubmissionText(t *testing.T) {
	args := map[string]any{"title": "大区"}
	sections := []any{map[string]any{"heading": "", "items": []any{"欧洲收入同比 +5%。", "北美收入同比 -135%（当期 -9.2 亿元、同期 27 亿元）。"}}}
	args["sections"] = sections
	if got := replaceSubmissionText(args, sections, submissionEdit{Find: "北美收入同比 -135%（当期 -92,078.44 万元）", Replace: "x"}); !strings.Contains(got, "当期 -9.2 亿元、同期 27 亿元") {
		t.Errorf("没有给出现有原文：%s", got)
	}
	if got := replaceSubmissionText(args, sections, submissionEdit{Find: "完全无关的一段话", Replace: "x"}); strings.Contains(got, "最接近") {
		t.Errorf("不应给出不相近的文字：%s", got)
	}
}
