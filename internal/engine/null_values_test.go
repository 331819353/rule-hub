package engine

import (
	"context"
	"slices"
	"testing"
)

func nullTestTable() Table {
	return Table{
		ID: "tbl_nulls", OrganizationFieldID: "org", SortKeyFieldIDs: []string{"key"},
		Fields: []Field{
			{ID: "org", Alias: "org", ColumnName: "org", Type: "string"},
			{ID: "key", Alias: "key", ColumnName: "key", Type: "integer"},
			{ID: "amount", Alias: "amount", ColumnName: "amount", Type: "decimal"},
		},
	}
}

// Registered fields are never required: a null or absent value reads as null,
// even for a field the source declared as never null.
func TestExecuteReadsNullAndAbsentFieldsAsNull(t *testing.T) {
	table := nullTestTable()
	cfg := Config{Name: "空值读取", DataScope: Scope{TableID: table.ID}, Columns: []ConfigColumn{
		{FieldID: "key", Label: "键", Visible: true},
		{FieldID: "amount", Label: "金额", Visible: true},
	}}
	rows := []RawRow{
		{"org": "allowed", "key": 2, "amount": "1.5"},
		{"org": "allowed", "key": nil, "amount": nil},
		{"org": "allowed", "key": 0},
	}
	result, err := Execute(context.Background(), cfg, table, rows, nil, Options{OrganizationIDs: []string{"allowed"}})
	if err != nil {
		t.Fatalf("null values must be accepted: %v", err)
	}
	if len(result.Rows) != 3 {
		t.Fatalf("expected every authorized row, got %d", len(result.Rows))
	}
	// Null keys sort after every value, so the order stays total and stable.
	keys := make([]any, 0, len(result.Rows))
	for _, row := range result.Rows {
		keys = append(keys, row.Data["key"])
	}
	if !slices.Equal(keys, []any{int64(0), int64(2), nil}) {
		t.Fatalf("unexpected key order %v", keys)
	}
	if result.Rows[0].Data["amount"] != nil || result.Rows[1].Data["amount"] != "1.5" || result.Rows[2].Data["amount"] != nil {
		t.Fatalf("null and absent values must both read as null: %+v", result.Rows)
	}
}

// A row whose organization value is null belongs to no authorized scope, so it
// is skipped instead of failing the read.
func TestExecuteSkipsRowsWithoutOrganizationValue(t *testing.T) {
	table := nullTestTable()
	cfg := Config{Name: "组织空值", DataScope: Scope{TableID: table.ID}, Columns: []ConfigColumn{
		{FieldID: "key", Label: "键", Visible: true},
	}}
	rows := []RawRow{
		{"org": "allowed", "key": 1},
		{"org": nil, "key": 2},
		{"key": 3},
		{"org": "other", "key": 4},
	}
	result, err := Execute(context.Background(), cfg, table, rows, nil, Options{OrganizationIDs: []string{"allowed"}})
	if err != nil || len(result.Rows) != 1 || result.Rows[0].Data["key"] != int64(1) {
		t.Fatalf("only the authorized row may remain: %+v, err %v", result.Rows, err)
	}
}

// A null key value is a valid continuation position for cursor paging.
func TestExecuteContinuesAfterNullKey(t *testing.T) {
	table := nullTestTable()
	cfg := Config{Name: "空键续页", DataScope: Scope{TableID: table.ID}, Columns: []ConfigColumn{
		{FieldID: "key", Label: "键", Visible: true},
	}}
	rows := []RawRow{{"org": "allowed", "key": 1}, {"org": "allowed", "key": nil}}
	result, err := Execute(context.Background(), cfg, table, rows, nil, Options{OrganizationIDs: []string{"allowed"}, After: []any{nil}})
	if err != nil || len(result.Rows) != 0 {
		t.Fatalf("nothing may follow a null key: %+v, err %v", result.Rows, err)
	}
}

// The ordered source walk keeps the same total order with null keys and skips
// rows without an organization value.
func TestWalkSourceRowsOrdersNullKeysLast(t *testing.T) {
	table := nullTestTable()
	read := func(yield func(RawRow) error) error {
		for _, row := range []RawRow{
			{"org": "allowed", "key": nil},
			{"org": "allowed", "key": 2},
			{"org": nil, "key": 9},
			{"org": "allowed", "key": 1},
		} {
			if err := yield(row); err != nil {
				return err
			}
		}
		return nil
	}
	var keys []any
	err := WalkSourceRows(context.Background(), table, []string{"allowed"}, false, read, func(row RawRow) error {
		keys = append(keys, row["key"])
		return nil
	})
	if err != nil {
		t.Fatalf("null keys must be accepted: %v", err)
	}
	if !slices.Equal(keys, []any{1, 2, nil}) {
		t.Fatalf("unexpected walk order %v", keys)
	}
}
