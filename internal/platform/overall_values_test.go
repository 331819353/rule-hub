package platform

import (
	"encoding/json"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// 按区域汇总收入与预算并计算达成率：华南 89/1.1，华东 120/1，整体 209/2.1。各行比率的平均与整体值明显不同。
const overallSteps = `{"op":"aggregate","ruleRef":"L1","groupBy":["区域"],"metrics":[{"op":"sum","field":"收入","alias":"收入"},{"op":"sum","field":"预算","alias":"预算"}]},{"op":"derive","ruleRef":"L1","field":"达成率","expr":"round({收入} / {预算}, 2)"},{"op":"sort","ruleRef":"L1","orderBy":[{"field":"达成率","direction":"desc"}]}`

// TestOverallValues 整体比率按合计重算而不是取各行平均；占比只对可相加的列给出；再整理一次仍沿用。
func TestOverallValues(t *testing.T) {
	h := chainHandler(t, overallSteps)
	if r := h.processDataset(json.RawMessage(`{"dataset":"p1","steps":[{"op":"select","fields":["区域","收入","达成率"]}]}`)); r.IsError {
		t.Fatal(r.Content)
	}
	for _, p := range h.processed {
		if p.overall["收入"].RatString() != "209" || p.overall["达成率"].FloatString(2) != "99.52" {
			t.Fatalf("%s 整体值错误：%v", p.ID, p.overall)
		}
		shares := overallShares(p.asInput())
		if shares["收入"][0].FloatString(2) != "57.42" || shares["达成率"] != nil {
			t.Fatalf("%s 占比错误：%v", p.ID, shares)
		}
	}
	// 整体值可直接写进结论，无需先 compute；各行比率的平均 100.45 不能冒充整体值。
	if _, ok := h.numberLedger().match(displayedNumberOf(t, "99.52")); !ok {
		t.Fatal("整体值没有登记")
	}
	if _, ok := h.numberLedger().match(displayedNumberOf(t, "100.45")); ok {
		t.Fatal("简单平均被当作有出处的数字")
	}
}

// displayedNumberOf 取出文字中的唯一数字。
func displayedNumberOf(t *testing.T, text string) displayedNumber {
	t.Helper()
	n := extractNumbers(text, false)
	if len(n) != 1 {
		t.Fatalf("%q 中有 %d 个数字", text, len(n))
	}
	return n[0]
}

// TestOverallNotInferred 只保留部分对象、多级汇总时「整体」指代不明，不给出整体值。
func TestOverallNotInferred(t *testing.T) {
	for name, tail := range map[string]string{
		"截取":    `,{"op":"limit","count":1}`,
		"汇总后筛选": `,{"op":"filter","conditions":[{"field":"收入","op":"gt","value":1}]}`,
		"再次汇总":  `,{"op":"aggregate","groupBy":["区域"],"metrics":[{"op":"avg","field":"达成率","alias":"均值"}]}`,
	} {
		if p := chainHandler(t, overallSteps+tail).processed[0]; p.overall != nil {
			t.Errorf("%s 不应给出整体值：%v", name, p.overall)
		}
	}
}

// TestCompareAgainstOverall 「高于整体」按整体值核对，误用平均时自动改按整体值；筛选后的范围不沿用。
func TestCompareAgainstOverall(t *testing.T) {
	h := chainHandler(t, overallSteps)
	claim := conclusionClaim{Text: "t1", Quote: "华东达成率高于整体", Kind: claimCompare, Dataset: "p1", Measure: "达成率", Op: "gt", Subject: map[string]any{"区域": "华东"}, AgainstOverall: true}
	if v, err := h.evaluateClaim(claim); err != nil || !v.OK || !strings.Contains(v.Fact, "整体 99.52") {
		t.Fatalf("%+v %v", v, err)
	}
	claim.AgainstOverall, claim.AgainstAverage, claim.Op = false, true, "lt"
	if v, err := h.evaluateClaim(claim); err != nil || v.OK || !strings.Contains(v.Fact, "整体 99.52") {
		t.Fatalf("%+v %v", v, err)
	}
	claim.Steps = []mcpProcessStep{{Op: "filter", Conditions: []mcpDatasetFilter{{Field: "区域", Op: "eq", Value: "华东"}}}}
	if _, err := h.evaluateClaim(claim); err == nil {
		t.Fatal("筛选后的范围沿用了原来的整体值")
	}
}

// TestDerivedFigures 句中点名对象的合计、占比、差额与均值由平台验算；对象、指标或数值对不上时仍算没有出处。
func TestDerivedFigures(t *testing.T) {
	h := chainHandler(t)
	h.job.inputs[0].Rows = []body{{"区域": "华南", "收入": "80", "预算": "1"}, {"区域": "华东", "收入": "120", "预算": "1"}, {"区域": "华北", "收入": "41", "预算": "1"}}
	if r := h.processDataset(json.RawMessage(`{"dataset":"d1","steps":[` + overallSteps + `]}`)); r.IsError {
		t.Fatal(r.Content)
	}
	for text, want := range map[string]bool{
		"华东、华南收入合计 200 元，占整体的 82.99%": true,
		"华东与华南体量最大。两者收入合计 200 元":      true,
		"华北收入比华南少 39 元":               true,
		"华东收入约为华北的 2.93 倍":            true,
		"各区域收入均值 80.33 元":             true,
		"华北达成率低于整体 39.33":             true,
		"华东、华南收入合计 201 元":             false,
		"华东、华北收入合计 200 元":             false, // 数值属于另外两个区域
		"前两个区域收入合计 200 元":             false, // 没有点名
		"华东、华南预算合计 200 元":             false, // 指标不符
		"华东收入约为华北的 3.93 倍":            false,
	} {
		report := &topicConclusionReport{Title: "核对", Sections: []topicConclusionBlock{{Heading: "说明", Layout: "bullets", Items: []string{text}}}}
		check := h.checkNumbersWithEvidence(report, numberCheckEnforce, nil)
		if got := len(check.Unmatched) == 0; got != want {
			t.Errorf("%s：有出处=%v，应为 %v（%+v）", text, got, want, check.Traced)
		}
	}
}

// TestUnitConversionIsNotData 单位换算说明不需要出处；同样的数字用作业务数值时仍须核对。
func TestUnitConversionIsNotData(t *testing.T) {
	h := chainHandler(t, overallSteps)
	for text, want := range map[string]int{"已按 1 万元 = 10,000 元换算": 0, "华东收入 10,000 元": 1} {
		report := &topicConclusionReport{Title: "核对", Sections: []topicConclusionBlock{{Heading: "说明", Layout: "bullets", Items: []string{text}}}}
		if got := len(h.checkNumbersWithEvidence(report, numberCheckEnforce, nil).Unmatched); got != want {
			t.Errorf("%s：%d 个无出处，应为 %d", text, got, want)
		}
	}
}

// TestSelectedShares 只含入选对象时给出入选合计与占比，并注明基数；不能当作整体值参与「高于整体」的核对。
func TestSelectedShares(t *testing.T) {
	h := chainHandler(t, `{"op":"aggregate","ruleRef":"L1","groupBy":["区域"],"metrics":[{"op":"sum","field":"收入","alias":"收入"}]},{"op":"sort","orderBy":[{"field":"收入","direction":"desc"}]},{"op":"filter","conditions":[{"field":"收入","op":"gt","value":100}]}`)
	in := h.processed[0].asInput()
	given := overallContext(in)
	if len(in.overall) != 0 || given == nil || given["values"].(body)["收入"] != "120" || !strings.Contains(given["notice"].(string), "入选对象") {
		t.Fatalf("%+v", given)
	}
	claim := conclusionClaim{Text: "t1", Quote: "华东收入高于整体", Kind: claimCompare, Dataset: "p1", Measure: "收入", Op: "gt", Subject: map[string]any{"区域": "华东"}, AgainstOverall: true}
	if _, err := h.evaluateClaim(claim); err == nil {
		t.Fatal("入选合计被当作整体值")
	}
}

// TestConfiguredShareOnly 规则已求出占比时，筛选后的结果只提供这一份占比：分母是筛选之前的全部对象，不再给出占入选合计的比例。
func TestConfiguredShareOnly(t *testing.T) {
	share := "收入合计" + shareSuffix(false)
	in := conclusionDatasetInput{ID: "p1", Name: "门店", selection: "只含占比最小的 1 个对象",
		Columns: []engine.Column{{Field: "门店", Label: "门店", Type: "string"}, {Field: "收入合计", Label: "收入合计", Type: "decimal"}, {Field: share, Label: share, Type: "decimal"}},
		Rows:    []body{{"门店": "南山店", "收入合计": "53584.8", share: "41.75"}}}
	given := overallContext(in)
	if given == nil || given["sharePercent"] != nil || !strings.Contains(given["notice"].(string), share) {
		t.Fatalf("%+v", given)
	}
	if notice := selectionNotice(in.selection, in.Columns); !strings.Contains(notice, share) || strings.Contains(notice, "占比只代表入选对象") {
		t.Fatal(notice)
	}
	// 规则没有求占比时照旧给出占入选合计的比例。
	in.Columns = in.Columns[:2]
	if given = overallContext(in); given == nil || given["sharePercent"] == nil {
		t.Fatalf("%+v", given)
	}
}

// TestRankWithinGroups 「在每个区域均为最低」逐组核对：全表名次不同但各组都最低时成立，任一组不符合即不成立。
func TestRankWithinGroups(t *testing.T) {
	column := func(name, kind string) engine.Column { return engine.Column{Field: name, Label: name, Type: kind} }
	rows := []body{{"区域": "华东", "产品线": "厨电", "预算": "90"}, {"区域": "华东", "产品线": "空调", "预算": "300"}, {"区域": "西南", "产品线": "厨电", "预算": "40"}, {"区域": "西南", "产品线": "空调", "预算": "80"}}
	h := newRuleConfigMCPHandler(&unitAnalysisJob{inputs: []conclusionDatasetInput{{ID: "d1", Name: "预算", Columns: []engine.Column{column("区域", "string"), column("产品线", "string"), column("预算", "decimal")}, Rows: rows}}})
	claim := conclusionClaim{Text: "t1", Quote: "厨电在各区域均为最小", Kind: claimRank, Dataset: "d1", Measure: "预算", Order: "asc", Position: 1, Within: "区域", Subject: map[string]any{"产品线": "厨电"}}
	if v, err := h.evaluateClaim(claim); err != nil || !v.OK {
		t.Fatalf("成立的说法被判错：%+v %v", v, err)
	}
	rows[2]["预算"] = "81"
	if v, err := h.evaluateClaim(claim); err != nil || v.OK {
		t.Fatalf("西南不符合却判为成立：%+v %v", v, err)
	}
	claim.Subject["区域"] = "华东"
	if _, err := h.evaluateClaim(claim); err == nil {
		t.Fatal("分组字段同时写进对象应提示修改")
	}
}

// TestRelationClaimKind 关系声明按各对象逐对核对；严格说法不容许例外。固定用语须覆盖关系、来源与贡献类判断。
func TestRelationClaimKind(t *testing.T) {
	column := func(name, kind string) engine.Column { return engine.Column{Field: name, Label: name, Type: kind} }
	in := conclusionDatasetInput{ID: "d1", Name: "渠道", Columns: []engine.Column{column("渠道", "string"), column("订单数", "integer"), column("营业收入", "decimal"), column("单均收入", "decimal")},
		Rows: []body{{"渠道": "门店", "订单数": "358", "营业收入": "1894100", "单均收入": "5290.78"}, {"渠道": "电商", "订单数": "253", "营业收入": "1265052", "单均收入": "5000.21"}, {"渠道": "工程", "订单数": "104", "营业收入": "489016", "单均收入": "4702.08"}}}
	h := newRuleConfigMCPHandler(&unitAnalysisJob{inputs: []conclusionDatasetInput{in}})
	claim := conclusionClaim{Text: "t1", Quote: "单均收入随订单规模递减", Kind: claimRelation, Dataset: "d1", Measure: "单均收入", AgainstMeasure: "订单数", Op: "opposite"}
	if v, err := h.evaluateClaim(claim); err != nil || v.OK {
		t.Fatalf("方向相反的说法判为成立：%+v %v", v, err)
	}
	claim.Op = "same"
	if v, err := h.evaluateClaim(claim); err != nil || !v.OK {
		t.Fatalf("%+v %v", v, err)
	}
	if relationMismatch([]conclusionDatasetInput{in}, "单均收入随渠道规模递减") == "" || relationMismatch([]conclusionDatasetInput{in}, "单均收入随渠道规模递增") != "" {
		t.Fatal("以「规模」代称的关系没有核对")
	}
	for _, text := range []string{"差距主要来自华东与华南", "其绝对增量对整体贡献有限", "单均收入随渠道规模递减", "规模越大、增速越低"} {
		if len(findClaimTexts(items(text), nil)) != 1 {
			t.Errorf("没有识别：%s", text)
		}
	}
}
