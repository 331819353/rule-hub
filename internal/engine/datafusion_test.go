package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"math/rand"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// dfRow 构造一行测试数据，字段按 dfFields 的次序。
func dfRow(v ...any) []any { return v }

var dfFields = []RelColumn{{"id", "编号", "integer"}, {"k", "城市", "string"}, {"m", "月份", "date"}, {"a", "金额", "decimal"}, {"b", "目标", "decimal"}, {"ok", "有效", "boolean"}, {"at", "时间", "timestamp"}}

// dfData 是固定用例：不同小数位、去尾零、负数、零、空值、空文本、重复键、引号与超出 128 位的小数。
func dfData() [][]any {
	return [][]any{
		dfRow(1, "杭州", "2026-01-01", "1.50", "3", true, "2026-01-01T08:00:00+08:00"),
		dfRow(2, "上海", "2026-01-01", "1.255", "0.7", false, nil),
		dfRow(3, "杭州", "2026-02-01", "-2", "7", true, "2026-01-01T00:00:00Z"),
		dfRow(4, nil, nil, "0.1", nil, nil, nil),
		dfRow(5, "", "2026-02-01", nil, "-3", true, nil),
		dfRow(6, "o'k", "2026-01-15", "99999999999999999999999999.123456789012", "1.00", false, nil),
		dfRow(7, "上海", "2026-02-01", "1.2550", "-0.70", true, nil),
		dfRow(8, nil, "2026-02-01", "0", "9", true, nil),
		dfRow(9, "杭州", "2026-01-01", "1.5", "3.000", nil, nil),
	}
}

// dfRandom 生成可复现的随机数据，取值集中在少量键上，保证出现重复与并列。
func dfRandom(seed int64, n int) [][]any {
	r := rand.New(rand.NewSource(seed))
	pick := func(vs ...any) any { return vs[r.Intn(len(vs))] }
	number := func(places int) any {
		if r.Intn(8) == 0 {
			return nil
		}
		if r.Intn(12) == 0 {
			return "0.0"
		}
		v := big.NewRat(int64(r.Intn(4001)-2000), int64([]int{1, 10, 100, 1000}[r.Intn(places+1)]))
		return v.FloatString(r.Intn(3) + 3)
	}
	var out [][]any
	for i := range n {
		out = append(out, dfRow(i+1, pick("杭州", "上海", "北京", "", nil, "A", "a"), pick("2026-01-01", "2026-02-01", nil), number(3), number(1), pick(true, false, nil), nil))
	}
	return out
}

// dfResult 转为引擎接收的批次。
func dfResult(rows [][]any) Result {
	out := Result{}
	for _, f := range dfFields {
		out.Columns = append(out.Columns, Column{FieldID: f.ID, Field: f.ID, Type: f.Type})
	}
	for _, r := range rows {
		data := map[string]any{}
		for i, f := range dfFields {
			data[f.ID] = r[i]
		}
		out.Rows = append(out.Rows, Row{Data: data})
	}
	return out
}

// dfStep 与 dfPlan 简化链的书写。来源 d 为左表，r 为右表。
func dfStep(op string, args ...string) RelStep { return RelStep{Op: op, Args: args} }
func dfPlan(set string, steps ...RelStep) *Relation {
	return &Relation{Version: 1, Dataset: set, Fields: dfFields, Steps: steps}
}
func dfJoin(op string, right *Relation, args ...string) RelStep {
	return RelStep{Op: op, Args: args, Right: right}
}

// dfSocket 返回测试用服务地址。未提供时跳过，离线检查不依赖该服务。
func dfSocket(t testing.TB) string {
	path := os.Getenv("RULEHUB_TEST_DATAFUSION_SOCKET")
	if path == "" {
		t.Skip("requires RULEHUB_TEST_DATAFUSION_SOCKET")
	}
	return path
}

// dfExecute 用指定模式执行一次，返回交付的行、报错与诊断。
func dfExecute(t testing.TB, o DataFusionOptions, limits StreamLimits, q *Relation, left, right [][]any) (RelTable, error, DataFusionReport) {
	var report DataFusionReport
	o.Observe = func(r DataFusionReport) { report = r }
	ctx := WithDataFusion(WithStreamLimits(t.Context(), limits), o)
	stream, err := NewRelationStream(ctx, nil, q)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	for set, rows := range map[string][][]any{"d": left, "r": right} {
		if err = stream.Push(set, dfResult(rows)); err != nil {
			t.Fatal(err)
		}
	}
	out := RelTable{}
	err = stream.Walk(q, func(b RelTable) error {
		out.Columns = b.Columns
		out.Rows = append(out.Rows, b.Rows...)
		return nil
	})
	return out, err, report
}

// dfDump 把结果写成含类型的精确文本，用于独立于 dfSame 的第二次比较。
func dfDump(t RelTable) string {
	var b strings.Builder
	fmt.Fprintln(&b, t.Columns)
	for _, row := range t.Rows {
		for _, v := range row {
			if n, ok := v.(*big.Rat); ok {
				v = n.RatString()
			}
			fmt.Fprintf(&b, "%T:%v|", v, v)
		}
		b.WriteByte('\n')
	}
	return b.String()
}

type dfCase struct {
	name string
	q    *Relation
	fail string // 预期的业务报错，空串表示成功
	wide bool   // 固定数据的位数超出上限，预期回退
}

// dfCases 覆盖切片内的每个算子，覆盖情况由 TestDataFusionCoverage 核对。
func dfCases() []dfCase {
	r := dfPlan("r")
	budget := dfPlan("r", dfStep("aggregate", "城市", "sum(目标) AS 预算", "count(*) AS 笔数"))
	one := func(name string, steps ...RelStep) dfCase { return dfCase{name: name, q: dfPlan("d", steps...)} }
	// 集合运算的两侧：右侧列名不同，金额列小数位不同，另一列为文本与日期合并。
	pick := dfStep("select", "城市", "目标", "月份")
	other := func(steps ...RelStep) *Relation {
		return dfPlan("r", append([]RelStep{dfStep("select", "城市 AS 甲", "金额 AS 乙", "月份 AS 丙")}, steps...)...)
	}
	half := dfPlan("r", pick, dfStep("limitRows", "5"))
	cases := []dfCase{}
	for _, op := range []string{"unionRows", "unionAllRows", "intersect", "intersectAll", "except", "exceptAll"} {
		cases = append(cases,
			one("集合 "+op, pick, dfJoin(op, half)),
			one("集合后继续计算 "+op, pick, dfJoin("unionAllRows", other()), dfJoin(op, other()), dfStep("where", "目标 IS NOT NULL OR 城市 = '杭州'"), dfStep("aggregate", "城市", "count(*) AS n", "sum(目标) AS s")),
			one("排序后的集合 "+op, dfStep("orderBy", "金额 DESC", "城市"), dfStep("select", "城市"), dfJoin(op, dfPlan("r", dfStep("orderBy", "目标"), dfStep("select", "城市")))),
			one("文本与日期 "+op, dfStep("select", "城市"), dfJoin(op, dfPlan("r", dfStep("select", "月份")))),
			one("命名结果 "+op, pick, dfStep("with", "甲"), dfStep("where", "目标 > 0"), dfStep(op, "甲")))
	}
	// 每个改变行数的方法都核对三处除零：之前的步骤、右侧子链、之后的步骤。报错的步骤序号须与现有引擎相同。
	zero := func(name string, at int, op string, steps ...RelStep) dfCase {
		return dfCase{name: name, q: dfPlan("d", steps...), fail: fmt.Sprintf("第 %d 个明细步骤 %s，除数为零", at, op)}
	}
	after := dfStep("derive", "x", "1 / (目标 - 目标)")
	for _, op := range []string{"unionRows", "unionAllRows", "intersect", "intersectAll", "except", "exceptAll"} {
		cases = append(cases,
			zero("集合之前除零 "+op, 2, "derive", pick, dfStep("derive", "x", "1 / (目标 - 3)"), dfStep("drop", "x"), dfJoin(op, half)),
			zero("集合右侧除零 "+op, 2, "derive", pick, dfStep("where", "目标 > 0"), dfStep("where", "目标 > 1"), dfJoin(op, dfPlan("r", pick, dfStep("derive", "x", "1 / (目标 - 7)"), dfStep("drop", "x")))),
			zero("集合之后除零 "+op, 3, "derive", pick, dfJoin(op, half), after),
			zero("命名后除零 "+op, 4, "derive", pick, dfStep("with", "甲"), dfStep("where", "目标 > 5"), dfStep("derive", "x", "1 / (目标 - 7)"), dfStep("drop", "x"), dfStep(op, "甲")))
	}
	for _, s := range []RelStep{dfStep("distinctRows", "城市"), dfStep("distinct", "城市"), dfStep("with", "甲"),
		dfStep("rollup", "城市", "sum(目标) AS s"), dfStep("cube", "城市,月份", "sum(目标) AS s"), dfStep("groupingSets", "城市;月份", "sum(目标) AS s")} {
		last := after
		if s.Op == "rollup" || s.Op == "cube" || s.Op == "groupingSets" {
			last = dfStep("derive", "x", "1 / (s - s)")
		}
		cases = append(cases, zero("之前除零 "+s.Op, 1, "derive", dfStep("derive", "x", "1 / (目标 - 3)"), s), zero("之后除零 "+s.Op, 2, "derive", s, last))
	}
	return append(cases, []dfCase{
		one("整行去重", dfStep("select", "城市", "有效", "月份"), dfStep("distinctRows")),
		one("按列去重保留首行", dfStep("orderBy", "金额 DESC NULLS LAST"), dfStep("distinct", "城市", "月份"), dfStep("offset", "1")),
		one("小数去重忽略尾零", dfStep("distinctRows", "金额"), dfStep("derive", "率", "目标 / 7")),
		one("去重保留比率与时间列", dfStep("derive", "率", "目标 / 7"), dfStep("distinctRows", "城市"), dfStep("orderBy", "率")),
		one("比率与小数合并", dfStep("select", "城市", "金额 / 7 AS v"), dfJoin("unionAllRows", dfPlan("r", dfStep("select", "城市", "目标"))), dfStep("derive", "w", "v * 7"), dfStep("orderBy", "v")),
		one("时间列合并", dfJoin("unionAllRows", dfPlan("r"))),
		one("命名结果多次引用", dfStep("aggregate", "城市", "sum(金额) AS 总额"), dfStep("with", "汇总"), dfStep("where", "总额 > 0"), dfStep("join", "汇总", "城市", "城市", "full", "a_"), dfStep("semiJoin", "汇总", "城市", "城市"), dfStep("antiJoin", "汇总", "a_总额", "总额")),
		one("右侧子链内命名", dfJoin("join", dfPlan("r", dfStep("distinctRows", "城市"), dfStep("with", "右")), "城市", "城市", "left", "右_"), dfStep("select", "城市", "金额"), dfStep("with", "左"), dfStep("unionRows", "左")),
		one("逐级小计", dfStep("rollup", "城市,月份", "sum(金额) AS s", "avg(目标) AS v", "count(*) AS n")),
		one("交叉小计", dfStep("where", "编号 > 1"), dfStep("cube", "城市,月份,有效", "sum(金额) FILTER (WHERE 目标 > 0) AS s", "count(distinct 城市) AS n"), dfStep("where", "grouping_id <> 3"), dfStep("orderBy", "s DESC")),
		one("指定分组集", dfStep("orderBy", "城市 DESC", "金额"), dfStep("groupingSets", "城市;月份,城市;;城市", "max(金额) AS hi", "count(*) AS n"), dfStep("limitRows", "7")),
		one("空输入的小计", dfStep("limitRows", "0"), dfStep("rollup", "城市", "count(*) AS n", "sum(金额) AS s")),
		one("分组键为小数的小计", dfStep("cube", "金额,编号", "count(*) AS n")),
		one("连续改变行数", dfStep("where", "编号 > 1"), dfStep("where", "编号 < 80"), dfStep("offset", "1"), dfStep("where", "目标 IS NOT NULL"), dfStep("limitRows", "20"), dfStep("offset", "30")),
		{name: "小计内除零", q: dfPlan("d", dfStep("rollup", "城市", "count(目标 / (编号 - 3)) AS n")), fail: "第 1 个明细步骤 rollup，"},
		{name: "右侧先丢弃行时仍先报左侧", q: dfPlan("d", dfStep("derive", "x", "1 / (编号 - 1)"), dfJoin("semiJoin", dfPlan("r", dfStep("rename", "金额", "g"), dfStep("derive", "y", "1 / (编号 - 2)"), dfStep("limitRows", "3")), "编号", "编号")), fail: "第 1 个明细步骤 derive，除数为零"},
		{name: "去重前除零", q: dfPlan("d", dfStep("derive", "x", "1 / (编号 - 1)"), dfStep("distinctRows", "城市")), fail: "第 1 个明细步骤 derive，除数为零"},
		one("原样读取"),
		// 建议的纵向切片：筛选、分组汇总、关联、比率、排序。
		one("纵向切片", dfStep("where", "金额 IS NOT NULL AND 编号 > 1"), dfStep("aggregate", "城市", "sum(金额) AS 总额", "count(*) AS 行数"),
			dfJoin("join", budget, "城市", "城市", "left", "预算_"), dfStep("derive", "达成率", "case when 预算_预算 = 0 then null else 总额 / 预算_预算 end"),
			dfStep("orderBy", "达成率 DESC NULLS LAST")),
		one("比率继续参与运算", dfStep("derive", "率", "金额 / nullif(目标, 0)"), dfStep("derive", "差", "(率 - 1) * 100"), dfStep("derive", "反", "1 / nullif(率, 0)"),
			dfStep("where", "差 > -150.5 OR 反 IS NULL"), dfStep("orderBy", "差 ASC NULLS FIRST", "城市 DESC")),
		one("比率相加与比较", dfStep("derive", "x", "金额 / 3 + 编号 / 7"), dfStep("derive", "y", "case when x >= 编号 / 7 then x else -abs(x) end"), dfStep("where", "x <> 0.1 / 3"), dfStep("orderBy", "y")),
		one("除以有限小数后求和", dfStep("derive", "万元", "金额 / 10000"), dfStep("aggregate", "月份", "sum(万元) AS 合计", "avg(万元) AS 均值", "max(月份) AS 末日"), dfStep("orderBy", "均值 DESC")),
		one("平均值后筛选", dfStep("aggregate", "城市", "avg(金额) AS 均额", "avg(目标) FILTER (WHERE 有效) AS 有效均值"), dfStep("having", "均额 * 3 >= 1.5 OR 均额 IS NULL")),
		one("全表汇总", dfStep("aggregate", "", "sum(金额) AS s", "count(金额) AS n", "count(distinct 城市) AS c", "min(金额) AS lo", "max(金额) AS hi", "avg(金额) AS v")),
		one("汇总表达式与条件", dfStep("aggregate", "城市,月份", "sum(金额 * 目标) AS p", "count(distinct 目标) FILTER (WHERE 金额 > 0) AS n", "min(有效) AS e", "max(城市) AS w")),
		one("小数作分组键", dfStep("aggregate", "金额", "count(*) AS n", "sum(编号) AS s")),
		one("三值逻辑", dfStep("where", "NOT (城市 = '杭州' AND 金额 > 1) OR 有效")),
		one("空值安全比较", dfStep("where", "城市 IS DISTINCT FROM '上海' AND (目标 IS DISTINCT FROM 金额)")),
		one("比较值小数位更多", dfStep("filter", "金额", "gte", "1.25500000000000000000001")),
		one("清单", dfStep("in", "金额", "1.5", "-2", "0"), dfStep("notIn", "城市", "北京", "a")),
		one("表达式清单含空值", dfStep("where", "城市 IN ('杭州', null) OR 目标 NOT IN (3, 9)")),
		one("区间", dfStep("between", "金额", "-2", "1.255"), dfStep("notBetween", "编号", "3", "4")),
		one("空与非空", dfStep("isNotNull", "城市"), dfStep("isNull", "金额")),
		one("引号与大小写", dfStep("where", "城市 = 'o''k' OR 城市 > 'A'"), dfStep("orderBy", "城市 DESC")),
		one("选列与改名", dfStep("select", "城市", "金额 * 2 - 目标 AS 差", "coalesce(目标, 金额, 0) AS 填补", "时间", "有效"), dfStep("rename", "城市", "地区"), dfStep("drop", "有效"), dfStep("qualify", "差 < 100")),
		one("条件取值", dfStep("select", "编号", "case 城市 when '杭州' then '甲' when '上海' then '乙' else 城市 end AS 组", "case when 有效 then 金额 when 目标 > 0 then 目标 / 7 end AS v", "nullif(城市, '') AS c", "nullif(金额, 1.5) AS n"), dfStep("orderBy", "v DESC", "组 ASC NULLS FIRST")),
		one("排序后截取", dfStep("orderBy", "城市 ASC NULLS FIRST", "金额 DESC"), dfStep("offset", "2"), dfStep("limitRows", "4"), dfStep("limit", "3")),
		one("排序后汇总保留首次出现", dfStep("orderBy", "金额 DESC NULLS LAST"), dfStep("aggregate", "城市", "count(*) AS n"), dfStep("limitRows", "3")),
		one("截取为零行", dfStep("limitRows", "0"), dfStep("aggregate", "", "sum(金额) AS s", "count(*) AS n")),
		one("内关联多对多", dfJoin("join", r, "城市", "城市", "inner", "右_")),
		one("左关联", dfJoin("join", r, "城市,月份", "城市,月份", "left", "右_"), dfStep("orderBy", "右_金额")),
		one("右关联", dfJoin("join", r, "城市", "城市", "right", "右_")),
		one("全关联", dfJoin("join", r, "城市", "城市", "full", "右_"), dfStep("aggregate", "右_城市", "count(*) AS n", "sum(金额) AS s")),
		one("左关联后再全关联", dfJoin("join", budget, "城市", "城市", "left", "b_"), dfJoin("join", r, "b_笔数", "编号", "full", "右_")),
		one("数值键小数位不同", dfJoin("join", r, "金额", "目标", "inner", "右_")),
		one("存在与不存在", dfJoin("semiJoin", dfPlan("r", dfStep("filter", "有效", "true")), "城市", "城市"), dfJoin("antiJoin", dfPlan("r", dfStep("filter", "编号", "3")), "月份", "月份")),
		{name: "自关联", wide: true, q: dfPlan("d", dfJoin("join", dfPlan("d", dfStep("aggregate", "城市", "max(金额) AS 最高")), "城市", "城市", "inner", "组_"), dfStep("derive", "占最高", "金额 / nullif(组_最高, 0)"), dfStep("orderBy", "占最高 DESC", "编号"))},
		{name: "除零", q: dfPlan("d", dfStep("derive", "x", "目标 / (编号 - 1)")), fail: "第 1 个明细步骤 derive，除数为零"},
		{name: "除零后又截取", q: dfPlan("d", dfStep("derive", "x", "目标 / (编号 - 1)"), dfStep("offset", "3"), dfStep("aggregate", "", "count(*) AS n")), fail: "第 1 个明细步骤 derive，除数为零"},
		{name: "筛选条件除零", q: dfPlan("d", dfStep("limitRows", "9"), dfStep("where", "城市 = '不存在' OR 1 / (编号 - 2) > 0")), fail: "第 2 个明细步骤 where，除数为零"},
		{name: "汇总内除零", q: dfPlan("d", dfStep("aggregate", "城市", "count(目标 / (编号 - 3)) AS n")), fail: "第 1 个明细步骤 aggregate，"},
		{name: "先报左侧较早的步骤", q: dfPlan("d", dfStep("derive", "x", "1 / (编号 - 1)"), dfJoin("join", dfPlan("r", dfStep("rename", "金额", "g"), dfStep("derive", "y", "1 / (编号 - 2)")), "编号", "编号")), fail: "第 1 个明细步骤 derive，除数为零"},
		{name: "报右侧子链的步骤", q: dfPlan("d", dfJoin("join", dfPlan("r", dfStep("rename", "金额", "g"), dfStep("derive", "y", "1 / (编号 - 2)")), "编号", "编号")), fail: "第 2 个明细步骤 derive，除数为零"},
		one("短路避免除零", dfStep("derive", "x", "case when 编号 = 1 then 0 else 1 / (编号 - 1) end"), dfStep("where", "编号 = 1 OR 1 / (编号 - 1) > 0.2"), dfStep("derive", "y", "coalesce(编号, 1 / 0)")),
	}...)
}

// TestDataFusionDifferential 用固定、空表与随机数据逐值比对两套引擎。任何差异、未预期的回退或报错不同都失败。
func TestDataFusionDifferential(t *testing.T) {
	o := DataFusionOptions{Mode: EngineDual, Socket: dfSocket(t)}
	fixed := dfData()
	sets := []struct {
		name        string
		left, right [][]any
	}{{"固定", fixed, slices.Clone(fixed[1:])}, {"空表", nil, nil}, {"右侧为空", fixed, nil}, {"随机1", dfRandom(1, 60), dfRandom(2, 40)}, {"随机2", dfRandom(3, 90), dfRandom(4, 25)}}
	for _, c := range dfCases() {
		t.Run(c.name, func(t *testing.T) {
			for _, set := range sets {
				want, err, report := dfExecute(t, o, StreamLimits{}, c.q, set.left, set.right)
				if c.wide && len(set.left) == len(fixed) {
					// 固定数据含 38 位数值，两列比率的排序键放不下，须整条回退而不是降低精度。
					if err != nil || report.Compared || !strings.Contains(report.Reason, "超过 76 位") {
						t.Fatalf("应因位数回退：%+v %v", report, err)
					}
					continue
				}
				if !report.Compared || report.Mismatch != "" {
					t.Fatalf("%s：%+v 旧引擎报错 %v", set.name, report, err)
				}
				if set.name == "固定" && (c.fail == "") != (err == nil) || c.fail != "" && err != nil && !strings.Contains(err.Error(), c.fail) {
					t.Fatalf("%s：预期报错 %q，实际 %v", set.name, c.fail, err)
				}
				// 再以直接执行模式核对一遍，经过真正的交付路径，且不允许回退。
				direct := o
				direct.Mode = EngineDataFusion
				got, e, r := dfExecute(t, direct, StreamLimits{}, c.q, set.left, set.right)
				if r.Engine != "datafusion" || fmt.Sprint(e) != fmt.Sprint(err) || dfDump(got) != dfDump(want) {
					t.Fatalf("%s：直接执行不一致 %+v\n%v / %v\n%s\n%s", set.name, r, e, err, dfDump(got), dfDump(want))
				}
			}
		})
	}
}

// TestDataFusionTrace 直接执行模式须给出与现有引擎相同的逐步记录，包括中途报错之前已完成的步骤。
func TestDataFusionTrace(t *testing.T) {
	socket := dfSocket(t)
	for _, c := range dfCases() {
		var logs [2]string
		for i, mode := range []EngineMode{EngineLegacy, EngineDataFusion} {
			var report DataFusionReport
			trace := map[string]*OperatorTrace{"s1": {ID: "s1", Op: "scan"}}
			ctx := WithDataFusion(t.Context(), DataFusionOptions{Mode: mode, Socket: socket, Observe: func(r DataFusionReport) { report = r }})
			stream, err := NewRelationStream(ctx, trace, c.q)
			if err != nil {
				t.Fatal(c.name, err)
			}
			for set, rows := range map[string][][]any{"d": dfRandom(11, 70), "r": dfRandom(12, 30)} {
				if err = stream.Push(set, dfResult(rows)); err != nil {
					t.Fatal(err)
				}
			}
			// 报错的内容由差分用例核对，这里只看记录。
			_ = stream.Walk(c.q, func(RelTable) error { return nil })
			stream.Close()
			if i == 1 && report.Engine != "datafusion" {
				t.Fatal(c.name, report)
			}
			for k := range len(trace) - 1 {
				n := trace[fmt.Sprintf("r%d", k+2)]
				if n == nil || (n.Engine == "datafusion") != (i == 1) {
					t.Fatal(c.name, "记录编号或引擎标记有误")
				}
				logs[i] += fmt.Sprintln(n.ID, n.Op, n.Input, n.Output)
			}
		}
		if logs[0] != logs[1] {
			t.Errorf("%s\n%s\n%s", c.name, logs[0], logs[1])
		}
	}
}

// TestDataFusionCoverage 已迁移的算子必须至少有一个成功用例，防止新增写法缺少差分。
func TestDataFusionCoverage(t *testing.T) {
	seen := map[string]bool{}
	var visit func(*Relation)
	visit = func(q *Relation) {
		for _, s := range q.Steps {
			seen[s.Op] = true
			if s.Right != nil {
				visit(s.Right)
			}
		}
	}
	for _, c := range dfCases() {
		if c.fail == "" {
			visit(c.q)
		}
	}
	for _, op := range dfNativeSteps {
		if !seen[op] {
			t.Errorf("算子 %s 缺少成功的差分用例", op)
		}
		if _, reason := DataFusionCoverage(op); reason != "" {
			t.Errorf("算子 %s 同时登记为已迁移和未迁移", op)
		}
	}
}

// TestDataFusionFallback 核对回退的边界：不支持、服务不可用与引擎故障改用现有引擎，业务报错不回退，默认不接触服务。
func TestDataFusionFallback(t *testing.T) {
	dir, err := os.MkdirTemp("", "df")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "s")
	hits := make(chan string, 16)
	reply := make(chan []byte, 16)
	server, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	go func() {
		for {
			conn, err := server.Accept()
			if err != nil {
				return
			}
			hits <- "hit"
			_, _ = conn.Write(<-reply)
			conn.Close()
		}
	}()
	sum := dfPlan("d", dfStep("aggregate", "城市", "sum(金额) AS s"))
	run := func(mode EngineMode, socket string, q *Relation) (RelTable, error, DataFusionReport) {
		return dfExecute(t, DataFusionOptions{Mode: mode, Socket: socket, Timeout: 2 * time.Second}, StreamLimits{}, q, dfData(), nil)
	}
	want, err, report := run("", path, sum)
	if err != nil || report != (DataFusionReport{}) || len(hits) != 0 {
		t.Fatal("默认模式不应接触服务", err, report)
	}
	frame := func(kind byte, body string) []byte {
		return append([]byte{kind, 0, 0, 0, byte(len(body))}, body...)
	}
	for _, c := range []struct {
		name, reason string
		reply        []byte
	}{
		{"资源不足", "资源不足", frame('X', `{"kind":"resource"}`)}, {"崩溃", "执行失败", frame('X', `{"kind":"engine","message":"PanicException"}`)},
		{"临时空间", "临时空间不足", frame('X', `{"kind":"temp"}`)}, {"繁忙", "繁忙", frame('X', `{"kind":"busy"}`)},
		{"中断", "中断", nil}, {"结果不完整", "中断", append(frame('C', `{"step":0}`), frame('R', "xxxx")...)},
		{"步骤序号越界", "结构不符", frame('C', `{"step":9}`)},
	} {
		for _, mode := range []EngineMode{EngineDataFusion, EngineDual} {
			reply <- c.reply
			got, err, report := run(mode, path, sum)
			if err != nil || dfDump(got) != dfDump(want) || report.Engine != "legacy" || report.Compared || !strings.Contains(report.Reason, c.reason) {
				t.Fatal(c.name, mode, err, report)
			}
			<-hits
		}
	}
	got, err, report := run(EngineDataFusion, filepath.Join(dir, "none"), sum)
	if err != nil || dfDump(got) != dfDump(want) || !strings.Contains(report.Reason, "不可用") {
		t.Fatal(err, report)
	}
	// 不支持的算子在连接之前就决定回退。
	_, err, report = run(EngineDataFusion, path, dfPlan("d", dfStep("unpivot", "金额,目标", "项", "值")))
	if err != nil || !strings.Contains(report.Reason, "unpivot") || len(hits) != 0 {
		t.Fatal(err, report)
	}
	// 服务判定的业务错误照常交付，不再用现有引擎重算。
	reply <- frame('C', `{"step":1}`)
	_, err, report = run(EngineDataFusion, path, dfPlan("d", dfStep("derive", "x", "目标 / (编号 - 1)")))
	if err == nil || !errors.Is(err, errDivideByZero) || report.Engine != "datafusion" || report.Reason != "" {
		t.Fatal(err, report)
	}
}

// TestDataFusionCompile 不依赖服务：核对标识符与字面量的隔离、精度上限与不支持的写法。
func TestDataFusionCompile(t *testing.T) {
	compile := func(digits dfDigits, steps ...RelStep) (*dfProgram, error) {
		in := dfInput{cols: dfFields, rows: 1000}
		for range dfFields {
			in.digits = append(in.digits, digits)
		}
		return compileDataFusion(context.Background(), dfPlan("d", steps...), map[string]dfInput{"d": in}, map[string]string{"d": "t0"}, 1000)
	}
	p, err := compile(dfDigits{I: 9, S: 2}, dfStep("filter", "城市", `x' OR 1=1 --`), dfStep("derive", `"怪名"; DROP TABLE t0`, "金额 / 目标"))
	if err != nil || strings.Contains(p.sql, "DROP") || strings.Contains(p.sql, "城市") || !strings.Contains(p.sql, `'x'' OR 1=1 --'`) {
		t.Fatal("标识符或字面量未隔离", err)
	}
	if strings.Contains(strings.ReplaceAll(p.sql, "--'", ""), " / ") {
		t.Fatal("查询中不应执行除法")
	}
	for name, steps := range map[string][]RelStep{
		"合计超过 76 位": {dfStep("aggregate", "", "sum(金额) AS s")},
		"乘积超过 76 位": {dfStep("derive", "x", "金额 * 金额")},
	} {
		if _, err := compile(dfDigits{I: 60, S: 14}, steps...); !errors.As(err, new(dfUnsupported)) || !strings.Contains(err.Error(), name) {
			t.Fatal(name, err)
		}
	}
	for _, expr := range []string{"round(金额, 2)", "sqrt(金额)", "upper(城市)", "金额 % 3", "year(月份)"} {
		if _, err := compile(dfDigits{I: 9, S: 2}, dfStep("derive", "x", expr)); !errors.As(err, new(dfUnsupported)) {
			t.Fatal(expr, err)
		}
	}
	for _, agg := range []string{"median(金额)", "stddev(金额)", "string_agg(城市, ',')", "sum(distinct 金额)", "sum(金额 / 目标)"} {
		if _, err := compile(dfDigits{I: 9, S: 2}, dfStep("aggregate", "城市", agg+" AS x")); !errors.As(err, new(dfUnsupported)) {
			t.Fatal(agg, err)
		}
	}
}

// dfChain 随机生成一条合法的链，跟踪每一步之后仍可用的数值列与文本列。
func dfChain(r *rand.Rand) *Relation {
	nums, texts := []string{"编号", "金额", "目标"}, []string{"城市"}
	var steps []RelStep
	second := "月份" // 第二个分组键，收窄列之后改用编号
	num := func() string { return nums[r.Intn(len(nums))] }
	for i := range 2 + r.Intn(5) {
		name := fmt.Sprintf("v%d", i)
		switch r.Intn(13) {
		case 0:
			ops := []string{">", "<=", "<>", "=", "IS DISTINCT FROM"}
			steps = append(steps, dfStep("where", fmt.Sprintf("%s %s %s OR %s IS NULL", num(), ops[r.Intn(len(ops))], num(), num())))
		case 1:
			steps = append(steps, dfStep("derive", name, fmt.Sprintf("%s / nullif(%s, 0)", num(), num())))
			nums = append(nums, name)
		case 2:
			ops := []string{"+", "-", "*"}
			steps = append(steps, dfStep("derive", name, fmt.Sprintf("%s %s coalesce(%s, 0.25)", num(), ops[r.Intn(3)], num())))
			nums = append(nums, name)
		case 3:
			// 不加保护的除法，用于核对除零的判定与步骤定位。
			steps = append(steps, dfStep("derive", name, fmt.Sprintf("case when %s > 0 then 1 / %s else %s end", num(), num(), num())))
			nums = append(nums, name)
		case 4:
			steps = append(steps, dfStep("orderBy", num()+[]string{" ASC", " DESC", " DESC NULLS LAST"}[r.Intn(3)], num()+" ASC NULLS FIRST"))
		case 5:
			steps = append(steps, dfStep("limitRows", fmt.Sprint(5+r.Intn(60))), dfStep("offset", fmt.Sprint(r.Intn(4))))
		case 6:
			steps = append(steps, dfJoin("join", dfPlan("r", dfStep("select", "城市 AS 键", "金额 AS 右额")), texts[0], "键", []string{"inner", "left", "right", "full"}[r.Intn(4)], name+"_"))
			nums = append(nums, name+"_右额")
		case 7:
			steps = append(steps, dfJoin([]string{"semiJoin", "antiJoin"}[r.Intn(2)], dfPlan("r", dfStep("where", "目标 > 50")), texts[0], "城市"))
		case 8:
			steps = append(steps, dfStep("distinctRows", texts[0], []string{"编号", "金额", "目标"}[r.Intn(3)]))
		case 9:
			// 集合运算要求两侧列数相同，先收窄到固定的四列。比率列只允许直接合并。
			steps = append(steps, dfStep("select", texts[0], "编号", "金额", "目标"))
			nums, second = []string{"编号", "金额", "目标"}, "编号"
			right := dfPlan([]string{"d", "r"}[r.Intn(2)], dfStep("select", "城市", "编号", "金额", "目标"), dfStep("where", "编号 < "+fmt.Sprint(r.Intn(40))))
			steps = append(steps, dfJoin([]string{"unionRows", "unionAllRows", "intersect", "intersectAll", "except", "exceptAll"}[r.Intn(6)], right))
		case 10:
			steps = append(steps, dfStep("with", name))
			if r.Intn(2) == 0 {
				steps = append(steps, dfStep("where", num()+" > 0"))
			}
			steps = append(steps, dfStep([]string{"unionAllRows", "semiJoin"}[r.Intn(2)], name))
			if last := &steps[len(steps)-1]; last.Op == "semiJoin" {
				last.Args = append(last.Args, texts[0], texts[0])
			}
		case 11:
			op := []string{"rollup", "cube", "groupingSets"}[r.Intn(3)]
			keys := texts[0] + "," + second
			if op == "groupingSets" {
				keys = texts[0] + ";" + second + ";;" + texts[0]
			}
			steps = append(steps, dfStep(op, keys, "count(*) AS "+name+"n", "max(编号) AS "+name+"m", "min(金额) AS 金额", "sum(金额) AS "+name+"s", "avg(目标) AS 目标"))
			nums = []string{name + "m", "金额", "目标", name + "n", name + "s"}
			return dfPlan("d", append(steps, dfStep("where", "grouping_id < 3"), dfStep("orderBy", num()+" DESC"))...)
		case 12:
			steps = append(steps, dfStep("aggregate", texts[0], "count(*) AS "+name+"n", "max(编号) AS 编号", "min(金额) AS 金额", "sum(金额) AS "+name+"s", "avg(目标) AS 目标"))
			nums = []string{"编号", "金额", "目标", name + "n", name + "s"}
			return dfPlan("d", append(steps, dfStep("orderBy", num()+" DESC"))...)
		}
	}
	return dfPlan("d", steps...)
}

// TestDataFusionRandomChains 用固定种子随机组合算子。不允许任何差异，也不允许回退。
func TestDataFusionRandomChains(t *testing.T) {
	o := DataFusionOptions{Mode: EngineDual, Socket: dfSocket(t)}
	compared, failed, reasons := 0, 0, map[string]int{}
	for seed := range int64(700) {
		r := rand.New(rand.NewSource(seed))
		q := dfChain(r)
		_, err, report := dfExecute(t, o, StreamLimits{}, q, dfRandom(seed*2+100, 40), dfRandom(seed*2+101, 15))
		if report.Mismatch != "" {
			raw, _ := json.Marshal(q.Steps)
			t.Errorf("种子 %d：%s，旧引擎报错 %v\n%s", seed, report.Mismatch, err, raw)
		}
		if report.Compared {
			compared++
			if err != nil {
				failed++
			}
		} else {
			reasons[report.Reason]++
			raw, _ := json.Marshal(q.Steps)
			t.Logf("种子 %d 回退：%s\n%s", seed, report.Reason, raw)
		}
	}
	if len(reasons) > 0 {
		t.Errorf("随机链只含已迁移的写法，不应回退：%v", reasons)
	}
	t.Logf("已比对 %d 条，其中两边同样报错 %d 条", compared, failed)
	if compared < 600 || failed == 0 {
		t.Fatal("随机链的有效比对过少")
	}
}

// TestDataFusionDifference 核对比对本身能发现极小的数值差、类型差、空值与行序差异。
func TestDataFusionDifference(t *testing.T) {
	scope := newSpillScope(t.Context())
	defer scope.close()
	table := func(rows ...any) *rowStore {
		f := scope.table([]RelColumn{{"x", "x", "decimal"}})
		for _, v := range rows {
			if err := f.add([]any{v}); err != nil {
				t.Fatal(err)
			}
		}
		return f
	}
	third, near := big.NewRat(1, 3), new(big.Rat)
	near.SetString("0.33333333333333333333333333333333333333333333333333")
	for name, pair := range map[string][2]*rowStore{
		"极小差":  {table(third), table(near)},
		"空值与零": {table(nil), table(new(big.Rat))},
		"行序":   {table(third, near), table(near, third)},
		"行数":   {table(third), table(third, third)},
	} {
		if where, err := dfDifference(pair[0], pair[1]); err != nil || where == "" {
			t.Fatal(name, where, err)
		}
	}
	if where, err := dfDifference(table(third, nil), table(big.NewRat(2, 6), nil)); err != nil || where != "" {
		t.Fatal(where, err)
	}
}

// TestDataFusionCancel 取消任务时立即停止，并把取消错误交给调用方，不改用现有引擎继续计算。
func TestDataFusionCancel(t *testing.T) {
	dir, err := os.MkdirTemp("", "df")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	server, err := net.Listen("unix", filepath.Join(dir, "s"))
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	closed := make(chan struct{})
	go func() {
		conn, err := server.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		// 收到计划后不回应，此时取消，连接须随之关闭。
		buffer := make([]byte, 1)
		_, _ = conn.Read(buffer)
		cancel()
		_, _ = io.Copy(io.Discard, conn)
		close(closed)
	}()
	q := dfPlan("d", dfStep("isNotNull", "城市"))
	stream, err := NewRelationStream(WithDataFusion(ctx, DataFusionOptions{Mode: EngineDataFusion, Socket: filepath.Join(dir, "s")}), nil, q)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	if err = stream.Push("d", dfResult(dfData())); err != nil {
		t.Fatal(err)
	}
	if err = stream.Walk(q, func(RelTable) error { return nil }); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("取消后连接未关闭")
	}
}

// TestDataFusionLimits 用较小的内存池强制溢写，并核对行数预算、临时空间不足与取消。
func TestDataFusionLimits(t *testing.T) {
	socket := dfSocket(t)
	rows := dfRandom(9, 60000)
	for i := range rows {
		rows[i][1] = fmt.Sprintf("城市%d", i*7919%50000)
	}
	q := dfPlan("d", dfStep("aggregate", "城市", "sum(金额) AS s", "avg(目标) AS v"), dfJoin("join", dfPlan("r"), "城市", "城市", "full", "右_"), dfStep("orderBy", "s DESC", "右_金额"))
	o := DataFusionOptions{Mode: EngineDual, Socket: socket, Memory: 40 << 20}
	if _, err, report := dfExecute(t, o, StreamLimits{}, q, rows, rows); err != nil || !report.Compared || report.Mismatch != "" {
		t.Fatal(err, report)
	} else {
		raw, _ := json.Marshal(report)
		t.Log(string(raw))
	}
	o.Temp = 1 << 20
	if _, err, report := dfExecute(t, o, StreamLimits{}, q, rows, rows); err != nil || !strings.Contains(report.Reason, "临时空间不足") {
		t.Fatal(err, report)
	}
	// 多对多展开超过行数预算：两边都拒绝交付，不能返回截断的结果。
	o = DataFusionOptions{Mode: EngineDual, Socket: socket}
	many := dfPlan("d", dfJoin("join", dfPlan("r"), "有效", "有效", "inner", "右_"))
	if _, err, report := dfExecute(t, o, StreamLimits{Rows: 500}, many, dfRandom(5, 90), dfRandom(6, 90)); err == nil || !report.Compared || report.Mismatch != "" {
		t.Fatal(err, report)
	}
	o.Mode, o.Timeout = EngineDataFusion, time.Millisecond
	if _, err, report := dfExecute(t, o, StreamLimits{}, q, rows, rows); err != nil || !strings.Contains(report.Reason, "超时") && !strings.Contains(report.Reason, "不可用") {
		t.Fatal(err, report)
	}
}
