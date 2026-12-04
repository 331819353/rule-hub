package platform

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestParameterAssetLifecycle(t *testing.T) {
	server := &Server{}
	tenant := newTenant("tenant_a", "测试工作区", "temporary", "owner", nil)
	tenant.Members["member"] = "user"
	call := func(user, method, payload string, parts ...string) (any, int, error) {
		r := httptest.NewRequest(method, "/", strings.NewReader(payload))
		r.Header.Set("Content-Type", "application/json")
		return server.tenantRequest(&request{w: httptest.NewRecorder(), r: r, account: session{user: user}, tenant: &tenant},
			append([]string{"parameter-assets"}, parts...))
	}
	const create = `{"code":"business_date","name":"业务日期","description":"统计日期","type":"date","default":"2026-12-04"}`
	result, status, err := call("member", http.MethodGet, "")
	if err != nil || status != http.StatusOK || len(result.(body)["items"].([]parameterAsset)) != 0 {
		t.Fatalf("member listing of empty catalog = %v, %d, %v", result, status, err)
	}
	if _, _, err := call("member", http.MethodPost, create); err == nil || asProblem(err).Status != http.StatusForbidden {
		t.Fatalf("member create = %v, want forbidden", err)
	}
	result, status, err = call("owner", http.MethodPost, create)
	if err != nil || status != http.StatusCreated {
		t.Fatalf("create = %v, %d, %v", result, status, err)
	}
	asset := result.(parameterAsset)
	if asset.ID == "" || asset.Code != "business_date" || asset.Type != "date" || string(asset.Default) != `"2026-12-04"` ||
		!reflect.DeepEqual(tenant.ParameterAssets[asset.ID], asset) {
		t.Fatalf("unexpected persisted asset: %+v", asset)
	}
	if _, _, err := call("owner", http.MethodPost, create); err == nil || asProblem(err).Status != http.StatusConflict {
		t.Fatalf("duplicate create = %v, want conflict", err)
	}
	const rename = `{"name":"经营日期","description":"经营统计日期"}`
	if _, _, err := call("member", http.MethodPut, rename, asset.ID); err == nil || asProblem(err).Status != http.StatusForbidden {
		t.Fatalf("member update = %v, want forbidden", err)
	}
	if _, _, err := call("owner", http.MethodPut, `{"name":"经营日期","type":"multiline"}`, asset.ID); err == nil || asProblem(err).Status != http.StatusBadRequest {
		t.Fatalf("update to unknown type = %v, want bad request", err)
	}
	if _, _, err := call("owner", http.MethodPut, `{"name":"经营日期","type":"integer","shape":"range"}`, asset.ID); err == nil ||
		asProblem(err).Field != "/default" {
		t.Fatalf("incompatible retained default = %v, want validation failure", err)
	}
	if _, _, err := call("owner", http.MethodPut, `{"name":"经营日期","type":"integer","shape":"range","default":{"min":0,"max":10}}`, asset.ID); err != nil {
		t.Fatalf("range update on integer = %v", err)
	}
	if _, _, err := call("owner", http.MethodPut, `{"name":"经营日期","type":"string","shape":"range"}`, asset.ID); err == nil || asProblem(err).Status != http.StatusBadRequest {
		t.Fatalf("range update on string = %v, want bad request", err)
	}
	if _, _, err := call("owner", http.MethodPut, `{"name":"经营日期","type":"date","shape":"scalar","default":null}`, asset.ID); err != nil {
		t.Fatalf("restore scalar date = %v", err)
	}
	result, status, err = call("owner", http.MethodPut, rename, asset.ID)
	if err != nil || status != http.StatusOK {
		t.Fatalf("update = %v, %d, %v", result, status, err)
	}
	want := asset
	want.Name, want.Description = "经营日期", "经营统计日期"
	want.Default = nil
	// create + the three successful updates above
	if !reflect.DeepEqual(result, want) || !reflect.DeepEqual(tenant.ParameterAssets[asset.ID], want) || len(tenant.pendingAudit) != 4 {
		t.Fatalf("updated asset = %+v, audit = %+v", result, tenant.pendingAudit)
	}
	encoded, err := json.Marshal(tenant)
	if err != nil {
		t.Fatal(err)
	}
	var reloaded tenantState
	if err := json.Unmarshal(encoded, &reloaded); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(reloaded.ParameterAssets[asset.ID], want) {
		t.Fatalf("asset after tenant JSON round-trip = %+v", reloaded.ParameterAssets[asset.ID])
	}
	result, status, err = call("member", http.MethodGet, "")
	if err != nil || status != http.StatusOK {
		t.Fatalf("list = %v, %d, %v", result, status, err)
	}
	items := result.(body)["items"].([]parameterAsset)
	if len(items) != 1 || !reflect.DeepEqual(items[0], want) {
		t.Fatalf("listed assets = %+v", items)
	}
}

func TestParameterAssetCodeAndTypeAreEditable(t *testing.T) {
	server := &Server{}
	tenant := newTenant("tenant_a", "测试工作区", "temporary", "owner", nil)
	call := func(method, payload string, parts ...string) (any, int, error) {
		r := httptest.NewRequest(method, "/", strings.NewReader(payload))
		r.Header.Set("Content-Type", "application/json")
		return server.tenantRequest(&request{w: httptest.NewRecorder(), r: r, account: session{user: "owner"}, tenant: &tenant},
			append([]string{"parameter-assets"}, parts...))
	}
	first, _, err := call(http.MethodPost, `{"code":"region","name":"区域","type":"string"}`)
	if err != nil {
		t.Fatal(err)
	}
	second, _, err := call(http.MethodPost, `{"code":"channel","name":"渠道","type":"string"}`)
	if err != nil {
		t.Fatal(err)
	}
	firstID, secondID := first.(parameterAsset).ID, second.(parameterAsset).ID
	if _, _, err := call(http.MethodPut, `{"code":"channel","name":"区域"}`, firstID); err == nil || asProblem(err).Status != http.StatusConflict {
		t.Fatalf("code collision = %v, want conflict", err)
	}
	result, status, err := call(http.MethodPut, `{"code":"sales_region","name":"区域","type":"integer"}`, firstID)
	if err != nil || status != http.StatusOK {
		t.Fatalf("edit code and type = %v, %d, %v", result, status, err)
	}
	updated := result.(parameterAsset)
	if updated.ID != firstID || updated.Code != "sales_region" || updated.Type != "integer" {
		t.Fatalf("updated asset = %+v", updated)
	}
	if tenant.ParameterAssets[secondID].Code != "channel" {
		t.Fatalf("unrelated parameter changed: %+v", tenant.ParameterAssets[secondID])
	}
	if _, _, err := call(http.MethodPut, `{"code":"1bad code","name":"区域"}`, firstID); err == nil || asProblem(err).Status != http.StatusBadRequest {
		t.Fatalf("invalid code = %v, want bad request", err)
	}
}

func TestParameterAssetDeleteBlockedByReferences(t *testing.T) {
	server := &Server{}
	tenant := newTenant("tenant_a", "测试工作区", "temporary", "owner", nil)
	call := func(method, payload string, parts ...string) (any, int, error) {
		r := httptest.NewRequest(method, "/", strings.NewReader(payload))
		r.Header.Set("Content-Type", "application/json")
		return server.tenantRequest(&request{w: httptest.NewRecorder(), r: r, account: session{user: "owner"}, tenant: &tenant},
			append([]string{"parameter-assets"}, parts...))
	}
	used, _, err := call(http.MethodPost, `{"code":"used","name":"在用","type":"string"}`)
	if err != nil {
		t.Fatal(err)
	}
	unused, _, err := call(http.MethodPost, `{"code":"unused","name":"闲置","type":"string"}`)
	if err != nil {
		t.Fatal(err)
	}
	usedID, unusedID := used.(parameterAsset).ID, unused.(parameterAsset).ID

	tenant.Resources["scenes"] = map[string]*object{"scene_a": {
		Code:   "scene_a",
		Config: json.RawMessage(`{"unifiedParameterBindings":[{"parameterId":"` + usedID + `","bindings":[]}]}`),
	}}
	result, status, err := call(http.MethodDelete, "", usedID)
	if err == nil || status == http.StatusOK {
		t.Fatalf("delete of referenced parameter = %v, %d, want conflict", result, status)
	}
	problem := asProblem(err)
	if problem.Status != http.StatusConflict || problem.Code != "DEPENDENCY_CONFLICT" {
		t.Fatalf("delete problem = %+v", problem)
	}
	if _, ok := tenant.ParameterAssets[usedID]; !ok {
		t.Fatal("referenced parameter was removed")
	}

	if _, status, err := call(http.MethodDelete, "", unusedID); err != nil || status != http.StatusOK {
		t.Fatalf("delete of unreferenced parameter = %d, %v", status, err)
	}
	if _, ok := tenant.ParameterAssets[unusedID]; ok {
		t.Fatal("unreferenced parameter still stored")
	}

	// Releasing the reference makes the same parameter deletable.
	delete(tenant.Resources["scenes"], "scene_a")
	if _, status, err := call(http.MethodDelete, "", usedID); err != nil || status != http.StatusOK {
		t.Fatalf("delete after releasing reference = %d, %v", status, err)
	}
	if _, ok := tenant.ParameterAssets[usedID]; ok {
		t.Fatal("parameter survived deletion after its reference was released")
	}
}

func TestParameterAssetDeleteBlockedByUnparsedSceneConfig(t *testing.T) {
	// A unit saved by a newer build can carry fields this build rejects. The
	// reference must still be found, otherwise an in-use parameter would be
	// deleted and the published unit would lose its input.
	server := &Server{}
	tenant := newTenant("tenant_a", "测试工作区", "temporary", "owner", nil)
	call := func(method, payload string, parts ...string) (any, int, error) {
		r := httptest.NewRequest(method, "/", strings.NewReader(payload))
		r.Header.Set("Content-Type", "application/json")
		return server.tenantRequest(&request{w: httptest.NewRecorder(), r: r, account: session{user: "owner"}, tenant: &tenant},
			append([]string{"parameter-assets"}, parts...))
	}
	created, _, err := call(http.MethodPost, `{"code":"region","name":"区域","type":"string"}`)
	if err != nil {
		t.Fatal(err)
	}
	id := created.(parameterAsset).ID
	tenant.Resources["scenes"] = map[string]*object{"scene_a": {
		Code:   "scene_a",
		Config: json.RawMessage(`{"unifiedParameterBindings":[{"parameterId":"` + id + `"}],"futureField":true}`),
	}}
	if _, status, err := call(http.MethodDelete, "", id); err == nil || status == http.StatusOK {
		t.Fatalf("delete = %d, %v, want conflict", status, err)
	}
	if _, ok := tenant.ParameterAssets[id]; !ok {
		t.Fatal("parameter referenced by an unparsable unit was deleted")
	}
}
