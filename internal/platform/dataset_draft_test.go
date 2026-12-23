package platform

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"rulehub/internal/engine"
)

// TestDatasetDraft 验证建议受字段授权限制，重名和超长名称可自动处理，派生集继承人工确认内容。
func TestDatasetDraft(t *testing.T) {
	table := engine.Table{ID: "raw", SourceID: "source", Name: "销售" + strings.Repeat("明细", 24), Kind: "apiResult", Fields: []engine.Field{
		{ID: "id", Alias: "编号", Type: "integer", ColumnName: "row_id"},
		{ID: "amount", Alias: "销售金额（万元）", Type: "decimal", ColumnName: "amount"},
		{ID: "restricted", Alias: "受限列", Type: "string"},
	}}
	rq := &request{tenant: apiInputTenant(table), ownerMode: true}
	rq.account.user = "analyst"
	state := rq.tenant
	keys := []string{"id", "amount"}
	state.MemberGrants = map[string]map[string]grant{"analyst": {"raw": {Usable: append(slices.Clone(keys), "restricted"), Readable: keys}}}
	s := &Server{}
	draft, err := s.datasetDraft(rq, table.ID)
	if err != nil || len(state.Datasets) != 0 || draft.Kind != "base" || draft.Category != "销售" || draft.Description == "" || draft.Tags == "" ||
		!codePattern.MatchString(draft.Code) || utf8.RuneCountInString(draft.Name) > 40 || len(draft.Fields) != 2 {
		t.Fatal("unexpected dataset draft", draft, err)
	}
	if draft.Fields[0].Unit != "" || draft.Fields[1].Unit != "万元" || draft.Fields[0].Description == "" || draft.Fields[1].Description == "" {
		t.Fatal("invalid column suggestions", draft.Fields)
	}
	draft.Fields[1].Name = "收入"
	draft.Fields[1].Unit = "千元"
	draft.Fields[1].Description = "已核对的收入口径"
	input := assetSpec{Kind: "base", Parent: table.ID, Fields: draft.Fields}
	first, err := s.newBusinessAsset(rq, input, "")
	if err != nil || first.Code != draft.Code || first.Name != draft.Name || first.Category != draft.Category || first.Fields[1] != draft.Fields[1] {
		t.Fatal("failed to preserve confirmed fields", first, err)
	}
	// 同一来源对象只允许一份直取数据集，重复生成须返回 409，调整走原数据集的新修订。
	if _, err = s.newBusinessAsset(rq, input, ""); err == nil || !strings.Contains(err.Error(), "直取") {
		t.Fatal("duplicate direct dataset allowed", err)
	}
	revised := first.assetSpec
	revised.Description = "修订说明"
	if next, err := s.newBusinessAsset(rq, revised, first.Table.ID); err != nil || next.Revision != 2 || next.Code != first.Code {
		t.Fatal("revision of direct dataset rejected", next, err)
	}
	child, err := s.datasetDraft(rq, first.Table.ID)
	if err != nil || child.Kind != "filtered" || child.Category != first.Category || child.Fields[1] != first.Fields[1] || child.Code == first.Code {
		t.Fatal("lost parent metadata", child, err)
	}
	state.MemberGrants["analyst"]["raw"] = grant{Revoked: true}
	if _, err = s.datasetDraft(rq, first.Table.ID); err == nil {
		t.Fatal("draft allowed a revoked parent")
	}
}

// TestDatasetPreviewQuery 只校验投影和入参，不连接数据源。真实行数、投影和统计由目录页面回归核对。
func TestDatasetPreviewQuery(t *testing.T) {
	table := engine.Table{ID: "asset", Name: "销售", Fields: []engine.Field{
		{ID: "amount", Alias: "金额", Type: "decimal"},
		{ID: "count", Alias: "数量", Type: "integer"},
		{ID: "flag", Alias: "有效", Type: "boolean"},
		{ID: "day", Alias: "日期", Type: "date"},
		{ID: "region", Alias: "区域", Type: "string"},
		{ID: "hidden", Alias: "受限", Type: "string"},
	}}
	ids := []string{"amount", "count", "flag", "day", "region"}
	g := grant{Readable: ids, Usable: append(slices.Clone(ids), "hidden")}
	values := map[string]any{"amount": "1234567890123456.789", "count": json.Number("0"), "flag": false, "day": "2026-12-16", "region": "华南"}
	cfg, err := assetPreviewQuery(table, g, values, nil)
	if err != nil || cfg.DataScope.FixedFilter == nil || len(cfg.DataScope.FixedFilter.All) != len(values) {
		t.Fatal("projection did not compile", err)
	}
	for _, c := range cfg.DataScope.FixedFilter.All {
		if c.Operator != "eq" || values[c.FieldID] != c.Value {
			t.Fatal("changed typed value", c)
		}
	}
	for _, invalid := range []map[string]any{{"区域": "华南"}, {"hidden": "x"}, {apiRowKeyFieldID: "0"}, {"flag": "false"}, {"count": 1.2}, {"amount": 1.5}, {"day": "2026-13-01"}, {"region": nil}} {
		if _, err := assetPreviewQuery(table, g, invalid, nil); err == nil {
			t.Fatal("accepted an unavailable field or invalid type", invalid)
		}
	}
	// 文本也可比较大小，包含可填多个关键词。
	extra := []previewFilter{{FieldID: "amount", Operator: "gt", Value: "0.1"}, {FieldID: "region", Operator: "isNotNull"}}
	for _, ok := range []previewFilter{{FieldID: "region", Operator: "gte", Value: "abc"}, {FieldID: "region", Operator: "contains", Value: []any{"东", "南"}}} {
		if _, err := assetPreviewQuery(table, g, nil, []previewFilter{ok}); err != nil {
			t.Fatal("valid preview filter rejected", ok, err)
		}
	}
	filtered, err := assetPreviewQuery(table, g, values, extra)
	if err != nil || len(filtered.DataScope.FixedFilter.All) != len(values)+2 {
		t.Fatal("filter did not combine with parameters", err)
	}
	for _, bad := range []previewFilter{{FieldID: "hidden", Operator: "isNull"}, {FieldID: "flag", Operator: "gt", Value: true}, {FieldID: "amount", Operator: "isNull", Value: "100"}} {
		if _, err := assetPreviewQuery(table, g, nil, []previewFilter{bad}); err == nil {
			t.Fatal("invalid preview filter", bad)
		}
	}
	unfiltered, err := assetPreviewQuery(table, g, nil, nil)
	if err != nil || unfiltered.DataScope.FixedFilter != nil {
		t.Fatal("trial filters leaked into next call", err)
	}
}

// TestDatasetDraftParameter 验证预览可以临时补齐缺省参数，保存仍独立检查默认值，参数声明可跨修订传递。
func TestDatasetDraftParameter(t *testing.T) {
	table := engine.Table{ID: "raw", SourceID: "src", Name: "记录", Kind: "apiResult", Fields: []engine.Field{{ID: "area", Alias: "区域", Type: "string"}, {ID: "n", Alias: "数量", Type: "integer"}}}
	rq := &request{tenant: apiInputTenant(table), ownerMode: true}
	rq.account.user = "analyst"
	s := &Server{}
	base, err := s.newBusinessAsset(rq, assetSpec{Kind: "base", Parent: table.ID, Fields: []assetField{{ID: "area"}, {ID: "n"}}}, "")
	if err != nil {
		t.Fatal(err)
	}
	// 数据集过滤的参数使用统一参数（数据集没有局部参数定义），试算值按参数编码传入。
	rq.tenant.ParameterAssets = map[string]parameterAsset{"p_region": {ID: "p_region", OwnerID: "analyst", Code: "region", Name: "区域", Type: "string"}}
	input := assetSpec{Code: "filtered", Name: "过滤", Kind: "filtered", Parent: base.Table.ID, Fields: []assetField{{ID: "n"}}, Filter: &engine.Condition{FieldID: "area", Operator: "eq", Parameter: "p_region", ValueSource: "shared"}}
	temp, err := s.prepareBusinessAsset(rq, input, "", map[string]any{"region": "华南"})
	if err != nil || temp.Filter.Value != nil {
		t.Fatal("preview parameter was ignored or persisted", err)
	}
	delete(rq.tenant.Datasets, temp.Table.ID)
	if _, err = s.newBusinessAsset(rq, input, ""); err == nil {
		t.Fatal("saved trial value as default")
	}
	input.Filter.Value = "华东"
	saved, err := s.newBusinessAsset(rq, input, "")
	if err != nil {
		t.Fatal(err)
	}
	params := rq.tenant.previewParameters([]string{saved.Table.ID})
	if len(params) != 1 || params["region"].Type != "string" || params["region"].Required {
		t.Fatal("lost typed parameter", params)
	}
	if _, err = assetPreviewQuery(saved.Table, rq.userDataGrants()[saved.Table.ID], map[string]any{"area": "华南"}, nil); err == nil {
		t.Fatal("returned field picker can use hidden column")
	}
}

// TestDatasetCommentUnits 确认真实列注释的量纲优先于别名提示，并保留附有口径说明的单位。
func TestDatasetCommentUnits(t *testing.T) {
	f := engine.Field{Alias: "amount", ColumnName: "AMOUNT", Type: "decimal"}
	for comment, want := range map[string]string{"月累计实际(万元)": "万元", "完成率(%)": "%", "客流(人次)": "人次", "门店面积(平方米，门店属性)": "平方米", "金额（美元）": "美元"} {
		if got := draftFieldUnit(f, "报表", comment); got != want {
			t.Fatalf("%q: got %q want %q", comment, got, want)
		}
	}
	for _, tc := range [][3]string{{"sales", "decimal", "元"}, {"net_revenue", "decimal", "元"}, {"sales", "integer", ""}, {"units", "decimal", ""}} {
		if got := draftFieldUnit(engine.Field{Alias: tc[0], ColumnName: tc[0], Type: tc[1]}, "报表", ""); got != tc[2] {
			t.Fatalf("%v: got %q", tc, got)
		}
	}
}

// TestDatasetTrialInputs 校验接口入参列表与运行时采用相同规则，禁止以返回列充当入参。
// 在过滤修订上同样沿用实际的接口声明，不把临时值写回上游或传给数据库。
func TestDatasetTrialInputs(t *testing.T) {
	table := engine.Table{ID: "raw", SourceID: "src", Name: "门店", Kind: "apiResult", Fields: []engine.Field{
		{ID: "city", Alias: "城市", Type: "string"}, {ID: "count", Alias: "数量", Type: "integer"},
	}}
	rq := &request{tenant: apiInputTenant(table), ownerMode: true,
		apiInputScopes: map[string][]string{"src": {"/area", "/scope", "/scope/year", "/token", "/next", "/size"}}}
	rq.account.user = "analyst"
	api := rq.tenant.ResultRegistrations[table.ID].API
	api.CursorParameter, api.Pagination.SizeKey = "next", "size"
	s := &Server{}
	defaults := map[string]any{"/area": "华东"}
	base, err := s.newBusinessAsset(rq, assetSpec{Kind: "base", Parent: table.ID, Inputs: defaults, Fields: []assetField{{ID: "city"}, {ID: "count"}}}, "")
	if err != nil {
		t.Fatal(err)
	}
	child, err := s.newBusinessAsset(rq, assetSpec{Kind: "filtered", Parent: base.Table.ID, Fields: []assetField{{ID: "city"}},
		Filter: &engine.Condition{FieldID: "count", Operator: "gt", Value: json.Number("0")}}, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{table.ID, base.Table.ID, child.Table.ID} {
		b, _ := s.resolveTable(rq.tenant, id)
		if got := s.businessInputPaths(rq, b); !slices.Equal(got, []string{"/area", "/scope/year"}) {
			t.Fatalf("wrong preview paths for %s: %v", id, got)
		}
		inputs := map[string]any{"/area": "华南", "/scope/year": json.Number("2026")}
		if err := s.checkTrialInputs(rq, b, nil, inputs); err != nil || base.Inputs["/area"] != "华东" {
			t.Fatal("trial inputs changed defaults", err)
		}
		for _, input := range []map[string]any{{"/city": "广州"}, {"/size": "1"}, {"/token": "x"}, {"/scope": "x"}, {"/area": []string{"x"}}} {
			if err := s.checkTrialInputs(rq, b, nil, input); err == nil {
				t.Fatalf("unexpected trial input accepted: %v", input)
			}
		}
		if err := s.checkTrialInputs(rq, b, map[string]any{"city": "上海"}, nil); err == nil {
			t.Fatal("API result fields must be supplied as filters")
		}
	}
	if err := s.checkTrialInputs(rq, registeredTable{Table: table}, nil, defaults); err == nil {
		t.Fatal("database dataset accepted an API input")
	}
}
