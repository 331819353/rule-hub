package platform

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"rulehub/internal/engine"
)

// previewedUnit 模拟一次效果预览：过滤（含请求参数）、被替换的错误结果、按代次汇总，返回预览记录与单元配置。
func previewedUnit(t *testing.T) (previewHistoryRecord, json.RawMessage) {
	t.Helper()
	config := json.RawMessage(`{"name":"任务","analysisMarkdown":"写明任务数","datasets":[{"datasetId":"ds","tableId":"t"}],"agentLogicRules":[{"ruleId":"r","enabled":true,"instruction":"只保留 import"}]}`)
	h := newRuleConfigMCPHandler(replayJob("import", 1, 2, 2))
	h.job.fullRows = true
	for _, args := range []string{
		`{"dataset":"d1","name":"任务","steps":[{"op":"filter","ruleRef":"L1","conditions":[{"field":"OP","op":"eq","value":"{param:op}"}]}]}`,
		`{"dataset":"p1","name":"写错的汇总","steps":[{"op":"limit","count":1}]}`,
		`{"dataset":"p1","name":"各代次任务数","steps":[{"op":"aggregate","groupBy":["GEN"],"metrics":[{"op":"count","alias":"任务数"}]}]}`,
	} {
		if res := h.processDataset(json.RawMessage(args)); res.IsError {
			t.Fatal(res.StructuredContent)
		}
	}
	h.processed[1].SupersededBy = "p3" // 旧预览中被替换的结果
	report := topicConclusionReport{Title: "<strong>结论</strong>", Sections: []topicConclusionBlock{{Heading: "a"}}, ProcessedDatasets: h.processedSummaries(), ChainInputs: h.chainInputs(), Unverified: []string{"一项提示"}}
	raw, err := json.Marshal(body{"unitConclusion": report})
	if err != nil {
		t.Fatal(err)
	}
	var result body
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatal(err)
	}
	return previewHistoryRecord{Result: result, GeneratedAt: time.Now(), Meta: previewHistoryMeta{ChainDigest: chainDigest(config)}}, config
}

// replayJob 是重放用的输入：各代次的 import 任务各一行，另有一行 export。
func replayJob(op string, gens ...int) *unitAnalysisJob {
	in := conclusionDatasetInput{ID: "d1", Dataset: "ds", Name: "任务记录", Columns: []engine.Column{{Field: "OP", Type: "string"}, {Field: "GEN", Label: "生成代次", Type: "integer"}}, Rows: []body{{"OP": "export", "GEN": 9}}}
	for _, gen := range gens {
		in.Rows = append(in.Rows, body{"OP": "import", "GEN": gen})
	}
	return &unitAnalysisJob{ids: map[string]string{"ds": "d1"}, inputs: []conclusionDatasetInput{in}, params: []unitParameter{{Code: "op", Value: op}}}
}

// TestReleaseFromPreview 确认预览有结论与算子链路即可发布，未通过的核对只作提示；改名称、设计思路不影响，
// 改规则、没有结论或没有链路时说明需要重新编排。
func TestReleaseFromPreview(t *testing.T) {
	record, config := previewedUnit(t)
	state, chain := releaseFromPreview(record, config)
	if !state.Ready || chain == nil || state.Title != "结论" || len(state.Notes) != 1 || len(chain.Calls) != 2 || chain.Calls[1].ID != "p3" || chain.Inputs["d1"] != "ds" {
		t.Fatalf("%+v %+v", state, chain)
	}
	replace := func(old, new string) json.RawMessage {
		return json.RawMessage(strings.Replace(string(config), old, new, 1))
	}
	if state, _ := releaseFromPreview(record, replace("写明任务数", "换个写法")); !state.Ready {
		t.Fatal("design wording must not invalidate the chain")
	}
	if state, chain := releaseFromPreview(record, replace("只保留 import", "只保留 export")); state.Ready || chain != nil || !strings.Contains(state.Reason, "重新编排") {
		t.Fatalf("%+v", state)
	}
	if state, _ := releaseFromPreview(previewHistoryRecord{Result: body{"unitConclusion": nil}}, config); state.Ready || state.Reason == "" {
		t.Fatal("preview without a conclusion accepted")
	}
	record.Result["unitConclusion"].(map[string]any)["processedDatasets"] = nil
	if state, _ := releaseFromPreview(record, config); state.Ready {
		t.Fatal("preview without a chain accepted")
	}
}

// TestReplayPreviewChain 确认发布后按最新数据与当次参数重放：编号与上游关系不变，只有最终输出单独成节，数值登记为事实。
func TestReplayPreviewChain(t *testing.T) {
	record, config := previewedUnit(t)
	_, chain := releaseFromPreview(record, config)
	raw, err := json.Marshal(executionPackage{Chain: chain})
	var pack executionPackage
	if err != nil || json.Unmarshal(raw, &pack) != nil {
		t.Fatal(err)
	}
	processed, err := replayPreviewChain(replayJob("import", 3, 3, 4, 4, 4), pack.Chain)
	if err != nil || len(processed) != 2 || processed[1].ID != "p3" || len(processed[0].Rows) != 5 {
		t.Fatal(processed, err)
	}
	outputs, finals := replayedOutputs(processed)
	if len(outputs) != 2 || len(finals) != 1 || finals[0] != 1 || outputs[1].Table.Total != 2 || outputs[1].Dataset != "ds" {
		t.Fatal(outputs, finals)
	}
	facts := replayFacts("unit", "unit/p3", outputs[1])
	var found bool
	for _, f := range facts {
		found = found || f.Definition == "生成代次 4 · 任务数" && f.DisplayValue == "3"
		if !f.ValidDisplay() || !f.Complete || len(f.Evidence) == 0 {
			t.Fatalf("%+v", f)
		}
	}
	if !found {
		t.Fatalf("%+v", facts)
	}
	if processed, err = replayPreviewChain(replayJob("export", 3), pack.Chain); err != nil || len(processed[0].Rows) != 1 {
		t.Fatal("request parameter ignored on replay", err)
	}
}

// TestVersionConclusion 确认版本结论只含展示所需内容，并能识别版本是否由该次预览发布（数据库时间只有微秒精度）。
func TestVersionConclusion(t *testing.T) {
	record, config := previewedUnit(t)
	_, chain := releaseFromPreview(record, config)
	raw, err := json.Marshal(executionPackage{Chain: chain})
	if err != nil {
		t.Fatal(err)
	}
	if v := (&version{RulePackage: raw}); !releasedFromPreview(v, record.GeneratedAt.Truncate(time.Microsecond)) || releasedFromPreview(v, record.GeneratedAt.Add(time.Second)) {
		t.Fatal("a version must match only the preview it was released from")
	}
	if releasedFromPreview(&version{}, record.GeneratedAt) {
		t.Fatal("a version without a chain matches no preview")
	}
	view := versionConclusionView(record, true)
	shown, _ := view["conclusion"].(body)
	if view["exists"] != true || shown["title"] == nil || shown["sections"] == nil || shown["processedDatasets"] != nil || shown["chainInputs"] != nil {
		t.Fatalf("%+v", view)
	}
	if view := versionConclusionView(previewHistoryRecord{Result: body{}}, true); view["exists"] != false {
		t.Fatalf("%+v", view)
	}
}

// TestPublishedCalculation 确保旧预览即使总体显示通过，豁免掉全部计算也不能发布；合法的同规则跨数据集实现仍可用。
func TestPublishedCalculation(t *testing.T) {
	record, _ := previewedUnit(t)
	opt := &engine.RuleOptimization{LogicCards: []engine.RuleCard{{Title: "收入", Category: engine.CardCalculation}, {Title: "颜色", Category: engine.CardRender}}}
	config, err := json.Marshal(engine.Config{RuleOptimization: opt})
	if err != nil {
		t.Fatal(err)
	}
	record.Meta.ChainDigest = chainDigest(config)
	r := verificationReport{Rules: []ruleVerification{{RuleRef: "L1"}, {RuleRef: "L2"}}}
	report := record.Result["unitConclusion"].(map[string]any)
	report["verification"] = r
	if state, chain := releaseFromPreview(record, config); state.Ready || chain != nil || !strings.Contains(state.Reason, "收入") {
		t.Fatalf("未实现的计算进入了发布链路 %+v", state)
	}
	r.Rules[0].Implementations = []string{"p1"}
	if state, chain := releaseFromPreview(record, config); !state.Ready || chain == nil {
		t.Fatalf("误拦截可发布计算 %+v", state)
	}
	opt.Metrics = []engine.MetricDemand{{Name: "笔数", Basis: engine.MetricByField}}
	if reason := missingCalculation(opt, &r); !strings.Contains(reason, "笔数") {
		t.Fatal("漏掉直接依赖字段的指标")
	}
}
