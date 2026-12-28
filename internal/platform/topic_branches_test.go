package platform

import (
	"slices"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// branchTopic 是工单中的主题：整体入参执行智家整体与结构归因，其余入参执行对象行单元，汇总单元每次都执行。
func branchTopic() topicConfig {
	when := func(op string, values ...string) *sectionCondition {
		return &sectionCondition{Parameter: "industry", Op: op, Values: values}
	}
	return topicConfig{Name: "收入利润", SearchParameters: []topicSearchParameter{{Name: "industry", Label: "产业"}},
		Sections: []section{{Code: "whole", Title: "智家整体", When: when("in", "ZHIJIA")}, {Code: "objects", Title: "对象行达成", When: when("not_in", "ZHIJIA")}, {Code: "summary", Title: "数据说明"}},
		Compiled: &engine.CompiledTopicPlan{Format: topicPlanDeep, Sections: []string{"whole", "objects", "summary"}, Written: []string{"whole", "objects"}, Output: []byte(`{}`)}}
}

// TestTopicBranchKeepsMatchingUnits 制冷入参不得执行智家整体单元，整体入参不得混入对象行单元。
func TestTopicBranchKeepsMatchingUnits(t *testing.T) {
	topic := branchTopic()
	for value, want := range map[any][]string{"BU0102": {"objects", "summary"}, "zhijia": {"whole", "summary"}, nil: {"objects", "summary"}} {
		got, err := topic.forParams(branchInput{params: map[string]any{"industry": value}}, "")
		if err != nil {
			t.Fatal(err)
		}
		var codes []string
		for _, s := range got.Sections {
			codes = append(codes, s.Code)
		}
		if !slices.Equal(codes, want) || !slices.Equal(got.Compiled.Sections, want) || !slices.Equal(got.Compiled.Written, want[:1]) || got.Compiled.Output != nil {
			t.Errorf("%v：%q %+v", value, codes, got.Compiled)
		}
	}
	if len(topic.Sections) != 3 || len(topic.Compiled.Sections) != 3 || topic.Compiled.Output == nil {
		t.Error("不应改动原配置")
	}
	if got, _ := topic.forParams(branchInput{params: map[string]any{"industry": []any{"BU0102", "ZHIJIA"}}}, ""); len(got.Sections) != 2 || got.Sections[0].Code != "whole" {
		t.Errorf("多个取值：%+v", got.Sections)
	}
}

// TestTopicBranchErrors 没有命中或指定了不适用的章节时明确报错，不退回执行全部单元。
func TestTopicBranchErrors(t *testing.T) {
	topic := branchTopic()
	if _, err := topic.forParams(branchInput{params: map[string]any{"industry": "BU0102"}}, "whole"); err == nil || asProblem(err).Code != "SECTION_NOT_APPLICABLE" {
		t.Error(err)
	}
	topic.Sections = topic.Sections[:1]
	if _, err := topic.forParams(branchInput{params: map[string]any{"industry": "BU0102"}}, ""); err == nil || asProblem(err).Code != "NO_APPLICABLE_SECTION" {
		t.Error(err)
	}
	topic = branchTopic()
	if err := topic.checkConditions(); err != nil {
		t.Error(err)
	}
	topic.Sections[0].When.Parameter = "missing"
	if topic.checkConditions() == nil {
		t.Error("引用不存在的参数应报错")
	}
}

// TestTopicBranchDesign 分支说明写明入参与命中单元；声明的板块只要求命中部分，多出的板块仍退回。
func TestTopicBranchDesign(t *testing.T) {
	const design = "只输出命中分支。\n## 展示标题\n- 智家整体\n- 对象行达成"
	topic, _ := branchTopic().forParams(branchInput{params: map[string]any{"industry": "BU0102"}}, "")
	full := topic.branchDesign(design)
	if !strings.Contains(full, "产业（industry） = BU0102") || !strings.Contains(full, "命中的单元：「对象行达成」「数据说明」") {
		t.Fatal(full)
	}
	rule := designRuleOf(full)
	if len(rule.Titles) != 2 || !rule.Branch {
		t.Fatalf("%+v", rule)
	}
	if got := rule.problems(full, []topicConclusionBlock{{Heading: "对象行达成"}}); len(got) != 0 {
		t.Errorf("只写命中的板块应通过：%q", got)
	}
	if got := rule.problems(full, []topicConclusionBlock{{Heading: "对象行达成"}, {Heading: "风险"}}); len(got) != 1 {
		t.Errorf("多出的板块应退回：%q", got)
	}
	if topic.branchDesign("") != "" {
		t.Error("没有设计思路时不附加说明")
	}
}

// TestUndeclaredBranchIsNotForced 分支只写在文字里时，不强制补写其他单元，并提示作者设置条件。
func TestUndeclaredBranchIsNotForced(t *testing.T) {
	topic := branchTopic()
	for i := range topic.Sections {
		topic.Sections[i].When = nil
	}
	topic, err := topic.forParams(branchInput{params: map[string]any{"industry": "BU0102"}}, "")
	if err != nil || len(topic.Sections) != 3 {
		t.Fatal(err)
	}
	const design = "第零条：只输出命中分支的内容。"
	full := topic.branchDesign(design)
	if !undeclaredBranch(full) || len(topic.branchNotices(design)) != 1 {
		t.Fatal(full)
	}
	report := &topicConclusionReport{Title: "总览"}
	report.restoreOmittedUnits(t.Context(), full, coverageUnits())
	if len(report.AppendedUnits) != 0 || len(report.Sections) != 0 {
		t.Errorf("不应自动补写：%q", report.AppendedUnits)
	}
	if plain := "按产业分析收入。"; topic.branchDesign(plain) != plain || topic.branchNotices(plain) != nil {
		t.Error("没有分支要求的主题不受影响")
	}
}
