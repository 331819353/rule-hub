package dbconnection

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"rulehub/internal/engine"
)

// TestSharedSQLDatasets 在现有共享实例上执行真实语句，核对类型识别、参数绑定顺序、筛选、排序和错误说明。
func TestSharedSQLDatasets(t *testing.T) {
	kinds := []string{}
	if os.Getenv("RULEHUB_VERIFY_DIALECTS") == "1" {
		kinds = append(kinds, "mysql", "starrocks")
	}
	if os.Getenv("RULEHUB_VERIFY_ORACLE") == "1" {
		kinds = append(kinds, "oracle")
	}
	if len(kinds) == 0 {
		t.Skip("requires shared business instances")
	}
	for _, kind := range kinds {
		t.Run(kind, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
			defer cancel()
			target, err := NewResultTarget(sharedTestConfig(kind))
			password := os.Getenv("RULEHUB_" + strings.ToUpper(kind) + "_PASSWORD")
			if err != nil || password == "" {
				t.Fatal("shared configuration", err)
			}
			table, from := "rulehub_v3_metrics", " from dual"
			if kind == "oracle" {
				table = "rulehub_v3_rt_store_sales"
			}
			if kind == "starrocks" {
				from = ""
			}
			run := func(text string, params map[string]SQLValue, conditions ...engine.Condition) (ResultTable, engine.Table, []engine.RawRow, error) {
				query := SQLQuery{Text: text, Params: params}
				described, err := target.DescribeSQL(ctx, password, query)
				if err != nil {
					return described, engine.Table{}, nil, err
				}
				described.Query = &query
				view := engine.Table{ID: "sql", NonUniqueSortKey: true, SortKeyFieldIDs: described.SortKey}
				for _, c := range described.Columns {
					view.Fields = append(view.Fields, engine.Field{ID: strings.ToLower(c.Name), ColumnName: c.Name, Type: c.Type, Nullable: true})
				}
				rows, err := target.Read(ctx, password, described, view, engine.SourceProjection{}, nil, conditions...)
				return described, view, rows, err
			}
			values := map[string]SQLValue{
				"s": {Type: "string", Values: []any{"O'Brien 门店"}}, "i": {Type: "integer", Values: []any{int64(42)}},
				"n": {Type: "decimal", Values: []any{"-12.50"}}, "d": {Type: "date", Values: []any{"2026-03-04"}},
				"t": {Type: "timestamp", Values: []any{"2026-03-04T00:30:00Z"}}, "ids": {Type: "integer", List: true, Values: []any{int64(1), int64(42)}},
			}
			// 参数作为输出返回，可以直接看出绑定顺序和时区是否正确。
			described, view, rows, err := run("select 1 as k, :s as s, :n as n, :d as d, :t as t, case when :i in (:ids) then 'yes' else 'no' end as hit"+from+
				" union all select 2, 'other', :n + 1, :d, :t, 'no'"+from, values,
				engine.Condition{FieldID: "s", Operator: "eq", Value: "O'Brien 门店"}, engine.Condition{FieldID: "t", Operator: "gte", Value: "2026-03-04T00:30:00Z"})
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("columns %+v rows %v", described.Columns, rows)
			if len(rows) != 1 || rows[0]["s"] != "O'Brien 门店" || rows[0]["hit"] != "yes" || rows[0]["t"] != "2026-03-04T00:30:00Z" ||
				!strings.HasPrefix(strings.TrimRight(rowText(rows[0]["n"]), "0"), "-12.5") {
				t.Fatal("round trip", rows)
			}
			if got := rowText(rows[0]["d"]); got != "2026-03-04" && got != "2026-03-03T16:00:00Z" {
				t.Fatal("date", got)
			}
			options, err := target.ReadValues(ctx, password, described, view, view.Fields[1], nil, ResultValuePage{Limit: 10})
			if err != nil || len(options) != 2 {
				t.Fatal("values", options, err)
			}

			described, _, rows, err = run("with x as (select * from "+table+") select count(*) as total, max(1) as one from x", nil)
			if err != nil || len(rows) != 1 || rowText(rows[0]["total"]) == "0" {
				t.Fatal("table", described.Columns, rows, err)
			}
			t.Logf("aggregate %+v %v", described.Columns, rows)

			// 早期页面把条件直接写进语句，已保存的这类语句仍须能执行。
			mark := "`"
			if kind == "oracle" {
				mark = `"`
			}
			column := func(name string) string {
				if kind == "oracle" {
					name = strings.ToUpper(name)
				}
				return "rulehub_filter." + mark + name + mark
			}
			data := "select 'east shop' as region, 10 as amt" + from + " union all select 'east shop', 5" + from + " union all select 'west', 7" + from
			for name, inner := range map[string]string{
				"union": data,
				"group": "select region, sum(amt) as amt from (" + data + ") g group by region",
				"with":  "with w as (" + data + ") select region, amt from w -- 末尾注释",
			} {
				_, _, rows, err := run("SELECT * FROM (\n"+inner+"\n) rulehub_filter\nWHERE "+column("region")+" IN (:region)\n  AND INSTR("+column("region")+", :word) > 0\n  AND "+
					column("region")+" <> :skip\n  AND "+column("amt")+" >= :amt_start\n  AND "+column("amt")+" <= :amt_end", map[string]SQLValue{
					"region": {Type: "string", List: true, Values: []any{"east shop", "west"}}, "word": {Type: "string", Values: []any{"shop"}}, "skip": {Type: "string", Values: []any{"west"}},
					"amt_start": {Type: "decimal", Values: []any{"10"}}, "amt_end": {Type: "integer", Values: []any{int64(20)}}})
				if err != nil || len(rows) != 1 || rows[0]["region"] != "east shop" {
					t.Fatal("generated filter", name, rows, err)
				}
			}

			// 可选条件、多字段关键字与多值命中。标识列依次为逗号、顿号、JSON 数组写法，第四行只含名称相近的值。
			factories := "select 'F1' as code, '冰箱,空调' as category, '青岛园区' as park, 'one' as nick" + from + " union all select 'F2', '洗衣机、 冰箱', '合肥', '青岛二厂'" + from +
				" union all select 'F3', '[\"空调\", \"厨电\"]', '重庆', null" + from + " union all select 'F4', '冰箱冷柜', null, 'four'" + from
			fold := func(name string) string {
				if kind == "oracle" {
					return strings.ToUpper(name)
				}
				return name
			}
			wrapped, err := FilteredSQL(kind, factories, []SQLFilter{{"code", "eq", []string{fold("code")}}, {"keyword", "contains", []string{fold("park"), fold("nick")}},
				{"category", "any", []string{fold("category")}}, {"skip", "ne", []string{fold("code")}}, {"codes", "in", []string{fold("code")}}, {"low", "ge", []string{fold("code")}}, {"high", "le", []string{fold("code")}}})
			if err != nil {
				t.Fatal(err)
			}
			text := func(values ...any) SQLValue { return SQLValue{Type: "string", List: true, Values: values} }
			for _, c := range []struct {
				want   string
				params map[string]SQLValue
			}{
				{"F1 F2 F3 F4", nil}, {"F2 F3", map[string]SQLValue{"low": text("F2"), "high": text("F3")}}, {"F1", map[string]SQLValue{"codes": text("F1", "F4"), "skip": text("F4")}}, {"F1 F2", map[string]SQLValue{"keyword": text("青岛")}}, {"F1 F2", map[string]SQLValue{"category": text("冰箱")}},
				{"F1 F2 F3", map[string]SQLValue{"category": text("洗衣机", "空调")}}, {"F2", map[string]SQLValue{"code": text("F2"), "keyword": text("青岛"), "category": text("冰箱", "厨电")}}, {"", map[string]SQLValue{"category": text("箱")}},
			} {
				_, _, rows, err := run(wrapped, c.params)
				codes := []string{}
				for _, row := range rows {
					codes = append(codes, rowText(row["code"]))
				}
				slices.Sort(codes)
				if err != nil || strings.Join(codes, " ") != c.want {
					t.Fatal("optional filter", c, codes, err)
				}
			}

			// 业务名称取自真实表的列注释，经过子查询与汇总后仍能找到。
			commented := map[string][3]string{
				"mysql":     {"p_rulehub__local.rulehub_cap_budget", "budget_wan", "收入预算(万元)"},
				"starrocks": {"rulehub_v3_comment_check", "sales_amt", "销售额(元)"},
				"oracle":    {"rulehub_v3_rt_store_sales", "SALES_AMT", "销售额(元)"},
			}[kind]
			comments, err := target.SQLColumnComments(ctx, password, "select x.total from (select sum("+commented[1]+") as total from "+commented[0]+") x", []string{"total"})
			if err != nil || comments["total"] != commented[2] {
				t.Fatal("comments", comments, err)
			}

			// 连接停在另一个业务空间时，写明库名或 Schema 仍可读取，未限定的名称则找不到。
			if other := os.Getenv("RULEHUB_VERIFY_OTHER_SPACE"); other != "" {
				home := target.config.Database
				moved := target
				if kind == "oracle" {
					home, moved.config.Schema = strings.Trim(target.config.Schema, `"`), other
				} else {
					moved.config.Database = other
					// 共用实例的传输设置按库名识别，部署配置须与连接的库一致。
					t.Setenv("RULEHUB_"+strings.ToUpper(kind)+"_DATABASE", other)
				}
				got, err := moved.DescribeSQL(ctx, password, SQLQuery{Text: "select count(*) as total from " + home + "." + table})
				if err != nil || len(got.Columns) != 1 {
					t.Error("other space", got.Columns, err)
				}
				if _, err := moved.DescribeSQL(ctx, password, SQLQuery{Text: "select count(*) as total from " + table}); err == nil {
					t.Error("unqualified name resolved outside the current space")
				}
				if kind != "oracle" {
					t.Setenv("RULEHUB_"+strings.ToUpper(kind)+"_DATABASE", home)
				}
			}

			// 作者能看到的问题必须是可读说明，不能带出账号或地址。
			bad := map[string]string{
				"unknown column": "select missing_column from " + table,
				"unknown table":  "select 1 as a from missing_table",
				"duplicate":      "select 1 as a, 2 as a" + from,
				"no alias":       "select count(*) from " + table,
				"foreign space":  "select * from other_space." + table,
				"system space":   "select 1 as a from mysql.user",
				"missing value":  "select :absent as a" + from,
			}
			if kind == "oracle" {
				bad["public synonym"] = "select username from all_users"
				bad["system space"] = "select 1 as a from audsys.aud$unified"
			}
			for name, text := range bad {
				_, _, _, err := run(text, nil)
				var visible *SQLError
				if !errors.As(err, &visible) || strings.Contains(err.Error(), target.config.Host) || strings.Contains(err.Error(), password) {
					t.Errorf("%s: %v", name, err)
				} else {
					t.Log(name, "→", err)
				}
			}
		})
	}
}

func rowText(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}
