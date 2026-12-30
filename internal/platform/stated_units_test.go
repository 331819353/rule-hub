package platform

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// statedUnitRule 是工单中的规则写法：接口登记的单位是元，实际为万元，折亿除以 10000。
const statedUnitRule = "接口单位列写的是元，实际为万元。单位随值带出，禁止换算；折亿=÷10000。"

// amountInput 是一份登记单位有误的利润数据：数值为万元，登记为元。
func amountInput() conclusionDatasetInput {
	return conclusionDatasetInput{ID: "d1", Dataset: "x", Name: "利润", Columns: []engine.Column{
		{Field: "区域", Label: "区域", Type: "string"}, {Field: "利润", Label: "利润", Type: "decimal", Unit: "元"}},
		Rows: []body{{"区域": "整体", "利润": json.Number("-11719.0")}, {"区域": "负统筹", "利润": json.Number("867.8")}}}
}

// TestTicketScaledAmount 867.8 万元写成 867.8 亿，数字本身有出处，但量级错了一万倍，不能通过核对。
func TestTicketScaledAmount(t *testing.T) {
	in := amountInput()
	in.Columns[1].Unit = "万元"
	l := &numberLedger{}
	l.addColumnRows(in.Rows, in.Rows, in.Columns, ledgerProcessed, "p1")
	for text, want := range map[string]string{"同期负统筹 867.8亿": numberCheckUnmatched, "利润 -11,719.0亿": numberCheckUnmatched, "利润 -11,719.0元": numberCheckUnmatched,
		"同期负统筹 867.8万": numberCheckPassed, "利润 -1.2亿": numberCheckPassed, "利润 -11,719.0万元": numberCheckPassed} {
		if got := checkConclusionNumbers(&topicConclusionReport{Title: text}, l, numberCheckEnforce).Status; got != want {
			t.Errorf("%s：%s，应为 %s", text, got, want)
		}
	}
}

// TestCompiledWritingKeepsUnits 上线链路的撰写材料须与预览一样带有字段单位。
func TestCompiledWritingKeepsUnits(t *testing.T) {
	p := &processedDataset{ID: "p1", Name: "利润", Dataset: "x", Rows: amountInput().Rows, Columns: amountInput().Columns, scope: "期间为 2026-11"}
	all, _ := replayedOutputs([]*processedDataset{p})
	job := compiledWritingJob("利润", "说明利润", engine.RuleOptimization{}, topicConclusionBlock{}, all, nil)
	if got := job.inputs[0].Columns[1].Unit; got != "元" {
		t.Errorf("单位丢失：%q", got)
	}
	if job.inputs[0].scope != p.scope {
		t.Error("取数范围丢失")
	}
}

// TestStatedMoneyUnit 只认写得明确的来源单位，展示要求与取值范围不算。
func TestStatedMoneyUnit(t *testing.T) {
	for text, want := range map[string]string{
		statedUnitRule: "万元",
		"接口有一列单位是元，但实际是万元":          "万元",
		"万元、禁止换算（单位随值带出）、折亿=÷10000": "万元",
		"折亿时除以1亿":           "元",
		"源数据单位为万元，按亿元展示":    "万元",
		"实际为万元以上的客户单独列出":    "",
		"金额以万元为单位展示":        "",
		"实际收入以亿元展示":         "",
		"收入实际为万元，利润实际为元":    "",
		"本月实际 3 万元，低于目标":    "",
		"折亿=÷10000，实际单位：亿元": "",
	} {
		if got := statedMoneyUnit(text); got != want {
			t.Errorf("%s：%q，应为 %q", text, got, want)
		}
	}
}

// TestCorrectUnits 规则写明的单位只更正适用数据集的金额列，不影响比率与数量。
func TestCorrectUnits(t *testing.T) {
	columns := []engine.Column{{Field: "a", Label: "利润", Type: "decimal", Unit: "元"}, {Field: "b", Label: "收入", Type: "decimal"},
		{Field: "c", Label: "利润率", Type: "decimal"}, {Field: "d", Label: "销量", Type: "decimal", Unit: "台"}, {Field: "e", Label: "收入单位", Type: "string"}}
	statements := unitStatements("", []engine.AgentRule{{Enabled: true, Instruction: statedUnitRule, RuleDatasetScope: engine.RuleDatasetScope{DatasetIDs: []string{"x"}}}}, nil, nil)
	units := func(dataset string) (out []string) {
		for _, c := range correctUnits(columns, dataset, statements) {
			out = append(out, c.Unit)
		}
		return out
	}
	if got := units("x"); !slices.Equal(got, []string{"万元", "万元", "", "台", ""}) {
		t.Errorf("适用数据集：%q", got)
	}
	if got := units("y"); !slices.Equal(got, []string{"元", "", "", "台", ""}) {
		t.Errorf("不适用的数据集：%q", got)
	}
}

// TestNamedCodeColumnUnit 接口字段是英文编码且未登记单位时，规则点名的那一列须取得写明的单位；
// 同一规则别的句子提到的数量列、以及只是编码前缀相同的列不受影响。
func TestNamedCodeColumnUnit(t *testing.T) {
	columns := []engine.Column{{Field: "sales", Label: "sales", Type: "decimal"}, {Field: "orderCount", Label: "orderCount", Type: "integer"},
		{Field: "salesUnits", Label: "salesUnits", Type: "decimal"}, {Field: "storeName", Label: "storeName", Type: "string"}}
	design := "金额口径：sales（销售额）登记单位是元，实际单位是万元，禁止换算，单位随值带出；折亿=÷10000。列出 orderCount 与合计。"
	var got []string
	for _, c := range correctUnits(columns, "x", unitStatements(design, nil, nil, nil)) {
		got = append(got, c.Unit)
	}
	if !slices.Equal(got, []string{"万元", "", "", ""}) {
		t.Errorf("单位：%q", got)
	}
}

// TestTidyTicketAmounts 工单中的写法应由平台直接改正，正确的写法保持不变。
func TestTidyTicketAmounts(t *testing.T) {
	in := amountInput()
	in.Columns[1].Unit = "万元"
	in.Columns = append(in.Columns, engine.Column{Field: "同比", Label: "同比(%)", Type: "decimal"}, engine.Column{Field: "销量", Label: "销量", Type: "decimal"})
	in.Rows[0]["同比"], in.Rows[1]["同比"] = json.Number("-3"), json.Number("12.6")
	in.Rows[0]["销量"], in.Rows[1]["销量"] = json.Number("5120"), json.Number("7174.5")
	job := &unitAnalysisJob{inputs: []conclusionDatasetInput{in}, design: statedUnitRule + "增幅类取整。", ids: map[string]string{}}
	h := newRuleConfigMCPHandler(job)
	for text, want := range map[string]string{
		"同期负统筹 867.8亿":                   "同期负统筹 867.8万",
		"利润 <strong>-11,719.0</strong>亿": "利润 <strong>-1.2</strong>亿",
		"利润 -11719.0万元":                  "利润 -1.2亿元",
		"利润 -1.2亿":                       "利润 -1.2亿",
		"负统筹 867.8万元":                    "负统筹 867.8万元",
		"利润同比-3，承压":                      "利润同比-3%，承压",
		"负统筹同比增长 12.6%":                  "负统筹同比增长 13%",
		"负统筹 867.8万元，同比 +12.6%":          "负统筹 867.8万元，同比 +13%",
		"负统筹销量 7174.5万台":                 "负统筹销量 7174.5万台",
	} {
		report := &topicConclusionReport{Title: "利润", Sections: []topicConclusionBlock{{Heading: "概览", Layout: "bullets", Items: []string{text}}}}
		check := h.checkNumbersAndOwners(report, numberCheckEnforce)
		if got := report.Sections[0].Items[0]; got != want {
			t.Errorf("%s\n得到 %s\n应为 %s", text, got, want)
		}
		if len(check.Unmatched) > 0 && !strings.Contains(text, "销量") {
			t.Errorf("%s 改正后仍未通过：%+v", text, check.Unmatched)
		}
	}
}

// TestMixedUnitGrowth 本期与同期单位不同会使同比相差一万倍，须在加工时拒绝；写明换算的可以通过。
func TestMixedUnitGrowth(t *testing.T) {
	columns := []engine.Column{{Field: "本期", Unit: "元"}, {Field: "同期", Unit: "万元"}, {Field: "上期", Unit: "元"}}
	braced := strings.NewReplacer("本期", "{本期}", "同期", "{同期}", "上期", "{上期}")
	for expr, bad := range map[string]bool{"growth(本期, 同期)": true, "(本期-同期)/同期": true, "本期/同期": true,
		"growth(本期, 上期)": false, "growth(本期, 同期*10000)": false, "本期/同期/10000": false, "本期/10000-同期": false, "(本期-上期)/上期*100": false} {
		node, _, err := compileMCPExpr(braced.Replace(expr), func(f string) (string, bool) { return f, true })
		if err != nil {
			t.Fatal(expr, err)
		}
		if _, err := derivedUnit(node, columns, "同比"); (err != nil) != bad {
			t.Errorf("%s：%v", expr, err)
		}
	}
}

// TestFallbackTableShowsUnits 撰写未通过时展示的结果表也须写明单位并使用千分位。
func TestFallbackTableShowsUnits(t *testing.T) {
	in := amountInput()
	all, _ := replayedOutputs([]*processedDataset{{ID: "p1", Name: "利润", Dataset: "x", Rows: in.Rows, Columns: in.Columns}})
	section := detailSection(all[0], nil, amountStyle{commas: true})
	if section.Columns[1] != "利润（元）" || section.Rows[0][1] != "-11,719" {
		t.Errorf("%q %q", section.Columns, section.Rows)
	}
}

// TestImplausibleGrowthWarns 同比 +2894% 须提示核对同期取数与单位，正常幅度不提示。
func TestImplausibleGrowthWarns(t *testing.T) {
	for value, want := range map[string]int{"2894": 1, "-75": 0} {
		p := &processedDataset{ID: "p1", Rows: []body{{"利润同比": json.Number(value)}}}
		report := &verificationReport{}
		checkGrowthRange(p, processedStepLog{Detail: body{"field": "利润同比", "expr": "growth({本期}, {同期})"}}, report)
		if len(report.Warnings) != want {
			t.Errorf("%s：%+v", value, report.Warnings)
		}
	}
}

// TestComputedAmountUnits 计算工具得出的合计、差额与平均须带单位：写错为元时改正；表头写错时改表头，数值不换算。
func TestComputedAmountUnits(t *testing.T) {
	in := conclusionDatasetInput{ID: "d1", Dataset: "x", Name: "门店", Columns: []engine.Column{
		{Field: "门店", Label: "门店", Type: "string"}, {Field: "销售额", Label: "销售额", Type: "decimal", Unit: "万元"}},
		Rows: []body{{"门店": "金桥店", "销售额": json.Number("82878.6")}, {"门店": "天河店", "销售额": json.Number("74776.8")}, {"门店": "和平店", "销售额": json.Number("41988.8")}}}
	for _, label := range []string{"前两名合计（万元）", "前两名合计", "前两名合计（元）"} {
		h := newRuleConfigMCPHandler(&unitAnalysisJob{inputs: []conclusionDatasetInput{in}, ids: map[string]string{}})
		l := &numberLedger{}
		l.addValue("157655.4", ledgerCompute, "计算 c1「"+label+"」")
		// 折算后的结果不在原始数值之中，按标签的单位处理。
		l.addValue("15.76554", ledgerCompute, "计算 c2「前两名合计（亿元）」")
		h.recorded = l.entries
		report := &topicConclusionReport{Title: "两者合计 157,655.40 元，即 15.77 亿元", Sections: []topicConclusionBlock{{Layout: "table",
			Columns: []string{"门店", "销售额（元）"}, Rows: [][]string{{"金桥店", "82,878.60"}, {"天河店", "74,776.80"}, {"合计", "199,644.20"}}}}}
		check := h.checkNumbersAndOwners(report, numberCheckEnforce)
		if report.Title != "两者合计 15.77 亿元，即 15.77 亿元" {
			t.Errorf("%s：标题 %q", label, report.Title)
		}
		if s := report.Sections[0]; s.Columns[1] != "销售额（万元）" || s.Rows[0][1] != "82,878.60" || s.Rows[2][1] != "199,644.20" {
			t.Errorf("%s：表格 %q %q", label, s.Columns, s.Rows)
		}
		if check.Status != numberCheckPassed {
			t.Errorf("%s：%+v", label, check)
		}
	}
}

// TestPairedAmounts 原文已并列写出折算值时不再折亿，括号内外不能变成同一个数；单位写错的仍改正。
func TestPairedAmounts(t *testing.T) {
	in := conclusionDatasetInput{ID: "d1", Dataset: "x", Name: "门店", Columns: []engine.Column{{Field: "销售额", Label: "销售额", Type: "decimal", Unit: "万元"}},
		Rows: []body{{"销售额": json.Number("82878.6")}, {"销售额": json.Number("50690.6")}}}
	h := newRuleConfigMCPHandler(&unitAnalysisJob{inputs: []conclusionDatasetInput{in}, design: "实际单位是万元，折亿=÷10000。", ids: map[string]string{}})
	for text, want := range map[string]string{
		"金桥店 82,878.60 万元（约 8.29 亿元）": "金桥店 82,878.60 万元（约 8.29 亿元）",
		"金桥店 8.29 亿元（82,878.60 万元）":   "金桥店 8.29 亿元（82,878.60 万元）",
		"金桥店 82,878.60 元（约 8.29 亿元）":  "金桥店 82,878.60 万元（约 8.29 亿元）",
		"金桥店 82,878.60 万元（11 个订单）":    "金桥店 8.29 亿元（11 个订单）",
	} {
		report := &topicConclusionReport{Title: text}
		h.checkNumbersAndOwners(report, numberCheckEnforce)
		if report.Title != want {
			t.Errorf("%s：%q，应为 %q", text, report.Title, want)
		}
	}
}

// TestTonedAmountsFold 整段带语气样式（如标红的亏损提示）的文字同样要折亿，样式分段与正文保持一致；
// 否则同一份结论里没有样式的写「3.1亿」，带样式的仍是「31047万元」。
func TestTonedAmountsFold(t *testing.T) {
	in := conclusionDatasetInput{ID: "d1", Dataset: "x", Name: "利润", Columns: []engine.Column{
		{Field: "区域", Label: "区域", Type: "string"}, {Field: "增量", Label: "增量", Type: "decimal", Unit: "万元"}},
		Rows: []body{{"区域": "并购区", "增量": json.Number("31047")}, {"区域": "平台", "增量": json.Number("867.8")}}}
	rule := "|X|≥10000万折亿保留1位小数，<10000万取整禁小数；单位随值带出。"
	h := newRuleConfigMCPHandler(&unitAnalysisJob{inputs: []conclusionDatasetInput{in}, design: rule, ids: map[string]string{}})
	for text, want := range map[string]string{
		"并购区增量31047万元": "并购区增量3.1亿元",
		"并购区增量31047万":  "并购区增量3.1亿",
		"平台增量868万元":    "平台增量868万元",
	} {
		report := &topicConclusionReport{Title: "利润", Sections: []topicConclusionBlock{{Layout: "bullets", Items: []string{text}}}}
		report.setStyledText("/sections/0/items/0", []conclusionPart{{Text: text, Tone: "critical"}})
		check := h.checkNumbersAndOwners(report, numberCheckEnforce)
		parts := report.StyledText["/sections/0/items/0"]
		if got := report.Sections[0].Items[0]; got != want || len(parts) != 1 || parts[0].Text != want || parts[0].Tone != "critical" {
			t.Errorf("%s：正文 %q，样式分段 %+v，应为 %q", text, got, parts, want)
		}
		if len(check.Unmatched) > 0 {
			t.Errorf("%s 未通过核对：%+v", text, check.Unmatched)
		}
	}
}

// TestNoCommasWording 「禁千分位」与「不要千分位」同样表示金额不加千分位；没有写明时默认使用。
func TestNoCommasWording(t *testing.T) {
	for rule, want := range map[string]bool{"禁千分位、禁两位小数": false, "禁止使用千分位": false, "不要千分位": false, "金额使用千分位": true, "单位随值带出": true} {
		if got := amountStyleOf([]string{rule}).commas; got != want {
			t.Errorf("%s：千分位 %v，应为 %v", rule, got, want)
		}
	}
}
