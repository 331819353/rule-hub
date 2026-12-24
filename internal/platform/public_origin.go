package platform

import (
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
)

func (s *Server) ConfigureIngress(origin, proxies string) error {
	if origin == "" && proxies == "" {
		return nil
	}
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery || fixtureLoginEnabled {
		return errors.New("RULEHUB_PUBLIC_ORIGIN requires an HTTPS origin and a build without testlogin")
	}
	// 允许以子路径发布（如 https://host/rulehub）：回调随之落在前缀／idp/callback。
	if s.haierIAM != nil {
		callback := s.haierIAM.CallbackURL()
		if callback.Scheme != u.Scheme || !strings.EqualFold(callback.Host, u.Host) ||
			callback.EscapedPath() != strings.TrimSuffix(u.EscapedPath(), "/")+HaierCallbackPath {
			return errors.New("public IAM redirect URI must match RULEHUB_PUBLIC_ORIGIN/idp/callback")
		}
	}
	var peers []netip.Prefix
	for _, entry := range strings.Split(proxies, ",") {
		if strings.TrimSpace(entry) == "" {
			continue
		}
		p, err := netip.ParsePrefix(strings.TrimSpace(entry))
		if err != nil {
			return errors.New("RULEHUB_TRUSTED_PROXIES requires comma-separated CIDR prefixes")
		}
		peers = append(peers, p)
	}
	s.publicHost, s.trustedProxies = u.Host, peers
	return nil
}

// The proxy preserves Host and terminates TLS. Never derive an origin from
// client-supplied Forwarded or X-Forwarded-* headers.
func (s *Server) publicRequest(r *http.Request) bool {
	if s.publicHost == "" || !strings.EqualFold(r.Host, s.publicHost) {
		return false
	}
	if r.TLS != nil {
		return true
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	peer, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	for _, p := range s.trustedProxies {
		if p.Contains(peer.Unmap()) {
			return true
		}
	}
	return false
}

// 健康探测与内部 MCP 端点不携带对外 Host；内部 MCP 由短时 Scoped Execution Token 鉴权。
func (s *Server) healthProbe(r *http.Request) bool {
	return r.URL.Path == "/healthz" || r.URL.Path == mcpRuleConfigPath || r.URL.Path == mcpAnalysisTopicPath || r.URL.Path == mcpRecomputePath || r.URL.Path == mcpArbitrationPath || r.URL.Path == mcpRulePolishPath || r.URL.Path == mcpScriptAuthorPath || r.URL.Path == mcpComposePath || r.URL.Path == mcpRuleReviewPath || r.URL.Path == mcpOutputPlanPath || r.URL.Path == mcpClaimCheckPath || r.URL.Path == mcpChainRecomputePath || r.URL.Path == mcpProcessingPlanPath || r.URL.Path == mcpRevisionPath
}

func (s *Server) acceptsHost(r *http.Request) bool {
	if s.healthProbe(r) {
		return true
	}
	if localAddress(r.Host) && (s.publicHost == "" || localAddress(r.RemoteAddr)) {
		return true
	}
	return s.publicRequest(r)
}

// FrontendHandler applies the same deployment ingress policy to the static UI.
func (s *Server) FrontendHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.acceptsHost(r) {
			http.Error(w, http.StatusText(http.StatusForbidden), http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// ConfigureNumberCheck sets how unit conclusions' figures are reconciled
// against the numbers each execution processed, queried or computed: off,
// audit (record only) or enforce (default; send back, then mark unverified).
func (s *Server) ConfigureNumberCheck(mode string) error {
	mode = strings.ToLower(strings.TrimSpace(mode))
	switch mode {
	case "", numberCheckOff, numberCheckAudit, numberCheckEnforce:
		s.numberCheck = mode
		return nil
	}
	return errors.New("RULEHUB_NUMBER_CHECK must be off, audit or enforce")
}

// numberCheckMode returns the configured number check mode, enforce by default.
func (s *Server) numberCheckMode() string {
	if s.numberCheck == "" {
		return numberCheckEnforce
	}
	return s.numberCheck
}

func (s *Server) ConfigureAgentLimits(rate, concurrent string) error {
	for _, entry := range []struct {
		raw    string
		target *int
	}{{rate, &s.agentRequestsPerMinute}, {concurrent, &s.agentMaxConcurrent}} {
		if entry.raw == "" {
			continue
		}
		n, err := strconv.Atoi(entry.raw)
		if err != nil || n < 1 || n > 100000 {
			return errors.New("Agent quotas require a positive integer at most 100000")
		}
		*entry.target = n
	}
	return nil
}
