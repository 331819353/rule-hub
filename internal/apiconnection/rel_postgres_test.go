package apiconnection

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"os"
	"rulehub/internal/engine"
	"strconv"
	"strings"
	"testing"

	"rulehub/internal/sharedservices"
)

// TestOperatorRelationSQL 只查既有共享实例。经 API 连接器读取分散在四页的记录，再用独立 SQL 核对每个单元格。
func TestOperatorRelationSQL(t *testing.T) {
	if os.Getenv("RULEHUB_VERIFY_PGVECTOR") != "1" {
		t.Skip("requires shared PostgreSQL")
	}
	db, err := sharedservices.OpenPostgres(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, page, sortBytes := 18, 5, 128
	if os.Getenv("RULEHUB_LARGE_SCAN") == "1" {
		rows, page, sortBytes = 50001, 397, 1<<20
	}
	with := strings.Replace(`WITH d AS (SELECT n id, CASE WHEN n%5=0 THEN NULL ELSE n%3 END g, CASE WHEN n%4=0 THEN NULL ELSE (n%5)*1.25 END v FROM generate_series(1,%d) n) `, "%d", strconv.Itoa(rows), 1)
	const url = "https://api.example.invalid/v1"
	tester, err := NewRestrictedTester(false, url)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := tester.Validate(Config{BaseURL: url, Options: Options{ResultPath: "records", NextCursorPath: "next", CursorParameter: "after"}})
	if err != nil {
		t.Fatal(err)
	}
	cfg.RecordsPath = "$.data"
	calls := 0
	// 在传输层读取 PostgreSQL 生成的分页 JSON，不启动或访问其他服务。
	tester.client.Transport = apiTestTransport(func(req *http.Request) (*http.Response, error) {
		offset, err := strconv.Atoi(req.URL.Query().Get("after"))
		if err != nil || offset != calls*page || req.URL.Path != "/v1/records" {
			t.Fatal("unexpected cursor", offset)
		}
		calls++
		var data []byte
		err = db.QueryRow(req.Context(), with+`SELECT json_build_object('data',json_agg(row_to_json(x) ORDER BY id),'next',CASE WHEN max(id)<$3 THEN max(id) END)
			FROM (SELECT id,g,v FROM d ORDER BY id LIMIT $2 OFFSET $1) x`, offset, page, rows).Scan(&data)
		if err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(data))}, nil
	})
	data := engine.Result{}
	fields := []engine.RelColumn{{ID: "id", Name: "id", Type: "integer"}, {ID: "g", Name: "g", Type: "integer"}, {ID: "v", Name: "v", Type: "decimal"}}
	for _, c := range fields {
		data.Columns = append(data.Columns, engine.Column{FieldID: c.ID, Field: c.ID, Type: c.Type})
	}
	endpoint := cfg.ResultEndpoint()
	endpoint.RecordsPath = cfg.RecordsPath
	err = tester.ScanResult(t.Context(), cfg, Credentials{QueryParams: "after=0"}, endpoint, func(raw map[string]json.RawMessage) error {
		row := map[string]any{}
		for _, c := range fields {
			b, ok := raw[c.ID]
			if !ok {
				return fmt.Errorf("missing column %s", c.ID)
			}
			row[c.ID] = nil
			if string(b) != "null" {
				row[c.ID] = json.Number(b)
			}
		}
		data.Rows = append(data.Rows, engine.Row{Data: row})
		return nil
	})
	if err != nil || calls != (rows+page-1)/page || len(data.Rows) != rows {
		t.Fatal("incomplete API", calls, len(data.Rows), err)
	}
	step := func(op string, args ...string) engine.RelStep { return engine.RelStep{Op: op, Args: args} }
	plan := func(steps ...engine.RelStep) *engine.Relation {
		return &engine.Relation{Version: 1, Dataset: "d", Fields: fields, Steps: steps}
	}
	compare := func(name, sql string, steps ...engine.RelStep) {
		t.Run(name, func(t *testing.T) {
			q := plan(steps...)
			if _, e := q.Schema(nil); e != nil {
				t.Fatal(e)
			}
			var out engine.RelTable
			if rows == 18 {
				small, _, e := q.Evaluate(t.Context(), map[string]engine.Result{"d": data}, nil)
				if e != nil {
					t.Fatal(e)
				}
				out = small
			}
			// 强制拆成极小排序段，对照旧内存语义和下游独立 SQL。
			stream, e := engine.NewRelationStream(engine.WithStreamLimits(t.Context(), engine.StreamLimits{SortBytes: sortBytes}), nil, q)
			if e != nil {
				t.Fatal(e)
			}
			defer stream.Close()
			for i := 0; i < len(data.Rows); i += page - 1 {
				if e = stream.Push("d", engine.Result{Columns: data.Columns, Rows: data.Rows[i:min(i+page-1, len(data.Rows))]}); e != nil {
					t.Fatal(e)
				}
			}
			var disk engine.RelTable
			if e = stream.Walk(q, func(batch engine.RelTable) error {
				disk.Columns = batch.Columns
				disk.Rows = append(disk.Rows, batch.Rows...)
				return nil
			}); e != nil {
				t.Fatal(e)
			}
			if rows == 18 && (fmt.Sprint(out.Columns) != fmt.Sprint(disk.Columns) || fmt.Sprint(out.Rows) != fmt.Sprint(disk.Rows)) {
				t.Fatalf("stream mismatch %v vs %v", disk.Rows, out.Rows)
			}
			out = disk
			expected, e := db.Query(t.Context(), with+sql)
			if e != nil {
				t.Fatal(e)
			}
			defer expected.Close()
			i := 0
			for expected.Next() {
				vals, e := expected.Values()
				if e != nil {
					t.Fatal(e)
				}
				if i >= len(out.Rows) || len(vals) != len(out.Columns) {
					t.Fatal("output shape", i, len(out.Rows))
				}
				for j, w := range vals {
					v := out.Rows[i][j]
					if v == nil && w == nil {
						continue
					}
					if v == nil || w == nil {
						t.Fatalf("null %d/%d: %v != %v", i, j, v, w)
					}
					blob, _ := json.Marshal(w)
					s := strings.Trim(string(blob), "\"")
					if n, ok := new(big.Rat).SetString(s); ok && (out.Columns[j].Type == "integer" || out.Columns[j].Type == "decimal") {
						got, valid := v.(*big.Rat)
						if !valid || got.FloatString(9) != n.FloatString(9) {
							t.Fatalf("value %d/%d: %v != %v", i, j, v, s)
						}
					} else if fmt.Sprint(v) != s {
						t.Fatalf("text %d/%d: %v != %v", i, j, v, s)
					}
				}
				i++
			}
			if expected.Err() != nil || i != len(out.Rows) {
				t.Fatal("row count", i, len(out.Rows), expected.Err())
			}
		})
	}
	// 全量旧入口和分批入口都须先完成关系步骤。检查截断、缺表、预算及取消不会交付部分行。
	t.Run("inputGuards", func(t *testing.T) {
		q := plan(step("where", "id<=3"), step("derive", "twice", "id*2"))
		m := engine.Measure{Left: engine.MeasureInput{Dataset: "d", Op: "sum", Field: "twice", Relation: q}, Formula: "value"}
		frames := map[string]engine.Result{"d": data}
		result, err := engine.ExecuteMeasures([]engine.Measure{m}, frames)
		if err != nil || len(result) != 1 || result[0].Value != "12" {
			t.Fatal(result, err)
		}
		ctx, stop := context.WithCancel(t.Context())
		stop()
		if _, _, e := q.Evaluate(ctx, frames, nil); !errors.Is(e, context.Canceled) {
			t.Fatal("cancellation", e)
		}
		if _, _, e := q.Evaluate(t.Context(), nil, nil); e == nil {
			t.Fatal("missing input accepted")
		}
		partial := data
		partial.Truncated = true
		if _, e := engine.ExecuteMeasures([]engine.Measure{m}, map[string]engine.Result{"d": partial}); e == nil {
			t.Fatal("partial input accepted")
		}
		if rows != 18 {
			return
		}
		expanded := plan(step("select", "id"), step("with", "one"), step("crossJoin", "one", "r_"), step("with", "pairs"), step("crossJoin", "pairs", "pair_"))
		if out, _, e := expanded.Evaluate(t.Context(), frames, nil); e == nil || len(out.Rows) > 0 || !strings.Contains(e.Error(), "50000") {
			t.Fatal("join expansion", e)
		}
	})
	compare("projection", "select id,case when v is null then -1 else v*2 end from d where (g in (0,1) or g is null) and id not between 3 and 6 order by g asc nulls first,id desc offset 2 limit 8", step("where", "(g in (0,1) or g is null) and id not between 3 and 6"), step("orderBy", "g asc nulls first", "id desc"), step("offset", "2"), step("limitRows", "8"), step("select", "id", "case when v is null then -1 else v*2 end as amt"))
	compare("stats", "select g,count(*),count(distinct v),sum(v) filter(where id>3),avg(v),var_pop(v),stddev_samp(v),percentile_cont(0.5) within group(order by v),percentile_disc(0.9) within group(order by v) from d group by g having count(*)>2 order by g", step("aggregate", "g", "count(*) as n", "count(distinct v) as d", "sum(v) filter(where id>3) as total", "avg(v) as mean", "var_pop(v) as vp", "stddev_samp(v) as sd", "median(v) as median", "percentile_disc(v,0.9) as p"), step("having", "n>2"), step("orderBy", "g"))
	compare("window", "select id,g,v,rank() over(partition by g order by v),dense_rank() over(partition by g order by v),lag(v) over(partition by g order by id),avg(v) over(partition by g order by id rows between 2 preceding and current row),ntile(4) over(partition by g order by id) from d order by id", step("window", "r", "rank()", "g", "v"), step("window", "dr", "dense_rank()", "g", "v"), step("window", "prev", "lag(v)", "g", "id"), step("window", "mean", "avg(v)", "g", "id", "rows between 2 preceding and current row"), step("window", "bucket", "ntile(4)", "g", "id"))
	for _, op := range []string{"cube", "rollup", "groupingSets"} {
		keys := "g,v"
		sql := op + "(g,v)"
		if op == "groupingSets" {
			sql = "grouping sets((g,v),(g),())"
			keys = "g,v;g;"
		}
		compare(op, "select g,v,grouping(g,v),count(*) from d group by "+sql+" order by 3,1,2", step(op, keys, "count(*) as n"), step("orderBy", "grouping_id,g,v"))
	}
	for _, kind := range []string{"inner", "left", "right", "full", "semi", "anti"} {
		join := engine.RelStep{Op: "join", Args: []string{"g", "g", kind}, Right: plan(step("where", "id<=2"))}
		sql := fmt.Sprintf("select l.id,r.id from d l %s join (select * from d where id<=2) r on l.g=r.g order by 1,2", kind)
		if kind == "semi" || kind == "anti" {
			sql = "select l.id from d l where " + map[bool]string{true: "NOT "}[kind == "anti"] + "exists (select 1 from d r where id<=2 and l.g=r.g) order by 1"
			compare(kind, sql, join, step("select", "id"), step("orderBy", "id"))
			continue
		}
		compare(kind, sql, join, step("select", "id", "r_id"), step("orderBy", "id,r_id"))
	}
	for key, kw := range map[string]string{"unionRows": "union", "unionAllRows": "union all", "intersect": "intersect", "intersectAll": "intersect all", "except": "except", "exceptAll": "except all"} {
		compare(key, "(select g from d where id<=11) "+kw+" (select g from d where id>=9) order by 1", step("where", "id<=11"), step("select", "g"), engine.RelStep{Op: key, Right: plan(step("where", "id>=9"), step("select", "g"))}, step("orderBy", "g"))
	}
	compare("cte", "select a.id,b.id from d a join d b on a.id+1=b.id where a.id<=18 order by 1", step("with", "prior"), step("where", "id<=18"), step("joinOn", "prior", "id+1=r_id"), step("select", "id", "r_id"))
	compare("rangePeers", "select *,sum(v) over(order by g), count(*) over (order by g desc nulls last range between 1 preceding and 1 following),max(v) over(order by g groups between 1 preceding and current row) from d order by id",
		step("window", "running", "sum(v)", "", "g"), step("window", "neighbors", "count(*)", "", "g desc nulls last", "range between 1 preceding and 1 following"), step("window", "greatest", "max(v)", "", "g", "groups between 1 preceding and current row"))
	compare("bounds", "select *,lead(v,2,-1) over(partition by g order by id), lag(v,0) over(order by id), first_value(v) over(order by id rows between 2 following and 4 following),last_value(id) over(order by g,id), nth_value(id,3) over(order by id),sum(v) over(partition by g) from d order by id",
		step("window", "next", "lead(v,2,-1)", "g", "id"), step("window", "here", "lag(v,0)", "", "id"), step("window", "first", "first_value(v)", "", "id", "rows between 2 following and 4 following"), step("window", "tail", "last_value(id)", "", "g,id"), step("window", "third", "nth_value(id,3)", "", "id"), step("window", "total", "sum(v)", "g", ""))
	compare("distribution", "select *,percent_rank() over (order by g), cume_dist() over (order by g) from d order by id", step("window", "p", "percent_rank()", "", "g"), step("window", "c", "cume_dist()", "", "g"))
	compare("unpivot", "select id,k,x from d cross join lateral (values ('g',g),('v',v)) as z(k,x) order by id,k", step("unpivot", "g,v", "k", "x"), step("orderBy", "id,k"))
	compare("pairs", "select a.id,b.id from d a cross join d b where a.id<=2 and b.id<=3 order by 1,2", step("where", "id<=2"), engine.RelStep{Op: "crossJoin", Right: plan(step("where", "id<=3"))}, step("select", "id", "r_id"))
	compare("distinctKeys", "select distinct on(g) id,g,v from d order by g,id desc", step("orderBy", "g,id desc"), step("distinctRows", "g"))
	compare("predicates", "select id from d where g not in (1) and v is not null and v between 0 and 3 and id not between 7 and 12 order by 1", step("notIn", "g", "1"), step("isNotNull", "v"), step("between", "v", "0", "3"), step("notBetween", "id", "7", "12"), step("drop", "g", "v"), step("rename", "id", "test"))
	compare("qualification", "select * from (select *,row_number() over(partition by g order by id) as n from d) z where n<=2 order by id", step("window", "n", "row_number()", "g", "id"), step("qualify", "n<=2"))
	compare("strings", "select g,string_agg(id::text,',' order by id),bool_or(id>10),bool_and(id>0) from d where id<=18000 group by g order by g", step("where", "id<=18000"), step("orderBy", "id"), step("aggregate", "g", "string_agg(cast(id as string),',') as ids", "bool_or(id>10) as any", "bool_and(id>0) as all"), step("orderBy", "g"))
	compare("empty", "select count(*),sum(v) from d where false", step("where", "false"), step("aggregate", "", "count(*) as n", "sum(v) as v"))
	compare("pivot", "select sum(v) filter(where g=1),sum(v) filter(where g=2) from d", step("pivot", "", "g", "sum(v)", "1", "2"))
}
