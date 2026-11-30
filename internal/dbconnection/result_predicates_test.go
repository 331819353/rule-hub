package dbconnection

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"rulehub/internal/engine"
)

func TestResultPredicatesOnlyPushSafeConditions(t *testing.T) {
	table := engine.Table{Fields: []engine.Field{
		{ID: "period", ColumnName: "period_label", Type: "string"},
		{ID: "amount", ColumnName: "total", Type: "decimal"},
	}}
	const text = "2026-11-29' OR 1=1"
	period := engine.Condition{FieldID: "period", Operator: "eq", Value: text}
	unsupported := engine.Condition{FieldID: "period", Operator: "eq", Parameter: "business_day"}
	conditions := []engine.Condition{
		{Any: []engine.Condition{period, unsupported}},
		{All: []engine.Condition{period, unsupported}},
		{FieldID: "amount", Operator: "gte", Value: "100.5000"},
	}
	filters, args := resultPredicates(table, nil, conditions, false, []any{"org_a"})
	want := []string{`(("period_label"::text COLLATE "C") = $2::text)`, `"total" >= $3::text::numeric`}
	if !slices.Equal(filters, want) || !slices.Equal(args, []any{"org_a", text, "100.5"}) {
		t.Fatalf("filters = %v, args = %v, want %v and 3 bound args", filters, args, want)
	}
}

func TestResultPredicatesUseNativeTimestampRepresentation(t *testing.T) {
	table := engine.Table{Fields: []engine.Field{
		{ID: "day", ColumnName: "stat_date", Type: "timestamp"},
	}}
	conditions := []engine.Condition{{FieldID: "day", Operator: "gte", Value: "2026-11-29T00:00:00+08:00"}}
	utcTime := time.Date(2026, 11, 28, 16, 0, 0, 0, time.UTC)
	pgColumns := []ResultColumn{{Name: "stat_date", nativeType: "timestamp"}}
	filters, args := resultPredicates(table, pgColumns, conditions, false, nil)
	if !slices.Equal(filters, []string{`"stat_date" >= $1::timestamp`}) ||
		!slices.Equal(args, []any{pgtype.Timestamp{Time: utcTime.In(engine.TimestampLocation("")), Valid: true}}) {
		t.Fatalf("PostgreSQL filters = %v, args = %v", filters, args)
	}
	pgColumns[0].nativeType = "timestamptz"
	filters, args = resultPredicates(table, pgColumns, conditions, false, nil)
	if !slices.Equal(filters, []string{`"stat_date" >= $1::timestamptz`}) ||
		!slices.Equal(args, []any{pgtype.Timestamptz{Time: utcTime, Valid: true}}) {
		t.Fatalf("PostgreSQL timestamptz filters = %v, args = %v", filters, args)
	}

	oracleColumns := []ResultColumn{{Name: "stat_date", nativeType: "DATE"}}
	filters, args = resultPredicates(table, oracleColumns, conditions, true, nil)
	if !slices.Equal(filters, []string{`"stat_date" >= TO_DATE(:1, 'YYYY-MM-DD HH24:MI:SS')`}) ||
		!slices.Equal(args, []any{"2026-11-29 00:00:00"}) {
		t.Fatalf("Oracle filters = %v, args = %v", filters, args)
	}
	oracleColumns[0].nativeType = "TIMESTAMP(6) WITH LOCAL TIME ZONE"
	filters, args = resultPredicates(table, oracleColumns, conditions, true, nil)
	if !slices.Equal(filters, []string{`"stat_date" >= TO_TIMESTAMP_TZ(:1, 'YYYY-MM-DD HH24:MI:SS TZH:TZM')`}) ||
		!slices.Equal(args, []any{"2026-11-28 16:00:00 +00:00"}) {
		t.Fatalf("Oracle timezone-aware filters = %v, args = %v", filters, args)
	}
	conditions[0].Value = "2026-11-29T00:00:00.000000001+08:00"
	filters, args = resultPredicates(table, pgColumns, conditions, false, nil)
	if len(filters)+len(args) != 0 {
		t.Fatalf("pushed a boundary PostgreSQL may round: %v, %v", filters, args)
	}
}

func TestOracleResultPredicatesDistinguishEmptyTextAndNull(t *testing.T) {
	table := engine.Table{Fields: []engine.Field{{ID: "status", ColumnName: "STATUS", Type: "string"}}}
	conditions := []engine.Condition{
		{FieldID: "status", Operator: "eq", Value: ""},
		{FieldID: "status", Operator: "neq", Value: ""},
		{FieldID: "status", Operator: "isNull"},
		{FieldID: "status", Operator: "in", Value: []string{"", "open"}},
	}
	filters, args := resultPredicates(table, nil, conditions, true, nil)
	want := []string{`1=0`, `"STATUS" IS NOT NULL`, `"STATUS" IS NULL`}
	if len(filters) != 4 || !slices.Equal(filters[:3], want) || !strings.Contains(filters[3], "IN (:1)") ||
		len(args) != 1 || string(args[0].([]byte)) != "open" {
		t.Fatalf("Oracle empty string and null filters = %v, args = %v", filters, args)
	}
}
