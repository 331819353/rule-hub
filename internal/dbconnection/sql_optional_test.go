package dbconnection

import (
	"strings"
	"testing"
)

// TestSQLOptionalConditions 核对可选条件缺值时整段去掉、齐全时保留，以及多值匹配的展开。
func TestSQLOptionalConditions(t *testing.T) {
	text := "select a from t where 1 = 1 [[and b = :b]] [[and (c > :c or d in (:d))]] and e = :e and (instr(a, :b2) > 0)"
	q, err := ParseSQL("mysql", text)
	if err != nil {
		t.Fatal(err)
	}
	if !q.OptionalParameter("b") || !q.OptionalParameter("d") || q.OptionalParameter("e") || q.OptionalParameter("absent") {
		t.Fatal("optional")
	}
	one := func(v any) SQLValue { return SQLValue{Type: "string", Values: []any{v}} }
	run := func(kind, text string, values map[string]SQLValue) (sqlSource, error) {
		_, source, err := prepareSQL(Config{ConnectorType: kind}, SQLQuery{Text: text, Params: values})
		// 空格只影响排版，比较时忽略。
		source.text = strings.ReplaceAll(source.text, " ", "")
		return source, err
	}
	got, err := run("mysql", text, map[string]SQLValue{"e": one("x"), "b2": one("y"), "c": one("z")})
	if err != nil || got.text != "selectafromtwhere1=1ande=?and(instr(a,?)>0)" || len(got.args) != 2 {
		t.Fatalf("%q %v %v", got.text, got.args, err)
	}
	if got, err = run("mysql", text, map[string]SQLValue{"e": one("x"), "b2": one("y"), "b": one("k")}); err != nil || !strings.Contains(got.text, "1=1andb=?ande") || got.args[0] != "k" {
		t.Fatalf("%q %v %v", got.text, got.args, err)
	}
	if _, err = run("mysql", text, map[string]SQLValue{"b2": one("y")}); err == nil {
		t.Fatal("required value missing")
	}
	// 多值匹配按完整值比较，分隔符不会进入绑定参数。
	multi := "select a from t x where a > :n [[and has_any(x.`b`, :list)]]"
	if q, err = ParseSQL("mysql", multi); err != nil || !q.ListParameter("list") || q.ListParameter("n") {
		t.Fatal("list", err)
	}
	got, err = run("mysql", multi, map[string]SQLValue{"n": one("1"), "list": {Type: "string", List: true, Values: []any{"冰箱", " \"空调\"、洗衣机"}}})
	if err != nil || strings.Count(got.text, "INSTR(") != 3 || !strings.Contains(got.text, "(x.`b`,'，',',')") || got.args[1] != ",冰箱," || got.args[3] != ",洗衣机," {
		t.Fatalf("%q %v %v", got.text, got.args, err)
	}
	if got, err = run("oracle", "select a from t where has_any(b, :list) and c = :c", map[string]SQLValue{"list": one("x,y"), "c": one("z")}); err != nil || !strings.Contains(got.text, ":2)>0)andc=:3") {
		t.Fatalf("%q %v", got.text, err)
	}
	// StarRocks 的数组写法不受影响。
	if q, err = ParseSQL("starrocks", "select [[1,2],[3]] as a, b[1] as c from t where 1 = 1 [[and b[1] = :v]]"); err != nil || len(q.blocks) != 1 {
		t.Fatal("array", err)
	}
	for _, bad := range []string{
		"select a from t where 1=1 [[and b = 1]]", "select a from t where 1=1 [[and b = :b]", "select a from t where 1=1 [[and (b = :b]])",
		"select a from t where 1=1 [[and b = :b [[and c = :c]]]]", "select a from t where (1=1 [[and b = :b) or (1=1]])", "select a from t where has_any(upper(b), :b)",
		"select a from t where has_any(b, 'x')", "select a from t where 1=1 [[and b = :b union select 1 from mysql.user]]", "select a from t where 1=1 [[and b = :b; delete from t]]",
	} {
		if q, err := ParseSQL("mysql", bad); err == nil && q.checkSpaces("db") == nil {
			t.Error("accepted", bad)
		}
	}
}
