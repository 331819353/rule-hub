package platform

import (
	"fmt"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// jobsHandler 构造与线上问题相同形状的数据：15 个任务，按包与范围分布。
func jobsHandler(partial bool) *ruleConfigMCPHandler {
	pkg := map[string]int{"a21ef159e0c53628": 7, "df2d48a0c1b2d3e4": 2, "87d15ee2aa00bb11": 2, "675f4e6900112233": 1, "c3454e2f44556677": 1, "dfd4d2b788990011": 1, "8de0c65d22334455": 1}
	var rows []body
	for name, n := range pkg {
		for i := range n {
			rows = append(rows, body{"job": fmt.Sprintf("job-%d-%d", len(rows), i), "package": name, "generation": 2})
		}
	}
	return &ruleConfigMCPHandler{ruleConfigShared: &ruleConfigShared{}, job: &unitAnalysisJob{inputs: []conclusionDatasetInput{{ID: "d1", Name: "任务", Partial: partial, Rows: rows,
		Columns: []engine.Column{{Field: "job", Label: "任务", Type: "string"}, {Field: "package", Label: "包哈希", Type: "string"}, {Field: "generation", Label: "生成代次编号", Type: "integer"}}}}}}
}

// salesHandler 是三区销售额与件数的汇总结果。
func salesHandler() *ruleConfigMCPHandler {
	return &ruleConfigMCPHandler{ruleConfigShared: &ruleConfigShared{}, job: &unitAnalysisJob{inputs: []conclusionDatasetInput{{ID: "d1", Name: "销售",
		Columns: []engine.Column{{Field: "region", Label: "区域", Type: "string"}, {Field: "sales", Label: "销售额", Type: "decimal"}, {Field: "units", Label: "销售件数", Type: "integer"}},
		Rows:    []body{{"region": "华东", "sales": "133569.2", "units": "42"}, {"region": "华南", "sales": "128361.6", "units": "44"}, {"region": "华北", "sales": "99468.2", "units": "36"}}}}}}
}

func items(texts ...string) *topicConclusionReport {
	return &topicConclusionReport{Title: "核对", Sections: []topicConclusionBlock{{Heading: "发现", Items: texts}}}
}

// TestAttributionRejectsWrongShare 重现线上错误：数字都出现过，但占比属于别的指标。
func TestAttributionRejectsWrongShare(t *testing.T) {
	h := jobsHandler(false)
	// 40.00% 是代次 5 及以上任务的占比（6/15），确实计算过，因此原来的溯源会放行。
	l := &numberLedger{}
	l.addValue("40", ledgerCompute, "计算 c1「代次 5 及以上占比」")
	l.addValue("20", ledgerCompute, "计算 c2「代次 3 占比」")
	l.addValue("60", ledgerCompute, "计算 c3「代次小于 5 占比」")
	h.recorded = l.entries
	report := items("包 a21ef159… 关联 7 个任务、占 40.00%，且代次跨度最大；包 df2d48a0… 关联 2 个（20.00%），两者合计 9 个、占 60.00%。")
	check := h.checkNumbersAndOwners(report, numberCheckEnforce)
	if check.Status != numberCheckUnmatched || len(check.Misattributed) != 2 {
		t.Fatalf("%+v", check)
	}
	feedback := check.gateFeedback()
	for _, want := range []string{"46.67%", "13.33%", "a21ef159e0c53628"} {
		if !strings.Contains(feedback, want) {
			t.Errorf("%q missing in %s", want, feedback)
		}
	}
	if strings.Contains(feedback, "找到出处") || strings.Contains(feedback, "60.00%：") {
		t.Error(feedback)
	}
	// 只读取了一部分数据时没有可靠的总数，不核对归属。
	if got := checkAttribution(report, &numberLedger{}, jobsHandler(true).attributionIndex()); len(got) != 0 {
		t.Errorf("partial: %+v", got)
	}
}

// TestAttributionAcceptsCorrectText 正确与有其他含义的写法不能误判为错误。
func TestAttributionAcceptsCorrectText(t *testing.T) {
	for _, tc := range []struct {
		h    *ruleConfigMCPHandler
		text string
	}{
		{jobsHandler(false), "包 a21ef159… 关联 7 个任务、占 46.67%；包 df2d48a0… 关联 2 个（13.33%），两者合计 9 个、占 60.00%。"},
		{jobsHandler(false), "a21ef159 与 df2d48a0 共 9 个任务（占 60%）。"},
		{salesHandler(), "华东销售额 133,569.20 元，占 36.96%；华南 128,361.60 元（占比 35.52%），件数 44 件、占 36.07%。"},
		{salesHandler(), "华东 42 件，占销售额的 36.96%。"},
		{salesHandler(), "华东销售 42 件、占 36.96%。"}, // 销售额占比：表述含混但确属华东
		{salesHandler(), "华北销售额 99,468.20 元，比华东的 133,569.20 元少 34,101.00 元。"},
		{salesHandler(), "华东 42 件（12.50%），较上期增长。"},
		{salesHandler(), "华北比华东少 34,101.00 元，占比 27.52%，为三区最低。"},
		{jobsHandler(false), "代次 2 至 4 占 60%，代次小于 5 的任务占 60%，代次 2 单档占 26.67%。"},
		{salesHandler(), "三个区域合计 361,399.00 元。"},
	} {
		if got := checkAttribution(items(tc.text), tc.h.numberLedger(), tc.h.attributionIndex()); len(got) != 0 {
			t.Errorf("%s: %+v", tc.text, got)
		}
	}
}

// TestAttributionSwappedValues 表格行或单一对象的句子用了其他对象的数字。
func TestAttributionSwappedValues(t *testing.T) {
	h := salesHandler()
	table := &topicConclusionReport{Title: "核对", Sections: []topicConclusionBlock{{Heading: "明细", Layout: "table", Columns: []string{"区域", "销售额（万元）", "占比", "与首位差额"},
		Rows: [][]string{{"华东", "12.84", "36.96%", "—"}, {"华南", "12.84", "35.52%", "13.36"}, {"华北", "9.95", "27.52%", "3.41"}}}}}
	got := checkAttribution(table, h.numberLedger(), h.attributionIndex())
	if len(got) != 1 || got[0].Path != "/sections/0/rows/0/1" || !got[0].hard || !strings.Contains(got[0].Source, "华南") {
		t.Fatalf("%+v", got)
	}
	got = checkAttribution(items("华北销售额 128,361.60 元。"), h.numberLedger(), h.attributionIndex())
	if len(got) != 1 || !got[0].hard || !strings.Contains(got[0].Source, "华南") {
		t.Fatalf("%+v", got)
	}
}

// TestAttributionUnclearBase 认不出对象又找不到总数时，只要求写清楚，不判为错误。
func TestAttributionUnclearBase(t *testing.T) {
	h := salesHandler()
	check := h.checkNumbersAndOwners(items("重点门店 11 家、占 57.66%。"), numberCheckEnforce)
	if len(check.Unclear) != 1 || len(check.Misattributed) != 0 {
		t.Fatalf("%+v", check)
	}
}

// TestAttributionMentions 名称取最长匹配，编号不匹配更长的编号，缩写须唯一。
func TestAttributionMentions(t *testing.T) {
	x := &attributionIndex{}
	x.add([]engine.Column{{Field: "s", Type: "string"}}, []body{{"s": "S1"}, {"s": "S10"}, {"s": "华东"}, {"s": "华东一区"}, {"s": "abcdef1111"}, {"s": "abcdef2222"}})
	var names []string
	for _, m := range x.mentions("S10 与华东一区，abcdef… 与 abcdef11…") {
		names = append(names, m.entity.name)
	}
	if strings.Join(names, "|") != "S10|华东一区|abcdef1111" {
		t.Fatal(names)
	}
}

// TestAttributionShareSums 重现线上漏网的合计错误，并确认正确写法与其他排名口径不受影响。
func TestAttributionShareSums(t *testing.T) {
	for _, tc := range []struct {
		h          *ruleConfigMCPHandler
		text       string
		hard, soft int
	}{
		{jobsHandler(false), "任务数最多的两个范围各承载 4 个任务、各占 26.67%，合计占 66.67%；", 1, 0},
		{jobsHandler(false), "任务数最多的两个范围各承载 4 个任务、各占 26.67%，合计占 53.33%；", 0, 0},
		{jobsHandler(false), "3 个档位各占 33.33%，合计占 100%。", 0, 0},
		{jobsHandler(false), "前两大包合计承载 66.67% 的任务。", 0, 1},
		{jobsHandler(false), "前两大包合计承载 60.00% 的任务。", 0, 0},
		{salesHandler(), "前两大区域合计贡献 72.48% 的销售额，前两大区域合计占 70.49%。", 0, 0}, // 按件数排名前两位也是华南、华东
	} {
		hard, soft := 0, 0
		found := checkAttribution(items(tc.text), tc.h.numberLedger(), tc.h.attributionIndex())
		for _, f := range found {
			if f.hard {
				hard++
			} else {
				soft++
			}
		}
		if hard != tc.hard || soft != tc.soft {
			t.Errorf("%s: %+v", tc.text, found)
		}
	}
}

// TestAttributionNamedBase 重现线上错误：写明占某区域的比例，实际却是占全国的比例。
func TestAttributionNamedBase(t *testing.T) {
	h := &ruleConfigMCPHandler{ruleConfigShared: &ruleConfigShared{}, job: &unitAnalysisJob{inputs: []conclusionDatasetInput{{ID: "d1", Name: "明细",
		Columns: []engine.Column{{Field: "region", Label: "区域", Type: "string"}, {Field: "line", Label: "产品线", Type: "string"}, {Field: "revenue", Label: "营业收入", Type: "decimal"}},
		Rows: []body{{"region": "华南", "line": "冰箱", "revenue": "1105728"}, {"region": "华南", "line": "空调", "revenue": "3835992"},
			{"region": "华东", "line": "冰箱", "revenue": "2000000"}, {"region": "华东", "line": "空调", "revenue": "5000000"}}}}}}
	for text, want := range map[string]int{
		"华南冰箱收入 1,105,728.00 元，占华南全部收入 9.26%。":     1,
		"华南冰箱收入 1,105,728.00 元，仅占华南当月收入的 22.38%。":  0,
		"华南冰箱收入 1,105,728.00 元，占全国收入的 9.26%。":      0,
		"华南冰箱收入 1,105,728.00 元，占华南线下渠道收入的 41.00%。": 0, // 另有口径，不作判断
	} {
		got := checkAttribution(items(text), h.numberLedger(), h.attributionIndex())
		if len(got) != want || want == 1 && (!got[0].hard || !strings.Contains(got[0].Source, "22.38%")) {
			t.Errorf("%s: %+v", text, got)
		}
	}
}

// TestShareInRegisteredUnit 数据以万元登记时，「1,523.69 万元、占 33.54%」按登记单位找到总数；占比写错仍会被发现。
func TestShareInRegisteredUnit(t *testing.T) {
	h := salesHandler()
	h.job.inputs[0].Columns[1] = engine.Column{Field: "sales", Label: "收入预算", Type: "decimal", Unit: "万元"}
	h.job.inputs[0].Rows = []body{{"region": "华东", "sales": "1523.69", "units": "1"}, {"region": "华南", "sales": "1213.62", "units": "1"}, {"region": "华北", "sales": "1044.41", "units": "1"}, {"region": "西南", "sales": "760.58", "units": "1"}}
	for text, want := range map[string]bool{"华东 1,523.69 万元居首、占 33.54%": true, "华东 1,523.69 万元居首、占 43.54%": false} {
		found := checkAttribution(items(text), h.numberLedger(), h.attributionIndex())
		if got := len(found) == 0; got != want {
			t.Errorf("%s：%+v", text, found)
		}
	}
}
