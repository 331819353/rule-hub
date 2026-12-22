//go:build rulehub_integration

package platform

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// deliveryTables 建立同结构的临时表，测试只写临时表，不触碰业务数据。
const deliveryTables = `CREATE TEMP TABLE IF NOT EXISTS rulehub_agent_executions (LIKE rulehub_agent_executions INCLUDING ALL);
	CREATE TEMP TABLE IF NOT EXISTS rulehub_api_key_calls (LIKE rulehub_api_key_calls INCLUDING ALL)`

// TestDeliverySurvivesStall 在真实数据库上让首次保存卡住直到超时，确认重试后保存成功且不重复，并核对失败原因写入调用日志。
func TestDeliverySurvivesStall(t *testing.T) {
	db := testSharedPostgres(t, deliveryTables)
	ctx := t.Context()
	s := &Server{store: store{db: db}}
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rq := &request{id: "req-check", tenant: &tenantState{ID: "check"}, tx: tx, executionID: "run_check",
		r: httptest.NewRequestWithContext(ctx, "POST", "/api/v1/topics/x/conclusions", nil), w: httptest.NewRecorder()}
	save := func() error {
		return s.recordAgentResult(rq, "key", "x", "conclusions", "x", &version{Version: 1, Manifest: &releaseManifest{}}, &caller{}, body{"title": "x"})
	}
	begin := func(ctx context.Context) (pgx.Tx, error) { return db.Begin(ctx) }
	calls := 0
	if err = retryDelivery(rq, ctx, 2*time.Second, begin, func() error {
		if calls++; calls == 1 {
			_, err := rq.tx.Exec(rq.r.Context(), "SELECT pg_sleep(30)")
			return err
		}
		return save()
	}); err != nil || calls != 2 {
		t.Fatal(err, calls)
	}
	// 提交成功但回应丢失后再次保存：沿用原记录。
	if rq.tx, err = db.Begin(ctx); err != nil {
		t.Fatal(err)
	}
	if err = save(); err != nil {
		t.Fatal(err)
	}
	_ = rq.tx.Rollback(ctx)
	var count int
	if err = db.QueryRow(ctx, "SELECT count(*) FROM pg_temp.rulehub_agent_executions").Scan(&count); err != nil || count != 1 {
		t.Fatal(err, count)
	}

	rq.stage, rq.degraded = stageDeliver, &degradation{items: []string{"改用备用结论"}}
	s.logAPIKeyCall(rq, "key", "x", "conclusions", time.Now(), nil, context.DeadlineExceeded)
	out, _, err := s.apiKeyLogs(rq, "key")
	if err != nil {
		t.Fatal(err)
	}
	items := out.(body)["items"].([]body)
	if len(items) != 1 || items[0]["status"] != 504 || *items[0]["errorStage"].(*string) != stageDeliver || *items[0]["errorDetail"].(*string) != context.DeadlineExceeded.Error() || *items[0]["degraded"].(*string) != "改用备用结论" {
		t.Fatalf("%+v", items)
	}
}
