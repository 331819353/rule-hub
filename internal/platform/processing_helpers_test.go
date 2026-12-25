package platform

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// callProcess 在一个数据集上执行一次加工，返回结构化结果。
func callProcess(h *ruleConfigMCPHandler, args string) (body, bool) {
	result := h.processDataset(json.RawMessage(args))
	out, _ := result.StructuredContent.(body)
	return out, !result.IsError
}

// verifyCall 记录豁免与上下文取值后核验已有加工，返回形式与工具结果相同。
func verifyCall(h *ruleConfigMCPHandler, raw json.RawMessage) mcpToolResult {
	var args struct {
		Waivers []processingWaiver `json:"waivers"`
		Context map[string]any     `json:"context"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &args); err != nil {
			return mcpToolError(body{"error": err.Error()})
		}
	}
	h.recordContext(args.Context)
	notes, problem := h.recordWaivers(args.Waivers)
	if problem != "" {
		return mcpToolError(body{"error": problem})
	}
	report := h.runVerification()
	out := body{"status": report.Status, "failures": report.Failures, "warnings": report.Warnings, "rules": report.Rules}
	if len(notes) > 0 {
		out["waiverNotes"] = notes
	}
	return mcpToolOK(out)
}

// planOutputs 为各步骤写一份只作结论依据的输出，用于不关心用途的测试。
func planOutputs(outputs ...string) string {
	items := make([]string, len(outputs))
	for i, o := range outputs {
		name, fields, _ := strings.Cut(o, ":")
		grain, _, _ := strings.Cut(fields, ",")
		quoted, _ := json.Marshal(strings.Split(fields, ","))
		items[i] = fmt.Sprintf(`{"from":%q,"grain":[%q],"fields":%s,"usedBy":[{"type":"conclusion","focus":"说明%s"}]}`, name, grain, quoted, name)
	}
	return `[` + strings.Join(items, ",") + `]`
}

// mustPlan 执行设计并要求通过。
func mustPlan(t *testing.T, h *processingPlanHandler, args string) body {
	t.Helper()
	out := okBody(t, h.call(t.Context(), "run_processing_plan", json.RawMessage(args)))
	if out["status"] != "passed" {
		t.Fatalf("plan = %v", out)
	}
	return out
}
