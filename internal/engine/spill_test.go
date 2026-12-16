package engine

import (
	"context"
	"errors"
	"math/big"
	"os"
	"strings"
	"testing"
)

// TestOperatorSpillGuards 直接核对内部编码、匿名文件、认证、取消和空间配额，不连接任何数据源。
func TestOperatorSpillGuards(t *testing.T) {
	ctx, cancel := context.WithCancel(WithStreamLimits(t.Context(), StreamLimits{TempBytes: 1 << 20}))
	defer cancel()
	scope := newSpillScope(ctx)
	defer scope.close()
	f := scope.table(nil)
	number := big.NewRat(-7, 13)
	for i := 0; i < 1026; i++ {
		if e := f.add([]any{i, nil, number, "精確值", false}); e != nil {
			t.Fatal(e)
		}
	}
	if f.file == nil || scope.res.used == 0 {
		t.Fatal("expected spill")
	}
	if _, e := os.Stat(f.file.Name()); !os.IsNotExist(e) {
		t.Fatal("file must not be visible", e)
	}
	row, e := f.at(500)
	if e != nil || row[0] != 500 || row[1] != nil || row[2].(*big.Rat).Cmp(number) != 0 || row[3] != "精確值" || row[4] != false {
		t.Fatal("bad round trip", row, e)
	}
	f.cache = [4]rowCache{}
	var b [1]byte
	if _, e = f.file.ReadAt(b[:], 0); e != nil {
		t.Fatal(e)
	}
	b[0] ^= 1
	if _, e = f.file.WriteAt(b[:], 0); e != nil {
		t.Fatal(e)
	}
	if _, e = f.at(0); e == nil || !strings.Contains(e.Error(), "认证") {
		t.Fatal("corruption accepted", e)
	}
	cancel()
	if e = f.add(nil); !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
	scope.close()
	if scope.res.used != 0 || len(scope.files) > 0 || f.file != nil {
		t.Fatal("leaked resources")
	}
	tiny := newSpillScope(WithStreamLimits(t.Context(), StreamLimits{TempBytes: 1}))
	defer tiny.close()
	table := tiny.table(nil)
	if e = table.add([]any{number}); e != nil {
		t.Fatal(e)
	}
	if e = table.spill(); e == nil || tiny.res.used > 0 {
		t.Fatal("over budget", e)
	}
	limited := newSpillScope(WithStreamLimits(t.Context(), StreamLimits{Work: 1}))
	if e = limited.res.charge(limited.ctx, 2); e == nil {
		t.Fatal("unbounded work")
	}
}
