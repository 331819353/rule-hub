package dbconnection

import (
	"os"
	"slices"
	"strings"
)

// sharedPorts 限定三种业务来源及其固定端口，其他类型和端口一律拒绝。
var sharedPorts = map[string]int{"oracle": 1521, "mysql": 3306, "starrocks": 9030}

// systemSpaces 列出不得用作业务空间的系统库与系统 Schema。目标可能使用管理员账号，配置误填时须在连接前拒绝。
var systemSpaces = []string{"SYS", "SYSTEM", "INFORMATION_SCHEMA", "MYSQL", "PERFORMANCE_SCHEMA", "_STATISTICS_"}

// sharedTarget 描述部署配置指定的业务实例。space 是 MySQL、StarRocks 的库名或 Oracle 的 Schema。
type sharedTarget struct {
	host, user, space string
}

// configuredTarget 读取 RULEHUB_<类型>_HOST、_USER 和 _DATABASE（Oracle 为 _SCHEMA）。
// 三项须同时填写且不指向系统空间，否则视为未配置，只保留原有的共用实例。
func configuredTarget(kind string) (sharedTarget, bool) {
	prefix, space := "RULEHUB_"+strings.ToUpper(kind)+"_", "DATABASE"
	if kind == "oracle" {
		space = "SCHEMA"
	}
	t := sharedTarget{normalizeHost(os.Getenv(prefix + "HOST")), os.Getenv(prefix + "USER"), os.Getenv(prefix + space)}
	name := t.space
	if kind == "oracle" {
		t.space = oracleSchemaIdentifier(t.space)
		name = strings.Trim(t.space, `"`)
	}
	ok := sharedPorts[kind] != 0 && t.host != "" && ValidIdentifier(t.user) && ValidIdentifier(name) &&
		!slices.Contains(systemSpaces, strings.ToUpper(name))
	return t, ok
}

// SharedBusinessTarget 在连接测试和所有结果查询之前核对业务实例。
// PostgreSQL 仅供应用配置使用。业务数据只允许来自原有的三个共用实例，或部署配置为该类型指定的一个实例。
// 后者的主机、账号和业务空间必须全部相符，Oracle 须显式选择 Schema，避免管理员账号落到自己的 Schema。
func SharedBusinessTarget(c Config) bool {
	port := sharedPorts[c.ConnectorType]
	if port == 0 || c.Port != port || c.ConnectorType == "oracle" && !strings.EqualFold(c.Database, "FREEPDB1") {
		return false
	}
	local := c.Host == "127.0.0.1" || c.Host == "mock-"+c.ConnectorType
	t, configured := configuredTarget(c.ConnectorType)
	configured = configured && c.Host == t.host
	if c.ConnectorType == "oracle" {
		schema := oracleSchemaIdentifier(c.Schema)
		return local && strings.EqualFold(c.Username, "MOCK_APP") && (c.Schema == "" || schema == `"MOCK_APP"`) ||
			configured && strings.EqualFold(c.Username, t.user) && schema == t.space
	}
	return local && c.Username == "mock_app" && c.Database == "mock_data" ||
		configured && c.Username == t.user && c.Database == t.space
}

// SharedSchema 核对登记表所属的库或 Schema，只接受原有共用空间或部署配置的业务空间。
// 这里不验证连接归属，读取时仍按当前连接的空间重新核对表定义。
func SharedSchema(kind, schema string) bool {
	t, configured := configuredTarget(kind)
	switch kind {
	case "oracle":
		return schema == "MOCK_APP" || configured && `"`+schema+`"` == t.space
	case "mysql", "starrocks":
		return schema == "mock_data" || configured && schema == t.space
	}
	return false
}
