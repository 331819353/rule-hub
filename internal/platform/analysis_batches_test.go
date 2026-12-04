package platform

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"rulehub/internal/apiconnection"
	"rulehub/internal/engine"
)

// Exercises an HTTP dataset larger than the single-call limit, a transient cursor
// error, a capacity split and a script defect past the first page. The repaired
// replay must include each authorized row exactly once and never refetch the API.
func TestPaginatedAPIChunkRepairAndCache(t *testing.T) {
	const total = 600
	gets := map[string]int{}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cursor := r.URL.Query().Get("after")
		gets[cursor]++
		if cursor == "200" && gets[cursor] == 1 {
			w.WriteHeader(503)
			return
		}
		start, _ := strconv.Atoi(cursor)
		rows := []body{}
		for i := start + 1; i <= start+200; i++ {
			value := strings.Repeat("a", 15<<10)
			if i == 521 {
				value = "malformed"
			}
			rows = append(rows, body{"id": i, "payload": value})
		}
		var next any
		if start+200 < total {
			next = strconv.Itoa(start + 200)
		}
		_ = json.NewEncoder(w).Encode(body{"rows": rows, "next": next})
	}))
	defer up.Close()
	makeRecipe := func(script string) string {
		b, _ := json.Marshal(body{"script": script, "checks": []body{{"rows": []body{{"id": "1"}}, "expected": []body{{"sum": 1}}}}})
		return reducerPrefix + string(b)
	}
	original, repaired := makeRecipe("initial"), makeRecipe("fixed")
	repairs := 0
	pi := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "repair-analysis") {
			var in struct {
				Specification body
				Rows          []body
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			if len(in.Rows) != 1 || in.Rows[0]["id"] != "521" || in.Specification["originalRecipe"] != original || in.Specification["design"] != "sum" {
				t.Errorf("repair lost failing row, design or frozen acceptance cases")
			}
			repairs++
			_ = json.NewEncoder(w).Encode(body{"source": repaired})
			return
		}
		var in struct {
			Script string
			Rows   []body
			State  int
			Offset int
			Done   bool
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		fail := func(code string) { w.WriteHeader(422); _ = json.NewEncoder(w).Encode(body{"error": code}) }
		if len(in.Rows) > 128 {
			fail("step_capacity")
			return
		}
		for _, row := range in.Rows {
			if row["payload"] == "malformed" && in.Script == "initial" {
				fail("step_invalid")
				return
			}
			n, _ := strconv.Atoi(row["id"].(string))
			in.State += n
		}
		records := []body{}
		if in.Done {
			records = append(records, body{"sum": in.State})
		}
		_ = json.NewEncoder(w).Encode(body{"sha256": scriptDigest(in.Script), "state": in.State, "records": records})
	}))
	defer pi.Close()
	s := &Server{apiTester: apiconnection.NewTester(true)}
	if err := s.ConfigurePiAgent(pi.URL, "test"); err != nil {
		t.Fatal(err)
	}
	table := engine.Table{Fields: []engine.Field{{ID: "id", ColumnName: "id", Type: "integer"}, {ID: "payload", ColumnName: "payload", Type: "string"}}}
	plan := &datasetExecutionPlan{Contract: analysisContract, Fields: []planField{{"id", "id", "integer"}, {"payload", "payload", "string"}}}
	spec := publishedRuleScript{packageSource: packageSource{DatasetID: "api", Source: original}, DataOnly: true, SHA256: scriptDigest(original), Specification: body{"design": "sum"}, Plan: plan}
	scan := func(visit func(engine.Result) error) error {
		batch := []engine.Row{}
		err := s.scanAPIResult(t.Context(), table, nil, apiconnection.Config{BaseURL: up.URL}, apiconnection.Credentials{}, apiconnection.ResultEndpoint{RecordsPath: "rows", NextCursorPath: "next", CursorParameter: "after"}, true, func(r engine.RawRow) error {
			batch = append(batch, engine.Row{Data: body{"id": r["id"], "payload": r["payload"]}})
			if len(batch) < 256 {
				return nil
			}
			err := visit(engine.Result{Rows: batch, Examined: len(batch)})
			batch = nil
			return err
		})
		if err != nil {
			return err
		}
		return visit(engine.Result{Rows: batch, Examined: len(batch)})
	}
	data, n, err := s.completeAnalysis(t.Context(), scan, spec, "API", "")
	if err != nil || n != total {
		t.Fatalf("processed %d: %v", n, err)
	}
	stats := data["processing"].(body)
	if stats["repairs"] != 1 || stats["effectiveScriptSha256"] != scriptDigest(repaired) || stats["splits"].(int) == 0 || repairs != 1 || gets[""] != 1 || gets["200"] != 2 || gets["400"] != 1 {
		t.Fatal(stats, gets, repairs)
	}
	d, err := snapshotDataset(data, n)
	if err != nil {
		t.Fatal(err)
	}
	var input conclusionDatasetInput
	if err = d.appendRecords(&input); err != nil || len(input.Rows) != 1 || input.Rows[0]["sum"] != json.Number("180300") {
		t.Fatal(input.Rows, err)
	}
}

// A failed fill stays absent. Cached data and conclusion projections replay the
// same integer value and remain isolated across credentials, parameters and grants.
func TestProcessedArtifactRedisIsolation(t *testing.T) {
	s := &Server{dailyCache: testDailyRedis(t)}
	ctx := t.Context()
	rq := &request{tenant: &tenantState{ID: randomToken()}, account: session{user: "reader"}, apiKeyID: "k"}
	now := time.Now()
	slot := s.processedSlot(rq, now, "published", "actor", "version", "params", "grant")
	defer slot.client.Del(context.Background(), slot.key)
	valid := func(d datasetSnapshot) bool { return d.Meta != nil }
	_, _, err := reuseProcessed(ctx, slot, func() (datasetSnapshot, error) { return datasetSnapshot{}, errors.New("incomplete source") }, valid)
	if err == nil {
		t.Fatal("failed source was accepted")
	}
	snapshot, status, err := reuseProcessed(ctx, slot, func() (datasetSnapshot, error) {
		return snapshotDataset(body{"records": []body{{"data": body{"id": json.Number("9007199254740993")}}}, "conclusions": []body{}}, 1)
	}, valid)
	if err != nil || status != "MISS" || snapshot.Count != 1 {
		t.Fatal(status, err)
	}
	replayed, status, err := reuseProcessed(ctx, slot, func() (datasetSnapshot, error) {
		t.Fatal("read source on downstream hit")
		return datasetSnapshot{}, nil
	}, valid)
	var d conclusionDatasetInput
	if err != nil || status != "HIT" || replayed.appendRecords(&d) != nil || d.Rows[0]["id"] != json.Number("9007199254740993") {
		t.Fatal(status, d, err)
	}
	for _, inputs := range [][]any{{"version", "other", "grant"}, {"version", "params", "restricted"}} {
		if slot.key == s.processedSlot(rq, now, "published", "actor", inputs...).key {
			t.Fatal("scope collision")
		}
	}
	rq.apiKeyID = "other"
	if slot.key == s.processedSlot(rq, now, "published", "actor", "version", "params", "grant").key {
		t.Fatal("key collision")
	}
}

// The report author receives examples only. The reducer sees both full datasets,
// with independent one-based evidence offsets and exact values attached by Go.
func TestChunkConclusionIncludesLateRowsFromBothDatasets(t *testing.T) {
	const script = "report"
	var seen []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "processed-conclusion") {
			var in struct {
				Mode     string
				Datasets []conclusionDatasetInput
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			if in.Mode != "plan-chunks" || len(in.Datasets) != 2 || len(in.Datasets[0].Rows) != 2 {
				t.Error("large data reached the author")
			}
			_ = json.NewEncoder(w).Encode(body{"script": script})
			return
		}
		var in struct {
			Dataset string
			Rows    []body
			Offset  int
			State   map[string]int
			Done    bool
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		if in.State == nil {
			in.State = map[string]int{}
		}
		if in.Done {
			if in.State["d1"] != 550 || in.State["d2"] != 600 {
				t.Error(in.State)
			}
			report := processedReportCandidate{Title: "末项", Sections: []topicConclusionBlock{{Heading: "来源", Layout: "bullets", Items: []string{"两套结果的末项"}}}, References: []processedCitation{{"d1", 550}, {"d2", 600}}}
			_ = json.NewEncoder(w).Encode(body{"sha256": scriptDigest(script), "report": report})
			return
		}
		if in.Offset != in.State[in.Dataset] {
			t.Errorf("offset %d for %s", in.Offset, in.Dataset)
		}
		in.State[in.Dataset] += len(in.Rows)
		seen = append(seen, in.Dataset)
		_ = json.NewEncoder(w).Encode(body{"sha256": scriptDigest(script), "state": in.State})
	}))
	defer server.Close()
	s := new(Server)
	if err := s.ConfigurePiAgent(server.URL, "test"); err != nil {
		t.Fatal(err)
	}
	inputs := []conclusionDatasetInput{{Dataset: "api", Section: "part", Name: "接口"}, {Dataset: "db", Section: "part", Name: "数据库"}}
	for i, n := range []int{550, 600} {
		for j := 1; j <= n; j++ {
			inputs[i].Rows = append(inputs[i].Rows, body{"n": j})
		}
	}
	report, err := s.synthesizeProcessed(t.Context(), "比对", "引用末项", inputs)
	if err != nil || report == nil || len(seen) != 6 || len(report.Evidence) != 2 || report.Evidence[0].Data["n"] != 550 || report.Evidence[1].Data["n"] != 600 || report.Evidence[1].DatasetID != "db" {
		t.Fatal(report, seen, err)
	}
}
