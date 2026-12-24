package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"rulehub/internal/engine"
	"rulehub/internal/haieriam"
)

// fakeGate 记录每次调用收到的参数，并按对象返回预设的结果。
type fakeGate struct {
	mu       sync.Mutex
	list     []mcpObject
	seen     map[string][]string
	limited  int
	polls    int
	finished int
	meters   int
	updating bool
}

func (g *fakeGate) meter(context.Context) error { g.meters++; return nil }

func (g *fakeGate) objects(_ context.Context, kind string) ([]mcpObject, error) {
	out := []mcpObject{}
	for _, o := range g.list {
		if kind == "" || o.Kind == kind {
			out = append(out, o)
		}
	}
	return out, nil
}

func (g *fakeGate) describe(_ context.Context, key string) (mcpObject, error) {
	for _, o := range g.list {
		if subjectKey(o.Kind, o.Code) == key {
			return o, nil
		}
	}
	return mcpObject{}, denied()
}

func (g *fakeGate) invoke(_ context.Context, method, key, path string, query url.Values, payload body, async bool) (body, string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	raw, _ := json.Marshal(payload)
	if g.seen == nil {
		g.seen = map[string][]string{}
	}
	g.seen[key] = append(g.seen[key], fmt.Sprint(method, " ", path, "?", query.Encode(), " ", string(raw), " ", async))
	if g.limited > 0 {
		g.limited--
		return nil, "req", issue(429, "CONCURRENCY_LIMITED", "同时执行的调用数已达上限", "")
	}
	switch {
	case strings.Contains(string(raw), "bad"):
		return nil, "req", parameterProblem("bad", "没有这个参数")
	case async:
		return body{"jobId": "job_" + strings.ReplaceAll(key, ":", "_")}, "req", nil
	case path == "/charts":
		return body{"charts": []resultChartSpec{{Title: "图", HTML: "<section>"}}}, "req", nil
	}
	return body{"executionId": "run_1", "datasets": []body{}}, "req", nil
}

func (g *fakeGate) jobs(_ context.Context, ids []string) (map[string]mcpJobState, error) {
	g.polls++
	out := map[string]mcpJobState{}
	for _, id := range ids {
		switch {
		case id == "job_ghost":
		case id == "job_broken":
			out[id] = mcpJobState{status: "failed", code: "INVALID_PARAMETERS", message: "缺少必填参数（month）"}
		case g.finished > 0 && g.polls >= g.finished:
			out[id] = mcpJobState{status: "succeeded", executionID: "run_2"}
		default:
			out[id] = mcpJobState{status: "running"}
		}
	}
	return out, nil
}

func (g *fakeGate) begin() (func(), bool) { return func() {}, !g.updating }

// callPublicTool 执行工具并返回结构化结果。
func callPublicTool(t *testing.T, g *fakeGate, name, args string) (map[string]any, bool) {
	t.Helper()
	h := &publicMCPHandler{gate: g, pollEvery: time.Millisecond, retryAfter: time.Millisecond}
	result := h.call(t.Context(), name, json.RawMessage(args))
	var out map[string]any
	if err := json.Unmarshal([]byte(result.Content[0].Text), &out); err != nil {
		t.Fatal(err, result.Content[0].Text)
	}
	return out, result.IsError
}

// toolResults 取出各项结果。
func toolResults(t *testing.T, out map[string]any) []map[string]any {
	t.Helper()
	items, ok := out["results"].([]any)
	if !ok {
		t.Fatal(out)
	}
	list := []map[string]any{}
	for _, item := range items {
		list = append(list, item.(map[string]any))
	}
	return list
}

// TestMCPQueryKeepsParamsApart 多个对象各用各的参数，同一对象可多次调用，一项失败不影响其他项，返回顺序与提交一致。
func TestMCPQueryKeepsParamsApart(t *testing.T) {
	g := &fakeGate{finished: 2, limited: 2}
	out, failed := callPublicTool(t, g, "query_objects", `{"calls":[
		{"id":"east","kind":"dataset","code":"orders","output":"data","params":{"region":"华东","amount":12345678901234567890.12},"page":2,"pageSize":10},
		{"kind":"dataset","code":"orders","output":"data","params":"{\"region\":\"华南\"}","serviceVersion":3},
		{"kind":"unit","code":"stock","output":"charts","params":{"month":"2026-01"}},
		{"kind":"topic","code":"stock","output":"conclusions","params":{"day":1},"sectionCode":"a","refresh":true},
		{"kind":"unit","code":"other","output":"data","params":{"bad":1}},
		{"kind":"unit","code":"unit:x","output":"data"},
		{"kind":"unit","code":"x","output":"rules"},
		{"kind":"unit","code":"x","output":"data","sectionCode":"a"}]}`)
	list := toolResults(t, out)
	status := []string{}
	for _, item := range list {
		status = append(status, item["id"].(string)+":"+item["status"].(string))
	}
	if failed || strings.Join(status, " ") != "east:succeeded 2:succeeded 3:succeeded 4:succeeded 5:failed 6:failed 7:failed 8:failed" {
		t.Fatal(failed, status, out)
	}
	orders := strings.Join(g.seen["dataset:orders"], "\n")
	for _, want := range []string{`"region":"华东"`, `12345678901234567890.12`, `"page":2,"pageSize":10`, `/data?serviceVersion=3 {"params":{"region":"华南"}} false`} {
		if !strings.Contains(orders, want) {
			t.Fatal("missing", want, orders)
		}
	}
	if strings.Contains(orders, "month") || !strings.Contains(strings.Join(g.seen["unit:stock"], ""), `{"params":{"month":"2026-01"}}`) {
		t.Fatal("parameters leaked between objects", g.seen)
	}
	// 主题与单元同名时互不混淆；结论走后台任务，完成后从执行记录取回。
	topic := strings.Join(g.seen["stock"], "\n")
	if !strings.Contains(topic, `/conclusions? {"params":{"day":1},"refresh":true,"sectionCode":"a"} true`) || !strings.Contains(topic, "GET /executions/run_2") {
		t.Fatal(topic)
	}
	if list[4]["error"].(map[string]any)["code"] != "INVALID_PARAMETERS" || !strings.Contains(list[4]["hint"].(string), "get_manual") {
		t.Fatal(list[4])
	}
	if raw, _ := json.Marshal(list[2]); strings.Contains(string(raw), "section>") {
		t.Fatal("card html must be omitted by default", string(raw))
	}
	if out, _ := callPublicTool(t, g, "query_objects", `{"calls":[{"kind":"unit","code":"stock","output":"charts","includeHtml":true}]}`); !strings.Contains(fmt.Sprint(out), "<section>") {
		t.Fatal(out)
	}
}

// TestMCPJobs 未完成的任务返回编号且可以再次取回，失败的任务说明原因，其他对象的编号不能取数。
func TestMCPJobs(t *testing.T) {
	g := &fakeGate{}
	out, failed := callPublicTool(t, g, "query_objects", `{"waitSeconds":0,"calls":[{"kind":"unit","code":"stock","output":"conclusions","params":{}},{"kind":"dataset","code":"big","output":"data","async":true}]}`)
	list := toolResults(t, out)
	if failed || list[0]["status"] != "running" || list[0]["jobId"] != "job_unit_stock" || list[1]["jobId"] != "job_dataset_big" || g.polls != 1 {
		t.Fatal(out, g.polls)
	}
	g.finished = 1
	out, failed = callPublicTool(t, g, "get_results", `{"items":[{"kind":"unit","code":"stock","jobId":"job_unit_stock"},{"kind":"unit","code":"stock","jobId":"job_broken"},{"kind":"unit","code":"stock","jobId":"job_ghost"},
		{"kind":"dataset","code":"big","executionId":"run_9","resultId":"data","page":3},{"kind":"dataset","code":"big","executionId":"../x"},{"kind":"dataset","code":"big"}]}`)
	list = toolResults(t, out)
	if failed || list[0]["result"].(map[string]any)["executionId"] != "run_2" || !strings.Contains(fmt.Sprint(list[1]["error"]), "month") || list[3]["status"] != "succeeded" {
		t.Fatal(out)
	}
	for _, i := range []int{2, 4, 5} {
		if list[i]["status"] != "failed" {
			t.Fatal(i, list[i])
		}
	}
	if !strings.Contains(strings.Join(g.seen["dataset:big"], ""), "/executions/run_9?page=3&resultId=data") {
		t.Fatal(g.seen)
	}
}

// TestMCPToolInput 整体格式错误时说明问题，全部失败或服务更新时标为错误。
func TestMCPToolInput(t *testing.T) {
	many := strings.TrimSuffix(strings.Repeat(`{"kind":"unit","code":"a","output":"data"},`, mcpMaxCalls+1), ",")
	for name, args := range map[string]string{"unknown field": `{"calls":[{"kind":"unit","code":"a","output":"data","param":{}}]}`, "empty": `{"calls":[]}`,
		"many": `{"calls":[` + many + `]}`, "wait": `{"calls":[{"kind":"unit","code":"a","output":"data"}],"waitSeconds":600}`, "all failed": `{"calls":[{"kind":"unit","code":"a","output":"x"}]}`} {
		if out, failed := callPublicTool(t, &fakeGate{}, "query_objects", args); !failed {
			t.Fatal("accepted", name, out)
		}
	}
	if out, failed := callPublicTool(t, &fakeGate{updating: true}, "query_objects", `{"calls":[{"kind":"unit","code":"a","output":"data"}]}`); !failed || !strings.Contains(fmt.Sprint(out), "SERVICE_UPDATING") {
		t.Fatal(out)
	}
	// 说明书按对象取，没有各对象共用的一份。
	if out, failed := callPublicTool(t, &fakeGate{}, "get_manual", `{}`); !failed || !strings.Contains(fmt.Sprint(out), "objects") {
		t.Fatal(out)
	}
}

// TestMCPManual 每个对象各有一份说明书，只含自己的参数、示例与返回内容；业务名称不能破坏表格；工具与资源内容一致。
func TestMCPManual(t *testing.T) {
	object := func(kind, code, name string, outputs []serviceOutput, op topicAPIOperation) mcpObject {
		operations := []topicAPIOperation{}
		for _, output := range outputs {
			op.Output = output
			operations = append(operations, op)
		}
		return mcpObject{Kind: kind, Code: code, Name: name}.document(1, operations)
	}
	all := []serviceOutput{outputConclusions, outputData, outputCharts}
	g := &fakeGate{list: []mcpObject{
		object(subjectDataset, "orders", "订单|明细\n# 标题", []serviceOutput{outputData}, topicAPIOperation{
			Parameters: []body{{"name": "region", "type": "string", "shape": "list", "required": true, "label": "区域", "enum": []any{"华东"}},
				{"name": "paidOn", "type": "date", "shape": filterShape, "required": false, "label": "付款日", "inputFormat": "YYYY-MM-DD"},
				{"name": "shop", "type": "string", "shape": filterShape, "required": false, "label": "门店"}},
			Fields: []topicAPIField{{"datasets[]", "array", "集合"}, {"datasets[].rows[].amount", "decimal", "金额"}}}),
		object(subjectUnit, "stock", "库存", all, topicAPIOperation{
			Parameters:  []body{{"name": "month", "type": "date", "required": true, "inputFormat": "YYYYMMDD"}, {"name": "top", "type": "integer", "required": true, "default": 5}, {"name": "end", "type": "date", "required": true}},
			Constraints: []engine.Constraint{{Left: "month", Operator: "lt", Right: "end"}}}),
		object(subjectTopic, "month", "月报", all, topicAPIOperation{
			Parameters: []body{{"name": "year", "type": "integer", "required": true, "min": 2020}, {"name": "level", "type": "string", "required": true, "sectionCodes": []string{"s2"}}},
			Sections:   []topicAPISection{{Code: "s1", Title: "销售", Datasets: []topicAPIDataset{{ID: "d1", Name: "订单"}}}, {Code: "s2", Title: "库存"}}}),
	}}
	h := &publicMCPHandler{gate: g}
	result := h.call(t.Context(), "get_manual", json.RawMessage(`{"objects":[{"kind":"dataset","code":"orders"},{"kind":"unit","code":"stock"},{"kind":"topic","code":"month"},{"kind":"unit","code":"other"}]}`))
	if result.IsError || len(result.Content) != 4 || !strings.Contains(result.Content[3].Text, "FORBIDDEN") {
		t.Fatal(result)
	}
	orders, stock, month := result.Content[0].Text, result.Content[1].Text, result.Content[2].Text
	for _, check := range []struct {
		text          string
		want, foreign []string
	}{
		{orders, []string{`# 订单\|明细 # 标题`, "| `region` | string | 是 | 清单 `[\"华东\"]` | 区域；可选值 [\"华东\"] |", "区间 `{\"max\":\"2026-02-28\",\"min\":\"2026-01-31\"}`",
			"| `amount` | decimal | 金额 |", `"resultId": "data"`, `"<门店>"`}, []string{"month", "取得结论", "取得图形卡片", "sectionCode", "stock"}},
		{stock, []string{"| `top` | integer | 否 | `5` | 默认 5 |", `"month": "20260131"`, "`month` 须小于 `end`", "取得结论", "取得图形卡片", `"jobId": "<jobId>"`}, []string{"region", "sectionCode", "orders", `"top"`, "区间"}},
		{month, []string{"只作用于章节 库存", "| 销售 | `s1` | 订单 `d1` |", `"sectionCode": "s1"`, `"year": 2020`}, []string{"region", "stock"}},
	} {
		for _, want := range check.want {
			if !strings.Contains(check.text, want) {
				t.Fatal("missing", want, "\n", check.text)
			}
		}
		for _, foreign := range check.foreign {
			if strings.Contains(check.text, foreign) {
				t.Fatal("belongs to another object:", foreign, "\n", check.text)
			}
		}
	}
	if section := month[strings.Index(month, "## 章节"):]; strings.Contains(section, `"level"`) {
		t.Fatal("parameter of another section in the example", section)
	}
	// 每个示例都能被工具原样接受。
	for i, text := range []string{orders, stock, month} {
		examples := strings.Split(text, "```json\n")[1:]
		if len(examples) < 3 {
			t.Fatal(text)
		}
		for _, example := range examples {
			example, _, _ = strings.Cut(example, "```")
			var input struct{ Calls []mcpCall }
			if err := json.Unmarshal([]byte(example), &input); err != nil {
				t.Fatal(err, example)
			}
			for _, call := range input.Calls {
				if _, err := call.payload(); err != nil || call.Code != g.list[i].Code || call.Kind != g.list[i].Kind {
					t.Fatal(err, example)
				}
			}
		}
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { new(Server).serveMCPProtocol(w, r, "rule-hub", h) }))
	defer server.Close()
	rpc := func(method, params string) string {
		response, err := http.Post(server.URL, "application/json", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"`+method+`","params":`+params+`}`))
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		var out bytes.Buffer
		_, _ = out.ReadFrom(response.Body)
		return out.String()
	}
	for _, check := range [][3]string{
		{"initialize", `{"protocolVersion":"2025-06-18"}`, `"protocolVersion":"2025-06-18"`}, {"initialize", `{"protocolVersion":"1999-01-01"}`, `"protocolVersion":"` + mcpProtocolVersion},
		{"initialize", `{}`, "库存（unit stock）"}, {"initialize", `{}`, `"resources":{}`}, {"resources/list", `{}`, "rulehub://manual/topic/month"}, {"resources/list", `{}`, "rulehub://manual/dataset/orders"},
		{"resources/read", `{"uri":"rulehub://manual/unit/stock"}`, "调用方法"}, {"resources/read", `{"uri":"rulehub://manual"}`, "-32002"}, {"resources/read", `{"uri":"rulehub://manual/unit/other"}`, "-32002"},
		{"resources/read", `{"uri":"file:///etc/passwd"}`, "-32002"}, {"tools/list", `{}`, `"readOnlyHint":true`}, {"tools/call", `{"name":"get_manual","arguments":{"objects":[{"kind":"unit","code":"stock"}]}}`, "调用方法"},
	} {
		if got := rpc(check[0], check[1]); !strings.Contains(got, check[2]) {
			t.Fatal(check, got)
		}
	}
}

// TestPublicMCPHaierToken 只接受 IAM 确认的 Haier token；核对结果短时沿用，IAM 故障与令牌无效分别说明。
func TestPublicMCPHaierToken(t *testing.T) {
	var checks atomic.Int32
	var down atomic.Bool
	iam := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		checks.Add(1)
		switch {
		case down.Load():
			w.WriteHeader(http.StatusBadGateway)
		case r.Header.Get("Access-Token") != "good":
			w.WriteHeader(http.StatusUnauthorized)
		default:
			_, _ = w.Write([]byte(`{"code":0,"data":{"userName":"01234567"}}`))
		}
	}))
	defer iam.Close()
	client, err := haieriam.New(haieriam.Config{Host: iam.URL, ClientID: "id", ClientSecret: "secret", RedirectURI: "https://rulehub.example" + HaierCallbackPath, AccountPath: "userName"})
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{cursorKey: bytes.Repeat([]byte{1}, 32), haierIAM: client}
	account := func(header, value string) (string, error) {
		r := httptest.NewRequest(http.MethodPost, mcpPublicPath, nil)
		if header != "" {
			r.Header.Set(header, value)
		}
		return s.haierAccount(r)
	}
	for range 2 {
		for header, value := range map[string]string{"Authorization": "Bearer good", "Access-Token": "good"} {
			if got, err := account(header, value); err != nil || got != "01234567" {
				t.Fatal(header, got, err)
			}
		}
	}
	if checks.Load() != 1 {
		t.Fatal("verified token must be reused", checks.Load())
	}
	for range 3 {
		if _, err := account("Authorization", "Bearer bad"); err == nil || asProblem(err).Code != "HAIER_TOKEN_INVALID" {
			t.Fatal(err)
		}
	}
	if checks.Load() != 2 {
		t.Fatal("rejected token must not be retried against IAM", checks.Load())
	}
	// 长期账号密码不再可用，也不会发给 IAM。
	for _, value := range []string{"", "Basic dXNlcjpwYXNz"} {
		if _, err := account("Authorization", value); err == nil || asProblem(err).Status != http.StatusUnauthorized {
			t.Fatal(value, err)
		}
	}
	down.Store(true)
	if _, err := account("Authorization", "Bearer other"); err == nil || asProblem(err).Status != http.StatusServiceUnavailable {
		t.Fatal(err)
	}
	down.Store(false)
	if _, err := account("Authorization", "Bearer other"); asProblem(err).Status != http.StatusUnauthorized {
		t.Fatal("outage must not be cached", err)
	}
	s.mcpIdentities.items = map[string]mcpIdentity{}
	if _, err := account("Authorization", "Bearer good"); err != nil || checks.Load() != 5 {
		t.Fatal(err, checks.Load())
	}

	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, mcpPublicPath, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	new(Server).servePublicMCP(w, r)
	if w.Code != http.StatusServiceUnavailable || strings.Contains(w.Body.String(), "query_objects") || !strings.Contains(w.Body.String(), "IAM") {
		t.Fatal(w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	s.servePublicMCP(w, httptest.NewRequest(http.MethodGet, mcpPublicPath, nil))
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatal(w.Code)
	}
}
