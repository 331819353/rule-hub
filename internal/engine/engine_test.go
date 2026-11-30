package engine

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
)

func standardParams(region string) map[string]any {
	return map[string]any{"region": region, "startDate": "2026-11-01", "endDateExclusive": "2026-11-08"}
}

func executeFixture(t *testing.T, cfg Config, table Table, params map[string]any, opts Options) Result {
	t.Helper()
	result, err := Execute(context.Background(), cfg, table, FixtureRows(table.ID), params, opts)
	if err != nil {
		t.Fatalf("execute: %v (%+v)", err, err)
	}
	return result
}

func ticketIDs(rows []Row) []string {
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.Data["ticketId"].(string))
	}
	return ids
}

func TestStandardTicketLoop(t *testing.T) {
	detail, daily := FixtureTables()[0], FixtureTables()[1]
	params := standardParams("east")
	opts := Options{OrganizationIDs: []string{"org_a"}}
	cfg := FixtureConfig(detail.ID)
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err = DecodeConfig(raw)
	if err != nil {
		t.Fatal(err)
	}
	list := executeFixture(t, cfg, detail, params, opts)
	if got := ticketIDs(list.Rows); !reflect.DeepEqual(got, []string{"T100", "T101", "T106"}) {
		t.Fatalf("details %v", got)
	}
	first := list.Rows[0]
	if first.Data["urgency"] != "high" || first.Style.Cells["urgency"].Highlight != "warning" ||
		len(first.Hits) != 2 || first.Hits[0].Kind != "logic" || first.Hits[1].Kind != "style" {
		t.Fatalf("first row %+v", first)
	}
	for _, row := range list.Rows[1:] {
		if row.Data["urgency"] != "normal" || len(row.Hits) != 0 || len(row.Style.Cells) != 0 {
			t.Fatalf("normal row %+v", row)
		}
	}
	counts := executeFixture(t, FixtureConfig(daily.ID), daily, params, opts)
	want := []Row{
		{Data: map[string]any{"statDate": "2026-11-01", "ticketCount": int64(1)}},
		{Data: map[string]any{"statDate": "2026-11-03", "ticketCount": int64(2)}},
	}
	if !reflect.DeepEqual(counts.Rows, want) {
		t.Fatalf("daily %+v", counts.Rows)
	}
	west := executeFixture(t, cfg, detail, standardParams("west"), opts)
	if got := ticketIDs(west.Rows); !reflect.DeepEqual(got, []string{"T102"}) {
		t.Fatalf("west details %v", got)
	}
	westDaily := executeFixture(t, FixtureConfig(daily.ID), daily, standardParams("west"), opts)
	if len(westDaily.Rows) != 1 || westDaily.Rows[0].Data["ticketCount"] != int64(1) || westDaily.Rows[0].Data["statDate"] != "2026-11-03" {
		t.Fatalf("west daily %+v", westDaily)
	}
}

func TestDateStartOfDayDefaultsToShanghai(t *testing.T) {
	table := FixtureTables()[0]
	cfg := FixtureConfig(table.ID)
	cfg.DataScope.BusinessTimeZone = ""
	result := executeFixture(t, cfg, table, standardParams("east"), Options{OrganizationIDs: []string{"org_a"}})
	if got := ticketIDs(result.Rows); !reflect.DeepEqual(got, []string{"T100", "T101", "T106"}) {
		t.Fatalf("details with Shanghai date boundaries: %v", got)
	}
}

func TestCursorUsesLastProcessedCandidate(t *testing.T) {
	table := FixtureTables()[0]
	cfg := FixtureConfig(table.ID)
	cfg.LogicRules = append(cfg.LogicRules, Rule{
		RuleID: "drop-first", Name: "移除首条工单", Enabled: true, Order: 2,
		Condition: Condition{FieldID: "fld_ticket_id", Operator: "eq", Value: "T100"},
		Action:    Action{Type: "dropRow"},
	})
	opts := Options{OrganizationIDs: []string{"org_a"}, Limit: 1, ScanLimit: 1}
	params := standardParams("east")
	first := executeFixture(t, cfg, table, params, opts)
	if len(first.Rows) != 0 || !first.ScanLimited || !first.Truncated || !reflect.DeepEqual(first.LastKey, []any{"T100"}) {
		t.Fatalf("first page %+v", first)
	}
	opts.After = first.LastKey
	second := executeFixture(t, cfg, table, params, opts)
	if got := ticketIDs(second.Rows); !reflect.DeepEqual(got, []string{"T101"}) || !second.Truncated {
		t.Fatalf("second page %+v", second)
	}
	opts.After = second.LastKey
	third := executeFixture(t, cfg, table, params, opts)
	if got := ticketIDs(third.Rows); !reflect.DeepEqual(got, []string{"T106"}) || third.Truncated {
		t.Fatalf("third page %+v", third)
	}
}

func TestPermissionProjectionAndPublicRules(t *testing.T) {
	table := FixtureTables()[0]
	cfg := FixtureConfig(table.ID)
	opts := Options{OrganizationIDs: []string{"org_a"}, ReadableFieldIDs: []string{"fld_ticket_id"}}
	result := executeFixture(t, cfg, table, standardParams("east"), opts)
	if len(result.Columns) != 1 || result.Columns[0].Field != "ticketId" ||
		len(result.Rows[0].Data) != 1 || len(result.Rows[0].Hits) != 0 || len(result.Rows[0].Style.Cells) != 0 {
		t.Fatalf("restricted result %+v", result)
	}
	ids := []string{"logic_urgency", "style_urgency"}
	rules, err := PublicRules(cfg, table, ids, opts)
	if err != nil || len(rules.DerivedFields)+len(rules.LogicRules)+len(rules.StyleRules) != 0 {
		t.Fatalf("restricted rules %+v, %v", rules, err)
	}
	rules, err = PublicRules(cfg, table, ids, Options{})
	if err != nil || len(rules.LogicRules) != 1 || len(rules.StyleRules) != 1 {
		t.Fatalf("public rules %+v, %v", rules, err)
	}
	if rules.Columns[0].FieldID != "" || rules.LogicRules[0]["condition"].(map[string]any)["field"] != "priority" ||
		rules.StyleRules[0]["action"].(map[string]any)["field"] != "urgency" {
		t.Fatalf("private identifiers in public rules %+v", rules)
	}
}

func TestOptionalParameterLeafAndGrouping(t *testing.T) {
	table := FixtureTables()[0]
	cfg := FixtureConfig(table.ID)
	cfg.ParameterBindings[0].Required = false
	cfg.DataScope.FixedFilter = &Condition{Any: []Condition{
		{All: []Condition{{FieldID: "fld_region", Operator: "eq", Parameter: "region"}}},
		{FieldID: "fld_is_test", Operator: "eq", Value: false},
	}}
	params := standardParams("east")
	delete(params, "region")
	result := executeFixture(t, cfg, table, params, Options{OrganizationIDs: []string{"org_a"}})
	if got := ticketIDs(result.Rows); !reflect.DeepEqual(got, []string{"T100", "T101", "T102", "T106"}) {
		t.Fatalf("absent parameter results %v", got)
	}
	cfg.DataScope.FixedFilter.Any = cfg.DataScope.FixedFilter.Any[:1]
	result = executeFixture(t, cfg, table, params, Options{OrganizationIDs: []string{"org_a"}})
	if got := ticketIDs(result.Rows); !reflect.DeepEqual(got, []string{"T100", "T101", "T102", "T103", "T106"}) {
		t.Fatalf("removed filter results %v", got)
	}
}

func TestWriteOrderAndStyles(t *testing.T) {
	table := FixtureTables()[0]
	cfg := FixtureConfig(table.ID)
	cfg.LogicRules = append([]Rule{{
		RuleID: "last", Name: "覆盖紧急等级", Enabled: true, Order: 2,
		Condition: Condition{FieldID: "derived_urgency", Operator: "eq", Value: "high"},
		Action:    Action{Type: "setField", FieldID: "derived_urgency", Value: "urgent"},
	}}, cfg.LogicRules...)
	cfg.StyleRules[0].Condition.Value = "urgent"
	cfg.StyleRules = append(cfg.StyleRules, Rule{
		RuleID: "last-style", Name: "覆盖标识", Enabled: true, Order: 2,
		Condition: cfg.StyleRules[0].Condition,
		Action:    Action{Type: "setCellStyle", FieldID: "derived_urgency", Style: Highlight{Highlight: "critical"}},
	})
	result := executeFixture(t, cfg, table, standardParams("east"), Options{OrganizationIDs: []string{"org_a"}})
	row := result.Rows[0]
	if row.Data["urgency"] != "urgent" || row.Style.Cells["urgency"].Highlight != "critical" || len(row.Hits) != 4 {
		t.Fatalf("overridden first row %+v", row)
	}
}

func TestInvalidParametersAndExactNormalization(t *testing.T) {
	table := FixtureTables()[0]
	cfg := FixtureConfig(table.ID)
	opts := Options{OrganizationIDs: []string{"org_a"}}
	for _, test := range []struct {
		key   string
		value any
	}{{"region", nil}, {"region", "south"}, {"unknown", "value"}, {"endDateExclusive", "2026-11-01"}} {
		params := standardParams("east")
		params[test.key] = test.value
		_, err := CheckQuery(cfg, table, params, opts)
		var queryErr *Error
		if !errors.As(err, &queryErr) || queryErr.Code != "INVALID_PARAMETERS" || queryErr.Field != "params."+test.key {
			t.Fatalf("%s: %+v", test.key, err)
		}
	}
	integer := []Parameter{{Name: "n", Type: "integer", Required: true}}
	for _, raw := range []json.Number{"9007199254740991.1", "9007199254740992", "1e999999999"} {
		if _, err := NormalizeParams(integer, nil, map[string]any{"n": raw}); err == nil {
			t.Fatalf("accepted numeric value %s", raw)
		}
	}
	decls := []Parameter{
		{Name: "d", Type: "decimal", Default: "-000.0200", Min: "-0.03", Max: "-0.01"},
		{Name: "ts", Type: "timestamp", Required: true},
	}
	params, err := NormalizeParams(decls, nil, map[string]any{"ts": "2026-11-01T00:00:00+08:00"})
	if err != nil || params["d"] != "-0.02" || params["ts"] != "2026-10-31T16:00:00Z" {
		t.Fatalf("normalization %+v, %v", params, err)
	}
}
