package platform

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// claimData 是线上出错结论所用的数据：2026 年 1—8 月走势、10 月区域达成与区域件单价。
func claimData() *ruleConfigMCPHandler {
	column := func(name, kind string) engine.Column { return engine.Column{Field: name, Label: name, Type: kind} }
	table := func(id, label string, measures []string, rows ...[]string) conclusionDatasetInput {
		in := conclusionDatasetInput{ID: id, Name: id, Columns: []engine.Column{column(label, "string")}}
		for _, m := range measures {
			in.Columns = append(in.Columns, column(m, "decimal"))
		}
		for _, r := range rows {
			row := body{label: r[0]}
			for i, m := range measures {
				row[m] = r[i+1]
			}
			in.Rows = append(in.Rows, row)
		}
		return in
	}
	return &ruleConfigMCPHandler{ruleConfigShared: &ruleConfigShared{}, job: &unitAnalysisJob{inputs: []conclusionDatasetInput{
		table("d1", "统计月份", []string{"营业收入"}, []string{"2026-01", "15818730"}, []string{"2026-02", "13482500"}, []string{"2026-03", "16513472"}, []string{"2026-04", "17241452"},
			[]string{"2026-05", "21135492"}, []string{"2026-06", "23217040"}, []string{"2026-07", "22037902"}, []string{"2026-08", "19649116"}),
		table("d2", "区域", []string{"达成率"}, []string{"华东", "103.41"}, []string{"华北", "103.42"}, []string{"西南", "99.22"}, []string{"华南", "87.58"}),
		table("d3", "区域", []string{"销售额", "销售件数"}, []string{"华东", "133569.20", "42"}, []string{"华南", "128361.60", "44"}, []string{"华北", "99468.20", "36"}),
	}}}
}

// TestEvaluateClaims 用线上真实错句核对：原文判断错误的算得不成立，正确的算得成立。
func TestEvaluateClaims(t *testing.T) {
	h := claimData()
	const unitPrice = `"dataset":"d3","steps":[{"op":"derive","field":"件单价","expr":"{销售额} / {销售件数}"}],"measure":"件单价"`
	for name, c := range map[string]struct {
		claim, fact string
		ok          bool
	}{
		"8 月年内次低（错）":    {`{"kind":"rank","dataset":"d1","measure":"营业收入","subject":{"统计月份":"2026-08"},"order":"asc","position":2}`, "排第 5", false},
		"2 月年内最低":       {`{"kind":"rank","dataset":"d1","measure":"营业收入","subject":{"统计月份":"2026-02"},"order":"asc","position":1}`, "排第 1", true},
		"三个区域超预算（错）":    {`{"kind":"count","dataset":"d2","conditions":[{"field":"达成率","op":"gt","value":100}],"expected":3}`, "有 2 个：华东、华北", false},
		"华南唯一低于 90%":    {`{"kind":"count","dataset":"d2","conditions":[{"field":"达成率","op":"lt","value":90}],"expected":1,"subject":{"区域":"华南"}}`, "有 1 个", true},
		"西南唯一低于 90%（错）": {`{"kind":"count","dataset":"d2","conditions":[{"field":"达成率","op":"lt","value":90}],"expected":1,"subject":{"区域":"西南"}}`, "不包括", false},
		"区域均达标（错）":      {`{"kind":"count","dataset":"d2","conditions":[{"field":"达成率","op":"gte","value":100}],"all":true}`, "共 4 个对象", false},
		"华南件单价最低（错）":    {`{"kind":"rank",` + unitPrice + `,"subject":{"区域":"华南"},"order":"asc","position":1}`, "排第 2", false},
		"华南件单价高于华东（错）":  {`{"kind":"compare",` + unitPrice + `,"subject":{"区域":"华南"},"op":"gt","against":[{"区域":"华东"}]}`, "华东", false},
		"华南低于 90%":      {`{"kind":"compare","dataset":"d2","measure":"达成率","subject":{"区域":"华南"},"op":"lt","againstValue":"90%"}`, "原文写明的数字", true},
		"西南低于 90%（错）":   {`{"kind":"compare","dataset":"d2","measure":"达成率","subject":{"区域":"西南"},"op":"lt","againstValue":90}`, "99.22", false},
		"华东高于平均":        {`{"kind":"compare","dataset":"d2","measure":"达成率","subject":{"区域":"华东"},"op":"gt","againstAverage":true}`, "平均 98.41", true},
		"华东件单价高于其他":     {`{"kind":"compare",` + unitPrice + `,"subject":{"区域":"华东"},"op":"gt","against":[{"区域":"华南"},{"区域":"华北"}]}`, "华北", true},
	} {
		var claim conclusionClaim
		if err := json.Unmarshal([]byte(c.claim), &claim); err != nil {
			t.Fatal(name, err)
		}
		claim.Quote = cmp.Or(claim.Quote, name)
		got, err := h.evaluateClaim(claim)
		if err != nil || got.OK != c.ok || !strings.Contains(got.Fact, c.fact) {
			t.Errorf("%s: %+v %v", name, got, err)
		}
	}
	for name, raw := range map[string]string{
		"对象不存在":  `{"kind":"rank","dataset":"d2","measure":"达成率","subject":{"区域":"东北"},"order":"asc","position":1}`,
		"字段不存在":  `{"kind":"rank","dataset":"d2","measure":"毛利率","subject":{"区域":"华南"},"order":"asc","position":1}`,
		"没有条件":   `{"kind":"count","dataset":"d2","expected":1}`,
		"跳过无理由":  `{"kind":"skip"}`,
		"整体不是平均": `{"kind":"compare","quote":"亦高于整体","dataset":"d2","measure":"达成率","subject":{"区域":"华东"},"op":"gt","againstAverage":true}`,
		"对象不足":   `{"kind":"count","quote":"两个区域均超额","dataset":"d2","steps":[{"op":"filter","conditions":[{"field":"区域","op":"eq","value":"华东"}]}],"conditions":[{"field":"达成率","op":"gt","value":100}],"expected":2}`,
		"误用计数":   `{"kind":"count","quote":"毛利率 28.51% 仍低于全年 28.87%","dataset":"d2","conditions":[{"field":"达成率","op":"lt","value":90}],"expected":1}`,
	} {
		var claim conclusionClaim
		_ = json.Unmarshal([]byte(raw), &claim)
		if _, err := h.evaluateClaim(claim); err == nil {
			t.Errorf("%s: 应退回修改", name)
		}
	}
}

// TestClaimPhrases 只有比较用语触发核对，没有时不调用智能体。
func TestClaimPhrases(t *testing.T) {
	for text, want := range map[string][]string{
		"回落至仅高于2月的年内次低水平":    {"高于", "次低"},
		"四个区域中三个超预算":         {"三个超"},
		"三个区域达成率在99%以上":      {"三个区域达成率在99%以上"},
		"四个区域中仅华北超额完成":       {"仅华北超"},
		"其余三条产品线合计超预算":       {"三条产品线合计超"},
		"毛利率在四条产品线中居第二":      {"居第二"},
		"西南销售额占比第三":          {"占比第三"},
		"毛利率排第二低":            {"排第二低"},
		"第一，收入增长；第二，费用回落":    nil,
		"三条产品线分别介绍如下":        nil,
		"冰箱是唯一下滑的产品线":        {"唯一"},
		"客单价与件单价均高于华东":       {"均高于"},
		"平均每店销售 60,233.17 元": nil,
		"本期收入 100 元，同比增长 6%": nil,
		"近三个月持续回升":           nil,
	} {
		var got []string
		for _, c := range findClaimTexts(items(text), map[string]bool{"/sections/0/items/0": true}) {
			got = append(got, c.Phrases...)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: %v", text, got)
		}
	}
}

// TestClaimSubmission 遗漏用语时退回；不成立的声明先请智能体确认一次，确认后才计为错误。
func TestClaimSubmission(t *testing.T) {
	report := items("8月收入回落至年内次低水平。")
	h := &claimCheckHandler{data: claimData(), texts: findClaimTexts(report, nil), claims: map[string]conclusionClaim{}, doubted: map[string]bool{}}
	submit := func(claims string) mcpToolResult { return h.submit(json.RawMessage(`{"claims":[` + claims + `]}`)) }
	if r := submit(""); !r.IsError {
		t.Fatal("遗漏用语应退回")
	}
	const wrong = `{"text":"t1","quote":"年内次低","kind":"rank","dataset":"d1","measure":"营业收入","subject":{"统计月份":"2026-08"},"order":"asc","position":2}`
	if r := submit(wrong); !r.IsError || h.finished() {
		t.Fatal("首次不成立应请智能体确认")
	}
	if r := submit(wrong); r.IsError || !h.finished() {
		t.Fatalf("确认后应接受: %+v", r)
	}
	checked, _, bad := h.results()
	if checked != 1 || len(bad) != 1 || bad[0].path != "/sections/0/items/0" {
		t.Fatalf("%d %+v", checked, bad)
	}
}

// TestRevisionTouchesOnlyListedText 修正只改列出的文字，原稿与其他段落不变，样式随文字更新。
func TestRevisionTouchesOnlyListedText(t *testing.T) {
	report := items("8月收入为年内次低。", "华南达成率 87.58%。")
	report.setStyledText("/sections/0/items/0", []conclusionPart{{Text: report.Sections[0].Items[0], Tone: "warning"}})
	reject := true
	h := &conclusionRevisionHandler{data: claimData(), report: report, issues: []conclusionIssue{{Path: "/sections/0/items/0", Problems: []string{"x"}}},
		recheck: func(*topicConclusionReport) string {
			if reject {
				return "数字找不到出处"
			}
			return ""
		}}
	edit := json.RawMessage(`{"edits":[{"id":"e1","text":"8月收入从低到高排<strong>第五</strong>。"},{"id":"e9","text":"越权"}]}`)
	if r := h.submit(edit); !r.IsError || h.accepted() != nil {
		t.Fatal("重新核对未通过时应退回")
	}
	reject = false
	if r := h.submit(edit); r.IsError {
		t.Fatalf("%+v", r)
	}
	got := h.accepted()
	if !strings.Contains(got.Sections[0].Items[0], "第五") || got.Sections[0].Items[1] != report.Sections[0].Items[1] ||
		!strings.Contains(got.StyledText["/sections/0/items/0"][0].Text, "第五") {
		t.Fatalf("%+v", got)
	}
	if !strings.Contains(report.Sections[0].Items[0], "次低") || !strings.Contains(report.StyledText["/sections/0/items/0"][0].Text, "次低") {
		t.Fatal("原稿被改动")
	}
}

// TestDisputedClaimsNeedSecondReading 第二次核对也不成立才算错误；只把有疑点的用语交给第二次核对。
func TestDisputedClaimsNeedSecondReading(t *testing.T) {
	texts := []claimText{{ID: "t1", path: "/a", Phrases: []string{"唯一", "最高"}}, {ID: "t2", path: "/b", Phrases: []string{"次低"}}}
	wrong := []falseClaim{{path: "/a", quote: "冰箱是唯一下滑"}, {path: "/b", quote: "为年内次低水平"}}
	if got := disputedTexts(texts, wrong[:1]); len(got) != 1 || !slices.Equal(got[0].Phrases, []string{"唯一"}) || len(texts[0].Phrases) != 2 {
		t.Fatalf("%+v", got)
	}
	got := confirmedClaims(wrong, []falseClaim{{path: "/b", quote: "年内次低"}, {path: "/a", quote: "毛利率最高"}})
	if len(got) != 1 || got[0].path != "/b" {
		t.Fatalf("%+v", got)
	}
}

// TestRevisionMayKeepCorrectText 依据对应错了数据时可以说明理由保留原文；数字问题不能这样回避。
func TestRevisionMayKeepCorrectText(t *testing.T) {
	report := items("仅厨电超预算。", "收入 999 元。")
	h := &conclusionRevisionHandler{data: claimData(), report: report, recheck: func(*topicConclusionReport) string { return "" },
		issues: []conclusionIssue{{Path: "/sections/0/items/0", Problems: []string{"x"}, Claims: true}, {Path: "/sections/0/items/1", Problems: []string{"y"}}}}
	if r := h.submit(json.RawMessage(`{"edits":[{"id":"e1","keep":"依据统计的是营业收入"},{"id":"e2","keep":"不想改"}]}`)); !r.IsError {
		t.Fatal("数字问题不能保留原文")
	}
	if r := h.submit(json.RawMessage(`{"edits":[{"id":"e1","keep":"依据统计的是营业收入"},{"id":"e2","text":"收入 100 元。"}]}`)); r.IsError {
		t.Fatalf("%+v", r)
	}
	if got := h.accepted(); got.Sections[0].Items[0] != "仅厨电超预算。" || h.kept["/sections/0/items/0"] == "" || !strings.Contains(got.Sections[0].Items[1], "100") {
		t.Fatalf("%+v %v", got, h.kept)
	}
}

// TestFinalRevisionDropsFaultySentence 最后一次提交仍有数字对不上时只删去那一句，其余内容照常交付。
func TestFinalRevisionDropsFaultySentence(t *testing.T) {
	report := items("华东 100 元。<strong>华南 999 元，偏低。</strong>华北 80 元。", "只有一句 999 元")
	recheck := func(r *topicConclusionReport) string {
		r.NumberCheck = &numberCheckReport{}
		for _, pt := range conclusionTexts(r) {
			if strings.Contains(pt[1], "999") {
				r.NumberCheck.Unmatched = append(r.NumberCheck.Unmatched, numberFinding{Path: pt[0], Text: "999"})
			}
		}
		if len(r.NumberCheck.Unmatched) > 0 {
			return "找不到出处"
		}
		return ""
	}
	h := &conclusionRevisionHandler{data: claimData(), report: report, recheck: recheck, issues: []conclusionIssue{{Path: "/sections/0/items/0", Problems: []string{"x"}}}}
	raw, _ := json.Marshal(body{"edits": []body{{"id": "e1", "text": report.Sections[0].Items[0]}}, "platformFinalSubmission": true})
	if r := h.submit(raw); r.IsError {
		t.Fatalf("%+v", r)
	}
	got := h.accepted()
	text := got.Sections[0].Items[0]
	if strings.Contains(text, "999") || !strings.Contains(text, "华东 100 元。") || !strings.Contains(text, "华北 80 元。") || strings.Count(text, "<strong>") != strings.Count(text, "</strong>") {
		t.Fatal(text)
	}
	if got.Sections[0].Items[1] != "只有一句 999 元" || len(got.NumberCheck.Unmatched) != 1 {
		t.Fatalf("只有一句的段落应保留并如实标记: %+v", got.NumberCheck)
	}
}

// TestClaimReturn 退回只发布计数。重复问题须调整反馈，不能因为多次尝试就自动判为通过。
func TestClaimReturn(t *testing.T) {
	h := &claimCheckHandler{data: claimData(), texts: findClaimTexts(items("南区销售额最高。"), nil), claims: map[string]conclusionClaim{}, doubted: map[string]bool{}}
	calls := 0
	h.onReturn = func(attempt, count int) {
		calls++
		if attempt != calls || count != 1 {
			t.Errorf("进度和实际退回不一致 %d/%d", attempt, count)
		}
	}
	for i := 0; i < 2; i++ {
		reply := h.submit(json.RawMessage(`{"claims":[]}`))
		raw, _ := json.Marshal(reply)
		if !reply.IsError || h.finished() || strings.Contains(string(raw), "上次返回的问题没有改变") != (i == 1) {
			t.Fatalf("重复核对错误没有正确反馈 %s", raw)
		}
	}
	if calls != 2 {
		t.Error("漏报退回")
	}
}

// TestFinalClaimCoverage 最后一次交付允许保留已核对部分，但漏答的用语必须列为未核对。
func TestFinalClaimCoverage(t *testing.T) {
	report := items("华东销售额最高，华北最低。")
	h := &claimCheckHandler{data: claimData(), texts: findClaimTexts(report, nil), claims: map[string]conclusionClaim{}, doubted: map[string]bool{}}
	r := h.submit(json.RawMessage(`{"platformFinalSubmission":true,"claims":[{"text":"t1","quote":"最高","kind":"rank","dataset":"d3","measure":"销售额","subject":{"区域":"华东"},"order":"desc","position":1}]}`))
	checked, skipped, wrong := h.results()
	if r.IsError || checked != 1 || skipped != 1 || len(wrong) != 0 {
		t.Fatalf("应保留最高并标明最低漏核，checked=%d skipped=%d wrong=%v", checked, skipped, wrong)
	}
}

// TestEqualityClaims 逐一校验多个参照对象，不能因为其中两个持平，就断言所有对象都相同。
func TestEqualityClaims(t *testing.T) {
	data := claimData()
	const phrase = "华北销售件数与另两区持平"
	texts := findClaimTexts(items(phrase), nil)
	if len(texts) != 1 || !slices.Contains(texts[0].Phrases, "持平") {
		t.Fatal("漏掉持平声明")
	}
	c := conclusionClaim{Quote: phrase, Kind: claimCompare, Op: "eq", Dataset: "d3", Measure: "销售件数", Subject: body{"区域": "华北"}, Against: []map[string]any{{"区域": "华南"}, {"区域": "华东"}}}
	for i, other := range []string{"42", "36"} {
		data.job.inputs[2].Rows[0]["销售件数"] = other
		data.job.inputs[2].Rows[1]["销售件数"] = "36"
		if v, err := data.evaluateClaim(c); err != nil || v.OK != (i == 1) {
			t.Errorf("%+v %v", v, err)
		}
	}
	c.Op = "lt"
	if _, err := data.evaluateClaim(c); err == nil {
		t.Fatal("不能用小于证明持平")
	}
	c.Op = "eq"
	c.Against = []map[string]any{c.Subject}
	if _, err := data.evaluateClaim(c); err == nil {
		t.Fatal("自己与自己不能证明持平")
	}
	if got := findClaimTexts(items("两区订单量基本持平"), nil); len(got) > 0 {
		t.Fatal("没有约定阈值时不能把近似写法当作精确相等")
	}
}

// TestChangeWithoutBase 「各月环比均为正」不因首月没有上期而判错；其他位置的空值、真实的负值与非变化率字段仍不成立。
func TestChangeWithoutBase(t *testing.T) {
	evaluate := func(field string, values ...any) claimVerdict {
		in := conclusionDatasetInput{ID: "d1", Name: "收入", Columns: []engine.Column{{Field: "月份", Label: "月份"}, {Field: field, Label: field}}}
		for i, v := range values {
			in.Rows = append(in.Rows, body{"月份": []string{"2026-01", "2026-02", "2026-03"}[i], field: v})
		}
		h := &ruleConfigMCPHandler{ruleConfigShared: &ruleConfigShared{}, job: &unitAnalysisJob{inputs: []conclusionDatasetInput{in}}}
		v, err := h.evaluateClaim(conclusionClaim{Quote: "各月均为正", Kind: claimCount, Dataset: "d1", Conditions: []mcpDatasetFilter{{Field: field, Op: "gt", Value: 0}}, All: true})
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	if v := evaluate("环比", nil, "4.2", "8.1"); !v.OK || !strings.Contains(v.Fact, "2026-01 没有可比的基期") {
		t.Fatalf("首月没有上期不应判错: %+v", v)
	}
	for name, v := range map[string]claimVerdict{
		"中间月份缺数据": evaluate("环比", nil, nil, "8.1"),
		"确有下降":    evaluate("环比", nil, "-1", "8.1"),
		"首月缺金额":   evaluate("收入", nil, "4", "8"),
		"全部为空":    evaluate("环比", nil),
	} {
		if v.OK {
			t.Errorf("%s 仍应判为不成立: %+v", name, v)
		}
	}
}

// TestNamedSteps 以步骤名为键的写法可以还原；无法确定的写法不猜测，仍退回。
func TestNamedSteps(t *testing.T) {
	h := &claimCheckHandler{data: claimData(), texts: findClaimTexts(items("2月为最低。"), nil), claims: map[string]conclusionClaim{}, doubted: map[string]bool{}}
	const claim = `{"claims":[{"text":"t1","quote":"2月为最低","kind":"rank","dataset":"d1","measure":"营业收入","subject":{"统计月份":"2026-02"},"order":"asc","position":1,"steps":[%s]}]}`
	if r := h.submit(json.RawMessage(strings.Replace(claim, "%s", `{"conditions":[{"field":"统计月份","op":"lte","value":"2026-06"}]}`, 1))); !r.IsError {
		t.Fatal("缺少 op 应退回")
	}
	if r := h.submit(json.RawMessage(strings.Replace(claim, "%s", `{"filter":{"conditions":[{"field":"统计月份","op":"lte","value":"2026-06"}]}}`, 1))); r.IsError {
		t.Fatalf("应还原步骤名: %+v", r)
	}
}

// TestEarlyChecks 首次核对出现疑点就开始独立复查：只等待仍成立的疑点，已消除的不等待，未覆盖的另行复查。
func TestEarlyChecks(t *testing.T) {
	texts := []claimText{{ID: "t1", path: "/a", Phrases: []string{"最高"}}, {ID: "t2", path: "/b", Phrases: []string{"最低"}}}
	a, b := falseClaim{path: "/a", quote: "华东最高"}, falseClaim{path: "/b", quote: "华南最低"}
	e, stopped := &earlyChecks{}, make(chan struct{})
	e.start(t.Context(), disputedTexts(texts, []falseClaim{a}), func(context.Context, []claimText) ([]falseClaim, bool) { return []falseClaim{a}, true })
	e.start(t.Context(), disputedTexts(texts, []falseClaim{b}), func(ctx context.Context, _ []claimText) ([]falseClaim, bool) {
		<-ctx.Done()
		close(stopped)
		return nil, false
	})
	if second, finished := e.collect([]falseClaim{a}); !finished || len(confirmedClaims([]falseClaim{a}, second)) != 1 {
		t.Fatalf("%v %v", second, finished)
	}
	if rest := e.uncovered([]claimText{{path: "/a", Phrases: []string{"最高", "唯一"}}}); len(rest) != 1 || !slices.Equal(rest[0].Phrases, []string{"唯一"}) {
		t.Fatalf("未安排的用语须另行复查: %+v", rest)
	}
	e.cancel()
	<-stopped
}

// TestExcludedScope 「除…外均…」排除的对象不计入分母；原文没有排除说法，或其余对象确有不满足时仍不成立。
func TestExcludedScope(t *testing.T) {
	h := claimData()
	for quote, want := range map[string]bool{"除华南、西南外均超过 100%": true, "除华南外均超过 100%": false, "各区域均超过 100%": false} {
		excluded := []any{"华南", "西南"}
		if quote == "除华南外均超过 100%" {
			excluded = excluded[:1]
		}
		v, err := h.evaluateClaim(conclusionClaim{Quote: quote, Kind: claimCount, Dataset: "d2", All: true,
			Conditions: []mcpDatasetFilter{{Field: "区域", Op: "not_in", Value: excluded}, {Field: "达成率", Op: "gt", Value: 100}}})
		if err != nil || v.OK != want {
			t.Errorf("%s: %+v %v", quote, v, err)
		}
	}
}
