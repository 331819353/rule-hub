package platform

import (
	"encoding/json"
	"reflect"
	"rulehub/internal/engine"
	"strings"
	"testing"
)

// TestRelationChain 检查从可编辑链到冻结结构的往返，含多源依赖、权限、空输入静态检查及聚合后的结果步骤。
func TestRelationChain(t *testing.T) {
	d := chainTestDictionary()
	d.types = map[string]map[string]string{}
	for id, cols := range d.Fields {
		d.types[id] = map[string]string{}
		for _, f := range cols {
			d.types[id][f.ID] = f.Type
		}
	}
	for _, chain := range []string{
		`datasource("銷售").filter("field","華東").where("金额 >= 0 AND 城市 NOT LIKE '杭%'").select("城市","金额 AS 收入").orderBy("收入 DESC").limitRows(5)`,
		`datasource("sales").derive("新值","case when 金额 is not null then 金额 + 1 else 0 end").group("city").aggregate("sum(新值) AS 合计","count(*) AS 笔数").having("笔数 >= 1").window("序号","row_number()","","合计 desc").qualify("序号 <= 10")`,
		`datasource("sales").join(datasource("budget").select("城市","目标"),"城市","城市","left","预算_").derive("差额","金额 - coalesce(预算_目标, 0)").group("city").sum("差额").denseRank("desc").offset(1).limit(2)`,
		`datasource("sales").select("城市").unionRows(datasource("budget").select("城市")).distinctRows().count()`,
		`datasource("sales").month("date").splitMonth("/period").where("amount is not null").month("date").sum("amount").lag(1)`,
		`datasource("sales").group("city").sum("amount").ratio(datasource("budget").where("目标>0").group("city").sum("target"))`,
		`datasource("sales").with("all").semiJoin("all","city","city").count()`,
	} {
		m, e := d.compileChain(chain, engine.Measure{Rules: []string{"r"}, Label: "验证"})
		if e != nil {
			t.Fatal(chain, e)
		}
		text := d.expression(m)
		copy, e := d.compileChain(text, m)
		if e != nil || !reflect.DeepEqual(m, copy) {
			t.Fatalf("round trip %s => %s: %v", chain, text, e)
		}
		if m.Left.Op == "rows" {
			continue
		}
		applied := []string{"sales"}
		if strings.Contains(chain, "budget") {
			applied = append(applied, "budget")
		}
		rules := []engine.RuleCoverage{{RuleID: "r", Kind: "logic", Applied: applied}}
		if err := engine.CheckMeasures([]engine.Measure{m}, rules, d.types); err != nil {
			t.Fatal(chain, err)
		}
		if len(applied) > 1 {
			rules[0].Applied = applied[:1]
			if engine.CheckMeasures([]engine.Measure{m}, rules, d.types) == nil {
				t.Fatal("unauthorized secondary input")
			}
		}
	}
	// 只读或只过滤时支持直接发布明细，规则路径仍要求有效数值口径。
	for _, chain := range []string{`datasource("sales")`, `datasource("sales").filter("field","華東")`} {
		m, parents, _, err := d.studioCompile(studioSpec{Chain: chain})
		if err != nil || len(parents) != 1 || m.Left.Op != "rows" {
			t.Fatal("detail", chain, err)
		}
	}
	for _, chain := range []string{
		`.month("date").splitMonth("/period").join(datasource("sales"),"city","city")`,
		`.where("hidden is null").count()`, `.select("city").sum("amount")`, `.select("同名")`, `.derive("a","1")`,
		`.window("x","rank()","","hidden")`, `.orderBy("city DESC; DELETE")`, `.with("foo").except("missing")`,
		`.crossJoin(datasource("hidden"))`, `.join(datasource("budget"),"city","hidden")`, `.where("false and missing=0")`,
		`.group("city").aggregate("sum(amount)")`, `.aggregate("count(*) as cnt").having("amount > 0")`,
		`.orderBy("city").offset(-1)`, `.derive("profit","pg_sleep(1)")`, `.sum("amount").having("cnt>0")`,
	} {
		if _, _, _, err := d.studioCompile(studioSpec{Chain: `datasource("sales")` + chain}); err == nil {
			t.Error("invalid query accepted", chain)
		}
	}
}

// TestRelationAPIFreeze 验证接口输入只走完整读取。冻结结构或授权变更后无法通过相同的版本核验。
func TestRelationAPIFreeze(t *testing.T) {
	s := &Server{}
	table := engine.Table{ID: "tbl_daily", SourceID: "src_daily", Kind: "apiResult", Fields: []engine.Field{{ID: "city", Alias: "城市", Type: "string"}, {ID: "amount", Alias: "金额", Type: "decimal"}}}
	cfg := apiInputDatasetFilterConfig(nil)
	raw, _ := json.Marshal(cfg)
	rq := &request{tenant: apiInputTenant(table), ownerMode: true}
	review := &ruleReview{Rules: []engine.RuleCoverage{{RuleID: "r", Kind: "logic", Applied: []string{"daily"}}}, Datasets: map[string]string{"daily": "日报"}}
	d, e := s.modelDictionary(rq, cfg, review, nil)
	if e != nil {
		t.Fatal(e)
	}
	m, e := d.compileChain(`datasource("daily").where("金额 is not null").derive("净额","金额 * 0.9").group("城市").sum("净额")`, engine.Measure{Label: "金额", Rules: []string{"r"}})
	if e != nil {
		t.Fatal(e)
	}
	candidate := compilationCandidate{Independent: []engine.Measure{m}}
	candidate.Package.Measures = []engine.Measure{m}
	if e = s.freezeOperators(rq, cfg, raw, review, &candidate); e != nil {
		t.Fatal(e)
	}
	pkg := candidate.Package
	if len(pkg.Plan.QueryBlocks) != 1 || !pkg.Plan.QueryBlocks[0].Scoped || pkg.Plan.QueryBlocks[0].SQL != "" {
		t.Fatal("relation must use Go")
	}
	encoded, _ := json.Marshal(pkg)
	var restored executionPackage
	if json.Unmarshal(encoded, &restored) != nil || !s.validExecutionPlan(rq.tenant, cfg, raw, restored, review.Rules) {
		t.Fatal("frozen plan changed during serialization")
	}
	restored.Measures[0].Left.Relation.Steps[1].Args[1] = "金额 * 2"
	if s.validExecutionPlan(rq.tenant, cfg, raw, restored, review.Rules) {
		t.Fatal("accepted mutated relation")
	}
}
