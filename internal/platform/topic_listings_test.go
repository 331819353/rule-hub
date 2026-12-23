package platform

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// listingPlan 是点名要列出区域收入明细、但没有为它安排板块的计划。
func listingPlan(basis string) *outputPlan {
	return &outputPlan{Sections: []plannedSection{{Heading: "收入表现", Basis: "说明整体收入表现", Units: []string{"sales"}}, {Heading: "费用分析", Basis: "分析费用", Units: []string{"cost"}}},
		Data: []plannedData{{Section: "sales", Dataset: "区域收入", Basis: basis}}}
}

// TestPlannedListings 确认点名的明细成为结论板块；已有板块、限定篇幅、只要求放在数据中或写明不需要时不增加。
func TestPlannedListings(t *testing.T) {
	const base = "先说明整体收入表现，再分析费用。"
	for name, tc := range map[string]struct {
		design, basis, want string
	}{
		"listing":        {base + "需要列出区域收入明细。", "需要列出区域收入明细", "区域收入明细"},
		"with exclusion": {base + "不要使用折线图。需要列出区域收入明细。", "列出区域收入明细", "区域收入明细"},
		"data only":      {base + "在数据里列出区域收入明细。", "列出区域收入明细", ""},
		"denied":         {base + "不需要列出区域收入明细。", "列出区域收入明细", ""},
		"limited":        {"结论只写一段话。需要列出区域收入明细。", "需要列出区域收入明细", ""},
		"titles":         {"## 展示标题\n- 收入\n\n列出区域收入明细", "列出区域收入明细", ""},
		"not a listing":  {base + "关注区域收入。", "关注区域收入", ""},
		"unit design":    {base, "列出区域收入明细", ""},
		"already there":  {"说明整体收入表现并列出明细。", "说明整体收入表现并列出明细", ""},
	} {
		got := ""
		for _, item := range listingPlan(tc.basis).listings(tc.design) {
			got += item.Heading
		}
		if got != tc.want {
			t.Errorf("%s: %q", name, got)
		}
	}
	if (*outputPlan)(nil).listings(base) != nil {
		t.Fatal("no plan, no listings")
	}
	sections := listingPlan("需要列出区域收入明细").topicOutline(base+"需要列出区域收入明细。", planUnits())["sections"].([]body)
	if len(sections) != 3 || sections[2]["heading"] != "区域收入明细" || fmt.Sprint(sections[2]["units"]) != "[u1]" {
		t.Fatalf("%+v", sections)
	}
}

// TestRestoreListings 确认结论缺少点名的明细时由平台按加工结果补上，已经列出全部对象时不重复，缺少对象的表格不算。
func TestRestoreListings(t *testing.T) {
	const design = "先说明整体收入表现，再分析费用。需要列出区域收入明细。"
	plan, units := listingPlan("需要列出区域收入明细"), planUnits()
	units[0].Report = paragraph("收入 100 元")
	rows := units[0].material.inputs[0].Rows
	rows[0]["区域"], rows[0]["营业收入"] = "<东>", json.Number("82878.6")
	units[0].material.inputs[0].Columns[1].Unit = "元"
	report := paragraph("收入 100 元")
	report.restoreListings(t.Context(), plan, design, units)
	if len(report.Sections) != 2 {
		t.Fatalf("%+v", report.Sections)
	}
	added := report.Sections[1]
	if added.Heading != "区域收入明细" || added.Layout != "table" || fmt.Sprint(added.Columns) != "[区域 营业收入（元） 同比（%）]" || fmt.Sprint(added.Rows) != "[[&lt;东&gt; 82,878.60 20] [南 40.00 -9]]" {
		t.Fatalf("%+v", added)
	}
	report.restoreListings(t.Context(), plan, design, units)
	if len(report.Sections) != 2 {
		t.Fatal("the listing must not be repeated")
	}
	short := &topicConclusionReport{Sections: []topicConclusionBlock{{Layout: "table", Columns: []string{"区域"}, Rows: [][]string{{"南"}}}}}
	short.restoreListings(t.Context(), plan, design, units)
	if len(short.Sections) != 2 {
		t.Fatal("a partial table does not list every object")
	}
	for i := range 80 {
		units[0].material.inputs[0].Rows = append(units[0].material.inputs[0].Rows, body{"区域": fmt.Sprint("区", i), "营业收入": json.Number("1.5"), "同比": nil})
	}
	long := paragraph("收入 100 元")
	long.restoreListings(t.Context(), plan, design, units)
	if got := long.Sections[1]; len(got.Rows) != topicMaxRows || !strings.Contains(got.Heading, "共 82 条") || got.Rows[59][2] != "—" {
		t.Fatalf("%s %d", got.Heading, len(got.Rows))
	}
}
