package platform

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"rulehub/internal/apiconnection"
	"rulehub/internal/dbconnection"
	"rulehub/internal/engine"
)

type sourceRegistration struct {
	OwnerID               string                `json:"ownerId,omitempty"`
	ID                    string                `json:"sourceId"`
	DatasetID             string                `json:"datasetId,omitempty"`
	Name                  string                `json:"name"`
	Connection            *dbconnection.Config  `json:"connection,omitempty"`
	API                   *apiconnection.Config `json:"api,omitempty"`
	TokenConfigured       bool                  `json:"tokenConfigured,omitempty"`
	HeadersConfigured     bool                  `json:"headersConfigured,omitempty"`
	QueryParamsConfigured bool                  `json:"queryParamsConfigured,omitempty"`
	Disabled              bool                  `json:"disabled,omitempty"`
	UpdatedAt             *time.Time            `json:"updatedAt,omitempty"`
}

type sampleDataset struct {
	ID    string
	Name  string
	Table engine.Table
}

type registeredTable struct {
	Table        engine.Table
	Physical     engine.Table
	Disabled     bool
	Registration *resultRegistration
}

func (s *Server) datasets() []sampleDataset {
	if len(s.tables) == 0 {
		return nil
	}
	return []sampleDataset{
		{ID: "ds_ticket_details", Name: "工单明细样例源", Table: s.tables[engine.TicketListTable]},
		{ID: "ds_ticket_daily", Name: "每日工单量样例源", Table: s.tables[engine.TicketDailyTable]},
	}
}

func (s *Server) dataset(id string) (sampleDataset, bool) {
	for _, dataset := range s.datasets() {
		if dataset.ID == id {
			return dataset, true
		}
	}
	return sampleDataset{}, false
}

func (s *Server) isPresetSource(sourceID string) bool {
	return slices.ContainsFunc(s.datasets(), func(dataset sampleDataset) bool {
		return dataset.Table.SourceID == sourceID
	})
}

func (s *Server) sourceRegistration(tenant *tenantState, id string) (sourceRegistration, bool) {
	if registration, ok := tenant.Sources[id]; ok {
		return registration, true
	}
	if syntheticOrg(tenant.ID) == "" {
		return sourceRegistration{}, false
	}
	for _, dataset := range s.datasets() {
		if dataset.Table.SourceID == id {
			return sourceRegistration{ID: id, DatasetID: dataset.ID, Name: dataset.Name}, true
		}
	}
	return sourceRegistration{}, false
}

func (s *Server) sourceRegistrations(tenant *tenantState) []sourceRegistration {
	items := make([]sourceRegistration, 0, len(tenant.Sources)+2)
	for _, dataset := range s.datasets() {
		if item, ok := s.sourceRegistration(tenant, dataset.Table.SourceID); ok {
			items = append(items, item)
		}
	}
	for _, item := range tenant.Sources {
		dataset, ok := s.dataset(item.DatasetID)
		if !item.managed() || (ok && item.ID != dataset.Table.SourceID) {
			items = append(items, item)
		}
	}
	slices.SortFunc(items, func(a, b sourceRegistration) int {
		if byName := strings.Compare(a.Name, b.Name); byName != 0 {
			return byName
		}
		return strings.Compare(a.ID, b.ID)
	})
	return items
}

func tableForSource(registration sourceRegistration, dataset sampleDataset) registeredTable {
	physical := dataset.Table
	if registration.ID == physical.SourceID {
		return registeredTable{Table: physical, Physical: physical, Disabled: registration.Disabled}
	}
	table := physical
	identity := strings.TrimPrefix(registration.ID, "src_")
	fieldID := func(id string) string { return id + "_" + identity }
	table.ID = "tbl_" + identity
	table.SourceID = registration.ID
	table.Fields = slices.Clone(physical.Fields)
	for i := range table.Fields {
		table.Fields[i].ID = fieldID(physical.Fields[i].ID)
	}
	table.SortKeyFieldIDs = slices.Clone(physical.SortKeyFieldIDs)
	for i, id := range table.SortKeyFieldIDs {
		table.SortKeyFieldIDs[i] = fieldID(id)
	}
	if physical.OrganizationFieldID != "" {
		table.OrganizationFieldID = fieldID(physical.OrganizationFieldID)
	}
	return registeredTable{Table: table, Physical: physical, Disabled: registration.Disabled}
}

func (s *Server) resolveTable(tenant *tenantState, id string) (registeredTable, bool) {
	if entry, ok := tenant.ResultRegistrations[id]; ok {
		source, exists := tenant.Sources[entry.Table.SourceID]
		return registeredTable{Table: entry.Table, Disabled: !exists || source.Disabled, Registration: &entry}, true
	}
	if physical, ok := s.tables[id]; ok {
		return registeredTable{Table: physical, Physical: physical, Disabled: tenant.Sources[physical.SourceID].Disabled}, true
	}
	suffix, ok := strings.CutPrefix(id, "tbl_")
	if !ok {
		return registeredTable{}, false
	}
	registration, ok := tenant.Sources["src_"+suffix]
	if !ok {
		return registeredTable{}, false
	}
	dataset, ok := s.dataset(registration.DatasetID)
	if !ok {
		return registeredTable{}, false
	}
	result := tableForSource(registration, dataset)
	return result, result.Table.ID == id
}

func (t registeredTable) remapRows(rows []engine.RawRow) []engine.RawRow {
	if t.Table.ID == t.Physical.ID {
		return rows
	}
	mapped := make([]engine.RawRow, 0, len(rows))
	for _, row := range rows {
		values := make(engine.RawRow, len(row))
		for i, field := range t.Physical.Fields {
			if value, exists := row[field.ID]; exists {
				values[t.Table.Fields[i].ID] = value
			}
		}
		mapped = append(mapped, values)
	}
	return mapped
}

func syntheticOrg(tenantID string) string {
	switch tenantID {
	case "tenant_support_a":
		return "org_a"
	case "tenant_local_a":
		return "org_local_a"
	case "tenant_local_b":
		return "org_local_b"
	default:
		return ""
	}
}

func syntheticDataGrant(table engine.Table, org string) grant {
	fields := make([]string, 0, len(table.Fields))
	for _, field := range table.Fields {
		fields = append(fields, field.ID)
	}
	return grant{Organizations: []string{org}, Usable: fields, Readable: fields}
}

func sourceWritePermission(rq *request) error {
	if rq.ownerMode {
		return nil
	}
	if !rq.admin() {
		return denied()
	}
	if rq.tenant.Status != "formal" {
		return formalRequired()
	}
	return nil
}

func datasetNotAdmitted() *problem {
	p := denied()
	p.Message = "当前租户的连接配置不可用"
	p.Details = body{"reason": "DATA_ADMISSION_REQUIRED"}
	return p
}

type sourceConnection struct {
	dbconnection.Config
	API *apiconnection.Config
}

func (c sourceConnection) connectorType() string {
	if c.API != nil {
		return "api"
	}
	return c.ConnectorType
}

func (registration sourceRegistration) managed() bool {
	return registration.Connection == nil && registration.API == nil
}

func (s *Server) sourceSettings(registration sourceRegistration) (sourceConnection, bool) {
	if registration.API != nil {
		return sourceConnection{API: registration.API}, true
	}
	if registration.Connection != nil {
		return sourceConnection{Config: *registration.Connection}, true
	}
	dataset, ok := s.dataset(registration.DatasetID)
	if !ok {
		return sourceConnection{}, false
	}
	settings, ok := s.source.ConnectionConfig(dataset.Table.ID)
	return sourceConnection{Config: settings}, ok
}

func (s *Server) sourceSummary(rq *request, registration sourceRegistration, settings sourceConnection) body {
	managed := registration.managed()
	userAuthorization := settings.API != nil && settings.API.AuthType == "haier_iam"
	result := body{"sourceId": registration.ID, "name": registration.Name, "status": sourceStatus(registration), "ownerId": registration.OwnerID,
		"connectorType": settings.connectorType(), "credentialConfigured": settings.API == nil || (!userAuthorization && registration.TokenConfigured),
		"settingsManaged": managed, "synthetic": managed}
	if settings.API != nil && rq.canManageSource(registration) {
		cfg := settings.API
		result["baseUrl"], result["authType"] = cfg.BaseURL, cfg.AuthType
		if !userAuthorization {
			result["authHeader"], result["authPrefix"] = cfg.AuthHeader, cfg.AuthPrefix
		}
		result["recordsPath"], result["options"], result["headersConfigured"] = cfg.RecordsPath, cfg.Options, registration.HeadersConfigured
		result["queryParamsConfigured"] = registration.QueryParamsConfigured
		if len(cfg.QueryInputs) != 0 {
			result["queryInputs"] = cfg.QueryInputs
		}
	} else if rq.canManageSource(registration) {
		result["host"], result["port"], result["database"], result["username"] = settings.Host, settings.Port, settings.Database, settings.Username
		if settings.ConnectorType == "oracle" {
			result["schema"] = settings.Schema
			result["oracleProtocol"] = settings.OracleProtocol
		}
	}
	if registration.UpdatedAt != nil {
		result["updatedAt"] = registration.UpdatedAt
	}
	// Earlier Haier IAM checks used a manually entered token.
	if check, ok := rq.tenant.SourceChecks[registration.ID]; ok && !userAuthorization {
		result["lastTest"] = check
	}
	caps := []string{"source.read"}
	if rq.canManageSource(registration) {
		caps = append(caps, "source.test")
	}
	if rq.canManageSource(registration) && sourceWritePermission(rq) == nil {
		caps = append(caps, "source.edit", "source.enable", "source.disable")
		_, configErr := dbconnection.Normalize(settings.Config)
		if !registration.Disabled && (registration.Connection != nil && configErr == nil ||
			settings.API != nil && settings.API.AuthType != "haier_iam") {
			caps = append(caps, "source.registerResults")
		}
		if !s.isPresetSource(registration.ID) {
			caps = append(caps, "source.delete")
			if _, saved := rq.tenant.Sources[registration.ID]; saved && rq.admin() && rq.ownerMode {
				caps = append(caps, "content.transfer")
			}
		}
	}
	result["capabilities"] = caps
	return result
}

func sourceStatus(registration sourceRegistration) string {
	if registration.Disabled {
		return "disabled"
	}
	return "active"
}

func sourceName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > 100 {
		return "", invalid("数据源名称须为 1 至 100 个字符", "/name")
	}
	return name, nil
}

func connectionSettings(config dbconnection.Config) (dbconnection.Config, error) {
	switch {
	case strings.TrimSpace(config.Host) == "":
		return config, invalid("请输入数据库主机", "/host")
	case config.Port < 1 || config.Port > 65535:
		return config, invalid("端口须为 1 至 65535 的整数", "/port")
	case !dbconnection.ValidIdentifier(config.Database):
		return config, invalid("数据库名称须为 1 至 128 字节且不含控制字符", "/database")
	case !dbconnection.ValidIdentifier(config.Username):
		return config, invalid("用户名须为 1 至 128 字节且不含控制字符", "/username")
	}
	settings, err := dbconnection.Normalize(config)
	switch {
	case errors.Is(err, dbconnection.ErrUnsupported):
		return settings, invalid("请选择支持的数据库类型", "/connectorType")
	case errors.Is(err, dbconnection.ErrInvalidServiceName):
		return settings, invalid("请输入有效的 Oracle 服务名", "/database")
	case errors.Is(err, dbconnection.ErrInvalidSchema):
		return settings, invalid("请输入有效的 Oracle Schema", "/schema")
	case errors.Is(err, dbconnection.ErrInvalidOracleProtocol):
		return settings, invalid("仅 Oracle 支持选择连接协议，可选 TCP 或 TCPS", "/oracleProtocol")
	case err != nil:
		return settings, invalid("数据库连接配置格式无效，请检查主机与配置值", "/host")
	}
	return settings, nil
}

func passwordInput(password string) error {
	if password == "" || len(password) > 4096 || strings.ContainsRune(password, 0) {
		return invalid("请输入有效的数据库密码", "/password")
	}
	return nil
}

func (s *Server) sourceVisible(rq *request, registration sourceRegistration) bool {
	if rq.canManageSource(registration) {
		return true
	}
	if !registration.managed() {
		return false
	}
	dataset, ok := s.dataset(registration.DatasetID)
	if !ok {
		return false
	}
	_, allowed := rq.userDataGrants()[tableForSource(registration, dataset).Table.ID]
	return allowed
}

func (s *Server) sources(rq *request, parts []string) (any, int, error) {
	method := rq.r.Method
	if len(parts) == 1 {
		switch method {
		case http.MethodGet:
			items := []body{}
			query := rq.r.URL.Query()
			for _, registration := range s.sourceRegistrations(rq.tenant) {
				if !s.sourceVisible(rq, registration) {
					continue
				}
				settings, ok := s.sourceSettings(registration)
				if !ok || !strings.Contains(strings.ToLower(registration.Name), strings.ToLower(query.Get("name"))) ||
					(query.Has("connectorType") && query.Get("connectorType") != settings.connectorType()) ||
					(query.Has("status") && query.Get("status") != sourceStatus(registration)) {
					continue
				}
				items = append(items, s.sourceSummary(rq, registration, settings))
			}
			return listing(items), http.StatusOK, nil
		case http.MethodPost:
			return s.createSource(rq)
		}
		return nil, 0, missing()
	}

	if len(parts) == 2 && parts[1] == "test" && method == http.MethodPost {
		return s.testNewConnection(rq)
	}

	registration, ok := s.sourceRegistration(rq.tenant, parts[1])
	isDatasetRead := (len(parts) == 3 && parts[2] == "datasets" && method == http.MethodGet) ||
		(len(parts) == 4 && parts[2] == "datasets" && parts[3] == "ensure" && method == http.MethodPost)
	if !ok || !s.sourceVisible(rq, registration) || (!isDatasetRead && method != http.MethodGet && !rq.canManageSource(registration)) {
		return nil, 0, missing()
	}
	if len(parts) == 2 && method == http.MethodDelete {
		return s.deleteSource(rq, registration)
	}
	settings, ok := s.sourceSettings(registration)
	if !ok {
		return nil, 0, issue(409, "CONFIGURATION_UNAVAILABLE", "连接配置不可用", "")
	}
	switch {
	case len(parts) == 2 && method == http.MethodGet:
		return s.sourceSummary(rq, registration, settings), http.StatusOK, nil
	case len(parts) == 2 && method == http.MethodPatch:
		return s.editSource(rq, registration, settings)
	case len(parts) == 3 && parts[2] == "query-parameters" && method == http.MethodGet:
		if !rq.canManageSource(registration) || settings.API == nil || settings.API.AuthType == "haier_iam" {
			return nil, 0, missing()
		}
		credentials, err := s.getAPICredentials(rq, registration.ID)
		if err != nil {
			return nil, 0, err
		}
		fields, err := apiconnection.FixedQueryStructure(credentials.QueryParams)
		// The fixed query text is a request parameter, not a secret: it reappears
		// in upstream request logs and in every recorded call. Return it so editing
		// a source shows the values that were saved instead of an empty box.
		return body{"parameters": fields, "queryParams": credentials.QueryParams}, http.StatusOK, apiValidationProblem(err)
	case len(parts) == 3 && parts[2] == "datasets" && method == http.MethodGet:
		return s.listSourceDatasets(rq, registration, settings)
	case len(parts) == 4 && parts[2] == "datasets" && parts[3] == "ensure" && method == http.MethodPost:
		return s.ensureSourceDatasets(rq, registration, settings)
	case len(parts) == 3 && parts[2] == "test" && method == http.MethodPost:
		return s.testSavedConnection(rq, registration, settings)
	case len(parts) == 3 && (parts[2] == "enable" || parts[2] == "disable") && method == http.MethodPost:
		if err := sourceWritePermission(rq); err != nil {
			return nil, 0, err
		}
		disabled := parts[2] == "disable"
		if registration.Disabled != disabled {
			now := time.Now().UTC()
			registration.Disabled, registration.UpdatedAt = disabled, &now
			rq.tenant.putSource(registration)
			rq.audit("source."+parts[2], registration.ID)
		}
		return s.sourceSummary(rq, registration, settings), http.StatusOK, nil
	}
	return nil, 0, missing()
}

func (s *Server) deleteSource(rq *request, registration sourceRegistration) (any, int, error) {
	if err := sourceWritePermission(rq); err != nil {
		return nil, 0, err
	}
	if s.isPresetSource(registration.ID) {
		p := issue(403, "FORBIDDEN", "平台预置的数据源由部署配置管理", "")
		p.Details = body{"reason": "PLATFORM_MANAGED_SOURCE"}
		return nil, 0, p
	}
	// Result tables registered on this connection only block the delete while a
	// scene draft or published version still reads them. An API connection
	// registers its interface results automatically, so requiring the user to
	// remove each of them first made every API source undeletable in practice.
	// Unreferenced tables are removed together with the connection below.
	tableIDs := s.sourceRegisteredTableIDs(rq.tenant, registration.ID)
	var blocking []string
	for _, tableID := range tableIDs {
		blocking = append(blocking, sceneReferencesToTable(rq.tenant.Resources["scenes"], tableID)...)
	}
	if len(blocking) > 0 {
		slices.Sort(blocking)
		p := issue(409, "DEPENDENCY_CONFLICT", "此连接登记的结果表仍被分析单元草稿或发布版本引用，请先处理引用", "")
		p.Details = body{"sceneCodes": slices.Compact(blocking)}
		return nil, 0, p
	}
	if dataset, ok := s.dataset(registration.DatasetID); ok {
		tableID := tableForSource(registration, dataset).Table.ID
		if codes := sceneReferencesToTable(rq.tenant.Resources["scenes"], tableID); len(codes) > 0 {
			p := issue(409, "DEPENDENCY_CONFLICT", "该数据源仍被分析单元草稿或发布版本引用，请先处理引用", "")
			p.Details = body{"sceneCodes": codes}
			return nil, 0, p
		}
		for _, grants := range rq.tenant.MemberGrants {
			delete(grants, tableID)
		}
		for _, caller := range rq.tenant.Callers {
			delete(caller.Data, tableID)
		}
	}
	if _, err := rq.tx.Exec(rq.r.Context(), "DELETE FROM rulehub_connection_credentials WHERE tenant_id=$1 AND source_id=$2",
		rq.tenant.ID, registration.ID); err != nil {
		return nil, 0, err
	}
	// Drop the now-unreferenced result tables with their member and caller
	// grants, the same cleanup deleteLocalResult performs for a single table.
	for _, tableID := range tableIDs {
		for _, grants := range rq.tenant.MemberGrants {
			delete(grants, tableID)
		}
		for _, caller := range rq.tenant.Callers {
			delete(caller.Data, tableID)
		}
		delete(rq.tenant.ResultRegistrations, tableID)
		rq.audit("resultTable.delete", tableID)
	}
	delete(rq.tenant.Sources, registration.ID)
	delete(rq.tenant.SourceChecks, registration.ID)
	rq.audit("source.delete", registration.ID)
	return body{"sourceId": registration.ID}, http.StatusOK, nil
}

// sourceHasRegisteredTables reports whether any result table is registered on
// the given connection.
func (s *Server) sourceHasRegisteredTables(t *tenantState, id string) bool {
	return len(s.sourceRegisteredTableIDs(t, id)) > 0
}

// sourceRegisteredTableIDs lists, in a stable order, the result tables
// registered on the given connection.
func (s *Server) sourceRegisteredTableIDs(t *tenantState, id string) []string {
	var ids []string
	for tableID, entry := range t.ResultRegistrations {
		if entry.Table.SourceID == id {
			ids = append(ids, tableID)
		}
	}
	slices.Sort(ids)
	return ids
}

func sceneReferencesToTable(scenes map[string]*object, tableID string) []string {
	referencesTable := func(config json.RawMessage) bool {
		var scene struct {
			DataScope struct {
				TableID string `json:"tableId"`
			} `json:"dataScope"`
			Datasets []struct {
				TableID string `json:"tableId"`
			} `json:"datasets"`
		}
		if json.Unmarshal(config, &scene) != nil {
			return false
		}
		if scene.Datasets == nil {
			return scene.DataScope.TableID == tableID
		}
		for _, dataset := range scene.Datasets {
			if dataset.TableID == tableID {
				return true
			}
		}
		return false
	}
	var codes []string
	for code, scene := range scenes {
		if scene.DeletedAt != nil {
			continue
		}
		if referencesTable(scene.Config) {
			codes = append(codes, code)
			continue
		}
		for _, published := range scene.Versions {
			if referencesTable(published.Config) {
				codes = append(codes, code)
				break
			}
		}
	}
	slices.Sort(codes)
	return codes
}

func (s *Server) createSource(rq *request) (any, int, error) {
	if err := sourceWritePermission(rq); err != nil {
		return nil, 0, err
	}
	var input sourceInput
	if err := rq.decode(&input); err != nil {
		return nil, 0, err
	}
	name, err := sourceName(fieldValue(input.Name, ""))
	if err != nil {
		return nil, 0, err
	}
	settings, password, apiCredentials, err := input.newConnection()
	if err != nil {
		return nil, 0, err
	}
	sourceID := "src_" + randomToken()[:16]
	if customCode := strings.TrimSpace(fieldValue(input.Code, "")); customCode != "" {
		if !codePattern.MatchString(customCode) {
			return nil, 0, invalid("数据源编码须为 1 至 64 位字母、数字、连字符或下划线，且以字母或数字开头", "/code")
		}
		if _, exists := s.sourceRegistration(rq.tenant, customCode); exists {
			return nil, 0, issue(http.StatusConflict, "DUPLICATE_CODE", "该数据源编码已存在，请更换编码", "/code")
		}
		sourceID = customCode
	}
	now := time.Now().UTC()
	registration := sourceRegistration{ID: sourceID, OwnerID: rq.account.user, Name: name, UpdatedAt: &now}
	if settings.API != nil {
		err = s.putAPICredentials(rq, &registration, apiCredentials)
		registration.API = settings.API
	} else {
		err = s.credentials.put(rq.r.Context(), rq.tx, rq.tenant.ID, registration.ID, password)
		registration.Connection = &settings.Config
	}
	if err != nil {
		return nil, 0, err
	}
	rq.tenant.putSource(registration)
	rq.audit("source.create", registration.ID)
	if settings.API != nil && settings.API.AuthType != "haier_iam" {
		// Saving a working interface is enough to know what it returns, so the
		// result table appears without a separate registration step.
		s.autoRegisterAfterTest(rq, registration.ID)
	}
	return s.sourceSummary(rq, registration, settings), http.StatusCreated, nil
}

type sourceInput struct {
	Code           *string                `json:"code,omitempty"`
	Name           *string                `json:"name"`
	ConnectorType  *string                `json:"connectorType"`
	Host           *string                `json:"host"`
	Port           *int                   `json:"port"`
	Database       *string                `json:"database"`
	Username       *string                `json:"username"`
	Password       *string                `json:"password"`
	Schema         *string                `json:"schema"`
	OracleProtocol *string                `json:"oracleProtocol"`
	BaseURL        *string                `json:"baseUrl"`
	AuthType       *string                `json:"authType"`
	AuthHeader     *string                `json:"authHeader"`
	AuthPrefix     *string                `json:"authPrefix"`
	Token          *string                `json:"token"`
	RecordsPath    *string                `json:"recordsPath"`
	Headers        *map[string]string     `json:"headers"`
	QueryParams    *string                `json:"queryParams"`
	QueryInputs    *[]string              `json:"queryInputs"`
	Options        *apiconnection.Options `json:"options"`
}

func (p sourceInput) databaseFieldsProvided() bool {
	return p.Host != nil || p.Port != nil || p.Database != nil || p.Username != nil || p.Password != nil || p.Schema != nil || p.OracleProtocol != nil
}

func (p sourceInput) connectorType(fallback string) string {
	return strings.ToLower(strings.TrimSpace(fieldValue(p.ConnectorType, fallback)))
}

func fieldValue[T any](next *T, current T) T {
	if next != nil {
		return *next
	}
	return current
}

func (p sourceInput) databaseSettings(settings dbconnection.Config) (dbconnection.Config, error) {
	if p.apiFieldsProvided() {
		return settings, invalid("数据库数据源使用数据库连接配置", "/connectorType")
	}
	settings.ConnectorType = p.connectorType(settings.ConnectorType)
	settings.Host = fieldValue(p.Host, settings.Host)
	settings.Port = fieldValue(p.Port, settings.Port)
	settings.Database = fieldValue(p.Database, settings.Database)
	settings.Username = fieldValue(p.Username, settings.Username)
	if settings.ConnectorType != "oracle" {
		settings.Schema = ""
		settings.OracleProtocol = ""
	}
	settings.Schema = fieldValue(p.Schema, settings.Schema)
	settings.OracleProtocol = fieldValue(p.OracleProtocol, settings.OracleProtocol)
	return connectionSettings(settings)
}

func (p sourceInput) newConnection() (sourceConnection, string, apiconnection.Credentials, error) {
	var apiCredentials apiconnection.Credentials
	if p.connectorType("") == "api" {
		settings, query, err := p.apiSettings(apiconnection.Config{})
		if err != nil {
			return sourceConnection{}, "", apiCredentials, err
		}
		apiCredentials = apiconnection.Credentials{Token: fieldValue(p.Token, ""), Headers: fieldValue(p.Headers, nil), QueryParams: fieldValue(query, "")}
		apiCredentials, err = apiconnection.NormalizeSourceCredentials(settings, apiCredentials, nil)
		return sourceConnection{API: &settings}, "", apiCredentials, apiValidationProblem(err)
	}
	settings, err := p.databaseSettings(dbconnection.Config{})
	if err != nil {
		return sourceConnection{}, "", apiCredentials, err
	}
	password := fieldValue(p.Password, "")
	return sourceConnection{Config: settings}, password, apiCredentials, passwordInput(password)
}

func (s *Server) editSource(rq *request, registration sourceRegistration, settings sourceConnection) (any, int, error) {
	if err := sourceWritePermission(rq); err != nil {
		return nil, 0, err
	}
	var input sourceInput
	if err := rq.decode(&input); err != nil {
		return nil, 0, err
	}
	name := registration.Name
	if input.Name != nil {
		var err error
		name, err = sourceName(*input.Name)
		if err != nil {
			return nil, 0, err
		}
	}
	settingsChanged := false
	if input.ConnectorType != nil || input.databaseFieldsProvided() || input.apiFieldsProvided() {
		if registration.managed() {
			return nil, 0, issue(403, "FORBIDDEN", "此样例的连接参数和凭据由平台提供", "")
		}
		if (input.connectorType(settings.connectorType()) == "api") != (settings.API != nil) {
			return nil, 0, invalid("更换数据库和接口数据源类别时请新建数据源", "/connectorType")
		}
		var err error
		if settings.API != nil {
			settingsChanged, err = s.editAPIConnection(rq, &registration, input)
			settings.API = registration.API
		} else {
			settingsChanged, err = s.editDatabaseConnection(rq, &registration, input)
			settings.Config = *registration.Connection
		}
		if err != nil {
			return nil, 0, err
		}
	}
	if settingsChanged {
		delete(rq.tenant.SourceChecks, registration.ID)
	}
	if settingsChanged || name != registration.Name {
		now := time.Now().UTC()
		registration.Name, registration.UpdatedAt = name, &now
		rq.tenant.putSource(registration)
		rq.audit("source.edit", registration.ID)
		if settings.API != nil && settings.API.AuthType != "haier_iam" {
			s.syncAPISourceDataset(rq, registration.ID, settingsChanged)
		}
	}
	return s.sourceSummary(rq, registration, settings), http.StatusOK, nil
}

func (s *Server) editDatabaseConnection(rq *request, registration *sourceRegistration, input sourceInput) (bool, error) {
	previous := *registration.Connection
	settings, err := input.databaseSettings(previous)
	if err != nil {
		return false, err
	}
	credentialChanged := input.Password != nil && *input.Password != ""
	if settings.ConnectorType != previous.ConnectorType && s.sourceReferencedByScenes(rq.tenant, registration.ID) {
		return false, issue(409, "DEPENDENCY_CONFLICT", "此数据源已被分析单元引用。更换数据库引擎时请新建数据源", "/connectorType")
	}
	if (settings.Host != previous.Host || settings.Port != previous.Port || settings.Database != previous.Database) &&
		s.sourceReferencedByScenes(rq.tenant, registration.ID) {
		return false, issue(409, "DEPENDENCY_CONFLICT", "此连接已被分析单元引用。更换连接目标时请新建连接", "/host")
	}
	if settings != previous && !credentialChanged {
		return false, invalid("更改连接参数时请重新输入密码", "/password")
	}
	if credentialChanged {
		if err := passwordInput(*input.Password); err != nil {
			return false, err
		}
		if err := s.credentials.put(rq.r.Context(), rq.tx, rq.tenant.ID, registration.ID, *input.Password); err != nil {
			return false, err
		}
	}
	registration.Connection = &settings
	return settings != previous || credentialChanged, nil
}

func (s *Server) testNewConnection(rq *request) (any, int, error) {
	if err := sourceWritePermission(rq); err != nil {
		return nil, 0, err
	}
	var input sourceInput
	if err := rq.decode(&input); err != nil {
		return nil, 0, err
	}
	settings, password, apiCredentials, err := input.newConnection()
	if err != nil {
		return nil, 0, err
	}
	if settings.API != nil {
		check, err := s.checkAPIConnection(rq, *settings.API, apiCredentials)
		return check, http.StatusOK, err
	}
	return checkConnection(rq.r.Context(), settings.Config, password), http.StatusOK, nil
}

func (s *Server) testSavedConnection(rq *request, registration sourceRegistration, settings sourceConnection) (any, int, error) {
	if !rq.canManageSource(registration) {
		return nil, 0, denied()
	}
	var draft sourceInput
	hasDraft := false
	if rq.r.Body != nil && rq.r.ContentLength != 0 {
		if err := rq.decode(&draft); err != nil {
			return nil, 0, err
		}
		hasDraft = draft.ConnectorType != nil || draft.databaseFieldsProvided() || draft.apiFieldsProvided()
	}
	if hasDraft && !registration.managed() {
		return s.testDraftOnSavedSource(rq, registration, settings, draft)
	}
	ctx := rq.r.Context()
	var check sourceCheck
	if registration.managed() {
		dataset, ok := s.dataset(registration.DatasetID)
		if !ok {
			return nil, 0, issue(409, "CONFIGURATION_UNAVAILABLE", "连接配置不可用", "")
		}
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		check = sourceCheck{Status: "passed", TestedAt: time.Now().UTC()}
		if err := s.source.Check(ctx, dataset.Table.ID); err != nil {
			check.Status, check.Message = "failed", "样例连接测试失败"
		}
	} else if settings.API != nil {
		var credentials apiconnection.Credentials
		var err error
		if settings.API.AuthType != "haier_iam" {
			credentials, err = s.getAPICredentials(rq, registration.ID)
			if err != nil {
				return nil, 0, err
			}
		}
		check, err = s.checkAPIConnection(rq, *settings.API, credentials)
		if err != nil {
			return nil, 0, err
		}
	} else {
		password, err := s.credentials.get(ctx, rq.tx, rq.tenant.ID, registration.ID)
		if err != nil {
			return nil, 0, issue(409, "CONFIGURATION_UNAVAILABLE", "已保存的连接凭据不可用，请重新设置密码", "")
		}
		check = checkConnection(ctx, settings.Config, password)
	}
	if settings.API == nil || settings.API.AuthType != "haier_iam" {
		if check.Status == "passed" && settings.API != nil {
			// A passing test already proves the interface answers, so the result
			// table is derived now rather than waiting for a separate click.
			tableID, generateMessage, notes := s.autoRegisterAfterTest(rq, registration.ID)
			check.GeneratedTableID, check.GenerateMessage, check.GenerateNotes = tableID, generateMessage, notes
		}
		rq.tenant.SourceChecks[registration.ID] = check
	}
	rq.audit("source.test", registration.ID)
	return check, http.StatusOK, nil
}

func (s *Server) testDraftOnSavedSource(rq *request, registration sourceRegistration, current sourceConnection, input sourceInput) (any, int, error) {
	if current.API != nil {
		previous := *current.API
		nextSettings, query, err := input.apiSettings(previous)
		if err != nil {
			return nil, 0, err
		}
		sameTarget := nextSettings.BaseURL == previous.BaseURL
		keepToken := sameTarget && previous.AuthType == "standard" && nextSettings.AuthType == "standard" && (input.Token == nil || *input.Token == "") && registration.TokenConfigured
		keepHeaders := sameTarget && input.Headers == nil && registration.HeadersConfigured
		keepQuery := sameTarget && nextSettings.AuthType != "haier_iam" && query == nil && registration.QueryParamsConfigured
		var credentials apiconnection.Credentials
		if keepToken || keepHeaders || keepQuery {
			credentials, err = s.getAPICredentials(rq, registration.ID)
			if err != nil {
				return nil, 0, err
			}
		}
		if !keepToken {
			credentials.Token = fieldValue(input.Token, "")
		}
		if !keepHeaders {
			credentials.Headers = fieldValue(input.Headers, nil)
		}
		if !keepQuery {
			credentials.QueryParams = fieldValue(query, "")
		}
		var retained []string
		if sameTarget && query == nil {
			retained = previous.QueryInputs
		}
		credentials, err = apiconnection.NormalizeSourceCredentials(nextSettings, credentials, retained)
		if err != nil {
			return nil, 0, apiValidationProblem(err)
		}
		check, err := s.checkAPIConnection(rq, nextSettings, credentials)
		return check, http.StatusOK, err
	}
	previous := current.Config
	nextConfig, err := input.databaseSettings(previous)
	if err != nil {
		return nil, 0, err
	}
	password := fieldValue(input.Password, "")
	if password == "" {
		sameTarget := nextConfig.Host == previous.Host && nextConfig.Port == previous.Port &&
			nextConfig.Database == previous.Database && nextConfig.Username == previous.Username
		if !sameTarget {
			return nil, 0, invalid("更改连接地址或用户名时请输入密码", "/password")
		}
		password, err = s.credentials.get(rq.r.Context(), rq.tx, rq.tenant.ID, registration.ID)
		if err != nil {
			return nil, 0, issue(409, "CONFIGURATION_UNAVAILABLE", "已保存的连接凭据不可用，请重新设置密码", "")
		}
	}
	return checkConnection(rq.r.Context(), nextConfig, password), http.StatusOK, nil
}

func checkConnection(ctx context.Context, settings dbconnection.Config, password string) sourceCheck {
	check := sourceCheck{Status: "passed", TestedAt: time.Now().UTC()}
	err := dbconnection.Check(ctx, settings, password)
	if err != nil {
		check.Status = "failed"
		check.Message = connectionFailureMessage(settings, err)
	}
	return check
}

// connectionFailureMessage explains the failure so operators can act on it.
func connectionFailureMessage(settings dbconnection.Config, err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "连接测试超时"
	case errors.Is(err, dbconnection.ErrListenerUnreachable):
		return "无法连接数据库监听端口，请核对主机、端口及网络可达性"
	case errors.Is(err, dbconnection.ErrTLSHandshake):
		if settings.OracleProtocol == "tcp" {
			return "数据库在 TCP 明文模式下拒绝了连接，请核对端口"
		}
		return "数据库 TLS 握手失败，请确认实例已启用 TCPS；若使用自签证书，需将 CA 加入部署环境信任库"
	case errors.Is(err, dbconnection.ErrCredentialsRejected):
		return "数据库拒绝了凭据，请核对用户名、密码及账号状态"
	case errors.Is(err, dbconnection.ErrServiceUnavailable):
		return "数据库服务名不可用，请核对服务名，并确认实例已注册到监听器"
	case errors.Is(err, dbconnection.ErrInvalidServiceName):
		return "Oracle 服务名格式无效，仅可包含字母、数字及 . _$#-"
	case errors.Is(err, dbconnection.ErrInvalidOracleProtocol):
		return "Oracle 连接协议无效，请选择 TCP 或 TCPS"
	case errors.Is(err, dbconnection.ErrInvalidSchema):
		return "模式名格式无效"
	case errors.Is(err, dbconnection.ErrInvalidConfig):
		return "连接配置格式无效，请核对主机、端口、服务名与用户名"
	}
	return "无法登录数据库，请核对连接配置和凭据"
}

type resultTable struct {
	engine.Table
	SourceName    string   `json:"sourceName"`
	ConnectorType string   `json:"connectorType,omitempty"`
	QueryInputs   []string `json:"queryInputs,omitempty"`
}

func (s *Server) resultTables(rq *request) body {
	items := []resultTable{}
	add := func(table engine.Table, source sourceRegistration, access grant) {
		settings, _ := s.sourceSettings(source)
		item := resultTable{
			Table: sourceMetadata(table, access), SourceName: source.Name, ConnectorType: settings.connectorType(),
		}
		if source.API != nil && table.Kind == "apiResult" {
			item.QueryInputs = rq.queryInputScope(s, source.ID)
		}
		items = append(items, item)
	}
	for _, registration := range s.sourceRegistrations(rq.tenant) {
		if registration.Disabled {
			continue
		}
		dataset, ok := s.dataset(registration.DatasetID)
		if !ok {
			continue
		}
		table := tableForSource(registration, dataset).Table
		if access, ok := rq.userDataGrants()[table.ID]; ok {
			add(table, registration, access)
		}
	}
	for id, entry := range rq.tenant.ResultRegistrations {
		source, exists := rq.tenant.Sources[entry.Table.SourceID]
		access, allowed := rq.userDataGrants()[id]
		if exists && !source.Disabled && allowed {
			add(entry.Table, source, access)
		}
	}
	slices.SortFunc(items, func(a, b resultTable) int { return strings.Compare(a.ID, b.ID) })
	return listing(items)
}

func sourceMetadata(table engine.Table, g grant) engine.Table {
	visible := func(id string) bool { return includes(g.Usable, id) || includes(g.Readable, id) }
	fields := make([]engine.Field, 0, len(table.Fields))
	for _, f := range table.Fields {
		if visible(f.ID) {
			fields = append(fields, f)
		}
	}
	table.Fields = fields
	if !visible(table.OrganizationFieldID) {
		table.OrganizationFieldID = ""
	}
	table.SortKeyFieldIDs = slices.DeleteFunc(slices.Clone(table.SortKeyFieldIDs), func(id string) bool { return !visible(id) })
	return table
}

func (t *tenantState) putSource(registration sourceRegistration) {
	if t.Sources == nil {
		t.Sources = make(map[string]sourceRegistration)
	}
	t.Sources[registration.ID] = registration
}
