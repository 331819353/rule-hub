package platform

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"testing"

	"rulehub/internal/engine"
)

type fieldValuesTestSource struct {
	SampleSource
	rows []engine.RawRow
}

func (s fieldValuesTestSource) Rows(_ context.Context, _ string, organizations []string) ([]engine.RawRow, error) {
	return slices.DeleteFunc(slices.Clone(s.rows), func(row engine.RawRow) bool {
		return !slices.Contains(organizations, row["organization"].(string))
	}), nil
}

func TestSceneFieldValuesPagesReadableDistinctValues(t *testing.T) {
	const tableID = "table"
	const fieldID = "value"
	table := engine.Table{ID: tableID, OrganizationFieldID: "organization",
		Fields: []engine.Field{{ID: fieldID, Type: "string", Nullable: true}}}
	rows := []engine.RawRow{
		{"organization": "allowed", fieldID: ""},
		{"organization": "allowed", fieldID: nil},
		{"organization": "allowed", fieldID: ""},
		{"organization": "hidden", fieldID: "hidden"},
	}
	for i := range 52 {
		rows = append(rows, engine.RawRow{"organization": "allowed", fieldID: strconv.Itoa(i)})
	}
	s := &Server{source: fieldValuesTestSource{rows: rows}, tables: map[string]engine.Table{tableID: table}}
	access := grant{Organizations: []string{"allowed"}, Usable: []string{fieldID}, Readable: []string{fieldID}}
	tables := map[string]grant{tableID: access}
	rq := &request{account: session{user: "analyst"}, tenant: &tenantState{MemberGrants: map[string]map[string]grant{"analyst": tables}}}

	check := func(query string, count int, next any) []any {
		t.Helper()
		rq.r = httptest.NewRequest(http.MethodGet, "/result-tables/"+tableID+"/values?fieldId="+fieldID+query, nil)
		response, status, err := s.sceneFieldValues(rq, tableID)
		if err != nil || status != http.StatusOK {
			t.Fatalf("request %q returned status %d and error %v", query, status, err)
		}
		page := response.(body)
		values := page["values"].([]any)
		if len(values) != count || page["nextOffset"] != next {
			t.Fatalf("request %q returned %d values and nextOffset %v", query, len(values), page["nextOffset"])
		}
		return values
	}
	if sample := check("", 50, nil); slices.Contains(sample, nil) {
		t.Fatalf("legacy sample included null: %v", sample)
	}
	if firstPage := check("&limit=50", 50, 50); !slices.Equal(firstPage[:2], []any{"", nil}) {
		t.Fatalf("first two page values = %v, want empty string and null", firstPage[:2])
	}
	if lastPage := check("&limit=50&offset=50", 4, nil); !slices.Equal(lastPage, []any{"48", "49", "50", "51"}) {
		t.Fatalf("last page = %v", lastPage)
	}
	access.Readable = nil
	tables[tableID] = access
	if _, _, err := s.sceneFieldValues(rq, tableID); err == nil || err.(*problem).Status != http.StatusNotFound {
		t.Fatalf("use-only grant returned %v, want a 404 error", err)
	}
}
