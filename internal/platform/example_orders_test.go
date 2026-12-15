package platform

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestRetiredDataPaths 校验旧样例和内嵌重算接口在本机也不能返回数据或启动执行。
func TestRetiredDataPaths(t *testing.T) {
	for _, path := range []string{exampleOrdersPath, exampleOrdersPath + "?region=east", mcpRecomputePath, mcpArbitrationPath} {
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			request := httptest.NewRequest(method, "http://127.0.0.1"+path, nil)
			response := httptest.NewRecorder()
			new(Server).ServeHTTP(response, request)
			if response.Code != http.StatusNotFound {
				t.Fatalf("%s %s returned %d", method, path, response.Code)
			}
		}
	}
}
