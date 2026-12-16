package platform

import (
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"

	"rulehub/internal/dbconnection"
	"rulehub/internal/engine"
)

// TestReleaseSampleOverInteractiveScanWindow 以共享 PostgreSQL 的只读序列查询提供超出扫描窗口的有序行。
// 不登记 PostgreSQL 为业务连接器，不创建表、账号或测试库，同时保留截断和扫描上限两种断言。
func TestReleaseSampleOverInteractiveScanWindow(t *testing.T) {
	db := testSharedPostgres(t, "")
	const limit = dbconnection.MaxLocalResultRows
	rows, err := db.Query(t.Context(), "SELECT id, 'org_a'::text AS org, 10::bigint AS amount FROM generate_series(1::bigint, $1::bigint) AS id ORDER BY id", limit+3)
	if err != nil {
		t.Fatal(err)
	}
	values, err := pgx.CollectRows(rows, pgx.RowToMap)
	if err != nil || len(values) != limit+3 {
		t.Fatal("unexpected sample query result", err)
	}
	src := largeMemorySource{rows: make([]engine.RawRow, len(values))}
	for i, value := range values {
		src.rows[i] = value
	}
	tables, err := src.Tables(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	table := tables[0]
	s := &Server{source: src, tables: map[string]engine.Table{table.ID: table}}
	access := grant{Organizations: []string{"org_a"}, Usable: []string{"id", "org"}, Readable: []string{"id", "org"}}
	scope := &tenantState{ID: "test", MemberGrants: map[string]map[string]grant{"reader": {table.ID: access}}}
	rq := &request{r: httptest.NewRequestWithContext(t.Context(), "POST", "/", nil), tenant: scope, account: session{user: "reader"}}
	cfg := engine.Config{Name: "Sample", DataScope: engine.Scope{TableID: table.ID}, Columns: []engine.ConfigColumn{{FieldID: "id", Label: "ID", Visible: true}}}
	sample, err := s.collectEffectSample(rq, cfg, "", 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(sample.Rows) != 3 || sample.Rows[0].Data["id"] != int64(1) || sample.Rows[2].Data["id"] != int64(3) || !sample.Truncated || sample.ScanLimited {
		t.Fatal("incorrect sample window")
	}
	cfg.LogicRules = []engine.Rule{{RuleID: "skip", Name: "Skip", Enabled: true, Order: 1, Condition: engine.Condition{FieldID: "id", Operator: "lte", Value: limit}, Action: engine.Action{Type: "dropRow"}}}
	sample, err = s.collectEffectSample(rq, cfg, "", 3)
	if err != nil || len(sample.Rows) != 0 || !sample.Truncated || !sample.ScanLimited {
		t.Fatalf("sample scan limit lost: rows %d, truncated %t, scanLimited %t, err %v", len(sample.Rows), sample.Truncated, sample.ScanLimited, err)
	}
}
