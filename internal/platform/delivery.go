package platform

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// 交付指结论、数据或图形卡片生成之后的权限复核与保存。此前的查数和模型撰写可能已耗时数分钟，
// 因此交付单独计时，数据库短暂变慢或断线时重试，不因一次抖动丢弃已完成的结果。
const (
	deliveryBudget   = 45 * time.Second
	deliveryAttempt  = 14 * time.Second
	deliveryAttempts = 3
)

// 一次对外调用所处的阶段，失败时写入调用日志，用于判断问题出在哪一步。
const (
	stagePrepare = "prepare"
	stageLoad    = "load"
	stageCompose = "compose"
	stageDeliver = "deliver"
)

// transientDeliveryError 判断失败是否来自超时、断线或并发冲突。带有明确业务含义的错误（如权限已收回）不重试。
func transientDeliveryError(err error) bool {
	var business *problem
	if err == nil || errors.As(err, &business) {
		return false
	}
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		// 08 连接异常，40 序列化失败与死锁，53 资源不足，57 服务端中止；23505 是上一次提交恰好同时落库。
		switch pg.Code[:min(2, len(pg.Code))] {
		case "08", "40", "53", "57":
			return true
		}
		return pg.Code == "23505"
	}
	var network net.Error
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, pgx.ErrTxClosed) || errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, net.ErrClosed) || errors.As(err, &network) || pgconn.SafeToRetry(err)
}

// deliver 在 parent 之下执行复核与保存。首次使用请求已有的事务；暂时性失败时放弃该事务，用新事务完整重做一遍，
// 因此每次保存之前都重新复核权限。执行编号在各次尝试间保持不变，提交成功但回应丢失时不会重复保存。
func (s *Server) deliver(rq *request, parent context.Context, step func() error) error {
	if rq.w != nil {
		_ = http.NewResponseController(rq.w).SetWriteDeadline(time.Now().Add(deliveryBudget + 15*time.Second))
	}
	if rq.executionID == "" {
		rq.executionID = "run_" + randomToken()
	}
	return retryDelivery(rq, parent, deliveryAttempt, func(ctx context.Context) (pgx.Tx, error) { return s.store.db.Begin(ctx) }, step)
}

// retryDelivery 是 deliver 的重试过程，limit 是单次期限，begin 用于开启新事务。
func retryDelivery(rq *request, parent context.Context, limit time.Duration, begin func(context.Context) (pgx.Tx, error), step func() error) error {
	ctx, cancel := context.WithTimeout(parent, deliveryBudget)
	defer cancel()
	base := rq.r
	defer func() { rq.r = base }()
	// rollback 用独立期限结束事务，已提交的事务不受影响。
	rollback := func(tx pgx.Tx) {
		if tx == nil {
			return
		}
		done, stop := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer stop()
		_ = tx.Rollback(done)
	}
	attempt := func(fresh bool) error {
		once, stop := context.WithTimeout(ctx, limit)
		defer stop()
		if fresh {
			tx, err := begin(once)
			if err != nil {
				return err
			}
			defer rollback(tx)
			rq.tx = tx
		}
		rq.r = base.WithContext(once)
		return step()
	}
	for n := 1; ; n++ {
		started := time.Now()
		err := attempt(n > 1)
		if err == nil || n == deliveryAttempts || ctx.Err() != nil || !transientDeliveryError(err) {
			return err
		}
		slog.WarnContext(ctx, "result delivery will be retried", "requestId", rq.id, "attempt", n,
			"durationMs", time.Since(started).Milliseconds(), "error", err)
		if n == 1 {
			rollback(rq.tx)
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(time.Duration(n) * 300 * time.Millisecond):
		}
	}
}
