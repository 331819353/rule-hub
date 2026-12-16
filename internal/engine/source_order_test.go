package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"testing"
)

func TestCompleteSourceSortSpansRunsAndPreservesExactKeys(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	table := Table{OrganizationFieldID: "org", SortKeyFieldIDs: []string{"symbol", "amount"}, Fields: []Field{
		{ID: "org", Type: "string"}, {ID: "symbol", Type: "string"}, {ID: "amount", Type: "decimal"},
	}}
	// Requires multiple merge passes even at the maximum rows per sorted run.
	const count = (maxMergeInputs+1)*sourceRunSize + 5
	record := func(i int) RawRow {
		return RawRow{"org": "allowed", "symbol": "X", "amount": fmt.Sprintf("%d.00000000000000001", i)}
	}
	run := func(duplicate bool) (int, error) {
		read := func(yield func(RawRow) error) error {
			if err := yield(RawRow{"org": "other", "symbol": nil}); err != nil {
				return err
			}
			for i := count; i > 0; i-- {
				if err := yield(record(i)); err != nil {
					return err
				}
			}
			if duplicate {
				r := record(count)
				r["amount"] = r["amount"].(string) + "0"
				return yield(r)
			}
			return nil
		}
		seen := 0
		var budget SourceOrderBudget
		err := WalkSourceRowsWithBudget(context.Background(), table, []string{"allowed"}, false, read, func(row RawRow) error {
			seen++
			if row["amount"] != record(seen)["amount"] {
				t.Fatalf("record %d out of order: %v", seen, row)
			}
			return nil
		}, &budget)
		if budget.activeBytes != 0 || budget.PeakBufferBytes == 0 || budget.PeakTempBytes == 0 {
			t.Fatal("incorrect temporary file accounting", budget)
		}
		return seen, err
	}
	if n, err := run(false); err != nil || n != count {
		t.Fatalf("emitted %d rows: %v", n, err)
	}
	if _, err := run(true); err == nil {
		t.Fatal("equivalent decimal keys from different runs were accepted")
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) > 0 {
		t.Fatalf("scratch cleanup: %v %v", files, err)
	}
}

func TestCompleteSourceOrderedStreamRejectsLateFaults(t *testing.T) {
	table := Table{SortKeyFieldIDs: []string{"n"}, Fields: []Field{{ID: "n", Type: "integer"}}}
	late := errors.New("source failed after delivering a row")
	read := func(yield func(RawRow) error) error {
		if err := yield(RawRow{"n": json.Number("1")}); err != nil {
			return err
		}
		return late
	}
	if err := WalkSourceRows(context.Background(), table, nil, true, read, func(RawRow) error { return nil }); !errors.Is(err, late) {
		t.Fatalf("late error lost: %v", err)
	}
	err := WalkSourceRows(context.Background(), table, nil, true, func(yield func(RawRow) error) error {
		if err := yield(RawRow{"n": 2}); err != nil {
			return err
		}
		return yield(RawRow{"n": 1})
	}, func(RawRow) error { return nil })
	if err == nil {
		t.Fatal("accepted nonmonotonic source stream")
	}
}
