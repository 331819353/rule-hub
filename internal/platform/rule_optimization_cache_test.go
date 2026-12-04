package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"rulehub/internal/engine"
)

// Exercise the editor endpoint with real storage and a counted Pi service.
// Each generated summary identifies the model call that produced it.
func TestRuleOptimizationRedisReplay(t *testing.T) {
	client := testDailyRedis(t)
	s, scope, rule := ruleEditorHTTPFixture(t)
	s.dailyCache, s.cursorKey = client, []byte(randomToken())
	var calls atomic.Int32
	keys := make(chan string, 8)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var raw json.RawMessage
		var input struct{ Drafts ruleDrafts }
		if json.NewDecoder(r.Body).Decode(&raw) != nil || json.Unmarshal(raw, &input) != nil {
			t.Error("invalid model input")
			http.Error(w, "bad input", http.StatusBadRequest)
			return
		}
		var payload map[string]json.RawMessage
		if err := json.Unmarshal(raw, &payload); err != nil || len(payload) != 3 || payload["drafts"] == nil || payload["datasets"] == nil || payload["datasetFields"] == nil {
			t.Error("rule polish sent metadata outside the drafts and field dictionary")
		}
		// The field dictionary is registered metadata only, never source rows.
		if bytes.Contains(payload["datasetFields"], []byte(`"rows"`)) || bytes.Contains(payload["datasetFields"], []byte(`"fieldId"`)) {
			t.Error("rule polish sent rows or field ids in the field dictionary")
		}
		if r.URL.Path != "/internal/v1/rules/optimize" {
			t.Error("rule polish triggered a data operation")
		}
		// Both test rules are enabled. Their complete drafts match the ones seen
		// on the wire, so the expected Redis key can be checked independently.
		identity := fingerprint([]any{r.Header.Get("X-RuleHub-Pi-Session"), input.Drafts.fingerprint(), raw})
		key := newDailyCacheEntry(client, time.Now(), "rule-optimization", identity).key
		keys <- key
		t.Cleanup(func() { client.Del(context.Background(), key) })
		card := func(r engine.AgentRule) engine.RuleCard {
			return engine.RuleCard{Title: r.Name, Instruction: r.Instruction, SourceRuleIDs: []string{r.RuleID}}
		}
		_ = json.NewEncoder(w).Encode(engine.RuleOptimization{Summary: fmt.Sprintf("润色 %d", calls.Add(1)),
			LogicCards: []engine.RuleCard{card(input.Drafts.Logic[0])}, StyleCards: []engine.RuleCard{card(input.Drafts.Style[0])},
			Changes: []string{}, Conflicts: []engine.RuleConflict{}, ValidationNotes: []string{"请复核库存统计口径。"}})
	}))
	defer upstream.Close()
	pi := &piAgentClient{endpoint: upstream.URL, http: *upstream.Client()}
	s.piAgent = pi
	drafts := ruleDrafts{
		Logic: []engine.AgentRule{{RuleID: "logic", Name: "库存", Enabled: true, Instruction: "库存不足 3 件时标记补货"}},
		Style: []engine.AgentRule{{RuleID: "style", Name: "提示", Enabled: true, Instruction: "补货标记加粗"}},
	}

	// Use the same authentication, revision and response formats as the editor.
	refresh := false
	post := func(revision int, wantStatus int, wantCache string, stream bool) body {
		t.Helper()
		encoded, err := json.Marshal(ruleAgentInput{DraftRevision: revision, Drafts: drafts, PrepareData: true, Refresh: refresh})
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(http.MethodPost, "http://localhost"+adminPath+"/records/test/rule-configurations/stock/rule-optimization", bytes.NewReader(encoded))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", "http://localhost")
		r.Header.Set("X-CSRF-Token", "csrf")
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: "session"})
		if stream {
			r.Header.Set("Accept", previewStreamType)
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != wantStatus || w.Result().Header.Get(cacheStatusHeader) != wantCache {
			t.Fatalf("status %d, cache %q, response %s", w.Code, w.Header().Get(cacheStatusHeader), w.Body)
		}
		dec := json.NewDecoder(w.Body)
		if stream {
			var frame struct {
				Type string
				Data piActivity
			}
			if err := dec.Decode(&frame); err != nil || frame.Type != "data" || frame.Data.Stage != "cached" {
				t.Fatalf("unexpected cache progress: %+v (%v)", frame, err)
			}
		}
		var frame struct {
			Type string
			Data body
		}
		if err := dec.Decode(&frame); err != nil || stream && frame.Type != "complete" {
			t.Fatalf("unexpected final response: %+v (%v)", frame, err)
		}
		return frame.Data
	}
	saveScope := func() {
		t.Helper()
		if _, err := s.store.db.Exec(t.Context(), "UPDATE rulehub_tenants SET state=$2 WHERE tenant_id=$1", scope.ID, scope); err != nil {
			t.Fatal(err)
		}
	}
	first := post(1, 200, "MISS", false)
	if first["draftFingerprint"] != drafts.fingerprint() || calls.Load() != 1 ||
		!reflect.DeepEqual(first["validationNotes"], []any{"请复核库存统计口径。"}) {
		t.Fatal("first request did not return a validated polish", first)
	}
	expiry, err := client.Do(t.Context(), "EXPIRETIME", <-keys).Int64()
	if err != nil || expiry != dailyCacheDeadline(time.Now()).Unix() {
		t.Fatalf("unexpected Redis expiry %d (%v)", expiry, err)
	}
	rule.DraftRevision++
	saveScope()
	post(1, 409, "", false)
	if again := post(2, 200, "HIT", true); !reflect.DeepEqual(first, again) || calls.Load() != 1 {
		t.Fatal("same drafts in a new revision did not replay the complete polish")
	}
	s.piAgent = nil
	drafts.Style[0].Instruction = "补货标记使用绿色"
	if fallback := post(2, 200, "MISS", false); fallback["fallback"] == nil {
		t.Fatal("edited style unexpectedly reused the earlier polish")
	}
	s.piAgent = pi
	style := post(2, 200, "MISS", false)
	if again := post(2, 200, "HIT", false); !reflect.DeepEqual(again, style) || calls.Load() != 2 {
		t.Fatal("fallback was cached or successful style edit was not cached")
	}
	drafts.Logic[0].Instruction = "库存不足 5 件时标记补货"
	logic := post(2, 200, "MISS", false)
	if logic["draftFingerprint"] != drafts.fingerprint() || calls.Load() != 3 {
		t.Fatal("editing only the logic did not request a new polish")
	}
	// Unstored candidates use the field dictionary as part of their cache key.
	table := s.tables["inventory"]
	table.Fields[0].ColumnName = "current_quantity"
	s.tables["inventory"] = table
	updated := post(2, 200, "MISS", false)
	if updated["summary"] != "润色 4" || calls.Load() != 4 {
		t.Fatal("changed field metadata unexpectedly reused the earlier candidate", updated)
	}
	// Persist a candidate distinct from the cached result. Exercise saved-result
	// reuse with the model unavailable and then force an explicit refresh.
	logic["summary"] = "已保存的润色"
	var fields map[string]any
	if err := json.Unmarshal(rule.Config, &fields); err != nil {
		t.Fatal(err)
	}
	fields["agentLogicRules"], fields["agentStyleRules"], fields["ruleOptimization"] = drafts.Logic, drafts.Style, logic
	savedConfig, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	rule.Config = savedConfig
	saveScope()
	s.piAgent = nil
	if saved := post(2, 200, "", true); !reflect.DeepEqual(saved, logic) || calls.Load() != 4 {
		t.Fatal("the saved polish must take precedence over the daily cache", saved)
	}
	s.piAgent = pi
	refresh = true
	if fresh := post(2, 200, "", false); fresh["summary"] != "润色 5" || calls.Load() != 5 {
		t.Fatal("an explicit refresh must generate a new candidate", fresh)
	}
	refresh = false
	if saved := post(2, 200, "", false); !reflect.DeepEqual(saved, logic) {
		t.Fatal("refresh must keep the stored candidate until it is explicitly saved", saved)
	}
	scope.MemberGrants["editor"]["inventory"] = grant{Revoked: true}
	saveScope()
	post(2, 403, "", false)
	if calls.Load() != 5 {
		t.Fatal("the denied request reached the model")
	}
}
