package dbconnection

import (
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// TestBusinessAddressUnrestricted 防止部署白名单被重新加入：任意主机、端口、服务名、账号和空间都能建立查询目标，
// 也能编译下推汇总。未识别的远程实例必须校验 TLS，专用传输设置只留给共用实例。测试不发起连接。
func TestBusinessAddressUnrestricted(t *testing.T) {
	for _, kind := range []string{"oracle", "mysql", "starrocks"} {
		c := Config{ConnectorType: kind, Host: "scan.db.example.invalid", Port: 15210, Username: "DM_READER", Database: "edwsrv"}
		if _, err := NewResultTarget(c); err != nil {
			t.Fatal(kind, err)
		}
		if trustedInstance(c) {
			t.Fatal("remote address treated as a shared instance", kind)
		}
		if kind != "oracle" {
			if options := mysqlOptions(c, "fixture"); options.TLS == nil || options.TLS.InsecureSkipVerify || options.TLS.ServerName != c.Host {
				t.Fatal("remote address must verify the server certificate", kind)
			}
		}
		r := ResultTable{Relation: Relation{Schema: "DW", Table: "SALES"}}
		table := engine.Table{Fields: []engine.Field{{ID: "a", ColumnName: "AMT"}}}
		if _, _, err := CompileAggregation(kind, r, table, engine.MeasureInput{Field: "a", Op: "sum"}); err != nil {
			t.Fatal("aggregation rejected", kind, err)
		}
	}
	if _, err := NewResultTarget(Config{ConnectorType: "postgresql", Host: "db.example.invalid", Port: 5432, Username: "app", Database: "app"}); err == nil {
		t.Fatal("platform database type accepted as a business source")
	}
}

// TestOwnsSchema 确认试点模板只读取会话当前空间中的表。
func TestOwnsSchema(t *testing.T) {
	for _, tc := range []struct {
		c      Config
		schema string
		want   bool
	}{
		{Config{ConnectorType: "oracle", Username: "reader"}, "READER", true},
		{Config{ConnectorType: "oracle", Username: "reader", Schema: "dw"}, "DW", true},
		{Config{ConnectorType: "oracle", Username: "reader", Schema: "dw"}, "READER", false},
		{Config{ConnectorType: "oracle", Username: "reader"}, "", false},
		{Config{ConnectorType: "mysql", Database: "sales"}, "sales", true},
		{Config{ConnectorType: "mysql", Database: "sales"}, "other", false},
	} {
		if tc.c.OwnsSchema(tc.schema) != tc.want {
			t.Fatal(tc)
		}
	}
}

// TestSharedInstances 确认共用实例的专用传输设置受端口、账号和库名约束，测试不发起连接。
func TestSharedInstances(t *testing.T) {
	for _, c := range []Config{
		{ConnectorType: "oracle", Host: "mock-oracle", Port: 1521, Username: "MOCK_APP", Database: "FREEPDB1"},
		{ConnectorType: "mysql", Host: "mock-mysql", Port: 3306, Username: "mock_app", Database: "mock_data"},
		{ConnectorType: "starrocks", Host: "mock-starrocks", Port: 9030, Username: "mock_app", Database: "mock_data"},
	} {
		if !trustedInstance(c) {
			t.Fatal(c)
		}
		c.Port++
		if trustedInstance(c) {
			t.Fatal("unexpected port")
		}
		c.Port--
		c.Host = "postgres"
		if trustedInstance(c) {
			t.Fatal("unexpected host")
		}
	}
}

// sharedTestConfig 返回集成测试使用的实例。部署配置指定了目标时使用该目标，否则沿用原有共用实例。
func sharedTestConfig(kind string) Config {
	cfg := Config{ConnectorType: kind, Host: "mock-" + kind, Port: sharedPorts[kind], Database: "mock_data", Username: "mock_app"}
	if kind == "oracle" {
		cfg.Database, cfg.Username, cfg.OracleProtocol = "FREEPDB1", "MOCK_APP", "tcp"
	}
	if target, ok := configuredTarget(kind); ok {
		cfg.Host, cfg.Username = target.host, target.user
		if kind == "oracle" {
			cfg.Schema = target.space
		} else {
			cfg.Database = target.space
		}
	}
	return cfg
}

// TestConfiguredInstances 确认只有主机、账号和业务空间与部署配置完全相符时才使用专用传输设置，
// 配置不完整或指向系统空间时不生效。测试不发起连接。
func TestConfiguredInstances(t *testing.T) {
	for _, tc := range []struct {
		kind, user, space, system string
		port                      int
	}{
		{"oracle", "SYSTEM", "P_DEMO__TEST", "SYSTEM", 1521},
		{"mysql", "root", "p_demo__test", "mysql", 3306},
		{"starrocks", "root", "p_demo__test", "information_schema", 9030},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			prefix, key := "RULEHUB_"+strings.ToUpper(tc.kind)+"_", "DATABASE"
			valid := Config{ConnectorType: tc.kind, Host: "192.0.2.10", Port: tc.port, Database: tc.space, Username: tc.user}
			if tc.kind == "oracle" {
				key = "SCHEMA"
				valid.Database, valid.Schema = "FREEPDB1", tc.space
			}
			for _, name := range []string{"HOST", "USER", key} {
				t.Setenv(prefix+name, "")
			}
			if trustedInstance(valid) {
				t.Fatal("unconfigured target accepted")
			}
			t.Setenv(prefix+"HOST", valid.Host)
			t.Setenv(prefix+"USER", tc.user)
			if trustedInstance(valid) {
				t.Fatal("incomplete configuration accepted")
			}
			t.Setenv(prefix+key, tc.space)
			if _, err := NewResultTarget(valid); err != nil || !trustedInstance(valid) {
				t.Fatal("configured target rejected", err)
			}
			for name, change := range map[string]func(*Config){
				"host":     func(c *Config) { c.Host = "192.0.2.11" },
				"port":     func(c *Config) { c.Port++ },
				"user":     func(c *Config) { c.Username = "other" },
				"database": func(c *Config) { c.Database = "other" },
				"schema": func(c *Config) {
					// Oracle 未选择 Schema 时会落到登录账号自己的 Schema，与配置不符。
					if c.Schema = ""; tc.kind != "oracle" {
						c.Database = ""
					}
				},
			} {
				bad := valid
				change(&bad)
				if trustedInstance(bad) {
					t.Fatal("mismatched target accepted", name)
				}
			}
			// 管理员账号可以访问系统空间，误填时整项配置不生效。
			t.Setenv(prefix+key, tc.system)
			bad := valid
			if tc.kind == "oracle" {
				bad.Schema = tc.system
			} else {
				bad.Database = tc.system
			}
			if trustedInstance(bad) {
				t.Fatal("system space accepted")
			}
		})
	}
}
