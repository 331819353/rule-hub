package platform

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// callProcess 以 process_dataset 调用平台，返回结构化结果。
func callProcess(h *ruleConfigMCPHandler, args string) (body, bool) {
	result := h.processDatasets(json.RawMessage(args))
	out, _ := result.StructuredContent.(body)
	return out, !result.IsError
}

// TestBatchMatchesSingleCalls: 批量加工与逐个加工的结果、步骤和保存的调用完全一致，发布重放不受影响。
func TestBatchMatchesSingleCalls(t *testing.T) {
	batch, single := scopedDatasetsHandler(), scopedDatasetsHandler()
	out, ok := callProcess(batch, `{"datasets":["d1",{"dataset":"d2","name":"利润逐月","vars":{"无关":"x"}}],"name":"逐月",
		"steps":[{"op":"aggregate","ruleRef":"L2","groupBy":["月份"],"metrics":[{"alias":"合计","op":"sum","field":"金额"}]}]}`)
	if !ok || out["dataset"] != "p1、p2" || out["failed"] != nil {
		t.Fatalf("batch = %v", out)
	}
	for _, call := range []string{
		`{"dataset":"d1","name":"逐月 · 产业收入实际趋势","steps":[{"op":"aggregate","ruleRef":"L2","groupBy":["月份"],"metrics":[{"alias":"合计","op":"sum","field":"金额"}]}]}`,
		`{"dataset":"d2","name":"利润逐月","steps":[{"op":"aggregate","ruleRef":"L2","groupBy":["月份"],"metrics":[{"alias":"合计","op":"sum","field":"金额"}]}]}`,
	} {
		if _, ok := callProcess(single, call); !ok {
			t.Fatal("single call failed")
		}
	}
	for i, p := range batch.processed {
		q := single.processed[i]
		var a, b any
		if json.Unmarshal(p.Call, &a) != nil || json.Unmarshal(q.Call, &b) != nil || fmt.Sprint(a) != fmt.Sprint(b) {
			t.Fatalf("call %d = %s, want %s", i, p.Call, q.Call)
		}
		if p.Name != q.Name || p.Source != q.Source || !equivalentProcessing(p, q) {
			t.Fatalf("result %d differs from a single call", i)
		}
	}
}

// TestBatchFillsPlaceholders: 占位按数据集替换，整段占位保留数字类型；缺少内容时只退回该数据集。
func TestBatchFillsPlaceholders(t *testing.T) {
	h := scopedDatasetsHandler()
	out, ok := callProcess(h, `{"datasets":[{"dataset":"d1","vars":{"指标":"金额","下限":5}},{"dataset":"d2","vars":{"指标":"金额"}}],
		"steps":[{"op":"filter","conditions":[{"field":"[[指标]]","op":"gt","value":"[[下限]]"}]},{"op":"derive","field":"[[指标]]翻倍","expr":"{[[指标]]} * 2"}]}`)
	if !ok || len(h.processed) != 1 {
		t.Fatalf("batch = %v", out)
	}
	if got := fmt.Sprint(h.processed[0].Rows[0]["金额翻倍"]); got != "20" {
		t.Fatalf("derived = %s", got)
	}
	if !strings.Contains(string(h.processed[0].Call), `"value":5`) {
		t.Fatalf("number placeholder lost its type: %s", h.processed[0].Call)
	}
	if text := fmt.Sprint(out["failed"]); !strings.Contains(text, "d2") || !strings.Contains(text, "下限") {
		t.Fatalf("failed = %s", text)
	}
}

// TestBatchRejectsOutOfScopeRule: 规则不适用的数据集单独退回，适用的照常保存；全部退回才算失败。
func TestBatchRejectsOutOfScopeRule(t *testing.T) {
	h := scopedDatasetsHandler()
	const steps = `"steps":[{"op":"sort","ruleRef":"L1","orderBy":[{"field":"月份"}]}]`
	out, ok := callProcess(h, `{"datasets":["d1","d2"],`+steps+`}`)
	if !ok || len(h.processed) != 1 || h.processed[0].Source != "d2" || !strings.Contains(fmt.Sprint(out["failed"]), "L1 不适用于 d1") {
		t.Fatalf("batch = %v", out)
	}
	if _, ok := callProcess(h, `{"datasets":["d1"],`+steps+`}`); ok {
		t.Fatal("a batch without any result must fail")
	}
	if _, ok := callProcess(h, `{"dataset":"d1","datasets":["d2"],`+steps+`}`); ok {
		t.Fatal("dataset and datasets are exclusive")
	}
}

// TestBatchResponseStaysWithinLimit: 返回过大时减少预览行数，完整结果仍保存。
func TestBatchResponseStaysWithinLimit(t *testing.T) {
	h := scopedDatasetsHandler()
	for i := range h.job.inputs {
		rows := make([]body, 0, 400)
		for n := range 400 {
			rows = append(rows, body{"月份": fmt.Sprintf("2026-%03d-%s", n, strings.Repeat("长", 80)), "金额": json.Number(fmt.Sprint(n))})
		}
		h.job.inputs[i].Rows = rows
	}
	out, ok := callProcess(h, `{"datasets":["d1","d2"],"limit":200,"steps":[{"op":"sort","orderBy":[{"field":"月份"}]}]}`)
	if !ok || encodedSize(out) > processBatchBytes || out["rowsNotice"] == nil || len(h.processed[1].Rows) != 400 {
		t.Fatalf("size = %d, notice = %v", encodedSize(out), out["rowsNotice"])
	}
}

// TestBatchKeepsApplicableRules: 一步写了整批的规则编号时，各数据集只标注适用的规则，核验范围不变。
func TestBatchKeepsApplicableRules(t *testing.T) {
	h := scopedDatasetsHandler()
	out, ok := callProcess(h, `{"datasets":["d1","d2"],"steps":[{"op":"sort","ruleRef":"L1、L2","orderBy":[{"field":"月份"}]}]}`)
	if !ok || out["failed"] != nil || len(h.processed) != 2 {
		t.Fatalf("batch = %v", out)
	}
	if a, b := h.processed[0].Steps[0].RuleRef, h.processed[1].Steps[0].RuleRef; a != "L2" || b != "L1、L2" {
		t.Fatalf("ruleRef = %q, %q", a, b)
	}
}
