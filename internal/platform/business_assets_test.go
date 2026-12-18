package platform

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// TestAssetReferencesRespectOwnership 同一授权上游可被多位成员使用，目录和删除冲突只列当前可见的对象。
// 即使全部引用都不可见，删除操作也必须失败且不得移除原定义。
func TestAssetReferencesRespectOwnership(t *testing.T) {
	scope := &tenantState{
		Datasets: map[string]*businessAsset{"base": {Owner: "me", Table: engine.Table{ID: "base"}}},
		Resources: map[string]map[string]*object{"scenes": {
			"private": {OwnerID: "another", Config: json.RawMessage(`{"datasets":[{"tableId":"base"}]}`)},
		}},
		Workflows: map[string]*dataFlow{
			"other": {studioSpec: studioSpec{Code: "internal"}, Owner: "another", Parents: []string{"base"}},
		},
	}
	rq := &request{r: httptest.NewRequest(http.MethodDelete, "/datasets/base", nil), tenant: scope, ownerMode: true, account: session{user: "me"}}
	if codes, restricted := scope.assetReferences("base", rq, nil); len(codes) != 0 || !restricted {
		t.Fatal("private reference visible", codes, restricted)
	}
	if _, _, err := (&Server{}).assetRequest(rq, []string{"datasets", "base"}); err == nil ||
		asProblem(err).Status != 409 || scope.Datasets["base"] == nil || asProblem(err).Details != nil {
		t.Fatal("failed to protect referenced dataset", err)
	}
	scope.Workflows["mine"] = &dataFlow{studioSpec: studioSpec{Code: "mine"}, Owner: "me", Parents: []string{"base"}}
	scope.Datasets["filtered"] = &businessAsset{assetSpec: assetSpec{Code: "shared"}, Owner: "another", Parents: []string{"base"}}
	codes, restricted := scope.assetReferences("base", rq, map[string]grant{"filtered": {}})
	if !restricted || !slices.Equal(codes, []string{"mine", "shared"}) || len(scope.assetChildren("base")) != 4 {
		t.Fatal("wrong scope for shared dataset", codes)
	}
	if codes, _ := scope.assetReferences("base", rq, map[string]grant{"filtered": {Revoked: true}}); !slices.Equal(codes, []string{"mine"}) {
		t.Fatal("revoked child visible", codes)
	}
}

// TestBusinessAssetLayers 无需上游连接，逐层校验接口字段、参数、权限、血缘和版本，证明隐藏列无法重新出现。
func TestBusinessAssetLayers(t *testing.T) {
	table := engine.Table{ID: "physical", SourceID: "http", Kind: "apiResult", Name: "接口", Fields: []engine.Field{{ID: "region", Alias: "地区", Type: "string"}, {ID: "city", Alias: "城市", Type: "string"}, {ID: "amount", Alias: "金额", Type: "decimal"}}}
	rq := &request{tenant: apiInputTenant(table), ownerMode: true}
	rq.account.user = "analyst"
	tnt := rq.tenant
	s := &Server{}
	spec := assetSpec{Code: "sales", Name: "销售", Kind: "base", Parent: table.ID, Fields: []assetField{{ID: "region"}, {ID: "city"}, {ID: "amount"}}}
	base, e := s.newBusinessAsset(rq, spec, "")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.newBusinessAsset(rq, spec, ""); e == nil {
		t.Fatal("duplicate code")
	}
	f := assetSpec{Code: "east", Name: "华东", Kind: "filtered", Parent: base.Table.ID, Filter: &engine.Condition{FieldID: "region", Operator: "eq", Value: "华东"}, Fields: []assetField{{ID: "amount"}, {ID: "city"}}}
	east, e := s.newBusinessAsset(rq, f, "")
	if e != nil {
		t.Fatal(e)
	}
	f.Parent = east.Table.ID
	f.Code = "second"
	if _, e = s.newBusinessAsset(rq, f, ""); e == nil {
		t.Fatal("invisible field")
	}
	// 数据集没有局部参数定义，过滤中的局部参数在保存时拒绝，只接受固定值或统一参数。
	f.Filter = &engine.Condition{FieldID: "city", Operator: "eq", Value: "杭州", Parameter: "place", ValueSource: "local"}
	f.Fields = []assetField{{ID: "amount", Name: "销售收入"}}
	if _, e = s.newBusinessAsset(rq, f, ""); e == nil {
		t.Fatal("dataset filter accepted a local parameter")
	}
	// 运行时仍能解析旧定义中的局部参数，避免历史修订失效。
	if c, err := tnt.filterBinding(f.Filter, map[string]any{"place": "宁波"}, 0); err != nil || c.Value != "宁波" || f.Filter.Value != "杭州" {
		t.Fatal("parameter resolution", err)
	}
	f.Filter = &engine.Condition{FieldID: "city", Operator: "eq", Value: "杭州"}
	second, e := s.newBusinessAsset(rq, f, "")
	if e != nil {
		t.Fatal(e)
	}
	b, ok := s.resolveTable(tnt, second.Table.ID)
	if !ok || b.Disabled || len(b.Table.Fields) != 1 || b.Registration.API == nil || len(tnt.assetChildren(east.Table.ID)) != 1 {
		t.Fatal("lost projection, endpoint or lineage")
	}
	encoded, _ := json.Marshal(tnt)
	var clone tenantState
	if json.Unmarshal(encoded, &clone) != nil || clone.assetBinding(clone.Datasets[base.Table.ID]).Disabled {
		t.Fatal("unstable definition")
	}
	tnt.MemberGrants = map[string]map[string]grant{"analyst": {"physical": {Revoked: true}}}
	if _, ok := rq.userDataGrants()[second.Table.ID]; ok {
		t.Fatal("revoked grant inherited")
	}
	tnt.MemberGrants = nil
	base.Parents = []string{second.Table.ID}
	if _, e = tnt.assetRoots(second.Table.ID); e == nil {
		t.Fatal("cycle")
	}
	base.Parents = []string{table.ID}
	table.Fields[1].Type = "integer"
	if !tnt.assetBinding(second).Disabled {
		t.Fatal("stale input schema")
	}
}

// TestStudioCompile 从授权字典编制试算链，拒绝未授权的来源与字段、无效顺序。
func TestStudioCompile(t *testing.T) {
	d := chainTestDictionary()
	d.types = map[string]map[string]string{"sales": {"amount": "decimal", "city": "string", "field": "string"}}
	spec := studioSpec{Code: "sales_flow", Name: "城市销售", Chain: `datasource("sales").group("city").sum("amount").rank("desc").limit(1)`, Unit: "元"}
	if m, parents, e := d.studioCompile(spec); e != nil || len(parents) != 1 || len(m.Steps) != 2 {
		t.Fatal("chain", e)
	}
	for _, bad := range []string{`datasource("secret").count()`, `datasource("sales").sum("cost")`, `datasource("sales").sum("amount").limit(1)`, `datasource("sales").sum("amount").compute("value;exec()")`} {
		spec.Chain = bad
		if _, _, e := d.studioCompile(spec); e == nil {
			t.Fatal("unsafe or invalid step", bad)
		}
	}
}

// TestPolishedChains 验证逻辑与样式都须覆盖，修改后的链每次重新解析，未知或撤回的版本不能沿用。
func TestPolishedChains(t *testing.T) {
	d := chainTestDictionary()
	d.types = map[string]map[string]string{"sales": {"field": "string", "city": "string", "amount": "decimal"}}
	rules := []engine.RuleCoverage{{RuleID: "L1", Kind: "logic", Applied: []string{"sales"}}, {RuleID: "S1", Kind: "style", Applied: []string{"sales"}}}
	items := []engine.RuleChain{{Rules: []string{"L1", "S1"}, Label: "城市销售", Unit: "元", Precision: 2, Chain: `datasource("sales").filter("field","華東").group("city").sum("amount").use("double_sales",3).threshold("lt","90","待核对")`}}
	ms, err := d.verifiedChains(items, rules)
	if err != nil || len(ms) != 1 || len(ms[0].Steps) != 2 {
		t.Fatal("compile", err)
	}
	items[0].Chain = d.expression(ms[0])
	if _, err = d.verifiedChains(items, rules); err != nil {
		t.Fatal("round trip", err)
	}
	items[0].Rules = []string{"L1"}
	if _, err = d.verifiedChains(items, rules); err == nil {
		t.Fatal("missing style accepted")
	}
	items[0].Rules = []string{"L1", "S1"}
	d.catalog = nil
	if _, err = d.verifiedChains(items, rules); err == nil {
		t.Fatal("retired version accepted")
	}
}

// TestBusinessAssetParameterReferences 统一参数由稳定标识做引用检查，由业务编码接收试算值。
func TestBusinessAssetParameterReferences(t *testing.T) {
	f := &engine.Condition{All: []engine.Condition{{FieldID: "region", Operator: "eq", Parameter: "p1", ValueSource: "shared"}, {FieldID: "place", Operator: "eq", Parameter: "city", ValueSource: "local", Value: "杭州"}}}
	a := &businessAsset{assetSpec: assetSpec{Code: "sales", Name: "销售", Filter: f}, Parents: []string{"raw"}}
	state := &tenantState{ParameterAssets: map[string]parameterAsset{"p1": {ID: "p1", Code: "region", Type: "string", Default: json.RawMessage(`"华东"`)}}, Datasets: map[string]*businessAsset{"a": a}}
	refs := parameterAssetReferences(&request{tenant: state}, "p1")
	if len(refs) != 1 || refs[0]["kind"] != "datasets" {
		t.Fatal("lost shared parameter reference", refs)
	}
	if e := state.verifyAssetParams([]string{"a"}, map[string]any{"region": "华北", "city": "北京"}); e != nil {
		t.Fatal(e)
	}
	if e := state.verifyAssetParams([]string{"a"}, map[string]any{"p1": "华北"}); e == nil {
		t.Fatal("internal id accepted")
	}
	resolved, err := state.filterBinding(f, map[string]any{"city": "宁波"}, 0)
	if err != nil || resolved.All[0].Value != "华东" || resolved.All[1].Value != "宁波" {
		t.Fatal("binding", err)
	}
}

// TestRuleGrantScope 隔离与当前规则无关的目录增删，但必须追踪派生集引用的上游组织、字段授权和状态。
func TestRuleGrantScope(t *testing.T) {
	table := engine.Table{ID: "src", SourceID: "api", Name: "明细", Kind: "apiResult", Fields: []engine.Field{{ID: "amount", Alias: "金额", Type: "decimal"}}}
	rq := &request{tenant: apiInputTenant(table), ownerMode: true}
	rq.account.user = "owner"
	s := &Server{}
	spec := assetSpec{Code: "orders", Name: "订单", Kind: "base", Parent: table.ID, Fields: []assetField{{ID: "amount"}}}
	first, err := s.newBusinessAsset(rq, spec, "")
	if err != nil {
		t.Fatal(err)
	}
	cfg := engine.Config{Datasets: []engine.Dataset{{DatasetID: "sales", SourceID: table.SourceID, TableID: first.Table.ID}}}
	signature := s.ruleGrantScope(rq, cfg)
	// 同一来源对象不能再直取，改用定制集模拟无关的目录新增。
	other := assetSpec{Code: "other", Name: "其他", Kind: "filtered", Parent: first.Table.ID, Fields: []assetField{{ID: "amount"}},
		Filter: &engine.Condition{FieldID: "amount", Operator: "isNotNull"}}
	if _, err = s.newBusinessAsset(rq, other, ""); err != nil {
		t.Fatal(err)
	}
	if signature != s.ruleGrantScope(rq, cfg) {
		t.Fatal("unrelated revision invalidated candidate")
	}
	rq.tenant.MemberGrants = map[string]map[string]grant{"owner": {"src": {Revoked: true}}}
	if signature == s.ruleGrantScope(rq, cfg) {
		t.Fatal("revocation did not invalidate candidate")
	}
}

// TestServiceAssetGrants 验证既有服务的历史结果不会被无关建集干扰，新版本只保留实际使用的派生集及双侧上游。
func TestServiceAssetGrants(t *testing.T) {
	scope, svc, key := machineKeyFixture(t)
	read := func(number int) map[string]grant {
		t.Helper()
		c, _, _, _, err := key.access(&request{}, scope, "topic", "conclusion-services", number)
		if err != nil {
			t.Fatal(err)
		}
		return c.Data
	}
	s := &Server{}
	before := s.dataGrantScope(scope, read(1))
	scope.Datasets = map[string]*businessAsset{
		"first":  {Parents: []string{"source"}},
		"second": {Parents: []string{"source"}},
		"ratio":  {Parents: []string{"first", "second"}},
		"other":  {Parents: []string{"source"}},
	}
	if s.dataGrantScope(scope, read(1)) != before {
		t.Fatal("unrelated catalog creation blocked legacy replay")
	}
	scope.Resources["scenes"]["metrics"].Versions[2] = &version{Version: 2, Config: json.RawMessage(`{"name":"公式","dataScope":{"tableId":"ratio"}}`)}
	scope.Resources["topics"]["topic"].Versions[2] = &version{Version: 2, Config: json.RawMessage(`{"sections":[{"sceneCode":"metrics","sceneVersion":2}]}`)}
	service := &version{Version: 2, Config: json.RawMessage(`{"topicCode":"topic","topicVersion":2}`)}
	manifest, err := buildReleaseManifest(scope, []reference{{"topics", "topic", 2}})
	if err != nil {
		t.Fatal(err)
	}
	service.Manifest = manifest
	svc.Versions[2] = service
	selected := read(2)
	for _, id := range []string{"source", "first", "second", "ratio"} {
		if _, ok := selected[id]; !ok {
			t.Fatal("missing required dependency", id)
		}
	}
	if _, ok := selected["other"]; ok || s.dataGrantScope(scope, read(1)) != before {
		t.Fatal("wrong dataset revision included")
	}
	delete(selected, "first")
	narrower, err := scope.serviceAssetGrants("conclusion-services", service, selected)
	if _, added := narrower["first"]; added || err != nil {
		t.Fatal("filter granted a missing upstream", err)
	}
}

// TestAssetConditionTextShowsFieldComparison 字段间比较按 where 表达式展示两侧字段名。
func TestAssetConditionTextShowsFieldComparison(t *testing.T) {
	c := &engine.Condition{FieldID: "actual", Operator: "gt", RightFieldID: "target"}
	got := assetConditionText(c, map[string]string{"actual": "实际", "target": "目标"})
	if !strings.Contains(got, "where") || !strings.Contains(got, "实际 > 目标") {
		t.Fatalf("field comparison text = %q", got)
	}
}
