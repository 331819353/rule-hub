package engine

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestForDatasetProjectsLegacyAndExplicitSelections(t *testing.T) {
	details, daily := FixtureTables()[0], FixtureTables()[1]
	cfg := FixtureConfig(details.ID)
	if legacy, ok := cfg.ForDataset(""); !ok || !reflect.DeepEqual(legacy, cfg) {
		t.Fatal("the default legacy scene did not retain its execution configuration")
	}
	if _, ok := cfg.ForDataset("details"); ok {
		t.Fatal("a named dataset was accepted in a legacy scene")
	}
	filter := &Condition{FieldID: "fld_daily_count", Operator: "gte", Value: 2}
	cfg.Datasets = []Dataset{
		{DatasetID: "details", Name: "工单明细", SourceID: details.SourceID, TableID: details.ID},
		{DatasetID: "daily", Name: "每日统计", SourceID: daily.SourceID, TableID: daily.ID, Filter: filter},
	}
	primary, ok := cfg.ForDataset("")
	if !ok || primary.DataScope.TableID != details.ID || primary.DataScope.FixedFilter != nil ||
		!reflect.DeepEqual(primary.Columns, cfg.Columns) || !reflect.DeepEqual(primary.LogicRules, cfg.LogicRules) ||
		!reflect.DeepEqual(primary.ParameterBindings, cfg.ParameterBindings) {
		t.Fatal("primary dataset did not preserve its compatible rules and replace the filter")
	}
	if _, ok := cfg.ForDataset("missing"); ok {
		t.Fatal("a missing dataset was selected")
	}

	secondary, ok := cfg.ForDataset("daily")
	if !ok || secondary.DataScope.TableID != daily.ID || secondary.DataScope.FixedFilter != filter ||
		len(secondary.Columns)+len(secondary.LogicRules)+len(secondary.StyleRules)+len(secondary.DerivedFields)+
			len(secondary.ParameterBindings)+len(secondary.ParameterConstraints) != 0 || secondary.DataScope.BusinessTimeZone != "" {
		t.Fatal("legacy presentation or runtime rules leaked into the secondary dataset")
	}
	if cfg.DataScope.TableID != details.ID || cfg.DataScope.FixedFilter == nil {
		t.Fatal("projection mutated the original configuration")
	}

	opts := Options{OrganizationIDs: []string{"org_a"}, ReadableFieldIDs: []string{"fld_daily_count", "fld_daily_stat_date"},
		PublicFieldIDs: []string{"fld_daily_count"}}
	result := executeFixture(t, secondary, daily, nil, opts)
	if len(result.Columns) != 1 || result.Columns[0].Field != "ticketCount" || len(result.Rows) == 0 {
		t.Fatalf("secondary dataset projected incorrect columns: %+v", result)
	}
	for _, row := range result.Rows {
		if len(row.Data) != 1 || row.Data["ticketCount"].(int64) < 2 {
			t.Fatalf("wrong filter or returned data: %+v", row)
		}
	}
}

func TestEmptyDatasetSelectionDoesNotReopenLegacyScope(t *testing.T) {
	cfg := FixtureConfig(FixtureTables()[0].ID)
	cfg.Datasets = []Dataset{}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	reloaded, err := DecodeConfig(raw)
	if err != nil || reloaded.Datasets == nil {
		t.Fatalf("explicit empty dataset list did not survive a round trip: %v", err)
	}
	if _, ok := reloaded.ForDataset(""); ok {
		t.Fatal("empty dataset list unexpectedly selected the legacy table")
	}
	if issues := AgentConfigIssues(reloaded); len(issues) != 1 || issues[0].Field != "/config/datasets" {
		t.Fatalf("expected a data scope issue, got %+v", issues)
	}
}

func TestAgentConfigurationValidation(t *testing.T) {
	raw := json.RawMessage(`{
		"name":"工单分析","analysisMarkdown":"# 分析",
		"datasets":[{"datasetId":"tickets","sourceId":"src_tickets","tableId":"tbl_tickets"}],
		"agentLogicRules":[{"ruleId":"compare","name":"累计同比","type":"comparison","datasetId":"tickets",
		                    "weight":100,"enabled":true,"instruction":"比较累计同比","before":"12345","after":"12,345"}],
		"agentStyleRules":[{"ruleId":"outline","name":"重点数字","type":"highlight",
		                    "weight":0,"enabled":false,"instruction":"突出重点数字"}]
	}`)
	cfg, err := DecodeConfig(raw)
	if err != nil || len(AgentConfigIssues(cfg)) != 0 || cfg.AnalysisMarkdown != "# 分析" ||
		cfg.AgentLogicRules[0].After != "12,345" || cfg.AgentStyleRules[0].Enabled {
		t.Fatalf("valid agent configuration: %+v, %v", AgentConfigIssues(cfg), err)
	}
	datasetJSON, err := json.Marshal(cfg.Datasets[0])
	if err != nil || strings.Contains(string(datasetJSON), `"name"`) {
		t.Fatalf("an unnamed dataset must round-trip without a name: %s, %v", datasetJSON, err)
	}
	cfg.AnalysisMarkdown = strings.Repeat("中", maxAnalysisMarkdownBytes/3+1)
	cfg.Datasets = append(cfg.Datasets, Dataset{DatasetID: "tickets"})
	cfg.LogicRules = []Rule{{RuleID: "compare"}}
	cfg.AgentStyleRules[0] = AgentRule{RuleID: "compare", Name: " ", Type: "aggregation", RuleDatasetScope: RuleDatasetScope{DatasetID: "missing"}, Weight: 101}
	issues := AgentConfigIssues(cfg)
	found := make(map[string]bool, len(issues))
	for _, problem := range issues {
		found[problem.Field] = true
	}
	for _, field := range []string{
		"/config/analysisMarkdown", "/config/datasets/1/datasetId", "/config/datasets/1/sourceId",
		"/config/datasets/1/tableId", "/config/agentLogicRules/0/ruleId", "/config/agentStyleRules/0/ruleId", "/config/agentStyleRules/0/name",
		"/config/agentStyleRules/0/type", "/config/agentStyleRules/0/datasetId", "/config/agentStyleRules/0/weight",
		"/config/agentStyleRules/0/instruction",
	} {
		if !found[field] {
			t.Errorf("expected issue %s; got %+v", field, issues)
		}
	}
}

func TestDatasetAliasIsAcceptedAndBounded(t *testing.T) {
	cfg := FixtureConfig(FixtureTables()[0].ID)
	cfg.Datasets = []Dataset{{DatasetID: "details", Name: "工单明细", SourceID: "src", TableID: "tbl"},
		{DatasetID: "daily", Name: "每日统计", SourceID: "src", TableID: "tbl"}}
	if issues := AgentConfigIssues(cfg); len(issues) != 0 {
		t.Fatalf("distinct aliases must be accepted, got %+v", issues)
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	reloaded, err := DecodeConfig(raw)
	if err != nil || reloaded.Datasets[1].Name != "每日统计" {
		t.Fatalf("a dataset alias did not survive a round trip: %+v, %v", reloaded.Datasets, err)
	}
	cfg.Datasets[0].Name = "  工单明细 "
	cfg.Datasets[1].Name = strings.Repeat("中", maxDatasetNameRunes+1)
	issues := AgentConfigIssues(cfg)
	found := make(map[string]string, len(issues))
	for _, problem := range issues {
		found[problem.Field] = problem.Message
	}
	for _, field := range []string{"/config/datasets/0/name", "/config/datasets/1/name"} {
		if found[field] == "" {
			t.Errorf("expected an alias issue for %s; got %+v", field, issues)
		}
	}
}

func TestFieldComparisonFiltersRowsAndChecksBothPermissions(t *testing.T) {
	table := Table{ID: "scores", SortKeyFieldIDs: []string{"id"}, Fields: []Field{
		{ID: "id", Alias: "id", Type: "string"},
		{ID: "actual", Alias: "actual", Type: "integer", Nullable: true},
		{ID: "target", Alias: "target", Type: "integer", Nullable: true},
		{ID: "include", Alias: "include", Type: "boolean"},
	}}
	raw := json.RawMessage(`{"name":"成绩","datasets":[{"datasetId":"scores","name":"成绩","sourceId":"src_scores","tableId":"scores",
		"filter":{"all":[{"any":[{"fieldId":"actual","operator":"gt","rightFieldId":"target"},{"fieldId":"id","operator":"eq","value":"b"}]},
			{"fieldId":"include","operator":"eq","value":true}]}}]}`)
	cfg, err := DecodeConfig(raw)
	if err != nil {
		t.Fatal(err)
	}
	cfg, _ = cfg.ForDataset("scores")
	rows := []RawRow{
		{"id": "a", "actual": 12, "target": 10, "include": true},
		{"id": "b", "actual": 8, "target": 10, "include": true},
		{"id": "c", "actual": 12, "target": 10, "include": false},
		{"id": "d", "actual": 12, "target": nil, "include": true},
		{"id": "e", "actual": nil, "target": 10, "include": true},
		{"id": "f", "actual": 10, "target": 10, "include": true},
	}
	options := Options{ReadableFieldIDs: []string{"id"}}
	result, err := Execute(context.Background(), cfg, table, rows, nil, options)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Rows) != 2 || result.Rows[0].Data["id"] != "a" || result.Rows[1].Data["id"] != "b" ||
		len(result.Columns) != 1 {
		t.Fatalf("unexpected field comparison result: %+v", result)
	}
	options.UsableFieldIDs = []string{"actual", "id", "include"}
	if _, err := CheckQuery(cfg, table, nil, options); err == nil {
		t.Fatal("query used a right-hand field lacking permission")
	} else {
		var queryErr *Error
		if !errors.As(err, &queryErr) || queryErr.Code != "FORBIDDEN" {
			t.Fatalf("unexpected permission error: %v", err)
		}
	}
}

func TestInvalidFieldComparisonOperands(t *testing.T) {
	fields := map[string]Field{
		"value": {Type: "integer"}, "target": {Type: "integer"}, "label": {Type: "string"},
	}
	for _, tc := range []struct {
		name      string
		condition Condition
		wantPath  string
	}{
		{"missing", Condition{FieldID: "value", Operator: "eq", RightFieldID: "unknown"}, "/filter/rightFieldId"},
		{"mismatch", Condition{FieldID: "value", Operator: "eq", RightFieldID: "label"}, "/filter/rightFieldId"},
		{"constant", Condition{FieldID: "value", Operator: "eq", RightFieldID: "target", Value: 0}, "/filter/rightFieldId"},
		{"parameter", Condition{FieldID: "value", Operator: "eq", RightFieldID: "target", Parameter: "limit"}, "/filter/rightFieldId"},
		{"null operator", Condition{FieldID: "value", Operator: "isNull", RightFieldID: "target"}, "/filter/operator"},
		{"in operator", Condition{FieldID: "value", Operator: "in", RightFieldID: "target"}, "/filter/operator"},
		{"group operand", Condition{All: []Condition{{FieldID: "value", Operator: "isNull"}}, RightFieldID: "target"}, "/filter"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issues := conditionIssues(tc.condition, fields, nil, "/filter")
			if len(issues) != 1 || issues[0].Field != tc.wantPath {
				t.Fatalf("got validation issues: %+v", issues)
			}
		})
	}
}

func TestPublicRuleFieldComparisonUsesRightFieldGrantAndAlias(t *testing.T) {
	table := FixtureTables()[0]
	cfg := FixtureConfig(table.ID)
	cfg.LogicRules[0].Condition = Condition{FieldID: "fld_priority", Operator: "eq", RightFieldID: "fld_region"}
	ids := []string{cfg.LogicRules[0].RuleID}
	rules, err := PublicRules(cfg, table, ids, Options{ReadableFieldIDs: []string{"fld_priority"}})
	if err != nil || len(rules.LogicRules) != 0 {
		t.Fatalf("unreadable comparison field appears in public rules: %+v, %v", rules, err)
	}
	rules, err = PublicRules(cfg, table, ids, Options{})
	if err != nil || len(rules.LogicRules) != 1 {
		t.Fatalf("public rules %+v, %v", rules, err)
	}
	condition := rules.LogicRules[0]["condition"].(map[string]any)
	if condition["field"] != "priority" || condition["rightField"] != "regionCode" || condition["rightFieldId"] != nil {
		t.Fatalf("unexpected serialized comparison: %+v", condition)
	}
}

func TestDatasetAPIInputFiltersAreValidatedAndRoundTrip(t *testing.T) {
	raw := json.RawMessage(`{"name":"接口单元","datasets":[{"datasetId":"daily","sourceId":"src","tableId":"tbl",
		"apiInputFilters":[{"input":"/area","values":[{"fixed":"east"},{"parameterId":"param_1"},{"fixed":"west"}]},
			{"input":"/areaCode","values":[{"parameterId":"param_2"}]}]}]}`)
	cfg, err := DecodeConfig(raw)
	if err != nil {
		t.Fatal(err)
	}
	if issues := AgentConfigIssues(cfg); len(issues) != 0 {
		t.Fatalf("a fixed value mixed with parameters must be accepted, got %+v", issues)
	}
	reloaded, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	again, err := DecodeConfig(reloaded)
	if err != nil || !reflect.DeepEqual(again.Datasets[0].APIInputFilters, cfg.Datasets[0].APIInputFilters) {
		t.Fatalf("API input filters did not survive a round trip: %+v, %v", again.Datasets, err)
	}

	cases := []struct {
		name   string
		filter DatasetAPIInputFilter
		field  string
	}{
		{"missing input", DatasetAPIInputFilter{Values: []DatasetAPIInputValue{{Fixed: "east"}}}, "/config/datasets/0/apiInputFilters/0/input"},
		{"padded input", DatasetAPIInputFilter{Input: " /area", Values: []DatasetAPIInputValue{{Fixed: "east"}}}, "/config/datasets/0/apiInputFilters/0/input"},
		{"no values", DatasetAPIInputFilter{Input: "/area"}, "/config/datasets/0/apiInputFilters/0/values"},
		{"empty value", DatasetAPIInputFilter{Input: "/area", Values: []DatasetAPIInputValue{{}}}, "/config/datasets/0/apiInputFilters/0/values/0"},
		{"both sources", DatasetAPIInputFilter{Input: "/area", Values: []DatasetAPIInputValue{{Fixed: "east", ParameterID: "param_1"}}},
			"/config/datasets/0/apiInputFilters/0/values/0"},
		{"padded fixed value", DatasetAPIInputFilter{Input: "/area", Values: []DatasetAPIInputValue{{Fixed: " east "}}},
			"/config/datasets/0/apiInputFilters/0/values/0/fixed"},
	}
	for _, test := range cases {
		cfg.Datasets[0].APIInputFilters = []DatasetAPIInputFilter{test.filter}
		found := false
		for _, problem := range AgentConfigIssues(cfg) {
			if problem.Field == test.field {
				found = true
			}
		}
		if !found {
			t.Errorf("%s: expected an issue for %s, got %+v", test.name, test.field, AgentConfigIssues(cfg))
		}
	}

	cfg.Datasets[0].APIInputFilters = []DatasetAPIInputFilter{
		{Input: "/area", Values: []DatasetAPIInputValue{{Fixed: "east"}}},
		{Input: "/area", Values: []DatasetAPIInputValue{{Fixed: "west"}}},
	}
	found := false
	for _, problem := range AgentConfigIssues(cfg) {
		if problem.Field == "/config/datasets/0/apiInputFilters/1/input" {
			found = true
		}
	}
	if !found {
		t.Fatalf("a repeated API input was accepted, got %+v", AgentConfigIssues(cfg))
	}
}

// A dataset default only makes sense for a parameter the input actually sends,
// so a stale key is reported instead of silently ignored.
func TestDatasetAPIInputDefaultMustBelongToTheInput(t *testing.T) {
	cfg := Config{Datasets: []Dataset{{
		DatasetID: "daily", SourceID: "src_daily", TableID: "tbl_daily",
		APIInputParams: []DatasetAPIInputParam{{
			Input: "/area", ParameterIDs: []string{"param_area"},
			Defaults: map[string]any{"param_year": "2026"},
		}},
	}}}
	found := false
	for _, problem := range AgentConfigIssues(cfg) {
		if problem.Field == "/config/datasets/0/apiInputParams/0/defaults/param_year" {
			found = true
		}
	}
	if !found {
		t.Fatalf("a default for an unbound parameter was accepted, got %+v", AgentConfigIssues(cfg))
	}

	cfg.Datasets[0].APIInputParams[0].Defaults = map[string]any{"param_area": "east"}
	if issues := AgentConfigIssues(cfg); len(issues) != 0 {
		t.Fatalf("a default for a bound parameter was rejected: %+v", issues)
	}
}
