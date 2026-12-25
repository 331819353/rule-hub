package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"rulehub/internal/design"
	"rulehub/internal/engine"
)

// batchJob 是 n 个数据集各有一条汇总规则、并已全部加工的单元。
func batchHandler(t *testing.T, n int) *ruleConfigMCPHandler {
	t.Helper()
	h := newRuleConfigMCPHandler(variedJob(n))
	h.numberMode = numberCheckEnforce
	for i := 1; i <= n; i++ {
		if out, ok := callProcess(h, monthly(fmt.Sprintf("d%d", i), fmt.Sprintf("L%d", i))); !ok {
			t.Fatalf("process d%d: %+v", i, out)
		}
	}
	return h
}

// draftOf 是一份只有一个板块的提交。
func draftOf(heading string, items ...string) body {
	return body{"title": heading, "sections": []body{{"heading": heading, "layout": "bullets", "items": items}}, "references": []body{}}
}

// tablesIn 按批列出结果表编号。
func tablesIn(plans []unitBatchPlan) string {
	var out []string
	for _, p := range plans {
		out = append(out, strings.Join(p.Tables, ","))
	}
	return strings.Join(out, "|")
}

// TestPlanBatches: 超过 12 张结果表才分批，每张表恰好出现一次，须比较的表同批，行数多的表减少每批张数。
func TestPlanBatches(t *testing.T) {
	if plans := batchHandler(t, 12).planBatches(); plans != nil {
		t.Fatalf("twelve tables fit one session: %+v", plans)
	}
	if got := tablesIn(batchHandler(t, 13).planBatches()); got != "p1,p2,p3,p4,p5|p6,p7,p8,p9,p10|p11,p12,p13" {
		t.Fatalf("plans = %s", got)
	}

	related := batchHandler(t, 13)
	related.job.optimization.LogicCards[4].Instruction = "与主题13表关联后汇总"
	plans := related.planBatches()
	if i := slices.IndexFunc(plans, func(p unitBatchPlan) bool { return slices.Contains(p.Tables, "p5") }); i < 0 || !slices.Contains(plans[i].Tables, "p13") {
		t.Fatalf("related tables were separated: %s", tablesIn(plans))
	}
	// 一条规则比较全部数据集时无法放在同一批，仍须照常分批。
	related.job.optimization.LogicCards[0].Instruction = "各数据集合计后统一排名"
	related.job.optimization.LogicCards[0].DatasetIDs = nil
	if len(related.planBatches()) < 2 {
		t.Fatal("a rule over every table must not disable batching")
	}

	wide := batchHandler(t, 13)
	for _, p := range wide.processed[:3] {
		p.Rows = slices.Repeat(p.Rows, batchWideRows)
	}
	if got := tablesIn(wide.planBatches()); got != "p1,p2|p3,p4,p5,p6|p7,p8,p9,p10,p11|p12,p13" {
		t.Fatalf("wide tables = %s", got)
	}

	// 没有加工的数据集按原始表计入；被继续加工的中间结果与被替换的结果不计入。
	raw := newRuleConfigMCPHandler(variedJob(6))
	if len(raw.resultTables()) != 6 {
		t.Fatalf("raw tables = %+v", raw.resultTables())
	}
	done := batchHandler(t, 6)
	done.processed[0].SupersededBy = "p2"
	if tables := done.resultTables(); slices.ContainsFunc(tables, func(b batchTable) bool { return b.id == "p1" }) {
		t.Fatalf("superseded table listed: %+v", tables)
	}
}

// TestWritingBatches: 表不多、批数过多或时间不足时由一个会话撰写；已发布的链路不受批数限制。
func TestWritingBatches(t *testing.T) {
	if got := len(batchHandler(t, 13).writingBatches()); got != 3 {
		t.Fatalf("batches = %d", got)
	}
	if batchHandler(t, 12).writingBatches() != nil {
		t.Fatal("twelve tables need no batches")
	}
	late := batchHandler(t, 13)
	late.unitDeadline = time.Now().Add(time.Minute)
	if late.writingBatches() != nil {
		t.Fatal("no time for batches")
	}
	many := batchHandler(t, batchesMost*batchTables+1)
	if many.writingBatches() != nil {
		t.Fatal("too many batches take longer than one session")
	}
	many.job.compiled = true
	if len(many.writingBatches()) <= batchesMost {
		t.Fatal("released chains keep every batch")
	}
}

// TestResultsAttached: 有加工设计且每张表的行都能附给撰写者时，表再多也由一个会话撰写；有长表或总量过大时仍分批。
func TestResultsAttached(t *testing.T) {
	small := batchHandler(t, 13)
	small.design = &design.Design{}
	for _, p := range small.processed {
		small.design.Outputs = append(small.design.Outputs, design.Output{From: recipeOf(p.Name)})
	}
	if len(small.resultTables()) != 13 || small.writingBatches() != nil {
		t.Fatalf("attached rows need no batches: %d tables", len(small.resultTables()))
	}
	rows := small.processed[0].Rows
	small.processed[0].Rows = slices.Repeat(rows, writingShortRows)
	if len(small.writingBatches()) < 2 {
		t.Fatal("a long table is not attached")
	}
	small.processed[0].Rows = rows
	for _, p := range small.processed {
		p.Rows = []map[string]any{{"说明": strings.Repeat("长", writingContextRunes/20)}}
	}
	if len(small.writingBatches()) < 2 {
		t.Fatal("results over the budget are not attached")
	}
}

// TestBatchStage: 一批只看到本批的表与前面各批的摘要，不能加工；数字没有出处时只退回本批，次数用尽后保存并注明。
func TestBatchStage(t *testing.T) {
	h := batchHandler(t, 13)
	h.batchPlans = h.planBatches()
	first, second := h.batchView(h.batchPlans[0]), h.batchView(h.batchPlans[1])
	if res := callTool(t, first, "run_processing_plan", body{}); !res.IsError {
		t.Fatal("a batch must not process data")
	}
	for _, tool := range first.tools() {
		if !compiledTool(tool.Name) {
			t.Fatalf("unexpected tool %s", tool.Name)
		}
	}
	okBody(t, callTool(t, first, "submit_unit_conclusion", draftOf("第一批", "主题1表 2026-02 合计 15")))

	ctx := okBody(t, second.getUnitContext())
	tables := ctx["processedDatasets"].([]body)
	if len(tables) != 5 || tables[0]["id"] != "p6" || len(tables[0]["rows"].([]body)) != 2 || len(ctx["datasets"].([]body)) != 0 || ctx["structureRequirement"] != nil {
		t.Fatalf("batch context = %+v", ctx)
	}
	earlier := ctx["stage"].(body)["earlierBatches"].([]body)
	if len(earlier) != 1 || !strings.Contains(earlier[0]["digest"].(string), "合计 15") {
		t.Fatalf("earlier = %+v", earlier)
	}

	wrong := draftOf("第二批", "主题6表 2026-02 合计 98765")
	for range numberGateMaxRejects {
		if res := callTool(t, second, "submit_unit_conclusion", wrong); !res.IsError {
			t.Fatal("an untraceable number must be sent back")
		}
	}
	okBody(t, callTool(t, second, "submit_unit_conclusion", wrong))
	if h.groupFinding(1).Verification.Status != verificationPassed || h.groupFinding(2).Verification.Status != verificationUnverified {
		t.Fatalf("findings = %+v", h.sortedFindings())
	}

	last := h.stageView(unitStageMerge)
	ctx = okBody(t, last.getUnitContext())
	findings := ctx["groupFindings"].([]body)
	if len(findings) != 2 || findings[0]["sections"] == nil || ctx["processedDatasets"].([]body)[0]["rows"] != nil || ctx["structureRequirement"] == nil {
		t.Fatalf("final context = %+v", ctx)
	}
	okBody(t, callTool(t, last, "query_dataset", body{"dataset": "p6"}))
	okBody(t, callTool(t, last, "get_group_findings", body{"group": 1}))
}

// TestRunBatchedWriting: 各批依次执行，失败的一批交给成稿补写；成稿失败时交付已保存的内容并注明。
func TestRunBatchedWriting(t *testing.T) {
	h := batchHandler(t, 13)
	plans := h.planBatches()
	finalFails := false
	var order []string
	run := func(ctx context.Context, stage *ruleConfigMCPHandler, label string, _ []string) (*topicConclusionReport, error) {
		if stage.stage == unitStageMerge {
			order = append(order, "final")
			if conclusionRelayFromContext(ctx) == nil {
				t.Error("the final stage streams to the caller")
			}
			if missing, _ := okBody(t, stage.getUnitContext())["missingGroups"].([]body); len(missing) != 1 || missing[0]["group"] != 2 {
				t.Errorf("missing = %+v", missing)
			}
			if finalFails {
				return nil, invalidPiOutput()
			}
			return &topicConclusionReport{Title: "完整"}, nil
		}
		order = append(order, fmt.Sprint(stage.batch))
		if conclusionRelayFromContext(ctx) != nil {
			t.Error("a batch must not stream to the caller")
		}
		if stage.batch == 2 {
			return nil, invalidPiOutput()
		}
		first := (stage.batch-1)*batchTables + 1
		okBody(t, callTool(t, stage, "submit_unit_conclusion", draftOf(label, fmt.Sprintf("主题%d表 2026-01 合计 %d", first, first))))
		return nil, nil
	}
	ctx := withConclusionRelay(context.Background(), stubRelay{})
	report, err := (&Server{}).runBatchedWriting(ctx, h.job, h, plans, run)
	if err != nil || report.Title != "完整" || strings.Join(order, ",") != "1,2,3,final" || h.job.joined {
		t.Fatalf("report = %+v err = %v order = %v", report, err, order)
	}

	finalFails = true
	report, err = (&Server{}).runBatchedWriting(ctx, h.job, h, plans, run)
	if err != nil || len(report.Sections) != 2 || !h.job.joined || h.job.isComplete() {
		t.Fatalf("joined = %+v err = %v", report, err)
	}
	if text := strings.Join(report.Unverified, "；"); !strings.Contains(text, batchJoinedNotice) || !strings.Contains(text, "「d6逐月」") {
		t.Fatalf("unverified = %s", text)
	}
}

// TestCompiledFinalFailure: 已发布的单元成稿失败时返回错误，由调用方改用核对过的指标表。
func TestCompiledFinalFailure(t *testing.T) {
	job := variedJob(13)
	job.compiled, job.orchestrating = true, false
	h := newRuleConfigMCPHandler(job)
	run := func(_ context.Context, stage *ruleConfigMCPHandler, label string, _ []string) (*topicConclusionReport, error) {
		if stage.stage == unitStageMerge {
			return nil, invalidPiOutput()
		}
		okBody(t, callTool(t, stage, "submit_unit_conclusion", draftOf(label, "已列出各表")))
		return nil, nil
	}
	report, err := (&Server{}).runBatchedWriting(t.Context(), job, h, h.planBatches(), run)
	if err == nil || report != nil || job.joined {
		t.Fatalf("report = %+v err = %v", report, err)
	}
}

// TestCompiledBatches: 已发布的算子链结果直接按表分批，批次上下文只含本批数据行。
func TestCompiledBatches(t *testing.T) {
	job := variedJob(13)
	job.compiled, job.orchestrating = true, false
	h := newRuleConfigMCPHandler(job)
	h.batchPlans = h.planBatches()
	if got := tablesIn(h.batchPlans); got != "d1,d2,d3,d4,d5|d6,d7,d8,d9,d10|d11,d12,d13" {
		t.Fatalf("plans = %s", got)
	}
	datasets := okBody(t, h.batchView(h.batchPlans[2]).getUnitContext())["datasets"].([]body)
	if len(datasets) != 3 || datasets[0]["id"] != "d11" || len(datasets[0]["sampleRows"].([]body)) != 3 {
		t.Fatalf("datasets = %+v", datasets)
	}
	for _, ds := range okBody(t, h.stageView(unitStageMerge).getUnitContext())["datasets"].([]body) {
		if ds["sampleRows"] != nil {
			t.Fatalf("the final stage reads findings, not rows: %+v", ds)
		}
	}
}

// variedJob 构造 n 个数据集、每个各有一条专属汇总规则的单元：字段名、规则都不同。
func variedJob(n int) *unitAnalysisJob {
	job := &unitAnalysisJob{title: "多主题分析", design: "## 概览\n逐个说明各数据集的合计。", orchestrating: true, fullRows: true, ids: map[string]string{}}
	opt := &engine.RuleOptimization{}
	for i := 1; i <= n; i++ {
		id, scope := fmt.Sprintf("d%d", i), fmt.Sprintf("s%d", i)
		job.ids[scope] = id
		job.inputs = append(job.inputs, conclusionDatasetInput{ID: id, Dataset: scope, Name: fmt.Sprintf("主题%d表", i),
			Columns: []engine.Column{{Field: "月份", Label: "月份", Type: "string"}, {Field: "金额", Label: "金额", Type: "decimal"}},
			Rows:    []body{{"月份": "2026-01", "金额": json.Number(fmt.Sprint(i))}, {"月份": "2026-02", "金额": json.Number(fmt.Sprint(i * 10))}, {"月份": "2026-02", "金额": json.Number("5")}}})
		opt.LogicCards = append(opt.LogicCards, engine.RuleCard{Title: fmt.Sprintf("规则%d", i), Category: engine.CardCalculation, Instruction: fmt.Sprintf("按月份汇总第 %d 类金额", i),
			RuleDatasetScope: engine.RuleDatasetScope{DatasetIDs: []string{scope}}})
	}
	job.optimization = opt
	return job
}

// monthly 是一次按月汇总，标注规则 ref。
func monthly(dataset, ref string) string {
	return fmt.Sprintf(`{"dataset":%q,"name":"%s逐月","steps":[{"op":"aggregate","ruleRef":%q,"groupBy":["月份"],"metrics":[{"alias":"合计","op":"sum","field":"金额"}]}]}`, dataset, dataset, ref)
}

// TestDatasetCountIsTraceable: 结论可以写明实际的数据集数量；数量不符，或同一数字用在别处时仍须有出处。
func TestDatasetCountIsTraceable(t *testing.T) {
	ledger := &numberLedger{datasets: 12}
	for text, want := range map[string]string{
		"共 12 个主题数据集": numberCheckPassed, "12个数据集均已计算": numberCheckPassed,
		"共 13 个数据集": numberCheckUnmatched, "12 个产品下降": numberCheckUnmatched, "12 万个数据集": numberCheckUnmatched,
	} {
		report := &topicConclusionReport{Title: text}
		if got := checkConclusionNumbers(report, ledger, numberCheckEnforce); got.Status != want {
			t.Errorf("%s: %s, want %s", text, got.Status, want)
		}
	}
}
