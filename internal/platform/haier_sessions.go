package platform

import (
	"crypto/subtle"
	"sync"
	"time"

	"rulehub/internal/haieriam"
)

const (
	haierStateLifetime = 10 * time.Minute
	haierSessionLimit  = 4096
)

type haierLoginState struct {
	digest    string
	expiresAt time.Time
}

// haierSessions keeps delegated IAM grants tied to the server-side session that acquired them.
type haierSessions struct {
	mu         sync.Mutex
	pending    map[string]haierLoginState
	grants     map[string]haieriam.Grant
	pruneAfter time.Time
}

func (s *haierSessions) begin(sessionDigest string) string {
	state := randomToken()
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	s.prune(now)
	if _, exists := s.pending[sessionDigest]; !exists && len(s.pending) >= haierSessionLimit {
		return ""
	}
	if s.pending == nil {
		s.pending = make(map[string]haierLoginState)
	}
	s.pending[sessionDigest] = haierLoginState{digest: digest(state), expiresAt: now.Add(haierStateLifetime)}
	return state
}

func (s *haierSessions) consume(sessionDigest, state string) bool {
	stateDigest := digest(state)
	s.mu.Lock()
	defer s.mu.Unlock()
	pending, ok := s.pending[sessionDigest]
	if !ok {
		return false
	}
	if !pending.expiresAt.After(time.Now()) {
		delete(s.pending, sessionDigest)
		return false
	}
	if subtle.ConstantTimeCompare([]byte(pending.digest), []byte(stateDigest)) != 1 {
		return false
	}
	delete(s.pending, sessionDigest)
	return true
}

func (s *haierSessions) put(sessionDigest string, grant haieriam.Grant) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	s.prune(now)
	if !grant.ExpiresAt.After(now) || grant.Token == "" || grant.Account == "" {
		delete(s.grants, sessionDigest)
		return false
	}
	if _, exists := s.grants[sessionDigest]; !exists && len(s.grants) >= haierSessionLimit {
		return false
	}
	if s.grants == nil {
		s.grants = make(map[string]haieriam.Grant)
	}
	s.grants[sessionDigest] = grant
	return true
}

func (s *haierSessions) get(sessionDigest string) (haieriam.Grant, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	grant, ok := s.grants[sessionDigest]
	if !ok || !grant.ExpiresAt.After(time.Now()) {
		delete(s.grants, sessionDigest)
		return haieriam.Grant{}, false
	}
	return grant, true
}

func (s *haierSessions) reject(sessionDigest string, rejected haieriam.Grant) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if grant, ok := s.grants[sessionDigest]; ok && grant == rejected {
		delete(s.grants, sessionDigest)
	}
}

func (s *haierSessions) clear(sessionDigest string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.pending, sessionDigest)
	delete(s.grants, sessionDigest)
}

// prune runs under mu and limits full scans during consecutive sign-ins.
func (s *haierSessions) prune(now time.Time) {
	if now.Before(s.pruneAfter) {
		return
	}
	s.pruneAfter = now.Add(time.Minute)
	for sessionDigest, pending := range s.pending {
		if !pending.expiresAt.After(now) {
			delete(s.pending, sessionDigest)
		}
	}
	for sessionDigest, grant := range s.grants {
		if !grant.ExpiresAt.After(now) {
			delete(s.grants, sessionDigest)
		}
	}
}
