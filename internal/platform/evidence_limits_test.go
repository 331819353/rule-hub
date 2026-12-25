package platform

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// largeUnit 模拟数据集很多的单元：先有若干份很长的明细，最后才是结论要引用的汇总结果。
func largeUnit(details, rows int) *ruleConfigMCPHandler {
	h := newRuleConfigMCPHandler(&unitAnalysisJob{title: "大单元"})
	text := func(f string) engine.Column { return engine.Column{Field: f, Label: f, Type: "string"} }
	number := func(f string) engine.Column { return engine.Column{Field: f, Label: f, Type: "decimal"} }
	for d := range details {
		p := &processedDataset{ID: fmt.Sprintf("p%d", d+1), Name: fmt.Sprintf("有效记录%d", d+1),
			Columns: []engine.Column{number("id"), text("区域"), text("说明"), number("数量"), number("金额")}}
		for i := range rows {
			p.Rows = append(p.Rows, body{"id": i + 1, "区域": "华东", "说明": strings.Repeat("明细", 60), "数量": i%9 + 1, "金额": fmt.Sprintf("%d.37", i*3)})
		}
		h.processed = append(h.processed, p)
	}
	h.processed = append(h.processed, &processedDataset{ID: "p99", Name: "区域超时率", Columns: []engine.Column{text("区域"), number("工单数"), number("超时率")},
		Rows: []body{{"区域": "华南", "工单数": "110103", "超时率": "17.08"}, {"区域": "西南", "工单数": "107892", "超时率": "17.00"}, {"区域": "华东", "工单数": "115848", "超时率": "16.67"}}})
	return h
}

// TestLedgerKeepsSummariesAfterLongDetails 重现大单元的误报：明细合计超过台账上限时，排在后面的汇总结果仍须能作为出处，
// 明细的流水号则不能为没有出现过的数字作证。
func TestLedgerKeepsSummariesAfterLongDetails(t *testing.T) {
	h := largeUnit(4, 20000)
	check := h.checkNumbersAndOwners(items("华南工单 110,103 单，超时率 17.08%。"), numberCheckEnforce)
	if len(check.Unmatched) != 0 || len(check.Misattributed) != 0 {
		t.Fatalf("汇总结果中的数字应有出处：%+v", check)
	}
	if l := h.numberLedger(); l.dropped != 0 {
		t.Fatalf("不应丢弃数字，dropped=%d", l.dropped)
	}
	// 13,579 只是未展示过的明细流水号。
	if check := h.checkNumbersAndOwners(items("华南工单 13,579 单。"), numberCheckEnforce); len(check.Unmatched) != 1 {
		t.Fatalf("流水号不能作为出处：%+v", check)
	}
	// 查询读取过的明细行仍是合法出处。
	if r := h.queryDataset(json.RawMessage(`{"dataset":"p1","filters":[{"field":"id","op":"eq","value":13579}]}`)); r.IsError {
		t.Fatal(r.Content[0].Text)
	}
	if check := h.checkNumbersAndOwners(items("第 13,579 号记录金额为 40,734.37 元。"), numberCheckEnforce); len(check.Unmatched) != 0 {
		t.Fatalf("查询过的行应有出处：%+v", check)
	}
}

// TestReviewTasksFitToolLimit 核对任务与修改任务在数据很多时也不能超过智能体端的字数上限，且待处理的文字在最前面、一字不少。
func TestReviewTasksFitToolLimit(t *testing.T) {
	h := largeUnit(60, 40)
	report := items("西南超时率为三个区域中最高。")
	claims := &claimCheckHandler{data: h, texts: findClaimTexts(report, nil), claims: map[string]conclusionClaim{}, doubted: map[string]bool{}}
	revision := &conclusionRevisionHandler{data: h, report: report, issues: []conclusionIssue{{Path: "/sections/0/items/0", Problems: []string{"「最高」不成立"}}}}
	for name, c := range map[string]struct{ text, first string }{
		"get_claim_task":    {claims.call(t.Context(), "get_claim_task", nil).Content[0].Text, `{"texts":[`},
		"get_revision_task": {revision.call(t.Context(), "get_revision_task", nil).Content[0].Text, `{"edits":[`},
	} {
		if n := len([]rune(c.text)); n > writingContextRunes+100 {
			t.Fatalf("%s 有 %d 字，会被截断", name, n)
		}
		if !strings.HasPrefix(c.text, c.first) || !strings.Contains(c.text[:600], "西南超时率为三个区域中最高") {
			t.Fatalf("%s 的待处理文字应在最前面：%.200s", name, c.text)
		}
		// 汇总结果的行优先保留，省略的明细须标明。
		if !strings.Contains(c.text, `"110103"`) || !strings.Contains(c.text, `"rowsOmitted":true`) {
			t.Fatalf("%s 应保留汇总结果的行并标明省略", name)
		}
	}
	// 数据不多时一行也不省略。
	if text := (&claimCheckHandler{data: claimData(), texts: claims.texts}).call(t.Context(), "get_claim_task", nil).Content[0].Text; strings.Contains(text, "rowsOmitted") {
		t.Fatal("放得下时不应省略数据行")
	}
}

// TestCrosstabOwnersComeFromHeader 横向表以表头为对象：末列填写的对象不是其他格的主语，放错列的数字仍须指出。
func TestCrosstabOwnersComeFromHeader(t *testing.T) {
	h := newRuleConfigMCPHandler(&unitAnalysisJob{})
	h.processed = []*processedDataset{{ID: "p1", Name: "退货", Columns: []engine.Column{{Field: "产品线", Label: "产品线", Type: "string"}, {Field: "数量", Label: "数量", Type: "decimal"}},
		Rows: []body{{"产品线": "冰箱", "数量": "11548"}, {"产品线": "空调", "数量": "9122"}, {"产品线": "洗衣机", "数量": "8376"}}}}
	table := func(cells ...string) *topicConclusionReport {
		return &topicConclusionReport{Title: "退货", Sections: []topicConclusionBlock{{Heading: "数量", Columns: []string{"业务环节", "冰箱", "空调", "洗衣机", "数量最多产品线"}, Rows: [][]string{cells}}}}
	}
	if check := h.checkNumbersAndOwners(table("退货", "11,548", "9,122", "8,376", "冰箱"), numberCheckEnforce); len(check.Misattributed) != 0 {
		t.Fatalf("正确的横向表不应退回：%+v", check.Misattributed)
	}
	if check := h.checkNumbersAndOwners(table("退货", "11,548", "8,376", "9,122", "冰箱"), numberCheckEnforce); len(check.Misattributed) != 2 {
		t.Fatalf("放错列的两个数字都应指出：%+v", check.Misattributed)
	}
}

// TestDetailSerialsDoNotOwnNumbers 明细的流水号不能证明数字属于另一个对象；汇总结果中的数值仍可以。
func TestDetailSerialsDoNotOwnNumbers(t *testing.T) {
	h := largeUnit(1, 20000)
	h.recorded = []ledgerEntry{{abs: 13579, kind: ledgerQuery, label: "查询"}}
	if check := h.checkNumbersAndOwners(items("华南工单 13,579 单。"), numberCheckEnforce); len(check.Misattributed) != 0 {
		t.Fatalf("13,579 只是华东明细的流水号：%+v", check.Misattributed)
	}
	if check := h.checkNumbersAndOwners(items("华南工单 115,848 单。"), numberCheckEnforce); len(check.Misattributed) != 1 {
		t.Fatalf("115,848 是华东的工单数，应指出：%+v", check)
	}
}

// TestDesignerSeesRequiredTotalColumn 合计断言要求的结果列名须告诉设计者，按类合并断言时也不能丢失。
func TestDesignerSeesRequiredTotalColumn(t *testing.T) {
	job := planJob(18)
	job.optimization.LogicCards[0].Assertions = nil
	for i, in := range job.inputs {
		job.optimization.LogicCards[0].Assertions = append(job.optimization.LogicCards[0].Assertions,
			engine.RuleAssertion{ID: fmt.Sprintf("a%d", i+1), Kind: engine.AssertionTotal, Description: "数量合计", DatasetID: in.Dataset, SourceField: "金额", ResultField: fmt.Sprintf("数量合计%d", i%2)})
	}
	h := newProcessingPlanHandler(newRuleConfigMCPHandler(job))
	text := h.call(t.Context(), "get_unit_context", nil).Content[0].Text
	for _, name := range []string{`"resultField":"数量合计0"`, `"resultField":"数量合计1"`} {
		if !strings.Contains(text, name) {
			t.Fatalf("上下文缺少 %s", name)
		}
	}
}

// TestPlaceholderKeysAndHint 占位内容的键与 datasets 写法相同，范围小的优先；缺少内容时说明收到了什么、哪些键认不出。
func TestPlaceholderKeysAndHint(t *testing.T) {
	h := newProcessingPlanHandler(newRuleConfigMCPHandler(planJob(18)))
	class := h.classes[0]
	own, other := class.Datasets[0], class.Datasets[1]
	given := map[string]map[string]any{class.ID: {"列名": "类"}, own: {"列名": "单个"}, "金额列": {"d1": "x"}}
	if got := h.placeholders(given, own)["列名"]; got != "单个" {
		t.Fatalf("单个数据集应优先：%v", got)
	}
	if got := h.placeholders(given, other)["列名"]; got != "类" {
		t.Fatalf("其余数据集取类的内容：%v", got)
	}
	in, _ := h.inner.resolveDataset(own)
	if got := h.placeholders(map[string]map[string]any{in.Name: {"列名": "按名称"}}, own)["列名"]; got != "按名称" {
		t.Fatalf("数据集名称也可作键：%v", got)
	}
	out, ok := runPlan(h, `{"name":"按月合计","datasets":["k1","k2"],"vars":{"金额列":{"d1":"合计"}},"steps":[{"op":"aggregate","ruleRef":"L1","groupBy":["月份"],"metrics":[{"alias":"[[金额列]]","op":"sum","field":"金额"}]}]}`)
	if text := fmt.Sprint(out); ok || !strings.Contains(text, "无法识别的键：金额列（d1）") {
		t.Fatalf("应指出认不出的键：%s", text)
	}
}

// TestGapIsAnAmount 「缺口最大」按差额核对：达成率最低的不一定缺口最大，用达成率排名须退回，算出差额后原句成立。
func TestGapIsAnAmount(t *testing.T) {
	h := newRuleConfigMCPHandler(&unitAnalysisJob{inputs: []conclusionDatasetInput{{ID: "d1", Name: "达成",
		Columns: []engine.Column{{Field: "区域", Type: "string"}, {Field: "销售", Type: "decimal"}, {Field: "预算", Type: "decimal"}, {Field: "达成率", Type: "decimal"}},
		Rows:    []body{{"区域": "华北", "销售": "15690.56", "预算": "27558.46", "达成率": "56.94"}, {"区域": "西南", "销售": "14552.88", "预算": "25874.62", "达成率": "56.24"}}}}})
	claim := conclusionClaim{Text: "t1", Quote: "华北缺口最大", Kind: claimRank, Dataset: "d1", Subject: map[string]any{"区域": "华北"}, Measure: "达成率", Order: "asc", Position: 1}
	if _, err := h.evaluateClaim(claim); err == nil || !strings.Contains(err.Error(), "差额") {
		t.Fatalf("应要求先算差额：%v", err)
	}
	claim.Steps = []mcpProcessStep{{Op: "derive", Field: "缺口", Expr: "{预算} - {销售}"}}
	claim.Measure, claim.Order = "缺口", "desc"
	if v, err := h.evaluateClaim(claim); err != nil || !v.OK {
		t.Fatalf("华北差额最大，应成立：%+v %v", v, err)
	}
	claim = conclusionClaim{Text: "t1", Quote: "西南达成率最低", Kind: claimRank, Dataset: "d1", Subject: map[string]any{"区域": "西南"}, Measure: "达成率", Order: "asc", Position: 1}
	if v, err := h.evaluateClaim(claim); err != nil || !v.OK {
		t.Fatalf("比率本身的名次照常核对：%+v %v", v, err)
	}
}

// TestRankSubjectMustAppearInText 名次的对象须出现在原文中：取错对象算得的不成立不能用来修改正确的结论，真正写错的仍须指出。
func TestRankSubjectMustAppearInText(t *testing.T) {
	h := newRuleConfigMCPHandler(&unitAnalysisJob{inputs: []conclusionDatasetInput{{ID: "d1", Name: "投诉记录", Columns: []engine.Column{{Field: "区域", Type: "string"}, {Field: "超时率", Type: "decimal"}},
		Rows: []body{{"区域": "西南", "超时率": "17.52"}, {"区域": "华东", "超时率": "17.09"}}}}})
	check := func(text, quote string) (string, []falseClaim) {
		c := &claimCheckHandler{data: h, texts: findClaimTexts(items(text), nil), claims: map[string]conclusionClaim{}, doubted: map[string]bool{}}
		args, _ := json.Marshal(body{"claims": []body{{"text": "t1", "quote": quote, "kind": "rank", "dataset": "d1", "subject": body{"区域": "华东"}, "measure": "超时率", "order": "desc", "position": 1}}})
		res := c.call(t.Context(), "submit_claims", args)
		_, _, wrong := c.results()
		return res.Content[0].Text, wrong
	}
	if text, wrong := check("三类工单中投诉记录超时率最高（17.09%）。", "投诉记录超时率最高"); len(wrong) != 0 || !strings.Contains(text, "原文没有提到") {
		t.Fatalf("取错对象不能判为结论有误：%s %v", text, wrong)
	}
	if _, wrong := check("华东投诉超时率最高（17.09%）。", "华东投诉超时率最高"); len(wrong) != 1 {
		t.Fatalf("真正写错的名次须指出：%v", wrong)
	}
}

// TestMisplacedVarsAreNamed vars 写错位置时指出在哪里，写对时不提示。
func TestMisplacedVarsAreNamed(t *testing.T) {
	for raw, want := range map[string]string{
		`{"vars":{"k1":{}},"recipes":[]}`:                                      "参数顶层",
		`{"recipes":[{"name":"汇总","steps":[{"op":"sort"},{"vars":{"a":1}}]}]}`: "「汇总」的第 2 步",
		`{"recipes":[{"name":"汇总","vars":{"k1":{}},"steps":[{"op":"sort"}]}]}`: "",
	} {
		if got := misplacedVars(json.RawMessage(raw)); got != want {
			t.Errorf("%s → %q，应为 %q", raw, got, want)
		}
	}
}
