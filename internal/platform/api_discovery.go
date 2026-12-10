package platform

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"rulehub/internal/apiconnection"
	"rulehub/internal/dbconnection"
)

// apiResultTimeout bounds interface reads that run business aggregation. It is
// larger than any database budget because the remote system does the work.
const apiResultTimeout = 90 * time.Second

// autoRegisterLocalResult accepts just a source; everything else is inferred.
// Isolated (tenant-only) is the default because it needs no organization column,
// which is the other field a business user cannot supply.
func (s *Server) autoRegisterLocalResult(rq *request) (any, int, error) {
	var input struct {
		SourceID           string   `json:"sourceId"`
		Name               string   `json:"name"`
		OrganizationColumn string   `json:"organizationColumn"`
		Organizations      []string `json:"organizationIds"`
		Isolated           bool     `json:"isolated"`
	}
	if err := rq.decode(&input); err != nil {
		return nil, 0, err
	}
	source, ok := rq.tenant.Sources[input.SourceID]
	if !ok || !rq.canManageSource(source) {
		return nil, 0, missing()
	}
	name := strings.TrimSpace(input.Name)
	if name == "" {
		name = strings.TrimSpace(source.Name)
	}
	if name == "" {
		name = "接口结果"
	}
	isolated := input.Isolated || (input.OrganizationColumn == "" && len(input.Organizations) == 0)
	orgs := make([]string, 0, len(input.Organizations))
	for _, org := range input.Organizations {
		org = strings.TrimSpace(org)
		if org == "" || slices.Contains(orgs, org) {
			return nil, 0, invalid("组织标识须非空且不能重复", "/organizationIds")
		}
		orgs = append(orgs, org)
	}
	if isolated {
		orgs = nil
		input.OrganizationColumn = ""
	}
	return s.autoRegisterAPIResult(rq, input.SourceID, name, input.OrganizationColumn, orgs, isolated)
}

// autoRegisterAPIResult reads a real response and registers what it finds. The
// registration form asks for record paths, scalar types and a stable sort key --
// none of which business users can answer. All three are already present in the
// response, so the platform derives them and the user only reviews the result.
func (s *Server) autoRegisterAPIResult(rq *request, sourceID, name, organizationColumn string, organizations []string, isolated bool) (any, int, error) {
	settings, credentials, err := s.apiResultSettings(rq, sourceID)
	if err != nil {
		return nil, 0, err
	}
	endpoint := apiconnection.ResultEndpoint{RecordsPath: settings.RecordsPath}
	ctx, cancel := context.WithTimeout(rq.r.Context(), apiResultTimeout)
	defer cancel()
	found, err := s.apiTester.DiscoverResult(ctx, settings, credentials, endpoint)
	if err != nil {
		return nil, 0, resultSourceError(ctx, err)
	}
	if len(found.Columns) == 0 {
		return nil, 0, invalid("接口响应中没有可登记的标量字段", "/name")
	}
	fields := make([]resultFieldInput, 0, len(found.Columns))
	aliases := discoveredAliases(found.Columns)
	samples := map[string][]string{}
	for _, column := range found.Columns {
		fields = append(fields, resultFieldInput{ColumnName: column.Name, Alias: aliases[column.Name]})
		if len(column.SampleValues) > 0 {
			samples[column.Name] = column.SampleValues
		}
	}
	input := apiResultInput{
		ResultEndpoint: apiconnection.ResultEndpoint{Path: endpoint.Path, RecordsPath: found.RecordsPath},
		Columns:        discoveredColumns(found.Columns),
		SortKey:        found.SortKey,
		samples:        samples,
	}
	if len(input.SortKey) == 0 {
		if endpoint.NextCursorPath != "" {
			return nil, 0, invalid("接口响应中没有可用于分页的稳定字段，请确认返回数据", "/name")
		}
		limit := min(len(input.Columns), 4)
		for i := 0; i < limit; i++ {
			input.SortKey = append(input.SortKey, input.Columns[i].Name)
		}
		input.NonUniqueKey = true
	}
	view, status, err := s.registerAPIResult(rq, sourceID, name, input, fields, organizationColumn, organizations)
	if err != nil {
		return nil, 0, err
	}
	if registered, ok := view.(body); ok {
		if notes := discoveryNotes(found); len(notes) > 0 {
			registered["discoveryNotes"] = notes
		}
	}
	return view, status, nil
}

// discoveredAliases gives every discovered column a unique field alias. Plain
// names are kept as they are; a flattened name such as customer.region becomes
// customerRegion, because a dot would read as a path in formulas and rule text.
// A collision with an existing name gets a numeric suffix.
func discoveredAliases(columns []apiconnection.DiscoveredColumn) map[string]string {
	aliases := make(map[string]string, len(columns))
	used := map[string]bool{}
	for _, column := range columns {
		if !strings.Contains(column.Name, ".") {
			aliases[column.Name], used[column.Name] = column.Name, true
		}
	}
	for _, column := range columns {
		if !strings.Contains(column.Name, ".") {
			continue
		}
		parts := strings.Split(column.Name, ".")
		var alias strings.Builder
		alias.WriteString(parts[0])
		for _, part := range parts[1:] {
			if part == "" {
				continue
			}
			first, size := utf8.DecodeRuneInString(part)
			alias.WriteString(string(unicode.ToUpper(first)) + part[size:])
		}
		candidate := alias.String()
		for i := 2; used[candidate]; i++ {
			candidate = alias.String() + strconv.Itoa(i)
		}
		aliases[column.Name], used[candidate] = candidate, true
	}
	return aliases
}

// discoveryNotes summarizes, in business language, what automatic
// registration left out and which text fields could use a business name, so
// the connection test result tells the user what to review.
func discoveryNotes(found apiconnection.DiscoveredResult) []string {
	var notes []string
	if len(found.Excluded) > 0 {
		parts := make([]string, 0, min(len(found.Excluded), 10))
		for _, field := range found.Excluded[:min(len(found.Excluded), 10)] {
			parts = append(parts, field.Name+"（"+field.Reason+"）")
		}
		more := ""
		if len(found.Excluded) > 10 {
			more = fmt.Sprintf("等 %d 个字段", len(found.Excluded))
		}
		notes = append(notes, "以下字段未登记："+strings.Join(parts, "、")+more+"。")
	}
	var nested, sampled []string
	for _, column := range found.Columns {
		if strings.Contains(column.Name, ".") {
			nested = append(nested, column.Name)
		}
		if len(column.SampleValues) > 0 {
			sampled = append(sampled, column.Name)
		}
	}
	if len(nested) > 0 {
		notes = append(notes, "嵌套对象已展开一层登记："+strings.Join(nested[:min(len(nested), 10)], "、")+"。")
	}
	if len(sampled) > 0 {
		notes = append(notes, "文本字段 "+strings.Join(sampled[:min(len(sampled), 10)], "、")+
			" 取值较少，已记录样本取值供规则润色参考；请在分析单元中为这些字段填写业务名称，并在规则中使用业务上的叫法。")
	}
	return notes
}

func discoveredColumns(columns []apiconnection.DiscoveredColumn) []dbconnection.ResultColumn {
	result := make([]dbconnection.ResultColumn, 0, len(columns))
	for _, column := range columns {
		result = append(result, dbconnection.ResultColumn{Name: column.Name, Type: column.Type, Nullable: column.Nullable})
	}
	return result
}

// autoRegisterAfterTest registers an interface's result table as soon as its
// connection test passes, so a working source is immediately selectable in an
// analysis unit without a second manual step. It never fails the test: an
// interface that answers but has no registrable shape leaves the test result
// untouched and the failure is reported through the returned message. Notes
// list what registration left out or suggests to review, and are shown with
// the passing test.
func (s *Server) autoRegisterAfterTest(rq *request, sourceID string) (tableID string, message string, notes []string) {
	source, ok := rq.tenant.Sources[sourceID]
	if !ok || source.API == nil || source.API.AuthType == "haier_iam" || source.Disabled {
		return "", "", nil
	}
	for _, entry := range rq.tenant.ResultRegistrations {
		if entry.Table.SourceID == sourceID {
			return "", "", nil
		}
	}
	name := strings.TrimSpace(source.Name)
	if name == "" {
		name = "接口结果"
	}
	view, _, err := s.autoRegisterAPIResult(rq, sourceID, name, "", nil, true)
	if err != nil {
		return "", asProblem(err).Message, nil
	}
	if table, ok := view.(body); ok {
		notes, _ := table["discoveryNotes"].([]string)
		if id, ok := table["tableId"].(string); ok {
			return id, "", notes
		}
	}
	return "", "", nil
}

// discoverSourceResult reports what an interface returns without registering it,
// so the UI can show a preview and let the user confirm the name.
func (s *Server) discoverSourceResult(rq *request, sourceID string) (any, int, error) {
	source, ok := rq.tenant.Sources[sourceID]
	if !ok {
		return nil, 0, missing()
	}
	if !rq.canManageSource(source) {
		return nil, 0, missing()
	}
	settings, credentials, err := s.apiResultSettings(rq, sourceID)
	if err != nil {
		return nil, 0, err
	}
	endpoint := apiconnection.ResultEndpoint{RecordsPath: settings.RecordsPath}
	ctx, cancel := context.WithTimeout(rq.r.Context(), apiResultTimeout)
	defer cancel()
	found, err := s.apiTester.DiscoverResult(ctx, settings, credentials, endpoint)
	if err != nil {
		return nil, 0, resultSourceError(ctx, err)
	}
	return found, http.StatusOK, nil
}
