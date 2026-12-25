package platform

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// applySteps 把一套步骤套用到一个数据集，返回错误说明。
func applySteps(h *ruleConfigMCPHandler, item processBatchItem, steps string) string {
	var list []any
	if err := decodeNumbers(json.RawMessage(steps), &list); err != nil {
		return err.Error()
	}
	scopes := map[string][]string{}
	for _, ref := range h.chainCardRefs() {
		scopes[ref.ID] = ref.Datasets
	}
	_, problem := h.processBatchEntry(item, item.Name, list, nil, scopes)
	return problem
}

// TestBatchFillsPlaceholders: 占位按数据集替换，整段占位保留数字类型；缺少内容时说明缺哪一项。
func TestBatchFillsPlaceholders(t *testing.T) {
	h := scopedDatasetsHandler()
	const steps = `[{"op":"filter","conditions":[{"field":"[[指标]]","op":"gt","value":"[[下限]]"}]},{"op":"derive","field":"[[指标]]翻倍","expr":"{[[指标]]} * 2"}]`
	if problem := applySteps(h, processBatchItem{Dataset: "d1", Name: "甲", Vars: map[string]any{"指标": "金额", "下限": json.Number("5")}}, steps); problem != "" {
		t.Fatal(problem)
	}
	if got := fmt.Sprint(h.processed[0].Rows[0]["金额翻倍"]); got != "20" {
		t.Fatalf("derived = %s", got)
	}
	if !strings.Contains(string(h.processed[0].Call), `"value":5`) {
		t.Fatalf("number placeholder lost its type: %s", h.processed[0].Call)
	}
	if problem := applySteps(h, processBatchItem{Dataset: "d2", Name: "乙", Vars: map[string]any{"指标": "金额"}}, steps); !strings.Contains(problem, "下限") || len(h.processed) != 1 {
		t.Fatalf("problem = %s", problem)
	}
}

// TestBatchKeepsApplicableRules: 一步写了多条规则编号时，各数据集只标注适用的规则；都不适用时退回。
func TestBatchKeepsApplicableRules(t *testing.T) {
	h := scopedDatasetsHandler()
	const both = `[{"op":"sort","ruleRef":"L1、L2","orderBy":[{"field":"月份"}]}]`
	for _, id := range []string{"d1", "d2"} {
		if problem := applySteps(h, processBatchItem{Dataset: id, Name: id + "排序"}, both); problem != "" {
			t.Fatal(problem)
		}
	}
	if a, b := h.processed[0].Steps[0].RuleRef, h.processed[1].Steps[0].RuleRef; a != "L2" || b != "L1、L2" {
		t.Fatalf("ruleRef = %q, %q", a, b)
	}
	if problem := applySteps(h, processBatchItem{Dataset: "d1", Name: "越界"}, strings.Replace(both, "L1、L2", "L1", 1)); !strings.Contains(problem, "L1 不适用于 d1") {
		t.Fatalf("problem = %s", problem)
	}
}

// TestExistingFieldGuidance: 新增列重名时说明改法，并指出输入结果的上游与已有字段。
func TestExistingFieldGuidance(t *testing.T) {
	h := newRuleConfigMCPHandler(variedJob(1))
	if out, ok := callProcess(h, monthly("d1", "L1")); !ok {
		t.Fatalf("process: %+v", out)
	}
	out, ok := callProcess(h, `{"dataset":"p1","steps":[{"op":"derive","field":"合计","expr":"{合计} * 2"}]}`)
	if text := fmt.Sprint(out); ok || !strings.Contains(text, "p1 由 d1 加工而来") || !strings.Contains(text, "月份、合计") {
		t.Fatalf("message = %s", text)
	}
}
