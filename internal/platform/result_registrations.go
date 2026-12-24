package platform

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"rulehub/internal/apiconnection"
	"rulehub/internal/dbconnection"
	"rulehub/internal/engine"
)

type resultRegistration struct {
	Table         engine.Table                  `json:"metadata"`
	Relation      dbconnection.ResultTable      `json:"relation"`
	Organizations []string                      `json:"organizationIds"`
	RegisteredAt  time.Time                     `json:"registeredAt"`
	API           *apiconnection.ResultEndpoint `json:"api,omitempty"`
	// FollowsSource 只标记连接自动生成的结果，手工登记的路径、游标和字段范围独立保留。
	FollowsSource bool `json:"followsSource,omitempty"`
	// AdditionalRecords 复用来源的取数和分页配置，但保留此数组独立的名称和记录路径。
	AdditionalRecords bool `json:"additionalRecords,omitempty"`
	// PendingRefresh 记录停用期间对取数路径或分页的修改，重新启用前必须核对新响应。
	PendingRefresh bool `json:"pendingRefresh,omitempty"`
	// SampleValues keeps, per field id, the distinct values a low-cardinality
	// text field showed when the interface was discovered. They only help
	// naming and rule writing; the field is never restricted to them, which is
	// why they are not stored as the field's enumeration.
	SampleValues map[string][]string `json:"sampleValues,omitempty"`
}

type resultFieldInput struct {
	ColumnName string `json:"columnName"`
	Alias      string `json:"alias"`
}

func (s *Server) managedResults(rq *request, parts []string) (any, int, error) {
	if !rq.ownerMode && !rq.admin() {
		return nil, 0, denied()
	}
	if !rq.ownerMode && rq.tenant.Status != "formal" {
		return nil, 0, formalRequired()
	}
	switch {
	case len(parts) == 1 && rq.r.Method == http.MethodGet:
		items := make([]body, 0, len(rq.tenant.ResultRegistrations))
		for _, entry := range rq.tenant.ResultRegistrations {
			// SQL 数据集的取数登记随数据集维护，不作为来源的结果表列出。
			if entry.Relation.Query == nil && rq.canManageSource(rq.tenant.Sources[entry.Table.SourceID]) {
				items = append(items, s.resultRegistrationView(rq.tenant, entry))
			}
		}
		slices.SortFunc(items, func(a, b body) int { return strings.Compare(a["tableId"].(string), b["tableId"].(string)) })
		return listing(items), http.StatusOK, nil
	case len(parts) == 1 && rq.r.Method == http.MethodPost:
		return s.registerLocalResult(rq)
	case len(parts) == 2 && parts[1] == "catalog" && rq.r.Method == http.MethodGet:
		return s.localResultCatalog(rq)
	case len(parts) == 2 && parts[1] == "discover" && rq.r.Method == http.MethodGet:
		return s.discoverSourceResult(rq, rq.r.URL.Query().Get("sourceId"))
	case len(parts) == 2 && parts[1] == "auto" && rq.r.Method == http.MethodPost:
		return s.autoRegisterLocalResult(rq)
	}
	if len(parts) < 2 {
		return nil, 0, missing()
	}
	entry, ok := rq.tenant.ResultRegistrations[parts[1]]
	if !ok || entry.Relation.Query != nil && (len(parts) < 3 || parts[2] != "grants") || !rq.canManageSource(rq.tenant.Sources[entry.Table.SourceID]) {
		return nil, 0, missing()
	}
	switch {
	case len(parts) == 2 && rq.r.Method == http.MethodGet:
		return s.resultRegistrationView(rq.tenant, entry), http.StatusOK, nil
	case len(parts) == 2 && rq.r.Method == http.MethodDelete:
		return s.deleteLocalResult(rq, entry)
	case len(parts) == 2 && rq.r.Method == http.MethodPatch:
		return s.updateResultFieldTypes(rq, entry)
	case len(parts) == 3 && parts[2] == "reinfer" && rq.r.Method == http.MethodPost:
		return s.reinferResultTable(rq, entry)
	case len(parts) >= 3 && parts[2] == "grants" && rq.admin():
		return s.resultRegistrationGrants(rq, entry, parts[3:])
	}
	return nil, 0, missing()
}

// organizationList keeps the response an array for tenant-only results. A nil
// slice marshals to null, and clients render and join the list directly.
func organizationList(organizations []string) []string {
	if organizations == nil {
		return []string{}
	}
	return organizations
}

func (s *Server) resultRegistrationView(t *tenantState, entry resultRegistration) body {
	source := t.Sources[entry.Table.SourceID]
	view := body{
		"tableId": entry.Table.ID, "sourceId": entry.Table.SourceID, "sourceName": source.Name,
		"name": entry.Table.Name, "schema": entry.Relation.Schema, "table": entry.Relation.Table,
		"fields": entry.Table.Fields, "sortKeyFieldIds": entry.Table.SortKeyFieldIDs, "organizationFieldId": entry.Table.OrganizationFieldID,
		"organizationIds": organizationList(entry.Organizations), "registeredAt": entry.RegisteredAt, "status": sourceStatus(source),
		"metadataRevision": entry.Table.MetadataRevision,
	}
	// 旧登记可能持有组织过滤前的取值，不能通过登记详情展示。
	if entry.Table.OrganizationFieldID == "" && len(entry.SampleValues) > 0 {
		view["sampleValues"] = entry.SampleValues
	}
	if entry.API != nil {
		view["api"] = entry.API
	}
	return view
}

func (s *Server) localResultCredentials(rq *request, id string) (dbconnection.ResultTarget, string, error) {
	registration, ok := rq.tenant.Sources[id]
	if !ok || registration.Connection == nil {
		return dbconnection.ResultTarget{}, "", missing()
	}
	if registration.Disabled {
		return dbconnection.ResultTarget{}, "", issue(409, "CONFIGURATION_UNAVAILABLE", "数据源已停用", "/sourceId")
	}
	target, err := dbconnection.NewResultTarget(*registration.Connection)
	if err != nil {
		return dbconnection.ResultTarget{}, "", issue(422, "INVALID_CONFIGURATION", "已保存的数据库连接配置无效，请检查连接参数", "/sourceId")
	}
	password, err := s.credentials.get(rq.r.Context(), rq.tx, rq.tenant.ID, id)
	if err != nil {
		return dbconnection.ResultTarget{}, "", issue(409, "CONFIGURATION_UNAVAILABLE", "已保存的连接凭据不可用，请重新设置密码", "/sourceId")
	}
	return target, password, nil
}

func resultSourceError(ctx context.Context, err error) error {
	var validation *apiconnection.ValidationError
	var mismatch *apiRowMismatch
	var duplicateKey *apiDuplicateKey
	var absent *apiColumnAbsent
	var responseError *apiconnection.ResponseError
	var statement *dbconnection.SQLError
	switch {
	case err == nil:
		return nil
	case errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded):
		return issue(504, "SOURCE_TIMEOUT", "读取数据超时，数据源没有在时限内返回，请稍后重试或缩小数据范围", "")
	case errors.Is(err, dbconnection.ErrResultTableNotFound):
		return issue(404, "RESOURCE_NOT_FOUND", "当前连接无法读取所选结果表", "/table")
	case errors.Is(err, dbconnection.ErrResultTableKey):
		return badConfig("/table", "结果表须具备可用的主键或唯一键")
	case errors.Is(err, dbconnection.ErrResultTableChanged):
		return issue(409, "CONFIGURATION_UNAVAILABLE", "数据库中的结果表定义已变更，请核对登记", "/table")
	case errors.Is(err, dbconnection.ErrResultTableScanLimit):
		return issue(422, "INVALID_CONFIGURATION", "组织范围内的数据超过本地 10000 行查数上限", "/config/dataScope")
	case errors.Is(err, apiconnection.ErrSnapshotChanged), errors.Is(err, apiconnection.ErrTotalChanged):
		return issue(409, "CONFIGURATION_UNAVAILABLE", "接口快照或总笔数不一致，已放弃本次结果", "/config/dataScope")
	case errors.Is(err, apiconnection.ErrResultLimit):
		return issue(422, "INVALID_CONFIGURATION", "接口结果超过支持的记录数、分页数或响应大小", "/config/dataScope")
	case errors.As(err, &validation):
		if validation.Field == "/params" {
			return issue(400, "INVALID_PARAMETERS", validation.Message, "params")
		}
		return issue(409, "CONFIGURATION_UNAVAILABLE", validation.Message, validation.Field)
	case errors.As(err, &mismatch):
		return issue(409, "CONFIGURATION_UNAVAILABLE", mismatch.Error(), "/config/dataScope")
	case errors.As(err, &absent):
		return issue(409, "CONFIGURATION_UNAVAILABLE", absent.Error(), "/config/dataScope")
	case errors.As(err, &duplicateKey):
		return issue(409, "CONFIGURATION_UNAVAILABLE", duplicateKey.Error(), "/config/dataScope")
	case errors.As(err, &statement):
		return issue(422, "INVALID_CONFIGURATION", "SQL 数据集执行失败："+statement.Message, "/config/dataScope")
	case errors.As(err, &responseError):
		return issue(409, "CONFIGURATION_UNAVAILABLE", "接口返回错误："+responseError.Message, "/config/dataScope")
	case errors.Is(err, apiconnection.ErrInvalidPagination):
		return issue(409, "CONFIGURATION_UNAVAILABLE", "接口分页失败："+cmp.Or(apiconnection.FailureReason(err), "分页位置、升序唯一键或每页笔数不符合约定")+"。请核对数据集的游标和分页设置", "/config/dataScope")
	case errors.Is(err, apiconnection.ErrResponseInvalid):
		return issue(409, "CONFIGURATION_UNAVAILABLE", "接口返回的内容与登记不符："+cmp.Or(apiconnection.FailureReason(err), "记录路径、字段或排序键不符合登记配置")+"。请核对数据集登记", "/config/dataScope")
	case errors.Is(err, apiconnection.ErrResponseStatus):
		return upstreamStatusError(err)
	case errors.Is(err, apiconnection.ErrTokenUnavailable):
		return issue(503, "SOURCE_UNAVAILABLE", "令牌接口未返回可用令牌，请检查数据源的令牌请求内容与令牌字段", "")
	case errors.Is(err, apiconnection.ErrResponseTooLarge):
		return issue(422, "INVALID_CONFIGURATION", "接口单次响应超过大小上限，请减小每页笔数或缩小数据范围", "/config/dataScope")
	case errors.Is(err, apiconnection.ErrConnectionFailed):
		return issue(503, "SOURCE_UNAVAILABLE", "无法连接接口，请检查接口地址、网络和接口服务状态", "")
	default:
		// 驱动原始错误可能含地址与账号，只写服务日志，页面提示排查方向。
		slog.WarnContext(ctx, "result source unreadable", "error", err)
		return issue(503, "SOURCE_UNAVAILABLE", "无法读取结果，请检查数据源连接和读取权限", "")
	}
}

// upstreamStatusError explains an unsuccessful interface status in terms the
// user can act on: a rejected request points at the unit's interface inputs,
// a rate limit at waiting, credentials and missing paths at the data source,
// and a server fault at the interface provider. Retryable statuses (408, 429,
// 5xx) have already been retried by the reader before they reach this point.
func upstreamStatusError(err error) error {
	code, ok := apiconnection.ResponseStatusCode(err)
	status := fmt.Sprintf("（HTTP %d）", code)
	// 带上上游错误说明（如 problem+json 的 title），便于定位被拒原因。
	if message := apiconnection.ResponseStatusMessage(err); message != "" {
		status = fmt.Sprintf("（HTTP %d：%s）", code, message)
	}
	switch {
	case !ok:
		return issue(503, "SOURCE_UNAVAILABLE", "接口返回了非成功状态，请检查数据源配置", "")
	case code == http.StatusUnauthorized || code == http.StatusForbidden:
		return issue(503, "SOURCE_UNAVAILABLE", "接口拒绝了访问凭证"+status+"，请检查数据源的令牌或鉴权配置", "")
	case code == http.StatusNotFound:
		return issue(503, "SOURCE_UNAVAILABLE", "接口地址不存在"+status+"，请核对数据源地址和结果路径", "")
	case code == http.StatusTooManyRequests:
		return issue(503, "SOURCE_RATE_LIMITED", "接口请求过于频繁，已被限流"+status+"，请稍后再试", "")
	case code == http.StatusRequestTimeout:
		return issue(504, "SOURCE_TIMEOUT", "接口处理请求超时"+status+"，请稍后再试", "")
	case code >= 400 && code < 500:
		return issue(502, "SOURCE_REJECTED", "接口拒绝了本次请求参数"+status+"，请核对分析单元的接口输入固定值和参数取值", "")
	case code >= 500:
		return issue(502, "SOURCE_UNAVAILABLE", "接口服务端出错"+status+"，请稍后重试或联系接口提供方", "")
	default:
		return issue(502, "SOURCE_UNAVAILABLE", "接口返回了重定向或非预期状态"+status+"，平台不跟随重定向，请核对数据源地址", "")
	}
}

func (s *Server) localResultCatalog(rq *request) (any, int, error) {
	q := rq.r.URL.Query()
	sourceID := q.Get("sourceId")
	if !rq.canManageSource(rq.tenant.Sources[sourceID]) {
		return nil, 0, missing()
	}
	target, password, err := s.localResultCredentials(rq, sourceID)
	if err != nil {
		return nil, 0, err
	}
	ctx, cancel := context.WithTimeout(rq.r.Context(), 4*time.Second)
	defer cancel()
	relation := dbconnection.Relation{Schema: q.Get("schema"), Table: q.Get("table")}
	if relation.Schema != "" || relation.Table != "" {
		if !validRelation(relation) {
			return nil, 0, invalid("请选择完整的模式和结果表", "/table")
		}
		detail, err := target.Describe(ctx, password, relation)
		return body{"schema": relation.Schema, "table": relation.Table, "columns": detail.Columns, "sortKeyColumnNames": detail.SortKey},
			http.StatusOK, resultSourceError(ctx, err)
	}
	items, err := target.Catalog(ctx, password, q.Get("name"))
	return listing(items), http.StatusOK, resultSourceError(ctx, err)
}

func validRelation(relation dbconnection.Relation) bool {
	return dbconnection.ValidIdentifier(relation.Schema) && dbconnection.ValidIdentifier(relation.Table)
}

func (s *Server) registerLocalResult(rq *request) (any, int, error) {
	var input struct {
		dbconnection.Relation
		SourceID           string             `json:"sourceId"`
		Name               string             `json:"name"`
		Fields             []resultFieldInput `json:"fields"`
		OrganizationColumn string             `json:"organizationColumn"`
		Organizations      []string           `json:"organizationIds"`
		Isolated           bool               `json:"isolated"`
		API                *apiResultInput    `json:"api"`
	}
	if err := rq.decode(&input); err != nil {
		return nil, 0, err
	}
	if input.API == nil && !validRelation(input.Relation) {
		return nil, 0, invalid("请选择完整的模式和结果表", "/table")
	}
	if input.API != nil && (input.Schema != "" || input.Table != "") {
		return nil, 0, invalid("请选择数据库表或接口结果", "/api")
	}
	name, err := sourceName(input.Name)
	if err != nil {
		return nil, 0, err
	}
	if input.Isolated && (input.OrganizationColumn != "" || len(input.Organizations) > 0) ||
		!input.Isolated && (input.OrganizationColumn == "" || len(input.Organizations) == 0) {
		return nil, 0, invalid("请选择租户独占结果表，或填写组织字段和批准的组织范围", "/organizationColumn")
	}
	orgs := make([]string, 0, len(input.Organizations))
	for _, org := range input.Organizations {
		org = strings.TrimSpace(org)
		if org == "" || slices.Contains(orgs, org) {
			return nil, 0, invalid("组织标识须非空且不能重复", "/organizationIds")
		}
		orgs = append(orgs, org)
	}
	if !rq.canManageSource(rq.tenant.Sources[input.SourceID]) {
		return nil, 0, missing()
	}
	if input.API != nil {
		return s.registerAPIResult(rq, input.SourceID, name, *input.API, input.Fields, input.OrganizationColumn, orgs)
	}
	target, password, err := s.localResultCredentials(rq, input.SourceID)
	if err != nil {
		return nil, 0, err
	}
	for _, existing := range rq.tenant.ResultRegistrations {
		if existing.Table.SourceID == input.SourceID && existing.Relation.Relation == input.Relation {
			return nil, 0, issue(409, "DUPLICATE_CODE", "此连接下的结果表已登记", "/table")
		}
	}
	ctx, cancel := context.WithTimeout(rq.r.Context(), 4*time.Second)
	defer cancel()
	descriptor, err := target.Describe(ctx, password, input.Relation)
	if err != nil {
		return nil, 0, resultSourceError(ctx, err)
	}
	table, err := registrationMetadata(input.SourceID, name, descriptor, input.Fields, input.OrganizationColumn)
	if err != nil {
		return nil, 0, err
	}
	entry := resultRegistration{Table: table, Relation: descriptor, Organizations: orgs, RegisteredAt: time.Now().UTC()}
	if rq.tenant.ResultRegistrations == nil {
		rq.tenant.ResultRegistrations = make(map[string]resultRegistration)
	}
	rq.tenant.ResultRegistrations[table.ID] = entry
	rq.audit("resultTable.register", table.ID)
	return s.resultRegistrationView(rq.tenant, entry), http.StatusCreated, nil
}

func registrationMetadata(sourceID, name string, relation dbconnection.ResultTable, fields []resultFieldInput, orgColumn string) (engine.Table, error) {
	identity := randomToken()[:16]
	table := engine.Table{ID: "tbl_local_" + identity, SourceID: sourceID, Name: name, Kind: "table", MetadataRevision: 1, NonUniqueSortKey: relation.NonUniqueKey}
	if len(fields) == 0 {
		for _, column := range relation.Columns {
			fields = append(fields, resultFieldInput{ColumnName: column.Name})
		}
	}
	ids, aliases := map[string]string{}, map[string]bool{}
	for i, field := range fields {
		index := slices.IndexFunc(relation.Columns, func(c dbconnection.ResultColumn) bool { return c.Name == field.ColumnName })
		if index < 0 || ids[field.ColumnName] != "" {
			return table, badConfig("/fields", "请选择有效且不重复的结果表字段")
		}
		column := relation.Columns[index]
		alias := strings.TrimSpace(field.Alias)
		if alias == "" {
			alias = defaultResultAlias(field.ColumnName)
		}
		if alias == "" || aliases[alias] {
			return table, badConfig("/fields", "结果表字段别名须唯一且非空")
		}
		id := "fld_" + identity + "_" + strconv.Itoa(i+1)
		ids[column.Name], aliases[alias] = id, true
		table.Fields = append(table.Fields, engine.Field{ID: id, Alias: alias, ColumnName: column.Name, Type: column.Type, Nullable: column.Nullable})
		if column.Name == orgColumn {
			// Nullability never restricts a read, so only the type is checked.
			if column.Type != "string" {
				return table, badConfig("/organizationColumn", "组织字段须为文本列")
			}
			table.OrganizationFieldID = id
		}
	}
	for _, sortKey := range relation.SortKey {
		id := ids[sortKey]
		if id == "" {
			return table, badConfig("/fields", "登记字段须包含稳定排序键")
		}
		table.SortKeyFieldIDs = append(table.SortKeyFieldIDs, id)
	}
	if orgColumn != "" && table.OrganizationFieldID == "" {
		return table, badConfig("/organizationColumn", "登记字段须包含组织列")
	}
	return table, nil
}

func defaultResultAlias(name string) string {
	parts := strings.Split(name, "_")
	if len(parts) < 2 {
		return name
	}
	var alias strings.Builder
	alias.WriteString(parts[0])
	for _, part := range parts[1:] {
		for i, c := range part {
			if i == 0 {
				c = unicode.ToUpper(c)
			}
			alias.WriteRune(c)
		}
	}
	if alias.Len() == 0 {
		return name
	}
	return alias.String()
}

func (s *Server) deleteLocalResult(rq *request, entry resultRegistration) (any, int, error) {
	id := entry.Table.ID
	rq.detachUnusedAPIBases(id)
	codes, restricted := rq.tenant.assetReferences(id, rq, rq.userDataGrants())
	if restricted {
		return nil, 0, issue(409, "DEPENDENCY_CONFLICT", "结果表仍有受限引用，请联系数据负责人核对后再删除。", "")
	}
	if len(codes) > 0 {
		p := issue(409, "DEPENDENCY_CONFLICT", "结果表仍有下游引用，请先处理引用", "")
		p.Details = body{"sceneCodes": codes}
		return nil, 0, p
	}
	for _, grants := range rq.tenant.MemberGrants {
		delete(grants, id)
	}
	for _, caller := range rq.tenant.Callers {
		delete(caller.Data, id)
	}
	delete(rq.tenant.ResultRegistrations, id)
	rq.audit("resultTable.delete", id)
	return body{"tableId": id}, http.StatusOK, nil
}

func (s *Server) resultRegistrationGrants(rq *request, entry resultRegistration, parts []string) (any, int, error) {
	id := entry.Table.ID
	if len(parts) == 0 && rq.r.Method == http.MethodGet {
		items := []body{}
		appendGrant := func(kind, subject string, grants map[string]grant) {
			if g, ok := grants[id]; ok && !g.Revoked {
				items = append(items, body{"subjectType": kind, "subjectId": subject, "organizationIds": g.Organizations,
					"usableFieldIds": g.Usable, "readableFieldIds": g.Readable})
			}
		}
		for user, grants := range rq.tenant.MemberGrants {
			appendGrant("member", user, grants)
		}
		for caller, obj := range rq.tenant.Callers {
			appendGrant("caller", caller, obj.Data)
		}
		return listing(items), http.StatusOK, nil
	}
	if len(parts) != 2 || (rq.r.Method != http.MethodPut && rq.r.Method != http.MethodDelete) {
		return nil, 0, missing()
	}
	var grants map[string]grant
	switch parts[0] {
	case "member":
		if rq.ownerMode && rq.r.Method != http.MethodDelete {
			if err := s.activeUser(rq, parts[1]); err != nil {
				return nil, 0, err
			}
		} else if !rq.ownerMode && memberRole(rq.tenant, parts[1]) == "" {
			return nil, 0, missing()
		}
		grants = rq.tenant.MemberGrants[parts[1]]
		if grants == nil {
			grants = make(map[string]grant)
			rq.tenant.MemberGrants[parts[1]] = grants
		}
	case "caller":
		caller := rq.tenant.Callers[parts[1]]
		if caller == nil {
			return nil, 0, missing()
		}
		if caller.Data == nil {
			caller.Data = make(map[string]grant)
		}
		grants = caller.Data
	default:
		return nil, 0, missing()
	}
	if rq.ownerMode && parts[0] == "member" && rq.r.Method == http.MethodDelete {
		grants[id] = grant{Revoked: true}
		rq.audit("data.revoke", id)
		return body{"tableId": id}, http.StatusOK, nil
	}
	return s.dataGrants(rq, []string{id}, grants)
}

func (s *Server) validateLocalResultAtPublish(rq *request, raw []byte) error {
	cfg, err := engine.DecodeConfig(raw)
	if err != nil {
		return err
	}
	datasets := sceneDatasets(cfg)
	timeout := 4 * time.Second
	if slices.ContainsFunc(datasets, func(dataset engine.Dataset) bool {
		return rq.tenant.ResultRegistrations[dataset.TableID].API != nil
	}) {
		// Interfaces aggregate on the business side and can take tens of seconds;
		// a database-sized budget reported healthy sources as unavailable.
		timeout = apiResultTimeout
	}
	ctx, cancel := context.WithTimeout(rq.r.Context(), timeout)
	defer cancel()
	checked := map[string]bool{}
	for _, dataset := range datasets {
		entry, ok := rq.tenant.ResultRegistrations[dataset.TableID]
		if !ok || checked[dataset.TableID] {
			continue
		}
		if err := s.validateRegisteredDataset(ctx, rq, entry); err != nil {
			return err
		}
		checked[dataset.TableID] = true
	}
	return nil
}

func (s *Server) validateRegisteredDataset(ctx context.Context, rq *request, entry resultRegistration) error {
	if entry.API != nil {
		settings, credentials, err := s.apiResultSettings(rq, entry.Table.SourceID)
		if err != nil {
			return err
		}
		return s.validateAPIResult(ctx, entry.Table, entry.Organizations, settings, credentials, *entry.API)
	}
	target, password, err := s.localResultCredentials(rq, entry.Table.SourceID)
	if err != nil {
		return err
	}
	current, err := target.Describe(ctx, password, entry.Relation.Relation)
	if errors.Is(err, dbconnection.ErrResultTableNotFound) || errors.Is(err, dbconnection.ErrResultTableKey) {
		return resultSourceError(ctx, dbconnection.ErrResultTableChanged)
	}
	if err != nil {
		return resultSourceError(ctx, err)
	}
	return resultSourceError(ctx, dbconnection.ValidateResultDefinition(entry.Relation, current, entry.Table))
}
