package platform

import (
	"context"
	"errors"
	"testing"

	"rulehub/internal/engine"
)

// Source, configuration, script and Pi failures stay with one dataset; access,
// request and platform failures, and a cancelled request, still fail the call.
func TestDegradableDatasetErrorsAreConfinedToOneDataset(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"interface timeout", issue(504, "SOURCE_TIMEOUT", "读取结果表超时", ""), true},
		{"interface unreachable", issue(503, "SOURCE_UNAVAILABLE", "无法读取结果", ""), true},
		{"stale registration", issue(409, "CONFIGURATION_UNAVAILABLE", "接口返回结构不符", "/config/dataScope"), true},
		{"compiler rejection", badConfig("/config/agentLogicRules/0/instruction", "字段须对应数值列"), true},
		{"legacy release", republishRequired(), true},
		{"engine timeout", &engine.Error{Code: "SOURCE_TIMEOUT", Message: "结果表查询超时"}, true},
		{"unreadable table", issue(404, "RESOURCE_NOT_FOUND", "当前连接无法读取所选结果表", "/table"), true},
		{"pi unavailable", issue(503, "PI_UNAVAILABLE", "Pi 暂不可用", ""), true},
		{"missing resource", missing(), false},
		{"forbidden", denied(), false},
		{"bad parameters", issue(400, "INVALID_PARAMETERS", "参数无效", "params"), false},
		{"platform fault", errors.New("connection reset"), false},
		{"caller left", context.Canceled, false},
	} {
		if got := degradableDatasetError(ctx, tc.err); got != tc.want {
			t.Errorf("%s: degradable = %v, want %v", tc.name, got, tc.want)
		}
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if degradableDatasetError(cancelled, issue(504, "SOURCE_TIMEOUT", "读取结果表超时", "")) {
		t.Error("a cancelled request must not be degraded")
	}
	failure := newDatasetFailure("orders", "订单接口", issue(504, "SOURCE_TIMEOUT", "读取结果表超时", ""))
	if failure.Code != "SOURCE_TIMEOUT" || failure.note() != "数据集「订单接口」本次未能参与结论：读取结果表超时" {
		t.Fatalf("unexpected failure record: %+v", failure)
	}
}
