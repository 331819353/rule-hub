package platform

import (
	"context"
	"testing"

	"rulehub/internal/engine"
)

func TestTopicSearchConvertsDatesForEachDataset(t *testing.T) {
	targets := []struct {
		id, kind, transform       string
		match, secondMatch, other any
	}{
		{"compact", "string", "YYYYMMDD", "20261128", nil, "20261127"},
		{"dashed", "string", "YYYY-MM-DD", "2026-11-28", nil, "2026-11-27"},
		{"slashed", "string", "YYYY/MM/DD", "2026/11/28", nil, "2026/11/27"},
		{"numeric", "integer", "dateAsInteger", 20261128, nil, 20261127},
		{"native", "date", "identity", "2026-11-28", nil, "2026-11-27"},
		{"with_time", "timestamp", "dayTimestamp", "2026-11-27T16:00:00Z", "2026-11-28T15:59:59Z", "2026-11-28T16:00:00Z"},
	}
	param := topicSearchParameter{Name: "date", Type: "date", Required: true, Description: "经营日期"}
	for _, target := range targets {
		param.Bindings = append(param.Bindings, topicSearchBinding{SectionCode: "budget", DatasetID: target.id, FieldID: "period", Operator: "eq", Transform: target.transform})
	}
	topic := topicConfig{SearchParameters: []topicSearchParameter{param}}
	values, err := topic.normalizeSearch(nil, nil, map[string]any{"date": "20261128"})
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range targets {
		t.Run(target.id, func(t *testing.T) {
			table := engine.Table{ID: "example", Fields: []engine.Field{
				{ID: "id", Alias: "id", Type: "integer"},
				{ID: "period", Alias: "period", Type: target.kind},
				{ID: "region", Alias: "region", Type: "string"},
			}, SortKeyFieldIDs: []string{"id"}}
			cfg := engine.Config{Name: "经营分析", DataScope: engine.Scope{TableID: table.ID, BusinessTimeZone: "Asia/Shanghai",
				FixedFilter: &engine.Condition{FieldID: "region", Operator: "eq", Value: "EAST"}},
				Columns: []engine.ConfigColumn{{FieldID: "id", Visible: true, Label: "ID"}},
			}
			rows := []engine.RawRow{
				{"id": 1, "period": target.match, "region": "EAST"},
				{"id": 2, "period": target.other, "region": "EAST"},
				{"id": 3, "period": target.match, "region": "WEST"},
			}
			want := 1
			if target.secondMatch != nil {
				rows = append(rows, engine.RawRow{"id": 4, "period": target.secondMatch, "region": "EAST"})
				want++
			}
			selected, params, err := topic.datasetSearch(cfg, "budget", target.id, values, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			result, err := engine.Execute(context.Background(), selected, table, rows, params, engine.Options{})
			if err != nil || len(result.Rows) != want {
				t.Fatalf("got %v rows, want %d: %v (%v)", result.Rows, want, err, engine.Validate(selected, table))
			}
			// A field can filter rows even when it is omitted from the public projection, but it needs a usable-field grant.
			if _, err := engine.CheckQuery(selected, table, params, engine.Options{UsableFieldIDs: []string{"id", "region"}}); err == nil {
				t.Fatal("a caller must be allowed to use the mapped field")
			}
			unmapped, _, err := topic.datasetSearch(cfg, "unmapped", target.id, values, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if unmapped.DataScope.FixedFilter != cfg.DataScope.FixedFilter {
				t.Fatal("a parameter must not filter an unrelated section")
			}
		})
	}
}
