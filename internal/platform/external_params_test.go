package platform

import (
	"testing"

	"rulehub/internal/apiconnection"
)

// TestCheckExternalExcluded 检查对外参数移除项：数据表可移除已选字段并按字段顺序归一，
// 不能移除未选字段；接口数据集不能移除任何入参。
func TestCheckExternalExcluded(t *testing.T) {
	spec := assetSpec{Fields: []assetField{{ID: "a"}, {ID: "b"}, {ID: "c"}}, ExternalExcluded: []string{"c", "a", "c"}}
	if err := checkExternalExcluded(&spec, registeredTable{}); err != nil {
		t.Fatal(err)
	}
	if len(spec.ExternalExcluded) != 2 || spec.ExternalExcluded[0] != "a" || spec.ExternalExcluded[1] != "c" {
		t.Fatalf("removals must be deduplicated in field order, got %v", spec.ExternalExcluded)
	}
	spec.ExternalExcluded = []string{"x"}
	if checkExternalExcluded(&spec, registeredTable{}) == nil {
		t.Fatal("an unselected field cannot be removed")
	}
	api := registeredTable{Registration: &resultRegistration{API: &apiconnection.ResultEndpoint{}}}
	spec.ExternalExcluded = []string{"a"}
	if checkExternalExcluded(&spec, api) == nil {
		t.Fatal("API inputs cannot be removed")
	}
	spec.ExternalExcluded = []string{}
	if checkExternalExcluded(&spec, api) != nil || spec.ExternalExcluded != nil {
		t.Fatal("an empty list is always accepted and normalised to nil")
	}
}
