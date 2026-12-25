package platform

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"rulehub/internal/datafusion"
)

// processMeasureCases 是测量用的加工链，对应实际规则中常见的写法。
var processMeasureCases = map[string]string{
	"aggregate": `{"op":"aggregate","groupBy":["城市"],"metrics":[{"op":"sum","field":"金额","alias":"合计"},{"op":"avg","field":"目标","alias":"均"},{"op":"count","alias":"n"}]}`,
	"derive":    `{"op":"filter","conditions":[{"field":"金额","op":"gt","value":100}]},{"op":"derive","field":"率","expr":"round({金额}/{目标}*100,2)"},{"op":"sort","orderBy":[{"field":"率","direction":"desc"}]}`,
	"top":       `{"op":"aggregate","groupBy":["城市"],"metrics":[{"op":"sum","field":"金额","alias":"合计"}]},{"op":"sort","orderBy":[{"field":"合计","direction":"desc"}]},{"op":"limit","count":10}`,
	"window":    `{"op":"window","partitionBy":["城市"],"orderBy":[{"field":"金额","direction":"desc"}],"windows":[{"fn":"rank","alias":"名次"},{"fn":"share","field":"金额","alias":"占比"},{"fn":"cumsum","field":"目标","alias":"累计"}]}`,
	"compare":   `{"op":"compare_period","partitionBy":["城市"],"period":"月份","fields":["金额","目标"],"mode":"mom"}`,
	"pivot":     `{"op":"pivot","groupBy":["城市"],"field":"月份","metrics":[{"op":"sum","field":"金额"}]}`,
	"join":      `{"op":"join","with":"d2","on":[{"left":"城市"}],"fields":["预算额"]},{"op":"derive","field":"差","expr":"{金额}-{预算额}"}`,
}

func init() {
	// pairs 每一步都按唯一的编号汇总，对照行数为「行数 × 汇总次数」，用于测量血缘对照的传输与合并。
	steps := []string{`{"op":"aggregate","groupBy":["编号"],"metrics":[{"op":"sum","field":"金额","alias":"v0"}]}`}
	for i := range 9 {
		steps = append(steps, fmt.Sprintf(`{"op":"aggregate","groupBy":["编号"],"metrics":[{"op":"sum","field":"v%d","alias":"v%d"}]}`, i, i+1))
	}
	processMeasureCases["pairs"] = strings.Join(steps, ",")
}

// processMeasureInput 生成 n 行数据，每个城市约 20 行，并给出每个城市一行的维表。
func processMeasureInput(n int) (conclusionDatasetInput, mcpProcessResolver) {
	groups := max(1, n/20)
	in := conclusionDatasetInput{ID: "d1", Name: "明细", Columns: processColumns("城市", "金额", "目标", "编号", "月份")}
	for i := range n {
		in.Rows = append(in.Rows, body{"城市": fmt.Sprintf("城市%06d", i*7919%groups), "金额": fmt.Sprintf("%d.%02d", i*31%100000, i%100), "目标": strconv.Itoa(i % 997), "编号": fmt.Sprintf("N%06d", i), "月份": fmt.Sprintf("%d-%02d", 2020+i/groups/12, i/groups%12+1)})
	}
	right := conclusionDatasetInput{ID: "d2", Name: "预算", Columns: processColumns("城市", "预算额")}
	for i := range groups {
		right.Rows = append(right.Rows, body{"城市": fmt.Sprintf("城市%06d", i), "预算额": strconv.Itoa(i * 3)})
	}
	return in, func(string) (conclusionDatasetInput, bool) { return right, true }
}

// TestProcessEngineMeasure 实测一种加工链在一种模式下的耗时与内存，仅在给出行数时运行。每次只测一种组合，使峰值内存只反映该次执行：
//
//	RULEHUB_MEASURE_ROWS=50000 RULEHUB_MEASURE_CASE=aggregate RULEHUB_MEASURE_MODE=on go test ./internal/platform -run ProcessEngineMeasure -v
func TestProcessEngineMeasure(t *testing.T) {
	n, _ := strconv.Atoi(os.Getenv("RULEHUB_MEASURE_ROWS"))
	steps := processMeasureCases[os.Getenv("RULEHUB_MEASURE_CASE")]
	if n <= 0 || steps == "" {
		t.Skip("requires RULEHUB_MEASURE_ROWS and RULEHUB_MEASURE_CASE")
	}
	input, resolve := processMeasureInput(n)
	args := mcpProcessDatasetArgs{Steps: processSteps(t, steps)}
	before, best := residentPeak(t), time.Hour
	var out *processedDataset
	var reports []datafusion.Report
	for range 3 {
		start := time.Now()
		var err error
		if out, err, reports = processOnce(t, os.Getenv("RULEHUB_MEASURE_MODE"), os.Getenv("RULEHUB_TEST_DATAFUSION_SOCKET"), input, args, resolve); err != nil {
			t.Fatal(err)
		}
		best = min(best, time.Since(start))
	}
	pairs := 0
	for _, src := range out.Lineage {
		pairs += len(src)
	}
	var r datafusion.Report
	if len(reports) > 0 {
		r = reports[0]
	}
	t.Logf("MEASURE case=%s mode=%s rows=%d output=%d pairs=%d ms=%d go_before_mb=%d go_peak_mb=%d engine_mb=%d input_kb=%d engine=%s reason=%s", os.Getenv("RULEHUB_MEASURE_CASE"), os.Getenv("RULEHUB_MEASURE_MODE"),
		n, len(out.Rows), pairs, best.Milliseconds(), before>>10, residentPeak(t)>>10, r.PeakRSS>>20, r.InputBytes>>10, r.Engine, r.Reason)
}

// residentPeak 读取本进程的峰值常驻内存（KiB）。
func residentPeak(t *testing.T) int {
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

// TestProcessEngineConcurrency 实测多个分析单元同时加工时因繁忙而回退的比例，仅在给出行数时运行。结果无论由谁计算都须一致。
func TestProcessEngineConcurrency(t *testing.T) {
	n, _ := strconv.Atoi(os.Getenv("RULEHUB_MEASURE_CONCURRENT_ROWS"))
	if n <= 0 {
		t.Skip("requires RULEHUB_MEASURE_CONCURRENT_ROWS")
	}
	input, resolve := processMeasureInput(n)
	args := mcpProcessDatasetArgs{Steps: processSteps(t, processMeasureCases["top"])}
	want, err, _ := processOnce(t, "off", "", input, args, resolve)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("RULEHUB_DATAFUSION_PROCESS", "on")
	t.Setenv("RULEHUB_DATAFUSION_SOCKET", processSocket(t))
	saved := observeProcessEngine
	defer func() { observeProcessEngine = saved }()
	for _, workers := range []int{1, 2, 3, 4, 8} {
		var mu sync.Mutex
		var group sync.WaitGroup
		busy, other, total := 0, 0, 0
		observeProcessEngine = func(context.Context) func(datafusion.Report) {
			return func(r datafusion.Report) {
				mu.Lock()
				defer mu.Unlock()
				total++
				if strings.Contains(r.Reason, "繁忙") {
					busy++
				} else if r.Reason != "" {
					other++
				}
			}
		}
		start := time.Now()
		for range workers {
			group.Go(func() {
				for range 30 {
					got, err := executeProcessPlan("p9", input, args, resolve, nil)
					if err != nil || fmt.Sprint(got.Rows, got.Lineage) != fmt.Sprint(want.Rows, want.Lineage) {
						t.Error("并发结果不一致", err)
					}
				}
			})
		}
		group.Wait()
		t.Logf("CONCURRENT workers=%d rows=%d runs=%d busy=%d other=%d ms_per_run=%d", workers, n, total, busy, other, time.Since(start).Milliseconds()*int64(workers)/int64(total))
	}
}

// TestQueryEngineMeasure 实测数据集查询在两种模式下的耗时，仅在给出行数时运行。
func TestQueryEngineMeasure(t *testing.T) {
	n, _ := strconv.Atoi(os.Getenv("RULEHUB_MEASURE_ROWS"))
	if n <= 0 || os.Getenv("RULEHUB_MEASURE_CASE") != "" {
		t.Skip("requires RULEHUB_MEASURE_ROWS without RULEHUB_MEASURE_CASE")
	}
	ds, _ := processMeasureInput(n)
	for _, c := range []struct{ name, text string }{
		{"detail", `"filters":[{"field":"金额","op":"gt","value":100}],"orderBy":[{"field":"金额","direction":"desc"}],"limit":50`},
		{"group", `"groupBy":["城市"],"metrics":[{"op":"sum","field":"金额","alias":"s"}],"orderBy":[{"field":"s","direction":"desc"}],"limit":50`},
	} {
		for _, mode := range []string{"off", "on"} {
			best := time.Hour
			for range 5 {
				start := time.Now()
				if _, err, reports := queryOnce(t, mode, os.Getenv("RULEHUB_TEST_DATAFUSION_SOCKET"), ds, queryArgs(t, c.text)); err != nil || len(reports) > 0 && reports[0].Reason != "" {
					t.Fatal(err, reports)
				}
				best = min(best, time.Since(start))
			}
			t.Logf("QUERY case=%s mode=%s rows=%d ms=%.1f", c.name, mode, n, float64(best.Microseconds())/1000)
		}
	}
}
