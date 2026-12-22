package platform

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// deliveryTx 只记录事务是否被放弃。
type deliveryTx struct {
	pgx.Tx
	rolledBack int
}

// Rollback 记录一次回滚。
func (tx *deliveryTx) Rollback(context.Context) error { tx.rolledBack++; return nil }

// TestRetryDelivery 核对哪些失败会用新事务重做、哪些立即返回，以及次数上限。
func TestRetryDelivery(t *testing.T) {
	cases := []struct {
		name  string
		errs  []error
		calls int
		ok    bool
	}{
		{"首次成功", []error{nil}, 1, true},
		{"超时后恢复", []error{fmt.Errorf("timeout: %w", context.DeadlineExceeded), nil}, 2, true},
		{"断线后恢复", []error{io.ErrUnexpectedEOF, &pgconn.PgError{Code: "57P01"}, nil}, 3, true},
		{"持续超时", []error{context.DeadlineExceeded, context.DeadlineExceeded, context.DeadlineExceeded, nil}, 3, false},
		{"权限已收回", []error{denied(), nil}, 1, false},
		{"数据错误", []error{&pgconn.PgError{Code: "22P02"}, nil}, 1, false},
	}
	for _, c := range cases {
		first := &deliveryTx{}
		rq := &request{r: httptest.NewRequest(http.MethodPost, "/", nil), tx: first}
		base := rq.r
		calls, begun := 0, 0
		var used []pgx.Tx
		err := retryDelivery(rq, t.Context(), time.Second, func(context.Context) (pgx.Tx, error) {
			begun++
			return &deliveryTx{}, nil
		}, func() error {
			used = append(used, rq.tx)
			calls++
			return c.errs[calls-1]
		})
		if (err == nil) != c.ok || calls != c.calls || begun != c.calls-1 || rq.r != base {
			t.Errorf("%s: err %v calls %d begun %d", c.name, err, calls, begun)
		}
		if want := min(1, begun); first.rolledBack != want {
			t.Errorf("%s: 原事务回滚 %d 次", c.name, first.rolledBack)
		}
		for i := 1; i < len(used); i++ {
			if used[i] == used[i-1] {
				t.Errorf("%s: 重试沿用了失败的事务", c.name)
			}
		}
	}

	// 单次卡住时由单次期限中断；调用方已离开时不再重试。
	rq := &request{r: httptest.NewRequest(http.MethodPost, "/", nil)}
	calls := 0
	err := retryDelivery(rq, t.Context(), 20*time.Millisecond, func(context.Context) (pgx.Tx, error) { return &deliveryTx{}, nil }, func() error {
		if calls++; calls == 1 {
			<-rq.r.Context().Done()
			return rq.r.Context().Err()
		}
		return rq.r.Context().Err()
	})
	if err != nil || calls != 2 {
		t.Error(err, calls)
	}
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	calls = 0
	if err = retryDelivery(rq, gone, time.Second, nil, func() error { calls++; return rq.r.Context().Err() }); !errors.Is(err, context.Canceled) || calls != 1 {
		t.Error(err, calls)
	}
}

// TestCallFailure 核对写入调用日志的阶段、说明与内部原因。
func TestCallFailure(t *testing.T) {
	err := fmt.Errorf("save result: %w", context.DeadlineExceeded)
	p := asProblem(err)
	stage, message, detail := callFailure(stageDeliver, err, p)
	if p.Status != 504 || p.Code != "OPERATION_TIMEOUT" || stage != stageDeliver || message != "处理超时" || detail != err.Error() {
		t.Error(p, stage, message, detail)
	}
	plain := denied()
	if stage, _, detail = callFailure("", plain, asProblem(plain)); stage != stagePrepare || detail != nil {
		t.Error(stage, detail)
	}
	long := errors.New(strings.Repeat("错", 3000) + "\x00")
	if _, _, detail = callFailure("", long, asProblem(long)); len([]rune(detail.(string))) != 1001 {
		t.Error("内部原因没有截断")
	}
}
