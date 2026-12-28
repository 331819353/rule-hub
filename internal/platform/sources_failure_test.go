package platform

import (
	"context"
	"errors"
	"strings"
	"testing"

	"rulehub/internal/dbconnection"
)

func TestConnectionFailureMessageNamesActionableCauses(t *testing.T) {
	oracle := dbconnection.Config{ConnectorType: "oracle", Host: "10.249.240.17", Port: 1521, Database: "edwsrv", Username: "reader"}
	for _, tc := range []struct {
		name    string
		err     error
		want    string
		exclude string
	}{
		{"timeout", context.DeadlineExceeded, "连接测试超时", ""},
		{"unreachable", dbconnection.ErrListenerUnreachable, "监听端口", "凭据"},
		{"tls", dbconnection.ErrTLSHandshake, "TCPS", "凭据"},
		{"credentials", dbconnection.ErrCredentialsRejected, "用户名、密码", ""},
		{"service", dbconnection.ErrServiceUnavailable, "服务名", ""},
		{"redirect", dbconnection.ErrRedirectRejected, "转到另一个节点", "凭据"},
		{"invalid service", dbconnection.ErrInvalidServiceName, "服务名格式无效", ""},
		{"invalid protocol", dbconnection.ErrInvalidOracleProtocol, "TCP 或 TCPS", ""},
		{"invalid schema", dbconnection.ErrInvalidSchema, "模式名", ""},
		{"invalid config", dbconnection.ErrInvalidConfig, "连接配置格式无效", ""},
		{"unknown", errors.New("boom"), "未能识别具体原因", "凭据"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Wrapped errors must still be recognized, as dbconnection wraps the cause.
			wrapped := errors.Join(errors.New("outer"), tc.err)
			message := connectionFailureMessage(oracle, wrapped)
			if !strings.Contains(message, tc.want) || tc.exclude != "" && strings.Contains(message, tc.exclude) {
				t.Fatalf("message = %q", message)
			}
		})
	}
}

func TestConnectionFailureMessageExplainsPlainTCPRejection(t *testing.T) {
	plain := dbconnection.Config{ConnectorType: "oracle", Host: "10.249.240.17", Port: 1521, Database: "edwsrv", Username: "reader", OracleProtocol: "tcp"}
	message := connectionFailureMessage(plain, dbconnection.ErrTLSHandshake)
	if strings.Contains(message, "启用 TCPS") {
		t.Fatalf("TCP mode must not suggest enabling TCPS: %q", message)
	}
}
