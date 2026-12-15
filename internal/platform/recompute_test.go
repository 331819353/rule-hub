package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"strings"
	"testing"
	"time"

	"rulehub/internal/engine"
)

// recomputeSalesInput is a small sales dataset: 线上 170, 线下 290, total 460.
func recomputeSalesInput() conclusionDatasetInput {
	return conclusionDatasetInput{
		ID:      "d1",
		Dataset: "sales",
		Name:    "销售明细",
		Columns: []engine.Column{
			{Field: "渠道", Label: "渠道", Type: "string"},
			{Field: "金额", Label: "金额", Type: "decimal"},
			{Field: "门店编码", Label: "门店编码", Type: "string"},
		},
		Rows: []body{
			{"渠道": "线上", "金额": json.Number("100.5"), "门店编码": "0012"},
			{"渠道": "线上", "金额": "69.5", "门店编码": "0013"},
			{"渠道": "线下", "金额": json.Number("290"), "门店编码": "0101"},
		},
	}
}

// TestEmbeddedSQLRetired 保证旧环境变量、重算与仲裁入口均无法开启临时数据库。
func TestEmbeddedSQLRetired(t *testing.T) {
	s := &Server{}
	if s.ConfigureRecompute("enforce") == nil || s.ConfigureRecompute("audit") == nil || s.ConfigureRecompute("") != nil {
		t.Fatal("invalid legacy configuration accepted")
	}
	if _, err := newRecomputeMCPHandler(t.Context(), &recomputeTask{}); !errors.Is(err, errEmbeddedSQLRetired) {
		t.Fatal(err)
	}
	if _, err := newArbitrationMCPHandler(t.Context(), &arbitrationTask{}); !errors.Is(err, errEmbeddedSQLRetired) {
		t.Fatal(err)
	}
}

// salesEvidence 用 Go 从现有单测的销售输入计算已知证据。只测试旧报告的核对逻辑，
// 证据编号不解析为 SQL，不连接数据库，也不在部署构建中提供该实现。
func salesEvidence(inputs []conclusionDatasetInput) *recomputeDB {
	return &recomputeDB{scalar: func(_ context.Context, id, _ string) (*big.Rat, error) {
		online, total := new(big.Rat), new(big.Rat)
		for _, row := range inputs[0].Rows {
			amount, ok := new(big.Rat).SetString(fmt.Sprint(row["金额"]))
			if !ok {
				return nil, errors.New("invalid amount")
			}
			total.Add(total, amount)
			if row["渠道"] == "线上" {
				online.Add(online, amount)
			}
		}
		switch id {
		case "count":
			return big.NewRat(int64(len(inputs[0].Rows)), 1), nil
		case "total":
			return total, nil
		case "online":
			return online, nil
		case "adjusted":
			return online.Add(online, big.NewRat(10, 1)), nil
		case "share":
			return online.Quo(online.Mul(online, big.NewRat(100, 1)), total), nil
		default:
			return nil, errors.New("证据未唯一匹配")
		}
	}}
}

func TestExtractRecomputeClaimsMasksFiguresAndSkipsThresholds(t *testing.T) {
	report := &topicConclusionReport{Title: "2026年11月销售", Sections: []topicConclusionBlock{
		{Heading: "概况", Layout: "bullets", Items: []string{
			`线上销售额 <strong>170</strong> 元，占比 37.0%，低于 40% 的目标线`,
		}},
		{Heading: "明细", Layout: "table", Columns: []string{"渠道", "金额"}, Rows: [][]string{{"线下", "290"}}},
	}}
	ledger := &numberLedger{}
	ledger.addText("占比低于40%时预警", ledgerRule, "规则")
	st := &recomputeState{}
	claims, figures := extractRecomputeClaims(report, ledger, nil, st.recomputeID)
	if len(claims) != 3 || figures != 3 {
		t.Fatalf("claims = %+v (figures %d)", claims, figures)
	}
	if claims[0].ID != "R1" || claims[1].ID != "R2" || claims[2].ID != "R3" {
		t.Fatalf("ids = %s %s %s", claims[0].ID, claims[1].ID, claims[2].ID)
	}
	// Both figures of the sentence are masked; the threshold stays visible.
	if want := "线上销售额 【R1】 元，占比 【R2】%，低于 40% 的目标线"; claims[0].Masked != want || claims[1].Masked != want {
		t.Fatalf("masked = %q", claims[0].Masked)
	}
	if claims[2].Masked != "【R3】" || !strings.Contains(claims[2].Location, "「渠道：线下」") || !strings.Contains(claims[2].Location, "列「金额」") {
		t.Fatalf("table claim = %+v", claims[2])
	}
	// Same wording with a corrected value keeps its ids (the cache key ignores
	// the figures); reworded text gets new ids.
	report.Sections[0].Items[0] = `线上销售额 <strong>171</strong> 元，占比 37.2%，低于 40% 的目标线`
	again, _ := extractRecomputeClaims(report, ledger, nil, st.recomputeID)
	if again[0].ID != "R1" || again[1].ID != "R2" || again[0].key != claims[0].key {
		t.Fatalf("ids after a value change = %s %s", again[0].ID, again[1].ID)
	}
	report.Sections[0].Items[0] = `线上渠道合计 171 元`
	if reworded, _ := extractRecomputeClaims(report, ledger, nil, st.recomputeID); reworded[0].ID != "R4" {
		t.Fatalf("reworded id = %s, want R4", reworded[0].ID)
	}
}

func TestRecomputeMatchesAtDisplayPrecisionAndUnit(t *testing.T) {
	num := func(text string) displayedNumber {
		ns := extractNumbers(text, true)
		if len(ns) != 1 {
			t.Fatalf("%q: %v", text, ns)
		}
		return ns[0]
	}
	rat := func(s string) *big.Rat {
		r, _ := new(big.Rat).SetString(s)
		return r
	}
	cases := []struct {
		text, value string
		want        bool
	}{
		{"占比 37.0%", "36.9565", true},  // percent, rounds to 37.0
		{"占比 37.0%", "0.369565", true}, // ratio form
		{"占比 37.0%", "36.94", false},
		{"营收 1.6亿", "1.6234", true},    // in 亿
		{"营收 1.6亿", "162340000", true}, // in base units
		{"营收 1.6亿", "170000000", false},
		{"下降 3.2%", "-3.2", true}, // sign written in words
		{"共 36021 单", "36021", true},
		{"共 36021 单", "36022", false},
		{"共 12 单", "12.4", false}, // small integers are counts: exact
	}
	for _, tc := range cases {
		if got := recomputeMatches(num(tc.text), rat(tc.value)); got != tc.want {
			t.Errorf("%s vs %s = %v, want %v", tc.text, tc.value, got, tc.want)
		}
	}
}

// fakeRecomputeAgent stands in for the recompute agent: it opens the real
// recompute MCP handler and answers each claim with evidence chosen by the text
// before the claim's slot, like an agent reading the masked sentence would.
func fakeRecomputeAgent(t *testing.T, runs *int, seen *[]recomputeClaim) recomputeRunner {
	return func(ctx context.Context, task *recomputeTask, budget time.Duration) (map[string]recomputeAnswer, error) {
		*runs++
		*seen = append(*seen, task.Claims...)
		h := &recomputeMCPHandler{task: task, db: salesEvidence(task.Inputs), answers: map[string]recomputeAnswer{}}
		if res := h.call(ctx, "get_recompute_context", nil); res.IsError {
			t.Fatalf("context: %+v", res)
		}
		var results []body
		for _, c := range task.Claims {
			prefix := c.Masked[:strings.Index(c.Masked, recomputeSlot(c.ID))]
			switch {
			case strings.HasSuffix(prefix, "占比 "):
				results = append(results, body{"claim": c.ID, "note": "线上/全部", "sql": "share"})
			case strings.HasSuffix(prefix, "销售额 "):
				results = append(results, body{"claim": c.ID, "sql": "online"})
			default:
				results = append(results, body{"claim": c.ID, "unresolved": "无法判断含义"})
			}
		}
		raw, _ := json.Marshal(body{"results": results})
		if res := h.call(ctx, "submit_recomputation", raw); res.IsError {
			t.Fatalf("submit_recomputation rejected: %+v", res.StructuredContent)
		}
		return h.accepted(), nil
	}
}

// recomputeGateHandler is a unit handler over the sales dataset with its one
// logic rule waived, so only the recompute gate decides.
func recomputeGateHandler(t *testing.T, mode string, run recomputeRunner) *ruleConfigMCPHandler {
	job := &unitAnalysisJob{
		title:  "渠道销售",
		design: "分析线上渠道销售额与占比",
		logic:  []engine.AgentRule{{RuleID: "r1", Name: "线上占比", Enabled: true, Instruction: "线上占比 = 线上金额 / 全部金额"}},
	}
	in := recomputeSalesInput()
	rows := make([]engine.Row, 0, len(in.Rows))
	for _, r := range in.Rows {
		rows = append(rows, engine.Row{Data: map[string]any(r)})
	}
	job.add("s1", "渠道销售", "sales", "销售明细", effectSample{Result: engine.Result{Columns: in.Columns, Rows: rows}})
	h := newRuleConfigMCPHandler(job)
	h.recomputeMode = mode
	h.recomputeRun = run
	waive, _ := json.Marshal(body{"waivers": []body{{"ruleRef": "L1", "reason": "测试只核对重算闸门"}}})
	if res := h.call(context.Background(), "verify_processing", waive); res.IsError {
		t.Fatalf("verify_processing: %+v", res)
	}
	return h
}

// submitSales submits a one-sentence conclusion with the given figures.
func submitSales(h *ruleConfigMCPHandler, amount, share string, disputes []body) mcpToolResult {
	args := body{
		"title":      "渠道销售结论",
		"sections":   []body{{"heading": "概况", "layout": "bullets", "items": []string{"线上销售额 " + amount + " 元，占比 " + share + "%"}}},
		"references": []body{{"dataset": "d1", "row": 1}},
	}
	if disputes != nil {
		args["recomputeDisputes"] = disputes
	}
	raw, _ := json.Marshal(args)
	return h.call(context.Background(), "submit_unit_conclusion", raw)
}

func TestRecomputeGateSendsBackDisagreementsThenAcceptsFix(t *testing.T) {
	runs := 0
	var seen []recomputeClaim
	h := recomputeGateHandler(t, recomputeEnforce, fakeRecomputeAgent(t, &runs, &seen))

	// 线上 is 170 and 36.96%; the conclusion says 180.
	res := submitSales(h, "180", "37.0", nil)
	if !res.IsError {
		t.Fatalf("a wrong figure was accepted: %+v", res)
	}
	feedback := res.StructuredContent.(body)["feedback"].(string)
	if !strings.Contains(feedback, "R1") || !strings.Contains(feedback, "独立重算为 170") || !strings.Contains(feedback, "online") || strings.Contains(feedback, "R2（") {
		t.Fatalf("feedback = %s", feedback)
	}
	// The recompute agent never saw the displayed figures.
	for _, c := range seen {
		if strings.Contains(c.Masked, "180") || strings.Contains(c.Masked, "37.0") {
			t.Fatalf("claim leaked a figure: %q", c.Masked)
		}
	}

	// Fixing the value keeps the wording, so the cached recompute is reused.
	if res := submitSales(h, "170", "37.0", nil); res.IsError {
		t.Fatalf("corrected conclusion rejected: %+v", res.StructuredContent)
	}
	rep := h.acceptedReport().Recompute
	if runs != 1 || rep == nil || rep.Status != recomputePassed || rep.Matched != 2 || rep.Runs != 1 {
		t.Fatalf("runs=%d report=%+v", runs, rep)
	}
}

func TestRecomputeGateAcceptsDisputesAndGivesUpAfterRetries(t *testing.T) {
	runs := 0
	var seen []recomputeClaim
	h := recomputeGateHandler(t, recomputeEnforce, fakeRecomputeAgent(t, &runs, &seen))
	if res := submitSales(h, "180", "37.0", nil); !res.IsError {
		t.Fatal("expected a rejection")
	}
	// The main agent stands by its figure with a reason: delivered, disputed.
	res := submitSales(h, "180", "37.0", []body{{"claim": "R1", "reason": "L1 口径含退款冲回 10 元"}})
	if res.IsError {
		t.Fatalf("disputed conclusion rejected: %+v", res.StructuredContent)
	}
	rep := h.acceptedReport().Recompute
	if rep.Status != recomputeDisputed || rep.Disputed != 1 || rep.Claims[0].Dispute == "" {
		t.Fatalf("report = %+v", rep)
	}

	// Without disputes, the gate gives up after its retries and marks the
	// conclusion unverified instead of blocking delivery.
	runs = 0
	h2 := recomputeGateHandler(t, recomputeEnforce, fakeRecomputeAgent(t, &runs, &seen))
	for i := 0; i < recomputeGateMaxRejects; i++ {
		if res := submitSales(h2, "180", "37.0", nil); !res.IsError {
			t.Fatalf("submission %d accepted", i+1)
		}
	}
	if res := submitSales(h2, "180", "37.0", nil); res.IsError {
		t.Fatalf("gate did not give up: %+v", res.StructuredContent)
	}
	if rep := h2.acceptedReport().Recompute; rep.Status != recomputeUnverified || rep.Mismatched != 1 || runs != 1 {
		t.Fatalf("runs=%d report=%+v", runs, rep)
	}
}

func TestRecomputeAuditModeRecordsWithoutBlocking(t *testing.T) {
	runs := 0
	var seen []recomputeClaim
	h := recomputeGateHandler(t, recomputeAudit, fakeRecomputeAgent(t, &runs, &seen))
	if res := submitSales(h, "180", "37.0", nil); res.IsError {
		t.Fatalf("audit mode blocked: %+v", res.StructuredContent)
	}
	if rep := h.acceptedReport().Recompute; rep.Status != recomputeMismatched || rep.Mismatched != 1 {
		t.Fatalf("report = %+v", rep)
	}
}

func TestRecomputeSkippedWhenNoRunnerOrTime(t *testing.T) {
	h := recomputeGateHandler(t, recomputeEnforce, nil)
	if res := submitSales(h, "180", "37.0", nil); res.IsError {
		t.Fatalf("no runner blocked delivery: %+v", res.StructuredContent)
	}
	if rep := h.acceptedReport().Recompute; rep.Status != recomputeSkipped || len(rep.Notes) == 0 {
		t.Fatalf("report = %+v", rep)
	}

	runs := 0
	var seen []recomputeClaim
	h2 := recomputeGateHandler(t, recomputeEnforce, fakeRecomputeAgent(t, &runs, &seen))
	h2.stageDeadline = time.Now().Add(recomputeRepairReserve + 10*time.Second)
	if res := submitSales(h2, "180", "37.0", nil); res.IsError || runs != 0 {
		t.Fatalf("ran without time: runs=%d %+v", runs, res.StructuredContent)
	}
}

func TestRecomputeSubmissionValidation(t *testing.T) {
	ctx := context.Background()
	task := &recomputeTask{
		Inputs: []conclusionDatasetInput{recomputeSalesInput()},
		Claims: []recomputeClaim{{ID: "R1", Masked: "【R1】"}, {ID: "R2", Masked: "【R2】"}},
	}
	h := &recomputeMCPHandler{task: task, db: salesEvidence(task.Inputs), answers: map[string]recomputeAnswer{}}
	raw, _ := json.Marshal(body{"results": []body{
		{"claim": "R1", "sql": "missing"},
		{"claim": "R9", "sql": "missing"},
	}})
	res := h.call(ctx, "submit_recomputation", raw)
	if !res.IsError || h.accepted() != nil {
		t.Fatalf("invalid submission accepted: %+v", res)
	}
	errs := res.StructuredContent.(body)["errors"].([]string)
	joined := strings.Join(errs, "\n")
	if !strings.Contains(joined, "R1：证据未唯一匹配") || !strings.Contains(joined, "R9") || !strings.Contains(joined, "R2：缺少结果") {
		t.Fatalf("errors = %v", errs)
	}
	raw, _ = json.Marshal(body{"results": []body{
		{"claim": "r1", "sql": "count"},
		{"claim": "R2", "unresolved": "数据中没有退款字段"},
	}})
	if res := h.call(ctx, "submit_recomputation", raw); res.IsError {
		t.Fatalf("valid submission rejected: %+v", res.StructuredContent)
	}
	got := h.accepted()
	if got["R1"].Value.Cmp(big.NewRat(3, 1)) != 0 || got["R2"].Unresolved == "" {
		t.Fatalf("answers = %+v", got)
	}
}

func TestRecomputeSelectionPrefersDerivedFiguresAcrossSections(t *testing.T) {
	// Three sections; section 0 holds 40 copied figures first, sections 1 and
	// 2 hold derived ones. Raw cells are 1000…1039.
	var copied []string
	for i := 0; i < 40; i++ {
		copied = append(copied, fmt.Sprintf("对象A%d 收入 %d", i, 1000+i))
	}
	var derived1, derived2 []string
	for i := 0; i < 8; i++ {
		derived1 = append(derived1, fmt.Sprintf("占比 %d.5%%", 20+i))
		derived2 = append(derived2, fmt.Sprintf("增长 %d.25%%", 30+i))
	}
	report := &topicConclusionReport{Title: "t", Sections: []topicConclusionBlock{
		{Heading: "明细", Layout: "bullets", Items: copied},
		{Heading: "占比", Layout: "bullets", Items: derived1},
		{Heading: "增长", Layout: "bullets", Items: append(derived2, "收入 1001 与 1002")},
	}}
	var rows []body
	for i := 0; i < 40; i++ {
		rows = append(rows, body{"收入": 1000 + i})
	}
	raw := rawRecomputeLedger([]conclusionDatasetInput{{ID: "d1", Rows: rows}})
	st := &recomputeState{}
	claims, figures := extractRecomputeClaims(report, nil, raw, st.recomputeID)
	if figures != 58 || len(claims) != recomputeMaxClaims {
		t.Fatalf("figures=%d claims=%d", figures, len(claims))
	}
	perSection := map[string]int{}
	for _, c := range claims {
		perSection[c.path[:len("/sections/0")]]++
	}
	// All 16 derived figures are in; the 34 copied ones are spread over the
	// two sections holding copied figures.
	if perSection["/sections/1"] != 8 || perSection["/sections/2"] < 9 || perSection["/sections/0"] < 30 {
		t.Fatalf("per section = %v", perSection)
	}
	// Unselected figures are hidden, never shown to the recompute agent.
	hidden := 0
	for _, c := range claims {
		if strings.Contains(c.Masked, recomputeHidden) {
			hidden++
		}
		if visible := regexp.MustCompile(`【[^】]*】|A\d+`).ReplaceAllString(c.Masked, ""); strings.ContainsAny(visible, "0123456789") {
			t.Fatalf("figure visible in %q", c.Masked)
		}
	}
	st.attempted = map[string]bool{}
	st.results = map[string]*recomputeAnswer{}
	for _, c := range claims {
		st.results[c.key] = &recomputeAnswer{Value: big.NewRat(1, 1)}
		st.results[c.key].Value, _ = new(big.Rat).SetString(strings.TrimRight(strings.TrimSuffix(c.shown, "%"), "%"))
	}
	rep := compareRecompute(recomputeEnforce, claims, figures, st, nil)
	if rep.Matched != recomputeMaxClaims || rep.Status != recomputePartial || rep.Figures != 58 || rep.notSelected() != 8 {
		t.Fatalf("report status=%s matched=%d figures=%d", rep.Status, rep.Matched, rep.Figures)
	}
}

func TestRecomputeThresholdAnswersAreCheckedAgainstRules(t *testing.T) {
	ctx := context.Background()
	num := func(text string) displayedNumber { return extractNumbers(text, true)[0] }
	rules := []recomputeRule{{ID: "L2", Title: "完成率", Instruction: "完成率在 80%–100% 之间不输出"}}
	task := &recomputeTask{
		Inputs:     []conclusionDatasetInput{recomputeSalesInput()},
		Claims:     []recomputeClaim{{ID: "R1", Masked: "【R1】%", number: num("80%")}, {ID: "R2", Masked: "【R2】%", number: num("37%")}},
		thresholds: thresholdRecomputeLedger("按完成率判定", rules),
	}
	h := &recomputeMCPHandler{task: task, db: salesEvidence(task.Inputs), answers: map[string]recomputeAnswer{}}
	raw, _ := json.Marshal(body{"results": []body{
		{"claim": "R1", "threshold": "L2 区间下界"},
		{"claim": "R2", "threshold": "L2"},
	}})
	res := h.call(ctx, "submit_recomputation", raw)
	if !res.IsError || !strings.Contains(strings.Join(res.StructuredContent.(body)["errors"].([]string), "\n"), "R2：该数字没有写在规则") {
		t.Fatalf("a non-threshold was accepted as one: %+v", res.StructuredContent)
	}
	raw, _ = json.Marshal(body{"results": []body{
		{"claim": "R1", "threshold": "L2 区间下界"},
		{"claim": "R2", "sql": "share"},
	}})
	if res := h.call(ctx, "submit_recomputation", raw); res.IsError {
		t.Fatalf("valid submission rejected: %+v", res.StructuredContent)
	}
	got := h.accepted()
	st := &recomputeState{results: map[string]*recomputeAnswer{}, runs: 1}
	for i := range task.Claims {
		task.Claims[i].key = task.Claims[i].ID
		a := got[task.Claims[i].ID]
		st.results[task.Claims[i].ID] = &a
	}
	rep := compareRecompute(recomputeEnforce, task.Claims, 2, st, nil)
	if rep.Thresholds != 1 || rep.Matched != 1 || rep.Status != recomputePassed || rep.Claims[0].Status != recomputeThreshold {
		t.Fatalf("report = %+v", rep)
	}
}

func TestRecomputeRecordsBatchesAndKeepsValidItems(t *testing.T) {
	ctx := context.Background()
	task := &recomputeTask{
		Inputs: []conclusionDatasetInput{recomputeSalesInput()},
		Claims: []recomputeClaim{{ID: "R1", Masked: "【R1】"}, {ID: "R2", Masked: "【R2】"}, {ID: "R3", Masked: "【R3】"}},
	}
	h := &recomputeMCPHandler{task: task, db: salesEvidence(task.Inputs), answers: map[string]recomputeAnswer{}}
	call := func(tool string, results []body) mcpToolResult {
		raw, _ := json.Marshal(body{"results": results})
		return h.call(ctx, tool, raw)
	}

	// One good item and one bad one: the good one is kept, the batch is not
	// an error, and the reply says what is left.
	res := call("record_recomputation", []body{
		{"claim": "R1", "sql": "count"},
		{"claim": "R2", "sql": "missing"},
	})
	out := res.StructuredContent.(body)
	if res.IsError || len(out["recorded"].([]body)) != 1 || strings.Join(out["remaining"].([]string), ",") != "R2,R3" {
		t.Fatalf("record = %+v", out)
	}
	if h.accepted() != nil || len(h.recorded()) != 1 {
		t.Fatal("a partial record must not count as accepted")
	}
	// A batch with nothing valid is an error.
	if res := call("record_recomputation", []body{{"claim": "R9", "sql": "missing"}}); !res.IsError {
		t.Fatalf("empty batch accepted: %+v", res.StructuredContent)
	}
	// Submitting early lists only what is missing; its valid items are kept.
	res = call("submit_recomputation", []body{{"claim": "R2", "unresolved": "无法判断"}})
	if !res.IsError || !strings.Contains(res.StructuredContent.(body)["feedback"].(string), "R3：缺少结果") ||
		strings.Contains(res.StructuredContent.(body)["feedback"].(string), "R1") {
		t.Fatalf("early submit = %+v", res.StructuredContent)
	}
	// A later record replaces the earlier answer; an empty submit then finishes.
	call("record_recomputation", []body{
		{"claim": "R2", "sql": "online"},
		{"claim": "R3", "unresolved": "数据中没有退款字段"},
	})
	if res := h.call(ctx, "submit_recomputation", json.RawMessage(`{"results":[]}`)); res.IsError {
		t.Fatalf("final submit rejected: %+v", res.StructuredContent)
	}
	got := h.accepted()
	if got["R1"].Value.Cmp(big.NewRat(3, 1)) != 0 || got["R2"].Value.Cmp(big.NewRat(170, 1)) != 0 || got["R3"].Unresolved == "" {
		t.Fatalf("answers = %+v", got)
	}
}

func TestRecomputeKeepsPartialResultsWhenRunEnds(t *testing.T) {
	runs := 0
	// First run: only the amount is recorded before the run hits its turn
	// limit. Second run: everything.
	run := func(ctx context.Context, task *recomputeTask, budget time.Duration) (map[string]recomputeAnswer, error) {
		runs++
		h := &recomputeMCPHandler{task: task, db: salesEvidence(task.Inputs), answers: map[string]recomputeAnswer{}}
		var results []body
		for _, c := range task.Claims {
			switch prefix := c.Masked[:strings.Index(c.Masked, recomputeSlot(c.ID))]; {
			case strings.HasSuffix(prefix, "销售额 "):
				results = append(results, body{"claim": c.ID, "sql": "online"})
			case runs > 1:
				results = append(results, body{"claim": c.ID, "sql": "share"})
			}
		}
		raw, _ := json.Marshal(body{"results": results})
		h.call(ctx, "record_recomputation", raw)
		if runs == 1 {
			return h.recorded(), errors.New("PI_RUN_FAILED: turn_limit")
		}
		h.call(ctx, "submit_recomputation", json.RawMessage(`{}`))
		return h.accepted(), nil
	}
	h := recomputeGateHandler(t, recomputeAudit, run)
	if res := submitSales(h, "170", "37.0", nil); res.IsError {
		t.Fatalf("audit mode blocked: %+v", res.StructuredContent)
	}
	rep := h.acceptedReport().Recompute
	if rep.Matched != 1 || rep.Unchecked != 1 || rep.Status != recomputePartial || !strings.Contains(strings.Join(rep.Notes, "\n"), "已取得 1/2 个结果") {
		t.Fatalf("first run report = %+v", rep)
	}
	// A later check retries only the claim the first run did not reach and
	// reuses the recorded one.
	again := h.checkRecompute(context.Background(), h.acceptedReport(), nil, false)
	if runs != 2 || again.Matched != 2 || again.Status != recomputePassed {
		t.Fatalf("runs=%d second report = %+v", runs, again)
	}
}

func TestRecomputeReusesResultsForRewordedSentence(t *testing.T) {
	runs := 0
	var seen []recomputeClaim
	h := recomputeGateHandler(t, recomputeEnforce, fakeRecomputeAgent(t, &runs, &seen))
	submit := func(item string) mcpToolResult {
		raw, _ := json.Marshal(body{
			"title":      "渠道销售结论",
			"sections":   []body{{"heading": "概况", "layout": "bullets", "items": []string{item}}},
			"references": []body{{"dataset": "d1", "row": 1}},
		})
		return h.call(context.Background(), "submit_unit_conclusion", raw)
	}
	// 线上 is 170 and 36.96%; the first wording says 180.
	if res := submit("线上销售额 180 元，占比 37.0%"); !res.IsError {
		t.Fatalf("a wrong figure was accepted: %+v", res)
	}
	// The fix rewords the sentence: new claim keys, same place. A figure that
	// differs from every earlier result there still needs a run.
	if res := submit("本月线上渠道销售额 175 元，占全部销售额 37.0%"); !res.IsError {
		t.Fatalf("175 was accepted: %+v", res)
	}
	// Only 175 went to the second run; 37.0 equals the earlier 36.96 at its
	// precision and was reused.
	if runs != 2 || len(seen) != 3 || !strings.Contains(seen[2].Masked, "销售额 【") {
		t.Fatalf("runs=%d seen=%+v", runs, seen)
	}
	if res := submit("本月线上渠道销售额 170 元，占全部销售额 37.0%"); res.IsError {
		t.Fatalf("corrected conclusion rejected: %+v", res.StructuredContent)
	}
	rep := h.acceptedReport().Recompute
	if runs != 2 || rep.Matched != 2 || rep.Status != recomputePassed {
		t.Fatalf("runs=%d report=%+v", runs, rep)
	}
	if share := rep.Claims[1]; share.ReusedFrom != "R2" || rep.Claims[0].ReusedFrom != "" {
		t.Fatalf("claims = %+v", rep.Claims)
	}
}

func TestFinalSubmissionIsDeliveredUnverified(t *testing.T) {
	// The assistant marks the run's last possible submission: the gate
	// delivers it as unverified instead of sending it back and losing it.
	runs := 0
	var seen []recomputeClaim
	h := recomputeGateHandler(t, recomputeEnforce, fakeRecomputeAgent(t, &runs, &seen))
	raw, _ := json.Marshal(body{
		"title":                   "渠道销售结论",
		"sections":                []body{{"heading": "概况", "layout": "bullets", "items": []string{"线上销售额 180 元，占比 37.0%"}}},
		"references":              []body{{"dataset": "d1", "row": 1}},
		"platformFinalSubmission": true,
	})
	if res := h.call(context.Background(), "submit_unit_conclusion", raw); res.IsError {
		t.Fatalf("final submission rejected: %+v", res.StructuredContent)
	}
	if rep := h.acceptedReport().Recompute; rep.Status != recomputeUnverified || rep.Mismatched != 1 {
		t.Fatalf("report = %+v", rep)
	}
}
