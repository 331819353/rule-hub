package platform

import (
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// TestTrendClaims 重现线上错误：只看首尾月份就写「逐月走高」「连续走弱」。能证明不成立的才退回。
func TestTrendClaims(t *testing.T) {
	text := func(name string) engine.Column { return engine.Column{Field: name, Label: name, Type: "string"} }
	number := func(name string) engine.Column { return engine.Column{Field: name, Label: name, Type: "decimal"} }
	trend := conclusionDatasetInput{ID: "d1", Name: "走势", Columns: []engine.Column{text("统计月份"), number("营业收入"), number("毛利率"), number("环比增长率")}}
	for i, v := range []string{"1581", "1348", "1651", "1724", "2113", "2321", "2203", "1964", "1652", "1755", "2081"} {
		month := "2026-" + string(rune('0'+(i+1)/10)) + string(rune('0'+(i+1)%10))
		trend.Rows = append(trend.Rows, body{"统计月份": month, "环比增长率": []string{"0", "-14.77", "22.48", "4.41", "22.59", "9.85", "-5.08", "-10.84", "-15.92", "6.26", "18.59"}[i], "营业收入": v, "毛利率": []string{"29.15", "29.14", "29.13", "29.11", "28.80", "28.81", "28.77", "28.70", "28.60", "28.47", "28.51"}[i]})
	}
	regions := conclusionDatasetInput{ID: "d2", Name: "区域", Columns: []engine.Column{text("区域"), number("营业收入")},
		Rows: []body{{"区域": "华南", "营业收入": "10"}, {"区域": "华东", "营业收入": "20"}}}
	h := &ruleConfigMCPHandler{ruleConfigShared: &ruleConfigShared{}, job: &unitAnalysisJob{inputs: []conclusionDatasetInput{trend, regions}}}
	for claim, want := range map[string]string{
		"1—6月收入逐月走高。":          "2 月低于或等于 1 月",
		"7—10月收入连续走弱至低位。":      "10 月高于或等于 9 月",
		"1—6月逐月走高，从 1,581 升起。": "2 月低于或等于 1 月",
		"2026年7月至9月收入连续回落。":    "",
		"2—6月收入连续五个月走高。":       "",
		"1—4月毛利率持续下降。":         "",
		"7—10月订单量连续下降。":        "", // 数据中没有该指标
		"华南1—6月收入逐月走高。":        "", // 说的是单个区域
		"3—6月连续四个月环比正增长。":      "", // 说的是数值逐月上升
		"3—6月收入连续四个月同比增长。":     "", // 逐月数值不能证伪同比
		"1—6月连续环比增长。":          "2 月低于或等于 1 月",
		"2026年上半年逐月抬升，6月为最高点。": "2 月低于或等于 1 月",
		"三季度收入连续回落。":           "",
		"1—6月收入整体走高。":          "", // 没有声称逐月
	} {
		got := h.checkTrendClaims(items(claim), h.attributionIndex())
		if want == "" && len(got) != 0 || want != "" && (len(got) != 1 || !got[0].hard || !strings.Contains(got[0].Source, want)) {
			t.Errorf("%s: %+v", claim, got)
		}
	}
}
