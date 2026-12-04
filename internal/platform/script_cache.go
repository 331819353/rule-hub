package platform

import (
	"sync"
	"time"
)

// Authored dataset scripts are reused for a bounded time within one tenant,
// authorization and specification, so a repeated preview does not ask Pi to
// write the same script again.
const (
	scriptCacheCapacity = 64
	scriptCacheLifetime = 30 * time.Minute
)

type cachedScript struct {
	source    string
	expiresAt time.Time
}

// scriptCache is a small in-memory cache of authored script sources.
type scriptCache struct {
	mu      sync.Mutex
	entries map[string]*cachedScript
}

// get returns a live entry, dropping it when it has expired.
func (c *scriptCache) get(key string) *cachedScript {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry := c.entries[key]
	if entry != nil && !time.Now().Before(entry.expiresAt) {
		delete(c.entries, key)
		return nil
	}
	return entry
}

// save stores a source, evicting the entry closest to expiry when full.
func (c *scriptCache) save(key, source string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[string]*cachedScript)
	}
	if len(c.entries) >= scriptCacheCapacity && c.entries[key] == nil {
		oldest := ""
		for storedKey, entry := range c.entries {
			if oldest == "" || entry.expiresAt.Before(c.entries[oldest].expiresAt) {
				oldest = storedKey
			}
		}
		delete(c.entries, oldest)
	}
	c.entries[key] = &cachedScript{source: source, expiresAt: time.Now().Add(scriptCacheLifetime)}
}

// discard removes an entry that failed to run, unless it was replaced meanwhile.
func (c *scriptCache) discard(key string, entry *cachedScript) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries[key] == entry {
		delete(c.entries, key)
	}
}
