package dbconnection

import "strings"

// SharedBusinessTarget 在连接测试和所有结果查询之前核对本机共用实例。
// PostgreSQL 仅供应用配置使用，业务数据只允许来自下列三个现有实例。
func SharedBusinessTarget(c Config) bool {
	if c.Host != "127.0.0.1" && c.Host != "mock-"+c.ConnectorType {
		return false
	}
	switch c.ConnectorType {
	case "oracle":
		return c.Port == 1521 && strings.EqualFold(c.Database, "FREEPDB1") && strings.EqualFold(c.Username, "MOCK_APP") &&
			(c.Schema == "" || oracleSchemaIdentifier(c.Schema) == `"MOCK_APP"`)
	case "mysql", "starrocks":
		return c.Username == "mock_app" && c.Database == "mock_data" &&
			(c.ConnectorType == "mysql" && c.Port == 3306 || c.ConnectorType == "starrocks" && c.Port == 9030)
	}
	return false
}
