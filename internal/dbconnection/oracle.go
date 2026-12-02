package dbconnection

import (
	"context"
	"net"
	"net/url"
	"strings"

	goora "github.com/sijms/go-ora/v2"
	"github.com/sijms/go-ora/v2/configurations"
)

func validOracleServiceName(name string) bool {
	// The driver embeds the service name in the Oracle Net connect descriptor.
	for _, char := range name {
		if !(char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' ||
			char >= '0' && char <= '9' || strings.ContainsRune("._$#-", char)) {
			return false
		}
	}
	return name != ""
}

func oracleSchemaIdentifier(schema string) string {
	if unquoted, found := strings.CutPrefix(schema, `"`); found {
		var closed bool
		schema, closed = strings.CutSuffix(unquoted, `"`)
		if !closed {
			return ""
		}
	} else {
		schema = strings.ToUpper(schema)
	}
	if !ValidIdentifier(schema) || strings.ContainsRune(schema, '"') {
		return ""
	}
	return `"` + schema + `"`
}

func checkOracle(ctx context.Context, cfg Config, password string) error {
	return withOracleConnection(ctx, cfg, password, func(operation context.Context, conn *goora.Connection) error {
		return conn.Ping(operation)
	})
}

func oracleConfig(cfg Config, password string) (*configurations.ConnectionConfig, error) {
	// Use URL userinfo escaping to preserve separators such as ":" in credentials.
	dsn := url.URL{Scheme: "oracle", Host: networkAddress(cfg.Host, cfg.Port), Path: "/" + cfg.Database, User: url.UserPassword(cfg.Username, password)}
	options, err := goora.ParseConfig(dsn.String())
	if err != nil {
		return nil, err
	}
	options.DBAPrivilege = 0 // The driver otherwise requests SYSDBA for the SYS username.
	options.Timeout = probeTimeout
	if cfg.OracleProtocol == "tcps" || cfg.OracleProtocol == "" && !isLoopback(cfg.Host) {
		options.Protocol = "tcps"
		options.SSL = true
		options.TLSConfig = serverTLS(cfg.Host)
	}
	return options, nil
}

func withOracleConnection(ctx context.Context, cfg Config, password string, run func(context.Context, *goora.Connection) error) error {
	options, err := oracleConfig(cfg, password)
	if err != nil {
		return err
	}
	address := networkAddress(cfg.Host, cfg.Port)
	dialed := false
	var cleanup func()
	defer func() {
		if cleanup != nil {
			cleanup()
		}
	}()
	options.RegisterDial(func(_ context.Context, network, target string) (net.Conn, error) {
		// Oracle Net listeners can redirect clients. Connect only to the configured listener.
		if dialed || network != "tcp" || target != address {
			return nil, ErrConnectionFailed
		}
		dialed = true
		dialer := net.Dialer{}
		var socket net.Conn
		var err error
		if cfg.Host == "localhost" {
			socket, err = dialer.DialContext(ctx, network, networkAddress("127.0.0.1", cfg.Port))
			if err != nil && ctx.Err() == nil {
				socket, err = dialer.DialContext(ctx, network, networkAddress("::1", cfg.Port))
			}
		} else {
			socket, err = dialer.DialContext(ctx, network, address)
		}
		if err == nil {
			// Bound the whole probe, including the driver's internal background queries.
			stop := context.AfterFunc(ctx, func() { _ = socket.Close() })
			cleanup = func() {
				stop()
				_ = socket.Close()
			}
		}
		return socket, err
	})

	conn, err := goora.NewConnection("", options)
	if err != nil {
		return err
	}
	operation := context.WithoutCancel(ctx) // Socket closure handles cancellation.
	if err := conn.OpenWithContext(operation); err != nil {
		return err
	}
	defer conn.Close()
	if cfg.Schema != "" {
		if _, err := conn.ExecContext(operation, "ALTER SESSION SET CURRENT_SCHEMA = "+oracleSchemaIdentifier(cfg.Schema), nil); err != nil {
			return err
		}
	}
	return run(operation, conn)
}
