package platform

import (
	"context"
	"encoding/json"
	"math/big"
	"strings"
	"testing"
	"time"
)

// arbitrationTestTask builds a task with one dispute over 线上销售额: the
// conclusion says 180, the recompute 170.
func arbitrationTestTask(t *testing.T) *arbitrationTask {
	t.Helper()
	nums := extractNumbers("线上销售额 180 元", true)
	return &arbitrationTask{
		Title:  "渠道销售",
		Inputs: []conclusionDatasetInput{recomputeSalesInput()},
		Cases: []arbitrationCase{{
			ID: "R1", Location: "概况", Text: "线上销售额 180 元",
			ConclusionValue: "180", ConclusionReason: "含退款冲回",
			RecomputeValue: "170", RecomputeSQL: `SELECT SUM("金额") FROM d1 WHERE "渠道" = '线上'`,
			number: nums[0], recompute: mustRat(t, "170"),
		}},
	}
}

// mustRat parses a decimal for tests.
func mustRat(t *testing.T, s string) *big.Rat {
	t.Helper()
	r, ok := new(big.Rat).SetString(s)
	if !ok {
		t.Fatalf("bad number %q", s)
	}
	return r
}

// submitVerdicts calls submit_verdicts with the given entries.
func submitVerdicts(h *arbitrationMCPHandler, verdicts ...body) mcpToolResult {
	raw, _ := json.Marshal(body{"verdicts": verdicts})
	return h.call(context.Background(), "submit_verdicts", raw)
}

func TestArbitrationSubmitValidatesVerdicts(t *testing.T) {
	ctx := context.Background()
	h, err := newArbitrationMCPHandler(ctx, arbitrationTestTask(t))
	if err != nil {
		t.Fatal(err)
	}
	defer h.close()
	if res := h.call(ctx, "get_arbitration_context", nil); res.IsError {
		t.Fatalf("context: %+v", res)
	}
	reason := "L1 规定线上销售额按金额合计"
	cases := []struct {
		name    string
		verdict body
		want    string
	}{
		{"conclusion without SQL", body{"claim": "R1", "side": "conclusion", "reason": reason}, "须附上"},
		{"conclusion SQL disagrees", body{"claim": "R1", "side": "conclusion", "reason": reason, "sql": `SELECT SUM("金额") FROM d1 WHERE "渠道" = '线上'`}, "不符"},
		{"recompute SQL disagrees", body{"claim": "R1", "side": "recompute", "reason": reason, "sql": `SELECT SUM("金额") FROM d1`}, "与重算值"},
		{"short reason", body{"claim": "R1", "side": "recompute", "reason": "对"}, "reason"},
		{"unknown id", body{"claim": "R9", "side": "recompute", "reason": reason}, "缺少裁定"},
	}
	for _, c := range cases {
		res := submitVerdicts(h, c.verdict)
		if !res.IsError || !strings.Contains(res.StructuredContent.(body)["feedback"].(string), c.want) {
			t.Fatalf("%s: %+v", c.name, res.StructuredContent)
		}
		if h.accepted() != nil {
			t.Fatalf("%s: accepted", c.name)
		}
	}
	res := submitVerdicts(h, body{"claim": "r1", "side": "conclusion", "reason": reason + "，另含退款冲回 10 元",
		"sql": `SELECT SUM("金额") + 10 FROM d1 WHERE "渠道" = '线上'`})
	if res.IsError {
		t.Fatalf("valid verdict rejected: %+v", res.StructuredContent)
	}
	if v := h.accepted()["R1"]; v.Side != verdictConclusion || v.Value == nil || v.Shown != "180" {
		t.Fatalf("verdict = %+v", v)
	}
}

// fakeArbiter answers every case with side through the real handler,
// recording the tasks it saw.
func fakeArbiter(t *testing.T, side string, seen *[]*arbitrationTask) arbitrationRunner {
	return func(ctx context.Context, task *arbitrationTask, budget time.Duration) (map[string]arbitrationVerdict, error) {
		*seen = append(*seen, task)
		h, err := newArbitrationMCPHandler(ctx, task)
		if err != nil {
			return nil, err
		}
		defer h.close()
		var verdicts []body
		for _, c := range task.Cases {
			v := body{"claim": c.ID, "side": side, "reason": "L1 线上占比按金额口径计算"}
			if side == verdictConclusion {
				v["sql"] = `SELECT SUM("金额") + 10 FROM d1 WHERE "渠道" = '线上'`
			}
			verdicts = append(verdicts, v)
		}
		if res := submitVerdicts(h, verdicts...); res.IsError {
			t.Fatalf("fake arbiter rejected: %+v", res.StructuredContent)
		}
		return h.accepted(), nil
	}
}

func TestArbitrationUpholdsConclusion(t *testing.T) {
	runs := 0
	var seen []recomputeClaim
	var tasks []*arbitrationTask
	h := recomputeGateHandler(t, recomputeEnforce, fakeRecomputeAgent(t, &runs, &seen))
	h.arbitrationRun = fakeArbiter(t, verdictConclusion, &tasks)
	if res := submitSales(h, "180", "37.0", nil); !res.IsError {
		t.Fatal("expected a rejection")
	}
	res := submitSales(h, "180", "37.0", []body{{"claim": "R1", "reason": "L1 口径含退款冲回 10 元"}})
	if res.IsError {
		t.Fatalf("upheld conclusion rejected: %+v", res.StructuredContent)
	}
	rep := h.acceptedReport().Recompute
	if rep.Upheld != 1 || rep.Disputed != 0 || rep.Arbitrations != 1 || rep.Claims[0].Status != recomputeUpheld || rep.Claims[0].VerdictSQL == "" {
		t.Fatalf("report = %+v", rep)
	}
	if len(tasks) != 1 || len(tasks[0].Cases) != 1 || tasks[0].Cases[0].Text != "线上销售额 180 元，占比 37.0%" || tasks[0].Cases[0].ConclusionReason == "" {
		t.Fatalf("tasks = %+v", tasks)
	}
	// The same dispute is not arbitrated again.
	if res := submitSales(h, "180", "37.0", []body{{"claim": "R1", "reason": "L1 口径含退款冲回 10 元"}}); res.IsError || len(tasks) != 1 {
		t.Fatalf("resubmission: tasks=%d %+v", len(tasks), res.StructuredContent)
	}
}

func TestArbitrationForRecomputeSendsConclusionBack(t *testing.T) {
	runs := 0
	var seen []recomputeClaim
	var tasks []*arbitrationTask
	h := recomputeGateHandler(t, recomputeEnforce, fakeRecomputeAgent(t, &runs, &seen))
	h.arbitrationRun = fakeArbiter(t, verdictRecompute, &tasks)
	submitSales(h, "180", "37.0", nil)
	res := submitSales(h, "180", "37.0", []body{{"claim": "R1", "reason": "L1 口径含退款冲回 10 元"}})
	if !res.IsError {
		t.Fatal("a dispute overruled by arbitration was accepted")
	}
	feedback := res.StructuredContent.(body)["feedback"].(string)
	if !strings.Contains(feedback, "仲裁裁定重算一方正确") || !strings.Contains(feedback, "L1 线上占比") {
		t.Fatalf("feedback = %s", feedback)
	}
	// The corrected figure passes; arbitration is not run again.
	if res := submitSales(h, "170", "37.0", nil); res.IsError {
		t.Fatalf("corrected conclusion rejected: %+v", res.StructuredContent)
	}
	if rep := h.acceptedReport().Recompute; rep.Status != recomputePassed || rep.Arbitrations != 1 || len(tasks) != 1 {
		t.Fatalf("report = %+v", rep)
	}
}

func TestArbitrationMissingRunnerKeepsDispute(t *testing.T) {
	runs := 0
	var seen []recomputeClaim
	h := recomputeGateHandler(t, recomputeEnforce, fakeRecomputeAgent(t, &runs, &seen))
	submitSales(h, "180", "37.0", nil)
	if res := submitSales(h, "180", "37.0", []body{{"claim": "R1", "reason": "L1 口径含退款冲回 10 元"}}); res.IsError {
		t.Fatalf("rejected: %+v", res.StructuredContent)
	}
	rep := h.acceptedReport().Recompute
	if rep.Status != recomputeDisputed || !strings.Contains(strings.Join(rep.Notes, ";"), "未配置仲裁服务") {
		t.Fatalf("report = %+v", rep)
	}
}

func TestRecomputeFollowsArbitrationRulingsForRemainingFigures(t *testing.T) {
	// The recompute misreads the rule for both figures. The main agent
	// disputes only R1; arbitration upholds the conclusion, and R2 — the same
	// misreading — is recomputed once more following the ruling instead of
	// staying mismatched.
	var tasks []*recomputeTask
	run := func(ctx context.Context, task *recomputeTask, budget time.Duration) (map[string]recomputeAnswer, error) {
		tasks = append(tasks, task)
		out := map[string]recomputeAnswer{}
		for _, c := range task.Claims {
			wrong, right := "170", "180"
			if strings.Contains(c.Masked, "占比 【"+c.ID+"】") {
				wrong, right = "30", "37"
			}
			v := wrong
			if len(task.Rulings) > 0 {
				v = right
			}
			out[c.ID] = recomputeAnswer{Value: mustRat(t, v), SQL: "SELECT " + v}
		}
		return out, nil
	}
	var arbitrations []*arbitrationTask
	h := recomputeGateHandler(t, recomputeEnforce, run)
	h.arbitrationRun = fakeArbiter(t, verdictConclusion, &arbitrations)
	if res := submitSales(h, "180", "37.0", nil); !res.IsError {
		t.Fatal("expected a rejection")
	}
	if res := submitSales(h, "180", "37.0", []body{{"claim": "R1", "reason": "L1 口径含退款冲回 10 元"}}); res.IsError {
		t.Fatalf("rejected: %+v", res.StructuredContent)
	}
	rep := h.acceptedReport().Recompute
	if len(tasks) != 2 || len(tasks[1].Claims) != 1 || tasks[1].Claims[0].ID != "R2" || len(tasks[1].Rulings) != 1 {
		t.Fatalf("recompute tasks = %+v", tasks)
	}
	if rep.Status != recomputePassed && rep.Status != recomputePartial || rep.Upheld != 1 || rep.Matched != 1 || rep.Mismatched != 0 {
		t.Fatalf("report = %+v", rep)
	}
}

func TestFinalSubmissionArbitratesUndisputedMismatches(t *testing.T) {
	// The recompute misreads the rule; the agent's last submission keeps its
	// figure without a dispute. Instead of standing as an unexamined
	// mismatch, it is arbitrated — and upheld here.
	runs := 0
	var seen []recomputeClaim
	var tasks []*arbitrationTask
	h := recomputeGateHandler(t, recomputeEnforce, fakeRecomputeAgent(t, &runs, &seen))
	h.arbitrationRun = fakeArbiter(t, verdictConclusion, &tasks)
	args := body{
		"title":                   "渠道销售结论",
		"sections":                []body{{"heading": "概况", "layout": "bullets", "items": []string{"线上销售额 180 元，占比 37.0%"}}},
		"references":              []body{{"dataset": "d1", "row": 1}},
		"platformFinalSubmission": true,
	}
	raw, _ := json.Marshal(args)
	if res := h.call(context.Background(), "submit_unit_conclusion", raw); res.IsError {
		t.Fatalf("final submission rejected: %+v", res.StructuredContent)
	}
	rep := h.acceptedReport().Recompute
	if len(tasks) != 1 || rep.Upheld == 0 || rep.Arbitrations != 1 || !strings.Contains(tasks[0].Cases[0].ConclusionReason, "未对该差异提出说明") {
		t.Fatalf("tasks=%d report=%+v", len(tasks), rep)
	}
}
