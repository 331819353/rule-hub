package platform

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"rulehub/internal/engine"
)

// keyedJob 模拟截图中的单元：d1 按 key 列出产业，d2 为多组织趋势接口，同一产业在不同组织下各有一行。
func keyedJob(t *testing.T, declared []string, rows ...body) *unitAnalysisJob {
	t.Helper()
	job := &unitAnalysisJob{fullRows: true, ids: map[string]string{"plan": "d1", "trend": "d2"}}
	str := func(f string) engine.Column {
		return engine.Column{FieldID: "f_" + f, Field: f, Label: f, Type: "string"}
	}
	job.inputs = append(job.inputs, conclusionDatasetInput{ID: "d1", Dataset: "plan", Name: "计划", Columns: []engine.Column{str("key")}, Rows: []body{{"key": "A"}, {"key": "B"}}})
	if err := job.lockKey(nil, engine.Table{NonUniqueSortKey: true}); err != nil {
		t.Fatal(err)
	}
	job.inputs = append(job.inputs, conclusionDatasetInput{ID: "d2", Dataset: "trend", Name: "趋势",
		Columns: []engine.Column{str("entity"), str("entity_name"), str("org"), str("period"), {FieldID: "f_profit", Field: "profit", Label: "利润", Type: "decimal"}}, Rows: rows})
	if err := job.lockKey(declared, engine.Table{NonUniqueSortKey: true}); err != nil {
		t.Fatal(err)
	}
	return job
}

func trendRow(entity, org, period, profit string) body {
	return body{"entity": entity, "entity_name": "名" + entity, "org": org, "period": period, "profit": profit}
}

// TestLockDatasetKey 确认唯一键的取得顺序：作者指定、数据库主键、全部维度；当前只有一个组织时组织仍属于键。
func TestLockDatasetKey(t *testing.T) {
	job := keyedJob(t, nil, trendRow("A", "O1", "2026-11", "1"), trendRow("B", "O1", "2026-11", "2"))
	if k := job.inputs[1].key; k.Source != keyInferred || strings.Join(k.Fields, ",") != "entity,org,period" {
		t.Fatalf("%+v", k)
	}
	in := job.inputs[1]
	if k, err := lockDatasetKey(in, nil, engine.Table{SortKeyFieldIDs: []string{"f_entity"}}); err != nil || k.Source != keyDatabase || len(k.Fields) != 1 {
		t.Fatal(k, err)
	}
	if k, err := lockDatasetKey(in, []string{"f_entity"}, engine.Table{}); err != nil || k.Source != keyDeclared {
		t.Fatal(k, err)
	}
	in.Rows = append(in.Rows, trendRow("A", "O2", "2026-11", "3"))
	if _, err := lockDatasetKey(in, []string{"f_entity"}, engine.Table{}); err == nil || !strings.Contains(err.Error(), "可用来区分的字段：org") {
		t.Fatal(err)
	}
	if _, err := lockDatasetKey(in, []string{"f_gone"}, engine.Table{}); err == nil {
		t.Fatal("unknown key field accepted")
	}
	in.Rows = append(in.Rows, in.Rows[0])
	if k, err := lockDatasetKey(in, nil, engine.Table{}); err != nil || k.Source != keyNone {
		t.Fatal(k, err)
	}
}

// TestJoinRequiresLockedKey 确认编排时按锁定的键检查关联，当次数据碰巧不重复也不放行；补足键的各种写法可以通过。
func TestJoinRequiresLockedKey(t *testing.T) {
	const join = `{"op":"join","with":"p1","on":[{"left":"key","right":"entity"}],"fields":["profit"]}`
	cases := []struct{ name, steps, reject string }{
		{"无关步骤", `{"op":"sort","orderBy":[{"field":"entity"}]}`, "org"},
		{"只固定组织", `{"op":"filter","conditions":[{"field":"org","op":"eq","value":"O1"}]}`, "period"},
		{"任一条件", `{"op":"filter","match":"any","conditions":[{"field":"org","op":"eq","value":"O1"},{"field":"period","op":"eq","value":"2026-11"}]}`, "org"},
		{"固定组织与期间", `{"op":"filter","conditions":[{"field":"org","op":"eq","value":"O1"},{"field":"period","op":"eq","value":"2026-11"}]}`, ""},
		{"组织与最新一期", `{"op":"filter","conditions":[{"field":"org","op":"eq","value":"O1"}]},{"op":"window","orderBy":[{"field":"period","direction":"desc"}],"windows":[{"alias":"r","fn":"dense_rank"}]},{"op":"filter","conditions":[{"field":"r","op":"eq","value":1}]}`, ""},
		{"每个产业取一行", `{"op":"window","partitionBy":["entity"],"orderBy":[{"field":"period"}],"windows":[{"alias":"r","fn":"row_number"}]},{"op":"filter","conditions":[{"field":"r","op":"eq","value":1}]}`, ""},
		{"先汇总", `{"op":"aggregate","groupBy":["entity"],"metrics":[{"op":"sum","field":"profit","alias":"profit"}]}`, ""},
		{"删去键字段", `{"op":"select","fields":["entity","profit"]}`, "没有可用的唯一键"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newRuleConfigMCPHandler(keyedJob(t, nil, trendRow("A", "O1", "2026-11", "1"), trendRow("B", "O1", "2026-11", "2")))
			if res := h.call(t.Context(), "process_dataset", json.RawMessage(`{"dataset":"d2","steps":[`+tc.steps+`]}`)); res.IsError {
				t.Fatal(res.StructuredContent)
			}
			res := h.call(t.Context(), "process_dataset", json.RawMessage(`{"dataset":"d1","steps":[`+join+`]}`))
			raw, _ := json.Marshal(res.StructuredContent)
			if res.IsError != (tc.reject != "") || !strings.Contains(string(raw), tc.reject) {
				t.Fatalf("%v %s", res.IsError, raw)
			}
		})
	}
	// 同环比同样须包含唯一键。
	h := newRuleConfigMCPHandler(keyedJob(t, nil, trendRow("A", "O1", "2026-10", "1"), trendRow("A", "O1", "2026-11", "2")))
	for partition, ok := range map[string]bool{`["entity"]`: false, `["entity","org"]`: true} {
		res := h.call(t.Context(), "process_dataset", json.RawMessage(`{"dataset":"d2","steps":[{"op":"compare_period","period":"period","mode":"mom","partitionBy":`+partition+`,"fields":["profit"]}]}`))
		if res.IsError == ok {
			t.Fatal(partition, res.StructuredContent)
		}
	}
}

// TestReplayJoinAfterNewRows 确认发布后的链路随新增数据更新：新对象带入，重复但取值相同的行合并，用不到的重复键不影响，取值冲突时说明原因。
func TestReplayJoinAfterNewRows(t *testing.T) {
	chain := &previewChain{Format: previewChainFormat, Calls: []previewCall{{ID: "p1", Args: json.RawMessage(`{"dataset":"d1","steps":[{"op":"join","with":"d2","on":[{"left":"key","right":"entity"}],"fields":["profit"]}]}`)}}}
	replay := func(rows ...body) ([]*processedDataset, error) {
		job := keyedJob(t, nil, rows...)
		for i := range job.inputs {
			job.inputs[i].keys = keyTracker{} // 正式调用不重新锁定，只核对当次数据。
		}
		return replayPreviewChain(job, chain)
	}
	a := trendRow("A", "O1", "2026-11", "1")
	out, err := replay(a, trendRow("B", "O1", "2026-11", "2"))
	if err != nil || out[0].Rows[1]["profit"] != "2" {
		t.Fatal(out, err)
	}
	out, err = replay(a, trendRow("A", "O2", "2026-11", "1.0"), trendRow("C", "O1", "2026-11", "5"), trendRow("C", "O2", "2026-11", "6"))
	if err != nil || len(out[0].Rows) != 2 || out[0].Rows[0]["profit"] != "1" || len(out[0].JoinedLineage[0]["d2"]) != 2 {
		t.Fatal(out, err)
	}
	if _, err = replay(a, trendRow("A", "O2", "2026-11", "9")); err == nil || !strings.Contains(err.Error(), "趋势") || !strings.Contains(err.Error(), "可用来区分的字段：org") {
		t.Fatal(err)
	}
}

// TestChainKeysFrozen 确认锁定的键随链路封存，锁定之前生成的含关联预览须重新编排。
func TestChainKeysFrozen(t *testing.T) {
	h := newRuleConfigMCPHandler(keyedJob(t, []string{"f_entity"}, trendRow("A", "O1", "2026-11", "1")))
	if res := h.call(t.Context(), "process_dataset", json.RawMessage(`{"dataset":"d1","steps":[{"op":"join","with":"d2","on":[{"left":"key","right":"entity"}],"fields":["profit"]}]}`)); res.IsError {
		t.Fatal(res.StructuredContent)
	}
	report := topicConclusionReport{ProcessedDatasets: h.processedSummaries(), ChainInputs: h.chainInputs(), ChainKeys: h.chainKeys()}
	if chain := freezePreviewChain(report, time.Now()); chain == nil || chain.Keys["d2"].Source != keyDeclared || chainKeyIssue(&report) != "" {
		t.Fatalf("%+v", chain)
	}
	report.ChainKeys = nil
	if chainKeyIssue(&report) == "" {
		t.Fatal("preview without locked keys accepted")
	}
}
