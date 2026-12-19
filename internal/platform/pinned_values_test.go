package platform

import (
	"encoding/json"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// TestPinnedValues 规则没有写明、由本次数据得出的筛选值判为写死；写明的取值、统一参数与状态码不判。
func TestPinnedValues(t *testing.T) {
	const rule = "对达成率低于 90% 的区域按产品线拆解。"
	for name, c := range map[string]struct{ text, conditions, want string }{
		"对象写死":       {rule, `{"field":"区域","op":"eq","value":"华南"}`, "inner"},
		"表达式写死":      {rule, `{"expr":"{区域} == \"华南\""}`, "inner"},
		"规则写明对象":     {"只看华南和华北。", `{"field":"区域","op":"in","value":["华南","华北"]}`, ""},
		"最新月份写死":     {"以最新月份为本期。", `{"field":"月份","op":"in","value":["2026-11","2025-11"]}`, "dense_rank"},
		"规则写明年份":     {"统计 2026 年各月。", `{"field":"月份","op":"starts_with","value":"2026"}`, ""},
		"参数值写死":      {rule, `{"field":"月份","op":"eq","value":"2026-10"}`, "{param:period}"},
		"引用参数":       {rule, `{"field":"月份","op":"eq","value":"{param:period}"}`, ""},
		"状态码由业务说法换算": {"只统计已完成的订单。", `{"field":"状态","op":"eq","value":"DONE"}`, ""},
		"数值阈值":       {rule, `{"field":"达成率","op":"lt","value":90}`, ""},
	} {
		call := func(steps string) json.RawMessage { return json.RawMessage(`{"dataset":"d1","steps":[` + steps + `]}`) }
		h := &ruleConfigMCPHandler{ruleConfigShared: &ruleConfigShared{processed: []*processedDataset{
			{ID: "p1", Call: call(`{"op":"aggregate","groupBy":["区域"]}`)},
			{ID: "p2", Call: call(`{"op":"filter","ruleRef":"L1","conditions":[` + c.conditions + `]}`)},
			{ID: "p3", SupersededBy: "p2", Call: call(`{"op":"filter","ruleRef":"L1","conditions":[{"field":"区域","op":"eq","value":"旧"}]}`)},
		}}, job: &unitAnalysisJob{logic: []engine.AgentRule{{Instruction: c.text, Enabled: true}},
			params: []unitParameter{{Code: "period", Name: "统计月份", Value: "2026-10"}}}}
		got := h.pinnedIssues("")
		if c.want == "" && len(got) != 0 || c.want != "" && (len(got) == 0 || !strings.Contains(got[0].Message, c.want)) {
			t.Errorf("%s: %+v", name, got)
		}
	}
}
