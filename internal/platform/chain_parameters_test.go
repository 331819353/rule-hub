package platform

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// parameterDictionary 只定义契约和列类型，业务记录在共享实例集成用例中读取。
func parameterDictionary() chainDictionary {
	d := chainTestDictionary()
	d.Parameters = map[string]chainParameter{
		"year": {Type: "integer", id: "y"}, "area": {Type: "string", id: "a"}, "limit": {Type: "integer", id: "n", fallback: json.RawMessage("5")},
		"min": {Type: "decimal", id: "m"}, "enabled": {Type: "boolean", id: "e"}, "day": {Type: "date", id: "d"},
		"zones": {Type: "string", id: "z", Shape: "list"}, "band": {Type: "decimal", Shape: "range", id: "b"},
	}
	d.APIInputs = map[string][]string{"sales": {"/year", "/criteria/0/value", "/active", "/day", "/zones", "/band"}, "budget": {"/period"}}
	return d
}

// TestOperatorParameterChain 固定值、类型、日期、清单、区间、映射与两个分支在正反编译后必须完全相同。
func TestOperatorParameterChain(t *testing.T) {
	d := parameterDictionary()
	chain := `datasource("sales").input("year",param("year",2026)).input("/criteria/0/value",param("area"),{"華東":"E","華南":"S"}).input("active",param("enabled")).input("day",param("day"),"YYYYMM").input("zones",param("zones")).input("band",param("band")).filter("amount","gt",param("min")).group("city").sum("amount").ratio(datasource("budget").input("period",2026).group("city").sum("target")).scale(param("min")).having("gte",param("min")).rank("desc").limit(param("limit")).threshold("gt",param("min"),"达标")`
	m, e := d.compileChain(chain, engine.Measure{})
	if e != nil {
		t.Fatal(e)
	}
	again, e := d.compileChain(d.expression(m), m)
	if e != nil || !reflect.DeepEqual(again, m) {
		t.Fatal("roundtrip", e, d.expression(m))
	}
	if _, e := engine.NewOperatorRun([]engine.Measure{m}); e == nil {
		t.Fatal("unresolved parameter executed")
	}
	before := jsonFingerprint(m)
	values := map[string]any{"min": "12.00000001", "area": "華東", "enabled": false, "day": "2024-02-29", "zones": []any{"B", "A", "A"}, "band": map[string]any{"min": "1.1", "max": "3.3"}}
	ms, x, e := bindMeasures([]engine.Measure{m}, values)
	if e != nil {
		t.Fatal(e)
	}
	actual, _ := json.Marshal(x.inputs[m.Left.ScanKey()])
	if string(actual) != `{"/active":false,"/band":{"min":1.1,"max":3.3},"/criteria/0/value":"E","/day":"202402","/year":2026,"/zones":["A","B"]}` {
		t.Fatal(string(actual))
	}
	if fmt.Sprint(x.inputs[m.Right.ScanKey()]["/period"]) != "2026" || ms[0].Steps[2].N != 5 || ms[0].Left.Where[0].Value != "12.00000001" || ms[0].Steps[3].Value != ms[0].Scale {
		t.Fatal(ms)
	}
	report, _ := json.Marshal(x.report)
	if strings.Contains(string(report), "華東") || strings.Contains(string(report), "12.00000001") || before != jsonFingerprint(m) {
		t.Fatal("input leaked or template changed")
	}
	values["limit"] = 0
	if _, _, e = bindMeasures([]engine.Measure{m}, values); e == nil {
		t.Fatal("bad limit")
	}
	delete(values, "limit")
	values["area"] = "not-mapped"
	if _, _, e = bindMeasures([]engine.Measure{m}, values); e == nil {
		t.Fatal("unmapped input")
	}
}

// TestOperatorParameterMethods 具名形参在发布后支持不同实参名称，且调用不改变版本或原始链。
func TestOperatorParameterMethods(t *testing.T) {
	d := parameterDictionary()
	const chain = `datasource("sales").sum("amount")`
	d.types = map[string]map[string]string{"sales": {}}
	for _, f := range d.Fields["sales"] {
		d.types["sales"][f.ID] = f.Type
	}
	// 历史上以数值步骤封装的算子，仍须能随已发布的规则执行。
	design := chainDictionary{formal: true, Library: operatorCatalog(nil).cards(true)}
	calls, e := design.read(`.rank("desc").limit(param("take")).threshold("gt",param("threshold"),"达标")`, true)
	if e != nil {
		t.Fatal(e)
	}
	steps, e := design.resultSteps(calls)
	if e != nil {
		t.Fatal(e)
	}
	d.catalog = append(d.catalog, engine.CustomOperator{Code: "sales_warning", Name: "销售提示", Version: 1, Steps: steps})
	d.Library = d.catalog.cards(false)
	call := `.use("sales_warning",1,{threshold:param("min"),"take":param("limit",3)})`
	m, e := d.compileChain(chain+call, engine.Measure{})
	if e != nil {
		t.Fatal(e)
	}
	again, e := d.compileChain(d.expression(m), m)
	if e != nil || !reflect.DeepEqual(again, m) {
		t.Fatal(e, d.expression(m))
	}
	for i := 1; i <= 20; i++ {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			resolved, _, err := bindMeasures([]engine.Measure{m}, map[string]any{"min": "88.3", "limit": i})
			if err != nil {
				t.Fatal(err)
			}
			steps := resolved[0].Steps[0].Custom.Steps
			if steps[1].N != i || steps[2].Value != "88.3" || steps[2].Param != nil || d.catalog[len(d.catalog)-1].Steps[2].Param == nil {
				t.Fatal("cross request contamination")
			}
		})
	}
}

// TestOperatorParameterRestrictions 拒绝任意路径、动态结构、缺参、错误形状和重复声明。恶意字符串仍只能作为普通值。
func TestOperatorParameterRestrictions(t *testing.T) {
	d := parameterDictionary()
	for _, bad := range []string{
		`.filter("field",param("unknown")).count()`, `.filter(param("area"),"x").count()`, `.filter("field",param("area"),"x").count()`,
		`.input("other",2026).count()`, `.input("year",2025).input("/year",2024).count()`, `.group("city").input("year",2026).count()`,
		`.input("year",param("area"),{"A":"1","A":"2"}).count()`, `.input("year",param("area"),"YYYYMM").count()`,
		`.where(param("area")).count()`, `.count().sort(param("area"))`, `.count().compute(param("min"))`, `.count().rank("desc").limit(param("area"))`,
		`.filter("city",param("zones")).count()`, `.count().threshold("lt",param("min","abc"),"X")`, `.count().use("double_sales",3,{x:param("min")})`,
	} {
		if _, e := d.compileChain(`datasource("sales")`+bad, engine.Measure{}); e == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	chain := `datasource("sales").input("year",param("year")).filter("field",param("area")).in("city",param("zones")).orderBy("city").limitRows(param("limit")).count()`
	m, e := d.compileChain(chain, engine.Measure{})
	if e != nil {
		t.Fatal(e)
	}
	payload := `x").count().limit(123)//`
	params := map[string]any{"year": 0, "area": payload, "zones": []any{"x", "y"}}
	ms, _, e := bindMeasures([]engine.Measure{m}, params)
	if e != nil {
		t.Fatal(e)
	}
	steps := ms[0].Left.Relation.Steps
	if len(steps) != 4 || steps[0].Args[1] != payload || len(steps[1].Args) != 3 {
		t.Fatal(steps)
	}
	for _, val := range []any{nil, true, "bad", 1.2} {
		params["year"] = val
		if _, _, e := bindMeasures([]engine.Measure{m}, params); e == nil {
			t.Fatal("invalid integer", val)
		}
	}
	delete(params, "year")
	if _, _, e := bindMeasures([]engine.Measure{m}, params); e == nil {
		t.Fatal("missing argument")
	}
}

// TestOperatorParameterLimits 用完整的 500 项服务输入校验 IN 展开、外层命名结果复用和默认值约束。
func TestOperatorParameterLimits(t *testing.T) {
	d := parameterDictionary()
	for _, bad := range []string{
		`.input("year",param("area","未配置"),{"華東":"E"}).count()`,
		`.count().rank("desc").limit(param("limit",0))`,
		`.count().sort("desc").offset(param("limit",501))`,
		`.limitRows(param("limit",-1)).count()`,
		`.in("amount",param("zones")).count()`,
	} {
		if _, err := d.compileChain(`datasource("sales")`+bad, engine.Measure{}); err == nil {
			t.Error("accepted invalid default or type", bad)
		}
	}
	source := `datasource("sales")`
	m, err := d.compileChain(source+`.in("city",param("zones")).with("base").unionAllRows(`+source+`.intersect("base")).count()`, engine.Measure{})
	if err != nil {
		t.Fatal(err)
	}
	items := make([]any, 500)
	for i := range items {
		items[i] = fmt.Sprintf("area%03d", i)
	}
	results, _, err := bindMeasures([]engine.Measure{m}, map[string]any{"zones": items})
	if err != nil {
		t.Fatal(err)
	}
	if len(results[0].Left.Relation.Steps[0].Args) != 501 {
		t.Fatal("truncated list")
	}
	if _, _, err = bindMeasures([]engine.Measure{m}, map[string]any{"zones": append(items, "too many")}); err == nil {
		t.Fatal("accepted 501 items")
	}
	a, err := d.compileChain(source+`.input("year",2026).input("active",false).count()`, engine.Measure{})
	if err != nil {
		t.Fatal(err)
	}
	b, err := d.compileChain(source+`.input("active",false).input("year",2026).count()`, engine.Measure{})
	if err != nil || a.Left.ScanKey() != b.Left.ScanKey() {
		t.Fatal("equivalent read", err)
	}
}
