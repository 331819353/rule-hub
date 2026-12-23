package platform

import (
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
	narrow := unitStagePiBudget(t, 1)
	wide := unitStagePiBudget(t, 18)
	if diff := wide - narrow; diff < unitMaxDatasetAllowance-2*time.Second || diff > unitMaxDatasetAllowance+2*time.Second {
		t.Fatalf("18 datasets give %s, 1 dataset %s: want %s more", wide, narrow, unitMaxDatasetAllowance)
	}
	if wide < 400*time.Second {
		t.Fatalf("18-dataset attempt budget %s, want several minutes more than the flat one", wide)
	}
}

// unitStagePiBudget runs one unit stage against a stub agent and returns the
// attempt budget the platform told Pi it has.
func unitStagePiBudget(t *testing.T, datasets int) time.Duration {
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
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case headers <- r.Header.Get(piBudgetHeader):
		default:
		}
		http.Error(w, "stub agent", http.StatusInternalServerError)
	}))
	t.Cleanup(agent.Close)
	if err := s.ConfigureAgent(agent.URL, "test"); err != nil {
		t.Fatal(err)
	}
	job := scopedRulesHandler(t).job
	job.requestID = "req-budget-test"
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
