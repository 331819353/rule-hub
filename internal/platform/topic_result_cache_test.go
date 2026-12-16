package platform

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"rulehub/internal/sharedservices"
)

// Keep the last fractional second of the business day and roll the date even
// when the host's UTC calendar still shows the preceding year.
func TestTopicCacheBusinessMidnight(t *testing.T) {
	boundary := time.Date(2026, 12, 31, 16, 0, 0, 0, time.UTC)
	for _, at := range []time.Time{boundary.Add(-time.Hour), boundary.Add(-time.Nanosecond), boundary} {
		want := boundary
		if at.Equal(boundary) {
			want = boundary.AddDate(0, 0, 1)
		}
		if got := dailyCacheDeadline(at); !got.Equal(want) || got.Hour() != 0 {
			t.Fatalf("%v expires at %v, want %v", at, got, want)
		}
	}
}

// Exercise the same manifest, normalized search and grant scopes used on a live
// request, including a rule configuration that follows the unit's current version.
func TestTopicCacheMatchesOnlyEquivalentInputs(t *testing.T) {
	client := redis.NewClient(&redis.Options{})
	defer client.Close()
	s := &Server{dailyCache: client}
	n := 1
	unit := &version{Version: 1, Config: json.RawMessage(`{"name":"sales","analysisMarkdown":"按地区分析"}`)}
	rule := &version{Version: 1, Config: json.RawMessage(`{"analysisUnitCode":"sales","analysisUnitVersion":1,"analysisUnitFollowCurrent":true,"ruleOptimization":{"summary":"按地区汇总"}}`)}
	tenant := &tenantState{ID: "scope", Resources: map[string]map[string]*object{
		"scenes":           {"sales": {CurrentVersion: &n, Versions: map[int]*version{1: unit}}},
		ruleConfigurations: {"sales": {CurrentVersion: &n, Versions: map[int]*version{1: rule}}},
	}}
	rq := &request{tenant: tenant}
	topic := topicConfig{Name: "销售", DesignMarkdown: "说明异常", Sections: []section{{Code: "a", Scene: "sales", RuleConfiguration: true, FollowCurrent: true}},
		SearchParameters: []topicSearchParameter{{ParameterID: "regions", Name: "region", Type: "string", Shape: "list"}}}
	c := &caller{ID: "reporter", Data: map[string]grant{"sales": {Organizations: []string{"east"}}}}
	start := time.Date(2026, 12, 31, 15, 59, 59, 0, time.UTC)
	key := func(at time.Time, op string, regions []any) string {
		params, err := topic.normalizeSearch(nil, nil, body{"region": regions})
		if err != nil {
			t.Fatal(err)
		}
		return s.topicCacheEntry(rq, at, topic, "sales", c, params, op).key
	}
	const op = "data"
	regions := []any{"east", "west"}
	original := key(start, op, regions)
	if !strings.HasPrefix(original, "rulehub:local:topic-result:v1:") {
		t.Fatal("the application must isolate daily cache entries by project and environment")
	}
	topic.DailyCacheEnabled = true
	if key(start, op, regions) != original {
		t.Fatal("legacy dailyCacheEnabled flag must not alter cache key")
	}
	if original != key(start.Add(-time.Hour), op, []any{"west", "east", "east"}) {
		t.Fatal("equivalent normalized requests on the same day must match")
	}
	assertChanged := func(label, got string) {
		t.Helper()
		if got == "" || got == original {
			t.Fatalf("%s did not select a different cache entry", label)
		}
	}
	assertChanged("search values", key(start, op, []any{"west"}))
	assertChanged("output type", key(start, "conclusions", regions))
	assertChanged("next day", key(start.Add(time.Second), op, regions))
	topic.DesignMarkdown += "与上月比较"
	assertChanged("topic design", key(start, op, regions))
	topic.DesignMarkdown = "说明异常"
	raw := rule.Config
	rule.Config = json.RawMessage(`{"analysisUnitCode":"sales","analysisUnitVersion":1,"analysisUnitFollowCurrent":true,"ruleOptimization":{"summary":"新规则"}}`)
	assertChanged("rule optimization", key(start, op, regions))
	rule.Config = raw
	unit.Config = json.RawMessage(`{"name":"sales","analysisMarkdown":"新的单元思路"}`)
	assertChanged("unit design", key(start, op, regions))
	unit.Config = json.RawMessage(`{"name":"sales","analysisMarkdown":"按地区分析"}`)
	c.Data["sales"] = grant{Organizations: []string{"west"}}
	assertChanged("row authorization", key(start, op, regions))
	c.Data["sales"] = grant{Organizations: []string{"east"}}
	c.ID = "other"
	assertChanged("caller", key(start, op, regions))
	c.ID, tenant.ID = "reporter", "another-scope"
	assertChanged("tenant", key(start, op, regions))
}

// testDailyRedis 只在显式选择集成测试时连接共享 Redis，与应用复用同一目标检查。
// 使用独立测试前缀，清理本次创建的键后再关闭连接。
func testDailyRedis(t *testing.T) *redis.Client {
	t.Helper()
	if os.Getenv("RULEHUB_VERIFY_REDIS") != "1" {
		t.Skip("set RULEHUB_VERIFY_REDIS=1 with the shared Redis settings to verify expiry and replay")
	}
	options, err := sharedservices.RedisOptions()
	if err != nil || options == nil {
		t.Fatal("missing or invalid shared Redis configuration")
	}
	client := redis.NewClient(options)
	t.Cleanup(func() { _ = client.Close() })
	return client
}

// A real Redis verifies absolute expiry and first-writer behavior. Use a unique
// key so parallel suites never flush or replace other cached results.
func TestTopicCacheRedisRoundTrip(t *testing.T) {
	client := testDailyRedis(t)
	rq := &request{r: httptest.NewRequest("POST", "/", nil), w: httptest.NewRecorder()}
	entry := dailyCacheEntry{client: client, key: "rulehub:test:topic-result:" + randomToken(), expires: dailyCacheDeadline(time.Now())}
	defer client.Del(context.Background(), entry.key)
	var value body
	if readDailyCache(entry, rq, &value, nil) || rq.w.Header().Get(cacheStatusHeader) != "MISS" {
		t.Fatal("a new request must miss")
	}
	exact := json.Number("9007199254740993")
	entry.write(rq, body{"number": exact})
	entry.write(rq, body{"number": 1})
	if !readDailyCache(entry, rq, &value, nil) || value["number"] != exact || rq.w.Header().Get(cacheStatusHeader) != "HIT" {
		t.Fatalf("cache lost the first result or numeric precision: %v", value)
	}
	expireAt, err := client.Do(t.Context(), "EXPIRETIME", entry.key).Int64()
	if err != nil || expireAt != entry.expires.Unix() {
		t.Fatalf("Redis expiry %d, want %d (%v)", expireAt, entry.expires.Unix(), err)
	}
	entry.expires = time.Now().Add(-time.Second)
	if readDailyCache(entry, rq, &value, nil) {
		t.Fatal("yesterday's in-flight read must not replay a value")
	}
	entry.key += ":late"
	rq.w = httptest.NewRecorder()
	entry.write(rq, value)
	if n, err := client.Exists(t.Context(), entry.key).Result(); err != nil || n != 0 {
		t.Fatal("a late completion must not write yesterday's result")
	}
}

// A disconnected Redis must leave the recipient untouched and allow a fresh run.
func TestTopicCacheUnavailable(t *testing.T) {
	client := redis.NewClient(&redis.Options{})
	_ = client.Close()
	entry := dailyCacheEntry{client: client, key: "unavailable", expires: dailyCacheDeadline(time.Now())}
	rq := &request{r: httptest.NewRequest("POST", "/", nil), w: httptest.NewRecorder()}
	var result body
	if readDailyCache(entry, rq, &result, nil) || result != nil || rq.w.Header().Get(cacheStatusHeader) != "BYPASS" {
		t.Fatal("unavailable cache did not fall through")
	}
	entry.write(rq, body{"complete": true})
}
