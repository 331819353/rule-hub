package apiconnection

import "testing"

// TestParseBaseURLAllowsContainerHostGateway 验证容器宿主机网关可使用 HTTP，其他非环回地址仍须 HTTPS。
func TestParseBaseURLAllowsContainerHostGateway(t *testing.T) {
	for _, value := range []string{
		"http://host.containers.internal:8000/api/v1/products",
		"http://host.docker.internal:8000/api/v1/products",
		"http://127.0.0.1:8000/api/v1/products",
	} {
		if _, err := parseBaseURL(value); err != nil {
			t.Fatalf("%s: %v", value, err)
		}
	}
	for _, value := range []string{
		"http://192.168.127.254:8000/api/v1/products",
		"http://example.com/api",
		"http://host.containers.internal.example.com/api",
	} {
		if _, err := parseBaseURL(value); err == nil {
			t.Fatalf("%s should require HTTPS", value)
		}
	}
}
