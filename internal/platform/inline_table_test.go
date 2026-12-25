package platform

import (
	"encoding/json"
	"strings"
	"testing"
)

// expandCandidate 按正式提交的顺序整理并拆分，返回可核对的板块。
func expandCandidate(t *testing.T, sections string) (processedReportCandidate, []string) {
	t.Helper()
	raw := normalizeSubmission(json.RawMessage(`{"title":"核对","sections":`+sections+`,"references":[],"tones":{"/title":"info","/sections/0/items/1":"warning","/sections/1/items/0":"met"}}`), true)
	expanded, problems := expandInlineTables(raw)
	var out processedReportCandidate
	if err := json.Unmarshal(expanded, &out); err != nil {
		t.Fatal(err)
	}
	return out, problems
}

// TestInlineTablesBecomeSections 段落中的 HTML 与 Markdown 表格改成表格板块，前后文字、样式与次序保持不变。
func TestInlineTablesBecomeSections(t *testing.T) {
	want := "区域,金额,达成率|华东,29,134.07,<span style=\"color:#137333\">107.19%</span>|华南,18,997.07,72.59%"
	for name, item := range map[string]string{
		"完整标签":        `"概述<table class='x'><thead><tr><th>区域</th><th>金额</th><th>达成率</th></tr></thead><tbody><tr><td>华东</td><td>29,134.07</td><td><span style=\"color:#137333\">107.19%</span></td></tr><tr><th scope='row'>华南</th><td>18,997.07</td><td>72.59%</td></tr></tbody></table>"`,
		"省略结束标签":      `"概述<TABLE><tr><td>区域<td>金额<td>达成率<tr><td>华东<td>29,134.07<td><span style=\"color:#137333\">107.19%</span><tr><td>华南<td>18,997.07<td>72.59%</TABLE>"`,
		"一条 Markdown": `"概述\n\n| 区域 | 金额 | 达成率 |\n| --- | ---: | :-: |\n| 华东 | 29,134.07 | <span style=\"color:#137333\">107.19%</span> |\n| 华南 | 18,997.07 | 72.59% |"`,
		"逐行 Markdown": `"概述","| 区域 | 金额 | 达成率 |","|---|---|---|","| 华东 | 29,134.07 | <span style=\"color:#137333\">107.19%</span> |","| 华南 | 18,997.07 | 72.59% |"`,
	} {
		got, problems := expandCandidate(t, `[{"heading":"销售","designBasis":"销售","layout":"paragraphs","items":[`+item+`,"收尾"]},{"heading":"服务","layout":"bullets","items":["一"]}]`)
		if len(problems) > 0 || len(got.Sections) != 4 {
			t.Fatalf("%s: %v %+v", name, problems, got.Sections)
		}
		table := got.Sections[1]
		lines := []string{strings.Join(table.Columns, ",")}
		for _, row := range table.Rows {
			lines = append(lines, strings.Join(row, ","))
		}
		if table.Layout != "table" || strings.Join(lines, "|") != want {
			t.Errorf("%s: %q", name, lines)
		}
		if got.Sections[0].Heading != "销售" || got.Sections[0].Items[0] != "概述" || got.Sections[2].Items[0] != "收尾" || table.Heading != "" {
			t.Errorf("%s: %+v", name, got.Sections)
		}
		// 后面的板块仍是第 2 个，样式随位置移动。
		if got.Sections[3].position(3) != 1 || got.Tones["/sections/3/items/0"] != "met" || got.Tones["/title"] != "info" {
			t.Errorf("%s: %+v %v", name, got.Sections[3], got.Tones)
		}
		if whole, _ := wholeSections(got.Sections); len(whole) != 2 || len(whole[0].Items) != 2 {
			t.Errorf("%s: %+v", name, whole)
		}
	}
	// 声明为表格却写进 items 时同样转换；没有表格的提交与普通竖线保持原样。
	got, problems := expandCandidate(t, `[{"heading":"销售","layout":"table","items":["<table><tr><th>区域</th><th>金额</th></tr><tr><td>华东</td><td>1</td></tr></table>"]}]`)
	if len(problems) > 0 || len(got.Sections) != 1 || got.Sections[0].Heading != "销售" || len(got.Sections[0].Rows) != 1 {
		t.Fatalf("%v %+v", problems, got.Sections)
	}
	plain := json.RawMessage(`{"sections":[{"layout":"paragraphs","items":["A | B，<strong>1</strong> < 2"]}],"title":"核对"}`)
	if same, problems := expandInlineTables(plain); string(same) != string(plain) || len(problems) > 0 {
		t.Fatalf("%s %v", same, problems)
	}
}

// TestInlineTableReasons 不能可靠还原的表格逐条说明原因，内容保持原样；最后一次提交时各格以空格分开，数字不会相连。
func TestInlineTableReasons(t *testing.T) {
	for item, reason := range map[string]string{
		`<table><tr><th>区域</th><th>金额</th></tr><tr><td colspan=2>合计</td></tr></table>`:                              "合并了单元格",
		`<table><tr><td>华东</td><td>29,134.07</td></tr><tr><td>华南</td><td>1</td></tr></table>`:                       "没有表头",
		`<table><tr><th>区域</th><th></th></tr><tr><td>华东</td><td>1</td></tr></table>`:                                "第 2 列没有列名",
		`<table><tr><th>区域</th><th>金额</th></tr><tr><td>华东</td></tr></table>`:                                        "第 1 行数据有 1 格，表头有 2 列",
		`<table><tr><th>区域</th><th>金额</th></tr><tr><th>甲</th><th>乙</th></tr><tr><td>华东</td><td>1</td></tr></table>`: "多层表头",
		`<table><tr><th>区域</th><th>金额</th></tr></table>`:                                                            "没有数据行",
		`<table><tr><th>区域</th><th>金额</th></tr><tr><td>华东</td><td>1</td></tr>`:                                      "缺少 </table>",
		`<tr><td>华东</td><td>1</td></tr>`:                                                                            "没有写在完整的",
		"| 区域 | 金额 |\n| --- | --- |\n| 华东 |":                                                                        "第 1 行数据有 1 格",
	} {
		text, _ := json.Marshal(item)
		got, problems := expandCandidate(t, `[{"heading":"一","layout":"paragraphs","items":["甲"]},{"heading":"二","layout":"paragraphs","items":["乙",`+string(text)+`]}]`)
		if len(problems) != 1 || !strings.Contains(problems[0], reason) || !strings.HasPrefix(problems[0], "第 2 个板块的第 2 条") || got.Sections[1].Items[1] != item {
			t.Errorf("%s: %v", reason, problems)
		}
	}
	if _, problems := expandCandidate(t, `[{"heading":"一","layout":"table","columns":["甲"],"rows":[["<table><tr><td>1</td></tr></table>"]]}]`); len(problems) != 1 || !strings.Contains(problems[0], "单元格里写了表格") {
		t.Errorf("%v", problems)
	}
	if got := stripConclusionInlineHTML(`<tr><td>29,134.07</td><td>27,178.60</td></tr>`); !strings.Contains(got, "29,134.07 27,178.60") {
		t.Errorf("数字相连：%q", got)
	}
}

// TestInlineTableSubmission 从提交入口验证：转换后的表格不算新增板块；无法转换时说明原因退回，草稿仍是原来的板块。
func TestInlineTableSubmission(t *testing.T) {
	section := func(table string) json.RawMessage {
		text, _ := json.Marshal("概述" + table)
		return json.RawMessage(`{"title":"核对","sections":[{"heading":"销售达成","layout":"paragraphs","items":[` + string(text) + `]},{"heading":"服务质量","layout":"paragraphs","items":["正常"]}],"references":[]}`)
	}
	design := "## 展示标题\n- 销售达成\n- 服务质量"
	store := &submissionStore{}
	var report *topicConclusionReport
	submit := func(args json.RawMessage) mcpToolResult {
		var candidate processedReportCandidate
		if err := json.Unmarshal(args, &candidate); err != nil {
			t.Fatal(err)
		}
		report, _ = candidate.finish([]conclusionDatasetInput{{ID: "p1", Rows: []body{{"a": "1"}}}})
		if feedback := applyDesignRule(report, design, 0, false); feedback != "" {
			t.Fatal(feedback)
		}
		return mcpToolOK(body{"accepted": true})
	}
	bad := submitWithEdits(section(`<table><tr><th>区域</th><th>金额</th></tr><tr><td colspan="2">合计</td></tr></table>`), true, store, submit)
	if !bad.IsError || !strings.Contains(bad.Content[0].Text, "合并了单元格") || !strings.Contains(string(store.load()), "colspan") || strings.Contains(string(store.load()), "splitFrom") {
		t.Fatalf("%+v %s", bad, store.load())
	}
	fixed := submitWithEdits(json.RawMessage(`{"title":"核对","sections":[],"references":[],"edits":[{"find":"<td colspan=\"2\">合计</td>","replace":"<td>合计</td><td>1</td>"}]}`), true, store, submit)
	if fixed.IsError || len(report.Sections) != 3 || report.Sections[1].Layout != "table" || report.Sections[1].Heading != "" || report.Sections[2].Heading != "服务质量" {
		t.Fatalf("%+v %+v", fixed, report)
	}
}
