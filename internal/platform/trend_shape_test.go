package platform

import (
	"fmt"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// monthlyRevenue 返回 2026 年 1—11 月的收入走势：2 月回落，6 月最高，9 月再次见底后回升。
func monthlyRevenue() conclusionDatasetInput {
	in := conclusionDatasetInput{ID: "d1", Name: "走势", Columns: []engine.Column{
		{Field: "统计月份", Label: "统计月份", Type: "string"}, {Field: "营业收入", Label: "营业收入", Type: "decimal"}, {Field: "环比增长率", Label: "环比增长率", Type: "decimal"}}}
	for i, v := range []string{"1581", "1348", "1651", "1724", "2113", "2321", "2203", "1964", "1652", "1755", "2081"} {
		in.Rows = append(in.Rows, body{"统计月份": fmt.Sprintf("2026-%02d", i+1), "营业收入": v,
			"环比增长率": []string{"0", "-14.77", "22.48", "4.41", "22.59", "9.85", "-5.08", "-10.84", "-15.92", "6.26", "18.59"}[i]})
	}
	return in
}

// TestShapeClaims 重现线上结论：2 月先回落，仍概括为「先升后降再回升」。范围不明、单个对象与建议不作判断。
func TestShapeClaims(t *testing.T) {
	regions := conclusionDatasetInput{ID: "d2", Columns: []engine.Column{{Field: "区域", Type: "string"}, {Field: "营业收入", Type: "decimal"}},
		Rows: []body{{"区域": "华南", "营业收入": "10"}, {"区域": "华东", "营业收入": "20"}}}
	inputs := []conclusionDatasetInput{monthlyRevenue(), regions}
	const actual = "1 月到 2 月下降，2 月到 6 月上升，6 月到 9 月下降，9 月到 11 月上升"
	for claim, want := range map[string]string{
		"2026年1—11月营业收入合计 20,399 元，月度收入有波动，走势为先升后降再回升：6月最高": actual,
		"2026 年 1—11 月收入呈先升后落再回升的走势":                        actual,
		"全年收入先升后降":                   actual,
		"下半年收入先升后降":                  "7 月到 9 月下降，9 月到 11 月上升",
		"2—11月收入先升后降再回升":             "",
		"2月起收入先升后降，再度回升":             "",
		"1—6月收入先降后升":                 "",
		"下半年收入先降后升":                  "",
		"近五个月收入先降后升":                 "",
		"华南收入先升后降":                   "", // 单个对象的走势，月度合计不能证伪
		"6月见顶，收入先升后降":                "", // 范围不明
		"订单量先升后降":                    "", // 数据中没有该指标
		"建议先降低库存，后提升收入":              "",
		"各季度收入先升后降":                  "",
		"收入环比先升后降":                   "", // 说的是数值还是增长率不明确
		"收入在 1—11 月有所波动，6 月最高、2 月最低": "",
	} {
		got := shapeProblem(claim, inputs)
		if want == "" && got != "" || want != "" && !strings.Contains(got, want) {
			t.Errorf("%s: %q", claim, got)
		}
	}
	// 小幅波动不影响概括；数据不完整时不判断。
	smooth := monthlyRevenue()
	smooth.Rows[1]["营业收入"] = "1570"
	if got := shapeProblem("1—11月收入先升后降再回升", []conclusionDatasetInput{smooth}); got != "" {
		t.Error(got)
	}
	smooth = monthlyRevenue()
	smooth.Partial = true
	if got := shapeProblem("1—11月收入先升后降再回升", []conclusionDatasetInput{smooth}); got != "" {
		t.Error(got)
	}
}

// TestExternalCauseClaims 有月份数据只能说明变化发生在何时，不能证明冲量、需求等外部因素。
func TestExternalCauseClaims(t *testing.T) {
	inputs := []conclusionDatasetInput{monthlyRevenue()}
	for claim, want := range map[string]string{
		"收入回升依赖季末冲量，下半年波动大":           "冲量",
		"华南失分几乎全部由冰箱造成，而非区域整体需求走弱":    "需求",
		"增长主要得益于大促":                   "大促",
		"受市场竞争加剧影响，收入回落":              "竞争",
		"渠道铺货不足导致收入下滑":                "铺货",
		"供应不足导致收入下滑":                  "供应",
		"收入回升可能来自促销":                  "",
		"建议排查 7 月以来降幅扩大是否由需求走弱导致":     "",
		"避免因缺货造成损失":                   "",
		"建议核查库存、价格与渠道铺货":              "",
		"收入主要来自华东":                    "",
		"可优先作为重点培育对象，通过渠道投放推动其进入百万元级": "",
		"后续可重点围绕规模提升而非结构调价展开":         "",
		"华南缺口主要由冰箱造成":                 "",
		"明确缺口是需求问题还是供给问题":             "",
	} {
		got := externalCauseProblem(claim, inputs, nil)
		if want == "" && got != "" || want != "" && !strings.Contains(got, "「"+want+"」的信息") {
			t.Errorf("%s: %q", claim, got)
		}
	}
	// 规则写明的因素、数据中的字段与取值都是依据。
	if got := externalCauseProblem("收入下滑由缺货导致", inputs, []string{"缺货天数大于 3 时提示“收入下滑由缺货导致”"}); got != "" {
		t.Error(got)
	}
	expense := conclusionDatasetInput{Columns: []engine.Column{{Field: "费用类型", Type: "string"}}, Rows: []body{{"费用类型": "营销费用"}}}
	if got := externalCauseProblem("费用增加主要来自营销", append(inputs, expense), nil); got != "" {
		t.Error(got)
	}
}

// TestShapeAndCauseEnterRevision 两类问题进入局部修正；多次未改正时只删去有问题的那一句。
func TestShapeAndCauseEnterRevision(t *testing.T) {
	inputs := []conclusionDatasetInput{monthlyRevenue()}
	report := items("1—11月收入先升后降再回升。6月收入最高。", "收入回升依赖季末冲量。11月收入环比增长 18.59%。")
	issues := interpretationIssues(report, inputs)
	if len(issues) != 2 {
		t.Fatalf("%+v", issues)
	}
	if left, _ := report.dropDisputed(issues, nil, inputs); len(left) != 0 || report.Sections[0].Items[0] != "6月收入最高。" || report.Sections[0].Items[1] != "11月收入环比增长 18.59%。" {
		t.Fatalf("%+v %+v", left, report.Sections[0].Items)
	}
}
