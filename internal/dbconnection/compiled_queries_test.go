package dbconnection

import (
	"context"
	"maps"
	"os"
	"strings"
	"testing"
	"time"

	"rulehub/internal/engine"
)

// TestAggregationBinding 仅登记标识符可以进入 SQL。验证三种连接器都将值独立传递。
func TestAggregationBinding(t *testing.T) {
	for _, kind := range []string{"oracle", "mysql", "starrocks"} {
		schema := "mock_data"
		if kind == "oracle" {
			schema = "MOCK_APP"
		}
		r := ResultTable{Relation: Relation{Schema: schema, Table: "RULEHUB_V3_METRICS"}}
		table := engine.Table{Fields: []engine.Field{{ID: "a", ColumnName: "ACTUAL_AMT"}, {ID: "b", ColumnName: "ITEM_KIND"}}}
		in := engine.MeasureInput{Field: "a", Op: "sum", By: []string{"b"}, Where: []engine.Predicate{{Field: "b", Op: "eq", Value: "O'Brien"}}}
		query, args, err := CompileAggregation(kind, r, table, in)
		if err != nil || len(args) != 1 || args[0] != "O'Brien" || strings.Contains(query, "Brien") || !strings.Contains(query, "GROUP BY") {
			t.Fatal(kind, query, err)
		}
		in.Where[0].Field = "absent"
		if _, _, err = CompileAggregation(kind, r, table, in); err == nil {
			t.Fatal("unknown field")
		}
	}
}

// TestSharedMeasureDialects 仅连接白名单内的现有共享实例，核对四类行业边界及两种数据库间按键对齐。
func TestSharedMeasureDialects(t *testing.T) {
	if os.Getenv("RULEHUB_VERIFY_DIALECTS") != "1" {
		t.Skip("requires shared metrics tables")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	totals := map[string][]engine.Rollup{}
	for _, kind := range []string{"mysql", "starrocks"} {
		cfg := Config{ConnectorType: kind, Host: "mock-" + kind, Database: "mock_data", Username: "mock_app", Port: map[string]int{"mysql": 3306, "starrocks": 9030}[kind]}
		password := os.Getenv("RULEHUB_" + strings.ToUpper(kind) + "_PASSWORD")
		target, err := NewResultTarget(cfg)
		if err != nil || password == "" {
			t.Fatal("shared configuration", kind, err)
		}
		r, err := target.Describe(ctx, password, Relation{Schema: "mock_data", Table: "rulehub_v3_metrics"})
		if err != nil {
			t.Fatal(kind, err)
		}
		table := engine.Table{ID: "fixture", SourceID: kind}
		for _, f := range r.Columns {
			table.Fields = append(table.Fields, engine.Field{ID: f.Name, ColumnName: f.Name, Type: f.Type, Nullable: f.Nullable})
		}
		var blocks []engine.QueryBlock
		// 先冻结输入和生成语句，再调用与生产相同的字典复核及下推执行。
		for _, in := range fixtureMeasures(kind) {
			query, _, e := CompileAggregation(kind, r, table, in)
			if e != nil {
				t.Fatal(e)
			}
			blocks = append(blocks, engine.QueryBlock{Input: &in, SQL: query})
		}
		rows, e := target.ReadRollups(ctx, password, r, table, blocks)
		if e != nil {
			t.Fatal(kind, e)
		}
		maps.Copy(totals, rows)
		// 对同一张既有表再执行一次有序明细扫描，逐组比较真实的 Go 状态与下推结果。
		var direct []engine.Measure
		for _, in := range fixtureMeasures(kind) {
			direct = append(direct, engine.Measure{Left: in, Formula: "value", Precision: 4})
		}
		run, err := engine.NewOperatorRun(direct)
		if err != nil {
			t.Fatal(err)
		}
		err = engine.ScanOperators(ctx, kind, func(push func(engine.Result) error) error {
			var batch engine.Result
			for _, f := range table.Fields {
				batch.Columns = append(batch.Columns, engine.Column{FieldID: f.ID, Field: f.ID, Type: f.Type})
			}
			return target.ScanRows(ctx, password, r, table, engine.SourceProjection{}, nil, nil, func(row engine.RawRow) error {
				batch.Rows = []engine.Row{{Data: row}}
				return push(batch)
			})
		}, run)
		if err != nil {
			t.Fatal(kind, err)
		}
		if _, err = run.Finish(ctx, rows); err != nil {
			t.Fatal(kind, err)
		}
		t.Logf("%s SQL vs Go groups verified, stats=%+v", kind, run.Stats)
		checkIndustryMeasures(t, kind, kind, totals)
	}
	checkIndustryMeasures(t, "mysql", "starrocks", totals)
	checkIndustryMeasures(t, "starrocks", "mysql", totals)
}

// fixtureMeasures 为各行业选择真实表中的独立分组或过滤条件。周次按完整年周值匹配。
func fixtureMeasures(ds string) []engine.MeasureInput {
	makeInput := func(field, filter, value string) engine.MeasureInput {
		return engine.MeasureInput{Dataset: ds, Op: "sum", Field: field, Where: []engine.Predicate{{Field: filter, Op: "eq", Value: value}}}
	}
	factory := makeInput("actual_amt", "scenario", "factory")
	factory.By = []string{"object_key"}
	factory.Month = "period_key"
	inputs := []engine.MeasureInput{factory, makeInput("actual_amt", "item_kind", "child"), makeInput("actual_amt", "item_kind", "parent")}
	for _, field := range []string{"actual_amt", "base_amt"} {
		shop := makeInput(field, "period_key", "2026-W46")
		shop.Where = append(shop.Where, engine.Predicate{Field: "object_key", Op: "eq", Value: "web"})
		inputs = append(inputs, makeInput(field, "scenario", "hospital"), shop, makeInput(field, "object_key", "empty"))
	}
	return inputs
}

// checkIndustryMeasures 单源与跨源均用同一套精确值检查排名、父子层次、加权平均与零分母。
func checkIndustryMeasures(t *testing.T, a, b string, totals map[string][]engine.Rollup) {
	t.Helper()
	left, right := fixtureMeasures(a), fixtureMeasures(b)
	cases := []engine.Measure{
		{Left: left[0], Formula: "mom", Precision: 2, Rank: true, Order: "desc"},
		{Left: left[1], Right: &right[2], Formula: "difference", Precision: 2},
		{Left: left[3], Right: &right[6], Formula: "ratio", Precision: 2},
		{Left: left[4], Right: &right[7], Formula: "percent", Precision: 2},
	}
	values, err := engine.Evaluate(cases, nil, totals)
	if err != nil || len(values) != 5 {
		t.Fatal(a, b, err)
	}
	run, err := engine.NewOperatorRun(cases)
	if err != nil {
		t.Fatal(err)
	}
	actual, err := run.Finish(t.Context(), totals)
	if err != nil || len(actual) != len(values) {
		t.Fatal("v2 results", a, b, err)
	}
	for i, x := range []string{"25.00", "-10.00", "0.00", "8.33", "11.00"} {
		if values[i].Value != x || actual[i].Value != x || actual[i].Rank != values[i].Rank {
			t.Fatalf("%s/%s %d: %v", a, b, i, values[i])
		}
	}
	if values[0].Rank != 1 || values[1].Rank != 2 || values[0].Object[0] != "A" {
		t.Fatal("ranking")
	}
	if _, err = engine.Evaluate([]engine.Measure{{Left: left[5], Right: &right[8], Formula: "ratio"}}, nil, totals); err == nil {
		t.Fatal("zero denominator")
	}
	t.Logf("%s/%s four scenarios verified", a, b)
}
