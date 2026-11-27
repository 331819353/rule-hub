package platform

import (
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"rulehub/internal/haieriam"
)

func TestHaierLoginStateSessionBindingAndReplacement(t *testing.T) {
	var sessions haierSessions
	first := sessions.begin("session-one")
	second := sessions.begin("session-one")
	other := sessions.begin("session-two")
	if first == "" || second == "" || other == "" || first == second || second == other {
		t.Fatal("authorization states should be unique and nonempty")
	}
	if sessions.consume("session-two", second) || sessions.consume("session-one", first) ||
		sessions.consume("session-one", other) {
		t.Fatal("a replaced state or a state for another session was accepted")
	}
	if !sessions.consume("session-one", second) || !sessions.consume("session-two", other) {
		t.Fatal("a current state was rejected for its session")
	}
	if sessions.consume("session-one", second) {
		t.Fatal("a previously consumed state was accepted")
	}
}

func TestHaierLoginStateConcurrentConsumption(t *testing.T) {
	var sessions haierSessions
	state := sessions.begin("session")
	var accepted atomic.Int32
	var wait sync.WaitGroup
	for range 16 {
		wait.Go(func() {
			if sessions.consume("session", state) {
				accepted.Add(1)
			}
		})
	}
	wait.Wait()
	if accepted.Load() != 1 {
		t.Fatalf("state consumed %d times, want one", accepted.Load())
	}
}

func TestHaierSessionGrantExpiryAndLogout(t *testing.T) {
	var sessions haierSessions
	const session = "session"
	const other = "another-session"
	state := sessions.begin(session)
	grant := haieriam.Grant{Token: "fixture-token", Account: "fixture-account", ExpiresAt: time.Now().Add(time.Hour)}
	if !sessions.put(session, grant) {
		t.Fatal("failed to store an active grant")
	}
	if _, ok := sessions.get(other); ok {
		t.Fatal("a different session retrieved the grant")
	}
	if got, ok := sessions.get(session); !ok || got != grant {
		t.Fatal("a session could not retrieve its own active grant")
	}
	sessions.clear(session)
	if _, ok := sessions.get(session); ok || sessions.consume(session, state) {
		t.Fatal("logout left an active grant or state")
	}

	state = sessions.begin(session)
	sessions.put(session, grant)
	expired := time.Now().Add(-time.Minute)
	sessions.pending[session] = haierLoginState{digest: digest(state), expiresAt: expired}
	grant.ExpiresAt = expired
	sessions.grants[session] = grant
	if _, ok := sessions.get(session); ok || sessions.consume(session, state) {
		t.Fatal("an expired grant or state was accepted")
	}
}

func TestHaierSessionCapacity(t *testing.T) {
	var sessions haierSessions
	grant := haieriam.Grant{Token: "fixture-token", Account: "fixture-account", ExpiresAt: time.Now().Add(time.Hour)}
	for id := range haierSessionLimit {
		session := strconv.Itoa(id)
		if sessions.begin(session) == "" || !sessions.put(session, grant) {
			t.Fatal("session limit applied before reaching capacity")
		}
	}
	if sessions.begin("extra") != "" || sessions.put("extra", grant) {
		t.Fatal("accepted a new session grant or state at capacity")
	}
	if sessions.begin("0") == "" || !sessions.put("0", grant) {
		t.Fatal("capacity blocked reauthorization of an existing session")
	}
	sessions.clear("0")
	if sessions.begin("extra") == "" || !sessions.put("extra", grant) {
		t.Fatal("logout did not free capacity for a new session")
	}
}

func TestHaierRejectedGrantDoesNotClearNewAuthorization(t *testing.T) {
	var sessions haierSessions
	const session = "session"
	previous := haieriam.Grant{Token: "previous-fixture-token", Account: "fixture-account", ExpiresAt: time.Now().Add(time.Hour)}
	current := previous
	current.Token = "current-fixture-token"
	sessions.put(session, previous)
	state := sessions.begin(session)
	sessions.put(session, current)

	sessions.reject(session, previous)
	if got, ok := sessions.get(session); !ok || got != current {
		t.Fatal("rejecting an earlier grant cleared the current grant")
	}
	sessions.reject(session, current)
	if _, ok := sessions.get(session); ok {
		t.Fatal("the rejected grant was left active")
	}
	if !sessions.consume(session, state) {
		t.Fatal("rejecting a grant cleared a pending authorization")
	}
}
