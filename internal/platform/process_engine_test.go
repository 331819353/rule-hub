package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"math/rand"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"rulehub/internal/datafusion"
	"rulehub/internal/engine"
)

// processSocket 返回测试用的执行服务。没有提供时跳过，常规测试不依赖该服务：
//
//	RULEHUB_TEST_DATAFUSION_SOCKET=/run/rulehub-datafusion/engine.sock go test ./internal/platform -run ProcessEngine
func processSocket(t *testing.T) string {
	socket := os.Getenv("RULEHUB_TEST_DATAFUSION_SOCKET")
	if socket == "" {
		t.Skip("requires RULEHUB_TEST_DATAFUSION_SOCKET")
	}
	return socket
}

// processOnce 按指定套接字执行一次加工，返回结果与分段计量。
func processOnce(t *testing.T, socket string, input conclusionDatasetInput, args mcpProcessDatasetArgs, resolve mcpProcessResolver) (*processedDataset, error, []datafusion.Report) {
	t.Helper()
	t.Setenv("RULEHUB_DATAFUSION_SOCKET", socket)
	var reports []datafusion.Report
	saved := observeProcessEngine
	observeProcessEngine = func(context.Context) func(datafusion.Report) {
		return func(r datafusion.Report) { reports = append(reports, r) }
	}
	defer func() { observeProcessEngine = saved }()
	out, err := executeProcessPlan("p9", input, args, resolve, nil)
	return out, err, reports
}

// sameProcessed 逐项比较两份加工结果，包括行、列、两种血缘、步骤记录、截取前后的记录与唯一键。耗时不参与比较。
func sameProcessed(t *testing.T, name string, want, got *processedDataset, wantErr, gotErr error) bool {
	t.Helper()
	if fmt.Sprint(wantErr) != fmt.Sprint(gotErr) {
		t.Errorf("%s：报错不同\n现有：%v\n引擎：%v", name, wantErr, gotErr)
		return false
	}
	if wantErr != nil {
		return true
	}
	ok := true
	a, b := reflect.ValueOf(*want), reflect.ValueOf(*got)
	for i := range a.NumField() {
		field := a.Type().Field(i).Name
		x, y := fmt.Sprintf("%#v", a.Field(i)), fmt.Sprintf("%#v", b.Field(i))
		if field == "Steps" {
			x, y = processLogText(want.Steps), processLogText(got.Steps)
		}
		if field == "LimitTie" {
			x, y = fmt.Sprintf("%+v", want.LimitTie), fmt.Sprintf("%+v", got.LimitTie)
		}
		if x != y {
			ok = false
			t.Errorf("%s：%s 不同\n现有：%.1500s\n引擎：%.1500s", name, field, x, y)
		}
	}
	if ok && (!reflect.DeepEqual(want.Rows, got.Rows) || !reflect.DeepEqual(want.Lineage, got.Lineage) || !reflect.DeepEqual(want.JoinedLineage, got.JoinedLineage) || !reflect.DeepEqual(want.keys, got.keys)) {
		ok = false
		t.Errorf("%s：结果的结构不同", name)
	}
	return ok
}

// processLogText 列出步骤记录的全部内容与类型，去掉耗时。
func processLogText(steps []processedStepLog) string {
	var out strings.Builder
	for _, s := range steps {
		s.Detail = withoutMillis(s.Detail)
		fmt.Fprintf(&out, "%#v\n", s)
	}
	return out.String()
}

// processSteps 解析步骤。数字保留原写法，与 MCP 入口一致。
func processSteps(t *testing.T, text string) []mcpProcessStep {
	t.Helper()
	var out []mcpProcessStep
	if err := json.Unmarshal([]byte("["+text+"]"), &out); err != nil {
		t.Fatal(text, err)
	}
	return out
}

// processColumns 声明差分数据的列。
func processColumns(names ...string) []engine.Column {
	var out []engine.Column
	for _, name := range names {
		kind := "string"
		if strings.ContainsAny(name, "额标率月") {
			kind = "decimal"
		}
		out = append(out, engine.Column{Field: name, Label: name, Type: kind})
	}
	return out
}

var processFields = []string{"城市", "产品", "金额", "目标", "细率", "混合", "期间", "编码", "开始", "结束", "月1", "月2", "月3", "数组", "月份", "周", "季", "日", "序号", "列名"}

// processRows 生成差分数据：空值、空文本、空格、千分位、多种数字类型、零除数、循环小数写法与各种时间写法。
func processRows(seed int64, n int) []body {
	r := rand.New(rand.NewSource(seed))
	pick := func(list ...any) any { return list[r.Intn(len(list))] }
	money := func() any {
		v := r.Intn(200000) - 40000
		return pick(nil, fmt.Sprintf("%d.%02d", v/100, r.Intn(100)), json.Number(fmt.Sprintf("%d.5", v)), v, "1,200.50", "1.0", "", fmt.Sprint(v), "1200.5", 0)
	}
	rows := make([]body, n)
	for i := range rows {
		rows[i] = body{
			"城市": pick("上海", "杭州", "苏州", "Nanjing", "nanjing", nil, "", " ", "上海 "),
			"产品": pick("A", "B", "C", "ΑΣ", "x'y", `"q"`),
			"金额": money(),
			"目标": pick(0, "0", "3", 7, "100.25", nil, json.Number("-4"), "0.00"),
			"细率": pick("0.12345678", "1.0000005", "-0.0000004", "2", nil, "0.3333335"),
			"混合": pick("10", "9", "1a", nil, 2, "x", ""),
			"期间": pick("2026/01", "2026/02", "2026/03", "2026/3", nil, "2026/01", "2026/02"),
			"编码": pick("007", "7", "1E3", "1000", "0010", "12"),
			"开始": pick("2026-01-01", "2026-01-02 08:30", "2026/01/05", "2026-01-03T10:00:00Z", nil, "未知", ""),
			"结束": pick("2026-01-04", "2026-01-02 20:15:30", "2025-12-31", nil, time.Date(2026, 1, 9, 3, 4, 5, 6, time.UTC)),
			"月1": pick("1", "2.5", 3, nil, "-7"), "月2": pick("4", "5", "6.25"), "月3": pick("0", "9", nil, "8.125"),
			"数组": pick([]any{"a", 1.5}, nil, map[string]any{"k": "v"}, true),
		}
		// 新增的字段另用一个随机序列，不改变前面各列的取值。
		d := rand.New(rand.NewSource(seed*1000 + int64(i)))
		some := func(list ...any) any { return list[d.Intn(len(list))] }
		rows[i]["月份"] = some("2026-01", "2025-12", "2025-01", "202602", "2026年1月", "2025年12月", nil, "", " 2026-01 ", "2026-13", json.Number("202601"))
		rows[i]["周"] = some("2026-W01", "2025-W52", "2025-W01", "2026w2", "2026w1", "2020-W53", "2021-W01", "2026-W60")
		rows[i]["季"] = some("2026Q1", "2025Q4", "2025Q1", "2026-q2", "2026-q1", 2026, "2025", "未知")
		rows[i]["日"] = some("2026-01-01", "2025-12-31", "2025-01-01", "2026/3/1", "2026/2/28", "2024-02-29", "2023-02-28", "2026-02-30")
		// 40 行时不超过列数上限，62 行时超过。
		rows[i]["序号"] = i*7%61 + 1 + i/61*100
		rows[i]["列名"] = some("甲", "乙", "丙", "城市")
		if r.Intn(6) == 0 {
			// 缺少字段与取值为空要分别保留。
			delete(rows[i], "金额")
		}
	}
	return rows
}

// processInputs 是差分用的一组数据集：d1 为主数据，d2 有同值重复键与空键，d3 与 d1 同源，d4 同键取值冲突，d5 带关联血缘。
func processInputs(seed int64, n int) (conclusionDatasetInput, mcpProcessResolver) {
	main := conclusionDatasetInput{ID: "d1", Name: "明细", Dataset: "x", Unit: "u", Columns: processColumns(processFields...), Rows: processRows(seed, n)}
	list := []conclusionDatasetInput{
		main,
		{ID: "d2", Name: "城市维表", Columns: processColumns("城市", "区域", "预算额", "编码"), Rows: []body{
			{"城市": "上海", "区域": "华东", "预算额": "100", "编码": "7"}, {"城市": "杭州", "区域": "华东", "预算额": json.Number("80.50"), "编码": "1000"},
			{"城市": nil, "区域": "未知", "预算额": nil, "编码": "0010"}, {"城市": "上海", "区域": "华东", "预算额": "100.0", "编码": "8"}, {"城市": "", "区域": "空白", "预算额": 5, "编码": nil}}},
		{ID: "p1", Name: "汇总", Columns: processColumns("产品", "目标额"), Rows: []body{{"产品": "A", "目标额": "3"}, {"产品": "B", "目标额": nil}, {"产品": "x'y", "目标额": "7.25"}},
			lineage: [][]int{{3, 1}, {2}, {5, 4}}, lineageSource: "d1", lineageSourceName: "明细"},
		{ID: "d4", Name: "冲突", Columns: processColumns("产品", "说明", "预算额"), Rows: []body{{"产品": "C", "说明": "甲", "预算额": 1}, {"产品": "B", "说明": "乙", "预算额": "1"}, {"产品": "B", "说明": "丙", "预算额": "1.0"}, {"产品": "C", "说明": "丁", "预算额": 2}}},
		{ID: "p5", Name: "带关联", Columns: processColumns("城市", "期间", "人数额"), Rows: []body{{"城市": "上海", "期间": "2026/01", "人数额": 1}, {"城市": "Nanjing", "期间": "2026/2", "人数额": "2"}},
			lineage: [][]int{{1, 2}, {3}}, lineageSource: "d7", lineageSourceName: "人员", joinedLineage: []map[string][]int{{"d8": {4, 6}, "d1": {1}}, nil}, joinedNames: map[string]string{"d8": "组织", "d1": "明细"}},
	}
	return main, func(id string) (conclusionDatasetInput, bool) {
		i := slices.IndexFunc(list, func(in conclusionDatasetInput) bool { return in.ID == id })
		if i < 0 {
			return conclusionDatasetInput{}, false
		}
		return list[i], true
	}
}

// processCase 是一条固定的加工链。第三项说明须重点核对的边界。
type processCase struct{ name, steps, reason string }

const (
	cityTotals = `{"op":"aggregate","groupBy":["城市"],"metrics":[{"op":"sum","field":"金额","alias":"合计"},{"op":"count","alias":"笔数"}]}`
	sortTotals = `{"op":"sort","orderBy":[{"field":"合计","direction":"desc"}]}`
)

// processCases 覆盖每个步骤与每条现有口径。
func processCases() []processCase {
	filter := func(c string) string { return `{"op":"filter","conditions":[` + c + `]}` }
	derive := func(expr string) string { return `{"op":"derive","field":"新列","expr":"` + expr + `"}` }
	metric := func(op, field string) string {
		return `{"op":"aggregate","groupBy":["产品"],"metrics":[{"op":"` + op + `","field":"` + field + `","alias":"v"}]}`
	}
	list := []processCase{
		{"多条件", `{"op":"filter","match":"any","conditions":[{"field":"城市","op":"eq","value":"上海"},{"field":"金额","op":"gt","value":100},{"expr":"{目标} > 3 and not ({月1} == 1)"}]}`, ""},
		{"汇总后排序截取", cityTotals + `,` + sortTotals + `,{"op":"limit","count":2}`, ""},
		{"截取并列", `{"op":"derive","field":"档","cases":[{"when":[{"field":"金额","op":"gt","value":0}],"value":2}],"default":1},{"op":"sort","orderBy":[{"field":"档","direction":"desc"}]},{"op":"limit","count":3}`, ""},
		{"截取并列跨取整", `{"op":"sort","orderBy":[{"field":"月2"}]},{"op":"derive","field":"月2","expr":"round({月2}, 0)"},{"op":"limit","count":4}`, ""},
		{"截取两次", `{"op":"sort","orderBy":[{"field":"目标"}]},{"op":"limit","count":9},{"op":"limit","count":4}`, ""},
		{"截取后筛选", `{"op":"limit","count":9},` + filter(`{"field":"产品","op":"ne","value":"A"}`), ""},
		{"分组后筛选", cityTotals + `,` + filter(`{"field":"合计","op":"gt","value":100}`) + `,` + filter(`{"field":"笔数","op":"gte","value":2}`), ""},
		{"多级汇总", `{"op":"aggregate","groupBy":["城市","产品"],"metrics":[{"op":"sum","field":"金额","alias":"合计"},{"op":"max","field":"产品","alias":"末"}]},{"op":"aggregate","groupBy":["产品"],"metrics":[{"op":"avg","field":"合计","alias":"均"},{"op":"count_distinct","field":"城市","alias":"城市数"},{"op":"min","field":"合计","alias":"最低"}]}`, ""},
		{"无分组汇总", `{"op":"aggregate","metrics":[{"op":"sum","field":"金额","alias":"a"},{"op":"avg","field":"目标","alias":"b"},{"op":"median","field":"目标","alias":"c"},{"op":"count","field":"城市","alias":"d"},{"op":"min","field":"产品","alias":"e"},{"op":"max","field":"金额","alias":"f"}]}`, "金额"},
		{"筛空后汇总", filter(`{"field":"产品","op":"eq","value":"无此产品"}`) + `,{"op":"aggregate","metrics":[{"op":"sum","field":"金额","alias":"a"},{"op":"count","alias":"n"},{"op":"min","field":"产品","alias":"e"}]}`, ""},
		{"筛空后分组", filter(`{"field":"产品","op":"eq","value":"无此产品"}`) + `,` + cityTotals + `,` + sortTotals, ""},
		{"比率之和", `{"op":"aggregate","groupBy":["产品"],"metrics":[{"op":"ratio_of_sums","field":"金额","denominator":"目标","scale":100,"alias":"率"},{"op":"ratio_of_sums","field":"月1","denominator":"月2","alias":"比"}]}`, ""},
		{"选列", `{"op":"select","fields":["金额","城市","数组"]}`, ""},
		{"选列后汇总", `{"op":"select","fields":["金额","城市"]},` + cityTotals, ""},
		{"关联", `{"op":"join","with":"d2","on":[{"left":"城市"}],"fields":["区域","预算额"]},{"op":"aggregate","groupBy":["区域"],"metrics":[{"op":"sum","field":"预算额","alias":"预算"},{"op":"count","alias":"n"}]}`, ""},
		{"内关联", `{"op":"join","with":"d2","how":"inner","on":[{"left":"城市"}],"prefix":"r_"},{"op":"derive","field":"差","expr":"{r_预算额} - {目标}"},{"op":"sort","orderBy":[{"field":"差"},{"field":"r_区域","direction":"desc"}]}`, ""},
		{"同源关联", `{"op":"join","with":"p1","on":[{"left":"产品"}]},{"op":"limit","count":7}`, ""},
		{"编码关联", `{"op":"join","with":"d2","on":[{"left":"编码"}],"fields":["区域"]}`, ""},
		{"多键关联", `{"op":"join","with":"p5","on":[{"left":"城市"},{"left":"期间"}]},{"op":"join","with":"d2","on":[{"left":"城市"}],"fields":["区域"]},{"op":"aggregate","groupBy":["区域"],"metrics":[{"op":"sum","field":"人数额","alias":"人数"}]},{"op":"join","with":"d2","on":[{"left":"区域"}],"fields":["编码"],"prefix":"x_"}`, "*"},
		{"键冲突", `{"op":"join","with":"d4","on":[{"left":"产品"}]}`, ""},
		{"用不到的键不报冲突", filter(`{"field":"产品","op":"eq","value":"A"}`) + `,{"op":"join","with":"d4","on":[{"left":"产品"}]}`, ""},
		{"只带同值字段不冲突", filter(`{"field":"产品","op":"eq","value":"B"}`) + `,{"op":"join","with":"d4","on":[{"left":"产品"}],"fields":["预算额"]}`, ""},
		{"汇总后关联冲突", `{"op":"aggregate","groupBy":["产品"],"metrics":[{"op":"count","alias":"n"}]},{"op":"sort","orderBy":[{"field":"n"}]},{"op":"join","with":"d4","on":[{"left":"产品"}]}`, ""},
		{"关联后再汇总两次", `{"op":"join","with":"p5","on":[{"left":"城市"}],"fields":["人数额"]},` + strings.Replace(cityTotals, `"合计"}`, `"合计"},{"op":"max","field":"人数额","alias":"人数"}`, 1) + `,{"op":"aggregate","metrics":[{"op":"sum","field":"合计","alias":"总"},{"op":"sum","field":"人数","alias":"人"}]}`, ""},
		// 本轮锁定、暂不修改的五项口径。
		{"斜杠年月分组", `{"op":"aggregate","groupBy":["期间"],"metrics":[{"op":"sum","field":"月2","alias":"v"}]}`, ""},
		{"斜杠年月筛选", filter(`{"field":"期间","op":"in","value":"2026/01,2026/3"}`), ""},
		{"斜杠年月排序", `{"op":"sort","orderBy":[{"field":"期间"}]}`, ""},
		{"斜杠年月最值", metric("max", "期间") + `,{"op":"sort","orderBy":[{"field":"v","direction":"desc"}]}`, ""},
		{"斜杠年月比较", filter(`{"field":"期间","op":"gte","value":"2026/02"}`), "非有限小数"},
		{"编码并组", `{"op":"aggregate","groupBy":["编码"],"metrics":[{"op":"count","alias":"n"},{"op":"count_distinct","field":"编码","alias":"m"}]}`, ""},
		{"混合列分组", `{"op":"aggregate","groupBy":["混合"],"metrics":[{"op":"sum","field":"混合","alias":"v"},{"op":"count","field":"混合","alias":"n"},{"op":"count_distinct","field":"混合","alias":"m"}]}`, ""},
		{"混合列排序", `{"op":"sort","orderBy":[{"field":"混合"}]}`, "混有数值与文字"},
		{"混合列最值", metric("max", "混合"), "混有数值与文字"},
		{"逐步取整", `{"op":"derive","field":"三分之一","expr":"1/{月2}/3"},{"op":"derive","field":"还原","expr":"{三分之一}*3*{月2}"},{"op":"derive","field":"同式","expr":"1/{月2}/3*3*{月2}"}`, ""},
		// 分类。
		{"分类取列", `{"op":"derive","field":"取","cases":[{"when":[{"field":"产品","op":"eq","value":"A"}],"value":"{月1}"},{"when":[{"field":"产品","op":"eq","value":"B"}],"value":0}],"default":null},{"op":"aggregate","groupBy":["取"],"metrics":[{"op":"sum","field":"取","alias":"v"},{"op":"max","field":"取","alias":"m"}]}`, ""},
		{"分类混合再分组", `{"op":"derive","field":"类","cases":[{"when":[{"field":"目标","op":"gt","value":0}],"value":"高"},{"when":[{"field":"目标","op":"is_null"}],"value":"{混合}"}],"default":3},{"op":"aggregate","groupBy":["类"],"metrics":[{"op":"count","alias":"n"}]}`, ""},
		{"分类混合再排序", `{"op":"derive","field":"类","cases":[{"when":[{"field":"目标","op":"gt","value":0}],"value":"高"}],"default":3},{"op":"sort","orderBy":[{"field":"类"}]}`, "混有数值与文字"},
		{"分类文字比较", `{"op":"derive","field":"类","cases":[{"when":[{"field":"目标","op":"gt","value":0}],"value":" 高 "}],"default":"低"},` + filter(`{"expr":"{类} == \"高\""}`), ""},
		{"多个新列后改写", `{"op":"derive","field":"月1","expr":"round({月1})"},{"op":"derive","field":"细率","expr":"{细率}"},` + derive("{月1}+{细率}"), ""},
		{"算出的数值按文字匹配", derive("{月2}*2") + `,` + filter(`{"field":"新列","op":"contains","value":"1"}`), "按文字比较"},
		{"算出的数值等值", derive("{月2}*2") + `,` + filter(`{"field":"新列","op":"in","value":["8",10,"x"]}`), ""},
		{"取整位数取自字段", derive("round({金额}, {月2})"), "不固定"},
		{"超过 76 位", derive("{细率}*{细率}*{细率}*{细率}*{细率}*{细率}*{细率}*{细率}*{细率}*{细率}"), "76 位"},
		{"常数循环小数", derive("{月2} * (1/3) + 2/3"), ""},
		// 校验失败时保留错误原文。
		{"字段不存在", cityTotals + `,` + filter(`{"field":"目标","op":"gt","value":1}`), "未通过校验"},
		{"列重名", derive("1") + `,` + derive("2"), "未通过校验"},
		{"条件写法错误", filter(`{"field":"目标","op":"like","value":1}`), "未通过校验"},
	}
	for _, field := range []string{"城市", "金额", "混合", "期间", "数组", "编码", "结束"} {
		for _, op := range []string{"is_null", "is_not_null"} {
			list = append(list, processCase{field + op, filter(`{"field":"` + field + `","op":"` + op + `"}`), ""})
		}
		for _, value := range []string{`null`, `"上海"`, `""`, `"7"`, `1200.5`, `"1/3"`, `["上海",null,"7"]`} {
			for _, op := range []string{"eq", "ne", "in", "not_in"} {
				list = append(list, processCase{field + op + value, filter(`{"field":"` + field + `","op":"` + op + `","value":` + value + `}`), ""})
			}
		}
	}
	for _, value := range []string{`"n"`, `"NAN"`, `" "`, `""`, `null`, `1`, `"'"`} {
		for _, op := range []string{"contains", "not_contains", "starts_with", "ends_with"} {
			list = append(list, processCase{"文字" + op + value, filter(`{"field":"城市","op":"` + op + `","value":` + value + `},{"field":"金额","op":"not_contains","value":` + value + `}`), ""})
		}
	}
	for _, value := range []string{`"9"`, `"上海"`, `10`, `null`, `"-4"`, `"1/3"`} {
		for _, op := range []string{"gt", "gte", "lt", "lte"} {
			for _, field := range []string{"混合", "目标", "城市"} {
				list = append(list, processCase{field + op + value, filter(`{"field":"` + field + `","op":"` + op + `","value":` + value + `}`), ""})
			}
		}
	}
	for _, expr := range []string{"{金额}", "{金额} / {目标}", "round({金额} / {目标}, 2)", "round({金额}*100, 0)", "round({细率}, 7)", "round({细率})", "-{细率}", "abs({金额} - {目标})", "pct({金额}, {目标})", "growth({金额}, {目标})",
		"round(growth({金额}, {目标}), 1)", "min({月1}, {月2}, {月3})", "max({月1}, {月2}/{目标}, {月3})", "range_max(1, 2, {月1}, {月2}, {月3})", "range_min({月1}, 3, {月1}, {月2}, {月3})", "range_min(3, 1, {月1}, {月2}, {月3})",
		"pick({月1}, {月1}, {月2}, {月3})", "pick(4, {月1}, {月2}, {月3})", "is_null({金额})", "is_not_null({金额}/{目标})", "if({金额} > {目标}, {月1}, {月2}/{目标})", "if({金额}, 1, null)", "{金额} >= {目标}", "{开始} <= {结束}", "{开始} != {结束}",
		"days_between({开始}, {结束})", "round(hours_between({开始}, {结束}), 3)", "not ({目标} > 0) or {月1} == 3", "({金额} > 1) + ({目标} < 5)", "{月1} and {月3}", "if({城市} == \\\"上海\\\", 1, 0)", "{产品} != \\\"A\\\"", "1/0 + {月2}",
		"({金额}/{目标} + {月1}/{目标}) / ({月2}/{目标})", "round({金额}/{目标}, 11)", "round({金额}, 1/2)", "{混合} + 1", "{城市} + 1", "{数组} + 1", "10000/7", "{月2} == {月2}/1"} {
		list = append(list, processCase{"公式 " + expr, derive(expr) + `,{"op":"sort","orderBy":[{"field":"新列","direction":"desc"}]}`, ""})
	}
	for _, op := range []string{"sum", "avg", "median", "min", "max", "count", "count_distinct"} {
		for _, field := range []string{"目标", "细率", "月3", "产品"} {
			list = append(list, processCase{op + field, metric(op, field), ""})
		}
	}
	return append(list, analysisCases()...)
}

// analysisCases 覆盖窗口、同环比与行转列。
func analysisCases() (list []processCase) {
	add := func(name, reason string, steps ...string) {
		list = append(list, processCase{name, strings.Join(steps, ","), reason})
	}
	window := func(partition, order, fns string) string {
		return `{"op":"window","partitionBy":[` + partition + `],"orderBy":[` + order + `],"windows":[` + fns + `]}`
	}
	keep := `{"op":"filter","conditions":[{"field":"产品","op":"in","value":"A,B"}]}`
	none := `{"op":"filter","conditions":[{"field":"产品","op":"eq","value":"无"}]}`
	byMoney := `{"field":"月2"},{"field":"金额","direction":"desc"}`
	for _, fn := range []string{"row_number", "rank", "dense_rank", "partition_count"} {
		one := `{"fn":"` + fn + `","alias":"w"}`
		for _, partition := range []string{``, `"产品"`, `"城市","编码"`, `"期间"`, `"混合"`, `"数组"`} {
			add(fn+partition, "", window(partition, byMoney, one))
		}
		add(fn+"降序", "", keep, window(`"城市"`, `{"field":"月1","direction":"desc"}`, one), `{"op":"filter","conditions":[{"field":"w","op":"lte","value":2}]}`)
		add(fn+"按斜杠年月", "", window(`"城市"`, `{"field":"期间"}`, one))
		add(fn+"按混合列", "混有数值与文字", window(``, `{"field":"混合"}`, one))
		add(fn+"筛空", "", none, window(`"城市"`, byMoney, one))
	}
	for _, fn := range []string{"cumsum", "lag", "lead", "share", "partition_sum", "partition_avg", "partition_min", "partition_max", "run_id", "run_length"} {
		for _, field := range []string{"金额", "目标", "细率", "月3", "混合", "城市", "数组"} {
			add(fn+field, "", window(`"产品"`, byMoney, `{"fn":"`+fn+`","field":"`+field+`","alias":"w"}`))
		}
		add(fn+"后续计算", "", window(``, byMoney, `{"fn":"`+fn+`","field":"目标","alias":"w"}`), `{"op":"derive","field":"再","expr":"{w} * 2 + {月2}"}`, `{"op":"sort","orderBy":[{"field":"w"},{"field":"再","direction":"desc"}]}`, `{"op":"limit","count":5}`)
		add(fn+"筛空", "", none, window(``, byMoney, `{"fn":"`+fn+`","field":"目标","alias":"w"}`))
		add(fn+"汇总之后", "", cityTotals, window(``, `{"field":"合计","direction":"desc"}`, `{"fn":"`+fn+`","field":"笔数","alias":"w"},{"fn":"`+fn+`","field":"合计","alias":"v"}`))
		loop := "非有限小数"
		if fn == "lag" || fn == "lead" {
			loop = ""
		}
		add(fn+"斜杠年月", loop, window(`"产品"`, byMoney, `{"fn":"`+fn+`","field":"期间","alias":"w"}`))
	}
	add("错位多行", "", window(`"产品"`, byMoney, `{"fn":"lag","field":"期间","alias":"a","offset":3},{"fn":"lead","field":"混合","alias":"b","offset":2},{"fn":"lead","field":"城市","alias":"c","offset":100000}`), `{"op":"aggregate","groupBy":["b"],"metrics":[{"op":"count","field":"a","alias":"n"},{"op":"max","field":"a","alias":"m"}]}`)
	add("分类再错位", "", `{"op":"derive","field":"类","cases":[{"when":[{"field":"目标","op":"gt","value":0}],"value":"{月1}"}],"default":3}`, window(`"产品"`, byMoney, `{"fn":"lag","field":"类","alias":"w"}`), `{"op":"derive","field":"再","expr":"{w} + 1"}`)
	add("占比换算", "", window(`"产品"`, ``, `{"fn":"share","field":"月2","alias":"a","scale":1},{"fn":"share","field":"月1","alias":"b","scale":"1/3"},{"fn":"share","field":"月1","alias":"c","scale":0}`))
	add("占比除零", "", `{"op":"derive","field":"零","expr":"{月2} - {月2}"}`, window(`"产品"`, ``, `{"fn":"share","field":"零","alias":"a"}`))
	add("连续段", "", `{"op":"derive","field":"达标","expr":"{月2} > 4"}`, window(`"产品"`, `{"field":"月1"}`, `{"fn":"run_id","field":"达标","alias":"段"},{"fn":"run_length","field":"达标","alias":"长"},{"fn":"run_length","field":"目标","alias":"另"}`), `{"op":"filter","conditions":[{"field":"段","op":"is_not_null"}]}`, `{"op":"aggregate","groupBy":["产品","段"],"metrics":[{"op":"max","field":"长","alias":"v"}]}`)
	add("窗口两次", "", window(`"产品"`, byMoney, `{"fn":"cumsum","field":"月2","alias":"a"}`), window(`"城市"`, `{"field":"a"}`, `{"fn":"rank","alias":"b"},{"fn":"cumsum","field":"a","alias":"c"}`))
	add("名次取前三再关联", "", window(`"城市"`, `{"field":"月2","direction":"desc"}`, `{"fn":"rank","alias":"名次"}`), `{"op":"filter","conditions":[{"field":"名次","op":"lte","value":3}]}`, `{"op":"join","with":"d2","on":[{"left":"城市"}],"fields":["区域"]}`, `{"op":"sort","orderBy":[{"field":"名次"}]}`, `{"op":"limit","count":3}`)
	add("窗口缺少排序", "未通过校验", window(``, ``, `{"fn":"rank","alias":"w"}`))

	// 期间换算表按现有函数生成，这里覆盖各种写法、无法识别、空值与重复。
	periods := func(field string) string {
		return `{"op":"aggregate","groupBy":["产品","` + field + `"],"metrics":[{"op":"sum","field":"月2","alias":"v"},{"op":"min","field":"城市","alias":"城"},{"op":"count","alias":"n"}]}`
	}
	compare := func(partition, period, fields, mode string) string {
		return `{"op":"compare_period","partitionBy":[` + partition + `],"period":"` + period + `","fields":[` + fields + `],"mode":"` + mode + `"}`
	}
	for _, mode := range []string{"mom", "yoy"} {
		for _, field := range []string{"月份", "周", "季", "日"} {
			add(mode+field, "", periods(field), compare(`"产品"`, field, `"v"`, mode))
		}
		add(mode+"多字段", "", periods("月份"), compare(`"产品"`, "月份", `"v","n","城"`, mode), `{"op":"sort","orderBy":[{"field":"月份","direction":"desc"}]}`, `{"op":"filter","conditions":[{"field":"月份","op":"contains","value":"2026"}]}`)
		add(mode+"基期为负", "", `{"op":"aggregate","groupBy":["月份"],"metrics":[{"op":"sum","field":"金额","alias":"v"},{"op":"min","field":"目标","alias":"低"}]}`, compare(``, "月份", `"v","低"`, mode))
		add(mode+"键重复", "", compare(`"产品"`, "月份", `"月2"`, mode))
		add(mode+"键重复且无分区", "", keep, compare(``, "月份", `"月2","目标"`, mode))
		add(mode+"筛空", "", none, compare(`"产品"`, "月份", `"月2"`, mode))
		add(mode+"斜杠年月", "", `{"op":"aggregate","groupBy":["期间"],"metrics":[{"op":"sum","field":"月2","alias":"v"}]}`, compare(``, "期间", `"v"`, mode))
		add(mode+"全部无法识别", "", `{"op":"aggregate","groupBy":["城市"],"metrics":[{"op":"sum","field":"月2","alias":"v"}]}`, compare(``, "城市", `"v"`, mode))
		add(mode+"基期为零", "", periods("月份"), `{"op":"derive","field":"零","expr":"if({n} > 1, 0, {v})"}`, compare(`"产品"`, "月份", `"零"`, mode), `{"op":"derive","field":"再","expr":"{零`+map[string]string{"mom": "_环比", "yoy": "_同比"}[mode]+`} / 3"}`)
	}
	add("期间为算出的数值", "按文字比较", `{"op":"aggregate","groupBy":["产品"],"metrics":[{"op":"sum","field":"月2","alias":"v"}]}`, `{"op":"derive","field":"p","expr":"202601"}`, compare(`"产品"`, "p", `"v"`, "mom"))
	add("环比再关联冲突", "", periods("月份"), compare(`"产品"`, "月份", `"v"`, "mom"), `{"op":"join","with":"d4","on":[{"left":"产品"}]}`)
	add("环比方式错误", "未通过校验", compare(``, "月份", `"月2"`, "qoq"))

	pivot := func(group, field, metric, more string) string {
		return `{"op":"pivot","groupBy":[` + group + `],"field":"` + field + `","metrics":[` + metric + `]` + more + `}`
	}
	for _, op := range []string{"count", "sum", "avg", "min", "max", "median"} {
		for _, field := range []string{"金额", "目标", "细率"} {
			add("转列"+op+field, "", pivot(`"城市"`, "产品", `{"op":"`+op+`","field":"`+field+`"}`, ""))
		}
		add("转列无分组"+op, "", pivot(``, "月份", `{"op":"`+op+`","field":"月1"}`, `,"prefix":"m_"`))
		add("转列筛空"+op, "", none, pivot(`"城市"`, "产品", `{"op":"`+op+`","field":"月1"}`, ""))
	}
	add("转列比率", "", pivot(`"编码"`, "城市", `{"op":"ratio_of_sums","field":"金额","denominator":"目标","scale":100}`, `,"prefix":"率_"`))
	for _, field := range []string{"混合", "期间", "编码", "数组", "金额"} {
		add("转列取值"+field, "", pivot(`"产品"`, field, `{"op":"count"}`, ""))
	}
	add("转列取算出的数值", "", `{"op":"derive","field":"档","expr":"round({月2} / {目标})"}`, pivot(`"产品"`, "档", `{"op":"sum","field":"档"}`, ""))
	add("转列混合最值", "混有数值与文字", pivot(`"产品"`, "城市", `{"op":"max","field":"混合"}`, ""))
	add("转列后继续", "", pivot(`"城市","产品"`, "编码", `{"op":"sum","field":"月2"}`, `,"prefix":"c"`), `{"op":"derive","field":"差","expr":"{c7} - {c007}"}`, `{"op":"sort","orderBy":[{"field":"差"}]}`, `{"op":"aggregate","groupBy":["产品"],"metrics":[{"op":"sum","field":"差","alias":"v"},{"op":"max","field":"c12","alias":"w"}]}`)
	add("转列两次", "", pivot(`"城市","编码"`, "产品", `{"op":"sum","field":"月2"}`, ""), pivot(`"编码"`, "城市", `{"op":"max","field":"A"}`, `,"prefix":"x"`))
	add("转列过多", "", pivot(``, "序号", `{"op":"count"}`, ""))
	add("转列重名", "", pivot(`"城市"`, "列名", `{"op":"count"}`, ""))
	add("转列前先报冲突", "", `{"op":"join","with":"d4","on":[{"left":"产品"}]}`, pivot(``, "序号", `{"op":"count"}`, ""))
	add("分类最值全空后计算", "", `{"op":"derive","field":"类","cases":[{"when":[{"field":"产品","op":"eq","value":"A"}],"value":null}],"default":5}`, `{"op":"aggregate","groupBy":["产品"],"metrics":[{"op":"max","field":"类","alias":"v"}]}`, `{"op":"derive","field":"再","expr":"{v} + 1"}`)
	return list
}

// withoutMillis 去掉每次运行不同的耗时，以及只供编排提示的名称取最值记录（由 TestNamePicks 核对）。
func withoutMillis(detail body) body {
	out := maps.Clone(detail)
	delete(out, "millis")
	delete(out, namePickKey)
	return out
}

// processDigest 保留行列类型、血缘和步骤说明，忽略耗时。
func processDigest(v *processedDataset) string {
	a := reflect.ValueOf(*v)
	var b strings.Builder
	for i := range a.NumField() {
		switch a.Type().Field(i).Name {
		case "Steps":
			b.WriteString(processLogText(v.Steps))
		case "LimitTie":
			fmt.Fprintf(&b, "%+v", v.LimitTie)
		default:
			fmt.Fprintf(&b, "%#v", a.Field(i))
		}
	}
	return b.String()
}

// checkProcess 使用已保存的业务结果核对一次加工，包含原有的报错。
func checkProcess(t *testing.T, i int, name string, got *processedDataset, err error, reports []datafusion.Report) {
	t.Helper()
	if len(reports) != 1 || reports[0].Engine != "datafusion" {
		t.Fatal(name, err, reports)
	}
	text := fmt.Sprint(err)
	if err == nil {
		text = processDigest(got)
	}
	checkSnapshot(t, i, name, text)
}

// TestProcessEngineDifferential 逐条验证固定链，覆盖空输入、单行、缺失字段与透视。
func TestProcessEngineDifferential(t *testing.T) {
	socket := processSocket(t)
	i := 0
	for _, c := range processCases() {
		args := mcpProcessDatasetArgs{Dataset: "d1", Steps: processSteps(t, c.steps)}
		for _, size := range []int{40, 0, 1, -1, 70} {
			if size == 70 && !strings.Contains(c.steps, "pivot") {
				continue
			}
			input, resolve := processInputs(7, max(size, 0))
			if size < 0 {
				input.Rows = []body{{"城市": nil}, {}, {"城市": nil, "金额": nil}}
			}
			got, err, reports := processOnce(t, socket, input, args, resolve)
			checkProcess(t, i, fmt.Sprintf("%s %d", c.name, size), got, err, reports)
			i++
		}
	}
}

// processSnapshotCount 固定用例覆盖四种输入，行转列另加一种较大的输入。
func processSnapshotCount() int {
	n := 0
	for _, c := range processCases() {
		n += 4
		if strings.Contains(c.steps, "pivot") {
			n++
		}
	}
	return n
}

// TestProcessEngineKeepsCurrentRules 验证空值与精度口径。
func TestProcessEngineKeepsCurrentRules(t *testing.T) {
	socket := processSocket(t)
	rows := []body{{"期间": "2026/01", "编码": "007", "混合": "10", "值": "1"}, {"期间": "2026/02", "编码": "7", "混合": "9", "值": "3"}, {"期间": "2026/03", "编码": "1E3", "混合": "1a", "值": "7"},
		{"期间": "2025/05", "编码": "1000", "混合": nil, "值": nil}, {"期间": "2430/06", "编码": "1/2", "混合": "", "值": "0"}, {"期间": nil, "编码": "2/4", "混合": nil, "值": "x"}}
	input := conclusionDatasetInput{ID: "d1", Columns: testColumns(rows[:1]), Rows: rows}
	column := func(p *processedDataset, field string) string {
		var out []string
		for _, r := range p.Rows {
			out = append(out, fmt.Sprint(r[field]))
		}
		return strings.Join(out, " ")
	}
	for _, c := range []struct{ steps, field, want string }{
		// 斜杠年月是日期写法，不能当作分数，按时间先后排序。
		{`{"op":"filter","conditions":[{"field":"期间","op":"contains","value":"2026"}]},{"op":"sort","orderBy":[{"field":"期间"}]}`, "期间", "2026/01 2026/02 2026/03"},
		// 当作分数时相等的年月（2025/05 与 2430/06）与编码（1/2 与 2/4）各自成组；数值相等的编码并为一组，取首个写法。
		{`{"op":"aggregate","groupBy":["期间"],"metrics":[{"op":"count","alias":"n"}]}`, "期间", "2026/01 2026/02 2026/03 2025/05 2430/06 <nil>"},
		{`{"op":"aggregate","groupBy":["编码"],"metrics":[{"op":"count","alias":"n"}]}`, "编码", "007 1E3 1/2 2/4"},
		// 混合列保留空值与空串的先后，先按数值，再按文字，避免循环比较。
		{`{"op":"sort","orderBy":[{"field":"混合"}]}`, "混合", "<nil> <nil>  9 10 1a"},
		// 每步按 6 位小数取整，下一步在取整后的数值上继续。
		{`{"op":"derive","field":"a","expr":"{值}/3"},{"op":"derive","field":"b","expr":"{a}*3"}`, "b", "0.999999 3 6.999999 <nil> 0 <nil>"},
		{`{"op":"derive","field":"b","expr":"{值}/3*3"}`, "b", "1 3 7 <nil> 0 <nil>"},
		// 除数为零得空值；空文本计入非空个数。
		{`{"op":"derive","field":"b","expr":"6/{值}"}`, "b", "6 2 0.857143 <nil> <nil> <nil>"},
		{`{"op":"aggregate","metrics":[{"op":"count","field":"混合","alias":"n"}]}`, "n", "4"},
	} {
		{
			got, err, _ := processOnce(t, socket, input, mcpProcessDatasetArgs{Steps: processSteps(t, c.steps)}, nil)
			if err != nil {
				t.Fatal(c.steps, err)
			}
			if text := column(got, c.field); text != c.want {
				t.Errorf("%s\n得到 %s\n应为 %s", c.steps, text, c.want)
			}
		}
	}
}

// randomProcess 按固定种子生成一条加工链。columns 随步骤更新，使多数链可以执行；少数链有意触发报错。
func randomProcess(r *rand.Rand) string {
	numbers := []string{"金额", "目标", "细率", "月1", "月2", "月3"}
	texts := []string{"城市", "产品", "编码", "期间", "混合"}
	pick := func(list []string) string { return list[r.Intn(len(list))] }
	number := func() string {
		if len(numbers) == 0 {
			return "0"
		}
		return "{" + pick(numbers) + "}"
	}
	field := func() string {
		if len(numbers) == 0 || len(texts) > 0 && r.Intn(2) == 0 {
			return pick(texts)
		}
		return pick(numbers)
	}
	period := pick([]string{"月份", "周", "季", "日", "期间"})
	fresh := 0
	name := func() string { fresh++; return fmt.Sprintf("新%d", fresh) }
	condition := func() string {
		if len(numbers) > 0 && r.Intn(3) == 0 {
			return `{"expr":"` + number() + pick([]string{" > ", " <= ", " == ", " != "}) + pick([]string{number(), "3", number() + " / " + number(), "abs(" + number() + ")"}) + `"}`
		}
		op := pick([]string{"eq", "ne", "gt", "lte", "in", "not_in", "is_null", "is_not_null", "contains", "not_contains", "starts_with", "gte"})
		value := pick([]string{`"上海"`, `"7"`, `0`, `100`, `"A,B,7"`, `"A"`, `"2026/01"`, `null`, `["上海","A",3]`, `"9"`})
		return `{"field":"` + field() + `","op":"` + op + `","value":` + value + `}`
	}
	formula := func() string {
		a, b, c := number(), number(), number()
		return pick([]string{a + " + " + b, a + " - " + b + " * 2", a + " / " + b, "round(" + a + " / " + b + " * 100, 2)", "pct(" + a + ", " + b + ")", "round(growth(" + a + ", " + b + "), 1)", "if(" + a + " > " + b + ", " + a + ", " + c + ")",
			"max(" + a + ", " + b + ", " + c + ")", "min(" + a + ", " + b + ")", "abs(" + a + ")", "round(" + a + ")", "is_null(" + a + ")", "pick(2, " + a + ", " + b + ")", "(" + a + " + " + b + ") / (" + c + " + 1)"})
	}
	var steps []string
	for range 1 + r.Intn(5) {
		switch r.Intn(13) {
		case 0, 1:
			match := pick([]string{"all", "any"})
			steps = append(steps, `{"op":"filter","match":"`+match+`","conditions":[`+condition()+`,`+condition()+`]}`)
		case 2, 3:
			n := name()
			if r.Intn(3) == 0 {
				value := pick([]string{`"高"`, `1`, `null`, `"{` + field() + `}"`})
				steps = append(steps, `{"op":"derive","field":"`+n+`","cases":[{"when":[`+condition()+`],"value":`+value+`},{"when":[`+condition()+`],"value":"中"}],"default":"低"}`)
				texts = append(texts, n)
			} else {
				steps = append(steps, `{"op":"derive","field":"`+n+`","expr":"`+formula()+`"}`)
				numbers = append(numbers, n)
			}
		case 4, 5:
			var groups, metrics, next []string
			for range r.Intn(3) {
				if f := field(); !slices.Contains(groups, f) {
					groups = append(groups, f)
				}
			}
			for range 1 + r.Intn(3) {
				op, n := pick([]string{"sum", "avg", "count", "min", "max", "median", "count_distinct", "ratio_of_sums"}), name()
				source := field()
				if op != "count" && op != "count_distinct" && op != "min" && op != "max" && len(numbers) > 0 {
					source = pick(numbers)
				}
				extra := ""
				if op == "ratio_of_sums" {
					extra = `,"scale":100,"denominator":"` + field() + `"`
				}
				metrics = append(metrics, `{"op":"`+op+`","field":"`+source+`","alias":"`+n+`"`+extra+`}`)
				next = append(next, n)
			}
			list, _ := json.Marshal(groups)
			steps = append(steps, `{"op":"aggregate","groupBy":`+string(list)+`,"metrics":[`+strings.Join(metrics, ",")+`]}`)
			numbers, texts, period = next, groups, ""
		case 6:
			order := `{"field":"` + field() + `","direction":"` + pick([]string{"asc", "desc"}) + `"}`
			if len(numbers) > 0 {
				order = `{"field":"` + pick(numbers) + `","direction":"` + pick([]string{"asc", "desc"}) + `"},` + order
			}
			steps = append(steps, `{"op":"sort","orderBy":[`+order+`]}`)
			if r.Intn(2) == 0 {
				steps = append(steps, fmt.Sprintf(`{"op":"limit","count":%d}`, 1+r.Intn(20)))
			}
		case 7:
			n := pick([]string{"d2", "p1", "d4", "p5"})
			key := map[string]string{"d2": "城市", "p1": "产品", "d4": "产品", "p5": "城市"}[n]
			brought := map[string]string{"d2": "预算额", "p1": "目标额", "d4": "预算额", "p5": "人数额"}[n]
			if !slices.Contains(texts, key) {
				continue
			}
			prefix := name()
			steps = append(steps, `{"op":"join","with":"`+n+`","how":"`+pick([]string{"left", "inner"})+`","prefix":"`+prefix+`","on":[{"left":"`+key+`"}],"fields":["`+brought+`"]}`)
			numbers = append(numbers, prefix+brought)
		case 9, 10:
			var fns, next []string
			for range 1 + r.Intn(3) {
				fn, n := pick([]string{"row_number", "rank", "dense_rank", "cumsum", "lag", "lead", "share", "partition_sum", "partition_avg", "partition_min", "partition_max", "partition_count", "run_id", "run_length"}), name()
				source := field()
				if fn != "lag" && fn != "lead" && len(numbers) > 0 {
					source = pick(numbers)
				}
				fns = append(fns, fmt.Sprintf(`{"fn":"%s","field":"%s","alias":"%s","offset":%d}`, fn, source, n, 1+r.Intn(3)))
				next = append(next, n)
			}
			order := `{"field":"` + field() + `","direction":"` + pick([]string{"asc", "desc"}) + `"}`
			if len(numbers) > 0 && r.Intn(3) > 0 {
				order = `{"field":"` + pick(numbers) + `"}`
			}
			partition := ""
			if r.Intn(3) > 0 {
				partition = `"` + field() + `"`
			}
			steps = append(steps, `{"op":"window","partitionBy":[`+partition+`],"orderBy":[`+order+`],"windows":[`+strings.Join(fns, ",")+`]}`)
			numbers = append(slices.Clone(numbers), next...)
		case 11:
			if period == "" || len(numbers) == 0 {
				continue
			}
			value, key := pick(numbers), field()
			mode := pick([]string{"mom", "yoy"})
			if r.Intn(4) > 0 {
				// 多数情况先汇总到每期一行，否则必然因期间重复而报错。
				n := name()
				steps = append(steps, `{"op":"aggregate","groupBy":["`+key+`","`+period+`"],"metrics":[{"op":"`+pick([]string{"sum", "max", "count"})+`","field":"`+value+`","alias":"`+n+`"}]}`)
				numbers, texts, value = []string{n}, []string{key}, n
			}
			steps = append(steps, `{"op":"compare_period","partitionBy":["`+key+`"],"period":"`+period+`","fields":["`+value+`"],"mode":"`+mode+`"}`)
			suffix := map[string][]string{"mom": {"_上期", "_环比"}, "yoy": {"_同期", "_同比"}}[mode]
			numbers = append(slices.Clone(numbers), value+suffix[0], value+suffix[1])
			period = ""
		case 12:
			if len(numbers) == 0 {
				continue
			}
			key, prefix := field(), name()+"_"
			steps = append(steps, `{"op":"pivot","groupBy":["`+key+`"],"field":"`+field()+`","prefix":"`+prefix+`","metrics":[{"op":"`+pick([]string{"sum", "avg", "count", "min", "max", "median"})+`","field":"`+pick(numbers)+`"}]}`)
			// 列名取决于数据，后续只用分组字段；常见取值的列以较大机会存在。
			numbers, texts, period = nil, []string{key}, ""
			if r.Intn(4) == 0 {
				numbers = []string{prefix + pick([]string{"A", "上海", "7"})}
			}
		case 8:
			keep := slices.Concat(numbers, texts)
			r.Shuffle(len(keep), func(i, j int) { keep[i], keep[j] = keep[j], keep[i] })
			keep = keep[:max(1, len(keep)*2/3)]
			list, _ := json.Marshal(keep)
			steps = append(steps, `{"op":"select","fields":`+string(list)+`}`)
			gone := func(f string) bool { return !slices.Contains(keep, f) }
			numbers, texts = slices.DeleteFunc(slices.Clone(numbers), gone), slices.DeleteFunc(slices.Clone(texts), gone)
			period = ""
		}
	}
	if len(steps) == 0 {
		return randomProcess(r)
	}
	return strings.Join(steps, ",")
}

// TestProcessEngineRandom 比对固定种子生成的随机链。
func TestProcessEngineRandom(t *testing.T) {
	socket := processSocket(t)
	r := rand.New(rand.NewSource(20260101))
	offset := processSnapshotCount()
	for i := range 1500 {
		text := randomProcess(r)
		input, resolve := processInputs(int64(i), 1+r.Intn(60))
		args := mcpProcessDatasetArgs{Dataset: "d1", Steps: processSteps(t, text)}
		got, err, reports := processOnce(t, socket, input, args, resolve)
		checkProcess(t, offset+i, text, got, err, reports)
	}
}

// TestProcessEngineSegments 核对组合算子展开、脚本分段、未声明字段与唯一键。每个脚本只执行一次。
func TestProcessEngineSegments(t *testing.T) {
	socket := processSocket(t)
	input, resolve := processInputs(3, 30)
	input.keys = keyTracker{locked: true, keys: [][]string{{"城市", "产品"}}}
	flow := engine.CustomOperator{Code: "top", Name: "前几名", Version: 1, Parameters: []engine.ScriptParameter{{Name: "个数", Type: "number", Default: 3}}, Flow: []map[string]any{
		{"op": "aggregate", "groupBy": []any{"产品"}, "metrics": []any{map[string]any{"op": "sum", "field": "月2", "alias": "合计"}}},
		{"op": "sort", "orderBy": []any{map[string]any{"field": "合计", "direction": "desc"}}}, {"op": "limit", "count": "{input:个数}"}}}
	calls := 0
	script := engine.CustomOperator{Code: "echo", Name: "照抄", Version: 1, Script: "x"}
	set := &scriptSet{ctx: t.Context(), list: []engine.CustomOperator{flow, script}, run: func(_ context.Context, task scriptTask) (scriptResult, error) {
		calls++
		out := scriptResult{Rows: task.Rows}
		for _, name := range processFields {
			out.Columns = append(out.Columns, name)
		}
		return out, nil
	}}
	composite := `{"op":"custom","operator":"top","version":1,"args":{"个数":2}}`
	echo := `{"op":"custom","operator":"echo","version":1}`
	for _, c := range []struct {
		steps    string
		segments int
	}{
		{composite, 1}, {`{"op":"filter","conditions":[{"field":"月2","op":"gt","value":4}]},` + composite + `,{"op":"derive","field":"倍","expr":"{合计}*2"}`, 1}, {composite + `,{"op":"limit","count":1}`, 1},
		{`{"op":"filter","conditions":[{"field":"月2","op":"gt","value":4}]},` + echo + `,` + cityTotals, 2}, {echo, 0}, {`{"op":"limit","count":5},` + echo + `,{"op":"sort","orderBy":[{"field":"目标"}]}`, 2},
	} {
		args := mcpProcessDatasetArgs{Dataset: "d1", Steps: processSteps(t, c.steps)}
		if err := set.bind(args.Steps); err != nil {
			t.Fatal(err)
		}
		calls = 0
		got, err, reports := processOnce(t, socket, input, args, resolve)
		expectedCalls := 0
		if strings.Contains(c.steps, echo) {
			expectedCalls = 1
		}
		if err != nil || got == nil || calls != expectedCalls || len(reports) != c.segments {
			t.Fatal(c.steps, err, calls, reports)
		}
		if strings.Contains(c.steps, composite) && len(got.Rows) > 2 {
			t.Fatal(c.steps, got.Rows)
		}
		for _, r := range reports {
			if r.Engine != "datafusion" || r.Reason != "" {
				t.Fatal(c.steps, r)
			}
		}
	}
	// 组合算子内部由数据引起的报错，须指明是其中第几步。
	repeated := engine.CustomOperator{Code: "mom", Name: "环比", Version: 1, Flow: []map[string]any{
		{"op": "filter", "conditions": []any{map[string]any{"field": "产品", "op": "is_not_null"}}}, {"op": "compare_period", "period": "月份", "fields": []any{"月2"}, "mode": "mom"}}}
	wide := engine.CustomOperator{Code: "wide", Name: "展开", Version: 1, Flow: []map[string]any{{"op": "pivot", "groupBy": []any{"城市"}, "field": "序号", "metrics": []any{map[string]any{"op": "count"}}}}}
	set.list = append(set.list, repeated, wide)
	many, _ := processInputs(3, 70)
	for _, code := range []string{"mom", "wide"} {
		args := mcpProcessDatasetArgs{Steps: processSteps(t, `{"op":"limit","count":65},{"op":"custom","operator":"`+code+`","version":1}`)}
		if err := set.bind(args.Steps); err != nil {
			t.Fatal(err)
		}
		got, err, reports := processOnce(t, socket, many, args, resolve)
		var stepErr *processStepError
		if got != nil || !errors.As(err, &stepErr) || stepErr.index != 2 || len(reports) != 1 || reports[0].Reason != "" {
			t.Fatal(code, err, reports)
		}
	}
	// 未声明的字段随行保留，空数据时应报字段不存在。
	loose := input
	loose.Columns, loose.keys = processColumns("城市"), keyTracker{}
	for _, steps := range []string{`{"op":"filter","conditions":[{"field":"月2","op":"gt","value":4}]}`, `{"op":"filter","conditions":[{"field":"城市","op":"eq","value":"无"}]},{"op":"filter","conditions":[{"field":"月2","op":"gt","value":4}]}`,
		`{"op":"derive","field":"月2","expr":"1"}`, `{"op":"select","fields":["月2"]},{"op":"sort","orderBy":[{"field":"月2"}]}`} {
		loose.Rows = processRows(11, 12)
		for _, row := range loose.Rows {
			if _, ok := row["金额"]; !ok {
				row["金额"] = nil
			}
		}
		args := mcpProcessDatasetArgs{Steps: processSteps(t, steps)}
		got, err, _ := processOnce(t, socket, loose, args, resolve)
		shouldFail := strings.Contains(steps, "无") || strings.Contains(steps, "derive")
		if (err != nil) != shouldFail || !shouldFail && got == nil {
			t.Fatal(steps, err)
		}
	}
}

// TestProcessEngineSavedPlans 重算本地历史预览中三个加工结果的步骤（2026-12-25 查得，都含 window）。
// 历史记录没有保存输入数据，这里用相同字段的合成数据。
func TestProcessEngineSavedPlans(t *testing.T) {
	socket := processSocket(t)
	orders := conclusionDatasetInput{ID: "d1", Name: "订单明细"}
	stores := conclusionDatasetInput{ID: "d1", Name: "门店汇总"}
	for i := range 72 {
		orders.Rows = append(orders.Rows, body{"category": []string{"空调", "冰箱", "洗衣机"}[i%3], "status": []string{"已完成", "已完成", "已取消", "已完成"}[i%4], "amount": fmt.Sprintf("%d.%d", 1000+i*37, i%10)})
	}
	for i := range 6 {
		stores.Rows = append(stores.Rows, body{"storeId": fmt.Sprintf("S%03d", i), "storeName": fmt.Sprintf("门店%d", i), "region": []string{"华东", "华北"}[i%2], "sales": fmt.Sprint(5000 + i*913), "orderCount": 10 + i})
	}
	orders.Columns, stores.Columns = testColumns(orders.Rows[:1]), testColumns(stores.Rows[:1])
	share := func(field string) string {
		return `{"op":"window","windows":[{"fn":"share","alias":"销售额占比","field":"` + field + `","scale":100}]},{"op":"derive","expr":"round({销售额占比}, 2)","field":"销售额占比"},{"op":"sort","orderBy":[{"field":"` + field + `","direction":"desc"}]}`
	}
	done := `{"op":"filter","match":"all","conditions":[{"op":"eq","field":"status","value":"已完成"}]},`
	for _, c := range []struct {
		input conclusionDatasetInput
		steps string
	}{
		{orders, done + `{"op":"aggregate","groupBy":["category"],"metrics":[{"op":"sum","alias":"销售额","field":"amount"}]},` + share("销售额")},
		{orders, done + `{"op":"aggregate","groupBy":["category"],"metrics":[{"op":"sum","alias":"销售额合计","field":"amount"}]},` + share("销售额合计")},
		{stores, `{"op":"aggregate","groupBy":["storeId","storeName","region"],"metrics":[{"op":"sum","alias":"销售额合计","field":"sales"},{"op":"sum","alias":"订单数合计","field":"orderCount"}]},` + share("销售额合计")},
	} {
		args := mcpProcessDatasetArgs{Steps: processSteps(t, c.steps)}
		got, err, reports := processOnce(t, socket, c.input, args, nil)
		expected := 3
		if len(c.input.Rows) == 6 {
			expected = 6
		}
		if err != nil || len(got.Rows) != expected || len(reports) != 1 || reports[0].Reason != "" || reports[0].Engine != "datafusion" {
			t.Fatal(c.steps, err, reports)
		}
		total := 0.0
		last := 101.0
		for _, row := range got.Rows {
			share, err := strconv.ParseFloat(fmt.Sprint(row["销售额占比"]), 64)
			if err != nil || share > last {
				t.Fatal(row, err)
			}
			total += share
			last = share
		}
		if total < 99.96 || total > 100.04 {
			t.Fatal("份额之和", total)
		}
	}
}

// TestProcessEngineLimits 用较小的内存配额使关联改用可溢写的方式，结果与血缘仍须一致；临时空间不足时不得交付部分结果。
func TestProcessEngineLimits(t *testing.T) {
	socket := processSocket(t)
	input, resolve := processMeasureInput(30000)
	for name, steps := range processMeasureCases {
		args := mcpProcessDatasetArgs{Steps: processSteps(t, steps)}
		t.Setenv("RULEHUB_DATAFUSION_TEMP_MIB", "512")
		t.Setenv("RULEHUB_DATAFUSION_MEMORY_MIB", "256")
		want, wantErr, _ := processOnce(t, socket, input, args, resolve)
		for _, limit := range []struct{ memory, temp, reason string }{{"6", "512", ""}, {"256", "1", "临时空间不足"}} {
			t.Setenv("RULEHUB_DATAFUSION_MEMORY_MIB", limit.memory)
			t.Setenv("RULEHUB_DATAFUSION_TEMP_MIB", limit.temp)
			got, gotErr, reports := processOnce(t, socket, input, args, resolve)
			if gotErr == nil {
				sameProcessed(t, name, want, got, wantErr, gotErr)
			} else if got != nil || !strings.Contains(reports[0].Reason, "不足") {
				t.Error(name, gotErr, reports)
			}
			t.Log(name, limit.memory, limit.temp, reports[0].Engine, reports[0].Reason)
			if limit.reason != "" && !strings.Contains(reports[0].Reason, limit.reason) {
				t.Error(name, limit, reports)
			}
		}
	}
}

// TestProcessEngineLongSums 核对长连加的取值与耗时。转换逐层套叠时引擎排计划的耗时随项数成倍增长，
// 十五项约需四十秒，因此限定 10 秒内完成。38 与 39 位分别由 128 位和 256 位整数承载，须在交界处保持精确。
func TestProcessEngineLongSums(t *testing.T) {
	socket := processSocket(t)
	t.Setenv("RULEHUB_DATAFUSION_TIMEOUT_SECONDS", "10")
	big38 := strings.Repeat("9", 38)
	input := conclusionDatasetInput{ID: "d1", Name: "明细", Columns: processColumns("金额", "目标", "大额"), Rows: []body{
		{"金额": "12.34", "目标": "5", "大额": big38}, {"金额": "-0.07", "目标": "3", "大额": "-" + big38}, {"金额": nil, "目标": "1", "大额": "1"}}}
	repeat := func(n int, sep string, term func(int) string) string {
		parts := make([]string, n)
		for i := range parts {
			parts[i] = term(i + 1)
		}
		return strings.Join(parts, sep)
	}
	steps := func(expr string) string { return `{"op":"derive","field":"新列","expr":"` + expr + `"}` }
	chain := steps("{金额}")
	for i := range 14 {
		from := "新列"
		if i > 0 {
			from = fmt.Sprintf("累%d", i-1)
		}
		chain += fmt.Sprintf(`,{"op":"derive","field":"累%d","expr":"{%s}+{目标}"}`, i, from)
	}
	for _, c := range []struct {
		name, steps, field string
		want               []any
	}{
		{"加权求和", steps(repeat(40, "+", func(i int) string { return fmt.Sprintf("{金额}*%d", i) })), "新列", []any{"10118.8", "-57.4", nil}},
		{"连加连减", steps("{金额}-" + repeat(40, "-", func(int) string { return "{目标}" })), "新列", []any{"-187.66", "-120.07", nil}},
		{"带括号的项", steps(repeat(30, "+", func(i int) string { return fmt.Sprintf("({金额}-{目标}*%d)", i) })), "新列", []any{"-1954.8", "-1397.1", nil}},
		{"比率相加", steps(repeat(10, "+", func(int) string { return "{金额}/{目标}" })), "新列", []any{"24.68", "-0.233333", nil}},
		{"跨步骤累加", chain, "累13", []any{"82.34", "41.93", nil}},
		{"位数交界", steps("{大额}+{大额}-{大额}+{大额}"), "新列", []any{"1" + strings.Repeat("9", 37) + "8", "-1" + strings.Repeat("9", 37) + "8", "2"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			out, err, reports := processOnce(t, socket, input, mcpProcessDatasetArgs{Dataset: "d1", Steps: processSteps(t, c.steps)}, nil)
			if err != nil {
				t.Fatal(err, reports)
			}
			for i, want := range c.want {
				got := out.Rows[i][c.field]
				if want == nil {
					if got != nil {
						t.Errorf("第 %d 行应为空，实际 %v", i+1, got)
					}
					continue
				}
				x, _ := new(big.Rat).SetString(want.(string))
				if y, ok := new(big.Rat).SetString(fmt.Sprint(got)); !ok || x.Cmp(y) != 0 {
					t.Errorf("第 %d 行应为 %v，实际 %v", i+1, want, got)
				}
			}
		})
	}
}

// TestProcessEngineUnavailable 服务不可用和调用者取消时均不交付数据。
func TestProcessEngineUnavailable(t *testing.T) {
	input, resolve := processInputs(5, 20)
	args := mcpProcessDatasetArgs{Dataset: "d1", Steps: processSteps(t, processMeasureCases["aggregate"])}
	out, err, reports := processOnce(t, "/missing/s", input, args, resolve)
	if err == nil || out != nil || len(reports) != 1 || !strings.Contains(reports[0].Reason, "不可用") {
		t.Fatal(err, reports)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	args.ctx = ctx
	if _, err, _ := processOnce(t, "/missing/s", input, args, resolve); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

// TestNamePicks 同一组含多个名称却取最大值时须提示；每组只有一个名称、日期与编码、数值、按名次分列的写法不提示。
func TestNamePicks(t *testing.T) {
	socket := processSocket(t)
	input := conclusionDatasetInput{ID: "d1", Dataset: "d1", Name: "区域利润", Columns: []engine.Column{{Field: "区域", Type: "string"}, {Field: "大区", Type: "string"}, {Field: "期间", Type: "string"}, {Field: "增量", Type: "decimal"}},
		Rows: []body{{"区域": "GEA", "大区": "并购", "期间": "2026-11", "增量": json.Number("2500")}, {"区域": "欧白", "大区": "并购", "期间": "2026-12", "增量": json.Number("2000")}, {"区域": "南亚", "大区": "自有", "期间": "2026-12", "增量": json.Number("1000")}}}
	pick := func(group, field string) string {
		return `{"op":"aggregate","groupBy":[` + group + `],"metrics":[{"op":"max","field":"` + field + `","alias":"结果"}]}`
	}
	rank := `{"op":"window","partitionBy":[],"orderBy":[{"field":"增量","direction":"desc"}],"windows":[{"alias":"名次","fn":"row_number"}]},`
	named := func(n string) string {
		return `{"op":"derive","field":"第` + n + `名","cases":[{"when":[{"field":"名次","op":"eq","value":` + n + `}],"value":"{区域}"}],"default":""},`
	}
	for name, tc := range map[string]struct {
		steps string
		want  bool
	}{
		"不分组":      {pick(``, "区域"), true},
		"组内有两个名称":  {pick(`"大区"`, "区域"), true},
		"每组一个名称":   {pick(`"区域"`, "大区"), false},
		"期间":       {pick(``, "期间"), false},
		"数值":       {pick(``, "增量"), false},
		"前两名写进同一列": {rank + `{"op":"derive","field":"贡献","cases":[{"when":[{"field":"名次","op":"lte","value":2}],"value":"{区域}"}],"default":""},` + pick(``, "贡献"), true},
		"按名次分列":    {rank + named("1") + named("2") + `{"op":"aggregate","groupBy":[],"metrics":[{"op":"max","field":"第1名","alias":"甲"},{"op":"max","field":"第2名","alias":"乙"}]}`, false},
	} {
		got, err, _ := processOnce(t, socket, input, mcpProcessDatasetArgs{Dataset: "d1", Steps: processSteps(t, tc.steps)}, nil)
		if err != nil {
			t.Fatal(name, err)
		}
		if problems := strings.Join(verdictProblems([]*processedDataset{got}, nil, nil), "\n"); strings.Contains(problems, "对名称取最大") != tc.want {
			t.Errorf("%s: %q", name, problems)
		}
		if name == "按名次分列" && (got.Rows[0]["甲"] != "GEA" || got.Rows[0]["乙"] != "欧白") {
			t.Errorf("%v", got.Rows)
		}
	}
}
