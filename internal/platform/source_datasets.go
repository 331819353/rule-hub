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
		if len(t.assetChildren(tableID)) > 0 {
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
	grants := rq.userDataGrants()
	access, ok := grants[table.ID]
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
		entry := rq.tenant.ResultRegistrations[table.ID]
		if entry.API != nil {
			view["recordsPath"] = entry.API.RecordsPath
			view["additionalRecords"] = entry.AdditionalRecords
		}
		view["baseDatasetIds"] = rq.tenant.apiBaseIDs(rq, table.ID, grants)
		if inputs := rq.queryInputScope(s, registration.ID); len(inputs) > 0 {
			view["queryInputs"] = inputs
		}
	}
	// 组织列在用户投影中可能已隐藏，须按原表判断。仅可计算的字段不能回显实际取值。
	if ok && !access.Revoked && table.OrganizationFieldID == "" && len(sampleValues) > 0 {
		visible := map[string][]string{}
		for _, field := range projected.Fields {
			if values := sampleValues[field.ID]; len(values) > 0 && includes(access.Readable, field.ID) {
				visible[field.ID] = values
			}
		}
		if len(visible) != 0 {
			view["sampleValues"] = visible
		}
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
		// 列表只返回已登记的结构。避免刷新详情页时重复请求上游，或让 GET 产生登记副作用。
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
		if entry.Relation.Query != nil {
			continue // SQL 数据集的私有登记没有对应的物理表
		}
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
		if entry.Relation.Query != nil {
			continue // SQL 数据集的私有登记没有对应的物理表
		}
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
		Refresh     bool    `json:"refresh,omitempty"`
		RecordsPath *string `json:"recordsPath,omitempty"`
		Name        string  `json:"name,omitempty"`
	}
	if rq.r.Body != nil && rq.r.ContentLength != 0 {
		if err := rq.decode(&input); err != nil {
			return nil, 0, err
		}
	}
	if settings.API != nil {
		if input.RecordsPath != nil {
			if err := s.addAPIRecords(rq, registration, *input.RecordsPath, input.Name); err != nil {
				return nil, 0, err
			}
		} else if err := s.syncAPISourceDataset(rq, registration.ID, input.Refresh); err != nil {
			return nil, 0, err
		}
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
		if entry.Relation.Query != nil {
			continue // SQL 数据集的私有登记没有对应的物理表
		}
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

// legacySourceDataset 识别旧版自动登记的默认结果，独立路径、分页、组织或字段投影仍由原登记管理。
func legacySourceDataset(entry resultRegistration, source sourceRegistration) bool {
	return entry.API != nil && source.API != nil && entry.Table.Name == source.Name &&
		entry.API.Path == "" && entry.API.NextCursorPath == "" && entry.Table.OrganizationFieldID == "" &&
		len(entry.Table.Fields) == len(entry.Relation.Columns) &&
		(source.API.RecordsPath == "" || entry.API.RecordsPath == source.API.RecordsPath)
}

// syncAPISourceDataset 按登记端点分别读取接口。所有结果均通过检查后才更新，失败保留原有结构。
// 同步空连接时走首次登记逻辑，显式刷新不能把已有缓存当作上游成功响应。
func (s *Server) syncAPISourceDataset(rq *request, sourceID string, refresh bool) error {
	ids := s.sourceRegisteredTableIDs(rq.tenant, sourceID)
	source := rq.tenant.Sources[sourceID]
	if source.API == nil || source.Disabled || source.API.AuthType == "haier_iam" {
		return issue(409, "CONFIGURATION_UNAVAILABLE", "请使用已启用且支持后台取数的接口连接", "/sourceId")
	}
	if len(ids) == 0 {
		_, _, err := s.registerSourceDataset(rq, sourceID)
		return err
	}
	if !refresh {
		return s.ensureSourceBases(rq, sourceID)
	}
	settings, credentials, err := s.apiResultSettings(rq, sourceID)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(rq.r.Context(), apiResultTimeout)
	defer cancel()
	updates := make([]resultRegistration, 0, len(ids))
	seen := map[[2]string]bool{}
	for _, id := range ids {
		entry := rq.tenant.ResultRegistrations[id]
		if entry.API == nil {
			return badConfig("/sourceId", "接口结果缺少登记路径，请核对数据集配置")
		}
		endpoint := *entry.API
		if len(ids) == 1 && legacySourceDataset(entry, source) {
			entry.FollowsSource = true
		}
		if entry.FollowsSource {
			endpoint = settings.ResultEndpoint()
			if entry.AdditionalRecords {
				endpoint.RecordsPath = entry.API.RecordsPath
			}
		}
		found, err := s.apiTester.DiscoverResult(ctx, settings, credentials, endpoint)
		if err != nil {
			return resultSourceError(ctx, err)
		}
		key := apiResultKey(endpoint.Path, found.RecordsPath)
		if seen[key] {
			return invalid("不同结果不能指向同一个记录路径", "/recordsPath")
		}
		seen[key] = true
		updated, err := mergeAPIDiscovery(entry, endpoint, found)
		if err != nil {
			return err
		}
		if err := s.checkAPIResultRows(ctx, updated.Table, entry.Organizations, settings, credentials, *updated.API); err != nil {
			return fieldTypeValidationError(ctx, updated.Table, err)
		}
		updates = append(updates, updated)
	}
	// 同步全部验证通过后再更新目录，不能让一个新路径顺带放行其他依赖变化。
	additive := map[string]bool{}
	for _, updated := range updates {
		old := rq.tenant.ResultRegistrations[updated.Table.ID]
		if old.API.MappingChanged(*updated.API) {
			additive = nil
			break
		}
		relaxed := slices.ContainsFunc(updated.Table.Fields, func(f engine.Field) bool {
			return f.Nullable && slices.ContainsFunc(old.Table.Fields, func(o engine.Field) bool { return o.ID == f.ID && !o.Nullable })
		})
		if relaxed || len(updated.Table.Fields) > len(old.Table.Fields) {
			additive[updated.Table.ID] = true
		}
	}
	compatible := rq.tenant.compatibleAPIAssets(additive)
	for _, updated := range updates {
		rq.tenant.ResultRegistrations[updated.Table.ID] = updated
		rq.audit("resultTable.update", updated.Table.ID)
	}
	if err := s.refreshAPIAssets(rq, compatible); err != nil {
		return err
	}
	return s.ensureSourceBases(rq, sourceID)
}

// mergeAPIDiscovery 复用重新推断的字段映射，保留字段标识、别名、排序和组织限制。
// 暂缺的列不会被删除。手工登记只更新已选字段的样本，防止新列自动越过既有字段范围。
func mergeAPIDiscovery(entry resultRegistration, endpoint apiconnection.ResultEndpoint, found apiconnection.DiscoveredResult) (resultRegistration, error) {
	if err := checkDiscoveredFields(found); err != nil {
		return entry, err
	}
	plan := planReinference(entry, found)
	for _, field := range entry.Table.Fields {
		if field.ID == entry.Table.OrganizationFieldID && slices.Contains(plan.MissingColumns, field.ColumnName) {
			return entry, badConfig("/organizationColumn", "接口响应缺少登记的组织字段，未更新数据集")
		}
	}
	if len(plan.MissingColumns) == len(entry.Table.Fields) {
		return entry, badConfig("/recordsPath", "接口响应与已登记字段完全不匹配，请核对取数路径和记录路径")
	}
	var changes []reinferChange
	for _, change := range plan.Changes {
		switch {
		case change.Kind == "added":
			// 保留手工设定的列类型和枚举。新增列使用推断类型，旧列值不兼容时由完整读取报出列名。
			if entry.FollowsSource {
				changes = append(changes, change)
			}
		case change.Nullable:
			// 上游实际省略或返回 null 的已登记列放宽为可空，不带入类型变更，手工登记同样适用。
			index := slices.IndexFunc(entry.Table.Fields, func(f engine.Field) bool { return f.ID == change.FieldID })
			changes = append(changes, nullableChange(entry.Table.Fields[index]))
		}
	}
	if plan.SampleValues == nil || entry.Table.OrganizationFieldID != "" {
		// 结构发现先于组织过滤，不能展示来自其他组织的分类取值。
		plan.SampleValues = map[string][]string{}
	}
	updated := applyReinference(entry, changes, plan.SampleValues)
	updated.PendingRefresh = false
	endpoint.RecordsPath = found.RecordsPath
	updated.API = &endpoint
	if len(changes) > 0 || entry.API.MappingChanged(endpoint) {
		updated.Table.MetadataRevision++
	}
	updated.Relation.Table = endpoint.Path
	if updated.Relation.Table == "" {
		updated.Relation.Table = "/"
	}
	return updated, nil
}
