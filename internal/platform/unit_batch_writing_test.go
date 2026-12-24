package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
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
func tablesIn(plans []unitGroupPlan) string {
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
	if i := slices.IndexFunc(plans, func(p unitGroupPlan) bool { return slices.Contains(p.Tables, "p5") }); i < 0 || !slices.Contains(plans[i].Tables, "p13") {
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

// TestHandOff: 加工通过后，提交即转入分批；加工未完成、表不多、时间不足或最后一次提交时按普通提交处理。
func TestHandOff(t *testing.T) {
	h := batchHandler(t, 13)
	offer, _ := verify(t, h, `{}`)["batchWriting"].(body)
	if offer == nil || offer["batches"] != 3 {
		t.Fatalf("verify should offer batches: %+v", offer)
	}
	out := okBody(t, callTool(t, h, "submit_unit_conclusion", offer["submit"]))
	if out["accepted"] != true || len(h.handedOver()) != 3 || h.acceptedReport() != nil {
		t.Fatalf("hand-off = %+v", out)
	}

	small := batchHandler(t, 12)
	if verify(t, small, `{}`)["batchWriting"] != nil {
		t.Fatal("twelve tables need no batches")
	}

	unfinished := newRuleConfigMCPHandler(variedJob(13))
	if res := callTool(t, unfinished, "submit_unit_conclusion", offer["submit"]); !res.IsError || unfinished.handedOver() != nil {
		t.Fatal("missing calculations must be sent back, not handed off")
	}

	late := batchHandler(t, 13)
	late.unitDeadline = time.Now().Add(time.Minute)
	if late.batchOffer() != nil {
		t.Fatal("no time for batches")
	}
	final := batchHandler(t, 13)
	if _, handled := final.handOff(context.Background(), json.RawMessage(`{"platformFinalSubmission":true}`)); handled {
		t.Fatal("a final submission is delivered as written")
	}
}

// TestBatchStage: 一批只看到本批的表与前面各批的摘要，不能加工；数字没有出处时只退回本批，次数用尽后保存并注明。
func TestBatchStage(t *testing.T) {
	h := batchHandler(t, 13)
	h.groupPlans = h.planBatches()
	first, second := h.batchView(h.groupPlans[0]), h.batchView(h.groupPlans[1])
	if res := callTool(t, first, "process_dataset", body{}); !res.IsError {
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

	last := h.batchFinalView()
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
		if stage.batched {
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
		order = append(order, fmt.Sprint(stage.group))
		if conclusionRelayFromContext(ctx) != nil {
			t.Error("a batch must not stream to the caller")
		}
		if stage.group == 2 {
			return nil, invalidPiOutput()
		}
		first := (stage.group-1)*batchTables + 1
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
		if stage.batched {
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
	h.groupPlans = h.planBatches()
	if got := tablesIn(h.groupPlans); got != "d1,d2,d3,d4,d5|d6,d7,d8,d9,d10|d11,d12,d13" {
		t.Fatalf("plans = %s", got)
	}
	datasets := okBody(t, h.batchView(h.groupPlans[2]).getUnitContext())["datasets"].([]body)
	if len(datasets) != 3 || datasets[0]["id"] != "d11" || len(datasets[0]["sampleRows"].([]body)) != 3 {
		t.Fatalf("datasets = %+v", datasets)
	}
	for _, ds := range okBody(t, h.batchFinalView().getUnitContext())["datasets"].([]body) {
		if ds["sampleRows"] != nil {
			t.Fatalf("the final stage reads findings, not rows: %+v", ds)
		}
	}
}
