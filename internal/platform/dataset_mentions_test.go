package platform

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

var mentionNames = map[string]string{"a": "产业收入实际趋势", "b": "产业收入同比趋势", "c": "产业利润趋势"}

// settled 核对一组写法，返回便于比较的「写法 状态 数据集 出处」。
func settled(previous *engine.RuleOptimization, design string, mentions ...engine.DatasetMention) string {
	result := engine.RuleOptimization{DatasetMentions: mentions}
	sent := ruleDrafts{Logic: []engine.AgentRule{{RuleID: "r1", Enabled: true, Instruction: "按月汇总**利润\n数据**"}}}
	settleDatasetMentions(&result, previous, design, sent, []string{"a", "b", "c"}, mentionNames)
	var out []string
	for _, m := range result.DatasetMentions {
		out = append(out, fmt.Sprint(m.Text, " ", m.Status, " ", m.DatasetIDs, " ", m.InDesign, " ", m.RuleIDs))
	}
	return strings.Join(out, "; ")
}

// TestDatasetMentionsAreCheckedAgainstTheText: 对应关系按原文与现有数据集核对，拿不准的转为待确认。
func TestDatasetMentionsAreCheckedAgainstTheText(t *testing.T) {
	const design = "依据产业收入趋势和产业利润趋势撰写，共 6 个数据集。"
	for name, tc := range map[string]struct {
		mention engine.DatasetMention
		want    string
	}{
		"合称按数据集顺序对应": {engine.DatasetMention{Text: "「产业收入趋势」", DatasetIDs: []string{"b", "a"}, Status: "mapped"}, "产业收入趋势 mapped [a b] true []"},
		"跨行加粗的草稿写法":  {engine.DatasetMention{Text: "利润数据", DatasetIDs: []string{"c"}, Status: "mapped"}, "利润数据 mapped [c] false [r1]"},
		"原文没有的写法":    {engine.DatasetMention{Text: "成本趋势", DatasetIDs: []string{"a"}, Status: "mapped"}, ""},
		"本来就是实际名称":   {engine.DatasetMention{Text: "产业利润趋势", DatasetIDs: []string{"c"}, Status: "mapped"}, ""},
		"数据集不存在":     {engine.DatasetMention{Text: "产业收入趋势", DatasetIDs: []string{"x"}, Status: "mapped"}, "产业收入趋势 unclear [] true []"},
		"技能不能代作者确认":  {engine.DatasetMention{Text: "共6个数据集", DatasetIDs: []string{"a", "b", "c"}, Status: "confirmed"}, "共6个数据集 mapped [a b c] true []"},
	} {
		if got := settled(nil, design, tc.mention); got != tc.want {
			t.Errorf("%s: got %q, want %q", name, got, tc.want)
		}
	}
}

// TestConfirmedMentionsSurvivePolish: 作者的确认优先于重新润色的结果；原文已改或数据集已移除时失效。
func TestConfirmedMentionsSurvivePolish(t *testing.T) {
	saved := &engine.RuleOptimization{DatasetMentions: []engine.DatasetMention{
		{Text: "产业收入趋势", DatasetIDs: []string{"b"}, Status: "confirmed"},
		{Text: "旧写法", DatasetIDs: []string{"a"}, Status: "confirmed"},
	}}
	fresh := engine.DatasetMention{Text: "产业收入趋势", DatasetIDs: []string{"a", "b"}, Status: "unclear", Note: "不确定"}
	if got, want := settled(saved, "看产业收入趋势", fresh), "产业收入趋势 confirmed [b] true []"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	saved.DatasetMentions[0].DatasetIDs = []string{"removed"}
	if got, want := settled(saved, "看产业收入趋势", fresh), "产业收入趋势 unclear [a b] true []"; got != want {
		t.Errorf("removed dataset: got %q, want %q", got, want)
	}
}

// TestMalformedMentionsDoNotFailPolish: 结构不完整的写法只丢弃，润色照常通过。
func TestMalformedMentionsDoNotFailPolish(t *testing.T) {
	sent := ruleDrafts{Logic: []engine.AgentRule{{RuleID: "r1", Enabled: true, Instruction: "汇总"}}}
	raw := `{"summary":"","logicCards":[{"title":"汇总","instruction":"汇总","category":"calculation","sourceRuleIds":["r1"]}],"styleCards":[],"changes":[],"conflicts":[],
		"datasetMentions":[{"text":"","status":"mapped"},{"text":"收入","status":"mapped"},{"text":"利润","status":"其他","datasetIds":["c"]},{"text":"趋势","datasetIds":["a"]}]}`
	result, feedback, ok := parsePolisherOutput(raw, sent)
	if !ok || !engine.ValidateRuleOptimization(result, sent.Logic, sent.Style) {
		t.Fatalf("polish rejected: %s", feedback)
	}
	if got := fmt.Sprint(result.DatasetMentions); len(result.DatasetMentions) != 1 || result.DatasetMentions[0].Status != engine.MentionMapped {
		t.Fatalf("mentions = %s", got)
	}
}

// TestUnitContextListsSettledMentions: 编排只收到已确定且原文仍在的写法，数据集换成 d 编号。
func TestUnitContextListsSettledMentions(t *testing.T) {
	h := scopedDatasetsHandler()
	h.job.design = "分析产业趋势与利润情况"
	h.job.optimization.DatasetMentions = []engine.DatasetMention{
		{Text: "产业趋势", DatasetIDs: []string{"a", "b"}, Status: engine.MentionConfirmed},
		{Text: "利润情况", DatasetIDs: []string{"b"}, Status: engine.MentionUnclear},
		{Text: "已删除的写法", DatasetIDs: []string{"a"}, Status: engine.MentionMapped},
	}
	if got, want := fmt.Sprint(h.datasetMentionEntries()), "[map[datasets:[d1 d2] text:产业趋势]]"; got != want {
		t.Fatalf("mentions = %s, want %s", got, want)
	}
	raw, _ := json.Marshal(h.getUnitContext())
	if !strings.Contains(string(raw), "datasetMentionsNotice") {
		t.Fatalf("unit context has no mentions: %s", raw)
	}
}
