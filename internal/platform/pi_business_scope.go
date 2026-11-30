package platform

import (
	"context"
	"regexp"
	"strconv"
)

const topicPreviewEditorHeader = "X-RuleHub-Preview-Editor"

var topicPreviewEditorID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func (s *Server) withAdminPiSession(rq *request, agent, kind, code string, qualifiers ...string) context.Context {
	access := fingerprint(struct {
		OwnerMode bool
		Admin     bool
		Grants    map[string]grant
	}{rq.ownerMode, rq.admin(), rq.userDataGrants()})
	scope := []string{"admin", rq.tenant.ID, rq.account.issuer, rq.account.user, kind, code, access}
	return s.withPiSession(rq.r.Context(), agent, append(scope, qualifiers...)...)
}

func (s *Server) withTopicPreviewPiSession(rq *request, code string, version *int) context.Context {
	if code != "" {
		if version != nil {
			return s.withAdminPiSession(rq, piTopicPreview, "topics", code, "published", strconv.Itoa(*version))
		}
		return s.withAdminPiSession(rq, piTopicPreview, "topics", code, "draft")
	}
	// An editor ID can correlate this actor's unsaved preview requests, but it
	// never supplies the session identity or substitutes for the scope checks.
	editors := rq.r.Header.Values(topicPreviewEditorHeader)
	if len(editors) == 1 && len(editors[0]) == 36 && topicPreviewEditorID.MatchString(editors[0]) {
		return s.withAdminPiSession(rq, piTopicPreview, "topics", editors[0], "unsaved-editor")
	}
	return s.withAdminPiSession(rq, piTopicPreview, "topics", randomToken(), "unsaved-request")
}

func (s *Server) withServiceOutputPiSession(rq *request, caller *caller, serviceKind, serviceCode string, serviceVersion int,
	topicCode string, topicVersion int, output serviceOutput) context.Context {
	principalKind := "caller"
	if rq.apiKeyID != "" {
		principalKind = "api-key"
	}
	access := fingerprint(struct {
		Services map[string][]int
		Outputs  map[string][]serviceOutput
		Grants   map[string]grant
	}{caller.Services, caller.Outputs, caller.Data})
	return s.withPiSession(rq.r.Context(), piServiceOutput, principalKind, rq.tenant.ID, caller.ID,
		serviceKind, serviceCode, strconv.Itoa(serviceVersion), topicCode, strconv.Itoa(topicVersion), string(output), access)
}
