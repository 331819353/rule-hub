package platform

import (
	"fmt"
	"strings"
	"testing"
)

// TestResumeContext: 重试的会话能看到已有结果与尚缺的规则；没有结果、撰写阶段时不附带。
func TestResumeContext(t *testing.T) {
	h := newRuleConfigMCPHandler(variedJob(3))
	if okBody(t, h.getUnitContext())["resume"] != nil {
		t.Fatal("a fresh session has nothing to resume")
	}
	for i := 1; i <= 2; i++ {
		if out, ok := callProcess(h, monthly(fmt.Sprintf("d%d", i), fmt.Sprintf("L%d", i))); !ok {
			t.Fatalf("process: %+v", out)
		}
	}
	resume := okBody(t, h.getUnitContext())["resume"].(body)
	results := resume["processedDatasets"].([]body)
	if len(results) != 2 || results[1]["id"] != "p2" || strings.Join(results[1]["fields"].([]string), ",") != "月份,合计" || fmt.Sprint(resume["missingRules"]) != "[L3]" {
		t.Fatalf("resume = %+v", resume)
	}
	if okBody(t, h.batchFinalView().getUnitContext())["resume"] != nil {
		t.Fatal("writing stages do not resume processing")
	}
}

// TestExistingFieldGuidance: 新增列重名时说明三种改法，并指出输入结果的上游与已有字段。
func TestExistingFieldGuidance(t *testing.T) {
	h := newRuleConfigMCPHandler(variedJob(1))
	if out, ok := callProcess(h, monthly("d1", "L1")); !ok {
		t.Fatalf("process: %+v", out)
	}
	res := callTool(t, h, "process_dataset", body{"dataset": "p1", "steps": []body{{"op": "derive", "field": "合计", "expr": "{合计} * 2"}}})
	text := fmt.Sprint(res.StructuredContent)
	if !res.IsError || !strings.Contains(text, "replaces") || !strings.Contains(text, "p1 由 d1 加工而来") || !strings.Contains(text, "月份、合计") {
		t.Fatalf("message = %s", text)
	}
}

// TestIntermediatesDoNotUseQuota: 被继续加工的中间结果不占名额；达到上限时列出现有结果的名称、来源与规则。
func TestIntermediatesDoNotUseQuota(t *testing.T) {
	h := newRuleConfigMCPHandler(variedJob(1))
	limit := h.processLimit()
	for i := range limit {
		if out, ok := callProcess(h, fmt.Sprintf(`{"dataset":"d1","name":"明细%d","steps":[{"op":"derive","field":"倍数","expr":"{金额} * %d"}]}`, i, i+2)); !ok {
			t.Fatalf("base %d: %+v", i, out)
		}
		if i >= limit/2 {
			continue
		}
		if out, ok := callProcess(h, fmt.Sprintf(`{"dataset":"p%d","name":"判定%d","steps":[{"op":"derive","field":"再倍","expr":"{倍数} * 3"}]}`, len(h.processed), i)); !ok {
			t.Fatalf("chained %d: %+v", i, out)
		}
	}
	res := callTool(t, h, "process_dataset", body{"dataset": "d1", "steps": []body{{"op": "derive", "field": "多余", "expr": "{金额} * 99"}}})
	if text := fmt.Sprint(res.StructuredContent); !res.IsError || !strings.Contains(text, "判定0") || !strings.Contains(text, "来自 d1") {
		t.Fatalf("message = %s", text)
	}
}

// TestProcessLimitFollowsRules: 必要的结果份数超过「数据集 × 2」时上限随之放宽，且有总量限制。
func TestProcessLimitFollowsRules(t *testing.T) {
	job := variedJob(3)
	h := newRuleConfigMCPHandler(job)
	if got := h.processLimit(); got != mcpProcessMaxDatasets {
		t.Fatalf("small unit limit = %d", got)
	}
	var all []string
	for scope := range job.ids {
		all = append(all, scope)
	}
	template := job.optimization.LogicCards[0]
	template.DatasetIDs = all
	job.optimization.LogicCards = nil
	for range 12 {
		job.optimization.LogicCards = append(job.optimization.LogicCards, template)
	}
	if got := newRuleConfigMCPHandler(job).processLimit(); got != 36 {
		t.Fatalf("12 rules on 3 datasets need 36 results, limit = %d", got)
	}
	for range processLimitMost {
		job.optimization.LogicCards = append(job.optimization.LogicCards, template)
	}
	if got := newRuleConfigMCPHandler(job).processLimit(); got != processLimitMost {
		t.Fatalf("limit should be bounded, got %d", got)
	}
}
