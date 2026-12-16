package main

import (
	"testing"

	"rulehub/internal/sharedservices"
)

// TestSharedConfig 不建立连接，仅校验实例限定、旧配置拦截和每条连接的 Schema 搜索顺序。
func TestSharedConfig(t *testing.T) {
	t.Setenv("RULEHUB_DATABASE_URL", "")
	t.Setenv("RULEHUB_DB_SCHEMA", "rulehub")
	t.Setenv("RULEHUB_DB_HOST", "mock-pgvector")
	t.Setenv("RULEHUB_DB_PORT", "5432")
	t.Setenv("RULEHUB_DB_NAME", "mock_data")
	t.Setenv("RULEHUB_DB_USER", "mock_app")
	t.Setenv("RULEHUB_DB_PASSWORD_FILE", "")
	t.Setenv("RULEHUB_DB_PASSWORD", t.Name())
	cfg, err := sharedservices.PostgresConfig()
	if err != nil || cfg.AfterConnect == nil || cfg.ConnConfig.RuntimeParams["search_path"] != `"rulehub",public` ||
		cfg.ConnConfig.Host != "mock-pgvector" || cfg.ConnConfig.Port != 5432 || cfg.ConnConfig.Database != "mock_data" || cfg.ConnConfig.User != "mock_app" {
		t.Fatal("wrong shared config")
	}
	t.Setenv("RULEHUB_DB_HOST", "127.0.0.1")
	t.Setenv("RULEHUB_DB_SCHEMA", "Research_2")
	cfg, err = sharedservices.PostgresConfig()
	if err != nil || cfg.ConnConfig.Host != "127.0.0.1" || cfg.ConnConfig.RuntimeParams["search_path"] != `"Research_2",public` {
		t.Fatal("configured schema did not reach the connection")
	}
	t.Setenv("RULEHUB_DB_HOST", "postgres")
	if _, err = sharedservices.PostgresConfig(); err == nil {
		t.Fatal("dedicated host accepted")
	}
	t.Setenv("RULEHUB_DB_HOST", "127.0.0.1")
	t.Setenv("RULEHUB_DATABASE_URL", "legacy")
	if _, err = sharedservices.PostgresConfig(); err == nil {
		t.Fatal("legacy override accepted")
	}
}
