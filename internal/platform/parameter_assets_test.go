package platform

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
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
	const create = `{"code":"business_date","name":"业务日期","description":"统计日期","type":"date"}`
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
	if asset.ID == "" || asset.Code != "business_date" || asset.Type != "date" || tenant.ParameterAssets[asset.ID] != asset {
		t.Fatalf("unexpected persisted asset: %+v", asset)
	}
	if _, _, err := call("owner", http.MethodPost, create); err == nil || asProblem(err).Status != http.StatusConflict {
		t.Fatalf("duplicate create = %v, want conflict", err)
	}
	const rename = `{"name":"经营日期","description":"经营统计日期"}`
	if _, _, err := call("member", http.MethodPut, rename, asset.ID); err == nil || asProblem(err).Status != http.StatusForbidden {
		t.Fatalf("member update = %v, want forbidden", err)
	}
	if _, _, err := call("owner", http.MethodPut, `{"name":"经营日期","type":"integer"}`, asset.ID); err == nil || asProblem(err).Status != http.StatusBadRequest {
		t.Fatalf("update of immutable type = %v, want bad request", err)
	}
	result, status, err = call("owner", http.MethodPut, rename, asset.ID)
	if err != nil || status != http.StatusOK {
		t.Fatalf("update = %v, %d, %v", result, status, err)
	}
	want := asset
	want.Name, want.Description = "经营日期", "经营统计日期"
	if result != want || tenant.ParameterAssets[asset.ID] != want || len(tenant.pendingAudit) != 2 {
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
	if reloaded.ParameterAssets[asset.ID] != want {
		t.Fatalf("asset after tenant JSON round-trip = %+v", reloaded.ParameterAssets[asset.ID])
	}
	result, status, err = call("member", http.MethodGet, "")
	if err != nil || status != http.StatusOK {
		t.Fatalf("list = %v, %d, %v", result, status, err)
	}
	items := result.(body)["items"].([]parameterAsset)
	if len(items) != 1 || items[0] != want {
		t.Fatalf("listed assets = %+v", items)
	}
}
