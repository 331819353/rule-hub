package datafusion

import (
	"errors"
	"math"
	"math/big"

	"github.com/apache/arrow-go/v18/arrow"
	"github.com/apache/arrow-go/v18/arrow/array"
	"github.com/apache/arrow-go/v18/arrow/decimal128"
	"github.com/apache/arrow-go/v18/arrow/decimal256"
)

// 本文件负责有理数与 Arrow 定点列之间的转换。数值全程为定点整数，不经过浮点或文本解析。

// BatchRows 是一个 Arrow 批次的行数。
const BatchRows = 8192

// ErrResult 表示服务返回的结构与编译结果不符，按引擎故障处理。
var ErrResult = errors.New("DataFusion 返回的结构不符")

// Type 返回承载该位数的 Arrow 类型。
func (d Digits) Type() arrow.DataType {
	if p := d.I + d.S; p > 38 {
		return &arrow.Decimal256Type{Precision: int32(p), Scale: int32(d.S)}
	}
	return &arrow.Decimal128Type{Precision: int32(max(1, d.I+d.S)), Scale: int32(d.S)}
}

// Gauge 逐个观察一列数值，得到位数上界。
type Gauge struct {
	bits, scale int
	scales      map[int64]int
	whole       big.Int
}

// Add 计入一个数值。循环小数返回 false。
func (g *Gauge) Add(x *big.Rat) bool {
	n := x.Num()
	if !x.IsInt() {
		den := x.Denom()
		s, seen := 0, false
		if den.IsInt64() {
			s, seen = g.scales[den.Int64()]
		}
		if !seen {
			var finite bool
			if s, finite = Scale(den); !finite {
				return false
			}
			if g.scales == nil {
				g.scales = map[int64]int{}
			}
			if den.IsInt64() && len(g.scales) < 1024 {
				g.scales[den.Int64()] = s
			}
		}
		g.scale = max(g.scale, s)
		n = g.whole.Quo(n, den)
	}
	g.bits = max(g.bits, n.BitLen())
	return true
}

// Digits 由二进制位数换算十进制位数，结果不小于实际位数。
func (g *Gauge) Digits() Digits {
	return Digits{max(1, int(math.Ceil(float64(g.bits)*math.Log10(2)))), g.scale}
}

// Power 返回 10 的 s 次方。
func Power(s int) *big.Int { return new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(s)), nil) }

// AppendNumber 把有理数写入定点列。unit 为该列小数位对应的 10 的幂，分母须能整除它。
func AppendNumber(field array.Builder, x *big.Rat, unit *big.Int) {
	n := new(big.Int)
	if x.IsInt() {
		n.Mul(x.Num(), unit)
	} else {
		n.Quo(unit, x.Denom())
		n.Mul(n, x.Num())
	}
	if d, ok := field.(*array.Decimal128Builder); ok {
		d.Append(decimal128.FromBigInt(n))
	} else {
		field.(*array.Decimal256Builder).Append(decimal256.FromBigInt(n))
	}
}

// Numbers 把定点列还原为有理数。
func Numbers(a arrow.Array) (func(int) *big.Rat, error) {
	switch x := a.(type) {
	case *array.Decimal128:
		unit := Power(int(x.DataType().(*arrow.Decimal128Type).Scale))
		return func(k int) *big.Rat { return new(big.Rat).SetFrac(x.Value(k).BigInt(), unit) }, nil
	case *array.Decimal256:
		unit := Power(int(x.DataType().(*arrow.Decimal256Type).Scale))
		return func(k int) *big.Rat { return new(big.Rat).SetFrac(x.Value(k).BigInt(), unit) }, nil
	}
	return nil, ErrResult
}
