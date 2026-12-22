package platform

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"rulehub/internal/apiconnection"
	"rulehub/internal/engine"
)

func TestUnitParameterBindingsApplyOnlyToBoundDatasets(t *testing.T) {
	field := engine.Field{ID: "region_code", Type: "string"}
	server := &Server{tables: map[string]engine.Table{
		"detail_table":  {ID: "detail_table", Fields: []engine.Field{field}},
		"summary_table": {ID: "summary_table", Fields: []engine.Field{field}},
	}}
	tenant := &tenantState{
		ParameterAssets: map[string]parameterAsset{"param_region": {ID: "param_region", Code: "region", Type: "string"}},
		MemberGrants: map[string]map[string]grant{"analyst": {
			"detail_table":  {Usable: []string{field.ID}},
			"summary_table": {Usable: []string{}},
		}},
	}
	rq := &request{tenant: tenant, account: session{user: "analyst"}}
	cfg, err := engine.DecodeConfig(json.RawMessage(`{
		"datasets":[{"datasetId":"detail","tableId":"detail_table"},{"datasetId":"summary","tableId":"summary_table"}],
		"unifiedParameterBindings":[{"parameterId":"param_region","bindings":[
			{"datasetId":"detail","fieldId":"region_code","operator":"eq","transform":"identity"}
		]}]
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := server.validateUnitParameterBindings(rq, cfg); err != nil || !server.sceneConfigAccess(rq, cfg, true) {
		t.Fatalf("the unbound summary is inapplicable and requires no field grant: %v", err)
	}
	parameter := &cfg.UnifiedParameterBindings[0]
	saved := parameter.Bindings
	parameter.Bindings = nil
	if err := server.validateUnitParameterBindings(rq, cfg); err != nil {
		t.Fatalf("removing the last target should leave a valid inactive parameter: %v", err)
	}
	parameter.Bindings = saved
	parameter.ExcludedDatasetIDs = []string{"summary", "previously_removed"}
	if err := server.validateUnitParameterBindings(rq, cfg); err != nil {
		t.Fatal(err)
	}
	if !server.sceneConfigAccess(rq, cfg, true) {
		t.Fatal("an explicit exclusion must not require a field grant")
	}
	cfg.DataScope.TableID = "detail_table"
	cfg.ParameterBindings = []engine.ParameterBinding{{Parameter: engine.Parameter{Name: "region", Type: "integer"}}}
	if err := server.validateUnitParameterBindings(rq, cfg); err == nil || !strings.Contains(asProblem(err).Message, "同名旧参数类型冲突") {
		t.Fatalf("a shared input code cannot accept two incompatible types, got %v", err)
	}
	cfg.ParameterBindings = nil
	additional := parameter.Bindings[0]
	additional.DatasetID = "summary"
	parameter.Bindings = append(parameter.Bindings, additional)
	if err := server.validateUnitParameterBindings(rq, cfg); err == nil || asProblem(err).Field != "/config/unifiedParameterBindings/0/bindings/1/datasetId" {
		t.Fatalf("a data set cannot be both bound and excluded, got %v", err)
	}
	parameter.ExcludedDatasetIDs = nil
	if err := server.validateUnitParameterBindings(rq, cfg); err == nil || asProblem(err).Code != "FORBIDDEN" {
		t.Fatalf("bound field requires usable-field grant, got %v", err)
	}
	if server.sceneConfigAccess(rq, cfg, true) {
		t.Fatal("editing a binding requires usable-field grant")
	}
}

func TestUnitParameterValueMapUsesCanonicalInput(t *testing.T) {
	binding := engine.UnifiedParameterFieldBinding{
		FieldID: "bucket", Operator: "eq", Transform: "identity",
		ValueMap: []engine.ParameterValueMapping{{From: "1.0", To: json.Number("42")}},
	}
	field := engine.Field{ID: "bucket", Type: "integer"}
	if path, message := unitParameterBindingIssue(binding, "decimal", field); message != "" {
		t.Fatalf("valid cross-type map returned %s at %s", message, path)
	}
	condition, err := unitParameterCondition(binding, "decimal", "1", "")
	if err != nil || condition.FieldID != "bucket" || condition.Value != json.Number("42") {
		t.Fatalf("unexpected mapped condition %+v (%v)", condition, err)
	}
	if _, err := unitParameterCondition(binding, "decimal", "2", ""); err == nil {
		t.Fatal("unmapped value must return an error")
	}
	binding.ValueMap = append(binding.ValueMap, engine.ParameterValueMapping{From: "1.00", To: json.Number("43")})
	if path, _ := unitParameterBindingIssue(binding, "decimal", field); path != "/valueMap/1/from" {
		t.Fatalf("equivalent values should be rejected as duplicate, got %s", path)
	}
}

func TestUnitValueMapMatchesMultipleFieldValuesAndNull(t *testing.T) {
	const raw = `{"unifiedParameterBindings":[{"parameterId":"group","bindings":[{
		"fieldId":"region","operator":"eq","valueSource":"valueMap","transform":"identity","valueMap":[
			{"from":"east","to":"E"},{"from":"east","to":"EAST"},
			{"from":"unknown","to":null},{"from":"unknown","to":""},{"from":"blank","to":""},
			{"from":"unset","to":null}
		]}]}]}`
	cfg, err := engine.DecodeConfig(json.RawMessage(raw))
	if err != nil {
		t.Fatal(err)
	}
	binding := cfg.UnifiedParameterBindings[0].Bindings[0]
	field := engine.Field{ID: "region", Type: "string", Nullable: true}
	if path, message := unitParameterBindingIssue(binding, "string", field); message != "" {
		t.Fatalf("unexpected invalid mapping at %s: %s", path, message)
	}
	table := engine.Table{ID: "regions", Fields: []engine.Field{{ID: "id", Type: "integer"}, field}, SortKeyFieldIDs: []string{"id"}}
	rows := []engine.RawRow{
		{"id": 1, "region": "E"}, {"id": 2, "region": "EAST"}, {"id": 3, "region": "W"},
		{"id": 4, "region": nil}, {"id": 5, "region": ""},
	}
	for _, tc := range []struct {
		operator string
		param    string
		want     []int64
	}{
		{"eq", "east", []int64{1, 2}}, {"neq", "east", []int64{3, 5}},
		{"eq", "unknown", []int64{4, 5}}, {"neq", "unknown", []int64{1, 2, 3}},
		{"eq", "blank", []int64{5}}, {"eq", "unset", []int64{4}}, {"neq", "unset", []int64{1, 2, 3, 5}},
	} {
		t.Run(tc.operator+"_"+tc.param, func(t *testing.T) {
			binding.Operator = tc.operator
			condition, err := unitParameterCondition(binding, "string", tc.param, "")
			if err != nil {
				t.Fatal(err)
			}
			config := engine.Config{Name: "区域", DataScope: engine.Scope{TableID: table.ID, FixedFilter: &condition}}
			result, err := engine.Execute(context.Background(), config, table, rows, nil, engine.Options{IncludeSourceKeys: true})
			if err != nil {
				t.Fatal(err)
			}
			var got []int64
			for _, row := range result.Rows {
				got = append(got, row.SourceKey[0].(int64))
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
	if _, err := unitParameterCondition(binding, "string", "missing", ""); err == nil {
		t.Fatal("a parameter outside the map should be rejected")
	}
	nonNullable := field
	nonNullable.Nullable = false
	if path, message := unitParameterBindingIssue(binding, "string", nonNullable); message != "" {
		t.Fatalf("registered fields are never required, so a null target stays valid at %s: %s", path, message)
	}
	missingTarget := strings.Replace(raw, `{"from":"unset","to":null}`, `{"from":"unset"}`, 1)
	modified, err := engine.DecodeConfig(json.RawMessage(missingTarget))
	if err != nil {
		t.Fatal(err)
	}
	if path, _ := unitParameterBindingIssue(modified.UnifiedParameterBindings[0].Bindings[0], "string", field); path != "/valueMap/5/to" {
		t.Fatalf("an omitted target should be invalid, got %s", path)
	}
	binding.ValueMap = append(binding.ValueMap, binding.ValueMap[0])
	if path, _ := unitParameterBindingIssue(binding, "string", field); path != "/valueMap/6/to" {
		t.Fatalf("repeated parameter/target pair should be invalid, got %s", path)
	}
}

func TestOrderedUnitValueMapUsesOneTypedBoundary(t *testing.T) {
	field := engine.Field{ID: "amount", Type: "decimal", Nullable: true}
	binding := engine.UnifiedParameterFieldBinding{FieldID: field.ID, ValueSource: "valueMap", Transform: "identity",
		ValueMap: []engine.ParameterValueMapping{{From: "standard", To: "12.50"}}}
	for _, operator := range []string{"gt", "gte", "lt", "lte"} {
		binding.Operator = operator
		if path, message := unitParameterShapeIssue(binding, "string", "", field); message != "" {
			t.Fatalf("%s unexpectedly invalid at %s: %s", operator, path, message)
		}
		condition, err := unitParameterCondition(binding, "string", "standard", "")
		if err != nil || condition.Operator != operator || condition.Value != "12.50" {
			t.Fatalf("%s resolved to %+v (%v)", operator, condition, err)
		}
	}
	if path, _ := unitParameterBindingIssue(binding, "string", engine.Field{ID: field.ID, Type: "string"}); path != "/operator" {
		t.Fatalf("ordered text mapping should be rejected, got %s", path)
	}
	binding.ValueMap = append(binding.ValueMap, engine.ParameterValueMapping{From: "standard", To: "20"})
	if path, _ := unitParameterBindingIssue(binding, "string", field); path != "/valueMap/1/from" {
		t.Fatalf("multiple boundaries should be rejected, got %s", path)
	}
	if _, err := unitParameterCondition(binding, "string", "standard", ""); err == nil {
		t.Fatal("runtime should also reject ambiguous boundaries")
	}
	binding.ValueMap = []engine.ParameterValueMapping{{From: "standard"}}
	if path, _ := unitParameterBindingIssue(binding, "string", field); path != "/valueMap/0/to" {
		t.Fatalf("missing boundary should be rejected, got %s", path)
	}
}

func TestUnitParameterOrdersFormattedDateText(t *testing.T) {
	field := engine.Field{ID: "day", Type: "string"}
	binding := engine.UnifiedParameterFieldBinding{FieldID: field.ID, ValueSource: "raw", Operator: "lt", Transform: "YYYY/MM/DD"}
	if path, message := unitParameterShapeIssue(binding, "date", "", field); message != "" {
		t.Fatalf("unexpected invalid date comparison at %s: %s", path, message)
	}
	condition, err := unitParameterCondition(binding, "date", "2026-11-29", "")
	if err != nil || !condition.OrderedDateText || condition.Operator != "lt" || condition.Value != "2026/11/29" {
		t.Fatalf("got %+v (%v)", condition, err)
	}
}

func TestUnitParameterNumericTransform(t *testing.T) {
	for _, tc := range []struct {
		transform string
		inputType string
		fieldType string
		input     any
		want      any
	}{
		{"integerToDecimal", "integer", "decimal", int64(9007199254740991), "9007199254740991"},
		{"decimalToInteger", "decimal", "integer", "-9007199254740991.00", int64(-9007199254740991)},
		{"decimalToInteger", "decimal", "integer", "-12.5", nil},
		{"decimalToInteger", "decimal", "integer", "9007199254740992", nil},
	} {
		binding := engine.UnifiedParameterFieldBinding{FieldID: "amount", Operator: "gte", ValueSource: "raw", Transform: tc.transform}
		field := engine.Field{ID: binding.FieldID, Type: tc.fieldType}
		if path, message := unitParameterBindingIssue(binding, tc.inputType, field); message != "" {
			t.Fatalf("unexpected invalid processing at %s: %s", path, message)
		}
		if _, message := unitParameterBindingIssue(binding, tc.fieldType, field); message == "" {
			t.Fatalf("%s accepted an incompatible input type", tc.transform)
		}
		compiled := unifiedSearchBinding("section", binding, "")
		param := topicSearchParameter{ParameterID: "amount", Type: tc.inputType, Name: "amount"}
		canonical, valid := normalizeUnitParameterValue(tc.inputType, tc.input)
		if !valid {
			t.Fatalf("failed to normalize %v", tc.input)
		}
		condition, err := compiled.searchCondition(param, canonical, "")
		if tc.want == nil {
			if err == nil || asProblem(err).Field != "params.amount" {
				t.Fatalf("%s should reject %v: %v", tc.transform, tc.input, err)
			}
		} else if err != nil || condition.Value != tc.want || condition.Operator != "gte" {
			t.Fatalf("%s with %v returned %v (%v), want %v", tc.transform, tc.input, condition, err, tc.want)
		}
	}
}

func TestUnitParameterTextTransform(t *testing.T) {
	for _, tc := range []struct {
		transform string
		inputType string
		fieldType string
		input     any
		want      any
	}{
		{"stringToInteger", "string", "integer", "001234", int64(1234)},
		{"stringToInteger", "string", "integer", "1.25", nil},
		{"stringToInteger", "string", "integer", "9007199254740992", nil},
		{"stringToDecimal", "string", "decimal", "-1234.5678901234567890", "-1234.567890123456789"},
		{"stringToDecimal", "string", "decimal", "1,234.56", nil},
		{"stringToBoolean", "string", "boolean", "false", false},
		{"stringToBoolean", "string", "boolean", "TRUE", nil},
		{"stringToTimestamp", "string", "timestamp", "2026-09-01T08:00:00.123+08:00", "2026-09-01T00:00:00.123Z"},
		{"stringToTimestamp", "string", "timestamp", "2026-09-01T08:00:00", nil},
		{"stringEpochSeconds", "string", "timestamp", "-1", "1969-12-31T23:59:59Z"},
		{"stringEpochSeconds", "string", "timestamp", "999999999999999", nil},
		{"stringEpochMilliseconds", "string", "timestamp", "1001", "1970-01-01T00:00:01.001Z"},
		{"stringEpochMilliseconds", "string", "timestamp", "1.5", nil},
		{"integerToString", "integer", "string", int64(-1234), "-1234"},
		{"decimalToString", "decimal", "string", "0001234.5000", "1234.5"},
		{"booleanToString", "boolean", "string", true, "true"},
	} {
		binding := engine.UnifiedParameterFieldBinding{FieldID: "value", Operator: "eq", ValueSource: "raw", Transform: tc.transform}
		field := engine.Field{ID: binding.FieldID, Type: tc.fieldType}
		if path, message := unitParameterBindingIssue(binding, tc.inputType, field); message != "" {
			t.Fatalf("unexpected invalid processing %s at %s: %s", tc.transform, path, message)
		}
		if _, message := unitParameterBindingIssue(binding, tc.fieldType, field); message == "" {
			t.Fatalf("%s accepted an incompatible input type", tc.transform)
		}
		value, valid := normalizeUnitParameterValue(tc.inputType, tc.input)
		if !valid {
			t.Fatalf("failed to normalize %v", tc.input)
		}
		param := topicSearchParameter{ParameterID: "value", Name: "value", Type: tc.inputType}
		condition, err := unifiedSearchBinding("section", binding, "").searchCondition(param, value, "")
		if tc.want == nil {
			if err == nil || asProblem(err).Field != "params.value" {
				t.Fatalf("%s accepted invalid text %q: %v", tc.transform, tc.input, err)
			}
		} else if err != nil || condition.Value != tc.want {
			t.Fatalf("%s with %v returned %v (%v), want %v", tc.transform, tc.input, condition, err, tc.want)
		}
	}
}

func TestTextDateToTimestampUsesBusinessDayBoundaries(t *testing.T) {
	field := engine.Field{ID: "statdate", Type: "timestamp"}
	binding := engine.UnifiedParameterFieldBinding{FieldID: field.ID, Operator: "eq", ValueSource: "raw", Transform: "stringDateToDayTimestamp"}
	if path, message := unitParameterShapeIssue(binding, "string", "", field); message != "" {
		t.Fatalf("unexpected invalid mapping at %s: %s", path, message)
	}
	compiled := unifiedSearchBinding("chapter", binding, "Asia/Shanghai")
	param := topicSearchParameter{ParameterID: "stat_day", Name: "stat_day", Type: "string"}
	for _, input := range []string{"20260901", "2026-09-01", "2026/09/01"} {
		condition, err := compiled.searchCondition(param, input, "UTC")
		if err != nil || len(condition.All) != 2 || condition.All[0].Operator != "gte" || condition.All[0].Value != "2026-08-31T16:00:00Z" ||
			condition.All[1].Operator != "lt" || condition.All[1].Value != "2026-09-01T16:00:00Z" {
			t.Fatalf("%s produced %+v (%v)", input, condition, err)
		}
	}
	if _, err := compiled.searchCondition(param, "20260230", "UTC"); err == nil || asProblem(err).Field != "params.stat_day" {
		t.Fatalf("invalid date should be rejected, got %v", err)
	}
}

func TestUnifiedNumericWireInputsMatchTypedMapValues(t *testing.T) {
	const amount = "9007199254740991.123456789"
	input, err := configDecode[map[string]any](json.RawMessage(`{"code":"001234","amount":` + amount + `}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		kind     string
		from     any
		want     any
		badInput any
	}{
		{"code", "integer", json.Number("1234"), int64(1234), "1234.5"},
		{"amount", "decimal", amount + "00", amount, json.Number("1e3")},
	} {
		param := topicSearchParameter{ParameterID: "param_" + tc.name, Name: tc.name, Type: tc.kind}
		topic := topicConfig{SearchParameters: []topicSearchParameter{param}}
		normalized, err := topic.normalizeSearch(nil, nil, map[string]any{tc.name: input[tc.name]})
		if err != nil || normalized[tc.name] != tc.want {
			t.Fatalf("%s should normalize to %v, got %v (%v)", tc.name, tc.want, normalized, err)
		}
		binding := topicSearchBinding{FieldID: "field", Operator: "eq", Transform: "identity", ValueSource: "valueMap",
			ValueMap: []engine.ParameterValueMapping{{From: tc.from, To: "mapped"}}}
		condition, err := binding.searchCondition(param, normalized[tc.name], "")
		if err != nil || condition.Value != "mapped" {
			t.Fatalf("normalized %s did not use its typed map: %+v (%v)", tc.name, condition, err)
		}
		if _, err := topic.normalizeSearch(nil, nil, map[string]any{tc.name: tc.badInput}); err == nil || asProblem(err).Field != "params."+tc.name {
			t.Fatalf("%s should reject invalid input %v, got %v", tc.name, tc.badInput, err)
		}
		topic.SearchParameters[0].ParameterID = ""
		if _, err := topic.normalizeSearch(nil, nil, map[string]any{tc.name: input[tc.name]}); err == nil {
			t.Fatalf("manual %s should continue to require the previous wire type", tc.name)
		}
	}
}

func TestUnitPreviewSharesCanonicalInputWithOriginalParameter(t *testing.T) {
	const tableID = "records"
	const fieldID = "code"
	const paramID = "param_code"
	table := engine.Table{ID: tableID, SortKeyFieldIDs: []string{fieldID}, OrganizationFieldID: "organization",
		Fields: []engine.Field{{ID: fieldID, Type: "integer"}, {ID: "organization", Type: "string"}}}
	rows := []engine.RawRow{{fieldID: 1234, "organization": "allowed"}, {fieldID: 1235, "organization": "allowed"}}
	server := &Server{tables: map[string]engine.Table{tableID: table}, source: fieldValuesTestSource{rows: rows}}
	grants := map[string]grant{tableID: {Organizations: []string{"allowed"}}}
	rq := &request{r: httptest.NewRequest("POST", "/scenes/preview", nil), account: session{user: "analyst"}, tenant: &tenantState{
		MemberGrants:    map[string]map[string]grant{"analyst": grants},
		ParameterAssets: map[string]parameterAsset{paramID: {ID: paramID, Code: fieldID, Type: "integer", Default: json.RawMessage(`1235`)}},
	}}
	cfg := engine.Config{Name: "原参数与统一参数", DataScope: engine.Scope{TableID: tableID},
		ParameterBindings: []engine.ParameterBinding{{Parameter: engine.Parameter{Name: fieldID, Type: "integer", Required: true}, FieldID: fieldID, Operator: "eq"}},
		UnifiedParameterBindings: []engine.UnifiedParameterBinding{{ParameterID: paramID, Bindings: []engine.UnifiedParameterFieldBinding{
			{FieldID: fieldID, Operator: "eq", ValueSource: "raw", Transform: "identity"},
		}}},
	}
	result, err := server.executeUnitPreview(rq, cfg, "", map[string]any{fieldID: "001234"}, engine.Options{IncludeSourceKeys: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Rows) != 1 || result.Rows[0].SourceKey[0] != int64(1234) || result.AppliedParams[fieldID] != int64(1234) {
		t.Fatalf("preview should apply both bindings using the same integer value: %+v", result)
	}
	result, err = server.executeUnitPreview(rq, cfg, "", nil, engine.Options{IncludeSourceKeys: true})
	if err != nil || len(result.Rows) != 1 || result.Rows[0].SourceKey[0] != int64(1235) || result.AppliedParams[fieldID] != int64(1235) {
		t.Fatalf("unit preview should apply the catalog default to both bindings: %+v, %v", result, err)
	}
	sample, err := server.collectEffectSample(rq, cfg, "", 10)
	if err != nil || len(sample.Rows) != 1 || sample.Rows[0].SourceKey[0] != int64(1235) {
		t.Fatalf("rule effect sample should use the catalog default: %+v, %v", sample, err)
	}
}

func TestScenePreviewSourceRowsRetainFiltersAndGrantsBeforeRules(t *testing.T) {
	table := engine.Table{ID: "records", SourceID: "registered", SortKeyFieldIDs: []string{"id"}, OrganizationFieldID: "organization",
		Fields: []engine.Field{{ID: "id", Alias: "id", Type: "integer"}, {ID: "channel", Alias: "channel", Type: "string"},
			{ID: "organization", Alias: "organization", Type: "string"}, {ID: "memo", Alias: "memo", Type: "string"}}}
	source := fieldValuesTestSource{rows: []engine.RawRow{
		{"id": 1, "channel": "retail", "organization": "east", "memo": "private"},
		{"id": 2, "channel": "retail", "organization": "east", "memo": "private"},
		{"id": 3, "channel": "retail", "organization": "east", "memo": "private"},
		{"id": 4, "channel": "online", "organization": "east", "memo": "private"},
		{"id": 5, "channel": "retail", "organization": "east", "memo": "private"},
		{"id": 4, "channel": "retail", "organization": "west", "memo": "private"},
	}}
	s := &Server{tables: map[string]engine.Table{table.ID: table}, source: source}
	access := grant{Organizations: []string{"east"}, Readable: []string{"id", "channel"}}
	rq := &request{w: httptest.NewRecorder(), account: session{user: "analyst"}, tenant: &tenantState{
		MemberGrants:    map[string]map[string]grant{"analyst": {table.ID: access}},
		ParameterAssets: map[string]parameterAsset{"param_channel": {ID: "param_channel", Code: "channel", Type: "string"}},
	}}
	for _, datasetID := range []string{"", "primary"} {
		fixed := &engine.Condition{FieldID: "id", Operator: "lte", Value: 4}
		cfg := engine.Config{Name: "明细", DataScope: engine.Scope{TableID: table.ID, FixedFilter: fixed},
			ParameterBindings: []engine.ParameterBinding{{Parameter: engine.Parameter{Name: "minimum", Type: "integer", Required: true}, FieldID: "id", Operator: "gte"}},
			UnifiedParameterBindings: []engine.UnifiedParameterBinding{{ParameterID: "param_channel", Bindings: []engine.UnifiedParameterFieldBinding{
				{DatasetID: datasetID, FieldID: "channel", Operator: "eq", ValueSource: "raw", Transform: "identity"},
			}}},
			DerivedFields: []engine.DerivedField{{FieldID: "flag", Alias: "flag", Type: "string", Default: "derived"}},
			Columns:       []engine.ConfigColumn{{FieldID: "id", Label: "ID", Visible: true}, {FieldID: "flag", Label: "标记", Visible: true}},
			LogicRules: []engine.Rule{{RuleID: "omit", Name: "省略第二行", Enabled: true, Order: 1, Condition: engine.Condition{FieldID: "id", Operator: "eq", Value: 2},
				Action: engine.Action{Type: "dropRow"}}},
		}
		if datasetID != "" {
			cfg.Datasets = []engine.Dataset{{DatasetID: datasetID, SourceID: table.SourceID, TableID: table.ID, Filter: fixed}}
		}
		raw, err := json.Marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		scene := &object{Config: raw, DraftRevision: 1}
		for _, sourceRows := range []bool{false, true} {
			input := body{"draftRevision": 1, "params": body{"minimum": 2, "channel": "retail"}, "datasetId": datasetID}
			if sourceRows {
				input["sourceRows"] = true
			}
			payload, err := json.Marshal(input)
			if err != nil {
				t.Fatal(err)
			}
			rq.r = httptest.NewRequest("POST", "/scenes/test/preview", strings.NewReader(string(payload)))
			rq.r.Header.Set("Content-Type", "application/json")
			response, status, err := s.preview(rq, "scenes", scene)
			if err != nil || status != 200 {
				t.Fatalf("dataset %q sourceRows %v: %v (status %d)", datasetID, sourceRows, err, status)
			}
			result := response.(previewResult)
			if !sourceRows {
				if len(result.Rows) != 1 || result.Rows[0].Data["id"] != int64(3) || result.Rows[0].Data["flag"] != "derived" || len(result.Rows[0].Data) != 2 {
					t.Fatalf("legacy preview lost its output rules: %+v", result)
				}
				continue
			}
			if len(result.Columns) != 2 || result.Columns[0].Field != "id" || result.Columns[1].Field != "channel" || len(result.Rows) != 2 {
				t.Fatalf("unexpected authorized table projection or row count: %+v", result)
			}
			for i, row := range result.Rows {
				if len(row.Data) != 2 || row.Data["id"] != int64(2+i) || row.Data["channel"] != "retail" || len(row.Hits) != 0 {
					t.Fatalf("source row does not match its physical values: %+v", row)
				}
			}
		}
	}
}

func TestAPIResultTableRejectsFieldBindings(t *testing.T) {
	field := engine.Field{ID: "amount", Type: "decimal"}
	table := engine.Table{ID: "tbl_api", SourceID: "src_api", Kind: "apiResult", Fields: []engine.Field{field}}
	server := &Server{}
	tenant := &tenantState{
		ParameterAssets: map[string]parameterAsset{"param_amount": {ID: "param_amount", Code: "amount", Type: "decimal"}},
		Sources:         map[string]sourceRegistration{"src_api": {ID: "src_api", Name: "接口"}},
		ResultRegistrations: map[string]resultRegistration{"tbl_api": {
			Table: table, API: &apiconnection.ResultEndpoint{RecordsPath: "$.rows"},
		}},
		MemberGrants: map[string]map[string]grant{"analyst": {"tbl_api": {Usable: []string{field.ID}}}},
	}
	rq := &request{tenant: tenant, account: session{user: "analyst"}}
	cfg, err := engine.DecodeConfig(json.RawMessage(`{
		"datasets":[{"datasetId":"api","tableId":"tbl_api"}],
		"unifiedParameterBindings":[{"parameterId":"param_amount","bindings":[
			{"datasetId":"api","fieldId":"amount","operator":"eq","transform":"identity"}
		]}]
	}`))
	if err != nil {
		t.Fatal(err)
	}
	// An interface source receives filters as request inputs, so a field binding
	// would silently narrow nothing upstream.
	err = server.validateUnitParameterBindings(rq, cfg)
	if err == nil || asProblem(err).Field != "/config/unifiedParameterBindings/0/bindings/0/apiInput" {
		t.Fatalf("an interface dataset accepts only query-input bindings, got %v", err)
	}
}

func TestAPIResultTableIsDetectedForFilterRules(t *testing.T) {
	api := resultRegistration{API: &apiconnection.ResultEndpoint{RecordsPath: "$.rows"}}
	if !isAPIResultTable(registeredTable{Registration: &api}) {
		t.Fatal("a registration with an interface endpoint is an API result table")
	}
	if isAPIResultTable(registeredTable{Registration: &resultRegistration{}}) {
		t.Fatal("a relational registration is not an API result table")
	}
	if isAPIResultTable(registeredTable{}) {
		t.Fatal("an unregistered physical table is not an API result table")
	}
}

// A unified parameter may drive several controllable inputs of one interface
// dataset; the value reaches each of them, so callers bind a group of inputs once.
func TestUnifiedParameterBindsSeveralAPIInputsOfOneDataset(t *testing.T) {
	field := engine.Field{ID: "id", Type: "string"}
	table := engine.Table{ID: "tbl_api", SourceID: "src_api", Kind: "apiResult", Fields: []engine.Field{field}}
	server := &Server{}
	tenant := &tenantState{
		ParameterAssets: map[string]parameterAsset{"param_area": {ID: "param_area", Code: "area", Type: "string"}},
		Sources:         map[string]sourceRegistration{"src_api": {ID: "src_api", Name: "接口"}},
		ResultRegistrations: map[string]resultRegistration{"tbl_api": {
			Table: table, API: &apiconnection.ResultEndpoint{RecordsPath: "$.rows"},
		}},
		MemberGrants: map[string]map[string]grant{"analyst": {"tbl_api": {Usable: []string{field.ID}}}},
	}
	rq := &request{tenant: tenant, account: session{user: "analyst"},
		apiInputScopes: map[string][]string{"src_api": {"/area", "/areaCode", "/year"}}}
	cfg, err := engine.DecodeConfig(json.RawMessage(`{
		"datasets":[{"datasetId":"api","tableId":"tbl_api"}],
		"unifiedParameterBindings":[{"parameterId":"param_area","bindings":[
			{"datasetId":"api","apiInput":"/area"},
			{"datasetId":"api","apiInput":"/areaCode"}
		]}]
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := server.validateUnitParameterBindings(rq, cfg); err != nil {
		t.Fatalf("one parameter may bind several controllable inputs, got %v", err)
	}

	// One controllable input still belongs to a single unified parameter: two
	// parameters writing it would silently overwrite each other upstream.
	again, err := engine.DecodeConfig(json.RawMessage(`{
		"datasets":[{"datasetId":"api","tableId":"tbl_api"}],
		"unifiedParameterBindings":[
			{"parameterId":"param_area","bindings":[{"datasetId":"api","apiInput":"/area"}]},
			{"parameterId":"param_other","bindings":[{"datasetId":"api","apiInput":"/area"}]}
		]
	}`))
	if err != nil {
		t.Fatal(err)
	}
	tenant.ParameterAssets["param_other"] = parameterAsset{ID: "param_other", Code: "other", Type: "string"}
	err = server.validateUnitParameterBindings(rq, again)
	if err == nil || asProblem(err).Field != "/config/unifiedParameterBindings/1/bindings/0/apiInput" {
		t.Fatalf("a controllable input accepts one unified parameter, got %v", err)
	}
}

func TestDatabaseFieldBindingDatasetDefaultsValidationAndPriority(t *testing.T) {
	fields := []engine.Field{
		{ID: "region", Type: "string"},
		{ID: "amount", Type: "integer"},
		{ID: "stat_date", Type: "date"},
	}
	table := engine.Table{ID: "tbl_sales", SourceID: "src_db", Kind: "table", Fields: fields}
	server := &Server{tables: map[string]engine.Table{"tbl_sales": table}}
	tenant := &tenantState{
		ParameterAssets: map[string]parameterAsset{
			"param_region": {ID: "param_region", Code: "region", Name: "大区", Type: "string", Shape: "list", Default: json.RawMessage(`["EAST","SOUTH"]`)},
			"param_amount": {ID: "param_amount", Code: "min_amount", Name: "最低金额", Type: "integer"},
			"param_day":    {ID: "param_day", Code: "stat_date", Name: "日期", Type: "date", Shape: "range"},
		},
		MemberGrants: map[string]map[string]grant{"analyst": {"tbl_sales": {Usable: []string{"region", "amount", "stat_date"}, Readable: []string{"region", "amount", "stat_date"}}}},
	}
	rq := &request{tenant: tenant, account: session{user: "analyst"}}

	cfg, err := engine.DecodeConfig(json.RawMessage(`{
		"datasets":[
			{"datasetId":"north_ds","sourceId":"src_db","tableId":"tbl_sales"},
			{"datasetId":"default_ds","sourceId":"src_db","tableId":"tbl_sales"}
		],
		"unifiedParameterBindings":[
			{"parameterId":"param_region","bindings":[
				{"datasetId":"north_ds","fieldId":"region","operator":"in","valueSource":"raw","transform":"auto","default":"NORTH,WEST"},
				{"datasetId":"default_ds","fieldId":"region","operator":"in","valueSource":"raw","transform":"auto"}
			]},
			{"parameterId":"param_amount","bindings":[
				{"datasetId":"north_ds","fieldId":"amount","operator":"gte","valueSource":"raw","transform":"auto","default":"100"}
			]},
			{"parameterId":"param_day","bindings":[
				{"datasetId":"north_ds","fieldId":"stat_date","operator":"between","valueSource":"raw","transform":"auto","default":"2026-11-01,2026-11-30"}
			]}
		]
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := server.validateUnitParameterBindings(rq, cfg); err != nil {
		t.Fatalf("expected valid database binding defaults, got %v", err)
	}

	// Priority 1: dataset default overrides asset default when caller omits parameter,
	// and applies even when asset has no default at all.
	northSelected, _ := cfg.ForDataset("north_ds")
	prepared, _, applied, err := server.prepareUnitPreview(rq, cfg, northSelected, "north_ds", nil)
	if err != nil {
		t.Fatalf("prepareUnitPreview(north_ds, nil): %v", err)
	}
	if len(prepared.SearchConditions) != 3 {
		t.Fatalf("expected 3 search conditions from dataset defaults, got %+v", prepared.SearchConditions)
	}
	if len(prepared.SearchConditions[0].Any) != 1 || !reflect.DeepEqual(prepared.SearchConditions[0].Any[0].Value, []any{"NORTH", "WEST"}) {
		t.Fatalf("expected dataset default [NORTH WEST] to override asset default, got %+v", prepared.SearchConditions[0])
	}
	if prepared.SearchConditions[1].Value != int64(100) {
		t.Fatalf("expected dataset integer default 100, got %#v", prepared.SearchConditions[1].Value)
	}
	if len(prepared.SearchConditions[2].All) != 2 || prepared.SearchConditions[2].All[0].Value != "2026-11-01" || prepared.SearchConditions[2].All[1].Value != "2026-11-30" {
		t.Fatalf("expected dataset date range default 2026-11-01..2026-11-30, got %+v", prepared.SearchConditions[2])
	}
	if !reflect.DeepEqual(applied["region"], []any{"NORTH", "WEST"}) || applied["min_amount"] != int64(100) {
		t.Fatalf("expected appliedParams to reflect dataset defaults, got %#v", applied)
	}

	// Priority 2: dataset without its own default still falls back to asset default.
	defaultSelected, _ := cfg.ForDataset("default_ds")
	preparedFallback, _, _, err := server.prepareUnitPreview(rq, cfg, defaultSelected, "default_ds", nil)
	if err != nil {
		t.Fatalf("prepareUnitPreview(default_ds, nil): %v", err)
	}
	if len(preparedFallback.SearchConditions) != 1 || len(preparedFallback.SearchConditions[0].Any) != 1 || !reflect.DeepEqual(preparedFallback.SearchConditions[0].Any[0].Value, []any{"EAST", "SOUTH"}) {
		t.Fatalf("expected asset default [EAST SOUTH] fallback, got %+v", preparedFallback.SearchConditions)
	}

	// Priority 3: explicit caller value overrides dataset default.
	preparedCaller, _, _, err := server.prepareUnitPreview(rq, cfg, northSelected, "north_ds", map[string]any{"region": "CENTRAL", "min_amount": "500"})
	if err != nil {
		t.Fatalf("prepareUnitPreview(north_ds, caller): %v", err)
	}
	if len(preparedCaller.SearchConditions[0].Any) != 1 || !reflect.DeepEqual(preparedCaller.SearchConditions[0].Any[0].Value, []any{"CENTRAL"}) {
		t.Fatalf("expected caller value [CENTRAL] to override dataset default, got %+v", preparedCaller.SearchConditions[0])
	}
	if preparedCaller.SearchConditions[1].Value != int64(500) {
		t.Fatalf("expected caller value 500 to override dataset default, got %#v", preparedCaller.SearchConditions[1].Value)
	}

	// Invalid dataset default is rejected on validation.
	badCfg, err := engine.DecodeConfig(json.RawMessage(`{
		"datasets":[{"datasetId":"north_ds","sourceId":"src_db","tableId":"tbl_sales"}],
		"unifiedParameterBindings":[
			{"parameterId":"param_amount","bindings":[
				{"datasetId":"north_ds","fieldId":"amount","operator":"gte","valueSource":"raw","transform":"auto","default":"not_an_int"}
			]}
		]
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := server.validateUnitParameterBindings(rq, badCfg); err == nil || asProblem(err).Field != "/config/unifiedParameterBindings/0/bindings/0/default" {
		t.Fatalf("expected invalid dataset default error at /default, got %v", err)
	}
}

// TestDatasetParametersDoNotReachSiblingDatasets 核对只在一个数据集声明的参数不会传给其他数据集，
// 而单元内无人声明的参数仍然报错，并写明是哪个数据集。
func TestDatasetParametersDoNotReachSiblingDatasets(t *testing.T) {
	field := engine.Field{ID: "f", Type: "string"}
	s := &Server{tables: map[string]engine.Table{
		"t1": {ID: "t1", SourceID: "s", Fields: []engine.Field{field}},
		"t2": {ID: "t2", SourceID: "s", Fields: []engine.Field{field}},
	}}
	access := grant{Usable: []string{"f"}, Readable: []string{"f"}}
	rq := &request{account: session{user: "u"}, tenant: &tenantState{
		ParameterAssets: map[string]parameterAsset{"p_bu": {ID: "p_bu", Code: "bu", Name: "BU", Type: "string"}},
		MemberGrants:    map[string]map[string]grant{"u": {"t1": access, "t2": access}},
	}}
	input := map[string]any{"bu": "BU1", "typo": "x"}
	for name, set := range map[string]func(*engine.Config){
		"字段绑定": func(c *engine.Config) {
			c.UnifiedParameterBindings = []engine.UnifiedParameterBinding{{ParameterID: "p_bu", Bindings: []engine.UnifiedParameterFieldBinding{
				{DatasetID: "one", FieldID: "f", Operator: "eq", Transform: "identity"}}}}
		},
		"接口可控参数": func(c *engine.Config) {
			c.Datasets[0].APIInputParams = []engine.DatasetAPIInputParam{{Input: "/bu", ParameterIDs: []string{"p_bu"}}}
		},
		"接口入参过滤": func(c *engine.Config) {
			c.Datasets[0].APIInputFilters = []engine.DatasetAPIInputFilter{{Input: "/bu", Values: []engine.DatasetAPIInputValue{{ParameterID: "p_bu"}}}}
		},
		"数据集旧参数": func(c *engine.Config) {
			c.DataScope.TableID = "t1"
			c.ParameterBindings = []engine.ParameterBinding{{Parameter: engine.Parameter{Name: "bu", Type: "string"}, FieldID: "f", Operator: "eq"}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := engine.Config{Datasets: []engine.Dataset{
				{DatasetID: "one", Name: "数据集一", TableID: "t1", SourceID: "s"},
				{DatasetID: "two", Name: "数据集二", TableID: "t2", SourceID: "s"},
			}}
			set(&cfg)
			first, _ := cfg.ForDataset("one")
			own, legacy, _, err := s.prepareUnitPreview(rq, cfg, first, "one", input)
			if err != nil {
				t.Fatal(err)
			}
			if own.APIParameterValues["bu"] != "BU1" && legacy["bu"] != "BU1" && len(own.SearchConditions) == 0 {
				t.Fatalf("声明参数的数据集没有收到取值：%v %v", own.APIParameterValues, legacy)
			}
			second, _ := cfg.ForDataset("two")
			other, legacy, _, err := s.prepareUnitPreview(rq, cfg, second, "two", input)
			if err != nil {
				t.Fatal(err)
			}
			if _, leaked := legacy["bu"]; leaked || other.APIParameterValues["bu"] != nil || len(other.SearchConditions) != 0 {
				t.Fatalf("未关联的数据集收到了参数：%v %v", legacy, other.APIParameterValues)
			}
			_, err = engine.NormalizeParams(other.Parameters(), nil, legacy)
			if p := asProblem(datasetProblem(err, cfg, "two")); p.Status != 400 || p.Field != "params.typo" || p.Message != "数据集「数据集二」：未知参数 typo" {
				t.Fatalf("写错的参数名应报错并写明数据集：%+v", p)
			}
			delete(legacy, "typo")
			if _, err := engine.NormalizeParams(other.Parameters(), nil, legacy); err != nil {
				t.Fatal(err)
			}
			if input["bu"] != "BU1" {
				t.Fatal("不能修改调用方的参数")
			}
		})
	}
}

// TestOwnAssetFilterParameterIsNotDropped 核对当前数据集的共享筛选自己引用的参数不会当作其他数据集的参数忽略。
func TestOwnAssetFilterParameterIsNotDropped(t *testing.T) {
	filter := &engine.Condition{FieldID: "f", Operator: "eq", Parameter: "p_bu", ValueSource: "shared"}
	asset := &businessAsset{}
	asset.Kind, asset.Filter = "filtered", filter
	rq := &request{tenant: &tenantState{
		ParameterAssets: map[string]parameterAsset{"p_bu": {ID: "p_bu", Code: "bu", Type: "string"}},
		Datasets:        map[string]*businessAsset{"t2": asset},
	}}
	cfg := engine.Config{Datasets: []engine.Dataset{
		{DatasetID: "one", TableID: "t1", APIInputParams: []engine.DatasetAPIInputParam{{Input: "/bu", ParameterIDs: []string{"p_bu"}}}},
		{DatasetID: "two", TableID: "t2"},
	}}
	s := &Server{}
	if s.siblingParameters(rq, cfg, "t2")["bu"] || !s.siblingParameters(rq, cfg, "t1")["bu"] {
		t.Fatal("只有不使用该参数的数据集可以忽略它")
	}
}
