package platform

import (
	"encoding/json"
	"testing"

	"rulehub/internal/engine"
)

// TestReleaseAssets 核对发行版列出的数据集与算子：直接使用的与上游数据集、自订算子版本、内置算子名称，
// 以及数据集定义变化或被删除后不再可用，而改名不受影响。
func TestReleaseAssets(t *testing.T) {
	tenant := newTenant("workspace", "工作区", "formal", "owner", nil)
	asset := func(id, code, parent string, revision int) *businessAsset {
		return &businessAsset{assetSpec: assetSpec{Code: code, Name: code + "名称", Kind: "base", Parent: parent}, Table: engine.Table{ID: id, Name: code}, Revision: revision, Parents: []string{parent}}
	}
	tenant.Datasets = map[string]*businessAsset{"tbl_base": asset("tbl_base", "orders", "raw", 2), "tbl_new": asset("tbl_new", "orders", "raw", 3), "tbl_paid": asset("tbl_paid", "paid", "tbl_base", 1)}
	unit := &object{Code: "stock", Versions: map[int]*version{1: {Version: 1, Config: json.RawMessage(`{"name":"库存","datasets":[{"datasetId":"d","sourceId":"src","tableId":"tbl_paid"}]}`)}}}
	measure := engine.Measure{Label: "合计", Formula: "value", Left: engine.MeasureInput{Dataset: "d", Op: "count"}, Steps: []engine.OperatorStep{
		{Op: "custom", Custom: &engine.CustomOperator{Code: "top_sales", Name: "销售前列", Version: 4, Steps: []engine.OperatorStep{{Op: "sort", Order: "desc"}, {Op: "limit", N: 3}}}}, {Op: "sort", Order: "asc"}}}
	raw, _ := json.Marshal(executionPackage{Measures: []engine.Measure{measure}})
	unit.Chains = map[int]*operatorChain{1: {Version: 1, UnitVersion: 1, Package: raw}}
	tenant.Resources["scenes"] = map[string]*object{"stock": unit}
	s, rq := &Server{}, &request{tenant: &tenant}
	assets := s.releaseAssets(rq, []releaseUnit{{Code: "stock", Version: 1, Chain: 1}, {Code: "stock", Version: 1, Chain: 1}})
	if len(assets) != 4 || assets[0].Code != "paid" || assets[0].Upstream || assets[1].Code != "orders" || assets[1].Version != 2 || !assets[1].Upstream {
		t.Fatalf("%+v", assets)
	}
	if assets[2].Name != "销售前列" || assets[2].Version != 4 || !assets[2].Composite || assets[3].Version != 0 || assets[3].Name != "计数、排序" {
		t.Fatalf("%+v", assets)
	}
	if latest := withLatest(&tenant, assets); latest[1].Latest != 3 || latest[0].Latest != 0 || assets[1].Latest != 0 {
		t.Fatalf("%+v", latest)
	}

	release := &version{Version: 1, Manifest: &releaseManifest{Assets: assets}}
	usable := func() bool { return (&request{tenant: &tenant}).useReleaseManifest(release) == nil }
	tenant.Datasets["tbl_base"].Name, tenant.Datasets["tbl_base"].Description = "订单", "说明"
	if !usable() {
		t.Fatal("renaming a dataset must not break a release")
	}
	tenant.Datasets["tbl_base"].Filter = &engine.Condition{FieldID: "id", Operator: "gt", Value: 1}
	if usable() {
		t.Fatal("a changed dataset definition must be rejected")
	}
	tenant.Datasets["tbl_base"].Filter = nil
	delete(tenant.Datasets, "tbl_paid")
	if usable() {
		t.Fatal("a missing dataset revision must be rejected")
	}
}
