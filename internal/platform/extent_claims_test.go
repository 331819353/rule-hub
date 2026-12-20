package platform

import (
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// gapInputs 返回区域、区域内产品线两份差额数据：华南有冰箱与空调两个缺口，区域层面只有华南有缺口。
func gapInputs() []conclusionDatasetInput {
	text := func(name string) engine.Column { return engine.Column{Field: name, Label: name, Type: "string"} }
	gap := engine.Column{Field: "差额", Label: "差额", Type: "decimal"}
	return []conclusionDatasetInput{
		{ID: "d1", Columns: []engine.Column{text("区域"), gap}, Rows: []body{{"区域": "华南", "差额": "-627180"}, {"区域": "华东", "差额": "55246"}, {"区域": "华北", "差额": "194346"}}},
		{ID: "d2", Columns: []engine.Column{text("区域"), text("产品线"), gap}, Rows: []body{
			{"区域": "华南", "产品线": "冰箱", "差额": "-663472"}, {"区域": "华南", "产品线": "空调", "差额": "-39076"},
			{"区域": "华南", "产品线": "厨电", "差额": "27282"}, {"区域": "华南", "产品线": "洗衣机", "差额": "48086"}}},
	}
}

// TestSoleSourceClaims 重现线上结论：空调也有缺口，仍写「完全由冰箱造成」。能被任一份数据证实或留有余地的说法不退回。
func TestSoleSourceClaims(t *testing.T) {
	for claim, want := range map[string]string{
		"即华南的预算缺口完全由冰箱造成":   "空调",
		"华南缺口全部来自冰箱":        "空调",
		"全国预算缺口全部来自华南一个区域":  "",
		"华南的预算缺口完全由冰箱和空调造成": "",
		"华南的预算缺口几乎全部由冰箱造成":  "",
		"华南的预算缺口主要由冰箱造成":    "",
		"华南的预算缺口并非完全由冰箱造成":  "",
		"建议核查华南缺口是否完全由冰箱造成": "",
		"华南同比下滑完全由冰箱造成":     "", // 没有同比数据
		"华南收入完全由冰箱构成":       "", // 不是缺口或增减
		"华南超预算部分全部来自厨电":     "洗衣机",
		"华南超预算部分全部来自厨电和洗衣机": "",
	} {
		got := soleSourceProblem(claim, gapInputs())
		if want == "" && got != "" || want != "" && !strings.Contains(got, want) {
			t.Errorf("%s: %q", claim, got)
		}
	}
	partial := gapInputs()
	partial[1].Partial = true
	if got := soleSourceProblem("华南的预算缺口完全由冰箱造成", partial); got != "" {
		t.Error(got)
	}
}

// TestPeakRangeClaims 重现线上结论：7 月高于 5 月，仍写「5—6月为全年高位区间」。
func TestPeakRangeClaims(t *testing.T) {
	inputs := append(gapInputs(), monthlyRevenue())
	for claim, want := range map[string]string{
		"5—6月为全年高位区间，7月起连续回落": "7 月的营业收入高于区间内 5 月",
		"5—7月为全年高位区间":         "",
		"1—3月为全年低位区间":         "",
		"1—4月为全年低位区间":         "9 月的营业收入低于区间内 4 月",
		"1—2月收入处于年内低位区间":      "",
		"5—6月处于年内相对高位区间":      "",
		"7—9月高位回落":            "",
		"华南5—6月为全年高位区间":       "",
		"5—6月订单量为全年高位区间":      "",
	} {
		got := peakRangeProblem(claim, inputs)
		if want == "" && got != "" || want != "" && !strings.Contains(got, want) {
			t.Errorf("%s: %q", claim, got)
		}
	}
	if issues := interpretationIssues(items("5—6月为全年高位区间。", "华南的预算缺口完全由冰箱造成。"), inputs); len(issues) != 2 {
		t.Errorf("%+v", issues)
	}
}
