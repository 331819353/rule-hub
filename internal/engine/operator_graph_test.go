package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"os"
	"slices"
	"strings"
	"testing"

	"rulehub/internal/sharedservices"
)

// TestOperatorGraphBinding 验证稳定节点和公共祖先，只读序列化后仍然能识别越界、孤立及伪造节点。
func TestOperatorGraphBinding(t *testing.T) {
	in := MeasureInput{Dataset: "d", Field: "x", Op: "sum"}
	base := Measure{Rules: []string{"r"}, Label: "合计", Left: in, Formula: "value"}
	second := base
	second.Steps = []OperatorStep{{Op: "rank", Order: "desc"}, {Op: "limit", N: 5}}
	ms := []Measure{base, second}
	g, err := BuildOperatorGraph(ms)
	if err != nil || len(g.Nodes) != 6 || g.Nodes[4].Parents[0] != g.Roots[0] {
		t.Fatal("common branch not shared", g, err)
	}
	plan := CompiledRulePlan{Format: OperatorFormat, Compiler: OperatorCompiler, InputDigest: "f", Graph: g, QueryBlocks: []QueryBlock{{ID: "q", DatasetIDs: []string{"d"}, RuleInputs: map[string][]string{"r": {"d"}}, Grain: []string{"all"}, Input: &in, Scoped: true}}}
	rules := []RuleCoverage{{RuleID: "r", Kind: "logic", Applied: []string{"d"}}}
	raw, _ := json.Marshal(plan)
	var copy CompiledRulePlan
	if json.Unmarshal(raw, &copy) != nil || copy.CheckCoverage(rules) != nil || copy.CheckOperatorBindings(ms) != nil {
		t.Fatal("plan cannot round-trip")
	}
	copy.Graph.Nodes[1].Parents[0] = copy.Graph.Nodes[1].ID
	if copy.CheckCoverage(rules) == nil {
		t.Fatal("cycle accepted")
	}
	plan.QueryBlocks[0].RuleInputs["extra"] = []string{"d"}
	if plan.CheckOperatorBindings(ms) == nil {
		t.Fatal("extra source accepted")
	}
	for _, s := range []OperatorStep{{Op: "limit", N: 5}, {Op: "sql"}, {Op: "threshold", Compare: "eq", Value: "1"}, {Op: "sort", Order: "asc", N: 4}, {Op: "lag", N: 1}} {
		base.Steps = []OperatorStep{s}
		if CheckMeasures([]Measure{base}, rules, map[string]map[string]string{"d": {"x": "decimal"}}) == nil {
			t.Fatal("invalid step", s)
		}
	}
}

// TestOperatorValues 使用纯算术边界核对同比、阈值、并列名次及前五名修改不会污染上游。
func TestOperatorValues(t *testing.T) {
	in := MeasureInput{Dataset: "d", Op: "sum", Field: "x", Month: "month", By: []string{"area"}}
	base := Measure{Formula: "yoy", Left: in, Precision: 2}
	top := base
	top.Steps = []OperatorStep{{Op: "having", Compare: "lt", Value: "-10"}, {Op: "rank", Order: "asc"}, {Op: "limit", N: 2, Ties: true}, {Op: "threshold", Compare: "lt", Value: "-20", Notice: "风险"}}
	run, err := NewOperatorRun([]Measure{base, top})
	if err != nil {
		t.Fatal(err)
	}
	groups := map[string][]Rollup{}
	for i, x := range []string{"90", "80", "79.996", "80"} {
		keys := []string{fmt.Sprint(i)}
		groups[in.InputKey()] = append(groups[in.InputKey()], Rollup{Keys: keys, Month: "2025-11", Count: 1, Value: "100"}, Rollup{Keys: keys, Month: "2026-11", Count: 1, Value: x})
	}
	out, err := run.Finish(t.Context(), groups)
	if err != nil || len(out) != 7 || out[4].Value != "-20.00" || out[4].Rank != 1 || out[4].Notice != "风险" || out[5].Rank != 2 || out[6].Rank != 2 || out[5].Notice != "" || out[2].Notice != "" || out[2].Rank != 0 {
		t.Fatal(out, err)
	}
	if _, err = run.Finish(t.Context(), groups); err == nil {
		t.Fatal("execution reused")
	}
	for _, v := range []string{"0", ""} {
		run, _ = NewOperatorRun([]Measure{base})
		rows := slices.Clone(groups[in.InputKey()])
		if v == "" {
			rows = rows[1:]
		} else {
			rows[0].Value = v
		}
		if _, err = run.Finish(t.Context(), map[string][]Rollup{in.InputKey(): rows}); err == nil {
			t.Fatal("missing or zero prior period accepted")
		}
	}
}

// TestOperatorRelations 验证按前缀键的多对一、集合去重、窗口方向以及重复键失败。
func TestOperatorRelations(t *testing.T) {
	a := MeasureInput{Dataset: "a", By: []string{"org", "item"}, Op: "sum", Field: "x"}
	b := MeasureInput{Dataset: "b", By: []string{"org"}, Op: "unique", Field: "x"}
	m := Measure{Left: a, Right: &b, Join: "manyToOne", Formula: "percent"}
	totals := map[string][]Rollup{a.InputKey(): {{Keys: []string{"x", "a"}, Value: "5", Count: 1}, {Keys: []string{"x", "b"}, Value: "2", Count: 1}}, b.InputKey(): {{Keys: []string{"x"}, Value: "10", Count: 1}}}
	run, _ := NewOperatorRun([]Measure{m})
	vs, err := run.Finish(t.Context(), totals)
	if err != nil || len(vs) != 2 || vs[0].Value != "50" || vs[1].Value != "20" {
		t.Fatal(vs, err)
	}
	totals[b.InputKey()][0].Count = 2
	run, _ = NewOperatorRun([]Measure{m})
	if _, err = run.Finish(t.Context(), totals); err == nil {
		t.Fatal("duplicate dimension accepted")
	}
	union := Measure{Left: a, Right: &a, Formula: "union"}
	all := union
	all.Formula = "unionAll"
	run, _ = NewOperatorRun([]Measure{union, all})
	vs, err = run.Finish(t.Context(), totals)
	if err != nil || len(vs) != 6 || vs[0].Side != 3 {
		t.Fatal(vs, err)
	}
	source := MeasureInput{Dataset: "a", Op: "sum", Month: "m", Field: "x"}
	var rows []Rollup
	for i := 1; i <= 3; i++ {
		rows = append(rows, Rollup{Month: fmt.Sprintf("2026-%02d", i), Count: 1, Value: fmt.Sprint(i)})
	}
	for _, op := range []string{"lag", "lead"} {
		m := Measure{Left: source, Formula: "value", Steps: []OperatorStep{{Op: op, N: 1}}}
		shift := func(rs []Rollup) ([]MeasureValue, error) {
			r, err := NewOperatorRun([]Measure{m})
			if err != nil {
				return nil, err
			}
			return r.Finish(t.Context(), map[string][]Rollup{source.InputKey(): rs})
		}
		result, e := shift(rows)
		if e != nil || len(result) != 2 || op == "lead" && result[0].Exact != "2" || op == "lag" && result[0].Period != "2026-02" {
			t.Fatal(op, result, e)
		}
		if _, e = shift([]Rollup{rows[0], rows[2]}); e == nil {
			t.Fatal("missing month accepted")
		}
	}
}

// TestOperatorSharedBatches 仅由共用 PostgreSQL 产生输入并独立汇总，同一组跨过 256 列，核对边界及错误隔离。
func TestOperatorSharedBatches(t *testing.T) {
	if os.Getenv("RULEHUB_VERIFY_PGVECTOR") != "1" {
		t.Skip("requires configured shared PostgreSQL")
	}
	db, err := sharedservices.OpenPostgres(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var ms []Measure
	for _, op := range []string{"sum", "avg", "distinct", "count", "min", "max"} {
		ms = append(ms, Measure{Formula: "value", Precision: 3, Left: MeasureInput{Op: op, Dataset: "d", Field: "x"}})
	}
	var expected [6]string
	if err = db.QueryRow(t.Context(), `select round(sum(v),3)::text,round(avg(v),3)::text,round(count(distinct v),3)::text,round(count(*),3)::text,round(min(v),3)::text,round(max(v),3)::text from (select (n%17)*1.25 v from generate_series(1,513) n) q`).Scan(&expected[0], &expected[1], &expected[2], &expected[3], &expected[4], &expected[5]); err != nil {
		t.Fatal(err)
	}
	for _, size := range []int{1, 256, 257, 513} {
		run, _ := NewOperatorRun(ms)
		err = ScanOperators(t.Context(), "d", func(push func(Result) error) error {
			q, err := db.Query(t.Context(), `select ((n%17)*1.25)::text from generate_series(1,513) n order by case when $1::int=257 then -n else n end`, size)
			if err != nil {
				return err
			}
			defer q.Close()
			batch := Result{Columns: []Column{{FieldID: "x", Field: "x", Type: "decimal"}}}
			for q.Next() {
				var v string
				if err = q.Scan(&v); err != nil {
					return err
				}
				batch.Rows = append(batch.Rows, Row{Data: map[string]any{"x": v}})
				if len(batch.Rows) == size {
					if err = push(batch); err != nil {
						return err
					}
					batch.Rows = nil
				}
			}
			if err = q.Err(); err != nil {
				return err
			}
			return push(batch)
		}, run)
		if err != nil {
			t.Fatal(err)
		}
		out, err := run.Finish(t.Context(), nil)
		if err != nil || len(out) != 6 {
			t.Fatal(err)
		}
		for i, row := range out {
			if row.Value != expected[i] {
				t.Fatal(size, row, expected)
			}
		}
		t.Log("batch size", size, run.Stats)
	}
}

// TestOperatorGuards 精确检查扫描及分组数上界、取消和不完整输入，不依赖连接器。
func TestOperatorGuards(t *testing.T) {
	in := MeasureInput{Dataset: "d", Field: "x", Op: "sum"}
	for _, n := range []int{MaxOperatorRows, MaxOperatorRows + 1} {
		r, _ := NewOperatorRun([]Measure{{Formula: "value", Left: in}})
		err := ScanOperators(t.Context(), "d", func(yield func(Result) error) error {
			return yield(Result{Examined: n, Columns: []Column{{FieldID: "x", Field: "x"}}})
		}, r)
		if (err != nil) != (n > MaxOperatorRows) {
			t.Fatal(n, err)
		}
	}
	in.By = []string{"id"}
	var rows []Rollup
	for i := 0; i <= MaxOperatorGroups; i++ {
		rows = append(rows, Rollup{Keys: []string{fmt.Sprint(i)}, Count: 1, Value: "1"})
	}
	for _, n := range []int{MaxOperatorGroups, MaxOperatorGroups + 1} {
		r, _ := NewOperatorRun([]Measure{{Formula: "value", Left: in}})
		_, err := r.Finish(t.Context(), map[string][]Rollup{in.InputKey(): rows[:n]})
		if (err != nil) != (n > MaxOperatorGroups) {
			t.Fatal(n, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	r, _ := NewOperatorRun([]Measure{{Formula: "value", Left: in}})
	if _, err := r.Finish(ctx, nil); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := ScanOperators(t.Context(), "d", func(func(Result) error) error { return nil }, r); err == nil || !strings.Contains(err.Error(), "结束") {
		t.Fatal(err)
	}
}

// TestOperatorProjectionAndDecisions 验证同列不同派生方式互不污染、显式空值、负目标和二次排序语义。
func TestOperatorProjectionAndDecisions(t *testing.T) {
	cols := []Column{{FieldID: "x", Field: "x", Type: "decimal"}, {FieldID: "k", Field: "k", Type: "string"}}
	row := Row{Data: map[string]any{"x": "3.50", "k": "退货"}}
	in := MeasureInput{Dataset: "d", Op: "sum", Field: "x", Derive: &InputTransform{Op: "case", When: &Predicate{Field: "k", Op: "eq", Value: "退货"}, Value: "0"}}
	check := func(r Row, want string) {
		t.Helper()
		run, err := NewOperatorRun([]Measure{{Formula: "value", Precision: 2, Left: in}})
		if err != nil {
			t.Fatal(err)
		}
		err = ScanOperators(t.Context(), "d", func(yield func(Result) error) error { return yield(Result{Columns: cols, Rows: []Row{r}}) }, run)
		var out []MeasureValue
		if err == nil {
			out, err = run.Finish(t.Context(), nil)
		}
		if want == "" {
			if err == nil {
				t.Fatal("invalid decimal cast")
			}
			return
		}
		if err != nil || len(out) != 1 || out[0].Value != want || row.Data["x"] != "3.50" {
			t.Fatal(want, out, err)
		}
	}
	check(row, "0.00")
	in.Derive = &InputTransform{Op: "coalesce", Value: "1"}
	check(Row{}, "1.00")
	in.Derive = &InputTransform{Op: "cast"}
	check(row, "3.50")
	in.Field = "k"
	check(row, "")
	a := MeasureInput{Dataset: "a", Field: "x", Op: "sum", By: []string{"k"}}
	b := a
	b.Dataset = "b"
	profit := Measure{Left: a, Right: &b, Formula: "profitPercent", Steps: []OperatorStep{{Op: "rowNumber", Order: "asc"}}}
	run, err := NewOperatorRun([]Measure{profit})
	if err != nil {
		t.Fatal(err)
	}
	totals := map[string][]Rollup{}
	for _, k := range []string{"A", "B"} {
		totals[a.InputKey()] = append(totals[a.InputKey()], Rollup{Count: 1, Value: "-8", Keys: []string{k}})
		totals[b.InputKey()] = append(totals[b.InputKey()], Rollup{Count: 1, Value: "-10", Keys: []string{k}})
	}
	values, err := run.Finish(t.Context(), totals)
	if err != nil || len(values) != 2 || values[0].Exact != "120" || values[0].Rank != 1 || values[1].Rank != 2 {
		t.Fatal("negative target and row numbers", values, err)
	}
	if _, e := NewOperatorRun([]Measure{{Steps: []OperatorStep{{Op: "aggregate"}}}}); e == nil {
		t.Fatal("injected aggregate step")
	}
}
