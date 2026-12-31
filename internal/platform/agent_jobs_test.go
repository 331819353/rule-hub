package platform

import (
	"bytes"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

// TestJobFailureLog 复现后台任务失败只留错误码、无法追查：日志须写明主题、操作、阶段与原因，且不含请求参数、凭据编号与令牌。
func TestJobFailureLog(t *testing.T) {
	job := &agentJob{id: "job_1", keyID: "key_private", topic: "topic_a", operation: "conclusion", serviceCode: "svc", version: 3, purpose: jobPurposeProduct,
		payload: []byte(`{"params":{"客户":"机密客户"}}`)}
	text := func(stage string, err error) string {
		var out bytes.Buffer
		slog.New(slog.NewTextHandler(&out, nil)).Warn("Agent job failed", jobFailureLog(job, stage, err, asProblem(err))...)
		return out.String()
	}
	upstream := text("load", issue(409, "CONFIGURATION_UNAVAILABLE", "接口返回错误：行维度为空，请重新打开表单查询!", "/config/dataScope"))
	for _, want := range []string{"topic=topic_a", "operation=conclusion", "serviceCode=svc", "serviceVersion=3", "purpose=" + jobPurposeProduct, "stage=load", "status=409", "行维度为空", "field=/config/dataScope"} {
		if !strings.Contains(upstream, want) {
			t.Errorf("缺少 %q：%s", want, upstream)
		}
	}
	internal := text("", fmt.Errorf("Get \"https://user:pa55@api.example.com/v1?token=abc123&客户=机密客户\": password=hunter2 Authorization: Bearer eyJhbGciOi.xyz: connection refused"))
	if !strings.Contains(internal, "connection refused") || !strings.Contains(internal, "api.example.com/v1") {
		t.Errorf("须保留失败原因：%s", internal)
	}
	for _, secret := range []string{"key_private", "机密客户", "pa55", "abc123", "hunter2", "eyJhbGciOi"} {
		if strings.Contains(upstream+internal, secret) {
			t.Errorf("日志不应出现 %q：%s", secret, internal)
		}
	}
}

// TestInputPresence 确认上游拒绝时的诊断只列入参名称，取值不出现。
func TestInputPresence(t *testing.T) {
	sent, blank := inputPresence(map[string]any{"/rowParamOrg": "机密组织", "/date": "", "/dims": []any{}})
	if got := fmt.Sprint(sent, blank); got != "[date dims rowParamOrg] [date dims]" {
		t.Fatal(got)
	}
}
