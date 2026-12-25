package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"

	"strings"
	"testing"

	"rulehub/internal/datafusion"
)

// queryOnce 在一种模式下执行一次查询，返回结果与由谁计算。
func queryOnce(t *testing.T, socket string, ds conclusionDatasetInput, args mcpQueryDatasetArgs) (body, error, []datafusion.Report) {
	t.Helper()
	t.Setenv("RULEHUB_DATAFUSION_SOCKET", socket)
	var reports []datafusion.Report
	saved := observeQueryEngine
	observeQueryEngine = func(context.Context) func(datafusion.Report) {
		return func(r datafusion.Report) { reports = append(reports, r) }
	}
	defer func() { observeQueryEngine = saved }()
	out, err := executeMCPDatasetQuery(ds, args)
	return out, err, reports
}

// queryArgs 解析查询，数字按 MCP 入口的方式转为浮点数。
func queryArgs(t *testing.T, text string) (out mcpQueryDatasetArgs) {
	t.Helper()
	if err := json.Unmarshal([]byte("{"+text+"}"), &out); err != nil {
		t.Fatal(text, err)
	}
	return out
}

// queryCases 覆盖明细、抽样、汇总、排序、分页与报错。第三项说明须重点核对的边界。
func queryCases() []processCase {
	list := []processCase{
		{"全部明细", ``, ""},
		{"选列", `"select":["金额","_row","城市","金额"],"limit":7`, ""},
		{"筛选", `"filters":[{"field":"城市","op":"eq","value":"上海"},{"expr":"{目标} >= 0"}]`, ""},
		{"筛空", `"filters":[{"field":"城市","op":"eq","value":"无"}],"orderBy":[{"field":"金额"}]`, ""},
		{"排序分页", `"orderBy":[{"field":"金额","direction":"desc"},{"field":"产品"}],"offset":3,"limit":5`, ""},
		{"超出末页", `"orderBy":[{"field":"金额"}],"offset":1000`, ""},
		{"斜杠年月排序", `"orderBy":[{"field":"期间","direction":"desc"}]`, ""},
		{"混合列排序", `"orderBy":[{"field":"混合"}]`, "混有数值与文字"},
		{"抽样", `"sample":7`, ""}, {"抽一行", `"sample":1,"orderBy":[{"field":"月2"}]`, ""}, {"抽样多于总数", `"sample":200,"filters":[{"field":"月2","op":"gt","value":4}],"offset":3`, ""},
		{"默认计数", `"groupBy":["城市"]`, ""}, {"无分组", `"metrics":[{"op":"count"},{"op":"sum","field":"金额"},{"op":"median","field":"目标"},{"op":"max","field":"产品"}]`, ""},
		{"无分组筛空", `"filters":[{"field":"城市","op":"eq","value":"无"}],"metrics":[{"op":"count"},{"op":"avg","field":"金额"},{"op":"min","field":"产品"}]`, ""},
		{"分组筛空", `"filters":[{"field":"城市","op":"eq","value":"无"}],"groupBy":["城市"]`, ""},
		{"按指标排序分页", `"groupBy":["城市","编码"],"metrics":[{"op":"sum","field":"月2","alias":"s"},{"op":"distinct","field":"产品"}],"orderBy":[{"field":"s","direction":"desc"},{"field":"_rowCount"},{"field":"编码"}],"offset":2,"limit":4`, ""},
		{"按行数排序", `"groupBy":["编码"],"orderBy":[{"field":"_rowCount","direction":"desc"}],"limit":2`, ""},
		{"分组数字的写法", `"groupBy":["目标"],"metrics":[{"op":"max","field":"目标","alias":"m"},{"op":"count","field":"城市","alias":"n"}]`, ""},
		{"斜杠年月分组", `"groupBy":["期间"],"metrics":[{"op":"max","field":"期间","alias":"m"}],"orderBy":[{"field":"期间"}]`, ""},
		{"按混合列分组再排序", `"groupBy":["混合"],"orderBy":[{"field":"混合"}]`, "混有数值与文字"},
		{"指标重名", `"groupBy":["产品"],"metrics":[{"op":"sum","field":"月1","alias":"a_3"},{"op":"sum","field":"月2","alias":"a"},{"op":"count","alias":"a"},{"op":"avg","field":"月3","alias":"产品"}]`, ""},
		{"指标与行数重名", `"groupBy":["产品"],"metrics":[{"op":"sum","field":"月1","alias":"_rowCount"}],"orderBy":[{"field":"_rowCount"}]`, ""},
		{"指标与行号重名", `"groupBy":["产品"],"metrics":[{"op":"sum","field":"月1","alias":"_sampleRows"}]`, "重名"},
		{"循环小数求和", `"metrics":[{"op":"sum","field":"期间"}]`, "非有限小数"},
		{"字段不存在", `"select":["没有"]`, "*"}, {"排序字段不存在", `"groupBy":["城市"],"orderBy":[{"field":"金额"}]`, "*"}, {"排序方向错误", `"orderBy":[{"field":"金额","direction":"up"}]`, "*"},
		{"指标错误", `"metrics":[{"op":"mode","field":"金额"}]`, "*"}, {"条件错误", `"filters":[{"field":"金额","op":"like","value":1}]`, "*"}, {"条数越界", `"limit":0`, "*"},
	}
	for _, field := range []string{"金额", "目标", "细率", "混合", "城市", "数组"} {
		for _, op := range []string{"count", "sum", "avg", "min", "max", "median", "count_distinct"} {
			reason := ""
			if field == "混合" && (op == "min" || op == "max") {
				reason = "混有数值与文字"
			}
			list = append(list, processCase{op + field, `"groupBy":["产品"],"metrics":[{"op":"` + op + `","field":"` + field + `"}]`, reason})
		}
	}
	return list
}

// TestQueryEngineDifferential 比对固定与随机的数据集查询，包括空表、单行与全空数据。校验错误在选择引擎之前给出。
func TestQueryEngineDifferential(t *testing.T) {
	socket := processSocket(t)
	index := processSnapshotCount() + 1500
	same := func(name string, ds conclusionDatasetInput, args mcpQueryDatasetArgs) {
		got, err, _ := queryOnce(t, socket, ds, args)
		checkSnapshot(t, index, name, fmt.Sprintf("%#v %v", got, err))
		index++
	}
	for _, c := range queryCases() {
		args := queryArgs(t, c.steps)
		for _, size := range []int{40, 0, 1, -1} {
			ds, _ := processInputs(7, max(size, 0))
			if size < 0 {
				ds.Rows = []body{{"城市": nil}, {}, {"城市": nil, "金额": nil}}
			}
			same(fmt.Sprintf("%s %d", c.name, size), ds, args)
		}
	}
	r := rand.New(rand.NewSource(7))
	pick := func(list ...string) string { return list[r.Intn(len(list))] }
	field := func() string { return pick(processFields...) }
	for i := range 700 {
		var parts, filters, aliases []string
		for range r.Intn(3) {
			filters = append(filters, `{"field":"`+field()+`","op":"`+pick("eq", "ne", "gt", "lte", "in", "is_null", "contains", "not_in")+`","value":`+pick(`"上海"`, `7`, `"A,B,7"`, `"2026"`, `null`, `0`)+`}`)
		}
		parts = append(parts, `"filters":[`+strings.Join(filters, ",")+`]`)
		if r.Intn(2) == 0 {
			group := field()
			aliases = append(aliases, group, "_rowCount")
			var metrics []string
			for k := range 1 + r.Intn(3) {
				metrics = append(metrics, fmt.Sprintf(`{"op":"%s","field":"%s","alias":"v%d"}`, pick("count", "sum", "avg", "min", "max", "median", "count_distinct"), field(), k))
				aliases = append(aliases, fmt.Sprintf("v%d", k))
			}
			parts = append(parts, `"groupBy":["`+group+`"],"metrics":[`+strings.Join(metrics, ",")+`]`)
		} else {
			aliases = processFields
			if r.Intn(4) == 0 {
				parts = append(parts, fmt.Sprintf(`"sample":%d`, 1+r.Intn(20)))
			}
		}
		if r.Intn(4) > 0 {
			parts = append(parts, `"orderBy":[{"field":"`+pick(aliases...)+`","direction":"`+pick("asc", "desc")+`"},{"field":"`+pick(aliases...)+`"}]`)
		}
		parts = append(parts, fmt.Sprintf(`"limit":%d,"offset":%d`, 1+r.Intn(30), r.Intn(4)*3))
		ds, _ := processInputs(int64(i), 1+r.Intn(60))
		same(fmt.Sprintf("第 %d 条 %s", i, strings.Join(parts, ",")), ds, queryArgs(t, strings.Join(parts, ",")))
	}
}

// TestQueryEngineUnavailable 服务不可用时不能返回结果，取消可追踪到原始上下文。
func TestQueryEngineUnavailable(t *testing.T) {
	ds, _ := processInputs(5, 20)
	args := queryArgs(t, `"groupBy":["城市"],"metrics":[{"op":"sum","field":"月2"}]`)
	got, err, reports := queryOnce(t, "/missing/s", ds, args)
	if got != nil || err == nil || len(reports) != 1 || !strings.Contains(reports[0].Reason, "不可用") {
		t.Fatal(got, err, reports)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	args.ctx = ctx
	if _, err, _ := queryOnce(t, "/nonexistent/s", ds, args); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
