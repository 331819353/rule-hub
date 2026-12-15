package dbconnection

import "testing"

// TestSharedBusinessTargets 确认三种来源的宿主与容器地址都受端口、账号和库名约束，测试不发起连接。
func TestSharedBusinessTargets(t *testing.T) {
	for _, c := range []Config{
		{ConnectorType: "oracle", Host: "mock-oracle", Port: 1521, Username: "MOCK_APP", Database: "FREEPDB1"},
		{ConnectorType: "mysql", Host: "mock-mysql", Port: 3306, Username: "mock_app", Database: "mock_data"},
		{ConnectorType: "starrocks", Host: "mock-starrocks", Port: 9030, Username: "mock_app", Database: "mock_data"},
	} {
		if _, err := NewResultTarget(c); err != nil {
			t.Fatal(c, err)
		}
		c.Host = "127.0.0.1"
		if !SharedBusinessTarget(c) {
			t.Fatal(c)
		}
		c.Port++
		if _, err := NewResultTarget(c); err == nil {
			t.Fatal("unexpected port")
		}
		c.Port--
		c.Host = "postgres"
		if SharedBusinessTarget(c) {
			t.Fatal("unapproved host")
		}
	}
}
