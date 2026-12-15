package platform

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/redis/go-redis/v9"
	"rulehub/internal/engine"
)

const cacheStatusHeader = "X-RuleHub-Cache"

// A slot belongs to the business day on which the query started. Even a slow
// query finishing after midnight cannot populate the following day's cache.
type dailyCacheEntry struct {
	client  *redis.Client
	key     string
	expires time.Time
}

// dailyCacheDeadline includes all of 23:59:59 in the platform's business zone.
// The next local midnight is an absolute Redis expiry, independent of host TZ.
func dailyCacheDeadline(at time.Time) time.Time {
	day := at.In(engine.TimestampLocation(""))
	return time.Date(day.Year(), day.Month(), day.Day()+1, 0, 0, 0, 0, day.Location())
}

// newDailyCacheEntry gives each operation its own versioned Redis namespace.
// Pinning the day at request start keeps late completions out of tomorrow's cache.
func newDailyCacheEntry(client *redis.Client, at time.Time, namespace, identity string) dailyCacheEntry {
	expires := dailyCacheDeadline(at)
	key := "rulehub:local:" + namespace + ":v1:" + at.In(expires.Location()).Format(time.DateOnly) + ":" + identity
	return dailyCacheEntry{client: client, key: key, expires: expires}
}

// readDailyCache decodes an entire value before handing it to the caller, so a
// corrupt entry cannot mix partial data into the fresh result. Use exact numbers
// and let callers check domain constraints before reporting a hit.
func readDailyCache[T any](entry dailyCacheEntry, rq *request, target *T, accept func(T) bool) bool {
	if entry.client == nil {
		return false
	}
	data, err := entry.client.Get(rq.r.Context(), entry.key).Bytes()
	if errors.Is(err, redis.Nil) {
		rq.w.Header().Set(cacheStatusHeader, "MISS")
		return false
	}
	if err == nil && time.Now().Before(entry.expires) && json.Valid(data) {
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.UseNumber()
		var record struct{ Value *T }
		if decoder.Decode(&record) == nil && record.Value != nil && (accept == nil || accept(*record.Value)) {
			*target = *record.Value
			rq.w.Header().Set(cacheStatusHeader, "HIT")
			return true
		}
	}
	rq.w.Header().Set(cacheStatusHeader, "BYPASS")
	if rq.r.Context().Err() == nil {
		slog.Warn("daily result cache read unavailable", "request_id", rq.id)
	}
	return false
}

// write stores a completed result with an absolute expiry. Concurrent fills
// preserve the first successful snapshot and cache hits never extend its life.
func (entry dailyCacheEntry) write(rq *request, value any) {
	entry.store(rq, value, false)
}

// overwrite replaces the current day's cached snapshot after an explicit
// manual refresh while preserving the same business-day midnight expiry.
func (entry dailyCacheEntry) overwrite(rq *request, value any) {
	entry.store(rq, value, true)
}

func (entry dailyCacheEntry) store(rq *request, value any, replace bool) {
	if entry.client == nil || rq.w.Header().Get(cacheStatusHeader) == "BYPASS" || !time.Now().Before(entry.expires) || rq.r.Context().Err() != nil {
		return
	}
	data, err := json.Marshal(struct{ Value any }{value})
	if err == nil {
		args := redis.SetArgs{ExpireAt: entry.expires}
		if !replace {
			args.Mode = "NX"
		}
		err = entry.client.SetArgs(rq.r.Context(), entry.key, data, args).Err()
	}
	if err != nil && !errors.Is(err, redis.Nil) && rq.r.Context().Err() == nil {
		slog.Warn("daily result cache write unavailable", "request_id", rq.id)
	}
}
