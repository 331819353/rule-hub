package platform

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// Exercise the same published unit as an automatic topic, an explicit selection,
// and a release produced before ordered inputs were included in topic contracts.
func TestPublishedDatasetInputParameters(t *testing.T) {
	cfg := apiInputParamsConfig([]engine.DatasetAPIInputParam{{Input: "/scope", ParameterIDs: []string{"param_year", "param_area"}}})
	cfg.Datasets[0].APIInputFilters = []engine.DatasetAPIInputFilter{{Input: "/region", Values: []engine.DatasetAPIInputValue{
		{Fixed: "east"}, {ParameterID: "param_area"},
	}}}
	cfg.UnifiedParameterBindings = []engine.UnifiedParameterBinding{{ParameterID: "param_area",
		Bindings: []engine.UnifiedParameterFieldBinding{{DatasetID: "daily", APIInput: "/direct"}}}}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	unit := &version{Version: 1, Config: raw}
	tenant := apiInputParamsTenant()
	tenant.Resources = map[string]map[string]*object{"scenes": {"orders": {Versions: map[int]*version{1: unit}}}}
	draft := topicConfig{Sections: []section{{Code: "orders", Scene: "orders", Version: 1}}}
	service := serviceConfig{ManagedByTopic: true}
	for _, mode := range []string{"automatic", "explicit", "previous release"} {
		t.Run(mode, func(t *testing.T) {
			topic := draft
			if mode == "explicit" {
				topic.UnifiedSearchParameters = []topicUnifiedParameter{{ParameterID: "param_year", Required: true}}
			}
			if err := topic.resolveUnifiedSearch(tenant); err != nil {
				t.Fatal(err)
			}
			if mode == "previous release" {
				// The old resolver only published the direct binding for area.
				topic.DatasetInputsResolved = false
				topic.SearchParameters = topic.SearchParameters[:1]
				topic.SearchParameters[0].Bindings = topic.SearchParameters[0].Bindings[:1]
				topic.SearchParameters[0].Description = "已发布的地区说明"
			}
			release, err := json.Marshal(topic)
			if err != nil {
				t.Fatal(err)
			}
			loaded, err := service.serviceSearchTopic(tenant, release)
			if err != nil {
				t.Fatal(err)
			}
			input := map[string]any{"year": "2026"}
			want := "2026"
			contract := topicDocumentParameters(service, loaded)
			if mode == "explicit" {
				if len(contract) != 1 || contract[0]["name"] != "year" || contract[0]["required"] != true {
					t.Fatalf("explicit contract = %+v", contract)
				}
				if _, err := loaded.normalizeSearch(nil, nil, map[string]any{"year": "2026", "area": "north"}); err == nil {
					t.Fatal("unselected parameter was accepted")
				}
			} else {
				if len(contract) != 2 || contract[0]["name"] != "area" || contract[1]["name"] != "year" || contract[1]["label"] != "年份" {
					t.Fatalf("automatic contract = %+v", contract)
				}
				if mode == "previous release" && contract[0]["description"] != "已发布的地区说明" {
					t.Fatalf("lost published description: %+v", contract[0])
				}
				input["area"], want = "north", "2026,north"
			}
			values, err := loaded.normalizeSearch(nil, nil, input)
			if err != nil {
				t.Fatal(err)
			}
			selected, legacy, err := loaded.datasetSearch(cfg, "orders", "daily", values, nil, nil)
			if err != nil || selected.APIInputValues["/scope"] != nil {
				t.Fatalf("joined input was assigned before the dataset read: %v, %v", selected.APIInputValues, err)
			}
			var server Server
			resolved, err := server.datasetQueryConfig(&request{tenant: tenant}, selected, "daily", legacy)
			if err != nil || resolved.APIInputValues["/scope"] != want || resolved.APIInputValues["/direct"] != input["area"] {
				t.Fatalf("upstream inputs = %+v, %v", resolved.APIInputValues, err)
			}
		})
	}
	// Order is observable upstream. A follow-current change that swaps members
	// must fail compatibility even though it still references the same assets.
	published := draft
	if err := published.resolveUnifiedSearch(tenant); err != nil {
		t.Fatal(err)
	}
	slices.Reverse(cfg.Datasets[0].APIInputParams[0].ParameterIDs)
	unit.Config, err = json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := published.validatePublishedUnifiedSearch(tenant); err == nil {
		t.Fatal("reordering a published input must require a new topic release")
	}
}

func TestPublishedImplicitUTCUsesShanghaiDefault(t *testing.T) {
	for _, sceneZone := range []string{"", "UTC", "America/New_York"} {
		t.Run(sceneZone, func(t *testing.T) {
			tenant := &tenantState{
				ParameterAssets: map[string]parameterAsset{"day": {Code: "business_day", Type: "date"}},
				Resources: map[string]map[string]*object{"scenes": {"event": {Versions: map[int]*version{1: {Config: json.RawMessage(
					`{"dataScope":{"businessTimeZone":"` + sceneZone + `"},"unifiedParameterBindings":[{"parameterId":"day","bindings":[
						{"fieldId":"event_at","operator":"eq","transform":"dayTimestamp"}]}]}`,
				)}}}}},
			}
			raw := json.RawMessage(`{"sections":[{"sectionCode":"events","sceneCode":"event","sceneVersion":1}],
				"unifiedSearchParameters":[{"parameterId":"day"}]}`)
			topic, err := configDecode[topicConfig](raw)
			if err != nil {
				t.Fatal(err)
			}
			if err := topic.resolveUnifiedSearch(tenant); err != nil {
				t.Fatal(err)
			}
			binding := &topic.SearchParameters[0].Bindings[0]
			if sceneZone == "" {
				binding.TimeZone = "UTC" // Default recorded by releases before this change.
			}
			if err := topic.validatePublishedUnifiedSearch(tenant); err != nil {
				t.Fatal(err)
			}
			condition, err := binding.searchCondition(topic.SearchParameters[0], "2026-11-29", sceneZone)
			want := map[string]string{"": "2026-11-28T16:00:00Z", "UTC": "2026-11-29T00:00:00Z", "America/New_York": "2026-11-29T05:00:00Z"}
			if err != nil || len(condition.All) != 2 || condition.All[0].Value != want[sceneZone] {
				t.Fatalf("day boundaries = %+v, %v", condition, err)
			}
		})
	}
}

func TestDataQueryConvertsTextToIntegerField(t *testing.T) {
	const automatic = `{"name":"主题","sections":[{"sectionCode":"codes","title":"编号","sceneCode":"unit","sceneVersion":1}]}`
	const explicit = `{"name":"主题","sections":[{"sectionCode":"codes","title":"编号","sceneCode":"unit","sceneVersion":1}],
		"unifiedSearchParameters":[{"parameterId":"param_code"},{"parameterId":"param_codes"}]}`
	for _, test := range []struct{ name, draft string }{{"automatic", automatic}, {"explicit", explicit}} {
		t.Run(test.name, func(t *testing.T) { verifyDataQueryTextToInteger(t, test.draft) })
	}
}

func verifyDataQueryTextToInteger(t *testing.T, draft string) {
	t.Helper()
	const unit = `{"name":"单元","dataScope":{"tableId":"codes"},"columns":[{"fieldId":"code","label":"编号","visible":true}],
		"unifiedParameterBindings":[{"parameterId":"param_code","bindings":[
			{"fieldId":"code","operator":"eq","valueSource":"raw","transform":"stringToInteger"}
		]},{"parameterId":"param_codes","bindings":[
			{"fieldId":"code","operator":"in","valueSource":"raw","transform":"stringToInteger"}
		]}]}`
	const serviceConfig = `{"managedByTopic":true,"topicCode":"codes","topicVersion":1,
		"sections":[{"sectionCode":"codes","publicFieldIds":["code"]}]}`
	current := 1
	tenant := &tenantState{
		ParameterAssets: map[string]parameterAsset{
			"param_code":  {ID: "param_code", Code: "code", Name: "编号", Type: "string"},
			"param_codes": {ID: "param_codes", Code: "codes", Name: "编号清单", Type: "string", Shape: "list"},
		},
		Resources: map[string]map[string]*object{
			"scenes": {"unit": {Code: "unit", CurrentVersion: &current, Versions: map[int]*version{1: {Version: 1, Config: json.RawMessage(unit)}}}},
		},
	}
	topic, err := configDecode[topicConfig](json.RawMessage(draft))
	if err != nil {
		t.Fatal(err)
	}
	release, err := topic.releaseConfig(tenant, json.RawMessage(draft))
	if err != nil {
		t.Fatal(err)
	}
	tenant.Resources["topics"] = map[string]*object{"codes": {Code: "codes", CurrentVersion: &current, Versions: map[int]*version{1: {Version: 1, Config: release}}}}
	authorized := &caller{Data: map[string]grant{"codes": {Organizations: []string{"allowed"}}}}
	table := engine.Table{ID: "codes", SortKeyFieldIDs: []string{"code"}, OrganizationFieldID: "organization",
		Fields: []engine.Field{{ID: "code", Alias: "code", Type: "integer"}, {ID: "organization", Type: "string"}}}
	rows := []engine.RawRow{{"code": 1234, "organization": "allowed"}, {"code": 1235, "organization": "allowed"}}
	server := &Server{tables: map[string]engine.Table{table.ID: table}, source: fieldValuesTestSource{rows: rows}}
	publishedTopic, err := configDecode[topicConfig](release)
	if err != nil {
		t.Fatal(err)
	}
	query := func(rawParams map[string]any) ([]engine.Row, error) {
		params, err := publishedTopic.normalizeSearch(nil, nil, rawParams)
		if err != nil {
			return nil, err
		}
		unitCfg, err := engine.DecodeConfig(json.RawMessage(unit))
		if err != nil {
			return nil, err
		}
		rq := &request{w: httptest.NewRecorder(), r: httptest.NewRequest(http.MethodPost, "/", nil), tenant: tenant}
		selected, applied, err := publishedTopic.datasetSearch(unitCfg, "codes", "", params, nil, nil)
		if err != nil {
			return nil, err
		}
		res, err := server.executeSelectedSceneDataset(rq, selected, "", authorized.Data, applied, engine.Options{Limit: 50, ScanLimit: 1000})
		return res.Rows, err
	}
	got, err := query(map[string]any{"code": "1234"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Data["code"] != int64(1234) {
		t.Fatalf("text filter returned %+v", got)
	}
	if _, err := query(map[string]any{"code": "1234.5"}); err == nil || asProblem(err).Field != "params.code" {
		t.Fatalf("numeric field should reject invalid integer text, got %v", err)
	}
	for _, rawParams := range []map[string]any{{"codes": "1234, 1235"}, {"codes": []any{"1234", "1235", "1234"}}} {
		got, err := query(rawParams)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 2 || got[0].Data["code"] != int64(1234) || got[1].Data["code"] != int64(1235) {
			t.Fatalf("list filter returned %+v", got)
		}
	}
	_ = serviceConfig
}

func TestAutomaticTopicSearchPreservesUnitParameters(t *testing.T) {
	const config = `{"name":"经营数据","dataScope":{"tableId":"sales"},
		"parameterBindings":[
			{"name":"as_of","type":"date","required":true,"default":"2026-11-29","fieldId":"day","operator":"eq"},
			{"name":"region","type":"string","required":true,"fieldId":"region","operator":"eq"}],
		"unifiedParameterBindings":[{"parameterId":"day","bindings":[{"fieldId":"period","operator":"eq","transform":"YYYYMMDD"}]},
			{"parameterId":"unused","bindings":[]},{"parameterId":"region_asset","bindings":[]}]}`
	const draft = `{"name":"主题","sections":[{"sectionCode":"sales","title":"经营数据","sceneCode":"sales","sceneVersion":1}]}`
	unit := &object{Code: "sales", Versions: map[int]*version{1: {Version: 1, Config: json.RawMessage(config)}}}
	tenant := &tenantState{
		Resources: map[string]map[string]*object{"scenes": {unit.Code: unit}},
		ParameterAssets: map[string]parameterAsset{
			"day": {Code: "as_of", Name: "日期", Type: "date"}, "unused": {Code: "unused", Name: "未关联", Type: "string"},
			"region_asset": {Code: "region", Name: "区域", Type: "string"},
		},
	}
	topic, err := configDecode[topicConfig](json.RawMessage(draft))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := topic.releaseConfig(tenant, json.RawMessage(draft))
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := (serviceConfig{ManagedByTopic: true}).serviceSearchTopic(tenant, raw)
	if err != nil {
		t.Fatal(err)
	}
	params := loaded.publicSearchContract()
	if len(params) != 2 || params[0]["name"] != "as_of" || params[0]["inputFormat"] != "YYYY-MM-DD" || params[0]["default"] != "2026-11-29" || params[1]["required"] != true {
		t.Fatalf("automatic parameter contract = %+v", params)
	}
	if _, err := loaded.normalizeSearch(nil, nil, nil); err == nil || asProblem(err).Field != "params.region" {
		t.Fatalf("required unit parameter was lost: %v", err)
	}
	unitConfig, err := engine.DecodeConfig(unit.Versions[1].Config)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		input map[string]any
		day   string
	}{
		{map[string]any{"region": "east"}, "2026-11-29"},
		{map[string]any{"as_of": "2026-11-28", "region": "east"}, "2026-11-28"},
	} {
		values, err := loaded.normalizeSearch(nil, nil, test.input)
		if err != nil {
			t.Fatal(err)
		}
		filtered, unitValues, err := loaded.datasetSearch(unitConfig, "sales", "", values, nil, nil)
		if err != nil || unitValues["as_of"] != test.day || unitValues["region"] != "east" || len(filtered.SearchConditions) != 1 ||
			filtered.SearchConditions[0].Value != strings.ReplaceAll(test.day, "-", "") {
			t.Fatalf("automatic filters = %+v, %+v, %v", filtered.SearchConditions, unitValues, err)
		}
	}
	draftRaw, err := topicDraftConfig(raw)
	if err != nil {
		t.Fatal(err)
	}
	restored, err := configDecode[topicConfig](draftRaw)
	if err != nil || restored.AutomaticSearch != nil || len(restored.SearchParameters) != 0 {
		t.Fatalf("resolved search leaked into the topic draft: %s (%v)", draftRaw, err)
	}
}

func TestTopicUnifiedSearchResolvesAndFiltersParticipatingDatasets(t *testing.T) {
	const dateAsset = "param_as_of"
	const operations = `{
		"name":"经营明细",
		"dataScope":{"tableId":"daily_table","businessTimeZone":"Asia/Shanghai"},
		"datasets":[
			{"datasetId":"daily","tableId":"daily_table"},
			{"datasetId":"events","tableId":"event_table","filter":{"fieldId":"region","operator":"eq","value":"EAST"}}
		],
		"unifiedParameterBindings":[{"parameterId":"param_as_of","bindings":[
			{"datasetId":"daily","fieldId":"day","operator":"eq","transform":"identity"},
			{"datasetId":"events","fieldId":"event_time","operator":"eq","valueSource":"raw","transform":"dayTimestamp"}
		]}]
	}`
	const rollups = `{
		"name":"经营汇总",
		"datasets":[{"datasetId":"totals","tableId":"total_table"},{"datasetId":"baseline","tableId":"baseline_table"}],
		"unifiedParameterBindings":[{"parameterId":"param_as_of","excludedDatasetIds":["baseline"],"bindings":[
			{"datasetId":"totals","fieldId":"batch","operator":"eq","transform":"identity","valueMap":[{"from":"2026-11-29","to":77}]}
		]}]
	}`
	current := 1
	tenant := &tenantState{
		ParameterAssets: map[string]parameterAsset{dateAsset: {ID: dateAsset, Code: "as_of", Name: "经营日期", Type: "date"}},
		Members:         map[string]string{"admin": "tenant_admin"},
		MemberGrants: map[string]map[string]grant{"admin": {
			"daily_table": {}, "event_table": {}, "total_table": {}, "baseline_table": {},
		}},
		Resources: map[string]map[string]*object{"scenes": {
			"operations": {Code: "operations", CurrentVersion: &current, Versions: map[int]*version{1: {Version: 1, Config: json.RawMessage(operations)}}},
			"rollups":    {Code: "rollups", CurrentVersion: &current, Versions: map[int]*version{1: {Version: 1, Config: json.RawMessage(rollups)}}},
		}},
	}
	server := &Server{tables: map[string]engine.Table{}}
	register := func(id string, fields ...engine.Field) {
		server.tables[id] = engine.Table{ID: id, Fields: append([]engine.Field{{ID: "id", Type: "integer"}}, fields...), SortKeyFieldIDs: []string{"id"}}
	}
	register("daily_table", engine.Field{ID: "day", Type: "date"}, engine.Field{ID: "status", Type: "string"})
	register("event_table", engine.Field{ID: "event_time", Type: "timestamp"}, engine.Field{ID: "region", Type: "string"})
	register("total_table", engine.Field{ID: "batch", Type: "integer"})
	register("baseline_table")
	const draft = `{
		"name":"经营看板","sections":[
			{"sectionCode":"details","title":"明细","sceneCode":"operations","sceneVersion":0},
			{"sectionCode":"summary","title":"汇总","sceneCode":"rollups","sceneVersion":1}
		],
		"unifiedSearchParameters":[{"parameterId":"param_as_of","required":true,"inputFormat":"YYYYMMDD"}],
		"searchParameters":[{"name":"status","description":"明细状态","type":"string","required":false,"bindings":[
			{"sectionCode":"details","datasetId":"daily","fieldId":"status","operator":"eq","transform":"identity"}
		]}]
	}`
	raw := json.RawMessage(draft)
	rq := &request{tenant: tenant, account: session{user: "admin"}}
	if err := server.validate(rq, "topics", raw); err != nil {
		t.Fatal(err)
	}
	topic, err := configDecode[topicConfig](raw)
	if err != nil {
		t.Fatal(err)
	}
	release, err := topic.releaseConfig(tenant, raw)
	if err != nil {
		t.Fatal(err)
	}
	topic, err = configDecode[topicConfig](release)
	if err != nil {
		t.Fatal(err)
	}
	if topic.Sections[0].Version != 1 || len(topic.SearchParameters) != 2 || topic.SearchParameters[0].Name != "status" {
		t.Fatalf("expected a pinned snapshot including the old manual binding and unified parameter, got %s", release)
	}
	draftFromRelease, err := topicDraftConfig(release)
	if err != nil {
		t.Fatal(err)
	}
	restored, err := configDecode[topicConfig](draftFromRelease)
	if err != nil || len(restored.SearchParameters) != 1 || restored.SearchParameters[0].Name != "status" ||
		len(restored.UnifiedSearchParameters) != 1 || restored.UnifiedSearchParameters[0].ParameterID != dateAsset {
		t.Fatalf("restoring the snapshot must keep selections and manual mappings separate: %s (%v)", draftFromRelease, err)
	}
	compiled := topic.SearchParameters[1]
	if compiled.Name != "as_of" || compiled.Description != "经营日期" || !compiled.Required || len(compiled.Bindings) != 3 || compiled.Bindings[1].TimeZone != "Asia/Shanghai" || compiled.Bindings[1].ValueSource != "raw" {
		t.Fatalf("unexpected compiled parameter %+v", compiled)
	}
	if err := topic.validatePublishedUnifiedSearch(tenant); err != nil {
		t.Fatal(err)
	}
	if _, err := topic.normalizeSearch(nil, nil, nil); err == nil || asProblem(err).Field != "params.as_of" {
		t.Fatalf("required query parameter did not report an error: %v", err)
	}
	values, err := topic.normalizeSearch(nil, nil, map[string]any{"as_of": "20261129", "status": "closed"})
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		section int
		dataset string
		rows    []engine.RawRow
		ids     []int64
	}{
		{0, "daily", []engine.RawRow{
			{"id": 1, "day": "2026-11-29", "status": "closed"},
			{"id": 2, "day": "2026-11-29", "status": "open"},
			{"id": 3, "day": "2026-11-28", "status": "closed"},
		}, []int64{1}},
		{0, "events", []engine.RawRow{
			{"id": 1, "event_time": "2026-11-28T15:59:59Z", "region": "EAST"},
			{"id": 2, "event_time": "2026-11-28T16:00:00Z", "region": "EAST"},
			{"id": 3, "event_time": "2026-11-29T15:59:59Z", "region": "EAST"},
			{"id": 4, "event_time": "2026-11-29T15:59:59Z", "region": "WEST"},
			{"id": 5, "event_time": "2026-11-29T16:00:00Z", "region": "EAST"},
		}, []int64{2, 3}},
		{1, "totals", []engine.RawRow{{"id": 1, "batch": 77}, {"id": 2, "batch": 78}}, []int64{1}},
		{1, "baseline", []engine.RawRow{{"id": 1}, {"id": 2}}, []int64{1, 2}},
	} {
		t.Run(test.dataset, func(t *testing.T) {
			entry := topic.Sections[test.section]
			cfg, err := engine.DecodeConfig(entry.reference().snapshot(tenant).Config)
			if err != nil {
				t.Fatal(err)
			}
			selected, ok := cfg.ForDataset(test.dataset)
			if !ok {
				t.Fatal("could not select dataset")
			}
			selected, params, err := topic.datasetSearch(selected, entry.Code, test.dataset, values, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			result, err := engine.Execute(context.Background(), selected, server.tables[selected.DataScope.TableID], test.rows, params, engine.Options{IncludeSourceKeys: true})
			if err != nil {
				t.Fatal(err)
			}
			ids := make([]int64, 0, len(result.Rows))
			for _, row := range result.Rows {
				ids = append(ids, row.SourceKey[0].(int64))
			}
			if !slices.Equal(ids, test.ids) {
				t.Fatalf("got source keys %v, want %v", ids, test.ids)
			}
			if test.dataset == "totals" {
				if _, _, err := topic.datasetSearch(selected, entry.Code, test.dataset, map[string]any{"as_of": "2026-11-30"}, nil, nil); err == nil || asProblem(err).Field != "params.as_of" {
					t.Fatalf("unmapped request should report parameter error, got %v", err)
				}
			}
		})
	}
}

func TestTopicUnifiedSearchFollowCompatibility(t *testing.T) {
	const draft = `{"name":"区域经营","sections":[
		{"sectionCode":"sales","title":"经营","sceneCode":"sales","followCurrent":true}
	],"unifiedSearchParameters":[{"parameterId":"param_region","required":true}]}`
	const original = `{"name":"经营","dataScope":{"tableId":"sales_table"},"unifiedParameterBindings":[{
		"parameterId":"param_region","bindings":[{"fieldId":"region","operator":"eq","transform":"identity",
		"valueMap":[{"from":"east","to":"E"},{"from":"west","to":"W"}]}]
	}]}`
	const compatible = `{"name":"经营第二版","dataScope":{"tableId":"sales_table"},"unifiedParameterBindings":[{
		"parameterId":"param_region","bindings":[{"fieldId":"region","operator":"eq","valueSource":"valueMap","transform":"identity",
		"valueMap":[{"from":"west","to":"W"},{"from":"east","to":"E"}]}]
	}]}`
	const incompatible = `{"name":"经营第三版","dataScope":{"tableId":"sales_table"},"unifiedParameterBindings":[{
		"parameterId":"param_region","bindings":[{"fieldId":"region","operator":"eq","transform":"identity",
		"valueMap":[{"from":"east","to":"East"},{"from":"west","to":"W"}]}]
	}]}`
	unitCurrent, topicCurrent := 1, 1
	unit := &object{Code: "sales", CurrentVersion: &unitCurrent, Versions: map[int]*version{
		1: {Version: 1, Config: json.RawMessage(original)},
		2: {Version: 2, Config: json.RawMessage(compatible)},
		3: {Version: 3, Config: json.RawMessage(incompatible)},
	}}
	tenant := &tenantState{ParameterAssets: map[string]parameterAsset{
		"param_region": {ID: "param_region", Code: "region", Name: "区域", Type: "string"},
	}, Members: map[string]string{"admin": "tenant_admin"}, MemberGrants: map[string]map[string]grant{"admin": {"sales_table": {}}},
		Resources: map[string]map[string]*object{"scenes": {unit.Code: unit}},
	}
	raw := json.RawMessage(draft)
	topic, err := configDecode[topicConfig](raw)
	if err != nil {
		t.Fatal(err)
	}
	released, err := topic.releaseConfig(tenant, raw)
	if err != nil {
		t.Fatal(err)
	}
	published, err := configDecode[topicConfig](released)
	if err != nil {
		t.Fatal(err)
	}
	tenant.Resources["topics"] = map[string]*object{"operations": {
		Code: "operations", CurrentVersion: &topicCurrent, Versions: map[int]*version{1: {Version: 1, Config: released}},
	}}
	server := &Server{tables: map[string]engine.Table{"sales_table": {ID: "sales_table", Fields: []engine.Field{{ID: "region", Type: "string"}}}}}
	rq := &request{tenant: tenant, account: session{user: "admin"}}
	if affected := server.releaseImpact(rq, "scenes", unit, unit.Versions[2]); len(affected) != 1 || affected[0].Warning != "" {
		t.Fatalf("ordering distinct value mappings is compatible: %+v", affected)
	}
	affected := server.releaseImpact(rq, "scenes", unit, unit.Versions[3])
	// 主题跟随最新单元并重新解析检索参数，映射变化不需要修复；锁定版本的对外服务由 Release 隔离。
	if len(affected) != 1 || affected[0].Warning != "" {
		t.Fatalf("a following topic must resolve the new mapping by itself: %+v", affected)
	}
	unitCurrent = 3
	if err := published.validatePublishedUnifiedSearch(tenant); err == nil {
		t.Fatal("a stale snapshot must identify the incompatible upstream change")
	}
	if _, err := (serviceConfig{ManagedByTopic: true}).serviceSearchTopic(tenant, released); err == nil || asProblem(err).Code != "CONFIGURATION_UNAVAILABLE" {
		t.Fatalf("a topic-managed service must reject an incompatible snapshot, got %v", err)
	}
	if legacy, err := (serviceConfig{}).serviceSearchTopic(tenant, released); err != nil || len(legacy.SearchParameters) != 0 {
		t.Fatalf("a legacy service should retain its own parameters, got %+v (%v)", legacy.SearchParameters, err)
	}
	if got := published.SearchParameters[0].Bindings[0].ValueMap[0].To; got != "E" {
		t.Fatalf("the previous published snapshot was changed to %v", got)
	}
}
