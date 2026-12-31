package platform

import (
	"fmt"
	"math/big"
	"testing"
)

// TestQueryRoundWideValues 复现 query_dataset 报「取整需要超过 76 位」：汇总结果统一保留 6 位小数，
// 字段的小数位很长时，最普通的合计与均值也会因推算的中间位数超限而整次失败；条件中的取整相同。修正后须与有理数独立计算一致。
func TestQueryRoundWideValues(t *testing.T) {
	socket := processSocket(t)
	texts := []string{"1234567890123456.123456789012345678901234567890", "-3.500000000000000000000000000001"}
	ds := conclusionDatasetInput{ID: "d1", Name: "明细", Columns: processColumns("金额", "目标"), Rows: []body{{"金额": texts[0], "目标": "7"}, {"金额": texts[1], "目标": "2"}}}
	sum := new(big.Rat)
	for _, text := range texts {
		v, _ := new(big.Rat).SetString(text)
		sum.Add(sum, v)
	}
	for op, want := range map[string]*big.Rat{"sum": sum, "avg": new(big.Rat).Quo(sum, big.NewRat(2, 1))} {
		out, err, _ := queryOnce(t, socket, ds, queryArgs(t, `"metrics":[{"op":"`+op+`","field":"金额","alias":"v"}]`))
		if err != nil {
			t.Fatal(op, err)
		}
		if got, ok := new(big.Rat).SetString(fmt.Sprint(out["rows"].([]body)[0]["v"])); !ok || got.Cmp(roundWant(want, 6)) != 0 {
			t.Errorf("%s 应为 %s，实际 %v", op, roundWant(want, 6).FloatString(6), out["rows"])
		}
	}
	out, err, _ := queryOnce(t, socket, ds, queryArgs(t, `"filters":[{"expr":"round({金额}/{目标},4) > 1"}]`))
	if err != nil {
		t.Fatal(err)
	}
	if rows := out["rows"].([]body); len(rows) != 1 {
		t.Fatalf("只有第 1 行满足条件：%v", rows)
	}
}
