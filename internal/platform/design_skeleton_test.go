package platform

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// skeletonDesign 与线上出现漏写的设计思路结构相同：两句总评各带明细行，明细行前缀重复，后面还有重复的模板与示例。
const skeletonDesign = `# 整体分析单元设计思路

## 输出结构（仅此骨架，逐行渲染）
1. ⯁ {短评}：收入{X}%，其中国内{X}%，海外{X}%但预实大差（O1）
2. —国内：{产业}-{X}%、{产业}-{X}%……（O2，只列收入负增长产业）
3. —海外：{区域}对本月增量贡献最大，增量{X}（O3）
4. ⯁ {短评}：利润{X}%，其中国内{X}%，海外{X}%但预实大差（O4）
5. —海外：利润同比增量{X}，其中并购区增量{X}（D6）
6. —国内：销售毛利率↑/↓{X}%，{产业}产业亏损（O5）

## 硬禁令
1. 未命中的规则不输出任何文字，只写骨架中的行

## 文案模板（逐字套用）
1. ⯁ {短评}：收入{X}%
`

// TestDesignSkeleton 只有声明了固定骨架的小节才逐行核对；模板、示例与单行说明不算。
func TestDesignSkeleton(t *testing.T) {
	got := designSkeleton(skeletonDesign)
	if len(got) != 6 || got[1].label != "国内" || got[4].label != "海外" || got[0].label != "" || got[0].words[0] != "收入" || got[3].words[0] != "利润" || got[1].Text != "—国内：{产业}-{X}%、{产业}-{X}%……" || got[1].Note != "（O2，只列收入负增长产业）" {
		t.Fatalf("%+v", got)
	}
	for _, design := range []string{"", "只需要整体判断", "## 文案模板（逐字套用）\n1. 达标：{X}%\n2. 未达标：{X}%", "## 输出格式\n- {门店}同比{X}%\n- {门店}环比{X}%",
		"## 输出结构（仅此骨架）\n1. 总体判断\n2. 明细", "## 输出骨架\n1. 收入{X}%"} {
		if got := designSkeleton(design); got != nil {
			t.Errorf("%q: %+v", design, got)
		}
	}
	// 繁体设计同样识别，缺行核对以简体比较。
	if got := designSkeleton("## 輸出結構（僅此骨架，逐行渲染）\n1. 收入{X}%，國內{X}%\n2. —國內：{產業}-{X}%"); len(got) != 2 || got[1].label != "国内" {
		t.Errorf("%+v", got)
	}
}

// TestMissingSkeletonLines 逐行对应结论与骨架：同名前缀按先后区分，条件尾注可以没有，符号、样式与分条方式不影响。
func TestMissingSkeletonLines(t *testing.T) {
	income, profit := "⯁ 增长放缓：收入-2%，其中国内-15%，海外+6%但预实大差", "⯁ 利润<strong>+27%</strong>，其中国内-23%，海外持平"
	d2, d3, d5, d6 := "—国内：制冷-9%、空调-53%", "—海外：南亚对本月增量贡献最大，增量3.2亿", "—海外：利润同比增量0.5亿，其中并购区增量5.8亿", "—国内：空调产业亏损"
	one := func(items ...string) []topicConclusionBlock {
		return []topicConclusionBlock{{Layout: "bullets", Items: items}}
	}
	for name, tc := range map[string]struct {
		sections []topicConclusionBlock
		want     string
	}{
		"complete":            {one(income, d2, d3, profit, d5, d6), ""},
		"only the two totals": {one("收入-2%，其中国内-15%，海外+6%但预实大差", "利润+27%，其中国内-23%，海外+3132%但预实大差"), "2356"},
		"first domestic":      {one(income, d3, profit, d5, d6), "2"},
		"second domestic":     {one(income, d2, d3, profit, d5), "6"},
		"first overseas":      {one(income, d2, profit, d5, d6), "3"},
		"one item":            {one(income+"\n"+d2+"<br>"+d3, profit, d5, d6), ""},
		"separate sections": {[]topicConclusionBlock{{Layout: "bullets", Items: []string{income}}, {Heading: "—国内", Layout: "bullets", Items: []string{"制冷-9%"}},
			{Heading: "—海外：", Layout: "bullets", Items: []string{"南亚对本月增量贡献最大"}}, {Layout: "bullets", Items: []string{profit, d5, d6}}}, ""},
		"nothing matches": {one("本月经营平稳"), "123456"},
	} {
		got := ""
		for _, line := range missingSkeletonLines(designSkeleton(skeletonDesign), tc.sections) {
			got += string(rune('0' + line.Line))
		}
		if got != tc.want {
			t.Errorf("%s: missing %q, want %q", name, got, tc.want)
		}
	}
}

// TestSkeletonGateOnSubmission 走完整提交流程：缺行退回；未命中须经平台查询证实；次数用完仍交付并留下提示；对外接口不含这些说明。
func TestSkeletonGateOnSubmission(t *testing.T) {
	handler := func() *ruleConfigMCPHandler {
		job := compiledWritingFixture()
		job.design, job.optimization = skeletonDesign, &engine.RuleOptimization{}
		job.inputs = []conclusionDatasetInput{{ID: "d1", Name: "国内产业", Columns: []engine.Column{{Field: "name", Label: "产业", Type: "string"}, {Field: "tb", Label: "收入同比", Type: "number"}},
			Rows: []body{{"name": "制冷", "tb": json.Number("-0.09")}, {"name": "洗涤", "tb": json.Number("0.04")}}}}
		return newRuleConfigMCPHandler(job)
	}
	two := []string{"收入，其中国内，海外但预实大差", "利润，其中国内，海外但预实大差"}
	submit := func(h *ruleConfigMCPHandler, items []string, final bool, omitted ...body) (string, bool) {
		raw, _ := json.Marshal(body{"title": "整体分析", "references": []body{}, "omittedLines": omitted, "platformFinalSubmission": final,
			"sections": []body{{"layout": "bullets", "designBasis": "仅此骨架，逐行渲染", "items": items}}})
		res := h.call(t.Context(), "submit_unit_conclusion", raw)
		out, _ := json.Marshal(res.StructuredContent)
		return string(out), !res.IsError
	}
	noData := func(line int) body {
		return body{"line": line, "reason": "no_data", "missing": "没有海外区域数据"}
	}
	noMatch := func(line int, op, value string) body {
		return body{"line": line, "reason": "no_match", "dataset": "d1", "filters": []body{{"field": "tb", "op": op, "value": value}}}
	}

	h := handler()
	payload, _ := h.call(t.Context(), "get_unit_context", nil).StructuredContent.(body)
	if lines, _ := payload["outputSkeleton"].([]skeletonLine); len(lines) != 6 || !strings.Contains(payload["structureRequirement"].(string), "固定的 6 行输出骨架") {
		t.Fatal(payload["structureRequirement"])
	}
	if out, ok := submit(h, two, false); ok || !strings.Contains(out, "第 2 行") || !strings.Contains(out, "第 6 行") || strings.Contains(out, "第 1 行") {
		t.Fatal("two totals alone must be sent back:", out)
	}
	// 声称没有负增长产业，但数据中有制冷：退回。
	if out, ok := submit(h, two, false, noMatch(2, "lt", "0"), noData(3), noData(5), noMatch(6, "lt", "-1")); ok || !strings.Contains(out, "仍有 1 行命中") || strings.Contains(out, "第 6 行") {
		t.Fatal("a refuted reason must be sent back:", out)
	}
	if out, ok := submit(h, append([]string{two[0], "—国内：制冷"}, two[1]), false, noData(3), noData(5), noMatch(6, "lt", "-1")); !ok {
		t.Fatal(out)
	}
	report := h.acceptedReport()
	if len(report.MissingLines) != 3 || report.MissingLines[0].Reason != lineNoData || report.MissingLines[2].Reason != lineNoMatch || !strings.Contains(report.MissingLines[2].Detail, "收入同比 < -1") {
		t.Fatalf("%+v", report.MissingLines)
	}
	if len(unverifiedReasons(report)) != 0 {
		t.Fatal("explained lines must not block delivery")
	}
	if raw, _ := json.Marshal(conclusionPayloadFromReport(report)); strings.Contains(string(raw), "missingLines") || strings.Contains(string(raw), "没有海外区域数据") {
		t.Fatal("the reasons must stay internal:", string(raw))
	}
	// 以数据不足为由写进正文的说明由平台删去，该行仍须另行说明原因；其他写法照旧退回；作者自己要求注明时保留。
	excuse := []string{two[0], "—海外：缺少区域字段，无法计算增量（O3）", two[1]}
	rest := []body{noData(2), noData(3), noData(5), noData(6)}
	h = handler()
	if out, ok := submit(h, excuse, false, noData(2), noData(5), noData(6)); ok || !strings.Contains(out, "第 3 行") {
		t.Fatal("a removed excuse does not explain its line:", out)
	}
	if out, ok := submit(h, excuse, false, rest...); !ok || strings.Contains(fmt.Sprint(h.acceptedReport().Sections), "缺少区域字段") || len(h.acceptedReport().MissingLines) != 4 {
		t.Fatal(out)
	}
	h = handler()
	excuse[1] = "—海外：增量暂无（O3）"
	if out, ok := submit(h, excuse, false, rest...); ok || !strings.Contains(out, "请从正文删去") || !strings.Contains(out, "「（O3）」是设计思路的括注") {
		t.Fatal(out)
	}
	if out, ok := submit(h, two, false, rest...); !ok || len(h.acceptedReport().MissingLines) != 4 {
		t.Fatal(out)
	}
	h = handler()
	h.job.design += "\n缺少数据的行注明暂缺。"
	excuse[1] = "—海外：缺少区域字段，增量暂缺"
	if out, ok := submit(h, excuse, false, noData(2), noData(5), noData(6)); !ok {
		t.Fatal(out)
	}
	// 无效的说明逐项指出；次数用完或最后一次提交时照常交付，并标为漏写。
	h = handler()
	for _, bad := range []body{{"line": 2, "reason": "no_match", "dataset": "d9"}, {"line": 2, "reason": "no_match", "dataset": "d1"}} {
		if out, ok := submit(h, two, false, bad, noData(3), noData(5), noData(6)); ok || !strings.Contains(out, "第 2 行") {
			t.Fatal(out)
		}
	}
	if out, ok := submit(h, two, false); !ok || h.acceptedReport().MissingLines[0].Reason != lineUnexplained {
		t.Fatal("delivery must not be blocked forever:", out)
	}
	h = handler()
	if out, ok := submit(h, two, true); !ok || len(h.acceptedReport().MissingLines) != 4 {
		t.Fatal(out)
	}
}
