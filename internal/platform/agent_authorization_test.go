package platform

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"

	"rulehub/internal/engine"
)

func TestArchivedAuthorizationTracksEverySourceBinding(t *testing.T) {
	table := engine.Table{ID: engine.TicketListTable, SourceID: "src_ticket_details"}
	s := &Server{tables: map[string]engine.Table{table.ID: table}}
	cases := []struct {
		table  string
		source sourceRegistration
	}{
		{table.ID, sourceRegistration{ID: table.SourceID}},
		{"tbl_copy", sourceRegistration{ID: "src_copy", DatasetID: "ds_ticket_details"}},
		{"tbl_external", sourceRegistration{ID: "src_external"}},
	}
	for _, tc := range cases {
		t.Run(tc.table, func(t *testing.T) {
			scope := &tenantState{
				Sources: map[string]sourceRegistration{tc.source.ID: tc.source},
				ResultRegistrations: map[string]resultRegistration{
					"tbl_external": {Table: engine.Table{ID: "tbl_external", SourceID: "src_external"}},
				},
			}
			principal := &caller{Data: map[string]grant{tc.table: {Organizations: []string{"east"}}}}
			snapshot := s.dataGrantScope(scope, principal.Data)
			disabled := tc.source
			disabled.Disabled = true
			scope.Sources[tc.source.ID] = disabled
			if snapshot == s.dataGrantScope(scope, principal.Data) {
				t.Fatal("disabling the bound data source must invalidate archived authorization")
			}
		})
	}
}

func TestPublicIngressPeerAndHostForFrontendAndAPI(t *testing.T) {
	s := &Server{publicHost: "rules.example", trustedProxies: []netip.Prefix{netip.MustParsePrefix("192.0.2.8/32")}}
	for _, tc := range []struct {
		name string
		host string
		peer string
		tls  bool
		want bool
	}{
		{"TLS", "rules.example", "198.51.100.5:3000", true, true},
		{"proxy", "rules.example", "192.0.2.8:3000", false, true},
		{"local health", "127.0.0.1:8080", "127.0.0.1:3000", false, true},
		{"untrusted peer", "rules.example", "198.51.100.5:3000", false, false},
		{"loopback host on remote request", "localhost:8080", "198.51.100.5:3000", false, false},
		{"different host", "other.example", "192.0.2.8:3000", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("GET", "/index.html", nil)
			r.Host, r.RemoteAddr = tc.host, tc.peer
			if tc.tls {
				r.TLS = &tls.ConnectionState{}
			}
			r.Header.Set("X-Forwarded-Proto", "https")
			r.Header.Set("X-Forwarded-For", "192.0.2.8")
			if s.acceptsHost(r) != tc.want {
				t.Fatalf("unexpected API ingress decision for %s", tc.name)
			}
			w := httptest.NewRecorder()
			s.FrontendHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) })).ServeHTTP(w, r)
			if (w.Code == http.StatusOK) != tc.want {
				t.Fatalf("frontend status %d", w.Code)
			}
		})
	}
}

func TestHealthzIgnoresPublicIngressHostButOtherPathsDoNot(t *testing.T) {
	s := &Server{publicHost: "aidata-fi.haier.net", trustedProxies: []netip.Prefix{netip.MustParsePrefix("192.0.2.8/32")}}
	// 容器编排按 127.0.0.1 探测 /healthz，请求不带对外 Host；入口校验不能把它挡成 403。
	probe := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	probe.Host, probe.RemoteAddr = "127.0.0.1:8080", "127.0.0.1:45212"
	if !s.healthProbe(probe) {
		t.Fatal("loopback health probe must not be blocked by the public host policy")
	}
	for _, tc := range []struct {
		host, peer string
		want       bool
	}{
		{"127.0.0.1:8080", "127.0.0.1:45212", true},    // 宿主机开发直连
		{"127.0.0.1:8080", "198.51.100.5:3000", false}, // 回环 Host 但非回环对端
		{"aidata-fi.example", "198.51.100.5:3000", false},
	} {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/admin/session", nil)
		r.Host, r.RemoteAddr = tc.host, tc.peer
		if s.acceptsHost(r) != tc.want {
			t.Fatalf("business path %s from %s: ingress decision must be %v", tc.host, tc.peer, tc.want)
		}
	}
}
