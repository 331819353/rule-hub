package dbconnection

import (
	"os"
	"slices"
	"strings"
)

// sharedPorts 列出三种业务来源，以及共用实例使用的端口。端口只用于识别共用实例，不限制其他连接。
var sharedPorts = map[string]int{"oracle": 1521, "mysql": 3306, "starrocks": 9030}

// systemSpaces 列出系统库与系统 Schema。部署配置误填时该项不生效，SQL 数据集也不能读取其中的表。
var systemSpaces = []string{"SYS", "SYSTEM", "INFORMATION_SCHEMA", "MYSQL", "PERFORMANCE_SCHEMA", "_STATISTICS_"}

// sharedTarget 描述部署配置指定的业务实例。space 是 MySQL、StarRocks 的库名或 Oracle 的 Schema。
type sharedTarget struct {
	host, user, space string
}

// configuredTarget 读取 RULEHUB_<类型>_HOST、_USER 和 _DATABASE（Oracle 为 _SCHEMA）。
// 三项须同时填写且不指向系统空间，否则视为未配置，该实例按普通远程地址连接。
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

// trustedInstance 识别可使用专用传输设置的实例：原有的三个共用实例，或部署配置为该类型指定的一个实例。
// 结果只决定 StarRocks 免 TLS 与 MySQL 证书指纹核对是否适用，不限制可以连接的地址、账号、库或服务名。
// 其他远程地址照常连接，并校验服务器证书与主机名。
func trustedInstance(c Config) bool {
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

// BusinessConnector 判断该类型能否作为业务数据源。PostgreSQL 仅供平台自身存储使用。
// 这里只核对类型，业务数据源的地址由有管理权限的用户填写，不设部署白名单。
func BusinessConnector(kind string) bool { return sharedPorts[kind] != 0 }

// OwnsSchema 判断登记表是否位于连接的当前空间。试点模板用不带 Schema 的表名查询，
// 登记的 Schema 与会话当前 Schema 不同时会读到另一张同名表，必须拒绝。
func (c Config) OwnsSchema(schema string) bool {
	if c.ConnectorType != "oracle" {
		return schema != "" && schema == c.Database
	}
	current := c.Schema
	if current == "" {
		current = c.Username
	}
	return schema != "" && oracleSchemaIdentifier(current) == `"`+schema+`"`
}
