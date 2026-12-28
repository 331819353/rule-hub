package platform

import (
	"encoding/json"
	"strings"
	"testing"

	"rulehub/internal/dbconnection"
	"rulehub/internal/engine"
)

// sqlTestRequest 提供一个数据库来源和两份统一参数。测试不连接数据库，输出结构由用例直接给出。
func sqlTestRequest() (*Server, *request) {
	t := &tenantState{
		Sources: map[string]sourceRegistration{
			"db":    {ID: "db", Name: "经营库", OwnerID: "me", Connection: &dbconnection.Config{ConnectorType: "mysql"}},
			"other": {ID: "other", OwnerID: "someone", Connection: &dbconnection.Config{ConnectorType: "mysql"}},
		},
		ParameterAssets: map[string]parameterAsset{
			"p_region": {ID: "p_region", OwnerID: "me", Code: "region", Name: "区域", Type: "string", Shape: "list"},
			"p_day":    {ID: "p_day", OwnerID: "me", Code: "day", Name: "统计日期", Type: "date", Default: json.RawMessage(`"2026-01-01"`)},
		},
		MemberGrants: map[string]map[string]grant{}, Resources: map[string]map[string]*object{},
	}
	return &Server{}, &request{tenant: t, ownerMode: true, account: session{user: "me"}}
}

// saveSQL 跳过数据库描述，直接用给定的列建立登记，其余步骤与保存一致。
func saveSQL(t *testing.T, s *Server, rq *request, spec assetSpec, previous string) *businessAsset {
	t.Helper()
	described := dbconnection.ResultTable{Query: &dbconnection.SQLQuery{Text: spec.SQL.Text}, SortKey: []string{"store"}, NonUniqueKey: true,
		Columns: []dbconnection.ResultColumn{{Name: "store", Type: "string"}, {Name: "amount", Type: "decimal"}}}
	table := sqlMetadata("db", spec.Name, described)
	if rq.tenant.ResultRegistrations == nil {
		rq.tenant.ResultRegistrations = map[string]resultRegistration{}
	}
	rq.tenant.ResultRegistrations[table.ID] = resultRegistration{Table: table, Relation: described}
	if old := rq.tenant.Datasets[previous]; old != nil {
		rq.tenant.copyTableGrants(old.Parent, table.ID)
	}
	spec.Kind, spec.Parent = "sql", table.ID
	for _, f := range table.Fields {
		spec.Fields = append(spec.Fields, assetField{ID: f.ID, Name: f.Alias})
	}
	a, err := s.buildBusinessAsset(rq, spec, previous, nil)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// TestSQLParameters 核对参数定义规则：关联时与参数库一致，未关联时必须有默认值，同名参数不能重复定义。
func TestSQLParameters(t *testing.T) {
	_, rq := sqlTestRequest()
	ok := []sqlParameter{{Name: "region", Type: "string", Shape: "list", ParameterID: "p_region"}, {Name: "day", Type: "date", ParameterID: "p_day"}, {Name: "top", Type: "integer", Default: json.RawMessage(`"10"`)}, {Name: "unused", Type: "string"}}
	sealed, err := rq.sealSQLParameters([]string{"region", "day", "top"}, ok, nil)
	if err != nil || len(sealed) != 3 || string(sealed[2].Default) != "10" || string(sealed[1].AssetDefault) != `"2026-01-01"` {
		t.Fatal(sealed, err)
	}
	for name, p := range map[string]sqlParameter{
		"region": {Name: "region", Type: "string", ParameterID: "p_region"},
		"day":    {Name: "day", Type: "date", Default: json.RawMessage(`"2026-01-01"`)},
		"top":    {Name: "top", Type: "integer"},
		"bad":    {Name: "bad", Type: "integer", Default: json.RawMessage(`"x"`)},
		"range":  {Name: "range", Type: "date", Shape: "range", Default: json.RawMessage(`"2026-01-01"`)},
		"gone":   {Name: "gone", Type: "string", ParameterID: "absent"},
	} {
		if _, err := rq.sealSQLParameters([]string{name}, []sqlParameter{p}, nil); err == nil {
			t.Error("accepted", name)
		}
	}
	if _, err := rq.sealSQLParameters([]string{"absent"}, ok, nil); err == nil {
		t.Error("undefined parameter accepted")
	}
	def := &sqlDefinition{Parameters: sealed}
	if _, err := def.arguments(nil, false); err == nil {
		t.Error("required parameter missing")
	}
	values, err := def.arguments(map[string]any{"region": "华东,华南"}, false)
	if err != nil {
		t.Fatal(err)
	}
	region := values["region"].(dbconnection.SQLValue)
	if !region.List || len(region.Values) != 2 || values["top"].(dbconnection.SQLValue).Values[0] != int64(10) || values["day"].(dbconnection.SQLValue).Values[0] != "2026-01-01" {
		t.Fatal(values)
	}
	if _, err := def.arguments(nil, true); err != nil {
		t.Fatal("sample", err)
	}
}

// TestSQLDatasetLineage 确认语句参数沿血缘传到定制数据集和分析单元，登记不对外列出并随修订删除。
func TestSQLDatasetLineage(t *testing.T) {
	s, rq := sqlTestRequest()
	state := rq.tenant
	def := &sqlDefinition{SourceID: "db", Text: "select store, amount from sales where region in (:region) limit :top",
		Parameters: []sqlParameter{{Name: "region", Type: "string", Shape: "list", ParameterID: "p_region"}, {Name: "top", Type: "integer", Default: json.RawMessage(`10`)}}}
	first := saveSQL(t, s, rq, assetSpec{Code: "sql_sales", Name: "门店销售", SQL: def}, "")
	if b, _ := s.resolveTable(state, first.Table.ID); b.Disabled || b.Asset == nil || b.Registration == nil {
		t.Fatal("binding")
	}
	child, err := s.prepareBusinessAsset(rq, assetSpec{Code: "sales_a", Name: "A 店", Kind: "filtered", Parent: first.Table.ID, Fields: first.Fields,
		Filter: &engine.Condition{FieldID: first.Fields[0].ID, Operator: "eq", Value: "A"}}, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	params := state.previewParameters([]string{child.Table.ID})
	if !params["region"].Required || params["top"].Required || params["region"].Shape != "list" {
		t.Fatal(params)
	}
	if ids := state.assetParameters(child.Table.ID); len(ids) != 1 || ids[0] != "p_region" {
		t.Fatal(ids)
	}
	cfg := engine.Config{Datasets: []engine.Dataset{{DatasetID: "d1", TableID: child.Table.ID}}}
	if uses := state.sceneChainUses(cfg, nil); len(uses) != 2 || uses[0].Dataset != "d1" {
		t.Fatal(uses)
	}
	if got := state.flowParams(child.Table.ID, nil, map[string]any{"region": "x", "stray": 1}); len(got) != 1 {
		t.Fatal(got)
	}
	if _, err := state.checkSQLParams(nil, child.Table.ID); err == nil {
		t.Fatal("missing required parameter")
	}
	if refs := parameterAssetReferences(rq, "p_region"); len(refs) != 1 || refs[0]["code"] != "sql_sales" {
		t.Fatal(refs)
	}
	raw, _ := json.Marshal(s.resultTables(rq))
	if strings.Contains(string(raw), first.Parent) || !strings.Contains(string(raw), first.Table.ID) {
		t.Fatal("private registration listed")
	}
	if _, err := s.prepareBusinessAsset(rq, assetSpec{Code: "direct", Name: "直取", Kind: "base", Parent: first.Parent, Fields: first.Fields}, "", nil); err == nil {
		t.Fatal("private registration used as base")
	}

	// 被收回授权的成员在新修订中仍不可见，字段标识在修订间保持不变。
	state.MemberGrants["guest"] = map[string]grant{first.Parent: {Revoked: true}}
	second := saveSQL(t, s, rq, assetSpec{Code: "sql_sales", Name: "门店销售", SQL: def}, first.Table.ID)
	if second.Revision != 2 || second.Fields[0].ID != first.Fields[0].ID || second.Parent == first.Parent {
		t.Fatal(second)
	}
	if _, ok := rq.dataGrantsFor("guest", false)[second.Table.ID]; ok {
		t.Fatal("revoked member regained access")
	}
	if _, ok := rq.dataGrantsFor("reader", false)[second.Table.ID]; !ok {
		t.Fatal("member lost access")
	}
	state.discardAsset(second.Table.ID)
	if _, ok := state.ResultRegistrations[second.Parent]; ok || len(state.MemberGrants["guest"]) != 1 {
		t.Fatal("registration left behind")
	}
}

// TestSQLDatasetPermissions 只有数据源负责人可以编写语句，类型不能在修订时改换。
func TestSQLDatasetPermissions(t *testing.T) {
	s, rq := sqlTestRequest()
	spec := assetSpec{Code: "sql_x", Name: "x", Kind: "sql", SQL: &sqlDefinition{SourceID: "other", Text: "select 1 as a"}}
	if _, err := s.prepareBusinessAsset(rq, spec, "", nil); asProblem(err).Status != 403 {
		t.Fatal(err)
	}
	spec.SQL = &sqlDefinition{SourceID: "db", Text: "drop table x"}
	if _, err := s.prepareBusinessAsset(rq, spec, "", nil); asProblem(err).Field != "/sql/text" {
		t.Fatal(err)
	}
	a := saveSQL(t, s, rq, assetSpec{Code: "sql_y", Name: "y", SQL: &sqlDefinition{SourceID: "db", Text: "select 1"}}, "")
	if _, err := s.prepareBusinessAsset(rq, assetSpec{Code: "sql_y", Name: "y", Kind: "base", Parent: a.Parent, Fields: a.Fields}, a.Table.ID, nil); asProblem(err).Field != "/kind" {
		t.Fatal(err)
	}
	if len(rq.tenant.ResultRegistrations) != 1 {
		t.Fatal("failed saves left registrations")
	}
}

// TestSQLDraftFields 核对解析后预填的业务名称：优先取注释，已写中文的列名照用，重名时加序号。
func TestSQLDraftFields(t *testing.T) {
	columns := []engine.Field{{ID: "1", Alias: "region", ColumnName: "region", Type: "string"}, {ID: "2", Alias: "amt", ColumnName: "amt", Type: "decimal"},
		{ID: "3", Alias: "门店", ColumnName: "门店", Type: "string"}, {ID: "4", Alias: "area", ColumnName: "area", Type: "string"}, {ID: "5", Alias: "raw", ColumnName: "raw", Type: "string"}}
	got := sqlDraftFields(columns, "查询", map[string]string{"region": "区域", "amt": "销售额(万元)，不含税", "门店": "门店编号", "area": "区域", "raw": "raw code"})
	for i, want := range []assetField{{Name: "区域"}, {Name: "销售额", Unit: "万元", Description: "销售额(万元)，不含税"}, {Name: "门店", Description: "门店编号"}, {Name: "区域_2", Description: "区域"}, {Name: "raw", Description: "raw code"}} {
		if g := got[i]; g.Name != want.Name || g.Unit != want.Unit || i != 3 && g.Description != want.Description {
			t.Errorf("%s: %+v，应为 %+v", columns[i].ColumnName, g, want)
		}
	}
}

// TestSQLOptionalParameters 可选参数没有默认值也能保存；不传、传空文本或空清单时不参与绑定，识别结构时用样例补齐。
func TestSQLOptionalParameters(t *testing.T) {
	_, rq := sqlTestRequest()
	parsed, err := dbconnection.ParseSQL("mysql", "select a from t where b = :top [[and has_any(c, :brand)]] [[and instr(d, :keyword) > 0]]")
	if err != nil {
		t.Fatal(err)
	}
	defined := markOptional(parsed, []sqlParameter{{Name: "top", Type: "integer", Default: json.RawMessage(`1`), Optional: true}, {Name: "brand", Type: "string", Shape: "list"}, {Name: "keyword", Type: "string", Default: json.RawMessage(`"x"`)}})
	sealed, err := rq.sealSQLParameters(parsed.Parameters(), defined, nil)
	if err != nil || sealed[0].Optional || !sealed[1].Optional {
		t.Fatal(sealed, err)
	}
	def := &sqlDefinition{Parameters: sealed}
	for _, c := range []struct {
		values map[string]any
		sample bool
		want   int
	}{{nil, false, 2}, {map[string]any{"brand": "海尔,卡萨帝"}, false, 3}, {map[string]any{"brand": []any{}, "keyword": ""}, false, 1}, {map[string]any{"brand": "", "keyword": " "}, true, 3}} {
		got, err := def.arguments(c.values, c.sample)
		if err != nil || len(got) != c.want {
			t.Error(c, got, err)
		}
	}
	rq.tenant.Datasets = map[string]*businessAsset{"d": {assetSpec: assetSpec{SQL: def}}}
	if p := rq.tenant.previewParameters([]string{"d"}); p["brand"].Required || !p["brand"].Optional || p["keyword"].Optional {
		t.Fatal(p)
	}
	if report, err := rq.tenant.checkSQLParams(nil, "d"); err != nil || len(report) != 3 {
		t.Fatal(report, err)
	}
}

// TestSQLFilterDefinition 过滤参数独立保存：原语句不变，参数由过滤定义给出且可以不传，与语句参数重名时拒绝。
func TestSQLFilterDefinition(t *testing.T) {
	_, rq := sqlTestRequest()
	def := sqlDefinition{SourceID: "db", Text: "select store, park from t where d >= :start", Filters: []dbconnection.SQLFilter{{Name: "keyword", Operator: "contains", Columns: []string{"store", "park"}}}}
	plain, full, err := def.compile(rq.tenant.Sources["db"])
	if err != nil || len(plain.Parameters()) != 1 || len(full.Parameters()) != 2 || !full.OptionalParameter("keyword") || def.Text != "select store, park from t where d >= :start" || !strings.Contains(def.statement, def.Text) {
		t.Fatal(def, err)
	}
	raw, _ := json.Marshal(def)
	if strings.Contains(string(raw), "rulehub_filter") || !strings.Contains(string(raw), `"filters"`) {
		t.Fatal(string(raw))
	}
	def.Filters[0].Name = "start"
	if _, _, err = def.compile(rq.tenant.Sources["db"]); asProblem(err).Field != "/sql/text" {
		t.Fatal(err)
	}
}
