package platform

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

// unitTimings 记录一次单元编排各阶段的耗时，结束时写入一条日志，用于判断时间花在读取、编排、补做、复核还是重算。
// 独立重算与编排并行，recompute_wait_ms 只计编排完成后额外等待的时间。
type unitTimings struct {
	mu     sync.Mutex
	stages map[string]time.Duration
}

// add 累加一个阶段的耗时。job 未启用记录时（t 为 nil）不做任何事。
func (t *unitTimings) add(stage string, elapsed time.Duration) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.stages == nil {
		t.stages = map[string]time.Duration{}
	}
	t.stages[stage] += elapsed
}

// track 开始计时，返回的函数在阶段结束时调用。
func (t *unitTimings) track(stage string) func() {
	started := time.Now()
	return func() { t.add(stage, time.Since(started)) }
}

// unitTimingStages 是日志中各阶段的固定顺序，没有执行的阶段记为 0。
var unitTimingStages = []string{"read", "read_total", "read_slowest", "orchestrate", "design", "batches", "merge", "repair", "review", "recompute_wait"}

// log 写入汇总日志。design 是加工设计的用时，batches 与 merge 是分批撰写各阶段的用时，均已包含在 orchestrate 中。
// read 是读取阶段的实际用时，read_total 是各数据集读取用时之和，两者之差即并行节省的时间。
func (t *unitTimings) log(ctx context.Context, title string, datasets int, total time.Duration, failed bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	requestID, _ := ctx.Value(piRequestIDKey{}).(string)
	attrs := []any{"request_id", requestID, "title", title, "datasets", datasets, "failed", failed, "total_ms", total.Milliseconds()}
	for _, stage := range unitTimingStages {
		attrs = append(attrs, stage+"_ms", t.stages[stage].Milliseconds())
	}
	slog.InfoContext(ctx, "unit preview timing", attrs...)
}
