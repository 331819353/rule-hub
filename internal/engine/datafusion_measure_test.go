package engine

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestDataFusionMeasure 实测一种链在一个引擎下的耗时与内存，仅在给出行数时运行。
// 每次只测一种组合，使进程峰值内存只反映该次执行：
//
//	RULEHUB_MEASURE_ROWS=1000000 RULEHUB_MEASURE_CASE=aggregate RULEHUB_MEASURE_MODE=on go test ./internal/engine -run DataFusionMeasure -v
func TestDataFusionMeasure(t *testing.T) {
	n, _ := strconv.Atoi(os.Getenv("RULEHUB_MEASURE_ROWS"))
	if n <= 0 {
		t.Skip("requires RULEHUB_MEASURE_ROWS")
	}
	budget := dfPlan("r", dfStep("aggregate", "城市", "sum(目标) AS 预算"))
	cases := map[string]*Relation{
		"aggregate": dfPlan("d", dfStep("aggregate", "城市", "sum(金额) AS s", "avg(目标) AS v", "count(*) AS n")),
		"sort":      dfPlan("d", dfStep("orderBy", "金额 DESC", "编号")),
		"distinct":  dfPlan("d", dfStep("orderBy", "金额 DESC"), dfStep("distinctRows", "城市")),
		"rollup":    dfPlan("d", dfStep("rollup", "城市,目标", "sum(金额) AS s", "count(*) AS n")),
		"join":      dfPlan("d", dfJoin("join", dfPlan("r"), "编号", "编号", "left", "右_")),
		"slice": dfPlan("d", dfStep("where", "金额 IS NOT NULL"), dfStep("aggregate", "城市", "sum(金额) AS 总额"), dfJoin("join", budget, "城市", "城市", "left", "b_"),
			dfStep("derive", "率", "总额 / nullif(b_预算, 0)"), dfStep("orderBy", "率 DESC NULLS LAST")),
	}
	q := cases[os.Getenv("RULEHUB_MEASURE_CASE")]
	if q == nil {
		t.Fatal("RULEHUB_MEASURE_CASE")
	}
	var report DataFusionReport
	ctx := WithStreamLimits(t.Context(), StreamLimits{Rows: 10000000, SortBytes: 8 << 20, TempBytes: 5 << 30, Bytes: 10 << 30, Work: 2000000000, Pages: 100000})
	ctx = WithDataFusion(ctx, DataFusionOptions{Mode: EngineMode(os.Getenv("RULEHUB_MEASURE_MODE")), Socket: os.Getenv("RULEHUB_TEST_DATAFUSION_SOCKET"), Observe: func(r DataFusionReport) { report = r }})
	stream, err := NewRelationStream(ctx, nil, q)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	// 分批送入，每个城市约 20 行，与分页读取来源时相同。
	for _, set := range []string{"d", "r"} {
		if set == "r" && !strings.Contains("join slice", os.Getenv("RULEHUB_MEASURE_CASE")) {
			continue
		}
		for start := 0; start < n; start += 5000 {
			var rows [][]any
			for i := start; i < min(n, start+5000); i++ {
				rows = append(rows, dfRow(i+1, fmt.Sprintf("城市%07d", i*7919%max(1, n/20)), "2026-01-01", fmt.Sprintf("%d.%02d", i*31%100000, i%100), fmt.Sprint(i%997), nil, nil))
			}
			if err = stream.Push(set, dfResult(rows)); err != nil {
				t.Fatal(err)
			}
		}
	}
	before := dfPeak(t)
	start, rows := time.Now(), 0
	if err = stream.Walk(q, func(b RelTable) error { rows += len(b.Rows); return nil }); err != nil {
		t.Fatal(err)
	}
	t.Logf("MEASURE case=%s mode=%s input=%d output=%d ms=%d go_peak_before_mb=%d go_peak_mb=%d engine_peak_mb=%d input_mb=%d engine=%s reason=%s", os.Getenv("RULEHUB_MEASURE_CASE"), os.Getenv("RULEHUB_MEASURE_MODE"),
		n, rows, time.Since(start).Milliseconds(), before>>10, dfPeak(t)>>10, report.PeakRSS>>20, report.InputBytes>>20, report.Engine, report.Reason)
}

// dfPeak 读取本进程的峰值常驻内存（KiB）。
func dfPeak(t *testing.T) int {
	raw, err := os.ReadFile("/proc/self/status")
	if err != nil {
		t.Skip("requires /proc")
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if f := strings.Fields(line); len(f) > 1 && f[0] == "VmHWM:" {
			n, _ := strconv.Atoi(f[1])
			return n
		}
	}
	return 0
}
