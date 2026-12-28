package dbconnection

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"regexp"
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
	ErrInvalidConfig         = errors.New("invalid database connection configuration")
	ErrInvalidServiceName    = errors.New("invalid Oracle service name")
	ErrInvalidSchema         = errors.New("invalid database schema")
	ErrInvalidOracleProtocol = errors.New("invalid Oracle connection protocol")
	ErrUnsupported           = errors.New("database connector is not supported")
	ErrConnectionFailed      = errors.New("database connection or authentication failed")
	// ErrListenerUnreachable reports that no TCP session could be established.
	ErrListenerUnreachable = errors.New("database listener is unreachable")
	// ErrTLSHandshake reports that the listener refused or failed TLS.
	ErrTLSHandshake = errors.New("database TLS handshake failed")
	// ErrCredentialsRejected reports that the server refused the credentials.
	ErrCredentialsRejected = errors.New("database credentials rejected")
	// ErrServiceUnavailable reports an unknown service name or closed database.
	ErrServiceUnavailable = errors.New("database service is unavailable")
	// ErrRedirectRejected reports an Oracle listener redirect outside the allowed range.
	// It wraps ErrConnectionFailed so callers that only know the generic failure still match.
	ErrRedirectRejected = fmt.Errorf("%w: listener redirect rejected", ErrConnectionFailed)
)

// databaseErrorCode finds the vendor error number, the only part of a driver
// message that is safe to log: the text may quote usernames or credentials.
var databaseErrorCode = regexp.MustCompile(`\b(?:ORA|TNS)-\d{5}\b|\bError \d{4}\b`)

type Config struct {
	ConnectorType  string `json:"connectorType"`
	Host           string `json:"host"`
	Port           int    `json:"port"`
	Database       string `json:"database"`
	Username       string `json:"username"`
	Schema         string `json:"schema,omitempty"`
	OracleProtocol string `json:"oracleProtocol,omitempty"`

	// readTimeout 只在执行 SQL 数据集时设置，放宽单次读取的等待时间。零值沿用 probeTimeout。
	readTimeout time.Duration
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
	cfg.OracleProtocol = strings.ToLower(strings.TrimSpace(cfg.OracleProtocol))
	if cfg.OracleProtocol != "" && (cfg.ConnectorType != "oracle" || cfg.OracleProtocol != "tcp" && cfg.OracleProtocol != "tcps") {
		return Config{}, ErrInvalidOracleProtocol
	}
	return cfg, nil
}

func Check(ctx context.Context, cfg Config, password string) error {
	cfg, err := Normalize(cfg)
	if err != nil {
		return err
	}
	if !BusinessConnector(cfg.ConnectorType) {
		return ErrUnsupported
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
	failure := classifyFailure(cfg, err)
	logFailure(ctx, cfg, err, failure)
	return failure
}

// logFailure records why a connection check failed. The user only sees a general
// message for unrecognized causes, so operators need the reason, the vendor error
// code and the Go error type. Driver text, username and password are never logged.
func logFailure(ctx context.Context, cfg Config, cause, failure error) {
	reason := "unrecognized"
	attributes := []any{"connector", cfg.ConnectorType, "host", cfg.Host, "port", cfg.Port}
	switch {
	case errors.Is(failure, ErrRedirectRejected):
		reason = "redirect_rejected"
		// This error is built by oracleDialer and holds only the refused address.
		attributes = append(attributes, "detail", failure.Error())
	case errors.Is(failure, ErrListenerUnreachable):
		reason = "listener_unreachable"
	case errors.Is(failure, ErrTLSHandshake):
		reason = "tls_handshake"
	case errors.Is(failure, ErrCredentialsRejected):
		reason = "credentials_rejected"
	case errors.Is(failure, ErrServiceUnavailable):
		reason = "service_unavailable"
	}
	attributes = append(attributes, "reason", reason,
		"code", databaseErrorCode.FindString(cause.Error()), "error_type", fmt.Sprintf("%T", cause))
	slog.WarnContext(ctx, "database connection check failed", attributes...)
}

// classifyFailure distinguishes the failure causes operators can act on.
// settings carries the negotiated protocol so an EOF during a TCPS handshake can be
// reported as a TLS failure instead of a generic authentication error.
// Unrecognized errors keep reporting ErrConnectionFailed so callers' wording stays stable.
func classifyFailure(settings Config, err error) error {
	if errors.Is(err, ErrListenerUnreachable) || errors.Is(err, ErrTLSHandshake) ||
		errors.Is(err, ErrCredentialsRejected) || errors.Is(err, ErrServiceUnavailable) ||
		errors.Is(err, ErrRedirectRejected) {
		return err
	}
	// A refused or unreachable listener surfaces as a dial error.
	var operation *net.OpError
	if errors.As(err, &operation) && operation.Op == "dial" {
		return fmt.Errorf("%w: %w", ErrListenerUnreachable, err)
	}
	// TLS failures wrap handshake or certificate verification errors. A listener that
	// speaks plain TCP drops a TCPS handshake, which the driver reports as a bare EOF.
	useTLS := settings.OracleProtocol == "tcps" || settings.OracleProtocol == "" && !isLoopback(settings.Host)
	if useTLS && errors.Is(err, io.EOF) {
		return fmt.Errorf("%w: %w", ErrTLSHandshake, err)
	}
	var certificate *tls.CertificateVerificationError
	var record tls.RecordHeaderError
	if errors.As(err, &certificate) || errors.As(err, &record) ||
		strings.Contains(err.Error(), "tls:") || strings.Contains(err.Error(), "first record does not look like a TLS handshake") ||
		strings.Contains(err.Error(), "server refused TLS") {
		return fmt.Errorf("%w: %w", ErrTLSHandshake, err)
	}
	message := strings.ToUpper(err.Error())
	for _, marker := range []string{"ORA-01017", "ORA-28000", "ORA-28001", "ACCESS DENIED", "ERROR 1045"} {
		if strings.Contains(message, marker) {
			return fmt.Errorf("%w: %w", ErrCredentialsRejected, err)
		}
	}
	for _, marker := range []string{"ORA-12514", "ORA-12505", "ORA-12541", "ORA-12528", "UNKNOWN DATABASE", "ERROR 1049"} {
		if strings.Contains(message, marker) {
			return fmt.Errorf("%w: %w", ErrServiceUnavailable, err)
		}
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
	return serverTLS(host)
}

func serverTLS(host string) *tls.Config {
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
	// 共用 StarRocks 的 MySQL 协议端口不启用 TLS。仅对已识别的共用实例放行，其他远程地址仍须通过 TLS 校验。
	if trustedInstance(cfg) && cfg.ConnectorType == "starrocks" {
		options.TLS = nil
	}
	// 共用 MySQL 使用自动签发的无域名证书。使用预先核对的服务端证书指纹替代域名验证。
	if trustedInstance(cfg) && cfg.ConnectorType == "mysql" && !isLoopback(cfg.Host) {
		pin := os.Getenv("RULEHUB_MYSQL_CERT_SHA256")
		if len(pin) == 64 {
			options.TLS = &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: true, VerifyConnection: func(cs tls.ConnectionState) error {
				if len(cs.PeerCertificates) == 0 {
					return ErrTLSHandshake
				}
				cert := cs.PeerCertificates[0]
				now := time.Now()
				if now.Before(cert.NotBefore) || now.After(cert.NotAfter) || fmt.Sprintf("%x", sha256.Sum256(cert.Raw)) != pin {
					return ErrTLSHandshake
				}
				return nil
			}}
		}
	}
	options.Timeout, options.ReadTimeout, options.WriteTimeout = probeTimeout, probeTimeout, probeTimeout
	if cfg.readTimeout > 0 {
		options.ReadTimeout = cfg.readTimeout
	}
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
