package platform

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"rulehub/internal/sharedservices"
)

// testSharedPostgres 复用服务端对共享实例、Schema 和扩展的校验，测试只占用一个连接。
// 登录测试的临时表在每次重连时都先创建，避免断线后写到同名业务表。
func testSharedPostgres(t *testing.T, temporaryTables string) *pgxpool.Pool {
	t.Helper()
	if os.Getenv("RULEHUB_VERIFY_PGVECTOR") != "1" {
		t.Skip("set RULEHUB_VERIFY_PGVECTOR=1 with the shared PostgreSQL settings")
	}
	cfg, err := sharedservices.PostgresConfig()
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 1
	if temporaryTables != "" {
		check := cfg.AfterConnect
		cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
			if err := check(ctx, conn); err != nil {
				return err
			}
			_, err := conn.Exec(ctx, temporaryTables)
			return err
		}
	}
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal("cannot open shared PostgreSQL for integration tests")
	}
	t.Cleanup(pool.Close)
	return pool
}
