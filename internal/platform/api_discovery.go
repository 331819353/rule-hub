package platform

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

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
	for _, column := range found.Columns {
		fields = append(fields, resultFieldInput{ColumnName: column.Name, Alias: column.Name})
	}
	input := apiResultInput{
		ResultEndpoint: apiconnection.ResultEndpoint{Path: endpoint.Path, RecordsPath: found.RecordsPath},
		Columns:        discoveredColumns(found.Columns),
		SortKey:        found.SortKey,
	}
	if len(input.SortKey) == 0 {
		return nil, 0, invalid("接口响应中没有可用于分页的非空字段，请确认返回数据", "/name")
	}
	return s.registerAPIResult(rq, sourceID, name, input, fields, organizationColumn, organizations)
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
// untouched and the failure is reported through the returned message.
func (s *Server) autoRegisterAfterTest(rq *request, sourceID string) (tableID string, message string) {
	source, ok := rq.tenant.Sources[sourceID]
	if !ok || source.API == nil || source.API.AuthType == "haier_iam" || source.Disabled {
		return "", ""
	}
	for _, entry := range rq.tenant.ResultRegistrations {
		if entry.Table.SourceID == sourceID {
			return "", ""
		}
	}
	name := strings.TrimSpace(source.Name)
	if name == "" {
		name = "接口结果"
	}
	view, _, err := s.autoRegisterAPIResult(rq, sourceID, name, "", nil, true)
	if err != nil {
		return "", asProblem(err).Message
	}
	if table, ok := view.(body); ok {
		if id, ok := table["tableId"].(string); ok {
			return id, ""
		}
	}
	return "", ""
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
