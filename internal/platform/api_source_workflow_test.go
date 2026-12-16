package platform

import (
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"rulehub/internal/apiconnection"
	"rulehub/internal/engine"
)

// TestAPIEnableAfterEdit 停用时只保存修改。启用时若基址不再获准，不能继续使用旧端点或丢失待验证状态。
func TestAPIEnableAfterEdit(t *testing.T) {
	const base = "https://reports.example.invalid"
	tester, err := apiconnection.NewRestrictedTester(false, base)
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{apiTester: tester}
	cfg, err := tester.Validate(apiconnection.Config{BaseURL: base, RecordsPath: "rows"})
	if err != nil {
		t.Fatal(err)
	}
	src := sourceRegistration{ID: "src", OwnerID: "owner", Name: "月报", API: &cfg, Disabled: true}
	entry := reinferEntry()
	entry.Table.Name, entry.Table.SourceID, entry.Table.OrganizationFieldID = src.Name, src.ID, ""
	entry.API.RecordsPath = "rows"
	tenant := &tenantState{Sources: map[string]sourceRegistration{src.ID: src}, ResultRegistrations: map[string]resultRegistration{entry.Table.ID: entry}}
	rq := &request{account: session{user: "owner"}, ownerMode: true, tenant: tenant, w: httptest.NewRecorder(),
		r: httptest.NewRequest("PATCH", "/", strings.NewReader(`{"options":{"resultPath":"reports"}}`))}
	rq.r.Header.Set("Content-Type", "application/json")
	if _, _, err := s.sources(rq, []string{"sources", src.ID}); err != nil {
		t.Fatal(err)
	}
	pending := tenant.ResultRegistrations[entry.Table.ID]
	if !pending.PendingRefresh || !pending.FollowsSource || pending.API.Path != "" || !tenant.Sources[src.ID].Disabled {
		t.Fatal("disabled edit did not preserve the old mapping for validation")
	}
	s.apiTester, err = apiconnection.NewRestrictedTester(false, "")
	if err != nil {
		t.Fatal(err)
	}
	rq.r = httptest.NewRequest("POST", "/", nil)
	if _, _, err := s.sources(rq, []string{"sources", src.ID, "enable"}); err == nil || asProblem(err).Field != "/baseUrl" ||
		!tenant.Sources[src.ID].Disabled || !reflect.DeepEqual(tenant.ResultRegistrations[entry.Table.ID], pending) {
		t.Fatal("failed verification must keep the source disabled and the registration intact")
	}
}

// TestAPIRestrictedSamples 校验旧登记中的样本不会越过组织限制或从仅可计算、不可读取的字段中泄漏。
func TestAPIRestrictedSamples(t *testing.T) {
	entry := reinferEntry()
	entry.Table.Kind, entry.Table.SourceID = "apiResult", "src"
	src := sourceRegistration{ID: "src", API: &apiconnection.Config{}}
	access := grant{Usable: []string{"fld_abc_2"}, Readable: []string{"fld_abc_2"}}
	rq := &request{account: session{user: "owner"}, tenant: &tenantState{
		MemberGrants: map[string]map[string]grant{"owner": {entry.Table.ID: access}},
	}}
	s := &Server{}
	view := func() body {
		return s.datasetItemView(rq, src, sourceConnection{API: src.API}, entry.Table, "", "", entry.SampleValues)
	}
	if view()["sampleValues"] != nil || s.resultRegistrationView(rq.tenant, entry)["sampleValues"] != nil {
		t.Fatal("hidden organization field cannot expose unfiltered samples")
	}
	entry.Table.OrganizationFieldID = ""
	if !reflect.DeepEqual(view()["sampleValues"], entry.SampleValues) {
		t.Fatal("readable sample lost")
	}
	access.Readable = nil
	rq.tenant.MemberGrants["owner"][entry.Table.ID] = access
	if view()["sampleValues"] != nil {
		t.Fatal("calculation permission cannot expose samples")
	}
}

// TestAPIRefreshKeepsRegistration 校验同步不移除临时缺列，不重用曾经分配的字段标识或覆盖排序和别名。
func TestAPIRefreshKeepsRegistration(t *testing.T) {
	entry := reinferEntry()
	entry.Table.Name = "月报"
	entry.Table.OrganizationFieldID = ""
	entry.Table.Fields[3].ID = "fld_abc_5"
	entry.FollowsSource = true
	entry.PendingRefresh = true
	entry.API.RecordsPath = "rows"
	found := apiconnection.DiscoveredResult{RowCount: 2, RecordsPath: "$.data.records",
		Columns: []apiconnection.DiscoveredColumn{{Name: "amount", Type: "integer"}, {Name: "region", Type: "string"}, {Name: "customer.area", Type: "string"}}}
	endpoint := apiconnection.ResultEndpoint{Path: "/reports", NextCursorPath: "page.next", CursorParameter: "after"}
	updated, err := mergeAPIDiscovery(entry, endpoint, found)
	if err != nil {
		t.Fatal(err)
	}
	if len(updated.Table.Fields) != 5 || updated.Table.Fields[4].ID != "fld_abc_6" || updated.Table.Fields[4].Alias != "customerArea" ||
		!reflect.DeepEqual(updated.Table.Fields[:4], entry.Table.Fields) || !slices.Equal(updated.Table.SortKeyFieldIDs, entry.Table.SortKeyFieldIDs) ||
		updated.Table.MetadataRevision != entry.Table.MetadataRevision+1 || len(updated.SampleValues) != 0 {
		t.Fatalf("unstable field mapping: %+v", updated.Table)
	}
	endpoint.RecordsPath = found.RecordsPath
	if updated.PendingRefresh || updated.API.MappingChanged(endpoint) || updated.Relation.Table != endpoint.Path || entry.API.RecordsPath != "rows" || len(entry.Table.Fields) != 4 {
		t.Fatal("mapping was lost or stored entry changed in place")
	}
	again, err := mergeAPIDiscovery(updated, endpoint, found)
	if err != nil || !reflect.DeepEqual(again, updated) {
		t.Fatal("same mapping must not invalidate published plans")
	}
	entry.FollowsSource = false
	manual, err := mergeAPIDiscovery(entry, *entry.API, found)
	if err != nil || !reflect.DeepEqual(manual.Table.Fields, entry.Table.Fields) {
		t.Fatal("manual registration must keep its field selection")
	}
	entry.Table.OrganizationFieldID = "fld_abc_3"
	if _, err := mergeAPIDiscovery(entry, endpoint, found); err == nil || asProblem(err).Field != "/organizationColumn" {
		t.Fatal("missing organization column must block refresh")
	}
	if _, err := mergeAPIDiscovery(entry, endpoint, apiconnection.DiscoveredResult{}); err == nil || asProblem(err).Code != "DATASET_UNAVAILABLE" {
		t.Fatal("empty response cannot refresh metadata")
	}
}

// TestAPIUnauthorizedRefresh 不触碰凭据或上游，确认已有登记不能遮盖未授权错误，仍可查看历史元数据。
func TestAPIUnauthorizedRefresh(t *testing.T) {
	tester, err := apiconnection.NewRestrictedTester(true, "https://allowed.example.invalid")
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{apiTester: tester}
	src := sourceRegistration{ID: "src", Name: "报表", OwnerID: "owner", API: &apiconnection.Config{BaseURL: "https://blocked.example.invalid"}}
	entry := reinferEntry()
	entry.Table.SourceID = src.ID
	tenant := &tenantState{Sources: map[string]sourceRegistration{src.ID: src}, ResultRegistrations: map[string]resultRegistration{entry.Table.ID: entry}}
	rq := &request{account: session{user: "owner"}, ownerMode: true, tenant: tenant,
		w: httptest.NewRecorder(), r: httptest.NewRequest("POST", "/", strings.NewReader(`{"refresh":true}`))}
	rq.r.Header.Set("Content-Type", "application/json")
	settings := sourceConnection{API: src.API}
	if summary := s.sourceSummary(rq, src, settings); summary["apiAuthorized"] != false || slices.Contains(summary["capabilities"].([]string), "source.registerResults") {
		t.Fatal("unapproved source advertised as usable")
	}
	if _, _, err := s.ensureSourceDatasets(rq, src, settings); err == nil || asProblem(err).Field != "/baseUrl" {
		t.Fatalf("cached dataset masked a failed refresh: %v", err)
	}
	if !reflect.DeepEqual(tenant.ResultRegistrations[entry.Table.ID], entry) {
		t.Fatal("failed sync changed the registered dataset")
	}
}

// TestAPICompiledDependencies 核对编制只使用授权引擎读取接口，入参资产和分页变化同时使审阅与试算失效。
func TestAPICompiledDependencies(t *testing.T) {
	table := engine.Table{ID: "tbl_daily", SourceID: "src_daily", Kind: "apiResult",
		Fields: []engine.Field{{ID: "amount", Alias: "金额", Type: "decimal"}}}
	tenant := apiInputTenant(table)
	cfg := apiInputDatasetFilterConfig([]engine.DatasetAPIInputFilter{{Input: "/area", Values: []engine.DatasetAPIInputValue{{ParameterID: "param_area"}}}})
	cfg.Datasets[0].APIInputParams = []engine.DatasetAPIInputParam{{Input: "/year", ParameterIDs: []string{"param_year"}}}
	tenant.ParameterAssets["param_year"] = parameterAsset{ID: "param_year", Code: "year", Type: "integer"}
	s := &Server{}
	rq := &request{tenant: tenant, ownerMode: true}
	measure := engine.Measure{Rules: []string{"total"}, Formula: "value", Left: engine.MeasureInput{Dataset: "daily", Field: "amount", Op: "sum"}}
	blocks, err := s.buildBlocks(rq, cfg, []engine.Measure{measure})
	if err != nil || len(blocks) != 1 || !blocks[0].Scoped || blocks[0].SQL != "" {
		t.Fatalf("unexpected SQL for API input: %+v, %v", blocks, err)
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	digest := func() [2]string {
		t.Helper()
		review := body{}
		if err := s.addDatasetDependencies(review, tenant, cfg, "parameter/"); err != nil {
			t.Fatal(err)
		}
		return [2]string{jsonFingerprint(review), s.planDependencies(tenant, cfg, raw)}
	}
	before := digest()
	for _, change := range []func(){
		func() {
			a := tenant.ParameterAssets["param_area"]
			a.Default = json.RawMessage(`"east"`)
			tenant.ParameterAssets[a.ID] = a
		},
		func() {
			a := tenant.ParameterAssets["param_year"]
			a.Default = json.RawMessage("2026")
			tenant.ParameterAssets[a.ID] = a
		},
		func() { tenant.ResultRegistrations[table.ID].API.RecordsPath = "data.records" },
		func() { tenant.ResultRegistrations[table.ID].API.CursorParameter = "after" },
	} {
		change()
		after := digest()
		if before[0] == after[0] || before[1] == after[1] || after[1] == "" {
			t.Fatal("API change did not invalidate both dependency digests")
		}
		before = after
	}
	delete(tenant.ParameterAssets, "param_area")
	if s.planDependencies(tenant, cfg, raw) != "" {
		t.Fatal("removed API parameter remained usable")
	}
}

// TestAPIRequestFields 检查创建、局部编辑、跨基址清空和只读摘要。测试不需要读取或写入真实凭据。
func TestAPIRequestFields(t *testing.T) {
	const base = "https://reports.example.invalid/v1"
	input := sourceInput{ConnectorType: new("api"), BaseURL: new(base), Method: new(" post "), RequestBody: new(`{"filter":"private"}`)}
	settings, _, credentials, err := input.newConnection()
	if err != nil || settings.API.Method != "POST" || credentials.RequestBody != *input.RequestBody {
		t.Fatal("request method or JSON lost")
	}
	tester, err := apiconnection.NewRestrictedTester(false, base)
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{apiTester: tester}
	src := sourceRegistration{OwnerID: "owner", API: settings.API, RequestBodyConfigured: true}
	rq := &request{account: session{user: "owner"}, ownerMode: true, tenant: &tenantState{}}
	view := s.sourceSummary(rq, src, settings)
	if view["method"] != "POST" || view["requestBodyConfigured"] != true || view["requestBody"] != nil {
		t.Fatal("incorrect request summary")
	}
	raw, err := json.Marshal(src)
	if err != nil || strings.Contains(string(raw), "private") {
		t.Fatal("payload must not be part of tenant metadata")
	}
	for _, change := range []sourceInput{
		{Method: new("GET")}, {BaseURL: new("https://other.example.invalid")}, {RequestBody: new("")},
	} {
		next, query, err := change.apiSettings(*settings.API)
		if err != nil {
			t.Fatal(err)
		}
		resolved, changed, err := s.resolveAPICredentials(rq, src, next, change, query)
		if err != nil || !changed || resolved.RequestBody != "" {
			t.Fatal("old payload survived a method, destination or explicit body change")
		}
	}
	legacy := sourceRegistration{OwnerID: "owner", API: &apiconnection.Config{BaseURL: base}}
	if s.sourceSummary(rq, legacy, sourceConnection{API: legacy.API})["method"] != "GET" {
		t.Fatal("old connection lost the default GET method")
	}
	input.Method = new("GET")
	if _, _, _, err := input.newConnection(); err == nil || asProblem(err).Field != "/requestBody" {
		t.Fatal("GET with a request body accepted")
	}
	input.ConnectorType = new("mysql")
	if _, _, _, err := input.newConnection(); err == nil || asProblem(err).Field != "/connectorType" {
		t.Fatal("database connection accepted HTTP settings")
	}
}

// TestAPIRequestProbePermissions 确认探测仅接受独立基址。无管理权限、空授权和混入凭据时均不得发出请求。
func TestAPIRequestProbePermissions(t *testing.T) {
	tester, err := apiconnection.NewRestrictedTester(true, "")
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{apiTester: tester}
	for _, tc := range []struct {
		owner              bool
		input, code, field string
	}{
		{false, "{}", "FORBIDDEN", ""},
		{true, `{"baseUrl":"https://unapproved.invalid"}`, "INVALID_REQUEST", "/baseUrl"},
		{true, `{"baseUrl":"https://unapproved.invalid","token":"private"}`, "INVALID_REQUEST", ""},
	} {
		rq := &request{tenant: &tenantState{}, ownerMode: tc.owner, w: httptest.NewRecorder(),
			r: httptest.NewRequest("POST", "/", strings.NewReader(tc.input))}
		rq.r.Header.Set("Content-Type", "application/json")
		_, _, err := s.sources(rq, []string{"sources", "test-base-url"})
		if err == nil || asProblem(err).Code != tc.code || asProblem(err).Field != tc.field || len(rq.tenant.SourceChecks) != 0 {
			t.Fatalf("unexpected probe result: %v", err)
		}
	}
}
