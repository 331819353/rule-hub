package platform

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// chainTestDictionary 只构造字段元数据和算子签名，不创建数据源或伪造查询结果。
func chainTestDictionary() chainDictionary {
	list := operatorCatalog{{Code: "double_sales", Name: "销售翻倍", Version: 3, Unit: "元", Steps: []engine.OperatorStep{{Op: "compute", Expression: "value * 2"}}}}
	return chainDictionary{
		Datasets: map[string]string{"sales": "銷售", "budget": "预算"},
		Fields: map[string][]chainField{
			"sales":  {{"field", "區域", "string"}, {"city", "城市", "string"}, {"amount", "金额", "decimal"}, {"date", "月份", "string"}, {"a", "同名", "integer"}, {"b", "同名", "integer"}},
			"budget": {{"target", "目标", "decimal"}, {"city", "城市", "string"}},
		},
		Months:  map[string][]string{"sales": {"/period"}},
		Library: list.cards(false), catalog: list,
	}
}

// TestStudioGrouping 从授权元数据核对不同语言、排序、重名和编辑已有链，不查询业务数据。
func TestStudioGrouping(t *testing.T) {
	d := chainTestDictionary()
	const base = `datasource("sales")`
	for _, tc := range []struct{ chain, instruction, want string }{
		{base, "请按城市汇总各客户金额，按金额从高到低排列", "city"},
		{base, "按區域彙總金額", "field"},
		{base, "按同名汇总金额", ""},
		{base, "按未知列汇总金额", ""},
		{base, "按城市和月份汇总金额", ""},
		{base, "按城市汇总金额，再按月份统计", ""},
		{base, "按城市汇总金额，细分到客户", ""},
		{base + `.group("月份","城市").sum("金额").sort("desc")`, "按城市汇总金额", "city"},
		{base + `.group("月份").count()`, "保留月份，增加按城市汇总金额", ""},
		{base + `.filter("城市","台北").count()`, "按城市汇总金额", ""},
		{`datasource("missing")`, "按城市汇总金额", ""},
	} {
		source, group := d.studioGrouping(tc.chain, tc.instruction)
		if group != tc.want || group != "" && source != "sales" {
			t.Errorf("%s %s: unexpected %q / %q", tc.chain, tc.instruction, source, group)
		}
	}
}

// TestOperatorLibraryApplications 每张卡片的四项业务属性都需非空，展示的写法必须通过真实的签名解析。
func TestOperatorLibraryApplications(t *testing.T) {
	d := chainTestDictionary()
	seen := map[string]bool{}
	for _, op := range d.Library {
		if op.Name == "" || op.Description == "" || op.Parameters == "" || op.Application == "" || seen[op.Application] {
			t.Fatalf("invalid card %v", op)
		}
		seen[op.Application] = true
		text := op.Application
		if op.Stage != "source" {
			text = `datasource("sales")` + text
		}
		if _, err := d.read(text, false); err != nil {
			t.Errorf("%s: %v", op.Application, err)
		}
	}
	if !seen[`.filter("地区","eq","华东")`] || !seen[`.use("double_sales",3)`] {
		t.Fatal("missing invocation samples")
	}
	design := chainDictionary{Library: d.catalog.cards(true)}
	if _, err := design.read(`.compute("value * 2").threshold("gt","10","高")`, true); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{`.use("double_sales",3)`, `.filter("field","華東")`, `datasource("sales")`} {
		if _, err := design.read(bad, true); err == nil {
			t.Fatal("designer accepted", bad)
		}
	}
}

// TestOperatorChainRoundTrip 确认转义、显示名、固定版本、双输入、分月和步骤顺序在往返后保持一致。
func TestOperatorChainRoundTrip(t *testing.T) {
	d := chainTestDictionary()
	base := engine.Measure{Rules: []string{"r"}, Label: "交易额", Unit: "元", Precision: 2}
	count, e := d.compileChain(`datasource("銷售").filter("field","華東").group("城市")`, base)
	if e != nil || count.Left.Op != "count" || count.Left.By[0] != "city" || count.Unit != "条" || count.Precision != 0 ||
		count.Left.Where[0] != (engine.Predicate{Field: "field", Op: "eq", Value: "華東"}) {
		t.Fatal("group count", count, e)
	}
	if d.expression(count) != `datasource("銷售").filter("區域","華東").group("城市").count()` {
		t.Fatal(d.expression(count))
	}
	for _, text := range []string{
		`datasource("銷售").filter("field","華東").group("城市").sum("金额").use("double_sales",3)`,
		` datasource( "sales" ).filter("區域", "a,b.()\"\\").filter("amount","gte","0").coalesce("0").group("city").sum("amount")
        .ratio( datasource("budget").group("city").sum("target") ).scale("0.1").compute("max(0, value - 1)").rank("desc").limit(3,true) `,
		`datasource("sales").caseWhen("區域","eq","华中","0").sum("金额").add(datasource("预算").sum("目标"))`,
		`datasource("sales").month("月份").splitMonth("/period").group("a","b").countDistinct("field").lag(1).latest().threshold("gt","10","多")`,
		`datasource("sales").group("city").count().percent(datasource("sales").count(),"manyToOne").sort("asc").limit(5)`,
		`datasource("sales").month("月份").cast().avg("a").yoy().having("gt","0")`,
	} {
		m, e := d.compileChain(text, base)
		if e != nil {
			t.Fatal(text, e)
		}
		formatted := d.expression(m)
		again, e := d.compileChain(formatted, m)
		if e != nil || !reflect.DeepEqual(m, again) {
			t.Fatalf("roundtrip %s -> %s: %v", text, formatted, e)
		}
	}
}

// TestOperatorChainRejectsInvalidInput 阻止越权、歧义、任意语句、错误参数类型、跨阶段重排与未发布版本。
func TestOperatorChainRejectsInvalidInput(t *testing.T) {
	d := chainTestDictionary()
	for _, text := range []string{
		// 只筛选不聚合的链是明细输出，见 TestDetailOutputChain。
		"", `.count()`, `datasource("不可用").count()`, `datasource("不可用").filter("field","x")`,
		`datasource("sales").group("city").filter("field","x").count()`, `datasource("sales").sum("同名")`,
		`datasource("sales").filter("hidden","x").count()`, `datasource("sales").count().sum("amount")`,
		`datasource("sales").count(); DROP TABLE sales`, `datasource("sales").count().sql("select")`,
		`datasource("sales").count().limit("3")`, `datasource("sales").count().limit(-1)`,
		`datasource("sales").count().use("double_sales",2)`, `datasource("sales").count().use("double_sales",0)`,
		`datasource("sales").count().use("double_sales",3,{})`, `datasource("sales").splitMonth("/other").count()`,
		`datasource("sales").count().ratio(datasource("budget").sum("目标").sort("asc"))`,
		`datasource("sales").count().ratio(datasource("budget").count().add(datasource("sales").count()))`,
		`datasource("sales").count().ratio(123)`, `datasource("sales").count().latest(`,
		`datasource("sales").count()` + strings.Repeat(".distinct()", 81), strings.Repeat("x", 16385),
	} {
		if _, e := d.compileChain(text, engine.Measure{}); e == nil {
			t.Fatal("accepted", text)
		}
	}
}

// TestOperatorChainOnAPI 从两路独立的调用文本编制 API 数据集，再走真实修改、授权校验、冻结、分支展示流程。
func TestOperatorChainOnAPI(t *testing.T) {
	s := &Server{}
	table := engine.Table{ID: "tbl_daily", SourceID: "src_daily", Kind: "apiResult", Fields: []engine.Field{
		{ID: "field", Alias: "区域", Type: "string"}, {ID: "city", Alias: "城市", Type: "string"}, {ID: "amount", Alias: "金额", Type: "decimal"},
	}}
	cfg := apiInputDatasetFilterConfig(nil)
	raw, _ := json.Marshal(cfg)
	rq := &request{tenant: apiInputTenant(table), ownerMode: true}
	review := &ruleReview{Rules: []engine.RuleCoverage{{RuleID: "r", Kind: "logic", Applied: []string{"daily"}}}, Datasets: map[string]string{"daily": "日报"}}
	list := chainTestDictionary().catalog
	d, e := s.modelDictionary(rq, cfg, review, list)
	if e != nil {
		t.Fatal(e)
	}
	prompt, e := d.designInput(rq, cfg, review)
	if e != nil {
		t.Fatal(e)
	}
	// 验证编制角色都收到可调用的同一份字典，并且无法用内联步骤伪造版本。
	chat := func(_ context.Context, role, system, user string, _ int) (string, modelUsage, error) {
		var input chainDictionary
		if json.Unmarshal([]byte(user), &input) != nil || len(input.Library) != len(d.Library) || input.Library[len(input.Library)-1].Application != `.use("double_sales",3)` ||
			!strings.Contains(system, "datasource") || strings.Contains(user, table.ID) {
			t.Error("incorrect operator dictionary", role)
		}
		p := designProposal{Summary: "按城市汇总", Measures: []chainProposal{{Rules: []string{"r"}, Label: role, Unit: "元", Precision: 2, Chain: `datasource("daily").group("city").sum("amount").use("double_sales",3)`}}}
		result, _ := json.Marshal(p)
		return string(result), modelUsage{Role: role}, nil
	}
	seals, e := designIndependently(t.Context(), chat, "", prompt, true)
	if e != nil {
		t.Fatal(e)
	}
	var c compilationCandidate
	for i, target := range []*[]engine.Measure{&c.Package.Measures, &c.Independent} {
		*target, e = d.compileProposals(seals[i].Proposal.Measures)
		if e != nil {
			t.Fatal(e)
		}
	}
	if decodePlan(`{"summary":"x","measures":[{"chain":"x","steps":[]}]}`, &designProposal{}) == nil {
		t.Fatal("accepted inline steps")
	}
	if e = s.freezeOperators(rq, cfg, raw, review, &c); e != nil {
		t.Fatal(e)
	}
	i := 0
	edit := operatorEdit{Metric: &i, Fork: "华东", Chain: `datasource("日报").filter("field","華東").group("城市").sum("金额").use("double_sales",3)`}
	if e = s.resolveChainEdit(rq, cfg, review, &c, &edit, list); e != nil {
		t.Fatal(e)
	}
	if e = applyOperatorEdit(&c, edit); e != nil {
		t.Fatal(e)
	}
	if e = s.freezeOperators(rq, cfg, raw, review, &c); e != nil {
		t.Fatal(e)
	}
	for _, ms := range [][]engine.Measure{c.Package.Measures, c.Independent} {
		if len(ms) != 2 || len(ms[0].Left.Where) != 0 || ms[1].Left.Where[0].Value != "華東" || ms[1].Steps[0].Custom.Version != 3 {
			t.Fatal("branch isolation")
		}
	}
	v := s.operatorView(rq, cfg, review, c.Package)["metrics"].([]body)[1]
	if v["inputs"].([]body)[0]["route"] != "API · Go" || !strings.HasSuffix(v["expression"].(string), `.use("double_sales",3)`) {
		t.Fatal(v)
	}
	edit.Remove = &i
	if s.resolveChainEdit(rq, cfg, review, &c, &edit, list) == nil {
		t.Fatal("accepted multiple modes")
	}
	edit.Remove = nil
	if s.resolveChainEdit(rq, cfg, review, &c, &edit, nil) == nil {
		t.Fatal("accepted retired operator")
	}
	for _, text := range []string{`datasource("daily").sum("amount").limit(3)`, `datasource("daily").sum("city")`, `datasource("daily").count().compute("sql(value)")`, `datasource("daily").group("city","城市").count()`} {
		m, e := d.compileChain(text, c.Package.Measures[0])
		if e == nil && engine.CheckMeasures([]engine.Measure{m}, review.Rules, d.types) == nil {
			t.Fatal("invalid chain passed engine checks", text)
		}
	}
}
