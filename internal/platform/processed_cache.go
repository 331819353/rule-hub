package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

// processedCacheVersion invalidates both intermediate and final artifacts when execution semantics change.
const processedCacheVersion = "processed-datasets-v4"

// processedSlot isolates reusable intermediate data from final response caches.
// Callers include the resolved query, dataset, release, projection and grants;
// different output services can consume the same authorized daily snapshot.
func (s *Server) processedSlot(rq *request, at time.Time, stage, actor string, inputs ...any) dailyCacheEntry {
	if s.dailyCache == nil {
		return dailyCacheEntry{}
	}
	key := fingerprint([]any{processedCacheVersion, fingerprint(s.cursorKey), rq.tenant.ID, stage, actor, rq.apiKeyID,
		rq.account.issuer, rq.account.user, rq.ownerMode, rq.tenant.ParameterAssets, inputs})
	return newDailyCacheEntry(s.dailyCache, at, "processed-dataset", key)
}

// decodeProcessed preserves decimal and large integer values across both cache
// hits and fresh results. Only fully decoded snapshots may enter a downstream step.
func decodeProcessed(data []byte, dst any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	return decoder.Decode(dst)
}

// reuseProcessed computes one dataset on a miss. Concurrent successful fills
// use the first stored snapshot for both responses. Redis outages fall back to
// the same request's completed result; failed processing never populates Redis.
func reuseProcessed[T any](ctx context.Context, slot dailyCacheEntry, compute func() (T, error), valid func(T) bool) (T, string, error) {
	var zero T
	read := func() (T, bool, error) {
		data, err := slot.client.Get(ctx, slot.key).Bytes()
		if err != nil {
			return zero, false, err
		}
		var value T
		if err := decodeProcessed(data, &value); err != nil || !valid(value) {
			return zero, false, errors.New("invalid processed dataset cache entry")
		}
		return value, time.Now().Before(slot.expires), nil
	}
	status := "BYPASS"
	if slot.client != nil {
		value, hit, err := read()
		if hit {
			return value, "HIT", nil
		}
		if errors.Is(err, redis.Nil) {
			status = "MISS"
		}
	}
	value, err := compute()
	if err != nil || status != "MISS" || !valid(value) || !time.Now().Before(slot.expires) {
		return value, status, err
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return zero, status, err
	}
	err = slot.client.SetArgs(ctx, slot.key, encoded, redis.SetArgs{Mode: "NX", ExpireAt: slot.expires}).Err()
	if errors.Is(err, redis.Nil) {
		if winner, ok, _ := read(); ok {
			return winner, "HIT", nil
		}
	}
	if err != nil {
		return value, "BYPASS", ctx.Err()
	}
	return value, status, nil
}

// noteDatasetCache reports whether all selected datasets hit or missed while
// leaving the existing final-response cache header available to its callers.
// datasetCacheHeaderMu guards the cache-status header, which concurrently
// processed datasets of one preview update on the same response.
var datasetCacheHeaderMu sync.Mutex

func noteDatasetCache(rq *request, status string) {
	datasetCacheHeaderMu.Lock()
	defer datasetCacheHeaderMu.Unlock()
	const header = "X-RuleHub-Dataset-Cache"
	if previous := rq.w.Header().Get(header); previous != "" && previous != status {
		status = "MIXED"
	}
	rq.w.Header().Set(header, status)
}
