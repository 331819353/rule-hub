package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"
)

// TestUnitDatasetAllowance: a unit up to the baseline keeps the flat attempt
// budget; every dataset beyond it adds time, up to the cap.
func TestUnitDatasetAllowance(t *testing.T) {
	cases := []struct {
		datasets int
		want     time.Duration
	}{
		{0, 0},
		{1, 0},
		{unitBaselineDatasets, 0},
		{unitBaselineDatasets + 1, unitPerDatasetAllowance},
		{18, unitMaxDatasetAllowance},
		{40, unitMaxDatasetAllowance},
	}
	for _, c := range cases {
		if got := unitDatasetAllowance(c.datasets); got != c.want {
			t.Fatalf("unitDatasetAllowance(%d) = %s, want %s", c.datasets, got, c.want)
		}
	}
	// 趋势判断 读十八个数据集时模型用了近八分钟才走到提交，被平摊的首次尝试时限切断。
	if got := unitAttemptBudget(18, 1) + recomputeStageAllowance; got < 590*time.Second {
		t.Fatalf("18-dataset first attempt = %s, want about ten minutes", got)
	}
	if got := unitAttemptBudget(18, 2); got <= piTopicReportBudget {
		t.Fatalf("18-dataset retry = %s, want more than the flat retry", got)
	}
}

// TestUnitAnalysisBudgetFor: reading the datasets plus a full first attempt
// always fits, the platform keeps its own reserve afterwards, and the total stays
// inside the cap however many datasets the unit reads.
func TestUnitAnalysisBudgetFor(t *testing.T) {
	previous := time.Duration(0)
	for _, datasets := range []int{1, unitBaselineDatasets, 12, 18, 40} {
		budget := unitAnalysisBudgetFor(datasets)
		if budget > unitAnalysisMaxBudget {
			t.Fatalf("%d datasets: budget %s exceeds the cap %s", datasets, budget, unitAnalysisMaxBudget)
		}
		// 首次尝试要能整段跑完：读取时限、重算门禁的额度与一次完整尝试都必须放得下。
		attempt := unitAttemptBudget(datasets, 1)
		if need := unitAnalysisReadAllowance + recomputeStageAllowance + attempt; budget < need {
			t.Fatalf("%d datasets: budget %s cannot hold reading plus one full attempt (%s)", datasets, budget, need)
		}
		if left := budget - unitAnalysisReadAllowance - recomputeStageAllowance - attempt; left < unitAnalysisReserve {
			t.Fatalf("%d datasets: %s left for the platform after a full attempt, want at least %s", datasets, left, unitAnalysisReserve)
		}
		if datasets > 1 && budget < previous {
			t.Fatalf("%d datasets: budget %s is smaller than for fewer datasets (%s)", datasets, budget, previous)
		}
		previous = budget
	}
	if got, want := unitAnalysisBudgetFor(unitBaselineDatasets), unitAnalysisReadAllowance+recomputeStageAllowance+
		unitAnalysisReserve+unitAttemptBudget(unitBaselineDatasets, 1)+unitAttemptBudget(unitBaselineDatasets, 2); got != want {
		t.Fatalf("baseline budget = %s, want reading plus both attempts and the reserve (%s)", got, want)
	}
	// 十八个数据集是 趋势判断 的规模：首次尝试放到十分钟左右，仍在上限之内。
	if got := unitAnalysisBudgetFor(18); got != unitAnalysisMaxBudget {
		t.Fatalf("18-dataset budget = %s, want the cap %s", got, unitAnalysisMaxBudget)
	}
	if got := unitAttemptBudget(18, 1) + recomputeStageAllowance; got < 590*time.Second {
		t.Fatalf("18-dataset attempt = %s, want about ten minutes", got)
	}
}

// TestUnitStageBudgetGrowsWithDatasets: 数据集越多，平台告诉智能体的尝试时限越长
// （趋势判断 读十八个数据集，原来的 475 秒不够它走到提交）。
func TestUnitStageBudgetGrowsWithDatasets(t *testing.T) {
	narrow := unitStagePiBudget(t, 1, false)
	wide := unitStagePiBudget(t, 18, false)
	if diff := wide - narrow; diff < unitMaxDatasetAllowance-2*time.Second || diff > unitMaxDatasetAllowance+2*time.Second {
		t.Fatalf("18 datasets give %s, 1 dataset %s: want %s more", wide, narrow, unitMaxDatasetAllowance)
	}
	if wide < 400*time.Second {
		t.Fatalf("18-dataset attempt budget %s, want several minutes more than the flat one", wide)
	}
}

// TestDetachedUnitBudget: 后台编排的时限只防失控。首次尝试、读取与收尾放得进总时限，总时限又短于后台任务的上限；
// 执行令牌须覆盖全程，否则长时间编排会在中途失去工具权限。
func TestDetachedUnitBudget(t *testing.T) {
	if got := unitPreviewBudget(18, false); got != unitAnalysisBudgetFor(18) {
		t.Fatalf("attached preview budget = %s", got)
	}
	total := unitPreviewBudget(18, true)
	if need := unitAnalysisReadAllowance + unitDetachedAttemptBudget + unitAnalysisReserve; total < need || total >= agentRunLimit {
		t.Fatalf("detached budget %s, want at least %s and below %s", total, need, agentRunLimit)
	}
	ctx, cancel := context.WithTimeout(t.Context(), total)
	defer cancel()
	if ttl := stageTokenTTL(ctx); ttl < total {
		t.Fatalf("token ttl %s is shorter than the run %s", ttl, total)
	}
	if ttl := stageTokenTTL(t.Context()); ttl != mcpDefaultTokenTTL {
		t.Fatalf("default token ttl = %s", ttl)
	}
	got := unitStagePiBudget(t, 1, true)
	if want := unitDetachedAttemptBudget - piBudgetMargin; got > want || got < want-2*time.Second {
		t.Fatalf("detached attempt budget = %s, want %s", got, want)
	}
}

// unitStagePiBudget runs one unit stage against a stub agent and returns the
// attempt budget the platform told Pi it has. 独立重算与编排并行请求同一服务，只采集编排的时限。
func unitStagePiBudget(t *testing.T, datasets int, detached bool) time.Duration {
	t.Helper()
	s := &Server{}
	mcp := httptest.NewServer(http.HandlerFunc(s.ServeHTTP))
	t.Cleanup(mcp.Close)
	if err := s.ConfigureInternalURL(mcp.URL); err != nil {
		t.Fatal(err)
	}
	if err := s.ConfigureRecompute(recomputeOff); err != nil {
		t.Fatal(err)
	}
	headers := make(chan string, 1)
	design := &planAgent{t: t, plan: [][2]string{{"run_processing_plan", `{"recipes":[{"name":"逐月收入","datasets":["d1"],"steps":[` + scopeFilter + scopeSum + `]}],"outputs":` + planOutputs("逐月收入:月份,收入合计") + `}`}, {"submit_processing_plan", `{}`}}}
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var sent unifiedAgentRequest
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &sent)
		if sent.Skill == mcpProcessingPlanDomain { // 先完成设计，才会启动撰写会话
			r.Body = io.NopCloser(bytes.NewReader(raw))
			design.ServeHTTP(w, r)
			return
		}
		if sent.Skill == mcpRuleConfigDomain {
			select {
			case headers <- r.Header.Get(piBudgetHeader):
			default:
			}
		}
		http.Error(w, "stub agent", http.StatusInternalServerError)
	}))
	t.Cleanup(agent.Close)
	if err := s.ConfigureAgent(agent.URL, "test"); err != nil {
		t.Fatal(err)
	}
	job := scopedRulesHandler(t).job
	job.requestID, job.detached = "req-budget-test", detached
	for len(job.inputs) < datasets {
		in := job.inputs[0]
		in.ID = "d" + strconv.Itoa(len(job.inputs)+1)
		job.inputs = append(job.inputs, in)
	}
	_, _ = s.runUnitAnalysisStages(t.Context(), job)
	select {
	case header := <-headers:
		ms, err := strconv.Atoi(header)
		if err != nil {
			t.Fatalf("budget header %q: %v", header, err)
		}
		return time.Duration(ms) * time.Millisecond
	case <-time.After(10 * time.Second):
		t.Fatal("the agent was not called")
	}
	return 0
}
