package platform

import (
	"encoding/json"
	"testing"
)

// TestConclusionRefreshDefaultsToTrue 核对 refresh 的三种写法：省略与 true 都重新撰写，只有显式 false 沿用成品。
// 省略时 Refresh 保持为空，数据与图形卡片接口据此区分「没有填写」与「显式要求刷新」，普通调用不会被拒绝。
func TestConclusionRefreshDefaultsToTrue(t *testing.T) {
	for _, tc := range []struct {
		raw      string
		rewrite  bool
		explicit bool
	}{
		{`{"params":{}}`, true, false},
		{`{"params":{},"refresh":null}`, true, false},
		{`{"params":{},"refresh":true}`, true, true},
		{`{"params":{},"refresh":false}`, false, true},
	} {
		var q conclusionQuery
		if err := json.Unmarshal([]byte(tc.raw), &q); err != nil {
			t.Fatal(tc.raw, err)
		}
		if q.rewrite() != tc.rewrite || (q.Refresh != nil) != tc.explicit {
			t.Fatalf("%s: rewrite=%v explicit=%v", tc.raw, q.rewrite(), q.Refresh != nil)
		}
	}
}

// TestMCPCallPassesRefreshOnlyWhenGiven 公开 MCP 的调用项没有填写 refresh 时不下传，由结论接口按默认值处理；
// 填写了 false 必须原样下传，否则调用方无法要求沿用成品。
func TestMCPCallPassesRefreshOnlyWhenGiven(t *testing.T) {
	for raw, want := range map[string]any{
		`{"kind":"topic","code":"a","output":"conclusions"}`:                 nil,
		`{"kind":"topic","code":"a","output":"conclusions","refresh":false}`: false,
		`{"kind":"topic","code":"a","output":"conclusions","refresh":true}`:  true,
	} {
		var call mcpCall
		if err := json.Unmarshal([]byte(raw), &call); err != nil {
			t.Fatal(raw, err)
		}
		out, err := call.payload()
		if err != nil {
			t.Fatal(raw, err)
		}
		if got, ok := out["refresh"]; (want == nil) == ok || (ok && got != want) {
			t.Fatalf("%s: refresh=%v present=%v", raw, got, ok)
		}
	}
}
