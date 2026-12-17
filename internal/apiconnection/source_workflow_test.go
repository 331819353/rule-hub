package apiconnection

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"rulehub/internal/engine"
	"rulehub/internal/sharedservices"
)

// TestSourceAPIOptions 确认数据请求与连接测试可独立配置，默认使用同一地址，描述中不回显查询值。
func TestSourceAPIOptions(t *testing.T) {
	const base = "https://api.example.invalid/v1"
	tester, err := NewRestrictedTester(false, base)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := tester.Validate(Config{BaseURL: base, Options: Options{ResultPath: "orders", NextCursorPath: " page.next ", CursorParameter: " after "}})
	if err != nil {
		t.Fatal(err)
	}
	endpoint := cfg.ResultEndpoint()
	if endpoint.Path != "/orders" || endpoint.CursorParameter != "after" || endpoint.NextCursorPath != "page.next" {
		t.Fatalf("endpoint = %+v", endpoint)
	}
	for _, probe := range []string{"", "probe"} {
		cfg.Options.TestPath = probe
		want := base + "/orders"
		if probe != "" {
			want = base + "/probe"
		}
		description := tester.DescribeTestRequest(cfg, Credentials{QueryParams: "year=2026"})
		if !strings.HasPrefix(description, "GET "+want+"（") || !strings.Contains(description, "year") || strings.Contains(description, "2026") {
			t.Fatal("unexpected request description")
		}
	}
	for _, opts := range []Options{
		{ResultPath: "../orders"}, {ResultPath: "https://other.example.invalid"}, {ResultPath: "/x?query"},
		{NextCursorPath: "next"}, {CursorParameter: "after"}, {NextCursorPath: "$", CursorParameter: "after"},
		{NextCursorPath: "page.next", CursorParameter: "bad name"},
	} {
		if _, err := tester.Validate(Config{BaseURL: base, Options: opts}); err == nil {
			t.Fatalf("invalid options accepted: %+v", opts)
		}
	}
	cfg.RecordsPath = "$"
	if _, err := tester.Validate(cfg); err == nil {
		t.Fatal("root array has no cursor field")
	}
}

// apiTestTransport 只在本包测试中检查请求，不监听端口，不解析域名，不向外部发送数据。
type apiTestTransport func(*http.Request) (*http.Response, error)

// RoundTrip 直接交给本次测试的断言函数。没有网络或其他数据服务作为回退。
func (transport apiTestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return transport(req)
}

// TestSourceAPIFailure 在生成结果结构时保留原始状态码。非重试类错误不能按每个候选路径反复请求。
func TestSourceAPIFailure(t *testing.T) {
	const base = "https://api.example.invalid/v1"
	tester, err := NewRestrictedTester(false, base)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	tester.client.Transport = apiTestTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: http.StatusUnauthorized, Body: http.NoBody}, nil
	})
	cfg := Config{BaseURL: base}
	_, err = tester.DiscoverResult(t.Context(), cfg, Credentials{}, ResultEndpoint{})
	if code, ok := ResponseStatusCode(err); !ok || code != http.StatusUnauthorized || calls != 1 {
		t.Fatalf("unexpected error or request count: %v, %d", err, calls)
	}
	cfg.BaseURL += "/unauthorized"
	_, err = tester.DiscoverResult(t.Context(), cfg, Credentials{}, ResultEndpoint{})
	var validation *ValidationError
	if !errors.As(err, &validation) || validation.Field != "/baseUrl" || calls != 1 {
		t.Fatal("discovery bypassed the configured endpoint restriction")
	}
}

// TestSourceAPIWithSharedPostgres 从已核验的共享 PostgreSQL 只读查询生成分页响应。
// 在传输层检查请求并读取查询结果，覆盖真实连接器的请求组装、自动识别、预览与完整扫描，不启动 HTTP 服务。
func TestSourceAPIWithSharedPostgres(t *testing.T) {
	if os.Getenv("RULEHUB_VERIFY_PGVECTOR") != "1" {
		t.Skip("requires the configured shared PostgreSQL")
	}
	db, err := sharedservices.OpenPostgres(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	const base = "https://api.example.invalid/v1"
	tester, err := NewRestrictedTester(false, base)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := tester.Validate(Config{BaseURL: base, AuthType: "standard", AuthPrefix: "Bearer",
		Options: Options{ResultPath: "orders", NextCursorPath: "page.next", CursorParameter: "after"}})
	if err != nil {
		t.Fatal(err)
	}
	cred := Credentials{Token: "test", Headers: map[string]string{"X-Scope": "review"},
		QueryParams: "after=1&tag=a%2Bb&tag=c%26d&filter=%7B%22year%22%3A2025%7D"}
	var pages []int
	var failPage int
	tester.client.Transport = apiTestTransport(func(req *http.Request) (*http.Response, error) {
		query := req.URL.Query()
		if req.Method != http.MethodGet || req.URL.Path != "/v1/orders" || req.Header.Get("Authorization") != "Bearer "+cred.Token ||
			req.Header.Get("X-Scope") != "review" || !slices.Equal(query["tag"], []string{"a+b", "c&d"}) ||
			query.Get("filter") != `{"year":2026}` {
			t.Fatal("request lost its path, authentication or bound inputs")
		}
		page, err := strconv.Atoi(query.Get("after"))
		if err != nil || page < 1 || page > 3 {
			t.Fatal("unexpected cursor")
		}
		pages = append(pages, page)
		if page == failPage {
			return &http.Response{StatusCode: http.StatusUnauthorized, Body: http.NoBody}, nil
		}
		var data []byte
		err = db.QueryRow(req.Context(), `SELECT json_build_object(
			'data', json_build_object('list', json_agg(json_build_object('id', n, 'detail', json_build_object('amount', n * 1.25)) ORDER BY n)),
			'page', json_build_object('next', CASE WHEN $1::int < 3 THEN $1::int + 1 END))
			FROM generate_series(2 * $1::int - 1, 2 * $1::int) n`, page).Scan(&data)
		if err != nil {
			t.Fatal("shared PostgreSQL page query failed", err)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(data))}, nil
	})
	endpoint := cfg.ResultEndpoint()
	endpoint.InputValues = map[string]any{"/filter/year": 2026}
	found, err := tester.DiscoverResult(t.Context(), cfg, cred, endpoint)
	if err != nil || found.RecordsPath != "$.data.list" || found.RowCount != 6 || !slices.Equal(pages, []int{1, 2, 3}) ||
		!slices.ContainsFunc(found.Columns, func(col DiscoveredColumn) bool { return col.Name == "detail.amount" && col.Type == "decimal" }) {
		t.Fatalf("discovery failed: %v, path %q, rows %d, pages %v", err, found.RecordsPath, found.RowCount, pages)
	}
	endpoint.RecordsPath = found.RecordsPath
	for _, read := range []func(context.Context, Config, Credentials, ResultEndpoint, func(map[string]json.RawMessage) error) error{tester.ReadResult, tester.ScanResult} {
		pages = nil
		rows := 0
		err = read(t.Context(), cfg, cred, endpoint, func(row map[string]json.RawMessage) error {
			rows++
			if string(row["id"]) != strconv.Itoa(rows) || row["detail.amount"] == nil {
				t.Fatal("inconsistent field mapping or page order")
			}
			return nil
		})
		if err != nil || rows != 6 || !slices.Equal(pages, []int{1, 2, 3}) {
			t.Fatalf("read failed: %v, rows %d, pages %v", err, rows, pages)
		}
	}
	// 同一份接口扫描同时驱动三项流式计算和完整的关系链。用独立 SQL 汇总对照精确值，第二页失败则整次执行失效。
	var measures []engine.Measure
	for _, op := range []string{"sum", "count", "avg"} {
		measures = append(measures, engine.Measure{Formula: "value", Precision: 3, Left: engine.MeasureInput{Dataset: "sales", Field: "amount", Op: op}})
	}
	var total, average string
	var count int
	if err = db.QueryRow(t.Context(), `SELECT round(sum(n*1.25),3)::text,count(*),round(avg(n*1.25),3)::text FROM generate_series(1,6) n`).Scan(&total, &count, &average); err != nil {
		t.Fatal(err)
	}
	// 右输入按前一笔关联，跨页后再按奇偶分区计算累积值。直接 SQL 是独立核对路径。
	cols := []engine.RelColumn{{ID: "id", Name: "id", Type: "integer"}, {ID: "amount", Name: "amount", Type: "decimal"}}
	q := &engine.Relation{Version: 1, Dataset: "sales", Fields: cols, Steps: []engine.RelStep{
		{Op: "joinOn", Args: []string{"id = r_id + 1", "left"}, Right: &engine.Relation{Version: 1, Dataset: "sales", Fields: cols}},
		{Op: "derive", Args: []string{"delta", "amount - coalesce(r_amount,0)"}},
		{Op: "derive", Args: []string{"bucket", "id % 2"}},
		{Op: "window", Args: []string{"running", "sum(delta)", "bucket", "id"}},
		{Op: "where", Args: []string{"id between 2 and 6"}},
		{Op: "orderBy", Args: []string{"running DESC", "id DESC"}},
		{Op: "offset", Args: []string{"1"}}, {Op: "limitRows", Args: []string{"3"}},
	}}
	measures = append(measures, engine.Measure{Formula: "value", Precision: 3, Left: engine.MeasureInput{Dataset: "sales", Field: "running", Op: "sum", Relation: q}})
	var rolling string
	if err = db.QueryRow(t.Context(), `WITH d AS (SELECT n id,n*1.25 amount FROM generate_series(1,6) n),
       dif AS (SELECT a.id,a.amount-coalesce(b.amount,0) delta FROM d a LEFT JOIN d b ON a.id=b.id+1),
       w AS (SELECT id,sum(delta) OVER(PARTITION BY id%2 ORDER BY id) running FROM dif)
       SELECT round(sum(running),3)::text FROM (SELECT running FROM w WHERE id BETWEEN 2 AND 6 ORDER BY running DESC,id DESC OFFSET 1 LIMIT 3) f`).Scan(&rolling); err != nil {
		t.Fatal(err)
	}
	for _, failure := range []int{0, 3, 2} {
		pages = nil
		failPage = failure
		run, err := engine.NewOperatorRun(measures)
		if err != nil {
			t.Fatal(err)
		}
		readErr := engine.ScanOperators(t.Context(), "sales", func(push func(engine.Result) error) error {
			return tester.ScanResult(t.Context(), cfg, cred, endpoint, func(row map[string]json.RawMessage) error {
				return push(engine.Result{Columns: []engine.Column{{FieldID: "id", Field: "id", Type: "integer"}, {FieldID: "amount", Field: "amount", Type: "decimal"}}, Rows: []engine.Row{{Data: map[string]any{"id": json.Number(row["id"]), "amount": json.Number(row["detail.amount"])}}}})
			})
		}, run)
		result, finishErr := run.Finish(t.Context(), nil)
		if failure != 0 {
			if readErr == nil || finishErr == nil || len(result) != 0 || !slices.Equal(pages, []int{1, 2, 3}[:failure]) {
				t.Fatal("partial API result was delivered")
			}
		} else if readErr != nil || finishErr != nil || len(result) != 4 || result[3].Value != rolling || !slices.Equal(pages, []int{1, 2, 3}) || result[0].Value != total || result[1].Value != strconv.Itoa(count)+".000" || result[2].Value != average || run.Stats.Reads != 1 {
			t.Fatal("operator/API mismatch", result, readErr, finishErr)
		} else {
			t.Log("one scan, three pages, sum/count/avg and relational window", result[0].Value, result[1].Value, result[2].Value, result[3].Value)
		}
	}
	_, err = tester.DiscoverResult(t.Context(), cfg, cred, endpoint)
	if n, ok := PartialScan(err); !ok || n != 1 {
		t.Fatal("failed second page was accepted as a complete result", err)
	}
	// 两份试算各有月报和预警分支，两个实际月份各自从第一页开始。共用一次读取及跨月预算。
	cred.QueryParams = "after=1&month=2026-11"
	endpoint.Budget = &ScanBudget{}
	var requested []string
	tester.client.Transport = apiTestTransport(func(req *http.Request) (*http.Response, error) {
		query := req.URL.Query()
		month := query.Get("month")
		page, e := strconv.Atoi(query.Get("after"))
		if e != nil || page < 1 || page > 3 || month != "2025-11" && month != "2026-11" {
			t.Fatal("invalid month or cursor")
		}
		requested = append(requested, month+"/"+strconv.Itoa(page))
		var data []byte
		e = db.QueryRow(req.Context(), `SELECT json_build_object('data',json_build_object('list',json_agg(
			json_build_object('region',n,'period',$2::text,'amount',case when $2::text='2025-11' then 100 else 90 - n*2 end)
			order by n)), 'page',json_build_object('next',case when $1::int<3 then $1::int+1 end))
			from generate_series(2*$1::int-1,2*$1::int) n`, page, month).Scan(&data)
		if e != nil {
			t.Fatal(e)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(data))}, nil
	})
	sales := engine.MeasureInput{Dataset: "sales", Field: "amount", Op: "sum", Month: "period", SplitMonthInput: "/month", By: []string{"region"}}
	report := engine.Measure{Left: sales, Formula: "value"}
	alert := engine.Measure{Left: sales, Formula: "yoy", Steps: []engine.OperatorStep{
		{Op: "having", Compare: "lt", Value: "-10"}, {Op: "rank", Order: "asc"}, {Op: "limit", N: 5},
		{Op: "threshold", Compare: "lt", Value: "-20", Notice: "高风险"},
	}}
	var runs []*engine.OperatorRun
	for range 2 {
		run, e := engine.NewOperatorRun([]engine.Measure{report, alert})
		if e != nil {
			t.Fatal(e)
		}
		runs = append(runs, run)
	}
	columns := []engine.Column{{FieldID: "amount", Field: "amount", Type: "decimal"}, {FieldID: "period", Field: "period", Type: "string"}, {FieldID: "region", Field: "region", Type: "integer"}}
	err = engine.ScanOperators(t.Context(), "sales", func(push func(engine.Result) error) error {
		for _, month := range []string{"2026-11", "2025-11"} {
			endpoint.InputValues = map[string]any{"/month": month}
			e := tester.ScanResult(t.Context(), cfg, cred, endpoint, func(row map[string]json.RawMessage) error {
				var period string
				if e := json.Unmarshal(row["period"], &period); e != nil || period != month {
					t.Fatal("wrong period")
				}
				data := map[string]any{"amount": json.Number(row["amount"]), "region": json.Number(row["region"]), "period": period}
				return push(engine.Result{Columns: columns, Rows: []engine.Row{{Data: data}}})
			})
			if e != nil {
				return e
			}
		}
		return nil
	}, runs...)
	if err != nil || !slices.Equal(requested, []string{"2026-11/1", "2026-11/2", "2026-11/3", "2025-11/1", "2025-11/2", "2025-11/3"}) || endpoint.Budget.Pages != 6 || endpoint.Budget.Rows != 12 {
		t.Fatal("unexpected reads", requested, err)
	}
	for _, run := range runs {
		out, e := run.Finish(t.Context(), nil)
		if e != nil || len(out) != 17 || out[11].Metric != 0 || out[11].Value != "78" || out[12].Value != "-22" || out[12].Notice != "高风险" || out[13].Notice != "" || out[16].Rank != 5 || run.Stats.Groups != 12 {
			t.Fatal("monthly branch or top five", out, e)
		}
	}
	t.Log("two months, six requests, twelve monthly groups, five alerts, one high risk")
	endpoint.Budget.MaxPages = maxResultPages
	endpoint.Budget.Pages = maxResultPages
	if tester.ScanResult(t.Context(), cfg, cred, endpoint, func(map[string]json.RawMessage) error { return nil }) == nil || len(requested) != 6 {
		t.Fatal("page budget not enforced before request")
	}
}

// TestSourceAPIMultipleRecordPaths 用同一条共享库查询生成门店和订单两个数组。
// 在传输边界核对序列化和独立的路径推断，不创建连接登记、测试库或临时监听服务。
func TestSourceAPIMultipleRecordPaths(t *testing.T) {
	if os.Getenv("RULEHUB_VERIFY_PGVECTOR") != "1" {
		t.Skip("requires configured project PostgreSQL")
	}
	db, err := sharedservices.OpenPostgres(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var stores, orders int
	if err := db.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM rulehub_http_demo_stores),
		(SELECT count(*) FROM rulehub_http_demo_orders)`).Scan(&stores, &orders); err != nil || stores == 0 || orders == 0 {
		t.Fatal("existing project example tables are required", err)
	}
	const base = "https://records.example.invalid"
	tester, err := NewRestrictedTester(false, base)
	if err != nil {
		t.Fatal(err)
	}
	tester.client.Transport = apiTestTransport(func(req *http.Request) (*http.Response, error) {
		q := req.URL.Query()
		if len(q) != 4 || q.Get("areas") != "east,west" || len(q["areas"]) != 1 || q.Get("ids") != `[1,2]` ||
			q.Get("opts") != `{"names":["a,b","c"]}` || !slices.Equal(q["tags"], []string{"a", "b"}) {
			t.Fatal("unexpected query formats")
		}
		var data []byte
		err := db.QueryRow(req.Context(), `SELECT json_build_object('data', json_build_object(
			'orders',(SELECT json_agg(json_build_object('orderId',order_id,'quantity',quantity) ORDER BY order_id) FROM rulehub_http_demo_orders),
			'stores',(SELECT json_agg(json_build_object('storeId',store_id,'city',city) ORDER BY store_id) FROM rulehub_http_demo_stores)))`).Scan(&data)
		if err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(data))}, nil
	})
	cfg := Config{BaseURL: base, RecordsPath: "data.orders", QueryInputFormats: map[string]string{"/ids": "array", "/opts": "json", "/tags": "repeat"}}
	cred := Credentials{QueryParams: "areas=&ids=&opts=&tags="}
	for _, tc := range []struct {
		path, field string
		size        int
	}{{"data.orders", "orderId", orders}, {"data.stores", "storeId", stores}} {
		ep := cfg.ResultEndpoint()
		ep.RecordsPath = tc.path
		ep.InputValues = map[string]any{"/areas": []any{"east", "west"}, "/ids": []any{1, 2}, "/opts": `{"names":["a,b","c"]}`, "/tags": "a,b"}
		result, err := tester.DiscoverResult(t.Context(), cfg, cred, ep)
		if err != nil || result.RowCount != tc.size || result.RecordsPath != tc.path || !slices.ContainsFunc(result.Columns, func(col DiscoveredColumn) bool { return col.Name == tc.field }) {
			t.Fatalf("wrong response at %s: rows=%d err=%v", tc.path, result.RowCount, err)
		}
		t.Logf("%s: %d rows", tc.path, result.RowCount)
	}
}
