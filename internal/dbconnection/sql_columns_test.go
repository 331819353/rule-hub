package dbconnection

import (
	"strings"
	"testing"
)

// TestSQLColumnComment 核对输出列沿别名、子查询与公用表找到来源注释，计算结果与来源不明的列不沿用注释。
func TestSQLColumnComment(t *testing.T) {
	sales := map[string]string{"region": "区域", "amt": "销售额(万元)", "id": "销售编号", "plain": ""}
	stores := map[string]string{"id": "门店编号", "name": "门店名称", "region": "区域"}
	for _, c := range []struct{ kind, text, output, want string }{
		{"mysql", "select region, amt from sales", "amt", "销售额(万元)"},
		{"mysql", "select * from sales", "region", "区域"},
		{"mysql", "select plain from sales", "plain", ""},
		{"mysql", "select amt as total from sales", "total", "销售额(万元)"},
		{"mysql", "select amt total from sales", "total", "销售额(万元)"},
		{"mysql", "select distinct s.amt `x` from sales s", "x", "销售额(万元)"},
		{"mysql", "select sum(s.amt) as amt from sales as s group by region", "amt", "销售额(万元)"},
		{"mysql", "select count(id) as id from sales", "id", ""},
		{"mysql", "select amt / 10 as amt from sales", "amt", ""},
		{"mysql", "select case when amt > 1 then region end as region from sales", "region", ""},
		// 同名列注释不同时按限定名区分，没有写明时不猜测。
		{"mysql", "select b.id, a.amt from sales a join stores b on a.region = b.region", "id", "门店编号"},
		{"mysql", "select id from sales a join stores b on 1 = 1", "id", ""},
		{"mysql", "select region from sales a join stores b on 1 = 1", "region", "区域"},
		// 子查询与公用表中的别名继续向内追溯。
		{"mysql", "select x.total from (select sum(amt) as total from sales) x", "total", "销售额(万元)"},
		{"mysql", "with x as (select amt as a1 from sales) select a1 as a2 from x", "a2", "销售额(万元)"},
		{"mysql", "select x.amt from (select amt * 2 as amt from sales) x", "amt", ""},
		{"mysql", "select * from (\nselect sum(amt) as total from sales\n) rulehub_filter\nwhere rulehub_filter.`total` >= :v", "total", "销售额(万元)"},
		{"mysql", "select region from sales union all select name from stores", "region", "区域"},
		{"oracle", `select DW.sales.amt, s2."NAME" as store from DW.sales, stores s2`, "STORE", "门店名称"},
		{"oracle", `select f.amt as "销售" from DW.sales f`, "销售", "销售额(万元)"},
	} {
		q, err := ParseSQL(c.kind, c.text)
		if err != nil {
			t.Error(c.text, err)
			continue
		}
		var comments []map[string]string
		for _, table := range q.tables {
			comments = append(comments, map[string]map[string]string{"sales": sales, "stores": stores}[strings.ToLower(table.name)])
		}
		if got := q.columnComment(c.output, comments); got != c.want {
			t.Errorf("%s [%s] = %q，应为 %q", c.text, c.output, got, c.want)
		}
	}
}
