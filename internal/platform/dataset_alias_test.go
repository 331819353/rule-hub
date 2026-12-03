package platform

import (
	"strings"
	"testing"

	"rulehub/internal/engine"
)

// A dataset alias travels with the saved scene configuration. The save path
// validates it without touching the result table it names.
func TestValidateSceneConfigChecksDatasetAlias(t *testing.T) {
	table := engine.Table{ID: "tickets", SourceID: "src_tickets", SortKeyFieldIDs: []string{"id"},
		Fields: []engine.Field{{ID: "id", Alias: "id", Type: "integer"}}}
	s := &Server{tables: map[string]engine.Table{table.ID: table}}
	rq := &request{tenant: &tenantState{}}
	cfg := func(alias string) engine.Config {
		return engine.Config{Name: "工单分析", Datasets: []engine.Dataset{
			{DatasetID: "details", Name: alias, SourceID: "src_tickets", TableID: "tickets"},
		}}
	}
	if err := s.validateSceneConfig(rq, cfg("工单明细")); err != nil {
		t.Fatalf("a dataset alias should be accepted: %v", err)
	}
	if err := s.validateSceneConfig(rq, cfg(strings.Repeat("字", 41))); err == nil {
		t.Fatal("an over-long dataset alias should be rejected on save")
	} else if p := asProblem(err); p.Field != "/config" || len(p.Issues) == 0 || p.Issues[0].Field != "/config/datasets/0/name" {
		t.Fatalf("the alias issue should point at its dataset: %+v", err)
	}
	if err := s.validateSceneConfig(rq, cfg(" 工单明细 ")); err == nil {
		t.Fatal("a padded dataset alias should be rejected on save")
	}
}
