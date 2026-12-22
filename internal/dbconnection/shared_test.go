package dbconnection

import (
	"strings"
	"testing"
)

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

// TestConfiguredBusinessTargets 确认部署配置只放行主机、账号和业务空间完全相符的实例，
// 配置不完整或指向系统空间时不生效。测试不发起连接。
func TestConfiguredBusinessTargets(t *testing.T) {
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
			if SharedBusinessTarget(valid) || SharedSchema(tc.kind, tc.space) {
				t.Fatal("unconfigured target accepted")
			}
			t.Setenv(prefix+"HOST", valid.Host)
			t.Setenv(prefix+"USER", tc.user)
			if SharedBusinessTarget(valid) {
				t.Fatal("incomplete configuration accepted")
			}
			t.Setenv(prefix+key, tc.space)
			if _, err := NewResultTarget(valid); err != nil || !SharedSchema(tc.kind, tc.space) || SharedSchema(tc.kind, "other") {
				t.Fatal("configured target rejected", err)
			}
			for name, change := range map[string]func(*Config){
				"host":     func(c *Config) { c.Host = "192.0.2.11" },
				"port":     func(c *Config) { c.Port++ },
				"user":     func(c *Config) { c.Username = "other" },
				"database": func(c *Config) { c.Database = "other" },
				"schema": func(c *Config) {
					// Oracle 未选择 Schema 时会落到登录账号自己的 Schema，必须拒绝。
					if c.Schema = ""; tc.kind != "oracle" {
						c.Database = ""
					}
				},
			} {
				bad := valid
				change(&bad)
				if SharedBusinessTarget(bad) {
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
			if SharedBusinessTarget(bad) || SharedSchema(tc.kind, tc.system) {
				t.Fatal("system space accepted")
			}
		})
	}
}
