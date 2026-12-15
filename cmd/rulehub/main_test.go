package main

import "testing"

// TestDailyCacheClient checks the PostgreSQL-only default and validates explicit
// cache settings without opening a connection to an external service.
func TestDailyCacheClient(t *testing.T) {
	for _, address := range []string{"", "  "} {
		t.Setenv("RULEHUB_REDIS_URL", address)
		client, err := dailyCacheClient()
		if client != nil || err != nil {
			t.Fatalf("blank cache URL should disable the client, got %v, %v", client, err)
		}
	}

	t.Setenv("RULEHUB_REDIS_URL", "redis://cache:6379/2")
	client, err := dailyCacheClient()
	if err != nil || client == nil {
		t.Fatalf("expected a client for a configured cache, got %v", err)
	}
	defer client.Close()
	if opts := client.Options(); opts.Addr != "cache:6379" || opts.DB != 2 {
		t.Fatal("configured cache address or database was ignored")
	}

	t.Setenv("RULEHUB_REDIS_URL", "invalid")
	if _, err := dailyCacheClient(); err == nil {
		t.Fatal("invalid cache URL should fail at startup")
	}
}
