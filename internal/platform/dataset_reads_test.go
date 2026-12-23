package platform

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

// TestReadParallelKeepsOrderAndLimit: 结果按序号取回，同时读取数不超过上限，名额用完后归还。
func TestReadParallelKeepsOrderAndLimit(t *testing.T) {
	var slots readSlots
	slots.init(32)
	var running, peak atomic.Int32
	started := time.Now()
	results, stop := slots.readParallel(context.Background(), 12, func(_ context.Context, i int) datasetRead {
		now := running.Add(1)
		defer running.Add(-1)
		for old := peak.Load(); now > old && !peak.CompareAndSwap(old, now); old = peak.Load() {
		}
		time.Sleep(20 * time.Millisecond)
		return datasetRead{partial: &partialRead{PagesRead: i}}
	})
	for i, ch := range results {
		if got := <-ch; got.partial.PagesRead != i || got.elapsed <= 0 {
			t.Fatalf("result %d = %+v", i, got)
		}
	}
	stop()
	if peak.Load() != datasetReadWorkers || time.Since(started) > 200*time.Millisecond || len(slots.slots) != 0 {
		t.Fatalf("peak = %d, elapsed = %v, slots = %d", peak.Load(), time.Since(started), len(slots.slots))
	}
}

// TestReadParallelWithoutSlots: 名额被占满时仍由一个读取者完成全部读取。
func TestReadParallelWithoutSlots(t *testing.T) {
	var slots readSlots
	slots.init(1)
	if !slots.tryAcquire() {
		t.Fatal("one slot expected")
	}
	results, stop := slots.readParallel(context.Background(), 3, func(context.Context, int) datasetRead { return datasetRead{} })
	defer stop()
	for _, ch := range results {
		if got := <-ch; got.err != nil {
			t.Fatal(got.err)
		}
	}
}

// TestReadParallelStops: 停止后未开始的读取不再执行，异常转为错误，返回前全部读取者已退出。
func TestReadParallelStops(t *testing.T) {
	var slots readSlots
	slots.init(1)
	slots.tryAcquire()
	var calls atomic.Int32
	results, stop := slots.readParallel(context.Background(), 5, func(ctx context.Context, i int) datasetRead {
		calls.Add(1)
		if i == 0 {
			panic("broken source")
		}
		<-ctx.Done()
		return datasetRead{err: ctx.Err()}
	})
	if got := <-results[0]; got.err == nil {
		t.Fatal("a panic must become an error")
	}
	stop()
	if got := <-results[4]; !errors.Is(got.err, context.Canceled) || calls.Load() > 2 {
		t.Fatalf("err = %v, calls = %d", got.err, calls.Load())
	}
}
