package engine

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"
)

func TestSQLSourceProjectionMatchesFullExecution(t *testing.T) {
	table := FixtureTables()[0]
	cfg := FixtureConfig(table.ID)
	for _, id := range []string{"sequence", "comparison", "optional", "secret"} {
		table.Fields = append(table.Fields, Field{ID: id, Alias: id, ColumnName: id, Type: "string"})
	}
	table.SortKeyFieldIDs = append(table.SortKeyFieldIDs, "sequence")
	cfg.Columns = append(cfg.Columns, ConfigColumn{FieldID: "secret", Label: "private", Visible: true})
	cfg.ParameterBindings = append(cfg.ParameterBindings, ParameterBinding{
		Parameter: Parameter{Name: "optional", Type: "string"}, FieldID: "optional", Operator: "eq",
	})
	cfg.DataScope.FixedFilter = &Condition{All: []Condition{*cfg.DataScope.FixedFilter, {
		FieldID: "optional", Operator: "eq", Parameter: "optional",
	}}}
	cfg.LogicRules[0].Condition = Condition{All: []Condition{cfg.LogicRules[0].Condition, {
		FieldID: "fld_priority", Operator: "eq", RightFieldID: "comparison",
	}}}
	cfg.StyleRules = append(cfg.StyleRules, Rule{
		RuleID: "hiddenStyle", Name: "hidden cell", Order: 2, Enabled: true,
		Condition: Condition{FieldID: "secret", Operator: "eq", Value: "example"},
		Action:    Action{Type: "setCellStyle", FieldID: "secret", Style: Highlight{Highlight: "warning"}},
	})
	cfg.LogicRules = append(cfg.LogicRules, Rule{
		RuleID: "inactive", Name: "inactive rule", Order: 2, Enabled: false,
		Condition: Condition{FieldID: "secret", Operator: "eq", Value: "example"}, Action: Action{Type: "dropRow"},
	})
	// The physical key, organization, filters and both comparison operands are
	// hidden in the response but required to produce its derived field and style.
	opts := Options{OrganizationIDs: []string{"org_a"}, PublicFieldIDs: []string{"derived_urgency"}, IncludeSourceKeys: true}
	params := standardParams("east")
	applied, err := CheckQuery(cfg, table, params, opts)
	if err != nil {
		t.Fatal(err)
	}
	fullRows := FixtureRows(table.ID)
	for _, row := range fullRows {
		row["comparison"], row["sequence"], row["optional"], row["secret"] = row["fld_priority"], "1", "yes", "example"
	}
	run := func(rows []RawRow, opts Options) (Result, error) {
		return Execute(context.Background(), cfg, table, rows, params, opts)
	}
	want, err := run(fullRows, opts)
	if err != nil {
		t.Fatal(err)
	}
	opts.SourceProjection = SelectSourceFields(cfg, table, opts, applied)
	selected := opts.SourceProjection.Fields(table)
	var ids []string
	for _, field := range selected {
		ids = append(ids, field.ID)
	}
	if !slices.Equal(ids, []string{"fld_ticket_id", "fld_org", "fld_region", "fld_created_at", "fld_priority", "fld_is_test", "sequence", "comparison"}) {
		t.Fatalf("unexpected physical columns %v", ids)
	}
	projected := make([]RawRow, 0, len(fullRows))
	for _, row := range fullRows {
		partial := RawRow{}
		for _, id := range ids {
			partial[id] = row[id]
		}
		projected = append(projected, partial)
	}
	got, err := run(projected, opts)
	if err != nil || !reflect.DeepEqual(got, want) || len(got.Rows) == 0 || got.Rows[0].Data["urgency"] != "high" {
		t.Fatalf("projected result %+v, err %v; want %+v", got, err, want)
	}
	requireContractError := func(rows []RawRow, o Options) {
		t.Helper()
		_, err := run(rows, o)
		var sourceError *Error
		if !errors.As(err, &sourceError) || sourceError.Code != "CONFIGURATION_UNAVAILABLE" {
			t.Fatalf("expected source contract validation, got %v", err)
		}
	}
	// Registered fields are never required, so a row that does not carry one
	// reads it as null: full-row validation and the projected read agree.
	strict := opts
	strict.SourceProjection = SourceProjection{}
	if got, err := run(projected, strict); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("full-row validation of a projected read: %+v, err %v; want %+v", got, err, want)
	}
	delete(projected[0], "comparison")
	missing, err := run(projected, opts)
	if err != nil || len(missing.Rows) == 0 || missing.Rows[0].Data["urgency"] != "normal" {
		t.Fatalf("a missing registered field must read as null: %+v, err %v", missing, err)
	}
	projected[0]["comparison"] = 1
	requireContractError(projected, opts)
	params["optional"] = "yes"
	applied, err = CheckQuery(cfg, table, params, opts)
	if err != nil {
		t.Fatal(err)
	}
	active := SelectSourceFields(cfg, table, opts, applied).Fields(table)
	if !slices.ContainsFunc(active, func(f Field) bool { return f.ID == "optional" }) {
		t.Fatal("active optional filter requires its physical field")
	}
	denied := opts
	denied.UsableFieldIDs = ids
	if _, err := CheckQuery(cfg, table, params, denied); err == nil {
		t.Fatal("source projection must preserve the usage requirement for configured fields")
	}
}
