package dbconnection

import (
	"context"
	"errors"
	"net"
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

func TestOnlyLoopbackAndExactApprovedAddress(t *testing.T) {
	p, err := NewProber("DB.Example.:5432, [2001:db8::1]:3306")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		host    string
		port    int
		allowed bool
	}{
		{"localhost", 15432, true},
		{"127.0.0.2", 13306, true},
		{"::1", 3306, true},
		{"db.example", 5432, true},
		{"db.example", 5433, false},
		{"sub.db.example", 5432, false},
		{"2001:db8::1", 3306, true},
		{"2001:db8::1", 5432, false},
		{"localhost.example", 5432, false},
		{"10.0.0.1", 5432, false},
	} {
		_, err := p.Validate(Config{ConnectorType: "postgresql", Host: tc.host, Port: tc.port, Database: "tickets", Username: "viewer"})
		if (tc.allowed && err != nil) || (!tc.allowed && !errors.Is(err, ErrTargetNotApproved)) {
			t.Errorf("%s:%d: %v", tc.host, tc.port, err)
		}
	}
	for _, invalid := range []string{"*.example:5432", "db.example", "db.example:0", "db.example:5432,"} {
		if _, err := NewProber(invalid); !errors.Is(err, ErrInvalidConfig) {
			t.Errorf("allowlist entry %q: %v", invalid, err)
		}
	}
	tls := verifiedTLS("db.example")
	if tls == nil || tls.ServerName != "db.example" || tls.InsecureSkipVerify || verifiedTLS("localhost") != nil {
		t.Fatal("TLS configuration does not enforce the approved hostname")
	}
}

func TestConnectionErrorsDoNotExposeCredentials(t *testing.T) {
	p, err := NewProber("")
	if err != nil {
		t.Fatal(err)
	}
	for _, connector := range []string{"postgresql", "mysql", "starrocks", "oracle"} {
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
			err = p.Check(context.Background(), cfg, "secret-password")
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

func TestOracleProbeRespectsCancellation(t *testing.T) {
	p, err := NewProber("")
	if err != nil {
		t.Fatal(err)
	}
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
	if err := p.Check(ctx, cfg, "secret-password"); err != context.DeadlineExceeded {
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

func TestResultTargetPolicy(t *testing.T) {
	for _, connector := range []string{"postgresql", "oracle", "mysql", "starrocks"} {
		t.Run(connector, func(t *testing.T) {
			cfg := Config{ConnectorType: connector, Host: "results.corp", Port: 16400, Database: "results", Username: "reader"}
			prober, err := NewProber("results.corp:16400")
			if err != nil {
				t.Fatal(err)
			}
			target, err := prober.ResultTarget(cfg)
			if err != nil || target.config != cfg {
				t.Fatalf("approved target: %+v %v", target, err)
			}
			// A cancelled context exercises dispatch without reaching a network target.
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			if _, err := target.Catalog(ctx, "fixture", ""); err == nil || errors.Is(err, ErrTargetNotApproved) {
				t.Fatalf("approved catalog did not reach the connector: %v", err)
			}
			cfg.Port++
			if _, err := prober.ResultTarget(cfg); !errors.Is(err, ErrTargetNotApproved) {
				t.Fatalf("unlisted port: %v", err)
			}
			cfg.Port--
			var noTargets *Prober
			if _, err := noTargets.ResultTarget(cfg); !errors.Is(err, ErrTargetNotApproved) {
				t.Fatalf("unlisted host: %v", err)
			}
			cfg.Host = "127.0.0.1"
			if _, err := noTargets.ResultTarget(cfg); err != nil {
				t.Fatalf("local target: %v", err)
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
		t.Fatal("remote PostgreSQL results must verify the approved server and disallow plaintext fallback")
	}
}
