package platform

import (
	"slices"
	"testing"

	"rulehub/internal/apiconnection"
	"rulehub/internal/dbconnection"
	"rulehub/internal/engine"
)

// reinferEntry is an older registration: a numeric amount stored as text, a
// text region with stale samples, an organization field and no nested columns.
func reinferEntry() resultRegistration {
	table := engine.Table{ID: "tbl_local_abc", MetadataRevision: 3, OrganizationFieldID: "fld_abc_3", SortKeyFieldIDs: []string{"fld_abc_1"},
		Fields: []engine.Field{
			{ID: "fld_abc_1", Alias: "amount", ColumnName: "amount", Type: "string", Enum: []any{"1"}},
			{ID: "fld_abc_2", Alias: "region", ColumnName: "region", Type: "string"},
			{ID: "fld_abc_3", Alias: "org", ColumnName: "org", Type: "string"},
			{ID: "fld_abc_4", Alias: "legacy", ColumnName: "legacy", Type: "integer"},
		}}
	relation := dbconnection.ResultTable{Columns: []dbconnection.ResultColumn{
		{Name: "amount", Type: "string"}, {Name: "region", Type: "string"}, {Name: "org", Type: "string"}, {Name: "legacy", Type: "integer"}}}
	return resultRegistration{Table: table, Relation: relation, API: &apiconnection.ResultEndpoint{},
		SampleValues: map[string][]string{"fld_abc_2": {"old"}}}
}

// The plan changes types and offers new columns while keeping field IDs and
// aliases; the organization field stays text and vanished columns are listed.
func TestReinferencePlanKeepsFieldIdentities(t *testing.T) {
	found := apiconnection.DiscoveredResult{Columns: []apiconnection.DiscoveredColumn{
		{Name: "amount", Type: "decimal"},
		{Name: "region", Type: "string", SampleValues: []string{"east", "west"}},
		{Name: "org", Type: "integer"},
		{Name: "customer.level", Type: "string", Nullable: true, SampleValues: []string{"A"}},
		{Name: "customerLevel", Type: "integer"},
	}}
	plan := planReinference(reinferEntry(), found)
	kinds := map[string]reinferChange{}
	for _, change := range plan.Changes {
		kinds[change.ColumnName] = change
	}
	if c := kinds["amount"]; c.Kind != "type" || c.FieldID != "fld_abc_1" || c.From != "string" || c.To != "decimal" {
		t.Fatalf("amount must become decimal on its existing field: %+v", c)
	}
	if _, ok := kinds["org"]; ok || len(plan.SkippedColumns) != 1 || plan.SkippedColumns[0].ColumnName != "org" {
		t.Fatalf("the organization field must stay text: %+v", plan)
	}
	if c := kinds["customer.level"]; c.Kind != "added" || c.Alias == "" || c.Alias == "customerLevel" {
		t.Fatalf("a nested column needs an alias unique among proposed ones: %+v", c)
	}
	if !slices.Equal(plan.MissingColumns, []string{"legacy"}) || plan.MetadataRevision != 3 {
		t.Fatalf("vanished columns are reported, not removed: %+v", plan)
	}
	if !slices.Equal(plan.SampleValues["fld_abc_2"], []string{"east", "west"}) || plan.SampleValues["customer.level"] == nil {
		t.Fatalf("samples are refreshed by field ID or by new column name: %+v", plan.SampleValues)
	}
}

// Applying keeps unselected fields untouched, clears enumerations on changed
// types, gives added columns new IDs and refreshes text samples only.
func TestApplyReinferenceUpdatesOnlySelectedChanges(t *testing.T) {
	entry := reinferEntry()
	found := apiconnection.DiscoveredResult{Columns: []apiconnection.DiscoveredColumn{
		{Name: "amount", Type: "decimal"}, {Name: "region", Type: "string", SampleValues: []string{"east"}},
		{Name: "org", Type: "string"}, {Name: "legacy", Type: "integer"}, {Name: "customer.level", Type: "string", Nullable: true, SampleValues: []string{"A"}},
	}}
	plan := planReinference(entry, found)
	if _, err := selectReinferChanges(plan.Changes, []string{"nope"}); asProblem(err).Code != "INVALID_REQUEST" {
		t.Fatalf("an unknown column must be refused: %v", err)
	}
	selected, err := selectReinferChanges(plan.Changes, []string{"customer.level"})
	if err != nil || len(selected) != 1 {
		t.Fatalf("selection failed: %v %+v", err, selected)
	}
	updated := applyReinference(entry, selected, plan.SampleValues)
	if updated.Table.Fields[0].Type != "string" || len(updated.Table.Fields[0].Enum) != 1 {
		t.Fatal("an unselected change must leave the field as stored")
	}
	added := updated.Table.Fields[len(updated.Table.Fields)-1]
	if added.ID != "fld_abc_5" || added.ColumnName != "customer.level" || !added.Nullable || updated.Relation.Columns[len(updated.Relation.Columns)-1].Name != "customer.level" {
		t.Fatalf("an added column must get the next ID and a relation column: %+v", added)
	}
	if !slices.Equal(updated.SampleValues["fld_abc_2"], []string{"east"}) || !slices.Equal(updated.SampleValues[added.ID], []string{"A"}) {
		t.Fatalf("text samples must be refreshed and keyed by field ID: %+v", updated.SampleValues)
	}
	if len(entry.Table.Fields) != 4 || entry.SampleValues["fld_abc_2"][0] != "old" {
		t.Fatal("the stored registration must not change in place")
	}
	all := applyReinference(entry, plan.Changes, plan.SampleValues)
	if all.Table.Fields[0].Type != "decimal" || all.Table.Fields[0].Enum != nil || all.Relation.Columns[0].Type != "decimal" {
		t.Fatalf("a type change clears the enumeration and updates the relation: %+v", all.Table.Fields[0])
	}
	if all.Table.SortKeyFieldIDs[0] != "fld_abc_1" || all.Table.MetadataRevision != 3 {
		t.Fatal("sort keys stay; the caller bumps the revision on save")
	}
}

// Database tables and stale revisions are refused before the interface is read.
func TestReinferenceRejectsInvalidRequests(t *testing.T) {
	entry := reinferEntry()
	tenant := &tenantState{ResultRegistrations: map[string]resultRegistration{entry.Table.ID: entry}}
	database := entry
	database.API = nil
	for name, tc := range map[string]struct {
		payload string
		entry   resultRegistration
		code    string
	}{
		"database table": {`{"metadataRevision":3}`, database, "INVALID_CONFIGURATION"},
		"stale revision": {`{"metadataRevision":2,"apply":true}`, entry, "VERSION_CONFLICT"},
	} {
		_, _, err := (&Server{}).reinferResultTable(fieldTypeRequest(t, tenant, tc.payload), tc.entry)
		if got := asProblem(err).Code; got != tc.code {
			t.Errorf("%s: got %s (%v), want %s", name, got, err, tc.code)
		}
	}
}
