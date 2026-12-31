package platform

import (
	"fmt"
	"math/big"
	"rulehub/internal/datafusion"
	"testing"
)

// roundWant 用有理数独立计算「远离零的四舍五入」，不经过被测代码。
func roundWant(x *big.Rat, places int) *big.Rat {
	scale := new(big.Rat).SetInt(datafusion.Power(places))
	scaled := new(big.Rat).Mul(new(big.Rat).Abs(x), scale)
	scaled.Add(scaled, big.NewRat(1, 2))
	whole := new(big.Int).Quo(scaled.Num(), scaled.Denom())
	out := new(big.Rat).Quo(new(big.Rat).SetInt(whole), scale)
	if x.Sign() < 0 {
		out.Neg(out)
	}
	return out
}

// TestProcessRoundWideValues 复现「取整需要超过 76 位」：多位小数相除、求增长率再取整时，取值不大，类型推算的中间位数却超限，
// 整次加工报错。修正后结果须与有理数计算逐格一致，包括负数、恰为半数、除数为零与空值。
func TestProcessRoundWideValues(t *testing.T) {
	socket := processSocket(t)
	rat := func(s string) *big.Rat {
		x, ok := new(big.Rat).SetString(s)
		if !ok {
			t.Fatal(s)
		}
		return x
	}
	rows := []body{
		{"金额": "123456789012.1234567891", "目标": "987654321.98765432101", "月1": "0.123456789012"},
		{"金额": "-55.0000000001", "目标": "7.00000000003", "月1": "3.5"},
		{"金额": "1.0000000005", "目标": "2", "月1": "-4.000000000001"},
		{"金额": "5", "目标": "0", "月1": "1"},
		{"金额": nil, "目标": "3", "月1": "1"},
	}
	input := conclusionDatasetInput{ID: "d1", Name: "明细", Columns: processColumns("金额", "目标", "月1"), Rows: rows}
	quo := func(a, b *big.Rat) *big.Rat {
		if b.Sign() == 0 {
			return nil
		}
		return new(big.Rat).Quo(a, b)
	}
	growth := func(a, b *big.Rat) *big.Rat {
		if x := quo(new(big.Rat).Sub(a, b), new(big.Rat).Abs(b)); x != nil {
			return x.Mul(x, big.NewRat(100, 1))
		}
		return nil
	}
	for _, c := range []struct {
		expr   string
		places int
		value  func(a, b, m *big.Rat) *big.Rat
	}{
		{"round(growth({金额}/{月1}, {目标}/{月1}), 2)", 2, func(a, b, m *big.Rat) *big.Rat { return growth(quo(a, m), quo(b, m)) }},
		{"growth({金额}/{月1}, {目标}/{月1})", 6, func(a, b, m *big.Rat) *big.Rat { return growth(quo(a, m), quo(b, m)) }},
		{"round({金额}/{目标}/{月1}, 10)", 10, func(a, b, m *big.Rat) *big.Rat {
			if x := quo(a, b); x != nil {
				return quo(x, m)
			}
			return nil
		}},
		{"round({金额}/{月1}*{金额}/{目标}, 0)", 0, func(a, b, m *big.Rat) *big.Rat { return quo(new(big.Rat).Mul(quo(a, m), a), b) }},
	} {
		t.Run(c.expr, func(t *testing.T) {
			out, err, reports := processOnce(t, socket, input, mcpProcessDatasetArgs{Dataset: "d1",
				Steps: processSteps(t, `{"op":"derive","field":"新列","expr":"`+c.expr+`"}`)}, nil)
			if err != nil {
				t.Fatal(err, reports)
			}
			for i, r := range rows {
				var want *big.Rat
				if r["金额"] != nil {
					want = c.value(rat(r["金额"].(string)), rat(r["目标"].(string)), rat(r["月1"].(string)))
				}
				got := out.Rows[i]["新列"]
				if want == nil {
					if got != nil {
						t.Errorf("第 %d 行应为空，实际 %v", i+1, got)
					}
					continue
				}
				// 写入结果列时统一保留 6 位小数，在表达式自身的取整之后进行。
				want = roundWant(roundWant(want, c.places), 6)
				if y, ok := new(big.Rat).SetString(fmt.Sprint(got)); !ok || y.Cmp(want) != 0 {
					t.Errorf("第 %d 行应为 %s，实际 %v", i+1, want.FloatString(10), got)
				}
			}
		})
	}
}
