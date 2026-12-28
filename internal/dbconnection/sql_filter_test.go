package dbconnection

import (
	"strings"
	"testing"
)

// TestFilteredSQL 核对过滤参数只套在外层，原语句逐字保留，并拒绝无效或重名的定义。
func TestFilteredSQL(t *testing.T) {
	text := "with x as (select a, b from t where c = :c) -- 说明\nselect a, b from x"
	if got, err := FilteredSQL("mysql", text, nil); err != nil || got != text {
		t.Fatal(got, err)
	}
	got, err := FilteredSQL("mysql", text+" ;\n", []SQLFilter{{"keyword", "contains", []string{"a", "b"}}, {"top", "ge", []string{"a"}}, {"kind", "any", []string{"b"}}, {"code", "in", []string{"a"}}})
	if err != nil || !strings.Contains(got, text+"\n) rulehub_filter") || !strings.Contains(got, "[[AND (INSTR(rulehub_filter.`a`, :keyword) > 0 OR INSTR(rulehub_filter.`b`, :keyword) > 0)]]") {
		t.Fatal(got, err)
	}
	q, err := ParseSQL("mysql", got)
	if err != nil || strings.Join(q.Parameters(), ",") != "c,keyword,top,kind,code" || q.OptionalParameter("c") || !q.OptionalParameter("keyword") || !q.ListParameter("kind") || !q.ListParameter("code") {
		t.Fatal(q, err)
	}
	for _, f := range []SQLFilter{{"C", "eq", []string{"a"}}, {"1x", "eq", []string{"a"}}, {"x", "like", []string{"a"}}, {"x", "eq", nil}, {"x", "eq", []string{"a", "b"}}, {"x", "eq", []string{"a\x00"}}} {
		if _, err := FilteredSQL("mysql", text, []SQLFilter{f}); err == nil {
			t.Error("accepted", f)
		}
	}
	// 列名中的引号加倍，不能借此改写语句。
	if got, err = FilteredSQL("oracle", "select 1 as a from dual", []SQLFilter{{"x", "eq", []string{`A" = 1 OR "B`}}}); err == nil && !strings.Contains(got, `"A"" = 1 OR ""B"`) {
		t.Error(got)
	}
}
