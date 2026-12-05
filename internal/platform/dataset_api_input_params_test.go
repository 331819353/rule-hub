package platform

import (
	"encoding/json"
	"reflect"
	"testing"

	"rulehub/internal/engine"
)

func apiInputParamsTenant() *tenantState {
	return &tenantState{ParameterAssets: map[string]parameterAsset{
		"param_area": {ID: "param_area", Code: "area", Name: "区域", Type: "string"},
		"param_year": {ID: "param_year", Code: "year", Name: "年份", Type: "string"},
	}}
}

func apiInputParamsConfig(params []engine.DatasetAPIInputParam) engine.Config {
	return engine.Config{Datasets: []engine.Dataset{{
		DatasetID: "daily", SourceID: "src_daily", TableID: "tbl_daily", APIInputParams: params,
	}}}
}

// A controllable input lists its library parameters in the configured order and the
// request sends them as the single comma-joined value the upstream reads.
func TestDatasetAPIInputParamsJoinValuesInConfiguredOrder(t *testing.T) {
	server := &Server{}
	rq := &request{tenant: apiInputParamsTenant()}
	cfg := apiInputParamsConfig([]engine.DatasetAPIInputParam{
		{Input: "/area", ParameterIDs: []string{"param_area", "param_year"}},
	})
	params := map[string]any{"year": "2026", "area": "华东"}
	resolved, err := server.datasetQueryConfig(rq, cfg, "daily", params)
	if err != nil {
		t.Fatal(err)
	}
	if got := resolved.APIInputValues["/area"]; got != "华东,2026" {
		t.Fatalf("joined value = %#v, want 华东,2026", got)
	}
}

// Only parameters the caller supplied reach the input, so an omitted optional value
// leaves no empty member behind.
func TestDatasetAPIInputParamsSkipAbsentParameters(t *testing.T) {
	server := &Server{}
	rq := &request{tenant: apiInputParamsTenant()}
	cfg := apiInputParamsConfig([]engine.DatasetAPIInputParam{
		{Input: "/area", ParameterIDs: []string{"param_area", "param_year"}},
		{Input: "/year", ParameterIDs: []string{"param_year"}},
	})
	resolved, err := server.datasetQueryConfig(rq, cfg, "daily", map[string]any{"area": "华东"})
	if err != nil {
		t.Fatal(err)
	}
	if got := resolved.APIInputValues["/area"]; got != "华东" {
		t.Fatalf("absent parameter left %#v, want 华东", got)
	}
	if _, present := resolved.APIInputValues["/year"]; present {
		t.Fatal("an input without any supplied parameter must not be sent")
	}
}

// A list value keeps every member, so a multi-value parameter still narrows upstream.
func TestDatasetAPIInputParamsFlattenListValues(t *testing.T) {
	server := &Server{}
	rq := &request{tenant: apiInputParamsTenant()}
	cfg := apiInputParamsConfig([]engine.DatasetAPIInputParam{
		{Input: "/area", ParameterIDs: []string{"param_area", "param_year"}},
	})
	params := map[string]any{"area": []any{"华东", "华北"}, "year": "2026"}
	resolved, err := server.datasetQueryConfig(rq, cfg, "daily", params)
	if err != nil {
		t.Fatal(err)
	}
	if got := resolved.APIInputValues["/area"]; got != "华东,华北,2026" {
		t.Fatalf("flattened value = %#v, want 华东,华北,2026", got)
	}
}

// A range is one member of a joined query input, with the same numeric and
// boundary representation used by a direct upstream range binding.
func TestDatasetAPIInputParamsJoinRangeAsJSON(t *testing.T) {
	rq := &request{tenant: apiInputParamsTenant()}
	rq.tenant.ParameterAssets["amount"] = parameterAsset{ID: "amount", Code: "amount", Type: "decimal", Shape: "range"}
	cfg := apiInputParamsConfig([]engine.DatasetAPIInputParam{{Input: "/scope", ParameterIDs: []string{"param_area", "amount"}}})
	value := searchRange{Min: "0.0000000000001", Max: "25", ExclusiveMax: true}
	var server Server
	resolved, err := server.datasetQueryConfig(rq, cfg, "daily", map[string]any{"area": "north", "amount": value})
	if err != nil || resolved.APIInputValues["/scope"] != `north,{"min":0.0000000000001,"max":25,"exclusiveMax":true}` {
		t.Fatalf("joined range = %v (%v)", resolved.APIInputValues, err)
	}
}

// A stale reference is a configuration error, not a silently dropped input.
func TestDatasetAPIInputParamsReportUnavailableParameter(t *testing.T) {
	server := &Server{}
	rq := &request{tenant: apiInputParamsTenant()}
	cfg := apiInputParamsConfig([]engine.DatasetAPIInputParam{
		{Input: "/area", ParameterIDs: []string{"param_missing"}},
	})
	_, err := server.datasetQueryConfig(rq, cfg, "daily", map[string]any{"area": "华东"})
	if err == nil || asProblem(err).Message == "" {
		t.Fatalf("a missing parameter must be reported, got %v", err)
	}
}

// Configuration round-trips so the editor reloads exactly what the author saved.
func TestDatasetAPIInputParamsRoundTrip(t *testing.T) {
	cfg := apiInputParamsConfig([]engine.DatasetAPIInputParam{
		{Input: "/area", ParameterIDs: []string{"param_area", "param_year"}},
	})
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	again, err := engine.DecodeConfig(raw)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(again.Datasets[0].APIInputParams, cfg.Datasets[0].APIInputParams) {
		t.Fatalf("round trip lost the configuration: %+v", again.Datasets[0].APIInputParams)
	}
}

// A unified parameter may already own the same input position. Both sources feed
// one comma-joined value, so the dataset's controllable player must append
// instead of replacing the caller's value.
func TestDatasetAPIInputParamsAppendUnifiedValueAtSharedInput(t *testing.T) {
	s := &Server{}
	rq := &request{tenant: apiInputParamsTenant()}
	cfg := apiInputParamsConfig([]engine.DatasetAPIInputParam{
		{Input: "/paracollections", ParameterIDs: []string{"param_year"}},
	})
	cfg.APIInputValues = map[string]any{"/paracollections": "FY26"}
	resolved, err := s.datasetQueryConfig(rq, cfg, "daily", map[string]any{"year": "2026"})
	if got := resolved.APIInputValues["/paracollections"]; err != nil || got != "FY26,2026" {
		t.Fatalf("shared input = %#v (%v), want FY26,2026", got, err)
	}
	if cfg.APIInputValues["/paracollections"] != "FY26" {
		t.Fatalf("the shared configuration was mutated: %v", cfg.APIInputValues)
	}
}

// A structured unified value already describes the whole position, so a
// comma-joined member cannot be appended to it.
func TestDatasetAPIInputParamsKeepStructuredUnifiedValue(t *testing.T) {
	s := &Server{}
	rq := &request{tenant: apiInputParamsTenant()}
	cfg := apiInputParamsConfig([]engine.DatasetAPIInputParam{
		{Input: "/scope", ParameterIDs: []string{"param_year"}},
	})
	structured := map[string]any{"min": "1", "max": "9"}
	cfg.APIInputValues = map[string]any{"/scope": structured}
	resolved, err := s.datasetQueryConfig(rq, cfg, "daily", map[string]any{"year": "2026"})
	if got := resolved.APIInputValues["/scope"]; err != nil || !reflect.DeepEqual(got, structured) {
		t.Fatalf("structured input = %#v (%v), want the caller's document", got, err)
	}
}

// The caller's unified value, the dataset's controllable binding and the
// dataset's own filter all reach one position in that order.
func TestDatasetAPIInputParamsMergeUnifiedControllableAndFilter(t *testing.T) {
	s := &Server{}
	rq := &request{tenant: apiInputParamsTenant()}
	cfg := apiInputParamsConfig([]engine.DatasetAPIInputParam{
		{Input: "/paracollections", ParameterIDs: []string{"param_year"}},
	})
	cfg.Datasets[0].APIInputFilters = []engine.DatasetAPIInputFilter{{Input: "/paracollections",
		Values: []engine.DatasetAPIInputValue{{Fixed: "east"}}}}
	cfg.APIInputValues = map[string]any{"/paracollections": "FY26"}
	resolved, err := s.datasetQueryConfig(rq, cfg, "daily", map[string]any{"year": "2026"})
	if got := resolved.APIInputValues["/paracollections"]; err != nil || got != "east,FY26,2026" {
		t.Fatalf("merged input = %#v (%v), want east,FY26,2026", got, err)
	}
}

// Each dataset may filter and bind the same input. Resolving one dataset must
// preserve the other's values even when they share a source, table and asset.
func TestDatasetAPIInputParamsShareFiltersAndAssetsAcrossDatasets(t *testing.T) {
	s := &Server{}
	rq := &request{tenant: apiInputParamsTenant()}
	cfg := apiInputParamsConfig([]engine.DatasetAPIInputParam{{Input: "/area", ParameterIDs: []string{"param_area"}}})
	second := cfg.Datasets[0]
	second.DatasetID = "monthly"
	cfg.Datasets = append(cfg.Datasets, second)
	for i, fixed := range []string{"east", "west"} {
		cfg.Datasets[i].APIInputFilters = []engine.DatasetAPIInputFilter{{Input: "/area",
			Values: []engine.DatasetAPIInputValue{{Fixed: fixed}, {ParameterID: "param_year"}}}}
	}
	if issues := engine.AgentConfigIssues(cfg); len(issues) != 0 {
		t.Fatalf("shared position rejected: %+v", issues)
	}
	cfg.APIParameterValues = map[string]any{"area": "north", "year": "2026"}
	cfg.APIInputValues = map[string]any{"/other": "keep"}
	for i, fixed := range []string{"east", "west"} {
		resolved, err := s.datasetQueryConfig(rq, cfg, cfg.Datasets[i].DatasetID, nil)
		want := fixed + ",2026,north"
		if err != nil || !reflect.DeepEqual(resolved.APIInputValues["/area"], want) {
			t.Fatalf("dataset %d, got %v (%v), want %v", i, resolved.APIInputValues, err, want)
		}
	}
	if len(cfg.APIInputValues) != 1 {
		t.Fatalf("request mutated shared input defaults: %v", cfg.APIInputValues)
	}
}

// Parameters already used by an author's datasets remain visible in the linked
// picker and count as dependencies even when the unit has no field bindings.
func TestDatasetParameterReferencesStayVisibleAcrossCards(t *testing.T) {
	cfg := apiInputParamsConfig([]engine.DatasetAPIInputParam{{Input: "/area", ParameterIDs: []string{"param_area"}}})
	cfg.Datasets[0].APIInputFilters = []engine.DatasetAPIInputFilter{{Input: "/area",
		Values: []engine.DatasetAPIInputValue{{ParameterID: "param_year"}}}}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	unit := &object{OwnerID: "author", Config: raw}
	rq := &request{account: session{user: "author"}, tenant: apiInputParamsTenant()}
	rq.tenant.Resources = map[string]map[string]*object{"scenes": {"orders": unit}}
	linked := rq.linkedParameterIDs()
	for _, id := range []string{"param_area", "param_year"} {
		if !linked[id] || len(parameterAssetReferences(rq, id)) != 1 {
			t.Fatalf("dataset parameter %s missing from picker or dependencies", id)
		}
	}
	rq.account.user = "other"
	if got := rq.linkedParameterIDs(); len(got) != 0 {
		t.Fatalf("unrelated author inherited links: %v", got)
	}
}

// An input is described once: a parameter binding and a joined list cannot both own
// the same controllable input.
func TestDatasetAPIInputParamsRejectInputAlsoBoundToAParameter(t *testing.T) {
	cfg := engine.Config{Datasets: []engine.Dataset{{
		DatasetID: "daily", SourceID: "src_daily", TableID: "tbl_daily",
		APIInputParams: []engine.DatasetAPIInputParam{{Input: "/paracollections", ParameterIDs: []string{"param_year", "param_subject"}}},
	}}, UnifiedParameterBindings: []engine.UnifiedParameterBinding{{
		ParameterID: "param_year",
		Bindings:    []engine.UnifiedParameterFieldBinding{{DatasetID: "daily", APIInput: "/paracollections"}},
	}}}
	issues := engine.AgentConfigIssues(cfg)
	want := "/config/datasets/0/apiInputParams/0/input"
	for _, issue := range issues {
		if issue.Field == want {
			return
		}
	}
	t.Fatalf("a joined input that is also bound directly must be reported at %s, got %+v", want, issues)
}

// A dataset states its own value for a parameter the caller omitted, so a unit
// preview and a release trial read the dataset's own scope.
func TestDatasetAPIInputDefaultFillsAnOmittedParameter(t *testing.T) {
	server := &Server{}
	rq := &request{tenant: apiInputParamsTenant()}
	cfg := apiInputParamsConfig([]engine.DatasetAPIInputParam{
		{Input: "/area", ParameterIDs: []string{"param_area"}, Defaults: map[string]any{"param_area": "east"}},
	})
	resolved, err := server.datasetQueryConfig(rq, cfg, "daily", nil)
	if err != nil || resolved.APIInputValues["/area"] != "east" {
		t.Fatalf("dataset default = %#v (%v), want east", resolved.APIInputValues["/area"], err)
	}
}

// The caller still decides: a supplied value replaces the dataset default.
func TestDatasetAPIInputDefaultYieldsToTheCaller(t *testing.T) {
	server := &Server{}
	rq := &request{tenant: apiInputParamsTenant()}
	cfg := apiInputParamsConfig([]engine.DatasetAPIInputParam{
		{Input: "/area", ParameterIDs: []string{"param_area"}, Defaults: map[string]any{"param_area": "east"}},
	})
	resolved, err := server.datasetQueryConfig(rq, cfg, "daily", map[string]any{"area": "west"})
	if err != nil || resolved.APIInputValues["/area"] != "west" {
		t.Fatalf("caller value = %#v (%v), want west", resolved.APIInputValues["/area"], err)
	}
}

// A dataset default is more specific than the parameter's own default, so it
// wins for this dataset while other datasets keep the catalog value.
func TestDatasetAPIInputDefaultOverridesTheAssetDefault(t *testing.T) {
	server := &Server{}
	rq := &request{tenant: apiInputParamsTenant()}
	rq.tenant.ParameterAssets["param_area"] = parameterAsset{ID: "param_area", Code: "area", Name: "区域", Type: "string", Default: json.RawMessage(`"north"`)}
	cfg := apiInputParamsConfig([]engine.DatasetAPIInputParam{
		{Input: "/area", ParameterIDs: []string{"param_area"}, Defaults: map[string]any{"param_area": "east"}},
	})
	second := cfg.Datasets[0]
	second.DatasetID = "monthly"
	second.APIInputParams = []engine.DatasetAPIInputParam{{Input: "/area", ParameterIDs: []string{"param_area"}}}
	cfg.Datasets = append(cfg.Datasets, second)

	// The catalog default reaches the request through the unit preview, which
	// leaves it out for a dataset that states its own.
	selected, ok := cfg.ForDataset("daily")
	if !ok {
		t.Fatal("dataset not found")
	}
	selected.APIParameterValues = map[string]any{}
	resolved, err := server.datasetQueryConfig(rq, selected, "daily", nil)
	if err != nil || resolved.APIInputValues["/area"] != "east" {
		t.Fatalf("dataset default = %#v (%v), want east", resolved.APIInputValues["/area"], err)
	}

	other, _ := cfg.ForDataset("monthly")
	other.APIParameterValues = map[string]any{"area": "north"}
	resolved, err = server.datasetQueryConfig(rq, other, "monthly", nil)
	if err != nil || resolved.APIInputValues["/area"] != "north" {
		t.Fatalf("catalog default = %#v (%v), want north", resolved.APIInputValues["/area"], err)
	}
}

// A default of the wrong type is a configuration error, not a silent skip.
func TestDatasetAPIInputDefaultRejectsAnInvalidValue(t *testing.T) {
	server := &Server{}
	rq := &request{tenant: apiInputParamsTenant()}
	rq.tenant.ParameterAssets["param_year"] = parameterAsset{ID: "param_year", Code: "year", Name: "年份", Type: "integer"}
	cfg := apiInputParamsConfig([]engine.DatasetAPIInputParam{
		{Input: "/year", ParameterIDs: []string{"param_year"}, Defaults: map[string]any{"param_year": "not-a-number"}},
	})
	if _, err := server.datasetQueryConfig(rq, cfg, "daily", nil); err == nil {
		t.Fatal("an invalid dataset default was accepted")
	}
}
