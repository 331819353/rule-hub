package platform

import (
	"context"
	"encoding/json"
	"rulehub/internal/engine"
	"slices"
	"strings"
	"testing"
)

// TestDesignRuleOf 确认只有写明内容、格式或标题的设计思路才限制章节，只有方向的不限制。
func TestDesignRuleOf(t *testing.T) {
	for design, want := range map[string]designRule{
		"": {},
		"分析生成代次分布的分布情況":                         {},
		"## 核心分析维度\n1. **库存**：周转\n2. **售后**：投诉": {},
		"## 展示标题\n1. 总体判断：一段话":                  {Titles: []string{"总体判断"}},
		"## 展示标题\n- 總體判斷\n- 明细":                 {Titles: []string{"總體判斷", "明细"}},
		"只需要以下内容：\n1. 总体判断：一段话\n2. 明细：表格":       {Titles: []string{"总体判断", "明细"}},
		"只输出一个板块，总结代次":                          {Count: 1},
		"只需要整體判斷":                               {Cited: true},
		"用一段话概括任务的代次分布。":                        {Cited: true},
	} {
		got := designRuleOf(design)
		if !slices.Equal(got.Titles, want.Titles) || got.Count != want.Count || got.Cited != want.Cited {
			t.Errorf("%q: got %+v, want %+v", design, got, want)
		}
	}
}

// TestApplyDesignRule 确认多出、缺少、乱序或没有依据的章节被退回；次数用完后按声明的标题删去多余章节并同步样式路径。
func TestApplyDesignRule(t *testing.T) {
	report := func(sections ...[2]string) *topicConclusionReport {
		r := &topicConclusionReport{Title: "结论"}
		for i, s := range sections {
			r.Sections = append(r.Sections, topicConclusionBlock{Heading: s[0], DesignBasis: s[1], Layout: "paragraphs", Items: []string{s[0]}})
			r.setStyledText("/sections/"+string(rune('0'+i))+"/items/0", []conclusionPart{{Text: s[0], Tone: "info"}})
		}
		return r
	}
	titled := "## 展示标题\n- 總體判斷\n- 明细"
	for name, tc := range map[string]struct {
		design string
		report *topicConclusionReport
		want   string
	}{
		"matched by basis": {titled, report([2]string{"总体判断", "總體判斷"}, [2]string{"明细", ""}), ""},
		"extra":            {titled, report([2]string{"总体判断", "總體判斷"}, [2]string{"明细", ""}, [2]string{"建议", ""}), "「建议」不在"},
		"missing":          {titled, report([2]string{"明细", ""}), "缺少板块「總體判斷」"},
		"order":            {titled, report([2]string{"明细", ""}, [2]string{"总体判断", "總體判斷"}), "板块顺序"},
		"count":            {"只输出一个板块", report([2]string{"a", ""}, [2]string{"b", ""}), "提交了 2 个"},
		"cited":            {"先用一段话总体判断，再用表格列出明细", report([2]string{"总体", "用一段话总体判断"}, [2]string{"明细", "用表格列出明细"}), ""},
		"not in design":    {"用一段话概括代次分布", report([2]string{"概况", "用一段话概括代次分布"}, [2]string{"明细", "列出明细"}), "「明细」没有对应"},
		"same excerpt":     {"用一段话概括代次分布", report([2]string{"概况", "用一段话概括代次分布"}, [2]string{"明细", "代次分布"}), "「明细」没有对应"},
		"open design":      {"分析代次分布", report([2]string{"概况", ""}, [2]string{"明细", ""}), ""},
	} {
		got := applyDesignRule(tc.report, tc.design, 0, false)
		if tc.want == "" && got != "" || !strings.Contains(got, tc.want) {
			t.Errorf("%s: %q", name, got)
		}
		if got == "" && slices.ContainsFunc(tc.report.Sections, func(s topicConclusionBlock) bool { return s.DesignBasis != "" }) {
			t.Errorf("%s: the basis must not be delivered", name)
		}
	}
	last := report([2]string{"建议", ""}, [2]string{"明细", ""}, [2]string{"总体判断", "總體判斷"})
	if applyDesignRule(last, titled, designGateMaxRejects, false) != "" || len(last.Sections) != 2 || last.Sections[0].Heading != "总体判断" ||
		last.StyledText["/sections/0/items/0"][0].Text != "总体判断" || last.StyledText["/sections/1/items/0"][0].Text != "明细" || len(last.StyledText) != 2 {
		t.Fatalf("%+v", last)
	}
}

// TestDesignGateOnSubmission 确认单元与主题的提交都经过同一项检查，退回有限次后仍会交付。
func TestDesignGateOnSubmission(t *testing.T) {
	design := "## 展示标题\n- 总体判断"
	raw, _ := json.Marshal(body{"title": "结论", "references": []string{}, "sections": []body{
		{"heading": "总体判断", "layout": "paragraphs", "items": []string{"华东未达标"}}, {"heading": "建议", "layout": "paragraphs", "items": []string{"尽快核对"}}}})
	job := compiledWritingFixture()
	job.design, job.optimization = design, nil
	unit := newRuleConfigMCPHandler(job)
	units := topicMaterialUnits()[:1] // 只检验板块规则，单元覆盖另见 topic_coverage_test.go
	topic := newAnalysisTopicMCPHandler(nil, "经营", design, units, nil)
	topic.data, topic.owners = newTopicMaterials("经营", design, units)
	for name, submit := range map[string]func() (mcpToolResult, *topicConclusionReport){
		"unit": func() (mcpToolResult, *topicConclusionReport) {
			return unit.call(t.Context(), "submit_unit_conclusion", raw), unit.acceptedReport()
		},
		"topic": func() (mcpToolResult, *topicConclusionReport) {
			return topic.call(t.Context(), "submit_topic_conclusion", raw), topic.acceptedReport()
		},
	} {
		for i := range designGateMaxRejects {
			if res, _ := submit(); !res.IsError {
				t.Fatal(name, "extra section accepted at attempt", i)
			}
		}
		if res, report := submit(); res.IsError || len(report.Sections) != 1 || report.Sections[0].Heading != "总体判断" {
			t.Fatal(name, res.StructuredContent)
		}
	}
}

// TestNarrativeSections 确认要求说明或分析的板块只给表格时被退回，写成文字后通过；点名明细、表格或只声明标题时不受影响，
// 次数用完后照常交付。
func TestNarrativeSections(t *testing.T) {
	for basis, want := range map[string]bool{
		"先说明门店销售表现": true, "再分析品类构成": true, "總結各區域差異": true, "说明3个表现较差的门店": true,
		"列出品类销售明细": false, "用表格说明各门店销售额": false, "用一张表分析费用": false, "按销售额排名并说明": false, "比较各渠道": false, "": false,
	} {
		if got := needsNarrative(basis); got != want {
			t.Errorf("%q: got %v", basis, got)
		}
	}
	const design = "先说明门店销售表现，再列出品类销售明细。"
	report := func(layout, basis string) *topicConclusionReport {
		return &topicConclusionReport{Title: "结论", Sections: []topicConclusionBlock{
			{Heading: "门店", DesignBasis: basis, Layout: layout, Items: []string{"金桥店最高"}, Columns: []string{"门店"}, Rows: [][]string{{"金桥店"}}},
			{Heading: "明细", DesignBasis: "列出品类销售明细", Layout: "table", Columns: []string{"品类"}, Rows: [][]string{{"空调"}}}}}
	}
	if got := applyDesignRule(report("table", "先说明门店销售表现"), design, 0, false); !strings.Contains(got, "「门店」只有表格") || strings.Contains(got, "「明细」只有") {
		t.Fatal(got)
	}
	if got := applyDesignRule(report("paragraphs", "先说明门店销售表现"), design, 0, false); got != "" {
		t.Fatal(got)
	}
	if got := applyDesignRule(report("table", "先说明门店销售表现"), design, designGateMaxRejects, false); got != "" {
		t.Fatal("delivery must not be blocked forever:", got)
	}
	if got := applyDesignRule(&topicConclusionReport{Title: "结论", Sections: []topicConclusionBlock{{Heading: "渠道分析", Layout: "table", Columns: []string{"渠道"}, Rows: [][]string{{"线上"}}}}}, "## 展示标题\n- 渠道分析", 0, false); got != "" {
		t.Fatal("a declared title does not ask for prose:", got)
	}
	// 设计思路没有限定板块时，依据取自输出计划中的同名板块。
	plan := &outputPlan{Sections: []plannedSection{{Heading: "门店", Basis: "说明门店销售表现"}}}
	open := report("table", "")
	plan.fillBasis(open.Sections)
	if got := applyDesignRule(open, "说明门店销售表现", 0, false); !strings.Contains(got, "「门店」只有表格") {
		t.Fatal(got)
	}
	(*outputPlan)(nil).fillBasis(open.Sections)
}

// noHeadingDesign 是只按对象行输出、禁止任何标题的设计思路，结构取自线上的经营分析主题。
const noHeadingDesign = "只输出命中分支。正文禁止输出任何标题。\n首行为主结论，独立一行。\n其后为对象行列表，每个对象一条。"

// TestHeadingBan 确认只有针对全部标题的禁令才生效，点名某个标题或标题前缀的写法不算；声明了标题时以声明为准。
func TestHeadingBan(t *testing.T) {
	for design, want := range map[string]bool{
		noHeadingDesign:                  true,
		"正文无标题行，逐条输出":                    true,
		"不得输出任何标题行、章节标题":                 true,
		"正文禁止輸出任何標題":                     true,
		"禁止\"第一层\"分层标题":                  false,
		"不带任何标题前缀，直接写短评":                 false,
		"只输出经营概况":                        false,
		"## 展示标题\n- 总体判断\n\n除此之外不要写任何标题": false,
	} {
		if got := designRuleOf(design).NoHeadings; got != want {
			t.Errorf("%q: got %v", design, got)
		}
	}
	if !strings.Contains(designRuleOf(noHeadingDesign).instruction(), "heading 一律留空") {
		t.Error("the ban must reach the writer")
	}
}

// TestDropStraySections 用线上出现过的板块形态核对整理结果：对象行与没有标题的板块保留，自拟分节删去并留下记录；
// 全是自拟分节时不改动内容并返回假；没有禁止标题的设计思路不受影响。
func TestDropStraySections(t *testing.T) {
	report := func(headings ...string) *topicConclusionReport {
		r := &topicConclusionReport{Title: "制冷产业"}
		for i, h := range headings {
			r.Sections = append(r.Sections, topicConclusionBlock{Heading: h, Layout: "bullets", Items: []string{"第" + h}})
			r.setStyledText("/sections/"+string(rune('0'+i))+"/items/0", []conclusionPart{{Text: "第" + h, Tone: "info"}})
		}
		return r
	}
	mixed := report("利润质量：毛利率下降", "", "制冷产业对象行结论", "趋势判断")
	if !mixed.dropStraySections(noHeadingDesign) || len(mixed.Sections) != 2 || mixed.Sections[1].Heading != "制冷产业对象行结论" ||
		mixed.StyledText["/sections/1/items/0"][0].Text != "第制冷产业对象行结论" || !slices.Equal(mixed.RemovedSections, []string{"利润质量：毛利率下降", "趋势判断"}) {
		t.Fatalf("%+v", mixed)
	}
	if applyDesignRule(mixed, noHeadingDesign, designGateMaxRejects, false) != "" || mixed.Sections[1].Heading != "" {
		t.Fatal("no heading may be delivered:", mixed.Sections)
	}
	if notices := mixed.coverageNotices(); len(notices) != 1 || !strings.Contains(notices[0], "趋势判断") {
		t.Fatal(notices)
	}
	cited := report("总评", "趋势判断")
	cited.Sections[0].DesignBasis = "首行为主结论"
	if !cited.dropStraySections(noHeadingDesign) || len(cited.Sections) != 1 || cited.Sections[0].Heading != "总评" {
		t.Fatalf("%+v", cited.Sections)
	}
	if all := report("智家整体", "趋势判断"); all.dropStraySections(noHeadingDesign) || len(all.Sections) != 2 {
		t.Fatal("a conclusion made only of invented sections must be refused")
	}
	if open := report("概况", "明细"); !open.dropStraySections("用一段话概括代次分布") || len(open.Sections) != 2 {
		t.Fatal("designs without a heading ban keep their sections")
	}
}

// TestStrayTopicRefused 确认主题提交全是自拟分节时，退回次数用完、最后一次提交与中断恢复都不交付，
// 综合改为返回明确的错误，不会用各单元结论代替；改正后仍可正常交付。
func TestStrayTopicRefused(t *testing.T) {
	submit := func(h *analysisTopicMCPHandler, heading string, final bool) mcpToolResult {
		raw, _ := json.Marshal(body{"title": "结论", "references": []string{}, "platformFinalSubmission": final, "sections": []body{
			{"heading": heading, "layout": "paragraphs", "items": []string{"华东未达标"}}}})
		return h.call(t.Context(), "submit_topic_conclusion", raw)
	}
	units := topicMaterialUnits()[:1]
	open := func() *analysisTopicMCPHandler {
		h := newAnalysisTopicMCPHandler(nil, "经营", noHeadingDesign, units, nil)
		h.data, h.owners = newTopicMaterials("经营", noHeadingDesign, units)
		h.reviewing = true
		return h
	}
	h := open()
	for i := range designGateMaxRejects + 2 {
		if res := submit(h, "趋势判断", i > designGateMaxRejects); !res.IsError {
			t.Fatal("accepted at attempt", i)
		}
	}
	if h.recoverDraft(t.Context()) != nil {
		t.Fatal("recovery must not deliver invented sections")
	}
	err := h.deliveryError(invalidPiOutput())
	if !designUnmet(err) {
		t.Fatal(err)
	}
	topic := topicConfig{Name: "经营", Compiled: &engine.CompiledTopicPlan{Format: topicPlanDeep, Sections: []string{units[0].SectionCode}}}
	if report, got := (&Server{}).composeDeep(t.Context(), topic, units, func(context.Context, []topicUnitConclusion) (*topicConclusionReport, error) { return nil, err }); report != nil || !designUnmet(got) {
		t.Fatal(report, got)
	}
	if res := submit(h, "", false); res.IsError || h.acceptedReport() == nil {
		t.Fatal(res.StructuredContent)
	}
	// 其他失败仍可改用各单元结论；分支只写在文字里时不能。
	if h = open(); designUnmet(h.deliveryError(invalidPiOutput())) {
		t.Fatal("ordinary failures keep the fallback")
	}
	if h.topicDesign += "\n\n" + branchTextMark + "本次入参：产业 = A。"; !designUnmet(h.deliveryError(invalidPiOutput())) {
		t.Fatal("units of other branches must not be delivered")
	}
}

// TestExcerptMatching 确认摘录只忽略排版符号与繁简差异，不放宽字句；三种不成立的情形分别说明改法。
func TestExcerptMatching(t *testing.T) {
	const design = "| 层级 | 输出要求 |\n| 大区 | 逐行输出【大区】→ 收入、同比；只写未达标的 |\n| 产业 | 用一段话说明產業結構 |"
	for basis, want := range map[string]excerptState{
		"| 大区 | 逐行输出【大区】→ 收入、同比": excerptFound,
		"大区：逐行输出大区 - 收入，同比":      excerptFound,   // 省去或换掉表格线、括号与箭头
		"用一段话说明产业结构":             excerptFound,   // 简体摘录繁体原文
		"逐行输出大区的收入、同比":           excerptUnknown, // 多一个字
		"逐行输出各产业":                excerptUnknown,
		"":                       excerptEmpty,
		"→":                      excerptEmpty,
	} {
		if got := citedSections(design, []topicConclusionBlock{{DesignBasis: basis}})[0]; got != want {
			t.Errorf("%q: got %d want %d", basis, got, want)
		}
	}
	same := citedSections(design, []topicConclusionBlock{{DesignBasis: "用一段话说明产业结构"}, {DesignBasis: "说明产业结构"}})
	if same[0] != excerptFound || same[1] != excerptTaken {
		t.Fatal(same)
	}
	for state, want := range map[excerptState]string{excerptEmpty: "没有填写", excerptUnknown: "找不到", excerptTaken: "已被前面的板块引用"} {
		if !strings.Contains(state.advice("甲"), want) {
			t.Error(state, state.advice("甲"))
		}
	}
}
