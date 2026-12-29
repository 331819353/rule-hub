package platform

import (
	"slices"
	"strings"
	"testing"
)

const (
	// scopedRule 与 scopedCard 是同一条规则的原文写法与润色后的写法。
	scopedRule = "1、并购区增量为正时追加\"，主要由{区域}贡献\"——{区域}从并购区五区域（甲城/乙城/丙城/丁城/戊城）中按利润增量绝对值取最大1~2个；禁止引用五区域之外的区域名（北区、南区等不属于并购区）。\n2、并购区=甲城＋乙城＋丙城＋丁城＋戊城五个区域加总。"
	scopedCard = "并购区为甲城、乙城、丙城、丁城、戊城 五个区域利润增量相加；可追加「，主要由{区域}贡献」，区域从并购区五区域中取最大1至2个，不得引用五区域之外的区域名。"
)

// TestNameScopeProblem 点名规则限定范围之外的对象须退回；名单内的名称、规则没有写全限定或无法分辨时不受影响。
func TestNameScopeProblem(t *testing.T) {
	const wrong = "利润增量2亿，其中并购区5,800万，主要由海外总部、平台统筹贡献"
	for name, tc := range map[string]struct {
		rules []string
		text  string
		want  string
	}{
		"原文写法":       {[]string{scopedRule}, wrong, "「海外总部、平台统筹」"},
		"润色后写法":      {[]string{scopedCard}, wrong, "「海外总部、平台统筹」"},
		"一个在内一个在外":   {[]string{scopedRule}, "主要由甲城、平台统筹贡献", "「平台统筹」"},
		"以和连接":       {[]string{scopedRule}, "主要由甲城和北区贡献", "「北区」"},
		"都在名单内":      {[]string{scopedRule}, "主要由甲城、乙城贡献", ""},
		"附带数值与个数":    {[]string{scopedRule}, "主要由甲城（2,500万）和乙城两个区域贡献", ""},
		"带归属说明":      {[]string{scopedRule}, "主要由并购区的甲城贡献", ""},
		"没有点名":       {[]string{scopedRule}, "平台统筹贡献3,100万", ""},
		"规则没有禁止":     {[]string{"追加「主要由{区域}贡献」，区域取自甲城、乙城、丙城、丁城、戊城。"}, wrong, ""},
		"名单个数对不上":    {[]string{"追加「主要由{区域}贡献」，区域取自甲城、乙城，不得引用五区域之外的区域。"}, wrong, ""},
		"占位不是对象":     {[]string{"并购区为甲城、乙城、丙城三个区域；写「平台统筹{金额}」，不得引用三区域之外的区域。"}, "平台统筹3,100万", ""},
		"另一规则用同样的文案": {[]string{scopedRule, "收入增长时写「主要由{大区}贡献」。"}, wrong, ""},
		"另一处重复同一规则":  {[]string{scopedRule, scopedCard}, wrong, "「海外总部、平台统筹」"},
	} {
		got := nameScopeProblem(tc.text, nameScopes(tc.rules))
		if tc.want == "" && got != "" || !strings.Contains(got, tc.want) {
			t.Errorf("%s：%q", name, got)
		}
	}
}

// TestNameScopeInReview 名单之外的点名会进入复核；改不好时只删去所在的句子，不影响其他句子。
func TestNameScopeInReview(t *testing.T) {
	report := &topicConclusionReport{Title: "利润", Sections: []topicConclusionBlock{{Layout: "bullets", Items: []string{"并购区增量5,800万。主要由平台统筹贡献。"}}}}
	issues := interpretationIssues(report, nil, scopedRule)
	if len(issues) != 1 || !strings.Contains(issues[0].Problems[0], "平台统筹") || issues[0].Claims {
		t.Fatalf("%+v", issues)
	}
	if rest, _ := report.dropDisputed(issues, nil, nil, scopedRule); len(rest) != 0 || report.Sections[0].Items[0] != "并购区增量5,800万。" {
		t.Fatalf("%+v %q", rest, report.Sections[0].Items)
	}
}

// TestComputedWording 规则算出的文案原样写入结论时不再另选范围重排；改了对象、指标或没有规则依据时照常核对。
func TestComputedWording(t *testing.T) {
	summary := func(ref string) []processedDatasetSummary {
		return []processedDatasetSummary{{ID: "p1", Steps: []processedStepLog{{Op: "derive", RuleRef: ref, Detail: body{"field": "句子", "cases": []body{{"value": "…"}}}}},
			Rows: []body{{"句子": "利润增量2亿，其中并购区增量5800万，主要由甲城、乙城贡献"}}}}
	}
	inputs := []conclusionDatasetInput{{ID: "d1", Rows: []body{{"区域": "甲城"}, {"区域": "乙城"}, {"区域": "海外总部"}}}}
	for name, tc := range map[string]struct {
		ref, text string
		settled   bool
	}{
		"原样写入":    {"L1", "智家利润增量2亿，其中并购区增量5,800万，主要由甲城、乙城贡献", true},
		"改了对象":    {"L1", "利润增量2亿，其中并购区增量5,800万，主要由海外总部、乙城贡献", false},
		"换了指标":    {"L1", "收入增量3亿，主要由甲城、乙城贡献", false},
		"步骤没有规则":  {"", "利润增量2亿，其中并购区增量5,800万，主要由甲城、乙城贡献", false},
		"另一处也用同词": {"L1", "利润增量2亿，其中并购区增量5800万，主要由甲城、乙城贡献。费用主要由海外总部贡献", false},
	} {
		w := newComputedWording(summary(tc.ref), inputs)
		texts := findClaimTexts(&topicConclusionReport{Sections: []topicConclusionBlock{{Layout: "bullets", Items: []string{tc.text}}}}, nil)
		if len(texts) != 1 || !slices.Contains(texts[0].Phrases, "主要由") {
			t.Fatalf("%s：%+v", name, texts)
		}
		if got := len(w.unsettled(texts)) == 0; got != tc.settled {
			t.Errorf("%s：视为已算出 %v，应为 %v", name, got, tc.settled)
		}
	}
	if got := (*computedWording)(nil).unsettled([]claimText{{Text: "甲城最高", Phrases: []string{"最高"}}}); len(got) != 1 {
		t.Errorf("没有加工结果时应照常核对：%+v", got)
	}
	if note := claimScopeNote("其中主要由甲城与丁城贡献", nameScopes([]string{scopedRule})); !strings.Contains(note, "甲城") || !strings.Contains(note, "上级汇总行") {
		t.Errorf("没有说明比较范围：%q", note)
	}
}
