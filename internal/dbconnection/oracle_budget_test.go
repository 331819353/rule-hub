package dbconnection

import (
	"database/sql/driver"
	"errors"
	"slices"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

func TestOracleBudgetKeysUseNativeTimestampRepresentation(t *testing.T) {
	registered := ResultTable{SortKey: []string{"STAT_MONTH", "CHANNEL_CODE"}}
	table := engine.Table{SortKeyFieldIDs: []string{"month", "channel"}, Fields: []engine.Field{
		{ID: "month", ColumnName: "STAT_MONTH", Type: "timestamp"},
		{ID: "channel", ColumnName: "CHANNEL_CODE", Type: "string"},
	}}
	for _, test := range []struct{ native, input, expression, argument string }{
		{"DATE", "2026-10-31T16:00:00Z", "TO_DATE(:2, 'YYYY-MM-DD HH24:MI:SS')", "2026-11-01 00:00:00"},
		{"TIMESTAMP(9)", "2026-10-31T16:00:00.123456789Z", "TO_TIMESTAMP(:2, 'YYYY-MM-DD HH24:MI:SS.FF9')", "2026-11-01 00:00:00.123456789"},
		{"TIMESTAMP(9) WITH TIME ZONE", "2026-10-31T16:00:00.123456789Z", "TO_TIMESTAMP_TZ(:2, 'YYYY-MM-DD HH24:MI:SS.FF9 TZH:TZM')", "2026-10-31 16:00:00.123456789 +00:00"},
		{"TIMESTAMP(6) WITH LOCAL TIME ZONE", "2026-10-31T16:00:00Z", "TO_TIMESTAMP_TZ(:2, 'YYYY-MM-DD HH24:MI:SS TZH:TZM')", "2026-10-31 16:00:00 +00:00"},
	} {
		t.Run(test.native, func(t *testing.T) {
			where, args, err := oracleBudgetKeys(registered, table, map[string]string{"STAT_MONTH": test.native},
				[][]any{{test.input, "DIRECT"}}, []any{"EAST"})
			if err != nil || !strings.Contains(where, `"STAT_MONTH" = `+test.expression) ||
				!slices.Equal(args, []any{"EAST", test.argument, "DIRECT"}) {
				t.Fatalf("Oracle key match was %s with %v (%v)", where, args, err)
			}
		})
	}
}

func TestOracleBudgetBatchRequiresGrandTotal(t *testing.T) {
	for _, includeTotal := range []bool{false, true} {
		query := func(_ string, _ []any, visit func([]driver.Value) error) error {
			if err := visit([]driver.Value{"2026-11", nil, int64(1), "100", "100", "0", "10000", "2026-11-01", int64(1)}); err != nil {
				return err
			}
			if includeTotal {
				return visit([]driver.Value{nil, nil, int64(1), "100", "100", "0", "10000", "2026-11-01", int64(1)})
			}
			return nil
		}
		_, err := readOracleBudgetBatch(query, "sales", OracleBudgetColumns{Channel: "CHANNEL_NAME", Actual: "NET_REVENUE", Budget: "BUDGET_REVENUE"},
			"period", "through", "1=1", nil, 1)
		if includeTotal && err != nil || !includeTotal && !errors.Is(err, ErrOracleBudgetSample) {
			t.Fatalf("grand total present=%v, error=%v", includeTotal, err)
		}
	}
}
