package platform

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
)

const (
	piRulePreview   = "rule-preview"
	piTopicPreview  = "topic-preview"
	piRulePublish   = "rule-publish"
	piServiceOutput = "service-output"
)

type piSessionKey struct{}

type piSession struct {
	agent string
	id    string
}

func (s *Server) withPiSession(ctx context.Context, agent string, scope ...string) context.Context {
	mac := hmac.New(sha256.New, s.cursorKey)
	// Domain separation keeps the session identity independent from cursor tokens.
	_ = json.NewEncoder(mac).Encode(append([]string{"rulehub-pi-session-v1", agent}, scope...))
	return context.WithValue(ctx, piSessionKey{}, piSession{agent: agent, id: "pi_" + hex.EncodeToString(mac.Sum(nil))})
}

func (s *Server) withAdminPiSession(rq *request, agent string, scope ...string) context.Context {
	parts := append([]string{rq.tenant.ID, rq.account.user, rq.account.issuer, s.dataGrantScope(rq.tenant, rq.userDataGrants())}, scope...)
	return s.withPiSession(rq.r.Context(), agent, parts...)
}
