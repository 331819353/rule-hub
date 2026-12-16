package apiconnection

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"rulehub/internal/engine"
	"rulehub/internal/sharedservices"
	"strconv"
	"testing"
	"time"
)

// TestOperatorLargeScan 经现有共享 PostgreSQL 生成每页 JSON，传输层不监听端口或访问外部主机。
// 独立 SQL 对照全量计数和金额，包含边界两侧、跨页、跨字节限制与快照异常。
func TestOperatorLargeScan(t *testing.T) {
	if os.Getenv("RULEHUB_VERIFY_PGVECTOR") != "1" {
		t.Skip("requires approved PostgreSQL")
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
	sizes := []int{49999, 50000, 50001, 100000}
	if os.Getenv("RULEHUB_LARGE_SCAN") == "1" {
		sizes = append(sizes, 1_000_000, 5_000_000, 10_000_000)
	}
	for _, n := range sizes {
		t.Run(strconv.Itoa(n), func(t *testing.T) {
			start := time.Now()
			mode := map[int]string{49999: "page", 50000: "keyset", 50001: "offset", 100000: "cursor"}[n]
			if mode == "" {
				mode = "cursor"
			}
			size := 401
			if n > 100000 {
				size = 2000
			}
			p := Pagination{Mode: mode, SizeKey: "size", Size: size, Total: "total", Snapshot: "snapshot", Strict: true}
			if mode == "keyset" {
				p.Key = "id"
			}
			cfg := Config{BaseURL: base, RecordsPath: "$.records", Options: Options{CursorParameter: "after", Pagination: p}}
			if mode == "cursor" {
				cfg.Options.NextCursorPath = "next"
			}
			pos := 0
			tester.client.Transport = apiTestTransport(func(req *http.Request) (*http.Response, error) {
				query := req.URL.Query()
				if query.Get("size") != strconv.Itoa(size) {
					return nil, fmt.Errorf("size parameter")
				}
				first, err := strconv.Atoi(query.Get("after"))
				if err != nil && pos != 0 {
					return nil, err
				}
				if mode == "page" {
					first = (first - 1) * size
				}
				if pos != first {
					return nil, fmt.Errorf("invalid position %d/%d", first, pos)
				}
				pos = min(pos+size, n)
				var payload []byte
				err = db.QueryRow(req.Context(), `select json_build_object('records',json_agg(row_to_json(d) order by id),'total',$3::int,
    'snapshot',$3::text,'next',case when $2::int<$3::int then $2::int end)
    from (select i id,(i%123)*1.25 amount,case when $3::int=100000 then repeat(md5(i::text),24) end memo from generate_series($1::int+1,$2::int) i) d`, first, pos, n).Scan(&payload)
				if err != nil {
					return nil, err
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(payload))}, nil
			})
			endpoint := cfg.ResultEndpoint()
			endpoint.Budget = &ScanBudget{}
			measures := []engine.Measure{{Left: engine.MeasureInput{Dataset: "orders", Op: "sum", Field: "amount"}, Precision: 2, Formula: "value"}}
			// 加密暂存、同源自关联、外排序、跨页窗口、聚合和精确统计一起运行，逐项与独立 SQL 比较。
			deep := n == 100_000 || n == 1_000_000
			if deep {
				fields := []engine.RelColumn{{ID: "amount", Name: "amount", Type: "decimal"}, {ID: "id", Name: "id", Type: "integer"}}
				if n == 100000 {
					fields = append(fields, engine.RelColumn{ID: "memo", Name: "memo", Type: "string"})
				}
				input := func(steps ...engine.RelStep) *engine.Relation {
					return &engine.Relation{Version: 1, Dataset: "orders", Fields: fields, Steps: steps}
				}
				method := func(op string, args ...string) engine.RelStep { return engine.RelStep{Op: op, Args: args} }
				measure := func(q *engine.Relation, field string) engine.Measure {
					return engine.Measure{Formula: "value", Precision: 2, Left: engine.MeasureInput{Dataset: "orders", Op: "sum", Field: field, Relation: q}}
				}
				join := engine.RelStep{Op: "join", Right: input(method("derive", "next", "id + 1"), method("select", "amount", "next")), Args: []string{"id", "next", "left"}}
				measures = append(measures, measure(input(join, method("derive", "diff", "amount - coalesce(r_amount,0)"), method("derive", "city", "id % 7"),
					method("window", "running", "sum(diff)", "city", "id DESC", "rows between 3 preceding and 2 following"),
					method("orderBy", "running desc", "id"), method("offset", "501"), method("limitRows", "50500")), "running"),
					measure(input(method("aggregate", "", "count(distinct amount) as d", "percentile_cont(amount,0.9) as p", "median(amount) as m"), method("derive", "test", "d+p+m")), "test"),
					measure(input(method("aggregate", "id", "max(amount) as amount"), method("window", "prev", "lag(amount,1,0)", "", "id"), method("derive", "ratio", "amount-prev")), "ratio"),
					engine.Measure{Formula: "value", Left: engine.MeasureInput{Dataset: "orders", Field: "id", Op: "distinct"}},
					engine.Measure{Formula: "value", Precision: 2, Left: engine.MeasureInput{Dataset: "orders", By: []string{"id"}, Field: "amount", Op: "avg"}, Steps: []engine.OperatorStep{{Op: "rank", Order: "desc"}, {Op: "limit", N: 1}}})
			}
			ctx := engine.WithStreamLimits(t.Context(), engine.StreamLimits{})
			run, err := engine.NewOperatorRun(measures)
			if err != nil {
				t.Fatal(err)
			}
			defer run.Close()
			err = engine.ScanOperators(ctx, "orders", func(push func(engine.Result) error) error {
				b := engine.Result{Columns: []engine.Column{{FieldID: "id", Field: "id", Type: "integer"}, {FieldID: "amount", Field: "amount", Type: "decimal"}}}
				if n == 100000 {
					b.Columns = append(b.Columns, engine.Column{FieldID: "memo", Field: "memo", Type: "string"})
				}
				err := tester.ScanResult(t.Context(), cfg, Credentials{}, endpoint, func(record map[string]json.RawMessage) error {
					b.Rows = append(b.Rows, engine.Row{Data: map[string]any{"id": json.Number(record["id"]), "amount": json.Number(record["amount"])}})
					if n == 100000 {
						var memo string
						if e := json.Unmarshal(record["memo"], &memo); e != nil {
							return e
						}
						b.Rows[len(b.Rows)-1].Data["memo"] = memo
					}
					if len(b.Rows) < 1024 {
						return nil
					}
					err := push(b)
					b.Rows = nil
					return err
				})
				if err != nil {
					return err
				}
				return push(b)
			}, run)
			if err != nil {
				t.Fatal(err)
			}
			result, err := run.Finish(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			var expected string
			if err = db.QueryRow(t.Context(), `select round(sum(i%123)*1.25,2)::text from generate_series(1,$1::int) i`, n).Scan(&expected); err != nil {
				t.Fatal(err)
			}
			if n == 100000 && (endpoint.Budget.Bytes <= 64<<20 || run.Stats.PeakTempBytes <= 64<<20) {
				t.Fatal("wide projection did not spill", run.Stats)
			}
			if len(result) != len(measures) || result[0].Value != expected || run.Stats.Rows != n || endpoint.Budget.Rows != n || endpoint.Budget.Pages != (n+size-1)/size {
				t.Fatal("streaming mismatch", result, expected, run.Stats)
			}
			if deep {
				var a, b, c, top, count string
				if err = db.QueryRow(t.Context(), `with d as (select i id,(i%123)*1.25 amount from generate_series(1,$1::int) i),
                w as (select id,sum(amount-prev) over(partition by id%7 order by id desc rows between 3 preceding and 2 following) running from
                    (select id,amount,lag(amount,1,0) over(order by id) prev from d) z)
                select (select round(sum(running),2)::text from (select running from w order by running desc,id offset 501 limit 50500) x),
                round((count(distinct amount)+percentile_cont(0.9) within group(order by amount)+percentile_cont(0.5) within group(order by amount))::numeric,2)::text,
                (select round(amount,2)::text from d order by id desc limit 1)  ,(select id::text from d group by id order by avg(amount) desc,id::text limit 1),count(distinct id)::text from d`, n).Scan(&a, &b, &c, &top, &count); err != nil {
					t.Fatal(err)
				}
				if result[1].Value != a || result[2].Value != b || result[3].Value != c || result[4].Value != count || result[5].Object[0] != top || result[5].Rank != 1 || run.Stats.PeakTempBytes == 0 {
					t.Fatal("disk results", result, a, b, c, run.Stats)
				}
				t.Log("verified join, sorted window, quantile, distinct and groups", n, a, b, c, "peak temp", run.Stats.PeakTempBytes)
			}
			t.Logf("%s rows=%d pages=%d bytes=%d total=%s elapsed=%s", mode, n, endpoint.Budget.Pages, endpoint.Budget.Bytes, expected, time.Since(start))
		})
	}
}

// TestOperatorBrokenPages 用同一批共享数据库查询故意制造跨页违约，确认已经读过的指标不得交付。
func TestOperatorBrokenPages(t *testing.T) {
	if os.Getenv("RULEHUB_VERIFY_PGVECTOR") != "1" {
		t.Skip("requires approved PostgreSQL")
	}
	db, e := sharedservices.OpenPostgres(t.Context())
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	const base = "https://api.example.invalid/v1"
	for _, test := range []struct {
		name string
		want error
	}{
		{"changedSnapshot", ErrSnapshotChanged}, {"changedCount", ErrTotalChanged}, {"duplicate", ErrInvalidPagination}, {"empty", ErrInvalidPagination}, {"tooMany", ErrInvalidPagination}, {"missingFinal", ErrTotalChanged}, {"repeatedCursor", ErrInvalidPagination}, {"quota", ErrResultLimit}, {"retry", nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			tester, e := NewRestrictedTester(false, base)
			if e != nil {
				t.Fatal(e)
			}
			paging := Pagination{Mode: "offset", Key: "id", SizeKey: "limit", Size: 2, Strict: true, Total: "total", Snapshot: "snapshot"}
			cfg := Config{BaseURL: base, RecordsPath: "records", Options: Options{Pagination: paging, CursorParameter: "after"}}
			if test.name == "tooMany" {
				cfg.Options.Pagination.Size = 1
			}
			if test.name == "missingFinal" || test.name == "repeatedCursor" {
				cfg.Options.Pagination.Mode = "cursor"
				cfg.Options.NextCursorPath = "next"
			}
			endpoint := cfg.ResultEndpoint()
			endpoint.Budget = &ScanBudget{MaxPages: 4}
			if test.name == "quota" {
				endpoint.Budget.MaxPages = 1
			}
			requests := 0
			tester.client.Transport = apiTestTransport(func(req *http.Request) (*http.Response, error) {
				requests++
				after, _ := strconv.Atoi(req.URL.Query().Get("after"))
				size, total, snapshot, next := 2, 4, 1, 2
				if test.name == "repeatedCursor" {
					total = 6
				}
				if test.name == "missingFinal" {
					next = 0
				}
				if requests > 1 {
					switch test.name {
					case "changedSnapshot":
						snapshot++
					case "changedCount":
						total++
					case "duplicate":
						after--
					case "empty":
						size = 0

					case "retry":
						if requests == 2 {
							return &http.Response{StatusCode: 503, Body: http.NoBody}, nil
						}
					}
				}
				var data []byte
				err := db.QueryRow(req.Context(), `select json_build_object('records',coalesce(json_agg(json_build_object('id',n) order by n),'[]'::json),'total',$3::int,'snapshot',$4::int,'next',nullif($5::int,0)) from generate_series($1::int+1,$1::int+$2::int) n`, after, size, total, snapshot, next).Scan(&data)
				if err != nil {
					return nil, err
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(data))}, nil
			})
			run, e := engine.NewOperatorRun([]engine.Measure{{Formula: "value", Left: engine.MeasureInput{Dataset: "d", Field: "id", Op: "sum"}}})
			if e != nil {
				t.Fatal(e)
			}
			defer run.Close()
			err := engine.ScanOperators(t.Context(), "d", func(push func(engine.Result) error) error {
				return tester.ScanResult(t.Context(), cfg, Credentials{}, endpoint, func(row map[string]json.RawMessage) error {
					return push(engine.Result{Columns: []engine.Column{{FieldID: "id", Field: "id", Type: "integer"}}, Rows: []engine.Row{{Data: map[string]any{"id": json.Number(row["id"])}}}})
				})
			}, run)
			rows, finish := run.Finish(t.Context(), nil)
			if test.name == "retry" {
				if err != nil || finish != nil || requests != 3 || len(rows) != 1 || rows[0].Value != "10" {
					t.Fatalf("retry delivered duplicate page %d %v %v %v", requests, err, finish, rows)
				}
				return
			}
			if !errors.Is(err, test.want) || finish == nil || len(rows) != 0 {
				t.Fatalf("page failure %v want %v, finish %v, rows %v", err, test.want, finish, rows)
			}
		})
	}
}

// TestOperatorMetricPages 读取 13 个月的 52104 条记录。单月分组超过交付上限，所有分支须在过滤、跨期和排序后再判断交付规模。
func TestOperatorMetricPages(t *testing.T) {
	if os.Getenv("RULEHUB_VERIFY_PGVECTOR") != "1" {
		t.Skip("requires approved PostgreSQL")
	}
	db, e := sharedservices.OpenPostgres(t.Context())
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	const base = "https://api.example.invalid/v1"
	const data = `with d as (select n id,(n-1)%1002+1 obj, ((n-1)/1002)%13+1 m, (n-1)/13026+1 k from generate_series(1,52104) n), sales as (select id,obj,m,to_char(date '2025-01-01'+(m-1)*interval '1 month','YYYY-MM') period,obj*m*k amount from d) `
	tester, e := NewRestrictedTester(false, base)
	if e != nil {
		t.Fatal(e)
	}
	cfg := Config{BaseURL: base, RecordsPath: "records", Options: Options{CursorParameter: "offset", Pagination: Pagination{Mode: "offset", Total: "total", Key: "id", Immutable: true, Strict: true, SizeKey: "size", Size: 499}}}
	tester.client.Transport = apiTestTransport(func(req *http.Request) (*http.Response, error) {
		pos, _ := strconv.Atoi(req.URL.Query().Get("offset"))
		var payload []byte
		err := db.QueryRow(req.Context(), data+`select json_build_object('records',json_agg(row_to_json(x) order by id),'total',(select count(*) from sales)) from (select * from sales order by id limit 499 offset $1)x`, pos).Scan(&payload)
		if err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(payload))}, nil
	})
	source := engine.MeasureInput{Dataset: "sales", Field: "amount", Op: "sum", Month: "period", By: []string{"obj"}}
	avg := source
	avg.Op = "avg"
	total := source
	total.By = nil
	latest := engine.OperatorStep{Op: "latest"}
	rank := engine.OperatorStep{Op: "denseRank", Order: "desc"}
	limit := engine.OperatorStep{Op: "limit", N: 1}
	one := func(formula string, rhs *engine.MeasureInput, steps ...engine.OperatorStep) engine.Measure {
		return engine.Measure{Left: source, Right: rhs, Formula: formula, Precision: 6, Steps: append(steps, rank, limit)}
	}
	custom := engine.OperatorStep{Op: "custom", Custom: &engine.CustomOperator{Code: "double_sales", Name: "两倍", Version: 3, Steps: []engine.OperatorStep{{Op: "compute", Expression: "value * 2"}, {Op: "threshold", Compare: "gt", Value: "1", Notice: "通过"}}}}
	ms := []engine.Measure{
		one("yoy", nil), one("mom", nil), one("difference", &avg, latest),
		one("value", nil, engine.OperatorStep{Op: "lag", N: 1}, latest), one("value", nil, engine.OperatorStep{Op: "lead", N: 1}, latest),
		one("union", &source, latest), one("unionAll", &source, engine.OperatorStep{Op: "distinct"}, latest),
		one("percent", &total, latest), one("value", nil, latest, custom, engine.OperatorStep{Op: "having", Compare: "gt", Value: "0"}),
	}
	ms[7].Join = "manyToOne"
	run, e := engine.NewOperatorRun(ms)
	if e != nil {
		t.Fatal(e)
	}
	defer run.Close()
	ctx := engine.WithStreamLimits(t.Context(), engine.StreamLimits{SortBytes: 1 << 20})
	endpoint := cfg.ResultEndpoint()
	endpoint.Budget = &ScanBudget{}
	e = engine.ScanOperators(ctx, "sales", func(push func(engine.Result) error) error {
		batch := engine.Result{Columns: []engine.Column{{FieldID: "obj", Field: "obj", Type: "integer"}, {FieldID: "period", Field: "period", Type: "string"}, {FieldID: "amount", Field: "amount", Type: "integer"}}}
		err := tester.ScanResult(ctx, cfg, Credentials{}, endpoint, func(row map[string]json.RawMessage) error {
			var period string
			if err := json.Unmarshal(row["period"], &period); err != nil {
				return err
			}
			batch.Rows = append(batch.Rows, engine.Row{Data: map[string]any{"obj": json.Number(row["obj"]), "period": period, "amount": json.Number(row["amount"])}})
			if len(batch.Rows) < 701 {
				return nil
			}
			err := push(batch)
			batch.Rows = nil
			return err
		})
		if err != nil {
			return err
		}
		return push(batch)
	}, run)
	if e != nil {
		t.Fatal(e)
	}
	out, e := run.Finish(ctx, nil)
	if e != nil || len(out) != len(ms) || endpoint.Budget.Rows != 52104 || endpoint.Budget.Pages != 105 {
		t.Fatal("wrong output", out, e, endpoint.Budget)
	}
	var expected []string
	err := db.QueryRow(ctx, data+`, g as (select obj,m, sum(amount)::numeric v, avg(amount) a from sales group by obj,m), w as (select *,lag(v) over(partition by obj order by m) prev, lag(v,12) over(partition by obj order by m) base_year, sum(v)over(partition by m) total from g)
 select array[round(max((v-base_year)*100/base_year),6),round(max((v-prev)*100/prev),6),round(max(v-a),6),round(max(prev),6),round(max(v),6),round(max(v),6),round(max(v),6),round(max(v*100/total),6),round(max(v*2),6)]::text[] from w where m=13`).Scan(&expected)
	if err != nil {
		t.Fatal(err)
	}
	for i, v := range out {
		if v.Value != expected[i] || v.Rank != 1 || i == 8 && v.Notice != "通过" || (i == 5 || i == 6) && (v.Side != 3 || len(v.Rows) != 2) {
			t.Fatal(i, v, expected)
		}
	}
	t.Log("high cardinality results", expected)
}

// TestOperatorSnapshotScope 末页新增字段也要进入目录。相同分片任务的第二轮读取不能悄悄更换来源版本。
func TestOperatorSnapshotScope(t *testing.T) {
	if os.Getenv("RULEHUB_VERIFY_PGVECTOR") != "1" {
		t.Skip("requires approved PostgreSQL")
	}
	db, e := sharedservices.OpenPostgres(t.Context())
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	const base = "https://api.example.invalid/v1"
	tester, e := NewRestrictedTester(false, base)
	if e != nil {
		t.Fatal(e)
	}
	cfg := Config{BaseURL: base, RecordsPath: "records", Options: Options{CursorParameter: "offset", Pagination: Pagination{Mode: "offset", Total: "total", SizeKey: "size", Size: 512, Snapshot: "snapshot", Strict: true}}}
	epoch := 1
	tester.client.Transport = apiTestTransport(func(req *http.Request) (*http.Response, error) {
		after, _ := strconv.Atoi(req.URL.Query().Get("offset"))
		var payload []byte
		err := db.QueryRow(req.Context(), `select json_build_object('records',json_agg(json_strip_nulls(json_build_object('id',n,'late',case when n=1025 then n end)) order by n),'total',1025,'snapshot',$2::int) from generate_series($1::int+1,least($1::int+512,1025)) n`, after, epoch).Scan(&payload)
		if err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(payload))}, nil
	})
	ep := cfg.ResultEndpoint()
	ep.SnapshotGuard = &SnapshotGuard{}
	found, e := tester.DiscoverResult(t.Context(), cfg, Credentials{}, ep)
	if e != nil || found.RowCount != 1025 || len(found.Columns) != 2 || !found.Sampled || found.Columns[1].Name != "late" || !found.Columns[1].Nullable {
		t.Fatal("late column", found, e)
	}
	epoch++
	if _, err := tester.DiscoverResult(t.Context(), cfg, Credentials{}, ep); !errors.Is(err, ErrSnapshotChanged) {
		t.Fatal("snapshot changed", err)
	}
}
