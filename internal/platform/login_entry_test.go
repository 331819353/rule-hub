package platform

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"rulehub/internal/haieriam"
)

// TestSessionLoginEntry 覆盖无会话和登录过期两类入口。测试与正式构建分别运行，确保 IAM 优先且其他接口不携带入口提示。
func TestSessionLoginEntry(t *testing.T) {
	for _, tc := range []struct {
		method, path string
		iam          *haieriam.Client
		local        bool
	}{
		{http.MethodGet, "/session", nil, fixtureLoginEnabled},
		{http.MethodGet, "/session", &haieriam.Client{}, false},
		{http.MethodPost, "/session", nil, false},
		{http.MethodGet, "/users", nil, false},
	} {
		s := &Server{haierIAM: tc.iam}
		r := httptest.NewRequest(tc.method, adminPath+tc.path, nil)
		for _, msg := range []string{"请先登录", "会话已失效"} {
			p := s.signInRequired(r, msg)
			if p.Status != 401 || p.Code != "UNAUTHENTICATED" || p.Message != msg ||
				(p.Details["localLogin"] == true) != tc.local || !tc.local && p.Details != nil {
				t.Fatalf("%s %s (IAM=%t): %#v", tc.method, tc.path, tc.iam != nil, p)
			}
		}
	}
}
