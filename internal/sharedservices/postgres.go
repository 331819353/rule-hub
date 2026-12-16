package sharedservices

import (
	"context"
	"errors"
	"net/url"
	"os"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PostgreSQL 标识符最长 63 字节。只接受单个项目名称，禁止共享和系统命名空间。
var schemaName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,62}$`)

// projectSchema 读取部署配置，拒绝空值、多个搜索路径及保留 Schema，避免静默回退到 public。
func projectSchema() (string, error) {
	schema := os.Getenv("RULEHUB_DB_SCHEMA")
	lower := strings.ToLower(schema)
	if !schemaName.MatchString(schema) || lower == "public" || lower == "information_schema" || strings.HasPrefix(lower, "pg_") {
		return "", errors.New("RULEHUB_DB_SCHEMA must name a single non-system project schema")
	}
	return schema, nil
}

// PostgresConfig 只接入既有的共用实例。密码通过独立文件或本机环境传入，
// 不拼入连接串。显式检查配置以防旧的专属数据库地址被自动沿用。
func PostgresConfig() (*pgxpool.Config, error) {
	if os.Getenv("RULEHUB_DATABASE_URL") != "" {
		return nil, errors.New("legacy RULEHUB_DATABASE_URL is not used; supply the shared RULEHUB_DB settings")
	}
	schema, err := projectSchema()
	if err != nil {
		return nil, err
	}
	address, err := serviceAddress("RULEHUB_DB")
	user, database := os.Getenv("RULEHUB_DB_USER"), os.Getenv("RULEHUB_DB_NAME")
	if err != nil || user == "" || database == "" {
		return nil, errors.New("invalid shared PostgreSQL settings")
	}
	password, err := Password("RULEHUB_DB_PASSWORD")
	if err != nil {
		return nil, err
	}
	// 主机、端口、账号和库名全部来自部署配置。密码单独赋值，避免进入 URL 和错误信息。
	endpoint := url.URL{Scheme: "postgres", Host: address, User: url.User(user), Path: "/" + database, RawQuery: "sslmode=disable"}
	cfg, err := pgxpool.ParseConfig(endpoint.String())
	if err != nil {
		return nil, errors.New("invalid platform database configuration")
	}
	cfg.ConnConfig.Password = password
	cfg.ConnConfig.RuntimeParams["search_path"] = pgx.Identifier{schema}.Sanitize() + ",public"
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		return verifyPostgres(ctx, conn, database, user, schema)
	}
	return cfg, nil
}

// verifyPostgres 在每条物理连接进入连接池前验证实例身份、扩展与项目 Schema。
// 缺少 Schema 时 PostgreSQL 会静默跳到 public，此时必须在迁移或写入前拒绝连接。
func verifyPostgres(ctx context.Context, conn *pgx.Conn, database, user, schema string) error {
	var ok bool
	err := conn.QueryRow(ctx, `SELECT current_database()::text = $1 AND current_user::text = $2
		AND current_schema()::text = $3 AND current_setting('server_version_num')::int / 10000 = 17
		AND EXISTS (SELECT FROM pg_extension WHERE extname = 'vector' AND extnamespace = 'public'::regnamespace)`, database, user, schema).Scan(&ok)
	if err != nil || !ok {
		return errors.New("shared PostgreSQL identity, configured project schema or pgvector check failed")
	}
	return nil
}

// OpenPostgres 在应用迁移前确认连接可用。连接失败时关闭池并隐藏底层连接信息。
func OpenPostgres(ctx context.Context) (*pgxpool.Pool, error) {
	cfg, err := PostgresConfig()
	if err != nil {
		return nil, err
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, errors.New("cannot open shared platform database")
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, errors.New("shared PostgreSQL connection, identity, configured project schema or pgvector check failed")
	}
	return pool, nil
}
