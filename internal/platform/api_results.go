package platform

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"rulehub/internal/apiconnection"
	"rulehub/internal/dbconnection"
	"rulehub/internal/engine"
)

type apiResultInput struct {
	apiconnection.ResultEndpoint
	Columns      []dbconnection.ResultColumn `json:"columns"`
	SortKey      []string                    `json:"sortKeyColumnNames"`
	NonUniqueKey bool                        `json:"nonUniqueKey,omitempty"`
	// samples holds discovered sample values by column name. It is filled only
	// by automatic registration and is never read from a request body.
	samples map[string][]string
}

// apiRowKeyFieldID is the platform-owned identity column appended to every API
// result read. Business columns are data, not identities: an identifier can be
// unique in the scope used for discovery and repeat in another scope. Hashing
// the complete normalized row keeps reads deterministic without borrowing a
// business field as the key. The field is never registered or shown to users.
const apiRowKeyFieldID = "__rulehub_row_key"

// apiResultReadTable returns a read-time copy with the platform row identity as
// the final sort key component. Identical rows share a hash; NonUniqueSortKey
// keeps them instead of failing the whole read, so both duplicates and
// different rows with the same business key are preserved.
func apiResultReadTable(table engine.Table) engine.Table {
	if slices.ContainsFunc(table.Fields, func(field engine.Field) bool {
		return field.ID == apiRowKeyFieldID || field.ColumnName == apiRowKeyFieldID
	}) {
		return table
	}
	fields := append([]engine.Field(nil), table.Fields...)
	fields = append(fields, engine.Field{ID: apiRowKeyFieldID, Alias: "__rowKey", ColumnName: apiRowKeyFieldID, Type: "string", Nullable: false})
	keys := append([]string(nil), table.SortKeyFieldIDs...)
	keys = append(keys, apiRowKeyFieldID)
	table.Fields = fields
	table.SortKeyFieldIDs = keys
	table.NonUniqueSortKey = true
	return table
}

// apiRowIdentity hashes the normalized registered fields in registration order.
// Field ids and value type tags are part of the input so two different records
// cannot produce the same canonical text by concatenation.
func apiRowIdentity(table engine.Table, row engine.RawRow) string {
	h := sha256.New()
	var length [8]byte
	for _, field := range table.Fields {
		if field.ID == apiRowKeyFieldID {
			continue
		}
		h.Write([]byte(field.ID))
		h.Write([]byte{0})
		var encoded []byte
		switch value := row[field.ID].(type) {
		case nil:
			encoded = []byte("null")
		case string:
			encoded = append([]byte("s"), value...)
		case int64:
			encoded = strconv.AppendInt([]byte("i"), value, 10)
		case bool:
			if value {
				encoded = []byte("b1")
			} else {
				encoded = []byte("b0")
			}
		default:
			raw, err := json.Marshal(value)
			if err != nil {
				raw = []byte("?")
			}
			encoded = append([]byte("j"), raw...)
		}
		binary.LittleEndian.PutUint64(length[:], uint64(len(encoded)))
		h.Write(length[:])
		h.Write(encoded)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (s *Server) apiResultSettings(rq *request, id string) (apiconnection.Config, apiconnection.Credentials, error) {
	var empty apiconnection.Config
	var credentials apiconnection.Credentials
	source, exists := rq.tenant.Sources[id]
	if !exists || source.API == nil || s.apiTester == nil {
		return empty, credentials, invalid("请选择已保存的 API 连接", "/sourceId")
	}
	if source.Disabled {
		return empty, credentials, issue(409, "CONFIGURATION_UNAVAILABLE", "数据源已停用", "/sourceId")
	}
	if source.API.AuthType == "haier_iam" {
		return empty, credentials, invalid("接口结果的服务调用需要可用于后台请求的 API 鉴权", "/sourceId")
	}
	settings, err := s.apiTester.Validate(*source.API)
	if err != nil {
		return empty, credentials, apiValidationProblem(err)
	}
	credentials, err = s.getAPICredentials(rq, id)
	return settings, credentials, err
}

func apiResultDescription(input apiResultInput, endpoint apiconnection.ResultEndpoint) (dbconnection.ResultTable, error) {
	relation := dbconnection.ResultTable{Relation: dbconnection.Relation{Schema: "api", Table: endpoint.Path}, Columns: input.Columns, SortKey: input.SortKey, NonUniqueKey: input.NonUniqueKey}
	if relation.Table == "" {
		relation.Table = "/"
	}
	if len(input.Columns) == 0 || len(input.Columns) > 128 {
		return relation, invalid("请选择 1 至 128 个接口结果字段", "/api/columns")
	}
	columns := make(map[string]dbconnection.ResultColumn, len(input.Columns))
	for _, column := range input.Columns {
		if !dbconnection.ValidIdentifier(column.Name) || columns[column.Name].Name != "" ||
			!slices.Contains([]string{"string", "integer", "decimal", "boolean", "date", "timestamp"}, column.Type) {
			return relation, invalid("接口字段名须唯一并声明有效的标量类型", "/api/columns")
		}
		columns[column.Name] = column
	}
	if len(input.SortKey) == 0 {
		return relation, invalid("请选择至少一个稳定的排序键", "/api/sortKeyColumnNames")
	}
	keys := make(map[string]bool, len(input.SortKey))
	for _, name := range input.SortKey {
		if columns[name].Name == "" || keys[name] {
			return relation, invalid("排序键须由已登记的字段组成且字段不能重复", "/api/sortKeyColumnNames")
		}
		keys[name] = true
	}
	return relation, nil
}

func (s *Server) registerAPIResult(rq *request, sourceID, name string, input apiResultInput, fields []resultFieldInput, orgColumn string, orgs []string) (any, int, error) {
	settings, credentials, err := s.apiResultSettings(rq, sourceID)
	if err != nil {
		return nil, 0, err
	}
	endpoint, err := apiconnection.NormalizeResultEndpoint(settings, input.ResultEndpoint)
	if err != nil {
		return nil, 0, apiValidationProblem(err)
	}
	for _, registered := range rq.tenant.ResultRegistrations {
		if registered.Table.SourceID == sourceID && registered.API != nil && apiResultKey(registered.API.Path, registered.API.RecordsPath) == apiResultKey(endpoint.Path, endpoint.RecordsPath) {
			return nil, 0, issue(409, "DUPLICATE_CODE", "此连接的接口结果已登记", "/api/path")
		}
	}
	descriptor, err := apiResultDescription(input, endpoint)
	if err != nil {
		return nil, 0, err
	}
	table, err := registrationMetadata(sourceID, name, descriptor, fields, orgColumn)
	if err != nil {
		return nil, 0, err
	}
	table.Kind = "apiResult"
	ctx, cancel := context.WithTimeout(rq.r.Context(), apiResultTimeout)
	defer cancel()
	if err := s.validateAPIResult(ctx, table, orgs, settings, credentials, endpoint); err != nil {
		return nil, 0, err
	}
	entry := resultRegistration{Table: table, Relation: descriptor, Organizations: orgs, RegisteredAt: time.Now().UTC(), API: &endpoint}
	for _, field := range table.Fields {
		if values := input.samples[field.ColumnName]; len(values) > 0 && field.ID != table.OrganizationFieldID {
			if entry.SampleValues == nil {
				entry.SampleValues = map[string][]string{}
			}
			entry.SampleValues[field.ID] = values
		}
	}
	if rq.tenant.ResultRegistrations == nil {
		rq.tenant.ResultRegistrations = make(map[string]resultRegistration)
	}
	rq.tenant.ResultRegistrations[table.ID] = entry
	if _, err := s.ensureAPIBase(rq, table.ID); err != nil {
		// 自动探测可能仅返回提示，因此失败时撤回本次未完整登记的结果。
		delete(rq.tenant.ResultRegistrations, table.ID)
		return nil, 0, err
	}
	rq.audit("resultTable.register", table.ID)
	return s.resultRegistrationView(rq.tenant, entry), http.StatusCreated, nil
}

// walkAPIPage 为旧物理表绑定提供按业务键全局排序的预览批次。必须读到末页并核对来源后才能返回。
func (s *Server) walkAPIPage(ctx context.Context, rq *request, entry resultRegistration, orgs []string, inputs map[string]any, filters []string, visit func([]engine.RawRow) error) error {
	cfg, credentials, e := s.apiResultSettings(rq, entry.Table.SourceID)
	if e != nil {
		return e
	}
	ep := *entry.API
	ep.InputValues = inputs
	table := apiResultReadTable(entry.Table)
	limits := engine.ExecutionLimits(ctx)
	ep.Budget = &apiconnection.ScanBudget{MaxRows: limits.Rows, MaxPages: limits.Pages, MaxBytes: limits.Bytes}
	ep.Presence = trackFilterFields(table, filters)
	read := func(yield func(engine.RawRow) error) error {
		if err := s.scanAPIResult(ctx, table, orgs, cfg, credentials, ep, true, yield); err != nil {
			return err
		}
		return absentFilterColumn(ep.Presence)
	}
	var batch []engine.RawRow
	var visitErr error
	count := 0
	e = engine.WalkSourceRows(ctx, table, orgs, apiAlreadyOrdered(table, ep), read, func(row engine.RawRow) error {
		// 相同业务键与相同整行值仍是不同记录，游标可在连续重复记录之间继续。
		row[apiRowKeyFieldID] = fmt.Sprintf("%v-%010d", row[apiRowKeyFieldID], count)
		count++
		batch = append(batch, row)
		if len(batch) == 1024 {
			visitErr = visit(batch)
			batch = nil
		}
		return visitErr
	})
	if visitErr != nil {
		return visitErr
	}
	if e != nil {
		return namedMismatch(rq, table, e, resultSourceError(ctx, e))
	}
	if len(batch) > 0 || count == 0 {
		return visit(batch)
	}
	return nil
}

// namedMismatch 在字段值与登记不符时写明字段名，便于直接修正登记。
// 只对后台用户、且该用户有权读取此字段时补充；对外调用和未授权字段仍只提示记录序号。
func namedMismatch(rq *request, table engine.Table, cause, mapped error) error {
	var mismatch *apiRowMismatch
	var absent *apiColumnAbsent
	var p *problem
	if rq.apiKeyID == "" && errors.As(cause, &absent) && errors.As(mapped, &p) {
		for _, field := range table.Fields {
			if field.ColumnName == absent.column && slices.Contains(rq.userDataGrants()[table.ID].Readable, field.ID) {
				named := *p
				named.Message = fmt.Sprintf("过滤所用的字段「%s」在接口返回的 %d 条授权记录中都不存在。请核对上游是否已改名或移除此字段，并更新登记结构或过滤条件",
					field.ColumnName, absent.rows)
				return &named
			}
		}
		return mapped
	}
	if rq.apiKeyID != "" || !errors.As(cause, &mismatch) || mismatch.column == "" || !errors.As(mapped, &p) {
		return mapped
	}
	for _, field := range table.Fields {
		if field.ColumnName == mismatch.column && slices.Contains(rq.userDataGrants()[table.ID].Readable, field.ID) {
			named := *p
			named.Message = fmt.Sprintf("接口第 %d 条授权记录的字段「%s」%s，登记类型为「%s」。请核对接口字段与登记结构",
				mismatch.row, field.ColumnName, mismatch.reason, fieldTypeLabel(field.Type))
			return &named
		}
	}
	return mapped
}

// apiAlreadyOrdered 只有连接器逐条检查的唯一键与登记主序完全一致时，才允许省去外部排序。
func apiAlreadyOrdered(table engine.Table, ep apiconnection.ResultEndpoint) bool {
	if ep.Pagination.Key == "" || len(table.SortKeyFieldIDs) != 2 || table.SortKeyFieldIDs[1] != apiRowKeyFieldID {
		return false
	}
	return slices.ContainsFunc(table.Fields, func(f engine.Field) bool {
		return f.ID == table.SortKeyFieldIDs[0] && f.ColumnName == ep.Pagination.Key && (f.Type == "integer" || f.Type == "decimal" || f.Type == "string")
	})
}

// Validate every authorized record, keeping only stable keys and the organization
// for the cross-page uniqueness check. This also handles a source that has grown
// beyond the size of an interactive preview since its initial registration.
func (s *Server) validateAPIResult(ctx context.Context, table engine.Table, orgs []string, settings apiconnection.Config, credentials apiconnection.Credentials, endpoint apiconnection.ResultEndpoint) error {
	err := s.checkAPIResultRows(ctx, table, orgs, settings, credentials, endpoint)
	var ruleError *engine.Error
	if errors.As(err, &ruleError) {
		return err
	}
	return resultSourceError(ctx, err)
}

// checkAPIResultRows is validateAPIResult before source errors are mapped to
// problems, so a caller can still inspect the row mismatch that failed.
func (s *Server) checkAPIResultRows(ctx context.Context, table engine.Table, orgs []string, settings apiconnection.Config, credentials apiconnection.Credentials, endpoint apiconnection.ResultEndpoint) error {
	table = apiResultReadTable(table)
	read := func(yield func(engine.RawRow) error) error {
		return s.scanAPIResult(ctx, table, orgs, settings, credentials, endpoint, true, func(row engine.RawRow) error {
			keys := make(engine.RawRow, len(table.SortKeyFieldIDs)+1)
			for _, id := range table.SortKeyFieldIDs {
				keys[id] = row[id]
			}
			if id := table.OrganizationFieldID; id != "" {
				keys[id] = row[id]
			}
			return yield(keys)
		})
	}
	return engine.WalkSourceRows(ctx, table, orgs, apiAlreadyOrdered(table, endpoint), read, func(engine.RawRow) error { return nil })
}

func (s *Server) fetchAPIResult(ctx context.Context, table engine.Table, orgs []string, settings apiconnection.Config, credentials apiconnection.Credentials, endpoint apiconnection.ResultEndpoint) ([]engine.RawRow, error) {
	table = apiResultReadTable(table)
	rows := []engine.RawRow{}
	seen := map[string]bool{}
	authorized := 0
	err := s.scanAPIResult(ctx, table, orgs, settings, credentials, endpoint, false, func(row engine.RawRow) error {
		authorized++
		key := make([]any, 0, len(table.SortKeyFieldIDs))
		for _, id := range table.SortKeyFieldIDs {
			key = append(key, row[id])
		}
		identity := fingerprint(key)
		if !table.NonUniqueSortKey && seen[identity] {
			return &apiDuplicateKey{row: authorized}
		}
		seen[identity] = true
		rows = append(rows, row)
		return nil
	})
	return rows, resultSourceError(ctx, err)
}

// apiDuplicateKey reports a data-level identity problem that the generic
// response-invalid message left indistinguishable from a mapping mistake.
type apiDuplicateKey struct {
	row int
}

func (e *apiDuplicateKey) Error() string {
	return fmt.Sprintf("接口第 %d 条授权记录的排序键与前面的记录重复，请核对登记的稳定排序键", e.row)
}
func (e *apiDuplicateKey) Unwrap() error { return apiconnection.ErrResponseInvalid }

func (s *Server) scanAPIResult(ctx context.Context, table engine.Table, orgs []string, settings apiconnection.Config, credentials apiconnection.Credentials, endpoint apiconnection.ResultEndpoint, complete bool, visit func(engine.RawRow) error) error {
	var orgColumn string
	for _, field := range table.Fields {
		if field.ID == table.OrganizationFieldID {
			orgColumn = field.ColumnName
			break
		}
	}
	if table.OrganizationFieldID != "" && orgColumn == "" {
		return apiconnection.ErrResponseInvalid
	}
	reader := s.apiTester.ReadResult
	if complete {
		reader = s.apiTester.ScanResult
	}
	hasRowKey := slices.ContainsFunc(table.Fields, func(field engine.Field) bool { return field.ID == apiRowKeyFieldID })
	authorizedRows := 0
	return reader(ctx, settings, credentials, endpoint, func(record map[string]json.RawMessage) error {
		if orgColumn != "" {
			var org string
			raw := bytes.TrimSpace(record[orgColumn])
			if len(raw) == 0 || raw[0] != '"' || json.Unmarshal(raw, &org) != nil {
				// A record without an organization value belongs to no authorized
				// scope, so it is skipped instead of failing the read.
				return nil
			}
			if !slices.Contains(orgs, org) {
				return nil
			}
		}
		authorizedRows++
		endpoint.Presence.Observe(record)
		row := make(engine.RawRow, len(table.Fields))
		for _, field := range table.Fields {
			raw := record[field.ColumnName]
			// 登记为可空的列允许上游省略键：树形接口常在根节点省略 _parentId，缺键与 null
			// 一样按空值参与计算。只有非空列缺键才说明登记结构或字段映射有误。
			if endpoint.Budget != nil && endpoint.Budget.RequiredFields[field.ID] && !field.Nullable && len(raw) == 0 {
				return &apiRowMismatch{row: authorizedRows, reason: "缺少计算所需字段", column: field.ColumnName}
			}
			value, valid := apiFieldValue(raw, field)
			if !valid {
				// Describe the defect without disclosing an unprojected column or value.
				return &apiRowMismatch{row: authorizedRows, reason: "字段值与登记类型不符", column: field.ColumnName}
			}
			row[field.ID] = value
		}
		if hasRowKey {
			row[apiRowKeyFieldID] = apiRowIdentity(table, row)
		}
		return visit(row)
	})
}

// trackFilterFields 选出过滤用到的可空列。非空列缺键已逐行报错，平台行标识也不来自上游，均无需跟踪。
// filters 中不属于此物理表的编号（如加工输出列）会被忽略。
func trackFilterFields(table engine.Table, filters []string) *apiconnection.FieldPresence {
	var columns []string
	for _, field := range table.Fields {
		if field.Nullable && field.ID != apiRowKeyFieldID && slices.Contains(filters, field.ID) {
			columns = append(columns, field.ColumnName)
		}
	}
	return apiconnection.TrackFields(columns)
}

// absentFilterColumn 在整次读取成功后判断过滤列是否从未返回。
func absentFilterColumn(presence *apiconnection.FieldPresence) error {
	if column, rows := presence.Absent(); column != "" {
		return &apiColumnAbsent{column: column, rows: rows}
	}
	return nil
}

// apiColumnAbsent 表示过滤列在全部授权记录中都没有返回。列名只供 namedMismatch 在核对权限后展示。
type apiColumnAbsent struct {
	column string
	rows   int
}

// Error 不含列名，可安全展示给任何调用方；Unwrap 沿用响应与登记不符的分类。
func (e *apiColumnAbsent) Error() string {
	return fmt.Sprintf("过滤所用的字段在接口返回的 %d 条授权记录中都不存在，请核对接口字段与登记结构", e.rows)
}
func (e *apiColumnAbsent) Unwrap() error { return apiconnection.ErrResponseInvalid }

// apiRowMismatch identifies the failing authorized position without copying source data.
type apiRowMismatch struct {
	row    int
	reason string
	// column names the failing field for administrators changing field types;
	// it is never part of Error, which other callers may show to any user.
	column string
}

// Error supplies a stable diagnostic while Unwrap preserves connector error matching.
func (e *apiRowMismatch) Error() string {
	return fmt.Sprintf("接口第 %d 条授权记录%s，请核对接口字段与登记结构", e.row, e.reason)
}
func (e *apiRowMismatch) Unwrap() error { return apiconnection.ErrResponseInvalid }

func apiFieldValue(raw json.RawMessage, field engine.Field) (any, bool) {
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		// Registered fields are never required: a missing or null value reads as
		// null, whatever the source declared about nullability.
		return nil, true
	}
	var value any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		return nil, false
	}
	switch field.Type {
	case "integer":
		return normalizeSearchInteger(value)
	case "decimal":
		if number, ok := value.(json.Number); ok {
			decimal, valid := apiJSONDecimal(number)
			if !valid {
				return nil, false
			}
			value = decimal
		}
	case "boolean":
		return parseSearchBoolean(value)
	case "timestamp":
		if instant, ok := parseSearchInstant(value); ok {
			return instant, true
		}
		if text, ok := value.(string); ok {
			return engine.ParseLocalTimestamp(text, "")
		}
		return nil, false
	}
	return normalizeUnitParameterValue(field.Type, value)
}

// JSON's exponent form must reach the rule engine as exact decimal text.
func apiJSONDecimal(number json.Number) (string, bool) {
	text := number.String()
	mantissa, exponent, scientific := strings.Cut(strings.ToLower(text), "e")
	if !scientific {
		return text, true
	}
	shift, err := strconv.Atoi(exponent)
	if err != nil || shift < -1000 || shift > 1000 {
		return "", false
	}
	sign := ""
	if strings.HasPrefix(mantissa, "-") {
		sign, mantissa = "-", mantissa[1:]
	}
	whole, fraction, _ := strings.Cut(mantissa, ".")
	digits, point := whole+fraction, len(whole)+shift
	switch {
	case point <= 0:
		return sign + "0." + strings.Repeat("0", -point) + digits, true
	case point >= len(digits):
		return sign + digits + strings.Repeat("0", point-len(digits)), true
	default:
		return sign + digits[:point] + "." + digits[point:], true
	}
}
