package platform

import (
	"reflect"
	"testing"

	"rulehub/internal/apiconnection"
	"rulehub/internal/engine"
)

// apiInputTenant registers an interface source whose fixed query exposes /area.
// The live scope is pre-populated, as it is when the console loads the source.
func apiInputTenant(table engine.Table) *tenantState {
	return &tenantState{
		Sources: map[string]sourceRegistration{table.SourceID: {ID: table.SourceID,
			API: &apiconnection.Config{QueryInputs: []string{"/area"}}}},
		ResultRegistrations: map[string]resultRegistration{table.ID: {
			Table: table, API: &apiconnection.ResultEndpoint{}}},
		ParameterAssets: map[string]parameterAsset{
			"param_area": {ID: "param_area", Code: "area", Name: "区域", Type: "string"},
		},
	}
}

func apiInputDatasetFilterConfig(filters []engine.DatasetAPIInputFilter) engine.Config {
	return engine.Config{Name: "每日工单", Datasets: []engine.Dataset{{
		DatasetID: "daily", SourceID: "src_daily", TableID: "tbl_daily", APIInputFilters: filters,
	}}}
}

// Interface datasets narrow their rows with request inputs. Positions and parameters
// are resolved against the live source and tenant, so a stale reference is reported
// instead of silently reading unfiltered rows.
func TestValidateSceneConfigChecksDatasetAPIInputFilters(t *testing.T) {
	table := engine.Table{ID: "tbl_daily", SourceID: "src_daily", Kind: "apiResult", SortKeyFieldIDs: []string{"id"},
		Fields: []engine.Field{{ID: "id", Alias: "id", Type: "string"}}}
	cases := []struct {
		name      string
		filter    engine.DatasetAPIInputFilter
		wantField string
	}{
		{"fixed value", engine.DatasetAPIInputFilter{Input: "/area", Values: []engine.DatasetAPIInputValue{{Fixed: "east"}}}, ""},
		{"parameter", engine.DatasetAPIInputFilter{Input: "/area", Values: []engine.DatasetAPIInputValue{{ParameterID: "param_area"}}}, ""},
		{"unknown position", engine.DatasetAPIInputFilter{Input: "/missing", Values: []engine.DatasetAPIInputValue{{Fixed: "east"}}},
			"/config/datasets/0/apiInputFilters/0/input"},
		{"unknown parameter", engine.DatasetAPIInputFilter{Input: "/area", Values: []engine.DatasetAPIInputValue{{ParameterID: "param_gone"}}},
			"/config/datasets/0/apiInputFilters/0/values/0/parameterId"},
	}
	for _, test := range cases {
		s := &Server{tables: map[string]engine.Table{}}
		rq := &request{tenant: apiInputTenant(table), apiInputScopes: map[string][]string{"src_daily": {"/area"}}}
		err := s.validateSceneConfig(rq, apiInputDatasetFilterConfig([]engine.DatasetAPIInputFilter{test.filter}))
		if test.wantField == "" {
			if err != nil {
				t.Fatalf("%s: a valid filter should be accepted: %v %+v", test.name, err, asProblem(err).Issues)
			}
			continue
		}
		p := asProblem(err)
		if err == nil || len(p.Issues) == 0 || p.Issues[0].Field != test.wantField {
			t.Fatalf("%s: expected an issue at %s, got %+v", test.name, test.wantField, err)
		}
	}
}

// An ordinary table filter stays a predicate: request inputs only exist on interface
// datasets, so accepting them would store a filter that never runs.
func TestValidateSceneConfigRejectsAPIInputFiltersOnLocalTables(t *testing.T) {
	table := engine.Table{ID: "tbl_daily", SourceID: "src_daily", SortKeyFieldIDs: []string{"id"},
		Fields: []engine.Field{{ID: "id", Alias: "id", Type: "string"}}}
	s := &Server{tables: map[string]engine.Table{table.ID: table}}
	rq := &request{tenant: &tenantState{}}
	err := s.validateSceneConfig(rq, apiInputDatasetFilterConfig([]engine.DatasetAPIInputFilter{
		{Input: "/area", Values: []engine.DatasetAPIInputValue{{Fixed: "east"}}},
	}))
	if p := asProblem(err); err == nil || p.Issues[0].Field != "/config/datasets/0/apiInputFilters" {
		t.Fatalf("a local table accepted API input filters: %+v", err)
	}
}

// A fixed field may carry several values separated by commas, which upstream reads as
// repeated parameters exactly like several separate entries.
func TestDatasetAPIInputFilterFixedValueSplitsOnCommas(t *testing.T) {
	s := &Server{}
	rq := &request{tenant: &tenantState{ParameterAssets: map[string]parameterAsset{}}}
	cfg := apiInputDatasetFilterConfig([]engine.DatasetAPIInputFilter{
		{Input: "/area", Values: []engine.DatasetAPIInputValue{{Fixed: " east , west ,, north "}}},
	})
	if err := s.applyDatasetAPIInputFilters(rq, &cfg, "daily", map[string]any{}); err != nil {
		t.Fatal(err)
	}
	if want := []any{"east", "west", "north"}; !reflect.DeepEqual(cfg.APIInputValues["/area"], want) {
		t.Fatalf("a comma-separated field resolved to %+v, want %+v", cfg.APIInputValues["/area"], want)
	}
}

// A dataset filter narrows rows; a unified parameter carries the caller's value. When
// both name one position the request keeps both members, so the stored filter never
// hides what the caller asked for.
func TestDatasetAPIInputFilterJoinsUnifiedParameterOnTheSameInput(t *testing.T) {
	s := &Server{}
	rq := &request{tenant: &tenantState{ParameterAssets: map[string]parameterAsset{
		"param_area": {ID: "param_area", Code: "area", Name: "区域", Type: "string"},
	}}}
	cfg := apiInputDatasetFilterConfig([]engine.DatasetAPIInputFilter{
		{Input: "/area", Values: []engine.DatasetAPIInputValue{{Fixed: "east"}}},
		{Input: "/week", Values: []engine.DatasetAPIInputValue{{Fixed: "2026-W01"}}},
	})
	// Unified parameters already wrote their own values, as CheckQuery leaves them.
	cfg.APIInputValues = map[string]any{"/area": "west", "/week": []any{"2026-W02", "2026-W03"}}
	merged, err := s.datasetQueryConfig(rq, cfg, "daily", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"/area": []any{"west", "east"},
		"/week": []any{"2026-W02", "2026-W03", "2026-W01"},
	}
	if !reflect.DeepEqual(merged.APIInputValues, want) {
		t.Fatalf("shared inputs merged to %+v, want %+v", merged.APIInputValues, want)
	}
}

// A structured unified value cannot be repeated upstream, so it is not joined with a
// filter value.
func TestDatasetAPIInputFilterKeepsStructuredUnifiedValue(t *testing.T) {
	s := &Server{}
	rq := &request{tenant: &tenantState{ParameterAssets: map[string]parameterAsset{}}}
	cfg := apiInputDatasetFilterConfig([]engine.DatasetAPIInputFilter{
		{Input: "/range", Values: []engine.DatasetAPIInputValue{{Fixed: "ignored"}}},
	})
	cfg.APIInputValues = map[string]any{"/range": searchRange{Min: "1"}}
	merged, err := s.datasetQueryConfig(rq, cfg, "daily", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if got := merged.APIInputValues["/range"]; !reflect.DeepEqual(got, searchRange{Min: "1"}) {
		t.Fatalf("a structured unified value became %+v", got)
	}
}

// The dataset's own values are resolved at read time and merged with the ones unified
// parameters produced. Several members become an array, one member stays scalar.
func TestApplyDatasetAPIInputFiltersResolvesFixedAndParameterValues(t *testing.T) {
	s := &Server{}
	rq := &request{tenant: &tenantState{ParameterAssets: map[string]parameterAsset{
		"param_area": {ID: "param_area", Code: "area", Name: "区域", Type: "string"},
		"param_week": {ID: "param_week", Code: "week", Name: "周", Type: "string"},
	}}}
	cfg := apiInputDatasetFilterConfig([]engine.DatasetAPIInputFilter{
		{Input: "/area", Values: []engine.DatasetAPIInputValue{{Fixed: "east"}, {ParameterID: "param_area"}}},
		{Input: "/week", Values: []engine.DatasetAPIInputValue{{ParameterID: "param_week"}}},
		{Input: "/empty", Values: []engine.DatasetAPIInputValue{{ParameterID: "param_week"}}},
	})
	cfg.APIInputValues = map[string]any{"/page": "1"}
	params := map[string]any{"area": []any{"west", "north"}, "week": "2026-W49"}
	if err := s.applyDatasetAPIInputFilters(rq, &cfg, "daily", params); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"/page":  "1",
		"/area":  []any{"east", "west", "north"},
		"/week":  "2026-W49",
		"/empty": "2026-W49",
	}
	if !reflect.DeepEqual(cfg.APIInputValues, want) {
		t.Fatalf("dataset inputs resolved to %+v, want %+v", cfg.APIInputValues, want)
	}
}

func TestApplyDatasetAPIInputFiltersSkipsAbsentParameters(t *testing.T) {
	s := &Server{}
	rq := &request{tenant: &tenantState{ParameterAssets: map[string]parameterAsset{
		"param_area": {ID: "param_area", Code: "area", Name: "区域", Type: "string"},
	}}}
	cfg := apiInputDatasetFilterConfig([]engine.DatasetAPIInputFilter{
		{Input: "/area", Values: []engine.DatasetAPIInputValue{{ParameterID: "param_area"}}},
	})
	if err := s.applyDatasetAPIInputFilters(rq, &cfg, "daily", map[string]any{}); err != nil {
		t.Fatal(err)
	}
	if len(cfg.APIInputValues) != 0 {
		t.Fatalf("an absent parameter value wrote %+v instead of leaving the input alone", cfg.APIInputValues)
	}

	cfg = apiInputDatasetFilterConfig([]engine.DatasetAPIInputFilter{
		{Input: "/area", Values: []engine.DatasetAPIInputValue{{ParameterID: "param_removed"}}},
	})
	if err := s.applyDatasetAPIInputFilters(rq, &cfg, "daily", map[string]any{}); err == nil {
		t.Fatal("a removed parameter should be reported instead of reading unfiltered rows")
	}
}

// The query path hands over a copy of the configuration, so the resolved inputs
// must land in the shared map rather than a fresh one the caller never sees.
func TestApplyDatasetAPIInputFiltersReachesTheCallersMap(t *testing.T) {
	s := &Server{}
	rq := &request{tenant: &tenantState{ParameterAssets: map[string]parameterAsset{}}}
	cfg := apiInputDatasetFilterConfig([]engine.DatasetAPIInputFilter{
		{Input: "/area", Values: []engine.DatasetAPIInputValue{{Fixed: "east"}, {Fixed: "west"}}},
	})
	caller, err := s.datasetQueryConfig(rq, cfg, "daily", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if got := caller.APIInputValues["/area"]; !reflect.DeepEqual(got, []any{"east", "west"}) {
		t.Fatalf("the caller's inputs are %+v, want the two fixed values", got)
	}
}
