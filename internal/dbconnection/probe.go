package dbconnection

import (
	"context"
	"crypto/tls"
	"database/sql"
	"errors"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5"
)

const probeTimeout = 4 * time.Second

var (
	ErrInvalidConfig      = errors.New("invalid database connection configuration")
	ErrInvalidServiceName = errors.New("invalid Oracle service name")
	ErrInvalidSchema      = errors.New("invalid database schema")
	ErrTargetNotApproved  = errors.New("database connection target is not approved")
	ErrUnsupported        = errors.New("database connector is not supported")
	ErrConnectionFailed   = errors.New("database connection or authentication failed")
)

type Config struct {
	ConnectorType string `json:"connectorType"`
	Host          string `json:"host"`
	Port          int    `json:"port"`
	Database      string `json:"database"`
	Username      string `json:"username"`
	Schema        string `json:"schema,omitempty"`
}

type Prober struct {
	targets map[string]struct{}
}

func NewProber(approvedTargets string) (*Prober, error) {
	p := &Prober{targets: map[string]struct{}{}}
	if strings.TrimSpace(approvedTargets) == "" {
		return p, nil
	}
	for _, entry := range strings.Split(approvedTargets, ",") {
		host, port, err := net.SplitHostPort(strings.TrimSpace(entry))
		if err != nil {
			return nil, ErrInvalidConfig
		}
		host = normalizeHost(host)
		number, err := strconv.Atoi(port)
		if err != nil || host == "" || !validPort(number) {
			return nil, ErrInvalidConfig
		}
		p.targets[networkAddress(host, number)] = struct{}{}
	}
	return p, nil
}

func Normalize(cfg Config) (Config, error) {
	cfg.ConnectorType = strings.ToLower(strings.TrimSpace(cfg.ConnectorType))
	var defaultPort int
	switch cfg.ConnectorType {
	case "postgresql":
		defaultPort = 5432
	case "mysql":
		defaultPort = 3306
	case "starrocks":
		defaultPort = 9030
	case "oracle":
		defaultPort = 1521
	default:
		return Config{}, ErrUnsupported
	}
	cfg.Host = normalizeHost(cfg.Host)
	if cfg.Port == 0 {
		cfg.Port = defaultPort
	}
	if cfg.Host == "" || !validPort(cfg.Port) || !ValidIdentifier(cfg.Database) || !ValidIdentifier(cfg.Username) {
		return Config{}, ErrInvalidConfig
	}
	cfg.Schema = strings.TrimSpace(cfg.Schema)
	if cfg.ConnectorType == "oracle" && !validOracleServiceName(cfg.Database) {
		return Config{}, ErrInvalidServiceName
	}
	if cfg.Schema != "" && (cfg.ConnectorType != "oracle" || oracleSchemaIdentifier(cfg.Schema) == "") {
		return Config{}, ErrInvalidSchema
	}
	return cfg, nil
}

func (p *Prober) Validate(cfg Config) (Config, error) {
	cfg, err := Normalize(cfg)
	if err != nil {
		return Config{}, err
	}
	if !isLoopback(cfg.Host) {
		if p == nil {
			return Config{}, ErrTargetNotApproved
		}
		if _, allowed := p.targets[networkAddress(cfg.Host, cfg.Port)]; !allowed {
			return Config{}, ErrTargetNotApproved
		}
	}
	return cfg, nil
}

func (p *Prober) Check(ctx context.Context, cfg Config, password string) error {
	cfg, err := p.Validate(cfg)
	if err != nil {
		return err
	}
	if len(password) == 0 || len(password) > 4096 || strings.ContainsRune(password, 0) {
		return ErrInvalidConfig
	}
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	switch cfg.ConnectorType {
	case "postgresql":
		err = checkPostgres(ctx, cfg, password)
	case "oracle":
		err = checkOracle(ctx, cfg, password)
	default:
		err = checkMySQL(ctx, cfg, password)
	}
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var networkError net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &networkError) && networkError.Timeout()) {
		return context.DeadlineExceeded
	}
	return ErrConnectionFailed
}

func normalizeHost(host string) string {
	host = strings.ToLower(strings.TrimSpace(host))
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		addr, err := netip.ParseAddr(host[1 : len(host)-1])
		if err != nil || !addr.Is6() || addr.Zone() != "" {
			return ""
		}
		return addr.Unmap().String()
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		if addr.Zone() != "" {
			return ""
		}
		return addr.Unmap().String()
	}
	host = strings.TrimSuffix(host, ".")
	if len(host) == 0 || len(host) > 253 {
		return ""
	}
	for label := range strings.SplitSeq(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return ""
		}
		for _, char := range label {
			if (char < 'a' || char > 'z') && (char < '0' || char > '9') && char != '-' {
				return ""
			}
		}
	}
	return host
}

func validPort(port int) bool { return port > 0 && port <= 65535 }

func ValidIdentifier(value string) bool {
	return len(value) <= 128 && utf8.ValidString(value) && strings.TrimSpace(value) != "" && strings.IndexFunc(value, unicode.IsControl) == -1
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.IsLoopback()
}

func networkAddress(host string, port int) string {
	return net.JoinHostPort(host, strconv.Itoa(port))
}

func verifiedTLS(host string) *tls.Config {
	if isLoopback(host) {
		return nil
	}
	return &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}
}

func postgresConfig(cfg Config, password string) (*pgx.ConnConfig, error) {
	// Parse a fixed configuration first so supplied fields never enter a DSN.
	pg, err := pgx.ParseConfig("host=127.0.0.1 port=5432 user=probe password=probe dbname=probe sslmode=disable sslnegotiation=postgres sslrootcert='' sslkey='' sslcert='' target_session_attrs=any channel_binding=prefer require_auth=scram-sha-256,md5,password")
	if err != nil {
		return nil, err
	}
	pg.Host, pg.Port = cfg.Host, uint16(cfg.Port)
	pg.Database, pg.User, pg.Password = cfg.Database, cfg.Username, password
	pg.TLSConfig = verifiedTLS(cfg.Host)
	pg.ConnectTimeout = probeTimeout
	pg.Fallbacks = nil
	pg.RuntimeParams = nil
	if cfg.Host == "localhost" {
		pg.LookupFunc = func(context.Context, string) ([]string, error) {
			return []string{"127.0.0.1", "::1"}, nil
		}
	}
	return pg, nil
}

func checkPostgres(ctx context.Context, cfg Config, password string) error {
	pg, err := postgresConfig(cfg, password)
	if err != nil {
		return err
	}
	conn, err := pgx.ConnectConfig(ctx, pg)
	if err != nil {
		return err
	}
	defer conn.Close(ctx)
	return conn.Ping(ctx)
}

func checkMySQL(ctx context.Context, cfg Config, password string) error {
	options := mysqlOptions(cfg, password)
	connector, err := mysql.NewConnector(options)
	if err != nil {
		return err
	}
	db := sql.OpenDB(connector)
	defer db.Close()
	return db.PingContext(ctx)
}

func mysqlOptions(cfg Config, password string) *mysql.Config {
	options := mysql.NewConfig()
	options.Net, options.Addr = "tcp", networkAddress(cfg.Host, cfg.Port)
	options.DBName, options.User, options.Passwd = cfg.Database, cfg.Username, password
	options.TLS = verifiedTLS(cfg.Host)
	options.Timeout, options.ReadTimeout, options.WriteTimeout = probeTimeout, probeTimeout, probeTimeout
	options.Logger = &mysql.NopLogger{}
	if cfg.Host == "localhost" {
		options.DialFunc = func(ctx context.Context, network, _ string) (net.Conn, error) {
			dialer := net.Dialer{}
			conn, err := dialer.DialContext(ctx, network, networkAddress("127.0.0.1", cfg.Port))
			if err == nil || ctx.Err() != nil {
				return conn, err
			}
			return dialer.DialContext(ctx, network, networkAddress("::1", cfg.Port))
		}
	}
	return options
}
