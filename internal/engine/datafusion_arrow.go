package engine

import (
	"fmt"
	"io"
	"math/big"
	"time"
	"unicode/utf8"

	"github.com/apache/arrow-go/v18/arrow"
	"github.com/apache/arrow-go/v18/arrow/array"
	"github.com/apache/arrow-go/v18/arrow/ipc"
	"github.com/apache/arrow-go/v18/arrow/memory"

	"rulehub/internal/datafusion"
)

// 本文件负责暂存行与 Arrow 之间的转换。数值全程为定点整数，不经过浮点或文本解析。

// dfMeasure 扫描一份输入，得到各数值列的位数上界。列内出现契约之外的取值类型时不支持。
func dfMeasure(f *rowStore) (dfInput, error) {
	in := dfInput{cols: f.cols, rows: f.n, digits: make([]dfDigits, len(f.cols))}
	gauges := make([]datafusion.Gauge, len(f.cols))
	err := f.scan(0, f.n, func(_ int, row []any) error {
		for i, v := range row {
			if v == nil {
				continue
			}
			ok := false
			switch x := v.(type) {
			case *big.Rat:
				ok = relNumber(f.cols[i].Type)
				if !gauges[i].Add(x) {
					return dfNo("输入含循环小数")
				}
			case string:
				ok = !relNumber(f.cols[i].Type) && f.cols[i].Type != "boolean" && f.cols[i].Type != "timestamp" && utf8.ValidString(x)
			case bool:
				ok = f.cols[i].Type == "boolean"
			case relTimestamp:
				ok = f.cols[i].Type == "timestamp"
			}
			if !ok {
				return dfNo("%s 列含其他类型的取值", f.cols[i].Type)
			}
		}
		return nil
	})
	for i := range gauges {
		in.digits[i] = gauges[i].Digits()
	}
	return in, err
}

// dfSchema 是输入表的 Arrow 结构：c0、c1… 加行号 o0。
func dfSchema(in dfInput) *arrow.Schema {
	var fields []arrow.Field
	for i, c := range in.cols {
		var t arrow.DataType = arrow.BinaryTypes.String
		if relNumber(c.Type) {
			t = in.digits[i].Type()
		} else if c.Type == "boolean" {
			t = arrow.FixedWidthTypes.Boolean
		}
		fields = append(fields, arrow.Field{Name: fmt.Sprintf("c%d", i), Type: t, Nullable: true})
	}
	return arrow.NewSchema(append(fields, arrow.Field{Name: "o0", Type: arrow.PrimitiveTypes.Int64}), nil)
}

// dfWrite 把一份输入按批写成 Arrow IPC 文件格式。服务端可直接扫描，不必再次编码。
func dfWrite(w io.Writer, f *rowStore, in dfInput) error {
	schema := dfSchema(in)
	out, err := ipc.NewFileWriter(w, ipc.WithSchema(schema))
	if err != nil {
		return err
	}
	b := array.NewRecordBuilder(memory.DefaultAllocator, schema)
	defer b.Release()
	powers := make([]*big.Int, len(in.cols))
	for i, d := range in.digits {
		powers[i] = datafusion.Power(d.S)
	}
	flush := func() error {
		rec := b.NewRecordBatch()
		defer rec.Release()
		return out.Write(rec)
	}
	err = f.scan(0, f.n, func(k int, row []any) error {
		for i, v := range row {
			field := b.Field(i)
			switch x := v.(type) {
			case nil:
				field.AppendNull()
			case *big.Rat:
				datafusion.AppendNumber(field, x, powers[i])
			case string:
				field.(*array.StringBuilder).Append(x)
			case bool:
				field.(*array.BooleanBuilder).Append(x)
			case relTimestamp:
				field.(*array.StringBuilder).Append(x.String())
			default:
				return dfNo("无法传递的取值类型 %T", v)
			}
		}
		b.Field(len(row)).(*array.Int64Builder).Append(int64(k))
		if (k+1)%datafusion.BatchRows == 0 {
			return flush()
		}
		return nil
	})
	if err != nil {
		return err
	}
	if f.n%datafusion.BatchRows != 0 || f.n == 0 {
		if err = flush(); err != nil {
			return err
		}
	}
	return out.Close()
}

// errDataFusionResult 表示服务返回的结构与编译结果不符，按引擎故障处理。
var errDataFusionResult = datafusion.ErrResult

// dfRead 逐批还原结果行。fail 为最小的出错步骤序号，0 表示没有；total 为收到的行数，含出错的行。
func dfRead(r io.Reader, t dfTable, add func([]any) error) (fail, total int, err error) {
	in, err := ipc.NewReader(r)
	if err != nil {
		return 0, 0, err
	}
	defer in.Release()
	for in.Next() {
		rec := in.RecordBatch()
		total += int(rec.NumRows())
		columns := map[string]arrow.Array{}
		for i := range int(rec.NumCols()) {
			columns[rec.ColumnName(i)] = rec.Column(i)
		}
		if t.fails {
			marks, ok := columns["e"].(*array.Int64)
			if !ok {
				return 0, 0, errDataFusionResult
			}
			for k := range marks.Len() {
				if !marks.IsNull(k) && (fail == 0 || int(marks.Value(k)) < fail) {
					fail = int(marks.Value(k))
				}
			}
			if fail > 0 {
				continue
			}
		}
		cells := make([]func(int) (any, error), len(t.cols))
		for i, f := range t.cols {
			if cells[i], err = dfCells(columns[fmt.Sprintf("c%d", i)], columns[fmt.Sprintf("d%d", i)], f); err != nil {
				return 0, 0, err
			}
		}
		for k := range int(rec.NumRows()) {
			row := make([]any, len(cells))
			for i, cell := range cells {
				if row[i], err = cell(k); err != nil {
					return 0, 0, err
				}
			}
			if err = add(row); err != nil {
				return 0, 0, err
			}
		}
	}
	return fail, total, in.Err()
}

// dfCells 返回按行取值的函数。文本复制后再返回，不引用已释放的批次内存。
func dfCells(a, den arrow.Array, f dfColumn) (func(int) (any, error), error) {
	if a == nil || f.ratio && den == nil {
		return nil, errDataFusionResult
	}
	null := func(get func(int) (any, error)) func(int) (any, error) {
		return func(k int) (any, error) {
			if a.IsNull(k) {
				return nil, nil
			}
			return get(k)
		}
	}
	if relNumber(f.Type) {
		num, err := datafusion.Numbers(a)
		if err != nil {
			return nil, err
		}
		if !f.ratio {
			return null(func(k int) (any, error) { return num(k), nil }), nil
		}
		by, err := datafusion.Numbers(den)
		if err != nil {
			return nil, err
		}
		return null(func(k int) (any, error) {
			if den.IsNull(k) {
				return nil, errDataFusionResult
			}
			d := by(k)
			if d.Sign() <= 0 {
				return nil, errDataFusionResult
			}
			return new(big.Rat).Quo(num(k), d), nil
		}), nil
	}
	if f.Type == "boolean" {
		x, ok := a.(*array.Boolean)
		if !ok {
			return nil, errDataFusionResult
		}
		return null(func(k int) (any, error) { return x.Value(k), nil }), nil
	}
	x, ok := a.(interface{ Value(int) string })
	if !ok {
		return nil, errDataFusionResult
	}
	return null(func(k int) (any, error) {
		text := string([]byte(x.Value(k)))
		if f.opaque {
			stamp, err := time.Parse(time.RFC3339Nano, text)
			return relTimestamp{stamp}, err
		}
		return text, nil
	}), nil
}
