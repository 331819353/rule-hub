package platform

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"rulehub/internal/engine"
)

// TestLimitPrefixesSorted 在同一排序规则下又按全量对象计算辅助指标，不能解除前一支的截取。
// 编排现场、序列化后的旧快照和发布所用的正式结果需要一致，独立规则与不同榜单仍然保留。
func TestLimitPrefixesSorted(t *testing.T) {
	const ranking = `{"op":"aggregate","ruleRef":"L1","groupBy":["区域"],"metrics":[{"op":"sum","field":"收入","alias":"收入合计"}]},{"op":"derive","field":"类别","ruleRef":"L3","cases":[{"when":[{"field":"收入合计","op":"gt","value":100}],"value":"高"}],"default":""},{"op":"sort","ruleRef":"L2","orderBy":[{"field":"收入合计","direction":"desc"}]},{"op":"limit","ruleRef":"L2","count":1}`
	const extras = `{"op":"aggregate","ruleRef":"L1","groupBy":["区域"],"metrics":[{"op":"sum","field":"预算","alias":"预算合计"},{"op":"sum","field":"收入","alias":"收入合计"}]},{"op":"sort","ruleRef":"L2","orderBy":[{"field":"收入合计","direction":"desc"}]}`
	h := chainHandler(t, ranking, extras)
	if h.limitedOutputProblem(items("华南也在名单中")) == "" || h.limitedOutputProblem(items("华东排名第一")) != "" {
		t.Fatal("辅助全量表放宽了截取的正文范围")
	}
	if h.processedSummaries()[1].SupersededBy != "p1" {
		t.Fatal("发布摘要未移除辅助榜单")
	}
	old := []processedDatasetSummary{h.processed[0].summary(3), h.processed[1].summary(3)}
	data, err := json.Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	var restored []processedDatasetSummary
	if err = json.Unmarshal(data, &restored); err != nil {
		t.Fatal(err)
	}
	if limitPrefixes(restored)["p2"] != "p1" || previewCalculationIssue(nil, &topicConclusionReport{ProcessedDatasets: restored}) == "" {
		t.Fatal("旧预览未识别重复全量表")
	}
	for _, other := range []string{
		strings.Replace(extras, "L2", "L4", 1), strings.Replace(extras, "L1", "L6", 1),
		strings.Replace(extras, "desc", "asc", 1), strings.Replace(extras, `"field":"收入"`, `"field":"预算"`, 1),
	} {
		if got := chainHandler(t, ranking, other).processedSummaries()[1].SupersededBy; got != "" {
			t.Fatalf("误删其他规则或排序依据的表 %s", other)
		}
	}
}

// TestLimitPrefixes 重现先按规则交付前二、再为占比另算全量时的两条平行链。旧版本及新发布
// 都只应交付规则要求的榜单，不应丢弃不同指标、不同规则或另一个来源的正式汇总。
func TestLimitPrefixes(t *testing.T) {
	group := processedStepLog{Op: "aggregate", RuleRef: "L1", Detail: body{"groupBy": []string{"渠道"}, "metrics": []body{{"op": "sum", "field": "销量"}}}}
	full := processedDatasetSummary{ID: "p2", Input: "d1", Source: "d1", Steps: []processedStepLog{group}}
	top := processedDatasetSummary{ID: "p1", Input: "d1", Source: "d1", Steps: []processedStepLog{group, {Op: "sort", RuleRef: "L2"}, {Op: "limit", RuleRef: "L2"}}, Call: []byte("{}")}
	items := []processedDatasetSummary{top, full}
	if got := intermediateIDs(items); len(got) != 1 || !got[full.ID] {
		t.Fatalf("重复汇总被列为终态 %v", got)
	}
	report := topicConclusionReport{ProcessedDatasets: items, ChainInputs: map[string]string{"d1": "来源"}}
	if chain := freezePreviewChain(report, time.Time{}); chain == nil || len(chain.Calls) != 1 || chain.Calls[0].ID != top.ID {
		t.Fatalf("不应为重放另存一份无关汇总 %+v", chain)
	}
	for _, variant := range []processedDatasetSummary{
		{ID: "p3", Input: "d2", Source: "d2", Steps: full.Steps},
		{ID: "p4", Input: "d1", Source: "d1", Steps: []processedStepLog{{Op: "aggregate", RuleRef: "L3", Detail: group.Detail}}},
		{ID: "p5", Input: "d1", Source: "d1", Steps: []processedStepLog{{Op: "aggregate", RuleRef: "L1", Detail: body{"groupBy": []string{"品类"}}}}},
	} {
		if intermediateIDs([]processedDatasetSummary{top, variant})[variant.ID] {
			t.Errorf("误删独立输出 %s", variant.ID)
		}
	}
}

// TestIntermediateIDs 规则要求的结果被取去算辅助数字后仍是最终输出；被其他规则步骤使用的才是中间结果。
func TestIntermediateIDs(t *testing.T) {
	set := func(id, input, ref string, with ...string) processedDatasetSummary {
		p := processedDatasetSummary{ID: id, Input: input, Steps: []processedStepLog{{Op: "aggregate", RuleRef: ref}}}
		for _, w := range with {
			p.Steps = append(p.Steps, processedStepLog{Op: "join", RuleRef: ref, Detail: body{"with": w}})
		}
		return p
	}
	replaced := set("p9", "p2", "L9")
	replaced.SupersededBy = "p4"
	for name, tc := range map[string]struct {
		items []processedDatasetSummary
		want  []string
	}{
		"各月汇总又取最高月份":   {[]processedDatasetSummary{set("p2", "d1", "L1、L2"), set("p3", "p2", "M3"), set("p4", "p2", "")}, nil},
		"多源汇总后关联":      {[]processedDatasetSummary{set("p1", "d1", "L1"), set("p2", "d2", "L2"), set("p3", "p1", "L3", "p2")}, []string{"p1", "p2"}},
		"没有规则时沿用使用关系":  {[]processedDatasetSummary{set("p1", "d1", "M1"), set("p2", "p1", "M2")}, []string{"p1"}},
		"按规则筛选后统计":     {[]processedDatasetSummary{{ID: "p1", Input: "d1", Steps: []processedStepLog{{Op: "filter", RuleRef: "L1"}}}, set("p2", "p1", "")}, []string{"p1"}},
		"排好序的主表又被拆解引用": {[]processedDatasetSummary{{ID: "p1", Input: "d1", Steps: []processedStepLog{{Op: "aggregate", RuleRef: "L1"}, {Op: "sort", RuleRef: "L5"}}}, set("p2", "d1", "L4", "p1")}, nil},
		"排好序后只取字段":     {[]processedDatasetSummary{{ID: "p1", Input: "d1", Steps: []processedStepLog{{Op: "aggregate", RuleRef: "L1"}, {Op: "sort", RuleRef: "L5"}}}, {ID: "p2", Input: "p1", Steps: []processedStepLog{{Op: "select", RuleRef: "L5"}}}}, []string{"p1"}},
		"已被替换的不计入":     {[]processedDatasetSummary{set("p2", "d1", "L1"), replaced, set("p4", "d1", "L9")}, nil},
	} {
		got := intermediateIDs(tc.items)
		if len(got) != len(tc.want) {
			t.Errorf("%s: %v", name, got)
		}
		for _, id := range tc.want {
			if !got[id] {
				t.Errorf("%s: %s should be intermediate", name, id)
			}
		}
	}
}

// TestChartKeepsMainMeasure 占比不能挤掉它所依据的数值；元与万元、数值与展示副本只画一次。
func TestChartKeepsMainMeasure(t *testing.T) {
	number := func(name string) engine.Column { return engine.Column{Field: name, Label: name, Type: "decimal"} }
	in := conclusionDatasetInput{Name: "产品线", Columns: []engine.Column{{Field: "产品线", Label: "产品线", Type: "string"},
		number("本期营业收入"), number("本期营业收入展示"), number("去年同期营业收入"), number("收入占比")},
		Rows: []body{
			{"产品线": "空调", "本期营业收入": "600", "本期营业收入展示": "600", "去年同期营业收入": "500", "收入占比": "60"},
			{"产品线": "冰箱", "本期营业收入": "400", "本期营业收入展示": "400", "去年同期营业收入": "450", "收入占比": "40"}}}
	var names []string
	for _, chart := range groupedCharts(in) {
		for _, series := range chart.Series {
			names = append(names, series.Name)
		}
	}
	if strings.Join(names, "|") != "本期营业收入|去年同期营业收入|收入占比" {
		t.Fatal(names)
	}
}

// TestThresholdBaseIsIntermediate 为计算占比另建的全量底表不随「只保留达标对象」的结果一起交付；
// 另有规则要求列出全部对象，或底表口径不同时，仍是正式输出。
func TestThresholdBaseIsIntermediate(t *testing.T) {
	const kept = scopeFilter + scopeSum + `,{"op":"filter","ruleRef":"L2","conditions":[{"field":"收入合计","op":"gt","value":15}]}`
	base := func(sortRef, metric string) string {
		return scopeFilter + `{"op":"aggregate","ruleRef":"L2","groupBy":["月份"],"metrics":[{"op":"` + metric + `","field":"收入","alias":"收入合计"}]},{"op":"sort","ruleRef":"` + sortRef + `","orderBy":[{"field":"收入合计","direction":"desc"}]}`
	}
	for name, c := range map[string]struct {
		full string
		skip bool
	}{"占比底表": {base("", "sum"), true},
		"附带辅助指标": {strings.Replace(base("", "sum"), `"alias":"收入合计"}]`, `"alias":"收入合计"},{"op":"count","alias":"行数"}]`, 1), true}, "另有规则要求全部": {base("L9", "sum"), false}, "口径不同": {base("", "avg"), false}} {
		h := scopedRulesHandler(t)
		h.process(t, c.full, "")
		h.process(t, kept, "")
		if got := intermediateIDs([]processedDatasetSummary{h.processed[0].summary(0), h.processed[1].summary(0)}); got["p1"] != c.skip || got["p2"] {
			t.Errorf("%s：%v", name, got)
		}
	}
}

// TestUnrequestedOutputs 规则与设计都没有提到的维度或指标只作撰写素材，不随单元交付；写明的、承担其他规则的、
// 被其他结果使用的，以及作者用简称导致无法确定的情况都保持原样。
func TestUnrequestedOutputs(t *testing.T) {
	table := func(id, group, metric, ref string) processedDatasetSummary {
		return processedDatasetSummary{ID: id, Input: "d1", Source: "d1", Steps: []processedStepLog{{Op: "aggregate", RuleRef: ref, Detail: body{"groupBy": []string{group}, "metrics": []body{{"op": "sum", "field": metric, "alias": metric}}}}}}
	}
	main := table("p1", "区域", "收入预算", "L1")
	const rule = "按区域汇总收入预算"
	for name, c := range map[string]struct {
		extra processedDatasetSummary
		texts string
		want  bool
	}{
		"多出的维度":  {table("p2", "产品线", "收入预算", "L1"), rule, true},
		"多出的指标":  {table("p2", "区域", "毛利预算", "L1"), rule, true},
		"没有标注规则": {table("p2", "产品线", "收入预算", ""), rule, true},
		"另算的指标": {func() processedDatasetSummary {
			p := table("p2", "区域", "收入预算", "L1")
			p.Steps = append(p.Steps, processedStepLog{Op: "derive", RuleRef: "L1", Detail: body{"field": "毛利额", "expr": "{收入预算} * 0.3"}})
			return p
		}(), rule, true},
		"只是取整改名": {func() processedDatasetSummary {
			p := table("p2", "区域", "收入预算", "L1")
			p.Steps = append(p.Steps, processedStepLog{Op: "derive", RuleRef: "L1", Detail: body{"field": "展示值", "expr": "round({收入预算}, 2)"}})
			return p
		}(), rule, false},
		"设计要求":   {table("p2", "产品线", "收入预算", "L1"), rule + "\n再按产品线比较", false},
		"承担其他规则": {table("p2", "产品线", "收入预算", "L2"), rule, false},
		"作者用简称":  {table("p2", "产品线", "收入预算", "L1"), "按大区看预算", false},
	} {
		if _, got := unrequestedOutputs([]processedDatasetSummary{main, c.extra}, c.texts)["p2"]; got != c.want {
			t.Errorf("%s：%v，应为 %v", name, got, c.want)
		}
	}
	used := table("p2", "产品线", "收入预算", "L1")
	next := processedDatasetSummary{ID: "p3", Input: "p2", Source: "d1", Steps: []processedStepLog{{Op: "derive", RuleRef: "M1"}}}
	if _, got := unrequestedOutputs([]processedDatasetSummary{main, used, next}, rule)["p2"]; got {
		t.Error("仍被使用的结果不能撤下")
	}
}
