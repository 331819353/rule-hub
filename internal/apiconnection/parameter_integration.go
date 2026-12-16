//go:build rulehub_integration

package apiconnection

import "net/http"

// NewParameterTestClient 仅在显式集成测试构建中替换末端传输。保留正式 URL、分页、重试、解析与响应完整性检查。
// 唯一允许的地址属于保留的无效域名，进程内传输只读取已核验的共享 PostgreSQL，不监听端口。
func NewParameterTestClient(transport http.RoundTripper) (*Tester, error) {
	client, err := NewRestrictedTester(false, "https://parameters.example.invalid/v1")
	if err != nil {
		return nil, err
	}
	client.client.Transport = transport
	return client, nil
}
