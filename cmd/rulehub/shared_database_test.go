package main

import "testing"

// TestSharedConfig 不建立连接，仅校验实例限定、旧配置拦截和每条连接的 Schema 搜索顺序。
func TestSharedConfig(t *testing.T) {
	t.Setenv("RULEHUB_DATABASE_URL", "")
	t.Setenv("MOCK_PGVECTOR_HOST", "mock-pgvector")
	t.Setenv("MOCK_PGVECTOR_PORT", "5432")
	t.Setenv("MOCK_PGVECTOR_DATABASE", "mock_data")
	t.Setenv("MOCK_PGVECTOR_USER", "mock_app")
	t.Setenv("MOCK_PGVECTOR_PASSWORD_FILE", "")
	t.Setenv("MOCK_PGVECTOR_PASSWORD", t.Name())
	cfg, err := sharedDatabaseConfig()
	if err != nil || cfg.ConnConfig.RuntimeParams["search_path"] != "rulehub,public" {
		t.Fatal("wrong shared config")
	}
	t.Setenv("MOCK_PGVECTOR_HOST", "postgres")
	if _, err = sharedDatabaseConfig(); err == nil {
		t.Fatal("dedicated host accepted")
	}
	t.Setenv("MOCK_PGVECTOR_HOST", "127.0.0.1")
	t.Setenv("RULEHUB_DATABASE_URL", "legacy")
	if _, err = sharedDatabaseConfig(); err == nil {
		t.Fatal("legacy override accepted")
	}
}
