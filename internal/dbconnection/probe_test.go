package dbconnection

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/netip"
	"testing"
	"time"
)

func TestNormalize(t *testing.T) {
	for _, tc := range []struct {
		name      string
		connector string
		host      string
		port      int
		wantHost  string
		wantPort  int
		wantError error
	}{
		{"postgres", " PostgreSQL ", " LOCALHOST. ", 0, "localhost", 5432, nil},
		{"mysql IPv6", "MYSQL", "[::1]", 0, "::1", 3306, nil},
		{"StarRocks", "StarRocks", "warehouse.CORP.", 0, "warehouse.corp", 9030, nil},
		{"mapped IPv4", "mysql", "::ffff:127.0.0.3", 3307, "127.0.0.3", 3307, nil},
		{"URL", "mysql", "mysql://localhost", 3306, "", 0, ErrInvalidConfig},
		{"invalid port", "mysql", "localhost", 65536, "", 0, ErrInvalidConfig},
		{"zone", "postgresql", "fe80::1%en0", 5432, "", 0, ErrInvalidConfig},
		{"unsupported", "sqlite", "localhost", 1521, "", 0, ErrUnsupported},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := Normalize(Config{ConnectorType: tc.connector, Host: tc.host, Port: tc.port, Database: "ticket data", Username: "local-user"})
			if !errors.Is(err, tc.wantError) || cfg.Host != tc.wantHost || cfg.Port != tc.wantPort {
				t.Fatalf("got host=%q port=%d err=%v", cfg.Host, cfg.Port, err)
			}
		})
	}
	if _, err := Normalize(Config{ConnectorType: "postgresql", Host: "localhost", Database: "tickets", Username: "user\x00"}); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("invalid username error %v", err)
	}
}

func TestRemoteMySQLRequiresVerifiedTLS(t *testing.T) {
	tls := mysqlOptions(Config{Host: "db.example", Port: 3306}, "sample").TLS
	if tls == nil || tls.ServerName != "db.example" || tls.InsecureSkipVerify || verifiedTLS("localhost") != nil {
		t.Fatal("unexpected TLS configuration for local or remote connections")
	}
	if err := classifyFailure(Config{ConnectorType: "postgresql", Host: "db.example"}, errors.New("failed to connect: server refused TLS connection")); !errors.Is(err, ErrTLSHandshake) {
		t.Fatalf("expected ErrTLSHandshake for refused TLS, got %v", err)
	}
}

func TestConnectionErrorsDoNotExposeCredentials(t *testing.T) {
	for _, connector := range []string{"mysql", "starrocks", "oracle"} {
		t.Run(connector, func(t *testing.T) {
			listener, err := net.Listen("tcp4", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			accepted := make(chan struct{})
			go func() {
				defer close(accepted)
				conn, err := listener.Accept()
				if err == nil {
					conn.Close()
				}
			}()
			cfg := Config{
				ConnectorType: connector, Host: "127.0.0.1", Port: listener.Addr().(*net.TCPAddr).Port,
				Database: "ticket-db", Username: "confidential-user",
			}
			err = Check(context.Background(), cfg, "secret-password")
			if err != ErrConnectionFailed {
				t.Fatalf("got non-sanitized or unexpected connection error: %v", err)
			}
			select {
			case <-accepted:
			case <-time.After(time.Second):
				t.Fatal("probe did not open the configured database port")
			}
		})
	}
}

func TestNormalizeOracle(t *testing.T) {
	base := Config{ConnectorType: " Oracle ", Host: "localhost", Database: "FREEPDB1.example", Username: "report-user"}
	for _, tc := range []struct {
		schema     string
		normalized string
		identifier string
		wantError  error
	}{
		{schema: ""},
		{schema: " reports ", normalized: "reports", identifier: `"REPORTS"`},
		{schema: `"Report Users"`, normalized: `"Report Users"`, identifier: `"Report Users"`},
		{schema: `"invalid`, wantError: ErrInvalidSchema},
		{schema: `bad"name`, wantError: ErrInvalidSchema},
	} {
		t.Run(tc.schema, func(t *testing.T) {
			cfg := base
			cfg.Schema = tc.schema
			result, err := Normalize(cfg)
			if !errors.Is(err, tc.wantError) {
				t.Fatalf("Normalize(%q) returned %v, want %v", cfg.Schema, err, tc.wantError)
			}
			if tc.wantError == nil && (result.Port != 1521 || result.Schema != tc.normalized || oracleSchemaIdentifier(result.Schema) != tc.identifier) {
				t.Fatalf("Normalize(%q) returned %+v", cfg.Schema, result)
			}
		})
	}
	crossConnector := base
	crossConnector.ConnectorType, crossConnector.Schema = "mysql", "REPORTS"
	if _, err := Normalize(crossConnector); !errors.Is(err, ErrInvalidSchema) {
		t.Fatalf("MySQL with schema returned %v", err)
	}
	base.Database = "not a service"
	if _, err := Normalize(base); !errors.Is(err, ErrInvalidServiceName) {
		t.Fatalf("invalid Oracle service name returned %v", err)
	}
}

func TestOracleConnectionProtocol(t *testing.T) {
	for _, tc := range []struct{ host, protocol, want string }{
		{"warehouse.example", "", "tcps"},
		{"warehouse.example", " TCP ", "tcp"},
		{"warehouse.example", "tcps", "tcps"},
		{"localhost", "", "tcp"},
		{"127.0.0.1", "tcps", "tcps"},
		{"[::1]", "", "tcp"},
	} {
		t.Run(tc.host+"/"+tc.protocol, func(t *testing.T) {
			// 协议规范化只检查驱动选项，不创建指向未授权地址的查询目标。
			normalized, err := Normalize(Config{ConnectorType: "oracle", Host: tc.host, Database: "FREEPDB1", Username: "reader", OracleProtocol: tc.protocol})
			if err != nil {
				t.Fatal(err)
			}
			options, err := oracleConfig(normalized, "fixture")
			if err != nil {
				t.Fatal(err)
			}
			wantTLS := tc.want == "tcps"
			if options.Protocol != tc.want || options.SSL != wantTLS || (options.TLSConfig != nil) != wantTLS {
				t.Fatalf("driver protocol=%q, SSL=%v, TLS configured=%v", options.Protocol, options.SSL, options.TLSConfig != nil)
			}
			if wantTLS && (!options.SSLVerify || options.TLSConfig.InsecureSkipVerify || options.TLSConfig.ServerName != normalized.Host || options.TLSConfig.MinVersion < tls.VersionTLS12) {
				t.Fatal("TCPS must verify the certificate for the configured host")
			}
		})
	}
	for _, tc := range []struct{ connector, protocol string }{{"oracle", "http"}, {"postgresql", "tcp"}, {"mysql", "tcp"}, {"starrocks", "tcp"}} {
		cfg := Config{ConnectorType: tc.connector, Host: "localhost", Database: "results", Username: "reader", OracleProtocol: tc.protocol}
		if _, err := Normalize(cfg); !errors.Is(err, ErrInvalidOracleProtocol) {
			t.Errorf("Normalize(%s, %s) returned %v", tc.connector, tc.protocol, err)
		}
	}
}

func TestOracleProbeRespectsCancellation(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	done := make(chan struct{})
	defer close(done)
	accepted := make(chan bool, 1)
	go func() {
		socket, err := listener.Accept()
		accepted <- err == nil
		if err == nil {
			defer socket.Close()
			<-done
		}
	}()

	cfg := Config{ConnectorType: "oracle", Host: "127.0.0.1", Port: listener.Addr().(*net.TCPAddr).Port,
		Database: "FREEPDB1", Username: "reader"}
	started := time.Now()
	if err := Check(ctx, cfg, "secret-password"); err != context.DeadlineExceeded {
		t.Fatalf("got %v, want a deadline error", err)
	}
	if time.Since(started) >= probeTimeout/2 {
		t.Fatal("probe waited for the driver's socket timeout after the context expired")
	}
	select {
	case ok := <-accepted:
		if !ok {
			t.Fatal("listener closed without a connection")
		}
	default:
		t.Fatal("probe did not reach the listener")
	}
}

// TestConfiguredRemoteDatabase 确认任意远程地址都能进入连接测试与目录读取，不受部署白名单限制。上下文已取消，不发起连接。
func TestConfiguredRemoteDatabase(t *testing.T) {
	for _, connector := range []string{"oracle", "mysql", "starrocks"} {
		t.Run(connector, func(t *testing.T) {
			cfg := Config{ConnectorType: connector, Host: "warehouse.example", Port: 16400, Database: "results", Username: "reader"}
			target, err := NewResultTarget(cfg)
			if err != nil || target.config != cfg {
				t.Fatalf("result target: %+v, %v", target, err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if err := Check(ctx, cfg, "sample"); !errors.Is(err, context.Canceled) {
				t.Fatalf("connection test: %v, want context.Canceled", err)
			}
			if _, err := target.Catalog(ctx, "sample", ""); !errors.Is(err, context.Canceled) {
				t.Fatalf("catalog: %v, want context.Canceled", err)
			}
		})
	}
}

func TestRemotePostgresRequiresVerifiedTLS(t *testing.T) {
	cfg := Config{ConnectorType: "postgresql", Host: "results.corp", Port: 5432, Database: "events", Username: "reader"}
	pg, err := postgresConfig(cfg, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	if pg.TLSConfig == nil || pg.TLSConfig.InsecureSkipVerify || pg.TLSConfig.ServerName != cfg.Host || len(pg.Fallbacks) > 0 {
		t.Fatal("remote PostgreSQL results must verify the configured server and disallow plaintext fallback")
	}
}

func TestOracleRedirectStaysInsideConfiguredRange(t *testing.T) {
	for _, tc := range []struct {
		original, redirect string
		want               bool
	}{
		// SCAN addresses hand out the private RAC instances behind them.
		{"10.249.240.17", "10.249.240.22", true},
		{"10.249.240.17", "10.249.240.23", true},
		{"192.168.1.10", "192.168.1.11", true},
		{"127.0.0.1", "127.0.0.1", true},
		// A private target may never pivot outside its own range.
		{"10.249.240.17", "169.254.169.254", false},
		{"10.249.240.17", "8.8.8.8", false},
		{"10.249.240.17", "0.0.0.0", false},
		{"10.249.240.17", "::", false},
		{"127.0.0.1", "10.249.240.22", false},
		{"10.249.240.17", "10.249.240.17", true},
		// A public target redirects to itself only.
		{"203.0.113.5", "203.0.113.6", false},
		{"203.0.113.5", "203.0.113.5", true},
		{"10.249.240.17", "not-an-address", false},
	} {
		t.Run(tc.original+"->"+tc.redirect, func(t *testing.T) {
			original, err := netip.ParseAddr(tc.original)
			if err != nil {
				t.Fatal(err)
			}
			redirect, err := netip.ParseAddr(tc.redirect)
			if tc.want != oracleRedirectAllowed(original, redirect) {
				t.Fatalf("oracleRedirectAllowed(%s, %s) was not %v", tc.original, tc.redirect, tc.want)
			}
		})
	}
}

// offlineOracleDialer 返回只走到拨号一步的 Oracle 拨号函数，供核对地址授权与次数上限。
// 拨号使用已取消的上下文：通过授权的地址立即返回 context.Canceled，不发出任何网络请求。
// 真实连接内网地址时，丢弃数据包的网络（如 CI）会让每次拨号等到系统 TCP 超时，累计超过测试时限。
func offlineOracleDialer(t *testing.T) func(context.Context, string, string) (net.Conn, error) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	cfg := Config{ConnectorType: "oracle", Host: "10.249.240.17", Port: 1521, Database: "edwsrv", Username: "reader"}
	var cleanup func()
	return oracleDialer(cfg, ctx, &cleanup)
}

func TestOracleDialerRejectsUnauthorizedRedirects(t *testing.T) {
	dial := offlineOracleDialer(t)
	// The configured listener and its SCAN peers pass authorization and reach the dial step.
	for _, target := range []string{"10.249.240.17:1521", "10.249.240.22:1521"} {
		if _, err := dial(t.Context(), "tcp", target); !errors.Is(err, context.Canceled) {
			t.Fatalf("%s was rejected before dialing: %v", target, err)
		}
	}
	for _, target := range []string{"169.254.169.254:1521", "8.8.8.8:1521", "10.249.240.22:8080", "10.249.240.22"} {
		if _, err := dial(t.Context(), "tcp", target); !errors.Is(err, ErrConnectionFailed) {
			t.Fatalf("%s was not rejected: %v", target, err)
		}
	}
	if _, err := dial(t.Context(), "udp", "10.249.240.17:1521"); !errors.Is(err, ErrConnectionFailed) {
		t.Fatal("a non-TCP network reached the listener")
	}
}

func TestOracleDialerBoundsRedirects(t *testing.T) {
	dial := offlineOracleDialer(t)
	for range oracleRedirectLimit {
		if _, err := dial(t.Context(), "tcp", "10.249.240.22:1521"); !errors.Is(err, context.Canceled) {
			t.Fatalf("a redirect within the limit did not reach the dial step: %v", err)
		}
	}
	if _, err := dial(t.Context(), "tcp", "10.249.240.22:1521"); !errors.Is(err, ErrConnectionFailed) {
		t.Fatal("redirects were not bounded")
	}
}

func TestClassifyFailure(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want error
	}{
		{"refused", &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}, ErrListenerUnreachable},
		{"tls record", tls.RecordHeaderError{Msg: "first record does not look like a TLS handshake"}, ErrTLSHandshake},
		{"credentials", errors.New("ORA-01017: invalid username/password; logon denied"), ErrCredentialsRejected},
		{"service", errors.New("ORA-12514: TNS:listener does not currently know of service"), ErrServiceUnavailable},
		{"mysql credentials", errors.New("Error 1045 (28000): Access denied for user"), ErrCredentialsRejected},
		{"unknown", errors.New("something else"), ErrConnectionFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := classifyFailure(Config{ConnectorType: "oracle", Host: "10.249.240.17", OracleProtocol: "tcps"}, tc.err); !errors.Is(got, tc.want) {
				t.Fatalf("classifyFailure(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestClassifyFailureTreatsTCPSHandshakeEOFAsTLS(t *testing.T) {
	// A listener that speaks plain TCP drops the TCPS handshake and the driver reports io.EOF.
	remote := Config{ConnectorType: "oracle", Host: "10.249.240.17", OracleProtocol: "tcps"}
	if got := classifyFailure(remote, io.EOF); !errors.Is(got, ErrTLSHandshake) {
		t.Fatalf("TCPS EOF was classified as %v", got)
	}
	// Plain TCP keeps the generic wording so an EOF is not blamed on TLS.
	plain := Config{ConnectorType: "oracle", Host: "10.249.240.17", OracleProtocol: "tcp"}
	if got := classifyFailure(plain, io.EOF); !errors.Is(got, ErrConnectionFailed) {
		t.Fatalf("plain TCP EOF was classified as %v", got)
	}
	// A loopback target without an explicit protocol also speaks plain TCP.
	loopback := Config{ConnectorType: "oracle", Host: "127.0.0.1"}
	if got := classifyFailure(loopback, io.EOF); !errors.Is(got, ErrConnectionFailed) {
		t.Fatalf("loopback EOF was classified as %v", got)
	}
}
