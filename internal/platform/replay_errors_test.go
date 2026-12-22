package platform

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// TestReplayFailureLocatesStep 核对重放失败写明结果集、步骤、操作与缺失字段，不把给智能体的英文说明带到页面。
func TestReplayFailureLocatesStep(t *testing.T) {
	input := conclusionDatasetInput{ID: "d1", Name: "经营明细", Columns: []engine.Column{{Field: "entity", Label: "产业", Type: "string"}}, Rows: []body{{"entity": "A"}}}
	args := mcpProcessDatasetArgs{Dataset: "d1", Name: "产业排名", Steps: []mcpProcessStep{
		{Op: "limit", Count: 5}, {Op: "select", Fields: []string{"amount"}},
	}}
	_, err := executeProcessPlan("p1", input, args, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "fields available at this step") {
		t.Fatalf("agent feedback lost: %v", err)
	}
	got := replayFailure(1, args, input.Name, err).Error()
	for _, want := range []string{"第 2 个结果集「产业排名」", "来自「经营明细」", "第 2 步「选取字段」", "数据中没有字段「amount」", "重新编排并发布"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q missing in %q", want, got)
		}
	}
	if strings.Contains(got, "unknown") || strings.Contains(got, "step ") {
		t.Errorf("untranslated: %q", got)
	}
}

// TestReplayReason 核对常见执行错误的业务说明；没有列出的错误保留原文。
func TestReplayReason(t *testing.T) {
	for message, want := range map[string]string{
		`unknown key field "code" in d2`:                                 "被关联的数据中没有字段「code」",
		`expr: unknown field {amount}`:                                   "数据中没有字段「{amount}」",
		`pivot field "m" has more than 40 distinct values; filter first`: "行转列字段「m」的不同取值超过 40 个，请先筛选",
		"「x」有重复":                                                         "「x」有重复",
	} {
		if got := replayReason(errors.New(message)); got != want {
			t.Errorf("%q: got %q", message, got)
		}
	}
}

// TestUnitErrorCarriesTitle 核对失败带上单元标题，且不改动原错误。
func TestUnitErrorCarriesTitle(t *testing.T) {
	source := blockedPlan("x")
	got := unitError(source, section{Code: "a", Title: "经营概览"})
	if got.Details["sectionTitle"] != "经营概览" || got.Details["sectionCode"] != "a" || got.Message != "x" {
		t.Fatalf("%+v", got)
	}
	if asProblem(source).Details["sectionTitle"] != nil {
		t.Fatal("source error changed")
	}
}

// TestChainRunErrorExplainsAgentFailure 核对执行记录写明智能体失败的原因，而不是「分析结果暂未生成」。
func TestChainRunErrorExplainsAgentFailure(t *testing.T) {
	if got := chainRunError(piResponseFailure(http.StatusBadGateway, "", "model_stopped")); !strings.Contains(got, "模型请求中途中断") {
		t.Fatal(got)
	}
	if got := chainRunError(piResponseFailure(http.StatusBadGateway, "", "")); !strings.Contains(got, "模型运行失败") {
		t.Fatal(got)
	}
}

// TestNamedMismatch 核对字段名只对有读取权限的后台用户显示。
func TestNamedMismatch(t *testing.T) {
	table := engine.Table{ID: "t", Fields: []engine.Field{{ID: "f1", ColumnName: "amt", Type: "decimal"}}}
	cause := &apiRowMismatch{row: 3, reason: "字段值与登记类型不符", column: "amt"}
	mapped := resultSourceError(context.Background(), cause)
	if got := asProblem(namedMismatch(&request{apiKeyID: "k"}, table, cause, mapped)).Message; strings.Contains(got, "amt") || !strings.Contains(got, "第 3 条") {
		t.Fatal(got)
	}
}

// TestInternalCauseStaysInLog 核对内部错误只进入日志字段，返回内容中没有原始错误。
func TestInternalCauseStaysInLog(t *testing.T) {
	p := unitError(errors.New("password=secret"), section{Code: "a", Title: "单元"})
	raw, err := json.Marshal(p)
	if err != nil || p.cause == nil || strings.Contains(string(raw), "secret") {
		t.Fatal(string(raw), p.cause, err)
	}
}
