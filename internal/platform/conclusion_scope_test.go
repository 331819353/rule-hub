package platform

import (
	"slices"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// TestUnsupportedCause 经营指标不能替代没有采集的人群或行为指标。明确的数据缺口与假设应该保留。
func TestUnsupportedCause(t *testing.T) {
	in := claimData().job.inputs[2]
	r := items("说明差距不在客流而在成交金额。", "规模落后并非客流不足所致。", "差异归因于转化率。", "差异可能来自商品结构。", "不能排除客流差异。", "建议核实访客和转化率。")
	if issues := interpretationIssues(r, []conclusionDatasetInput{in}); len(issues) != 3 {
		t.Fatalf("未观测因素的推断没有被识别 %+v", issues)
	}
	in.Columns = append(in.Columns, engine.Column{Field: "客流量", Type: "integer"})
	for i := range in.Rows {
		in.Rows[i]["客流量"] = 50 + i
	}
	if issues := interpretationIssues(r, []conclusionDatasetInput{in}); len(issues) != 1 {
		t.Fatalf("实际已提供的指标被误判为缺失 %+v", issues)
	}
}

// TestUnsupportedCauseFootfall 以同一份结论测试同义表述。转化率、空值、部分结果与中间表均不能证明客流。
func TestUnsupportedCauseFootfall(t *testing.T) {
	in := claimData().job.inputs[2]
	r := items("差距来自单笔金额，而非来客或成交笔数。", "差异源于门店进店人数。", "并非到店人数不足。",
		"无法排除来客差异。", "建议补充进店人数。")
	in.Columns = append(in.Columns, engine.Column{Field: "flow", Label: "来客转化率", Type: "decimal"})
	for i := range in.Rows {
		in.Rows[i]["flow"] = 0.2
	}
	// 同一组句子切换证据来源，核对表头变化、数值可读性与数据范围。
	check := func(want int) {
		t.Helper()
		if got := interpretationIssues(r, []conclusionDatasetInput{in}); len(got) != want {
			t.Fatalf("进店因素核验应有 %d 处问题，得到 %+v", want, got)
		}
	}
	check(3)
	in.Columns[len(in.Columns)-1].Label = "入店人数合计（人）"
	for i := range in.Rows {
		in.Rows[i]["flow"] = i
	}
	check(0)
	if unsupportedCause("并非到店人次不足。", []conclusionDatasetInput{in}) == "" {
		t.Error("人数不能证明人次")
	}
	in.Partial = true
	check(3)
	in.Partial = false
	in.intermediate = true
	check(3)
	in.intermediate = false
	for i := range in.Rows {
		in.Rows[i]["flow"] = nil
	}
	check(3)
}

// TestRelativeBase 验证低于和高于不能交换分母。反向百分数本身也能溯源，但用在此处方向相反。
func TestRelativeBase(t *testing.T) {
	in := conclusionDatasetInput{
		Columns: []engine.Column{{Field: "渠道", Type: "string"}, {Field: "均价", Type: "decimal"}},
		Rows:    []body{{"渠道": "甲店", "均价": "4973.41"}, {"渠道": "乙店", "均价": "6418.08"}},
	}
	report := items("均价仅 4,973.41 元，比乙店低 1,444.67 元（低 29.05%）。",
		"乙店均价较甲店高22.51%。", "甲店均价比乙店低 1,444.67 元（低 22.51%）。",
		"乙店均价较甲店高 29.05%。", "甲店均价比乙店低约 23%。", "甲店低近三成。")
	if issues := interpretationIssues(report, []conclusionDatasetInput{in}); len(issues) != 3 ||
		!strings.Contains(issues[0].Problems[0], "乙店") || !strings.Contains(issues[1].Problems[0], "甲店") ||
		issues[2].Path != "/sections/0/items/5" {
		t.Fatalf("反向百分比或无依据的成数未识别 %+v", issues)
	}
	for _, value := range []string{"0", "-100"} {
		in.Rows[1]["均价"] = value
		if issues := interpretationIssues(items("甲店均价比乙店高 10%。"), []conclusionDatasetInput{in}); len(issues) != 1 {
			t.Fatalf("非正基数不得直接换算升降幅：%s", value)
		}
	}
	in.Partial = true
	if issues := interpretationIssues(items("甲店均价比乙店高 10%。"), []conclusionDatasetInput{in}); len(issues) != 0 {
		t.Fatal("不应使用部分结果判错")
	}
}

// TestRelativeBaseWithValue 同一结论中简写与写出参照值的比较各自都要复核。
// 即使百分比来源真实，在反向比较时也不能直接复用；含数字的对象名保持精确匹配。
func TestRelativeBaseWithValue(t *testing.T) {
	in := conclusionDatasetInput{Columns: []engine.Column{{Field: "班组", Type: "string"}, {Field: "成本", Type: "decimal"}},
		Rows: []body{{"班组": "A2", "成本": "1000"}, {"班组": "B1", "成本": "1250"}}}
	r := items("A2成本比B1低 20%。", "其成本 1,000.00 元，比B1的 1,250.00 元低 250.00 元，低 25%。",
		"A2成本比B1的1,250元低250元（低20%）。", "B1成本较A2的 1,000.00 元高 20%。",
		"B1成本较A2的 1,000.00 元高 25%。", "A2成本比B1的1,400元低20%。")
	got := interpretationIssues(r, []conclusionDatasetInput{in})
	if len(got) != 3 || got[0].Path != "/sections/0/items/1" || got[1].Path != "/sections/0/items/3" || got[2].Path != "/sections/0/items/5" {
		t.Fatalf("内嵌基数与反向百分比没有逐项校验 %+v", got)
	}
}

// TestRelativeBaseSwitch 相同数量后的另一项百分比可能换了分母，必须在转折后明示比较对象。
// 等值描述本身、列出两方数值和另写明确基准的比较都不需要补写。
func TestRelativeBaseSwitch(t *testing.T) {
	r := items("到店数与乙店相同但转化率低 16.05%。", "人次和去年持平，然而金额高出12%。",
		"产量与乙厂相同，但损耗率比上月低 3%。", "销量持平但售价低 12 元。",
		"数量与乙厂相同，销售额占比 20%。", "采购价仅为乙厂的约七成。", "采购量超过七成。")
	got := interpretationIssues(r, nil)
	if len(got) != 3 || got[0].Path != "/sections/0/items/0" || got[1].Path != "/sections/0/items/1" || got[2].Path != "/sections/0/items/5" {
		t.Fatalf("没有正确区分缺少参照的转折、单独占比及明确比较 %+v", got)
	}
}

// TestCollectiveEquality 只要求将不具名的绝对比较写明确，保留近似、否定和明确的逐对比较。
func TestCollectiveEquality(t *testing.T) {
	report := items("订单量与其他区域持平。", "与另两家门店相同。", "销量和其余渠道基本持平。", "与其他客户并不相等。", "与西区持平。", "是否与其他商家持平尚待核实。")
	if issues := interpretationIssues(report, nil); len(issues) != 2 ||
		issues[0].Path != "/sections/0/items/0" || issues[1].Path != "/sections/0/items/1" {
		t.Fatalf("集合相等与近似、否定、逐对比较没有区分 %+v", issues)
	}
}

// TestTopicUsesOnlyFinalRows 确认中间汇总仍可查看，但不进入下一位智能体的交付、查询或数字台账。
func TestTopicUsesOnlyFinalRows(t *testing.T) {
	material := &unitAnalysisJob{inputs: []conclusionDatasetInput{{ID: "p1", Name: "截取前", intermediate: true}, {ID: "p2", Name: "截取后"}}}
	h, owners := newTopicMaterials("样例", "", []topicUnitConclusion{{Unit: "分析", material: material}})
	if len(h.job.inputs) != 1 || !strings.Contains(h.job.inputs[0].Name, "截取后") || len(owners) != 1 || len(material.inputs) != 2 {
		t.Error("中间数据被综合智能体重新当成正式输出")
	}
}

// TestLimitedResultsStayLimited 按规则只展示前一名时，正文或表格中也不能重新列出另一对象。
func TestLimitedResultsStayLimited(t *testing.T) {
	h := chainHandler(t, `{"op":"aggregate","ruleRef":"L1","groupBy":["区域"],"metrics":[{"op":"sum","field":"收入","alias":"金额"}]},{"op":"sort","ruleRef":"L2","orderBy":[{"field":"金额","direction":"desc"}]},{"op":"limit","ruleRef":"L2","count":1}`)
	if issue := h.limitedOutputProblem(items("华东在前")); issue != "" {
		t.Error(issue)
	}
	if issue := h.limitedOutputProblem(items("华南也在名单中")); !strings.Contains(issue, "华南") {
		t.Error("截取之外的对象被写回结论")
	}
	h.processed[0].Steps[2].RuleRef = ""
	if issue := h.limitedOutputProblem(items("华南也在名单中")); issue != "" {
		t.Error("内部辅助查询不能改变交付范围")
	}
}

// TestInterpretationEvidence 用两列有逆序的真实样例验证排名、并列与无依据的绝对预测。
func TestInterpretationEvidence(t *testing.T) {
	in := claimData().job.inputs[2]
	if issues := interpretationIssues(items("销售排名与销售件数排名基本一致。", "两个排名不一致。"), []conclusionDatasetInput{in}); len(issues) != 1 {
		t.Fatalf("排名缩写不能证实一致，也不能推翻明确的否定 %+v", issues)
	}
	report := items("销售额排序与销售件数排名基本一致。", "订单已没有进一步增长空间。", "尚无足够数据判断增长空间。")
	if issues := interpretationIssues(report, []conclusionDatasetInput{in}); len(issues) != 2 {
		t.Fatalf("缺少依据的问题没有被识别 %+v", issues)
	}
	in.Rows[0]["销售件数"] = "48"
	if issues := interpretationIssues(report, []conclusionDatasetInput{in}); len(issues) != 1 {
		t.Fatalf("相同排名误报 %+v", issues)
	}
	in.Columns = append(in.Columns, engine.Column{Field: "市场容量", Type: "decimal"})
	if issues := interpretationIssues(items("尚无证据断言增长空间已经耗尽。"), []conclusionDatasetInput{in}); len(issues) != 0 {
		t.Fatal("风险提示被误报")
	}
}

// TestSinglePeriod 不得把同期横向差异解释成跨期变化。允许假设、数据缺口说明与有期间证据的陈述。
func TestSinglePeriod(t *testing.T) {
	in := conclusionDatasetInput{Columns: []engine.Column{{Field: "月份"}, {Field: "订单量"}}, Rows: []body{{"月份": "本期", "订单量": 18}, {"月份": "本期", "订单量": 20}}}
	r := items("尚无区域出现订单量骤降，建议按月跟踪。", "订单量已大幅增长。", "不能判断是否发生骤降。", "订单量可能出现骤降。")
	r.Sections[0].Items = append(r.Sections[0].Items, "规模格局稳定：前三名贡献过半。", "订单量保持平稳。",
		"补充更多期间后判断格局是否稳定。", "建议保持格局稳定。", "订单量稳定性尚待验证。", "若订单量稳定，可安排补货。")
	if issues := interpretationIssues(r, []conclusionDatasetInput{in}); len(issues) != 4 {
		t.Fatalf("单期结果跨期判断 %+v", issues)
	}
	in.Rows[1]["月份"] = "前期"
	if issues := interpretationIssues(r, []conclusionDatasetInput{in}); len(issues) != 0 {
		t.Fatalf("多期间不应拦截 %+v", issues)
	}
}

// TestOverallRatio 验证整体单价只能按可验证的同表分子分母重算，不能把各组等权均价当成整体单价。
// 对不同粒度、字段歧义、分母无效及未完整覆盖的输入保留审慎判断。
func TestOverallRatio(t *testing.T) {
	in := conclusionDatasetInput{Columns: []engine.Column{{Field: "渠道"}, {Field: "收入", Label: "销售额合计（元）"}, {Field: "笔数", Label: "订单笔数合计"}, {Field: "客单价"}},
		Rows: []body{{"渠道": "线上", "收入": "2300", "笔数": 2, "客单价": "1150.00"}, {"渠道": "门店", "收入": "4500", "笔数": 3, "客单价": "1500.00"}}}
	r := items("合计五笔，整体客单价均值 1,325.00 元。", "整体客单价为1,360.00元。", "两渠道客单价算术平均为1,325元。", "整体客单价约 1,360 元。", "整体客单价低于 1,400 元。")
	r.Sections = append(r.Sections, topicConclusionBlock{Heading: "合计核对", Layout: "table", Columns: []string{"渠道", "客单价（元）"}, Rows: [][]string{{"门店", "1500"}, {"合计", "1,325.00"}}})
	if list := interpretationIssues(r, []conclusionDatasetInput{in}); len(list) != 2 || list[0].Path != "/sections/0/items/0" || list[1].Path != "/sections/1/rows/1/1" {
		t.Fatalf("整体均价错用等权值 %+v", list)
	}
	for _, inputs := range [][]conclusionDatasetInput{{in, in}, {{Columns: in.Columns, Rows: in.Rows, total: 8}}, {{Columns: in.Columns, Rows: in.Rows, Partial: true}}} {
		if issues := interpretationIssues(r, inputs); len(issues) != 0 {
			t.Fatalf("歧义输入不能推断 %+v", issues)
		}
	}
	for _, bad := range []int{0, 4} {
		in.Rows[0]["笔数"] = bad
		if issues := interpretationIssues(r, []conclusionDatasetInput{in}); len(issues) > 0 {
			t.Fatalf("行级关系不符时不得强设分母 %+v", issues)
		}
	}
	// 非订单场景复用同一检查，允许展示精度和源数据金额精度不同。
	in = conclusionDatasetInput{Columns: []engine.Column{{Field: "销售金额"}, {Field: "销售件数"}, {Field: "件均销售额"}}, Rows: []body{{"销售金额": "10", "销售件数": 3, "件均销售额": "3.33"}, {"销售金额": "18", "销售件数": 2, "件均销售额": "9.00"}}}
	if issues := interpretationIssues(items("整体件均销售额 6.17 元。", "总体件均销售额 5.60 元。"), []conclusionDatasetInput{in}); len(issues) != 1 {
		t.Fatalf("件均金额核验失败 %+v", issues)
	}
}

// TestReversedRankingAndCauses 「顺序完全相反」逐对核对；把差异直接说成原因时要求改写，假设、预警与构成描述不受影响。
func TestReversedRankingAndCauses(t *testing.T) {
	column := func(name, kind string) engine.Column { return engine.Column{Field: name, Label: name, Type: kind} }
	in := conclusionDatasetInput{ID: "d1", Columns: []engine.Column{column("产品线", "string"), column("收入", "decimal"), column("毛利率", "decimal")},
		Rows: []body{{"产品线": "空调", "收入": "158", "毛利率": "26"}, {"产品线": "冰箱", "收入": "150", "毛利率": "30"}, {"产品线": "洗衣机", "收入": "95", "毛利率": "28"}, {"产品线": "厨电", "收入": "54", "毛利率": "38"}}}
	issues := func(text string, inputs ...conclusionDatasetInput) int {
		return len(interpretationIssues(&topicConclusionReport{Title: "核对", Sections: []topicConclusionBlock{{Heading: "说明", Layout: "bullets", Items: []string{text}}}}, inputs))
	}
	const claim = "按收入与毛利率排列，两者顺序完全相反"
	if issues(claim, in) != 1 {
		t.Fatal("冰箱与洗衣机并未反序，却没有发现")
	}
	if issues("毛利率由高到低为厨电、冰箱、洗衣机、空调，而收入恰好相反", in) != 1 {
		t.Fatal("没有写「顺序」的反序说法未被核对")
	}
	fixed := in
	fixed.Rows = slices.Clone(in.Rows)
	fixed.Rows[1], fixed.Rows[2] = body{"产品线": "冰箱", "收入": "150", "毛利率": "28"}, body{"产品线": "洗衣机", "收入": "95", "毛利率": "30"}
	if issues(claim, fixed) != 0 {
		t.Fatal("确实反序的说法被误报")
	}
	for text, want := range map[string]int{
		"费用投放与毛利不匹配，这是费用侵蚀毛利的主要来源":       1,
		"空调占比提升导致整体毛利率下降":                1,
		"一旦空调降价，将导致整体毛利率承压":              0,
		"建议核查西南偏低的主要原因":                  0,
		"空调是收入的主要来源":                     0,
		"说明收入增长更多由低毛利产品拉动":               1,
		"说明收入增长更多由低毛利产品线贡献，费用产出需结合产品结构看": 1,
		"建议扩大厨电销量以改善收入结构":                0,
		"缺少跨期数据，无法判断收入增长由哪些产品拉动":         0,
		"原材料波动可能导致成本上升":                  0,
	} {
		if got := issues(text, in); got != want {
			t.Errorf("%s：%d 个问题，应为 %d", text, got, want)
		}
	}
}

// TestRelationClaims 两个指标同向或反向的说法逐对核对；指标写成简称时按词干对应，否定与多数成立的笼统说法不误报。
func TestRelationClaims(t *testing.T) {
	column := func(name, kind string) engine.Column { return engine.Column{Field: name, Label: name, Type: kind} }
	in := conclusionDatasetInput{Columns: []engine.Column{column("渠道", "string"), column("订单数", "integer"), column("营业收入", "decimal"), column("单均收入", "decimal")},
		Rows: []body{{"渠道": "门店", "订单数": "358", "营业收入": "1894100", "单均收入": "5290.78"}, {"渠道": "电商", "订单数": "253", "营业收入": "1265052", "单均收入": "5000.21"}, {"渠道": "工程", "订单数": "104", "营业收入": "489016", "单均收入": "4702.08"}}}
	for line, want := range map[string]bool{
		"单均收入随渠道订单规模扩大而递减": true,
		"单均收入与订单规模反向":      true,
		"单均收入随订单规模扩大而递增":   false,
		"单均收入与订单数并非反向":     false,
		"门店单均收入最高":         false,
	} {
		if got := relationMismatch([]conclusionDatasetInput{in}, line) != ""; got != want {
			t.Errorf("%s：%v，应为 %v", line, got, want)
		}
	}
}

// TestPartialShareBase 占比的基数只是入选对象时，不能写成全部范围；说明了入选或基数为完整结果时通过。
func TestPartialShareBase(t *testing.T) {
	h := chainHandler(t)
	h.job.inputs[0].Rows = []body{{"区域": "华南", "收入": "80", "预算": "1"}, {"区域": "华东", "收入": "120", "预算": "1"}, {"区域": "华北", "收入": "41", "预算": "1"}}
	h.process(t, `{"op":"aggregate","ruleRef":"L1","groupBy":["区域"],"metrics":[{"op":"sum","field":"收入","alias":"收入"}]},{"op":"filter","ruleRef":"L1","conditions":[{"field":"收入","op":"gt","value":50}]}`, "")
	in := []conclusionDatasetInput{h.processed[0].asInput()}
	if in[0].selection == "" {
		t.Fatal("没有说明结果只含入选对象")
	}
	for line, want := range map[string]bool{
		"华东 120 元（占三月收入 60%）":     true,
		"华东贡献 60% 的全国收入":          true,
		"华东 120 元，占两个入选区域合计的 60%": false,
		"华东 120 元，占合计 60%":        false,
	} {
		if got := partialShareProblem(in, line) != ""; got != want {
			t.Errorf("%s：%v，应为 %v", line, got, want)
		}
	}
}

// TestScopeTravelsWithData 取数范围与入选条件随结果传给下游，汇总并去掉字段之后仍能说明期间与排除条件。
func TestScopeTravelsWithData(t *testing.T) {
	h := scopedRulesHandler(t)
	h.process(t, scopeFilter+scopeSum+`,{"op":"filter","conditions":[{"field":"收入合计","op":"gt","value":15}]}`, "")
	if r := h.processDataset([]byte(`{"dataset":"p1","steps":[{"op":"select","fields":["月份","收入合计"]}]}`)); r.IsError {
		t.Fatal(r.Content)
	}
	in := h.processed[1].asInput()
	if in.scope != "报表 等于 2026-03" || !strings.Contains(in.selection, "收入合计 大于 15") || !strings.Contains(in.selection, "从 3 个对象中保留 2 个") {
		t.Fatalf("scope=%q selection=%q", in.scope, in.selection)
	}
}

// TestDropDisputed 多次修订仍不成立时只删去所在句子，其余内容保留；整段只有这一句或位于标题时不删，交回处理。
func TestDropDisputed(t *testing.T) {
	report := &topicConclusionReport{Title: "华东最低", Sections: []topicConclusionBlock{{Heading: "发现", Layout: "bullets", Items: []string{"华东收入 120 元。西南增量贡献有限。", "华南增速最低", "空调占比过高导致毛利率偏低。厨电毛利率最高。"}}}}
	pending, wrong := report.dropDisputed([]conclusionIssue{{Path: "/sections/0/items/2", Problems: []string{"原因"}}},
		[]falseClaim{{path: "/sections/0/items/0", quote: "增量贡献有限"}, {path: "/sections/0/items/1", quote: "增速最低"}, {path: "/title", quote: "最低"}}, nil)
	items := report.Sections[0].Items
	if items[0] != "华东收入 120 元。" || items[1] != "华南增速最低" || items[2] != "厨电毛利率最高。" || len(pending) != 0 || len(wrong) != 2 {
		t.Fatalf("%q pending=%v wrong=%v", items, pending, wrong)
	}
}

// TestScaleRelation 「体量」可能指收入或销量：逐个核对，全部不成立才判错；任一指标成立时不误报。
func TestScaleRelation(t *testing.T) {
	column := func(name, kind string) engine.Column { return engine.Column{Field: name, Label: name, Type: kind} }
	in := conclusionDatasetInput{Columns: []engine.Column{column("产品线", "string"), column("销量", "integer"), column("营业收入", "decimal"), column("毛利率", "decimal")},
		Rows: []body{{"产品线": "空调", "销量": "5899", "营业收入": "158", "毛利率": "26"}, {"产品线": "冰箱", "销量": "4882", "营业收入": "150", "毛利率": "30"}, {"产品线": "洗衣机", "销量": "4320", "营业收入": "95", "毛利率": "28"}, {"产品线": "厨电", "销量": "2959", "营业收入": "54", "毛利率": "38"}}}
	const claim = "毛利率呈「体量越大、毛利率越低」的阶梯分布"
	if relationMismatch([]conclusionDatasetInput{in}, claim) == "" {
		t.Fatal("冰箱与洗衣机不符合，却没有发现")
	}
	if relationMismatch([]conclusionDatasetInput{in}, "毛利率与体量大致反向") != "" {
		t.Fatal("多数成立的笼统说法被误报")
	}
	in.Rows[1]["销量"], in.Rows[2]["销量"] = "4320", "4882"
	if relationMismatch([]conclusionDatasetInput{in}, claim) != "" {
		t.Fatal("按销量成立的说法被误报")
	}
}
