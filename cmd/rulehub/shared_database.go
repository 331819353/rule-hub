package main

import (
	"context"
	"errors"
	"os"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
)

// sharedDatabaseConfig 只接入既有的共用实例。密码通过独立文件或本机环境传入，
// 不拼入连接串。显式检查配置以防旧的专属数据库地址被自动沿用。
func sharedDatabaseConfig() (*pgxpool.Config, error) {
	if os.Getenv("RULEHUB_DATABASE_URL") != "" {
		return nil, errors.New("legacy RULEHUB_DATABASE_URL is not used; supply the shared MOCK_PGVECTOR settings")
	}
	host := os.Getenv("MOCK_PGVECTOR_HOST")
	if (host != "mock-pgvector" && host != "127.0.0.1") || os.Getenv("MOCK_PGVECTOR_PORT") != "5432" ||
		os.Getenv("MOCK_PGVECTOR_USER") != "mock_app" || os.Getenv("MOCK_PGVECTOR_DATABASE") != "mock_data" {
		return nil, errors.New("invalid shared PostgreSQL settings")
	}
	password := os.Getenv("MOCK_PGVECTOR_PASSWORD")
	if file := os.Getenv("MOCK_PGVECTOR_PASSWORD_FILE"); file != "" {
		raw, err := os.ReadFile(file)
		if err != nil {
			return nil, errors.New("cannot read the shared database secret")
		}
		password = strings.TrimRight(string(raw), "\r\n")
	}
	if password == "" {
		return nil, errors.New("missing shared PostgreSQL secret")
	}
	cfg, err := pgxpool.ParseConfig("postgres://mock_app@" + host + ":5432/mock_data?sslmode=disable")
	if err != nil {
		return nil, errors.New("invalid platform database configuration")
	}
	cfg.ConnConfig.Password = password
	cfg.ConnConfig.RuntimeParams["search_path"] = "rulehub,public"
	return cfg, nil
}

// openSharedPlatformDB 在执行应用迁移前核对数据库、用户、版本与项目 Schema。
// 缺少 Schema 时 PostgreSQL 会静默跳过它，必须避免在 public 建表。
func openSharedPlatformDB(ctx context.Context) (*pgxpool.Pool, error) {
	cfg, err := sharedDatabaseConfig()
	if err != nil {
		return nil, err
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, errors.New("cannot open shared platform database")
	}
	var ok bool
	err = pool.QueryRow(ctx, `SELECT current_database() = 'mock_data' AND current_user = 'mock_app'
		AND current_schema() = 'rulehub' AND current_setting('server_version_num')::int / 10000 = 17
		AND EXISTS (SELECT FROM pg_extension WHERE extname = 'vector' AND extnamespace = 'public'::regnamespace)`).Scan(&ok)
	if err != nil || !ok {
		pool.Close()
		return nil, errors.New("shared PostgreSQL identity, rulehub schema or pgvector check failed")
	}
	return pool, nil
}
