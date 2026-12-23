package platform

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"rulehub/internal/engine"
)

// 单元预览并行读取数据集。每个预览至少有一个读取者，因此不会比逐个读取更慢；多出的读取者须取得全局名额，
// 名额按平台数据库连接池大小确定。每次读取都占用一条平台连接，加工型数据集还可能再取一条，不能让并行读取占满连接池。

const (
	// datasetReadWorkers 是一次预览同时读取的数据集上限，避免压垮上游数据源。
	datasetReadWorkers = 4
	// datasetReadExtraMax 是全部预览合计可以多开的读取者上限。
	datasetReadExtraMax = 8
)

// datasetRead 是一个数据集的读取结果与耗时。
type datasetRead struct {
	sample  effectSample
	partial *partialRead
	err     error
	elapsed time.Duration
}

// readSlots 是多开读取者的全局名额，首次使用时按连接池大小建立：至少留出一半连接给其他请求。
type readSlots struct {
	once  sync.Once
	slots chan struct{}
}

func (r *readSlots) init(maxConns int) {
	r.once.Do(func() { r.slots = make(chan struct{}, min(max(maxConns/4, 1), datasetReadExtraMax)) })
}

// tryAcquire 取得一个名额；没有空闲名额时立即返回 false，由已有读取者继续完成。
func (r *readSlots) tryAcquire() bool {
	select {
	case r.slots <- struct{}{}:
		return true
	default:
		return false
	}
}

func (r *readSlots) release() { <-r.slots }

// readParallel 用一个读取者加上可取得名额的若干读取者完成 n 项读取。结果按序号放入各自的通道，
// 调用方按原顺序取用。stop 取消未完成的读取并等待全部读取者退出，返回前必须调用，避免读取越过请求的生命周期。
func (r *readSlots) readParallel(ctx context.Context, n int, read func(ctx context.Context, i int) datasetRead) (results []chan datasetRead, stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	results = make([]chan datasetRead, n)
	jobs := make(chan int, n)
	for i := range results {
		results[i] = make(chan datasetRead, 1)
		jobs <- i
	}
	close(jobs)
	one := func(i int) (out datasetRead) {
		started := time.Now()
		defer func() {
			// 读取在独立协程中执行，异常不能使整个服务退出。
			if cause := recover(); cause != nil {
				slog.Error("dataset read panicked", "cause", fmt.Sprint(cause))
				out = datasetRead{err: issue(500, "INTERNAL_ERROR", "读取数据集时出现内部错误", "")}
			}
			out.elapsed = time.Since(started)
		}()
		if err := ctx.Err(); err != nil {
			return datasetRead{err: err}
		}
		return read(ctx, i)
	}
	var wg sync.WaitGroup
	work := func(done func()) {
		defer wg.Done()
		defer done()
		for i := range jobs {
			results[i] <- one(i)
		}
	}
	for k := range min(datasetReadWorkers, n) {
		done := func() {}
		if k > 0 {
			if !r.tryAcquire() {
				break
			}
			done = r.release
		}
		wg.Add(1)
		go work(done)
	}
	return results, func() { cancel(); wg.Wait() }
}

// readAnalysisDatasets 并行读取单元的数据集。每次读取使用独立的请求副本、事务与执行预算，互不共享可变状态。
func (s *Server) readAnalysisDatasets(rq *request, cfg engine.Config, datasetIDs []string, params map[string]any) ([]chan datasetRead, func()) {
	s.reads.init(int(s.store.db.Config().MaxConns))
	base := *rq
	return s.reads.readParallel(rq.r.Context(), len(datasetIDs), func(ctx context.Context, i int) datasetRead {
		part := base
		part.r = base.r.WithContext(streamContext(ctx))
		sample, partial, err := s.readAnalysisDataset(&part, cfg, datasetIDs[i], params)
		return datasetRead{sample: sample, partial: partial, err: err}
	})
}
