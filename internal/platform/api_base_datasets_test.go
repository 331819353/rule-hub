package platform

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"

	"rulehub/internal/apiconnection"
	"rulehub/internal/engine"
)

// apiBaseRequest 提供两个记录路径的元数据，测试只执行目录逻辑，不启动连接或请求上游。
func apiBaseRequest() *request {
	tenant := &tenantState{
		Sources:             map[string]sourceRegistration{"api": {ID: "api", Name: "订单", OwnerID: "author", API: &apiconnection.Config{RecordsPath: "data.orders"}}},
		ResultRegistrations: map[string]resultRegistration{},
	}
	for _, name := range []string{"orders", "lines"} {
		tenant.ResultRegistrations[name] = resultRegistration{
			API: &apiconnection.ResultEndpoint{RecordsPath: "data." + name},
			Table: engine.Table{ID: name, Name: name, SourceID: "api", Kind: "apiResult",
				Fields: []engine.Field{{ID: "id", Alias: "编号", ColumnName: "id", Type: "integer"}, {ID: "city", Alias: "城市", ColumnName: "city", Type: "string"}}},
		}
	}
	return &request{tenant: tenant, ownerMode: true, account: session{user: "admin", platformAdmin: true}}
}

// TestAPIBaseBackfill 核对按物理结果去重，人工定义、同名定义和历史修订均保留。
// 管理员代为补建使用来源所有人的字段授权，重复测试和重新装载不会创建副本。
func TestAPIBaseBackfill(t *testing.T) {
	s, rq := &Server{}, apiBaseRequest()
	tenant := rq.tenant
	spec := assetSpec{Kind: "base", Parent: "orders", Name: "lines", Code: "custom", Fields: []assetField{{ID: "city", Name: "地区"}}}
	first, err := s.newBusinessAsset(rq, spec, "")
	if err != nil {
		t.Fatal(err)
	}
	current, err := s.newBusinessAsset(rq, spec, first.Table.ID)
	if err != nil {
		t.Fatal(err)
	}
	tenant.MemberGrants = map[string]map[string]grant{"author": {"lines": {Readable: []string{"id"}, Usable: []string{"id"}}}}
	for range 2 {
		if _, _, err := s.registerSourceDataset(rq, "api"); err != nil {
			t.Fatal(err)
		}
		if err := s.syncAPISourceDataset(rq, "api", false); err != nil {
			t.Fatal(err)
		}
	}
	if len(tenant.Datasets) != 3 || len(tenant.pendingAudit) != 1 || tenant.Datasets[first.Table.ID] != first ||
		!slices.Equal(tenant.apiBaseIDs(rq, "orders", rq.userDataGrants()), []string{current.Table.ID}) {
		t.Fatal("existing revisions changed or extra datasets created")
	}
	auto := tenant.apiBases("lines")[0]
	if auto.Owner != "author" || !auto.AutoBase || auto.Name == spec.Name || len(auto.Fields) != 1 || auto.Fields[0].ID != "id" || tenant.assetBinding(auto).Disabled {
		t.Fatal("incorrect automatic projection or owner")
	}
	raw, _ := json.Marshal(tenant)
	var restored tenantState
	if err := json.Unmarshal(raw, &restored); err != nil {
		t.Fatal(err)
	}
	rq.tenant = &restored
	if err := s.ensureSourceBases(rq, "api"); err != nil || len(restored.Datasets) != 3 || restored.assetBinding(restored.Datasets[auto.Table.ID]).Disabled {
		t.Fatal("unstable reload", err)
	}
	if err := s.addAPIRecords(rq, restored.Sources["api"], "$.data.lines", ""); err == nil || asProblem(err).Code != "DUPLICATE_CODE" {
		t.Fatal("accepted duplicate record path")
	}
}

// TestAPIBaseSkipUnavailable 对停用、IAM、空返回、待同步、授权已撤销的登记均不得建立可见的目录项。
func TestAPIBaseSkipUnavailable(t *testing.T) {
	for _, kind := range []string{"disabled", "iam", "empty", "pending", "revoked", "database"} {
		rq := apiBaseRequest()
		src, entry := rq.tenant.Sources["api"], rq.tenant.ResultRegistrations["orders"]
		switch kind {
		case "disabled":
			src.Disabled = true
		case "iam":
			src.API.AuthType = "haier_iam"
		case "empty":
			entry.Table.Fields = nil
		case "pending":
			entry.PendingRefresh = true
		case "database":
			entry.API = nil
		case "revoked":
			rq.tenant.MemberGrants = map[string]map[string]grant{"author": {"orders": {Revoked: true}}}
		}
		rq.tenant.Sources["api"], rq.tenant.ResultRegistrations["orders"] = src, entry
		if id, _ := (&Server{}).ensureAPIBase(rq, "orders"); id != "" || len(rq.tenant.Datasets) > 0 {
			t.Fatalf("%s became selectable", kind)
		}
	}
}

// TestAPIBaseAdditiveSync 验证旧定义可用，新列只扩展自动生成的最新修订，不能覆盖人工修改。
func TestAPIBaseAdditiveSync(t *testing.T) {
	s, rq := &Server{}, apiBaseRequest()
	tenant := rq.tenant
	id, err := s.ensureAPIBase(rq, "orders")
	if err != nil {
		t.Fatal(err)
	}
	first := tenant.Datasets[id]
	// 模拟同步器已经校验过的新列，单独核实目录的版本边界。
	extend := func(field string) {
		assets := tenant.compatibleAPIAssets(map[string]bool{"orders": true})
		entry := tenant.ResultRegistrations["orders"]
		entry.Table.Fields = append(entry.Table.Fields, engine.Field{ID: field, Alias: field, ColumnName: field, Type: "string"})
		tenant.ResultRegistrations["orders"] = entry
		if err := s.refreshAPIAssets(rq, assets); err != nil {
			t.Fatal(err)
		}
	}
	extend("region")
	ids := tenant.apiBaseIDs(rq, "orders", rq.userDataGrants())
	if len(ids) != 1 || ids[0] == id || len(first.Fields) != 2 || tenant.assetBinding(first).Disabled {
		t.Fatal("old reference changed")
	}
	current := tenant.Datasets[ids[0]]
	if current.Revision != 2 || current.Code != first.Code || len(current.Fields) != 3 {
		t.Fatal("new revision missing")
	}
	spec := current.assetSpec
	spec.Fields = []assetField{{ID: "city", Name: "人工别名"}}
	manual, err := s.newBusinessAsset(rq, spec, current.Table.ID)
	if err != nil {
		t.Fatal(err)
	}
	extend("status")
	if len(tenant.Datasets) != 3 || tenant.assetBinding(manual).Disabled || manual.Fields[0].Name != "人工别名" {
		t.Fatal("manual projection overwritten")
	}
}

// TestDatasetAPIInputFormats 过滤和统一参数使用相同格式，JSON 内的逗号和大整数保持原义。
func TestDatasetAPIInputFormats(t *testing.T) {
	tenant := apiInputParamsTenant()
	tenant.Sources = map[string]sourceRegistration{"src_daily": {ID: "src_daily", API: &apiconnection.Config{QueryInputFormats: map[string]string{"/area": "array", "/doc": "json"}}}}
	rq := &request{tenant: tenant}
	cfg := apiInputParamsConfig([]engine.DatasetAPIInputParam{{Input: "/area", ParameterIDs: []string{"param_area", "param_year"}}})
	cfg.Datasets[0].APIInputFilters = []engine.DatasetAPIInputFilter{
		{Input: "/area", Values: []engine.DatasetAPIInputValue{{Fixed: `["a,b","north"]`}}},
		{Input: "/doc", Values: []engine.DatasetAPIInputValue{{Fixed: `{"ids":[1,9007199254740993],"name":"a,b"}`}}},
	}
	resolved, err := (&Server{}).datasetQueryConfig(rq, cfg, "daily", map[string]any{"area": "south", "year": "2026"})
	if err != nil || !reflect.DeepEqual(resolved.APIInputValues["/area"], []any{"a,b", "north", "south", "2026"}) {
		t.Fatal("member boundaries lost", resolved.APIInputValues, err)
	}
	doc, _ := json.Marshal(resolved.APIInputValues["/doc"])
	if string(doc) != cfg.Datasets[0].APIInputFilters[1].Values[0].Fixed {
		t.Fatal("JSON changed", string(doc))
	}
	if err := tenant.checkAPIValue("src_daily", "/doc", "{broken", "/inputs"); err == nil {
		t.Fatal("invalid JSON accepted")
	}
	// 单元素数组与空数组的边界不能因合并过滤条件而丢失。
	cfg.Datasets[0].APIInputParams = nil
	for _, raw := range []string{`["a,b"]`, "[]"} {
		for i := range cfg.Datasets[0].APIInputFilters {
			cfg.Datasets[0].APIInputFilters[i].Values[0].Fixed = raw
		}
		result, err := (&Server{}).datasetQueryConfig(rq, cfg, "daily", nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{"/area", "/doc"} {
			got, _ := json.Marshal(result.APIInputValues[path])
			if string(got) != raw {
				t.Errorf("%s: got %s, want %s", path, got, raw)
			}
		}
	}
}

// TestAPIBaseRemoval 仅未被使用的自动结果能随来源移除；人工定义和下游引用继续阻止删除。
func TestAPIBaseRemoval(t *testing.T) {
	s, rq := &Server{}, apiBaseRequest()
	if err := s.ensureSourceBases(rq, "api"); err != nil {
		t.Fatal(err)
	}
	base := rq.tenant.apiBases("orders")[0]
	rq.tenant.Workflows = map[string]*dataFlow{"ref": {studioSpec: studioSpec{Code: "ref"}, Parents: []string{base.Table.ID}}}
	rq.detachUnusedAPIBases("orders")
	rq.detachUnusedAPIBases("lines")
	if len(rq.tenant.Datasets) != 1 || rq.tenant.Datasets[base.Table.ID] != base {
		t.Fatal("used default was removed or unused default blocked deletion")
	}
	base.AutoBase = false
	rq.tenant.Workflows = nil
	rq.detachUnusedAPIBases("orders")
	if len(rq.tenant.Datasets) != 1 {
		t.Fatal("removed a manual definition")
	}
}
