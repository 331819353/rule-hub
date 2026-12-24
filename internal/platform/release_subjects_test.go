package platform

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"rulehub/internal/dbconnection"
	"rulehub/internal/engine"
)

// publishSubject 按待发布内容发布单元或数据集的一个发行版。
func (f *releaseFixture) publishSubject(kind, code string, extra body) (body, error) {
	f.t.Helper()
	state, err := f.call("GET", []string{kind, code, "releases"}, nil)
	if err != nil {
		f.t.Fatal(err)
	}
	payload := body{"expectedCurrentVersion": state["currentVersion"], "digest": state["candidate"].(map[string]any)["digest"]}
	for name, value := range extra {
		payload[name] = value
	}
	return f.call("POST", []string{kind, code, "releases"}, payload)
}

// grantSubject 为一个对象签发凭据。
func grantSubject(t *testing.T, tenant *tenantState, kind, code string, versions ...int) (apiKey, string) {
	t.Helper()
	entry := keyTopicRequest{Kind: kind, Code: code, Scope: tenant.ID, Versions: versions}
	if err := entry.normalize(); err != nil {
		t.Fatal(err)
	}
	binding, err := provisionKeyCaller(&request{}, tenant, tenant.subject(entry.Code), entry, "agent")
	if err != nil {
		t.Fatal(err)
	}
	return apiKey{ID: "key", Topics: map[string]string{entry.Code: tenant.ID}, Bindings: map[string]keyBinding{entry.Code: binding}}, entry.Code
}

// TestSubjectKeys 核对三类对象的标识、接口路径与响应字段名称；同名的主题、单元与数据集互不相同。
func TestSubjectKeys(t *testing.T) {
	seen := map[string]bool{}
	for kind, prefix := range subjectAPIs {
		key := subjectKey(kind, "sales")
		if gotKind, code := splitSubject(key); gotKind != kind || code != "sales" || seen[key] {
			t.Fatal(kind, key)
		}
		seen[key] = true
		if subjectAPIPath(key) != prefix+"/sales" {
			t.Fatal(subjectAPIPath(key))
		}
		parsed, parts, ok := parseSubjectPath(prefix + "/sales/data")
		if !ok || parsed != kind || !slices.Equal(parts, []string{"sales", "data"}) {
			t.Fatal(parsed, parts)
		}
	}
	for _, path := range []string{topicAPIDocAPI + "/a/b", "/api/v1/unitsx", "/api/v1/auth/token"} {
		if _, _, ok := parseSubjectPath(path); ok {
			t.Fatal(path)
		}
	}
	unit, topic := body{"topicCode": "unit:sales", "topicVersion": 3}, body{"topicCode": "sales", "topicVersion": 3}
	nameSubjectFields(unitAPI+"/sales/data", unit)
	nameSubjectFields(topicAPI+"/sales/data", topic)
	if unit["unitCode"] != "sales" || unit["unitVersion"] != 3 || unit["topicCode"] != nil || topic["topicCode"] != "sales" {
		t.Fatal(unit, topic)
	}
	for _, entry := range []keyTopicRequest{{Kind: "source", Code: "a", Scope: "s"}, {Kind: "unit", Code: "unit:a", Scope: "s"}} {
		if entry.normalize() == nil {
			t.Fatal(entry)
		}
	}
}

// TestUnitRelease 没有主题也能发布单元：锁定单元与链路，上游更新不影响，授权与文档使用单元路径，订阅期间不能删除单元。
func TestUnitRelease(t *testing.T) {
	f := newReleaseFixture(t)
	delete(f.tenant.Resources["topics"], "inventory")
	f.publishUnit("库存", "统计库存总量", true)
	if _, err := f.publishSubject("scenes", "stock", body{"outputTypes": []string{"data", "chart"}}); err != nil {
		t.Fatal(err)
	}
	service := managedService(f.tenant, "unit:stock")
	if service == nil || managedService(f.tenant, "stock") != nil {
		t.Fatal("the unit release must live under its own key")
	}
	lockedChain := func(n int) (int, int) {
		rq := &request{tenant: f.tenant}
		if err := rq.useReleaseManifest(service.Versions[n]); err != nil {
			t.Fatal(err)
		}
		v := (reference{"scenes", "stock", 0}).snapshot(rq.tenant)
		return v.Version, v.chain
	}
	f.publishUnit("库存", "只统计在库商品", true)
	if unit, chain := lockedChain(1); unit != 1 || chain != 1 {
		t.Fatal(unit, chain)
	}
	if _, err := f.publishSubject("scenes", "stock", body{"outputTypes": []string{}}); err != nil {
		t.Fatal(err)
	}
	if unit, chain := lockedChain(2); unit != 2 || chain != 2 {
		t.Fatal(unit, chain)
	}
	state, _ := f.call("GET", []string{"scenes", "stock", "releases"}, nil)
	first := state["items"].([]any)[1].(map[string]any)
	if fmt.Sprint(first["outputTypes"]) != "[conclusion data chart]" || first["topicVersion"] != 1.0 {
		t.Fatalf("%+v", first)
	}

	// 只授权 R1 的凭据固定使用 R1，不随新发行版切换，也不能调用未授权的 R2。
	key, subject := grantSubject(t, f.tenant, subjectUnit, "stock", 1)
	_, _, release, cfg, err := key.access(&request{}, f.tenant, subject, "conclusion-services", 0)
	if err != nil || release.Version != 1 || !slices.Contains(releasedOutputs(f.tenant, cfg), outputCharts) {
		t.Fatal(release, err)
	}
	if _, _, _, _, err := key.access(&request{}, f.tenant, subject, "conclusion-services", 2); err == nil {
		t.Fatal("an ungranted release must be refused")
	}
	if _, _, _, _, err := key.access(&request{}, f.tenant, "stock", "conclusion-services", 0); err == nil {
		t.Fatal("a unit grant must not open a topic with the same code")
	}
	doc, err := f.server.buildTopicAPIDocument(f.tenant, f.tenant.subject(subject))
	if err != nil || doc.Kind != subjectUnit || doc.Code != "stock" || doc.Version != 2 || len(doc.Operations) != 1 || doc.Operations[0].Path != "/api/v1/units/stock/conclusions" || len(doc.Operations[0].Sections) != 0 {
		t.Fatalf("%+v %v", doc, err)
	}
	spec, err := f.server.keyOpenAPI(&request{tenant: f.tenant, r: httptest.NewRequest("GET", "/api/v1/units/stock/openapi.json", nil)}, key, subject)
	raw, _ := json.Marshal(spec)
	if err != nil || !strings.Contains(string(raw), "/api/v1/units/stock/data/{executionId}") || strings.Contains(string(raw), "topicVersion") || !strings.Contains(string(raw), "unitVersion") {
		t.Fatal(string(raw), err)
	}

	// 分析单元被授权使用时不能删除；停用后立即停止对外。
	if deps := resourceDependents(f.tenant, "scenes", "stock"); len(deps) == 0 {
		t.Fatal("a subscribed unit must keep its dependents")
	}
	f.unit.Disabled = true
	if _, _, _, _, err := key.access(&request{}, f.tenant, subject, "conclusion-services", 0); err == nil {
		t.Fatal("a disabled unit must not be served")
	}
	f.unit.Disabled = false
	revokeKeyCallers(f.tenant, key)
	if deps := resourceDependents(f.tenant, "scenes", "stock"); len(deps) != 0 {
		t.Fatal(deps)
	}
	f.tenant.retireSubject(subject)
	if managedService(f.tenant, subject) != nil {
		t.Fatal("deleting the unit must close its service")
	}
}

// TestUnitQueryNeedsNoSection 单元接口自动使用自身章节，主题接口保持原样。
func TestUnitQueryNeedsNoSection(t *testing.T) {
	if got := (conclusionQuery{}).forSubject("unit:stock").SectionCode; got != "stock" {
		t.Fatal(got)
	}
	if got := (conclusionQuery{}).forSubject("stock").SectionCode; got != "" {
		t.Fatal(got)
	}
	if got := (conclusionQuery{SectionCode: "x"}).forSubject("unit:stock").SectionCode; got != "x" {
		t.Fatal(got)
	}
}

// TestTransportedValue 响应中的整数以字符串传输，原样用于筛选时与数值等价；其他类型与非整数文本保持不变。
func TestTransportedValue(t *testing.T) {
	number := func(v any) any { return transportedValue("integer", v) }
	if number("12") != json.Number("12") || number("1.5") != "1.5" || transportedValue("string", "12") != "12" {
		t.Fatal(number("12"), number("1.5"))
	}
	if got := number([]any{"1", json.Number("2")}).([]any); got[0] != json.Number("1") || got[1] != json.Number("2") {
		t.Fatal(got)
	}
	if got := number(map[string]any{"min": "3", "exclusiveMin": true}).(map[string]any); got["min"] != json.Number("3") || got["exclusiveMin"] != true {
		t.Fatal(got)
	}
	described := dbconnection.ResultTable{Query: &dbconnection.SQLQuery{Text: "select 1"}, SortKey: []string{"n"}, NonUniqueKey: true,
		Columns: []dbconnection.ResultColumn{{Name: "n", Type: "integer"}, {Name: "d", Type: "decimal"}}}
	table := sqlMetadata("db", "示例", described)
	for _, field := range table.Fields {
		id := field.ID
		conditions, err := fieldConditions(id, id, transportedValue(field.Type, []any{"7", json.Number("8")}))
		if err != nil {
			t.Fatal(err)
		}
		cfg := assetQuery(table)
		cfg.DataScope.FixedFilter = &engine.Condition{All: conditions}
		if _, err := engine.CheckQuery(cfg, table, nil, assetOptions(grant{})); err != nil {
			t.Fatal(id, err)
		}
	}
}

// TestDatasetInputsAreLocked 接口入参取自发行版，没有数据库连接时生成的文档与实际接口一致，必填入参缺少时拒绝。
func TestDatasetInputsAreLocked(t *testing.T) {
	a := &businessAsset{assetSpec: assetSpec{Code: "stores", Name: "门店"}, Table: engine.Table{ID: "stores", SourceID: "api", Fields: []engine.Field{{ID: "region", Alias: "region", Type: "string"}}}}
	tenant := &tenantState{Datasets: map[string]*businessAsset{"stores": a}}
	release := datasetRelease{TableID: "stores", datasetSelection: datasetSelection{Fields: []string{"region"}}, Inputs: []string{"/region", "/size"}, Required: []string{"/region"}}
	op := tenant.datasetAPIOperation(a, release, "/api/v1/datasets/stores")
	if len(op.Parameters) != 2 || op.Parameters[0]["name"] != "region" || op.Parameters[0]["required"] != true || op.Parameters[1]["required"] != false {
		t.Fatal(op.Parameters)
	}
	if _, err := tenant.planDataset(a, release, grant{}, map[string]any{"size": "5"}); err == nil || !strings.Contains(err.Error(), "region") {
		t.Fatal(err)
	}
	plan, err := tenant.planDataset(a, release, grant{}, map[string]any{"region": "华东"})
	if err != nil || plan.inputs["/region"] != "华东" {
		t.Fatal(plan, err)
	}
}

// datasetFixture 是一个含参数的 SQL 数据集，字段为 store 与 amount。
func datasetFixture(t *testing.T) (*releaseFixture, *businessAsset) {
	t.Helper()
	s, rq := sqlTestRequest()
	tenant := newTenant("workspace", "工作区", "formal", "me", nil)
	tenant.Sources, tenant.ParameterAssets = rq.tenant.Sources, rq.tenant.ParameterAssets
	rq.tenant = &tenant
	spec := assetSpec{Code: "orders", Name: "订单明细", SQL: &sqlDefinition{SourceID: "db", Text: "select store, amount from t where region in (:region) and top=:top",
		Parameters: []sqlParameter{{Name: "region", Label: "区域", Type: "string", Shape: "list", ParameterID: "p_region"}, {Name: "top", Type: "integer", Default: json.RawMessage(`10`)}}}}
	a := saveSQL(t, s, rq, spec, "")
	s.deerflow = &agentClient{}
	return &releaseFixture{t: t, server: s, tenant: &tenant, unit: &object{}, topic: &object{}}, a
}

// callDataset 以数据集负责人身份调用管理接口。
func (f *releaseFixture) callDataset(method string, parts []string, payload any, key string) (body, error) {
	f.t.Helper()
	raw, _ := json.Marshal(payload)
	req := httptest.NewRequest(method, "/", strings.NewReader(string(raw)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", key)
	rq := &request{tenant: f.tenant, ownerMode: true, account: session{user: "me"}, r: req, w: httptest.NewRecorder()}
	result, _, err := f.server.assetRequest(rq, append([]string{"datasets"}, parts...))
	out := body{}
	if err == nil {
		encoded, _ := json.Marshal(result)
		_ = json.Unmarshal(encoded, &out)
	}
	return out, err
}

// TestDatasetRelease 覆盖数据集发版：字段选择、参数校验、授权范围、文档与删除保护。
func TestDatasetRelease(t *testing.T) {
	f, a := datasetFixture(t)
	store, amount := a.Table.Fields[0], a.Table.Fields[1]
	state, err := f.callDataset("GET", []string{"orders", "releases"}, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	candidate := state["candidate"].(map[string]any)
	if candidate["problems"] != nil || len(candidate["dataset"].(map[string]any)["parameters"].([]any)) != 2 {
		t.Fatalf("%+v", candidate)
	}
	publish := func(key string, expected any, fields, filters []string) (body, error) {
		return f.callDataset("POST", []string{"orders", "releases"}, body{"expectedCurrentVersion": expected, "digest": candidate["digest"],
			"dataset": body{"publicFieldIds": fields, "filterFieldIds": filters}}, key)
	}
	for name, choice := range map[string][2][]string{"none": {{}, {}}, "hidden filter": {{store.ID}, {amount.ID}}, "unknown": {{store.ID, "ghost"}, {}}} {
		if _, err := publish("bad "+name, nil, choice[0], choice[1]); err == nil {
			t.Fatal("accepted", name)
		}
	}
	if _, err := publish("ok", nil, []string{store.ID}, []string{store.ID}); err != nil {
		t.Fatal(err)
	}
	// 同一幂等键重试返回原结果，不产生新版本。
	if out, err := publish("ok", nil, []string{store.ID}, []string{store.ID}); err != nil || out["version"] != 1.0 || len(managedService(f.tenant, "dataset:orders").Versions) != 1 {
		t.Fatal(out, err)
	}

	key, subject := grantSubject(t, f.tenant, subjectDataset, "orders")
	actor, _, release, cfg, err := key.access(&request{}, f.tenant, subject, "conclusion-services", 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := actor.Data[a.Table.ID]; !ok || !slices.Equal(releasedOutputs(f.tenant, cfg), []serviceOutput{outputData}) {
		t.Fatal("the key must read exactly the released dataset", actor.Data)
	}
	plan := func(params string) (datasetQuery, error) {
		var values map[string]any
		decoder := json.NewDecoder(strings.NewReader(params))
		decoder.UseNumber()
		if err := decoder.Decode(&values); err != nil {
			t.Fatal(err)
		}
		return f.tenant.planDataset(a, *cfg.Dataset, actor.Data[a.Table.ID], values)
	}
	storeName, amountName := fieldName(store), fieldName(amount)
	good, err := plan(`{"region":["华东"],"` + storeName + `":["一店","二店"]}`)
	if err != nil || len(good.config.DataScope.FixedFilter.All) != 1 || good.config.DataScope.FixedFilter.All[0].Operator != "in" {
		t.Fatal(good, err)
	}
	if ranged, err := plan(`{"region":["华东"],"` + storeName + `":{"min":"a","max":"b","exclusiveMax":true}}`); err != nil || ranged.config.DataScope.FixedFilter.All[0].Operator != "lt" || ranged.config.DataScope.FixedFilter.All[1].Operator != "gte" {
		t.Fatal(ranged, err)
	}
	for _, bad := range []string{`{}`, `{"region":["华东"],"` + amountName + `":"1"}`, `{"region":["华东"],"ghost":1}`, `{"region":["华东"],"` + storeName + `":1}`,
		`{"region":["华东"],"` + storeName + `":[]}`, `{"region":["华东"],"` + storeName + `":{"like":"a"}}`, `{"region":["华东"],"` + storeName + `":null}`, `{"region":["华东"],"top":"x"}`} {
		if _, err := plan(bad); err == nil || asProblem(err).Status != 400 {
			t.Fatal("accepted or wrong status", bad, err)
		}
	}
	doc, err := f.server.buildTopicAPIDocument(f.tenant, f.tenant.subject(subject))
	raw, _ := json.Marshal(doc)
	if err != nil || len(doc.Operations) != 1 || doc.Operations[0].Path != "/api/v1/datasets/orders/data" || strings.Contains(string(raw), "rows[]."+amountName+`"`) {
		t.Fatal(string(raw), err)
	}
	object := mcpObject{Kind: subjectDataset, Code: "orders", Name: a.Name}.document(release.Version, doc.Operations)
	if text := object.manual(); len(object.fields) != 1 || object.fields[0].Path != storeName || len(object.parameters) != 3 || strings.Contains(text, amountName) || !strings.Contains(text, `"region"`) {
		t.Fatal(text)
	}
	spec, err := f.server.keyOpenAPI(&request{tenant: f.tenant, r: httptest.NewRequest("GET", "/api/v1/datasets/orders/openapi.json", nil)}, key, subject)
	raw, _ = json.Marshal(spec)
	if err != nil || strings.Contains(string(raw), "conclusions") || strings.Contains(string(raw), "sectionCode\":{\"type\":\"string\"},\"datasetId") || !strings.Contains(string(raw), "datasetVersion") {
		t.Fatal(string(raw), err)
	}

	// 对外期间不能删除；分享文档的标识保存在受管服务上。
	if _, err := f.callDataset("DELETE", []string{a.Table.ID}, nil, ""); err == nil || asProblem(err).Code != "DEPENDENCY_CONFLICT" {
		t.Fatal(err)
	}
	if out, err := f.callDataset("POST", []string{"orders", "api-document"}, body{}, ""); err != nil || !strings.HasPrefix(fmt.Sprint(out["sharePath"]), topicAPIDocPage+"/workspace/dataset:orders#") {
		t.Fatal(out, err)
	}
	// 名称可以就地修改，定义变化后发行版不再可用。
	a.Name = "订单"
	if err := (&request{tenant: f.tenant}).useReleaseManifest(release); err != nil {
		t.Fatal(err)
	}
	a.Filter = &engine.Condition{FieldID: store.ID, Operator: "isNotNull"}
	if err := (&request{tenant: f.tenant}).useReleaseManifest(release); err == nil {
		t.Fatal("a changed definition must not be served")
	}
}
