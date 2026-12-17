package platform

import (
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// TestRenameAssetAndReferenceByName 就地修改业务资料同步全部修订与下级取数逻辑，拒绝重名与空提交；
// 算子 datasource(...) 可用编码或名称引用，编码优先。
func TestRenameAssetAndReferenceByName(t *testing.T) {
	asset := func(id, code, name, parent string, rev int) *businessAsset {
		return &businessAsset{assetSpec: assetSpec{Code: code, Name: name, Parent: parent}, Table: engine.Table{ID: id, Name: name}, Owner: "admin", Revision: rev}
	}
	tenant := &tenantState{Datasets: map[string]*businessAsset{
		"t1": asset("t1", "ds_sales", "销售", "raw", 1),
		"t2": asset("t2", "ds_sales", "销售", "raw", 2),
		"t3": asset("t3", "ds_store", "门店", "raw2", 1),
		"t4": asset("t4", "ds_sales_f", "销售 · 筛选", "t2", 1),
	}}
	tenant.Datasets["t4"].Chain = chainCallText("datasource", "销售") + `.where("x")`
	rq := &request{tenant: tenant, ownerMode: true, account: session{user: "admin", platformAdmin: true}}
	if err := tenant.updateAssetProfile(rq, "t2", assetProfile{Name: ptr("门店")}); err == nil {
		t.Fatal("duplicate name accepted")
	}
	if err := tenant.updateAssetProfile(rq, "t2", assetProfile{Name: ptr("  ")}); err == nil {
		t.Fatal("blank name accepted")
	}
	if err := tenant.updateAssetProfile(rq, "t2", assetProfile{Name: ptr("销售明细"), Tags: ptr(" 新标签 ")}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"t1", "t2"} {
		if a := tenant.Datasets[id]; a.Name != "销售明细" || a.Table.Name != "销售明细" || a.Tags != "新标签" {
			t.Fatalf("revision %s not renamed: %+v", id, a.assetSpec)
		}
	}
	if tenant.Datasets["t3"].Tags != "" {
		t.Fatal("other dataset changed")
	}
	if err := tenant.updateAssetProfile(rq, "t2", assetProfile{}); err == nil {
		t.Fatal("empty update accepted")
	}
	if !strings.HasPrefix(tenant.Datasets["t4"].Chain, `datasource("销售明细")`) {
		t.Fatal("child chain not updated:", tenant.Datasets["t4"].Chain)
	}
	d := chainDictionary{Datasets: map[string]string{"t2": "ds_sales", "t3": "ds_store"}, DatasetNames: map[string]string{"t2": "销售明细", "t3": "ds_sales"}}
	for ref, want := range map[string]string{"ds_sales": "t2", "销售明细": "t2", "t3": "t3"} {
		if got, err := d.datasetID(ref); err != nil || got != want {
			t.Fatalf("%s resolved to %s, %v", ref, got, err)
		}
	}
	if _, err := d.datasetID("不存在"); err == nil {
		t.Fatal("unknown dataset accepted")
	}
}

// ptr 返回字符串指针，便于构造只修改部分项的请求。
func ptr(s string) *string { return &s }
