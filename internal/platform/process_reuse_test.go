package platform

import (
	"encoding/json"
	"rulehub/internal/engine"
	"sync"
	"testing"
)

// TestProcessReuseConcurrent 验证同一快照同一组的并发重送只有一个标识，每个调用仍能取到结果。
// 更换规则归属和过滤条件不共享结果；更换别名只复用前缀，不能污染原列和血缘。
func TestProcessReuseConcurrent(t *testing.T) {
	h := chainHandler(t)
	h.job.orchestrating = true
	call := func(rule, name, filter string) json.RawMessage {
		return json.RawMessage(`{"dataset":"d1","steps":[` + filter + `{"op":"aggregate","ruleRef":"` + rule + `","groupBy":["区域"],"metrics":[{"op":"sum","field":"收入","alias":"` + name + `"}]}]}`)
	}
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			if h.processDataset(call("L1", "甲", "")).IsError {
				t.Error("并发请求失败")
			}
		})
	}
	wg.Wait()
	if len(h.processed) != 1 || h.reuse.callsReused() != 15 {
		t.Fatalf("results=%d hits=%d", len(h.processed), h.reuse.callsReused())
	}
	if h.processDataset(call("L2", "乙", "")).IsError || h.processDataset(call("L2", "甲", `{"op":"filter","conditions":[{"field":"收入","op":"gt","value":10}]},`)).IsError {
		t.Fatal("合法的不同步骤被拦截")
	}
	if len(h.processed) != 3 || h.reuse.aggregatesReused() != 1 || h.processed[1].Rows[0]["乙"] != "89" || h.processed[0].Rows[0]["乙"] != nil || h.processed[2].Rows[0]["甲"] != "80" || len(h.processed[1].Lineage[0]) != 2 {
		t.Fatal("复用范围、列名或血缘错误")
	}
	// 改变源快照后由新处理器独立计算。
	other := chainHandler(t)
	other.job.orchestrating = true
	other.job.inputs[0].Rows[0]["收入"] = "2"
	if other.processDataset(call("L1", "甲", "")).IsError || other.processed[0].Rows[0]["甲"] != "11" || other.reuse.callsReused() != 0 {
		t.Fatal("跨任务复用")
	}
}

// TestRegisteredUnits 从登记投影到聚合、派生、核对、历史记录，检验相反换算方向与已是目标单位的情况。
func TestRegisteredUnits(t *testing.T) {
	h := chainHandler(t)
	src := &h.job.inputs[0]
	src.Columns[1].FieldID = "a"
	src.Columns = assetColumns(src.Columns, &businessAsset{assetSpec: assetSpec{Fields: []assetField{{ID: "a", Unit: "万元"}, {ID: "other", Unit: "吨"}}}})
	if src.Columns[1].Unit != "万元" || src.Columns[2].Unit != "" {
		t.Fatal("授权投影单位错位")
	}
	const group = `{"op":"aggregate","groupBy":["区域"],"metrics":[{"op":"sum","field":"收入","alias":"收入合计"}]}`
	const wrong = `{"dataset":"d1","steps":[` + group + `,{"op":"derive","field":"收入（万元）","expr":"round({收入合计}/10000,2)"}]}`
	if !h.processDataset(json.RawMessage(wrong)).IsError || len(h.processed) != 0 {
		t.Fatal("已是万元仍除以一万")
	}
	const ok = `{"dataset":"d1","steps":[` + group + `,{"op":"derive","field":"收入（元）","expr":"round({收入合计}*10000,2)"}]}`
	if r := h.processDataset(json.RawMessage(ok)); r.IsError {
		t.Fatal(r.Content)
	}
	result := h.processed[0]
	if result.Columns[1].Unit != "万元" || result.Columns[2].Unit != "元" || result.Rows[0]["收入（元）"] != "890000" {
		t.Fatalf("转换失败 %+v", result)
	}
	a := engine.RuleAssertion{Kind: engine.AssertionTotal, Metric: "sum", SourceField: "收入", ResultField: "收入（元）"}
	if check := evaluateAssertion(a, *src, result); check.Status != assertionPassed {
		t.Fatal(check)
	}
	saved := result.summary(3)
	saved.Steps[1].Detail = body{"expr": "round({收入合计}/10000,2)", "field": "收入（万元）"}
	report := &topicConclusionReport{ProcessedDatasets: []processedDatasetSummary{saved}, ChainInputs: map[string]string{"d1": "x"}}
	if savedUnitIssue(report, map[string]optimizationDataset{"x": {Fields: []optimizationField{{Field: "收入", Unit: "万元"}}}}) == "" {
		t.Fatal("历史错误未拦截")
	}
}
