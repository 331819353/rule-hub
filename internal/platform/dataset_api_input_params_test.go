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
	if err := server.applyDatasetAPIInputParams(rq, &cfg, "daily", params); err != nil {
		t.Fatal(err)
	}
	if got := cfg.APIInputValues["/area"]; got != "华东,2026" {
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
	if err := server.applyDatasetAPIInputParams(rq, &cfg, "daily", map[string]any{"area": "华东"}); err != nil {
		t.Fatal(err)
	}
	if got := cfg.APIInputValues["/area"]; got != "华东" {
		t.Fatalf("absent parameter left %#v, want 华东", got)
	}
	if _, present := cfg.APIInputValues["/year"]; present {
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
	if err := server.applyDatasetAPIInputParams(rq, &cfg, "daily", params); err != nil {
		t.Fatal(err)
	}
	if got := cfg.APIInputValues["/area"]; got != "华东,华北,2026" {
		t.Fatalf("flattened value = %#v, want 华东,华北,2026", got)
	}
}

// A stale reference is a configuration error, not a silently dropped input.
func TestDatasetAPIInputParamsReportUnavailableParameter(t *testing.T) {
	server := &Server{}
	rq := &request{tenant: apiInputParamsTenant()}
	cfg := apiInputParamsConfig([]engine.DatasetAPIInputParam{
		{Input: "/area", ParameterIDs: []string{"param_missing"}},
	})
	err := server.applyDatasetAPIInputParams(rq, &cfg, "daily", map[string]any{"area": "华东"})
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

// One input cannot both filter rows and receive parameter values: the joined value
// would replace the filter members.
func TestDatasetAPIInputParamsRejectInputAlsoFiltered(t *testing.T) {
	cfg := engine.Config{Datasets: []engine.Dataset{{
		DatasetID: "daily", SourceID: "src_daily", TableID: "tbl_daily",
		APIInputFilters: []engine.DatasetAPIInputFilter{{Input: "/area",
			Values: []engine.DatasetAPIInputValue{{Fixed: "华东"}}}},
		APIInputParams: []engine.DatasetAPIInputParam{{Input: "/area", ParameterIDs: []string{"param_area"}}},
	}}}
	issues := engine.AgentConfigIssues(cfg)
	want := "/config/datasets/0/apiInputParams/0/input"
	for _, issue := range issues {
		if issue.Field == want {
			return
		}
	}
	t.Fatalf("an input configured twice must be reported at %s, got %+v", want, issues)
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
