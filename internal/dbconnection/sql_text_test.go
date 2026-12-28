package dbconnection

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

// TestParseSQLTables 核对语句读取的表与参数。漏掉任何一张表都会让系统表检查失效。
func TestParseSQLTables(t *testing.T) {
	cases := []struct {
		kind, text string
		tables     []string
		params     []string
	}{
		{"mysql", "select a from t1 where d >= :start and d < :end and e > :start;", []string{"t1"}, []string{"start", "end"}},
		{"mysql", "select * from a, b as x left join `c d` y on x.i=y.i -- 注释 from z\n where 1=1", []string{"a", "b", "c d"}, nil},
		{"mysql", "select ':x', \"from q\", 'it''s \\' from z' from t", []string{"t"}, nil},
		{"mysql", "with a as (select * from r1), b as (select * from a join r2 on 1=1) select * from b, r3", []string{"r1", "r2", "r3"}, nil},
		{"mysql", "with a as (select * from a) select * from a", []string{"a"}, nil},
		{"mysql", "with recursive n (i) as (select 1 union all select i+1 from n where i<5) select i from n", nil, nil},
		{"mysql", "select * from (with a as (select 1 x) select * from a) q join a on 1=1", []string{"a"}, nil},
		{"mysql", "select extract(year from d), trim(both ' ' from n), (select max(v) from s) from t", []string{"s", "t"}, nil},
		{"mysql", "select * from ((a join b on 1=1), c)", []string{"a", "b", "c"}, nil},
		{"mysql", "select k, sum(v) s from t group by k with rollup having s>0 union all select 1, 2 from u", []string{"t", "u"}, nil},
		{"mysql", "select * from t where a is not distinct from b", []string{"t"}, nil},
		{"starrocks", "select * from db1.t limit 5", []string{"db1.t"}, nil},
		{"oracle", `select a.id, b."Name" from Orders a, "Mixed" b where a.id = b.id(+)`, []string{"ORDERS", "Mixed"}, nil},
		{"oracle", "select q'[it's :x from z]' v, sysdate from dual", nil, nil},
		{"oracle", "select * from t where d >= to_date(:d, 'YYYY-MM-DD') and h = '12:30'", []string{"T"}, []string{"d"}},
		{"oracle", "select cast(systimestamp as timestamp with time zone) x from t cross apply (select 1 y from u) v", []string{"T", "U"}, nil},
	}
	for _, c := range cases {
		q, err := ParseSQL(c.kind, c.text)
		if err != nil {
			t.Errorf("%s: %v", c.text, err)
			continue
		}
		var tables []string
		for _, x := range q.tables {
			tables = append(tables, strings.TrimPrefix(x.schema+"."+x.name, "."))
		}
		if !slices.Equal(tables, c.tables) || !slices.Equal(q.Parameters(), c.params) {
			t.Errorf("%s: tables=%v params=%v", c.text, tables, q.Parameters())
		}
	}
}

// TestParseSQLRejects 覆盖写入、多语句、锁、系统对象、文件与网络访问，以及藏在注释里的语句。
func TestParseSQLRejects(t *testing.T) {
	cases := map[string][]string{
		"mysql": {"", "delete from t", "update t set a=1", "select 1; drop table t", "select * from t for update", "select * from t lock in share mode",
			"select * into outfile '/tmp/x' from t", "select load_file('/etc/passwd')", "select sleep(5)", "select /*! 1 */ from t", "select /*+ x */ 1 from t",
			"select @@version", "select @a:=1", "select * from t where a=?", "select * from mysql.user.x", "select 'a", "select (1", "select 1)",
			"select * from t where a = 1--1", "select * from information_schema.tables", "select mydb.fn(1)", "table t", "select 1 union table t",
			"select 1from t", "select * from", "select * from t，u", "with a as (select 1) delete from t", "select * from :name", "call p()", "/* x", "select a.b.sleep(1) from t"},
		"starrocks": {"select * from files('path'='s3://x')", "select inspect_related_mv('x')", "insert into t select 1"},
		"oracle": {"select dbms_random.value from dual", "select utl_http.request('http://x') from dual", "select * from sys.user$", "select * from t@link",
			"select httpuritype('http://x').getclob() from dual", "begin null; end;", "select * from table(f(1))", "select pkg.fn(1) from dual",
			"with function f return number is begin return 1; end; select f from dual", "select * from t where a = :1"},
	}
	for kind, list := range cases {
		for _, text := range list {
			_, err := ParseSQL(kind, text)
			var visible *SQLError
			if !errors.As(err, &visible) {
				t.Errorf("%s accepted %q (%v)", kind, text, err)
			}
		}
	}
	if _, err := ParseSQL("postgresql", "select 1"); err == nil {
		t.Error("unsupported connector")
	}
	// 其他业务库可以读取，系统库在任何方言、任何大小写与引号写法下都拒绝。
	for text, allowed := range map[string]bool{"select * from other.t": true, "select * from mine.t": true,
		"select * from mysql.user": false, "select * from `MySQL`.user": false, "select 1 from t join mysql.user u on 1=1": false} {
		q, err := ParseSQL("mysql", text)
		if err != nil || (q.checkSpaces("mine") == nil) != allowed {
			t.Error("space", text, err)
		}
	}
}

// TestCompileSQL 确认参数值只出现在绑定里，重复参数与清单逐个绑定，注释不进入执行文本。
func TestCompileSQL(t *testing.T) {
	text := "select a -- note\n, b from t where a in (:ids) and d>=:d and (d<=:d or c = 1 - -2) and k=:ok and n<:n and concat( 'x', :s)='y'"
	evil := "x' or 1=1 --"
	values := map[string]SQLValue{
		"ids": {Type: "integer", List: true, Values: []any{int64(1), int64(2)}}, "d": {Type: "date", Values: []any{"2026-01-02"}},
		"ok": {Type: "boolean", Values: []any{true}}, "n": {Type: "decimal", Values: []any{"-12.50"}}, "s": {Type: "string", Values: []any{evil}},
	}
	for kind, want := range map[string]string{
		"mysql":  "a IN(?, ?)",
		"oracle": "a in (:1, :2)",
	} {
		q, err := ParseSQL(kind, text)
		if err != nil {
			t.Fatal(err)
		}
		out, err := q.compile(values)
		if err != nil {
			t.Fatal(err)
		}
		if len(out.args) != 6 || out.args[5] != evil || strings.Contains(out.text, "note") || strings.Contains(out.text, evil) || strings.Contains(out.text, "--") {
			t.Fatal(out)
		}
		squash := func(s string) string { return strings.ToLower(strings.ReplaceAll(s, " ", "")) }
		if !strings.Contains(squash(out.text), squash(want)) || !strings.Contains(out.text, "TRUE") || !strings.Contains(out.text, "concat(") {
			t.Fatal(out.text)
		}
		if kind == "oracle" && !strings.Contains(out.text, ":6") {
			t.Fatal(out.text)
		}
		// 重新拼成的语句再次解析后应得到相同的表，确保拼接没有改变结构。
		again, err := ParseSQL(kind, strings.NewReplacer("?", "0", ":1", "0", ":2", "0", ":3", "0", ":4", "0", ":5", "0", ":6", "0").Replace(out.text))
		if err != nil || !slices.Equal(again.tables, q.tables) {
			t.Fatal(err, out.text)
		}
		for _, bad := range []map[string]SQLValue{{}, {"ids": {Type: "integer", Values: []any{int64(1), int64(2)}}}, {"ids": {Type: "integer", Values: []any{"1"}}}, {"ids": {Type: "date", Values: []any{"nope"}}}} {
			if _, err := q.compile(bad); err == nil {
				t.Fatal("accepted", bad)
			}
		}
	}
}

// TestSQLListParameter 确认只有单独写在 IN 括号中的参数按清单识别。
func TestSQLListParameter(t *testing.T) {
	q, err := ParseSQL("mysql", "SELECT a FROM t WHERE a in ( :many ) AND b = (:one) AND c IN (:x, :y)")
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]bool{"many": true, "one": false, "x": false, "y": false} {
		if got := q.ListParameter(name); got != want {
			t.Errorf("%s = %v, want %v", name, got, want)
		}
	}
}
