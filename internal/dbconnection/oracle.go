package dbconnection

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"

	goora "github.com/sijms/go-ora/v2"
	"github.com/sijms/go-ora/v2/configurations"
)

// oracleRedirectLimit bounds the listener redirections followed for one connect.
const oracleRedirectLimit = 4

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
	if cfg.readTimeout > 0 {
		options.Timeout = cfg.readTimeout
	}
	// An empty protocol keeps the historical default: TLS for remote targets.
	if cfg.OracleProtocol == "tcps" || cfg.OracleProtocol == "" && !isLoopback(cfg.Host) {
		options.Protocol = "tcps"
		options.SSL = true
		options.TLSConfig = serverTLS(cfg.Host)
	}
	return options, nil
}

// oracleRedirectAllowed accepts the nodes an Oracle listener redirects to, which
// SCAN addresses use to hand out RAC instances. Redirection stays inside the
// configured target's private or loopback range and only reaches global unicast
// addresses, so a listener cannot pivot to link-local or unspecified targets.
func oracleRedirectAllowed(original, redirect netip.Addr) bool {
	original, redirect = original.Unmap(), redirect.Unmap()
	if !original.IsValid() || !redirect.IsValid() {
		return false
	}
	if original.IsLoopback() {
		return redirect.IsLoopback()
	}
	if !redirect.IsGlobalUnicast() {
		return false
	}
	if original.IsPrivate() {
		// Private targets may redirect only to private addresses.
		return redirect.IsPrivate()
	}
	return redirect == original
}

// remoteAddress returns the peer IP of an established socket, or the zero
// address when it is not a TCP peer, which oracleRedirectAllowed then refuses.
func remoteAddress(socket net.Conn) netip.Addr {
	if peer, ok := socket.RemoteAddr().(*net.TCPAddr); ok {
		return peer.AddrPort().Addr().Unmap()
	}
	return netip.Addr{}
}

// boundOracleSocket keeps the newest socket tied to the probe lifetime, so the
// driver's internal background queries cannot outlive the connection.
func boundOracleSocket(ctx context.Context, socket net.Conn, dialErr error, cleanup *func()) (net.Conn, error) {
	if dialErr != nil {
		return nil, dialErr
	}
	if *cleanup != nil {
		(*cleanup)()
	}
	stop := context.AfterFunc(ctx, func() { _ = socket.Close() })
	*cleanup = func() {
		stop()
		_ = socket.Close()
	}
	return socket, nil
}

// oracleDialer connects the configured listener and the redirect targets its
// SCAN address hands out. Every redirect is authorized before its socket opens.
//
// Redirects are judged against the address the listener was actually reached at.
// An IP literal is known up front; for a hostname it is taken from the first
// established socket, so a SCAN name follows the same range rules as its IPs.
// Rejections return ErrRedirectRejected with the refused target for diagnosis.
func oracleDialer(cfg Config, ctx context.Context, cleanup *func()) func(context.Context, string, string) (net.Conn, error) {
	address := networkAddress(cfg.Host, cfg.Port)
	var original netip.Addr
	if parsed, err := netip.ParseAddr(cfg.Host); err == nil {
		original = parsed.Unmap()
	}
	dialer := net.Dialer{}
	attempts := 0
	return func(_ context.Context, network, target string) (net.Conn, error) {
		if network != "tcp" {
			return nil, ErrConnectionFailed
		}
		if attempts >= oracleRedirectLimit {
			return nil, fmt.Errorf("%w: more than %d connections", ErrRedirectRejected, oracleRedirectLimit)
		}
		if target != address {
			host, port, err := net.SplitHostPort(target)
			if err != nil || port != strconv.Itoa(cfg.Port) {
				return nil, fmt.Errorf("%w: %s", ErrRedirectRejected, target)
			}
			// A redirect to a hostname fails here: it cannot be authorized before lookup.
			peer, err := netip.ParseAddr(host)
			if err != nil || !oracleRedirectAllowed(original, peer) {
				return nil, fmt.Errorf("%w: %s", ErrRedirectRejected, target)
			}
		}
		attempts++
		// Dial with the probe context so cancellation closes the socket promptly,
		// which the driver reports as a context error rather than a lookup failure.
		if cfg.Host == "localhost" && attempts == 1 {
			socket, err := dialer.DialContext(ctx, network, networkAddress("127.0.0.1", cfg.Port))
			if err != nil && ctx.Err() == nil {
				socket, err = dialer.DialContext(ctx, network, networkAddress("::1", cfg.Port))
			}
			if err == nil {
				original = remoteAddress(socket)
			}
			return boundOracleSocket(ctx, socket, err, cleanup)
		}
		socket, err := dialer.DialContext(ctx, network, target)
		if err == nil && !original.IsValid() {
			original = remoteAddress(socket)
		}
		return boundOracleSocket(ctx, socket, err, cleanup)
	}
}

func withOracleConnection(ctx context.Context, cfg Config, password string, run func(context.Context, *goora.Connection) error) error {
	options, err := oracleConfig(cfg, password)
	if err != nil {
		return err
	}
	var cleanup func()
	defer func() {
		if cleanup != nil {
			cleanup()
		}
	}()
	options.RegisterDial(oracleDialer(cfg, ctx, &cleanup))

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
