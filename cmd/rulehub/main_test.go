package main

import "testing"

// TestDailyCacheClient checks the PostgreSQL-only default and validates explicit
// cache settings without opening a connection to an external service.
func TestDailyCacheClient(t *testing.T) {
	for _, suffix := range []string{"HOST", "PORT", "DB", "USER", "PASSWORD", "PASSWORD_FILE"} {
		t.Setenv("RULEHUB_REDIS_"+suffix, "")
	}
	for _, address := range []string{"", "  "} {
		t.Setenv("RULEHUB_REDIS_URL", address)
		client, err := dailyCacheClient()
		if client != nil || err != nil {
			t.Fatalf("blank cache URL should disable the client, got %v, %v", client, err)
		}
	}

	t.Setenv("RULEHUB_REDIS_URL", "redis://mock-redis:6379/0")
	client, err := dailyCacheClient()
	if err != nil || client == nil {
		t.Fatalf("expected a client for a configured cache, got %v", err)
	}
	defer client.Close()
	if opts := client.Options(); opts.Addr != "mock-redis:6379" || opts.DB != 0 {
		t.Fatal("configured cache address or database was ignored")
	}

	for _, reject := range []string{"invalid", "redis://mock-redis:6379/2", "redis://cache:6379/0", "redis://other@127.0.0.1:6379/0"} {
		t.Setenv("RULEHUB_REDIS_URL", reject)
		if _, err := dailyCacheClient(); err == nil {
			t.Fatal("invalid cache target accepted")
		}
	}
}
