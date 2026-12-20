package platform

import "time"

// topicCacheEntry keeps the authorization and release snapshot used to prove
// that a saved topic result can still be delivered to the current caller.
type topicCacheEntry struct {
	dailyCacheEntry
	dataScope string
	manifest  *releaseManifest
}

// topicCacheEntry fingerprints resolved analysis units, optimized rule packages,
// normalized search values and the current data authorization. Operation and
// selectors distinguish samples, full results, individual datasets and pages.
func (s *Server) topicCacheEntry(rq *request, at time.Time, topic topicConfig, code string, principal *caller, params map[string]any, operation string, selectors ...any) topicCacheEntry {
	if s.dailyCache == nil {
		return topicCacheEntry{}
	}
	refs := make([]reference, 0, len(topic.Sections))
	for _, section := range topic.Sections {
		refs = append(refs, section.dependencies()...)
	}
	manifest, err := buildReleaseManifest(rq.tenant, refs)
	if err != nil {
		// The normal execution path supplies its own section-specific diagnostics.
		return topicCacheEntry{}
	}
	var actor string
	var grants map[string]grant
	if principal != nil {
		actor, grants = principal.ID, principal.Data
	} else {
		actor, grants = rq.account.user, rq.userDataGrants()
	}
	scope := s.dataGrantScope(rq.tenant, grants)
	if len(params) == 0 {
		params = nil
	}
	// Publication choices, descriptive text, and legacy cache toggles are independent of the analysis.
	topic.Outputs, topic.Description, topic.DailyCacheEnabled = nil, "", false
	identity := fingerprint([]any{"final-materials-v16", fingerprint(s.cursorKey), rq.tenant.ID, code, operation, selectors,
		actor, rq.account.issuer, rq.ownerMode, rq.admin(), rq.apiKeyID, scope, topic, manifest, params, rq.tenant.ParameterAssets})
	entry := newDailyCacheEntry(s.dailyCache, at, "topic-result", identity)
	return topicCacheEntry{dailyCacheEntry: entry, dataScope: scope, manifest: manifest}
}
