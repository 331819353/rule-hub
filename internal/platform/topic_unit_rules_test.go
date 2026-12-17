package platform

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestTopicUnitRuleAvailabilityRefresh 验证启停分析单元时，即使版本号未变，
// 主题页也能通过发布状态修订感知候选列表的变化。
func TestTopicUnitRuleAvailabilityRefresh(t *testing.T) {
	n := 1
	unit := &object{Code: "cost", Config: json.RawMessage(`{"name":"费用"}`), CurrentVersion: &n}
	tenant := &tenantState{Members: map[string]string{"admin": "tenant_admin"}, Resources: map[string]map[string]*object{
		"scenes": {unit.Code: unit},
	}}
	rq := &request{tenant: tenant, account: session{user: "admin"}, r: httptest.NewRequest(http.MethodPost, "/", nil)}
	for kind, item := range map[string]*object{"scenes": unit} {
		item.Versions = map[int]*version{n: {Version: n, Config: item.Config}}
		for _, action := range []string{"disable", "enable"} {
			before := tenant.ReleaseRevision
			_, status, err := (&Server{}).resources(rq, []string{kind, item.Code, action})
			if err != nil || status != http.StatusOK || item.Disabled != (action == "disable") || tenant.ReleaseRevision != before+1 {
				t.Fatalf("%s %s: status %d, revision %d, error %v", kind, action, status, tenant.ReleaseRevision, err)
			}
		}
	}
}
