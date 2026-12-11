package platform

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"rulehub/internal/apiconnection"
	"rulehub/internal/dbconnection"
	"rulehub/internal/engine"
)

func (s *Server) sourceReferencedByScenes(t *tenantState, sourceID string) bool {
	for _, tableID := range s.sourceRegisteredTableIDs(t, sourceID) {
		if len(sceneReferencesToTable(t.Resources["scenes"], tableID)) > 0 {
			return true
		}
	}
	return false
}

func (s *Server) sourceDBTarget(rq *request, registration sourceRegistration) (dbconnection.ResultTarget, string, error) {
	if registration.Connection == nil {
		return dbconnection.ResultTarget{}, "", missing()
	}
	if registration.Disabled {
		return dbconnection.ResultTarget{}, "", issue(409, "CONFIGURATION_UNAVAILABLE", "数据源已停用", "/sourceId")
	}
	target, err := dbconnection.NewResultTarget(*registration.Connection)
	if err != nil {
		return dbconnection.ResultTarget{}, "", issue(422, "INVALID_CONFIGURATION", "已保存的数据库连接配置无效，请检查连接参数", "/sourceId")
	}
	password, err := s.credentials.get(rq.r.Context(), rq.tx, rq.tenant.ID, registration.ID)
	if err != nil {
		return dbconnection.ResultTarget{}, "", issue(409, "CONFIGURATION_UNAVAILABLE", "已保存的连接凭据不可用，请重新设置密码", "/sourceId")
	}
	return target, password, nil
}

func uniqueAutoAliases(columns []dbconnection.ResultColumn) []resultFieldInput {
	used := make(map[string]bool, len(columns))
	fields := make([]resultFieldInput, 0, len(columns))
	for _, col := range columns {
		base := strings.TrimSpace(defaultResultAlias(col.Name))
		if base == "" {
			base = col.Name
		}
		alias := base
		for n := 2; used[alias]; n++ {
			alias = base + "_" + strconv.Itoa(n)
		}
		used[alias] = true
		fields = append(fields, resultFieldInput{ColumnName: col.Name, Alias: alias})
	}
	return fields
}

func (s *Server) datasetItemView(rq *request, registration sourceRegistration, settings sourceConnection, table engine.Table, schema, relTable string, sampleValues map[string][]string) body {
	access, ok := rq.userDataGrants()[table.ID]
	projected := table
	if ok {
		projected = sourceMetadata(table, access)
	}
	view := body{
		"tableId":       projected.ID,
		"sourceId":      registration.ID,
		"sourceName":    registration.Name,
		"name":          projected.Name,
		"kind":          projected.Kind,
		"fields":        projected.Fields,
		"connectorType": settings.connectorType(),
		"registered":    true,
	}
	if schema != "" {
		view["schema"] = schema
	}
	if relTable != "" {
		view["table"] = relTable
	}
	if registration.API != nil && projected.Kind == "apiResult" {
		if inputs := rq.queryInputScope(s, registration.ID); len(inputs) > 0 {
			view["queryInputs"] = inputs
		}
	}
	if len(sampleValues) > 0 {
		view["sampleValues"] = sampleValues
	}
	return view
}

func (s *Server) listSourceDatasets(rq *request, registration sourceRegistration, settings sourceConnection) (any, int, error) {
	if registration.Disabled {
		return nil, 0, issue(409, "CONFIGURATION_UNAVAILABLE", "数据源已停用", "/sourceId")
	}
	search := strings.TrimSpace(rq.r.URL.Query().Get("q"))
	lowerSearch := strings.ToLower(search)
	if settings.API != nil {
		if settings.API.AuthType != "haier_iam" && !s.sourceHasRegisteredTables(rq.tenant, registration.ID) {
			s.autoRegisterAfterTest(rq, registration.ID)
		}
		items := []body{}
		for _, id := range s.sourceRegisteredTableIDs(rq.tenant, registration.ID) {
			entry := rq.tenant.ResultRegistrations[id]
			if lowerSearch != "" && !strings.Contains(strings.ToLower(entry.Table.Name+" "+entry.Relation.Table), lowerSearch) {
				continue
			}
			items = append(items, s.datasetItemView(rq, registration, settings, entry.Table, entry.Relation.Schema, entry.Relation.Table, entry.SampleValues))
		}
		return listing(items), http.StatusOK, nil
	}

	existingByRel := map[dbconnection.Relation]resultRegistration{}
	cachedItems := []body{}
	for _, id := range s.sourceRegisteredTableIDs(rq.tenant, registration.ID) {
		entry := rq.tenant.ResultRegistrations[id]
		existingByRel[entry.Relation.Relation] = entry
		if lowerSearch == "" || strings.Contains(strings.ToLower(entry.Table.Name+" "+entry.Relation.Schema+"."+entry.Relation.Table), lowerSearch) {
			cachedItems = append(cachedItems, s.datasetItemView(rq, registration, settings, entry.Table, entry.Relation.Schema, entry.Relation.Table, entry.SampleValues))
		}
	}

	target, password, err := s.sourceDBTarget(rq, registration)
	if err != nil {
		if len(cachedItems) > 0 {
			return listing(cachedItems), http.StatusOK, nil
		}
		return nil, 0, err
	}
	ctx, cancel := context.WithTimeout(rq.r.Context(), 5*time.Second)
	defer cancel()
	relations, err := target.Catalog(ctx, password, search)
	if err != nil {
		if len(cachedItems) > 0 {
			return listing(cachedItems), http.StatusOK, nil
		}
		return nil, 0, resultSourceError(ctx, err)
	}

	schemas := map[string]bool{}
	for _, rel := range relations {
		schemas[rel.Schema] = true
	}
	multiSchema := len(schemas) > 1
	seen := map[dbconnection.Relation]bool{}
	items := make([]body, 0, len(relations))
	for _, rel := range relations {
		seen[rel] = true
		if entry, ok := existingByRel[rel]; ok {
			items = append(items, s.datasetItemView(rq, registration, settings, entry.Table, rel.Schema, rel.Table, entry.SampleValues))
			continue
		}
		displayName := rel.Table
		if multiSchema && rel.Schema != "" {
			displayName = rel.Schema + "." + rel.Table
		}
		items = append(items, body{
			"tableId":       "",
			"sourceId":      registration.ID,
			"sourceName":    registration.Name,
			"name":          displayName,
			"schema":        rel.Schema,
			"table":         rel.Table,
			"kind":          "table",
			"fields":        []engine.Field{},
			"connectorType": settings.connectorType(),
			"registered":    false,
		})
	}
	for _, id := range s.sourceRegisteredTableIDs(rq.tenant, registration.ID) {
		entry := rq.tenant.ResultRegistrations[id]
		if !seen[entry.Relation.Relation] && (lowerSearch == "" || strings.Contains(strings.ToLower(entry.Table.Name+" "+entry.Relation.Schema+"."+entry.Relation.Table), lowerSearch)) {
			items = append(items, s.datasetItemView(rq, registration, settings, entry.Table, entry.Relation.Schema, entry.Relation.Table, entry.SampleValues))
		}
	}
	return listing(items), http.StatusOK, nil
}

func (s *Server) ensureSourceDatasets(rq *request, registration sourceRegistration, settings sourceConnection) (any, int, error) {
	if registration.Disabled {
		return nil, 0, issue(409, "CONFIGURATION_UNAVAILABLE", "数据源已停用", "/sourceId")
	}
	var input struct {
		Items []struct {
			Schema string `json:"schema"`
			Table  string `json:"table"`
			Name   string `json:"name,omitempty"`
		} `json:"items"`
		Refresh bool `json:"refresh,omitempty"`
	}
	if rq.r.Body != nil && rq.r.ContentLength != 0 {
		if err := rq.decode(&input); err != nil {
			return nil, 0, err
		}
	}
	if settings.API != nil {
		s.syncAPISourceDataset(rq, registration.ID, input.Refresh)
		items := []body{}
		for _, id := range s.sourceRegisteredTableIDs(rq.tenant, registration.ID) {
			entry := rq.tenant.ResultRegistrations[id]
			items = append(items, s.datasetItemView(rq, registration, settings, entry.Table, entry.Relation.Schema, entry.Relation.Table, entry.SampleValues))
		}
		if len(items) == 0 {
			return nil, 0, issue(422, "DATASET_UNAVAILABLE", "未能从该 API 接口识别出可读取的数据集，请检查接口返回格式与记录路径", "/sourceId")
		}
		return listing(items), http.StatusOK, nil
	}

	if len(input.Items) == 0 || len(input.Items) > 50 {
		return nil, 0, invalid("请选择 1 至 50 个数据库表或视图", "/items")
	}
	target, password, err := s.sourceDBTarget(rq, registration)
	if err != nil {
		return nil, 0, err
	}
	if rq.tenant.ResultRegistrations == nil {
		rq.tenant.ResultRegistrations = make(map[string]resultRegistration)
	}

	existingByRel := map[dbconnection.Relation]resultRegistration{}
	for _, id := range s.sourceRegisteredTableIDs(rq.tenant, registration.ID) {
		entry := rq.tenant.ResultRegistrations[id]
		existingByRel[entry.Relation.Relation] = entry
	}

	ctx, cancel := context.WithTimeout(rq.r.Context(), 10*time.Second)
	defer cancel()
	items := make([]body, 0, len(input.Items))
	for _, item := range input.Items {
		rel := dbconnection.Relation{Schema: strings.TrimSpace(item.Schema), Table: strings.TrimSpace(item.Table)}
		if !validRelation(rel) {
			return nil, 0, invalid("请选择有效的数据库模式和表或视图名称", "/items")
		}
		descriptor, err := target.Describe(ctx, password, rel)
		if err != nil {
			return nil, 0, resultSourceError(ctx, err)
		}
		if entry, exists := existingByRel[rel]; exists {
			updated := syncDatabaseEntrySchema(entry, descriptor)
			rq.tenant.ResultRegistrations[updated.Table.ID] = updated
			existingByRel[rel] = updated
			items = append(items, s.datasetItemView(rq, registration, settings, updated.Table, rel.Schema, rel.Table, updated.SampleValues))
			continue
		}
		displayName := strings.TrimSpace(item.Name)
		if displayName == "" {
			displayName = rel.Table
		}
		table, err := registrationMetadata(registration.ID, displayName, descriptor, uniqueAutoAliases(descriptor.Columns), "")
		if err != nil {
			return nil, 0, err
		}
		entry := resultRegistration{Table: table, Relation: descriptor, RegisteredAt: time.Now().UTC()}
		rq.tenant.ResultRegistrations[table.ID] = entry
		existingByRel[rel] = entry
		rq.audit("resultTable.autoDiscover", table.ID)
		items = append(items, s.datasetItemView(rq, registration, settings, entry.Table, rel.Schema, rel.Table, nil))
	}
	return listing(items), http.StatusOK, nil
}

func syncDatabaseEntrySchema(entry resultRegistration, current dbconnection.ResultTable) resultRegistration {
	byColumn := make(map[string]engine.Field, len(entry.Table.Fields))
	usedAliases := make(map[string]bool, len(current.Columns)+len(entry.Table.Fields))
	maxSuffix := len(entry.Table.Fields)
	for _, field := range entry.Table.Fields {
		byColumn[field.ColumnName] = field
		usedAliases[field.Alias] = true
	}
	prefix := strings.TrimPrefix(entry.Table.ID, "tbl_local_")
	if prefix == "" || prefix == entry.Table.ID {
		prefix = randomToken()[:12]
	}
	changed := false
	nextFields := make([]engine.Field, 0, len(current.Columns))
	colIDs := make(map[string]string, len(current.Columns))
	for _, col := range current.Columns {
		if existing, ok := byColumn[col.Name]; ok {
			if existing.Type != col.Type || existing.Nullable != col.Nullable {
				existing.Type = col.Type
				existing.Nullable = col.Nullable
				changed = true
			}
			nextFields = append(nextFields, existing)
			colIDs[col.Name] = existing.ID
			continue
		}
		changed = true
		maxSuffix++
		base := strings.TrimSpace(defaultResultAlias(col.Name))
		if base == "" {
			base = col.Name
		}
		alias := base
		for n := 2; usedAliases[alias]; n++ {
			alias = base + "_" + strconv.Itoa(n)
		}
		usedAliases[alias] = true
		id := "fld_" + prefix + "_" + strconv.Itoa(maxSuffix)
		for slices.ContainsFunc(entry.Table.Fields, func(f engine.Field) bool { return f.ID == id }) {
			maxSuffix++
			id = "fld_" + prefix + "_" + strconv.Itoa(maxSuffix)
		}
		nextFields = append(nextFields, engine.Field{ID: id, Alias: alias, ColumnName: col.Name, Type: col.Type, Nullable: col.Nullable})
		colIDs[col.Name] = id
	}
	// Preserve any historical column still referenced if upstream removed it temporarily,
	// or keep only live columns while ensuring SortKeyFieldIDs all resolve.
	var sortIDs []string
	for _, sortCol := range current.SortKey {
		if id := colIDs[sortCol]; id != "" {
			sortIDs = append(sortIDs, id)
		}
	}
	if len(sortIDs) > 0 {
		if !slices.Equal(entry.Table.SortKeyFieldIDs, sortIDs) || entry.Table.NonUniqueSortKey != current.NonUniqueKey {
			changed = true
		}
		entry.Table.SortKeyFieldIDs = sortIDs
		entry.Table.NonUniqueSortKey = current.NonUniqueKey
	}
	if len(nextFields) != len(entry.Table.Fields) {
		changed = true
	}
	if changed && len(nextFields) > 0 && len(entry.Table.SortKeyFieldIDs) > 0 {
		entry.Table.Fields = nextFields
		entry.Table.MetadataRevision++
	}
	entry.Relation = current
	return entry
}

func (s *Server) syncAPISourceDataset(rq *request, sourceID string, refresh bool) {
	source, ok := rq.tenant.Sources[sourceID]
	if !ok || source.API == nil || source.API.AuthType == "haier_iam" || source.Disabled {
		return
	}
	ids := s.sourceRegisteredTableIDs(rq.tenant, sourceID)
	if len(ids) == 0 {
		s.autoRegisterAfterTest(rq, sourceID)
		return
	}
	if !refresh {
		for _, id := range ids {
			entry := rq.tenant.ResultRegistrations[id]
			if entry.Table.Name == "" {
				entry.Table.Name = source.Name
				rq.tenant.ResultRegistrations[id] = entry
			}
		}
		return
	}
	settings, credentials, err := s.apiResultSettings(rq, sourceID)
	if err != nil {
		return
	}
	endpoint := apiconnection.ResultEndpoint{RecordsPath: settings.RecordsPath}
	ctx, cancel := context.WithTimeout(rq.r.Context(), apiResultTimeout)
	defer cancel()
	found, err := s.apiTester.DiscoverResult(ctx, settings, credentials, endpoint)
	if err != nil || len(found.Columns) == 0 {
		return
	}
	id := ids[0]
	entry := rq.tenant.ResultRegistrations[id]
	byColumn := make(map[string]engine.Field, len(entry.Table.Fields))
	usedAliases := make(map[string]bool, len(entry.Table.Fields)+len(found.Columns))
	for _, f := range entry.Table.Fields {
		byColumn[f.ColumnName] = f
		usedAliases[f.Alias] = true
	}
	aliases := discoveredAliases(found.Columns)
	prefix := strings.TrimPrefix(entry.Table.ID, "tbl_local_")
	if prefix == "" || prefix == entry.Table.ID {
		prefix = randomToken()[:12]
	}
	maxSuffix := len(entry.Table.Fields)
	nextFields := make([]engine.Field, 0, len(found.Columns))
	colIDs := make(map[string]string, len(found.Columns))
	samples := map[string][]string{}
	changed := false
	for _, col := range found.Columns {
		if existing, exists := byColumn[col.Name]; exists {
			if existing.Type != col.Type {
				existing.Type = col.Type
				changed = true
			}
			nextFields = append(nextFields, existing)
			colIDs[col.Name] = existing.ID
		} else {
			changed = true
			maxSuffix++
			base := aliases[col.Name]
			if base == "" {
				base = col.Name
			}
			alias := base
			for n := 2; usedAliases[alias]; n++ {
				alias = base + strconv.Itoa(n)
			}
			usedAliases[alias] = true
			fid := "fld_" + prefix + "_" + strconv.Itoa(maxSuffix)
			nextFields = append(nextFields, engine.Field{ID: fid, Alias: alias, ColumnName: col.Name, Type: col.Type, Nullable: col.Nullable})
			colIDs[col.Name] = fid
		}
		if len(col.SampleValues) > 0 {
			samples[colIDs[col.Name]] = col.SampleValues
		}
	}
	// Keep an existing sort key when every one of its columns still comes back:
	// it may be a deliberate choice (for example the report row order) that a
	// narrow discovery response would not reproduce. Only missing columns fall
	// back to the key inferred from this response.
	sortCols := found.SortKey
	preservedKey := false
	if len(entry.Table.SortKeyFieldIDs) > 0 {
		existing := make([]string, 0, len(entry.Table.SortKeyFieldIDs))
		for _, id := range entry.Table.SortKeyFieldIDs {
			name := ""
			for column, fid := range colIDs {
				if fid == id {
					name = column
					break
				}
			}
			if name == "" {
				existing = nil
				break
			}
			existing = append(existing, name)
		}
		if len(existing) == len(entry.Table.SortKeyFieldIDs) {
			sortCols = existing
			preservedKey = true
		}
	}
	nonUnique := preservedKey && entry.Table.NonUniqueSortKey
	if len(sortCols) == 0 {
		limit := min(len(found.Columns), 4)
		for i := 0; i < limit; i++ {
			sortCols = append(sortCols, found.Columns[i].Name)
		}
		nonUnique = true
	}
	var sortIDs []string
	for _, col := range sortCols {
		if fid := colIDs[col]; fid != "" {
			sortIDs = append(sortIDs, fid)
		}
	}
	if len(nextFields) > 0 && len(sortIDs) > 0 {
		entry.Table.Name = source.Name
		entry.Table.Fields = nextFields
		entry.Table.SortKeyFieldIDs = sortIDs
		entry.Table.NonUniqueSortKey = nonUnique
		if changed {
			entry.Table.MetadataRevision++
		}
		entry.Relation.Columns = discoveredColumns(found.Columns)
		entry.Relation.SortKey = sortCols
		entry.Relation.NonUniqueKey = nonUnique
		if entry.API != nil {
			entry.API.RecordsPath = found.RecordsPath
		}
		if len(samples) > 0 {
			entry.SampleValues = samples
		}
		rq.tenant.ResultRegistrations[id] = entry
	}
}
