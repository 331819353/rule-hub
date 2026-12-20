package platform

import (
	"encoding/json"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// TestDisplayProjection 同一次调用或跨调用的最终选列都不能漏掉明确要求且已计算的字段。
// 不要求展示的计算辅助列与明确要求隐藏的字段应当可以省略。
func TestDisplayProjection(t *testing.T) {
	opt := &engine.RuleOptimization{LogicCards: []engine.RuleCard{{Category: engine.CardCalculation}, {Category: engine.CardDisplay, Instruction: "按金额倒序展示渠道、金额与件数。", Assertions: []engine.RuleAssertion{{Kind: "total", ResultField: "件数"}}}}}
	selectStep := mcpProcessStep{Op: "select", RuleRef: "L2", Fields: []string{"渠道", "金额"}}
	steps := []mcpProcessStep{{Op: "aggregate", Metrics: []mcpDatasetMetric{{Op: "sum", Field: "数量", Alias: "件数"}}}, selectStep}
	if droppedDisplayMetric(steps, opt, nil) != "件数" || droppedDisplayMetric(steps[1:], opt, []string{"渠道", "件数"}) != "件数" {
		t.Fatal("未识别展示步骤丢弃必需指标")
	}
	h := chainHandler(t, `{"op":"aggregate","ruleRef":"L1","groupBy":["区域"],"metrics":[{"op":"sum","field":"收入","alias":"件数"}]}`)
	h.job.orchestrating = true
	h.job.optimization = opt
	if res := h.processDataset(json.RawMessage(`{"dataset":"p1","steps":[{"op":"select","ruleRef":"L2","fields":["区域"]}]}`)); !res.IsError || len(h.processed) != 1 {
		t.Fatalf("漏列进入了加工结果 %+v", res)
	}
	if res := h.processDataset(json.RawMessage(`{"dataset":"p1","steps":[{"op":"select","ruleRef":"L2","fields":["区域","件数"]}]}`)); res.IsError {
		t.Fatalf("补齐原列后仍不能执行 %+v", res)
	}
	for _, instruction := range []string{"仅展示渠道和金额，件数不展示。", "按件数排序。", "展示渠道与金额。"} {
		opt.LogicCards[1].Instruction = instruction
		if droppedDisplayMetric(steps, opt, nil) != "" {
			t.Errorf("不应强制展示 %s", instruction)
		}
	}
}

// TestSubstitutionEvidence 规则编号和行覆盖齐全也不能把无关汇总变成请求的指标，合法派生和独立的字段提醒不受影响。
func TestSubstitutionEvidence(t *testing.T) {
	opt := &engine.RuleOptimization{LogicCards: []engine.RuleCard{{Title: "按区域汇总运费", Category: engine.CardCalculation, SourceRuleIDs: []string{"r"}}},
		FieldNotes: []engine.RuleFieldNote{{SourceRuleIDs: []string{"r"}, Message: "没有「运费」字段"}}}
	report := &topicConclusionReport{Verification: &verificationReport{Rules: []ruleVerification{{RuleRef: "L1", Implementations: []string{"p1"}}}},
		ProcessedDatasets: []processedDatasetSummary{{ID: "p1", Columns: []processedColumn{{Field: "数量"}}, Steps: []processedStepLog{{RuleRef: "L1", Note: "字段缺失，改算其他指标"}}}}}
	if reason := unsupportedCalculation(opt, report); !strings.Contains(reason, "运费") {
		t.Fatal("替代指标被认可")
	}
	report.ProcessedDatasets[0].Columns = append(report.ProcessedDatasets[0].Columns, processedColumn{Field: "运费合计"})
	if reason := unsupportedCalculation(opt, report); reason != "" {
		t.Fatal(reason)
	}
	report.ProcessedDatasets[0].Columns = report.ProcessedDatasets[0].Columns[:1]
	report.ProcessedDatasets[0].Steps = nil
	if reason := unsupportedCalculation(opt, report); reason != "" {
		t.Fatal("单条提醒不应阻止计算", reason)
	}
	report.Title = "运费无法计算"
	if reason := unsupportedCalculation(opt, report); reason == "" {
		t.Fatal("报告中承认的缺失未被识别")
	}
}

// TestShareDenominator 不能把本次总计冻结进下次执行；参数、用户指定基数、动态引用和单位换算仍可用。
func TestShareDenominator(t *testing.T) {
	for _, tc := range []struct {
		field, expr string
		frozen      bool
	}{
		{"区域占比", "round({金额} / 213.7 * 100, 2)", true},
		{"市场份额", "pct({金额}, 800)", true},
		{"分组占比", "round({金额}/{合计}*100,2)", false},
		{"分组占比", "{金额}/{param:目标}", false},
		{"目标占比", "{金额}/1000", false},
		{"金额万元", "{金额}/10000", false},
	} {
		if got := frozenShare([]mcpProcessStep{{Op: "derive", Field: tc.field, Expr: tc.expr}}, []string{"目标基数 1,000 元"}); got != tc.frozen {
			t.Errorf("%s %s: %t", tc.field, tc.expr, got)
		}
	}
	h := chainHandler(t)
	h.job.orchestrating = true
	if got := h.processDataset(json.RawMessage(`{"dataset":"d1","steps":[{"op":"derive","field":"收入占比","expr":"{收入}/209"}]}`)); !got.IsError || len(h.processed) != 0 {
		t.Fatal("不安全的分母写入了重放步骤")
	}
}
