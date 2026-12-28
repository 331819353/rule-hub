package platform

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"rulehub/internal/dbconnection"
	"rulehub/internal/engine"
)

// sqlDescribeTimeout 限制解析语句结构的等待时间。保存时持有工作区写锁，不能长时间等待数据库。
const sqlDescribeTimeout = 15 * time.Second

// sqlDefinition 是 SQL 数据集的来源、语句与参数定义。输出字段沿用数据集通用的 Fields。
type sqlDefinition struct {
	SourceID   string         `json:"sourceId"`
	Text       string         `json:"text"`
	Parameters []sqlParameter `json:"parameters"`
	// Filters 是独立定义的过滤参数，执行时套在语句外层，不改写 Text。
	Filters []dbconnection.SQLFilter `json:"filters,omitempty"`
	// statement 是套用过滤参数后实际执行的语句，由 compile 生成，不保存在定义中。
	statement string
}

// sqlParameter 定义语句中的一个 :参数名。关联统一参数后由分析主题对外提供取值，
// 未关联时只在数据集内部使用，必须设置默认值。
type sqlParameter struct {
	Name        string          `json:"name"`
	Label       string          `json:"label,omitempty"`
	Type        string          `json:"type"`
	Shape       string          `json:"shape,omitempty"`
	Default     json.RawMessage `json:"default,omitempty"`
	ParameterID string          `json:"parameterId,omitempty"`
	// AssetDefault 是保存时统一参数的默认值，由服务端写入。之后修改参数库不影响已保存的修订。
	AssetDefault json.RawMessage `json:"assetDefault,omitempty"`
	// Optional 由服务端按语句判定：参数只出现在 [[AND …]] 可选条件中，不传且没有默认值时不筛选。
	Optional bool `json:"optional,omitempty"`
}

// chainParam 转为算子链使用的参数引用，校验、默认值与对外契约沿用同一套逻辑。
func (p sqlParameter) chainParam() *engine.ChainParam {
	return &engine.ChainParam{Name: p.Name, Type: p.Type, Shape: p.Shape, ID: p.ParameterID, Default: p.Default, AssetDefault: p.AssetDefault, Optional: p.Optional}
}

// skipped 判断可选参数本次是否不参与筛选：没有取值也没有默认值，或明确传入空文本、空清单。
func skipped(p *engine.ChainParam, values map[string]any) bool {
	if !p.Optional {
		return false
	}
	raw, given := values[p.Name]
	if !given {
		return len(p.Default) == 0 && len(p.AssetDefault) == 0
	}
	switch v := raw.(type) {
	case nil:
		return true
	case string:
		return strings.TrimSpace(v) == ""
	case []any:
		return len(v) == 0
	case []string:
		return len(v) == 0
	}
	return false
}

// uses 列出语句引用的参数，供血缘、必填检查和对外契约统一收集。
func (d *sqlDefinition) uses(dataset string) []engine.ParameterUse {
	if d == nil {
		return nil
	}
	out := make([]engine.ParameterUse, len(d.Parameters))
	for i, p := range d.Parameters {
		out[i] = engine.ParameterUse{Param: p.chainParam(), Dataset: dataset, Method: "sql"}
	}
	return out
}

// arguments 按声明标准化取值并转为绑定参数。sample 为真时用类型样例补足缺值，只用于识别输出结构。
func (d *sqlDefinition) arguments(values map[string]any, sample bool) (map[string]any, error) {
	x := &chainExecution{values: values}
	out := map[string]any{}
	for _, item := range d.Parameters {
		p := item.chainParam()
		if skipped(p, values) {
			if !sample {
				continue
			}
			// 识别结构时补上样例，让数据库一并核对可选条件的写法。
			values = maps.Clone(values)
			delete(values, p.Name)
			p.Optional = false
			x.values = values
		}
		if _, given := values[p.Name]; sample && !given && chainRequired(p) {
			var raw any = sampleParam(p)
			if p.Shape == "list" {
				raw = []any{raw}
			}
			p.Default, _ = json.Marshal(raw)
		}
		v, err := x.get(p)
		if err != nil {
			return nil, err
		}
		members := inputMembers(v)
		if p.Type == "decimal" {
			for i := range members {
				members[i] = fmt.Sprint(members[i])
			}
		}
		out[p.Name] = dbconnection.SQLValue{Type: p.Type, List: p.Shape == "list", Values: members}
	}
	return out, nil
}

// bindSQLRelation 将本次参数附到登记的副本，目录中的定义保持不变。登记表原样返回。
func bindSQLRelation(relation dbconnection.ResultTable, values map[string]any) dbconnection.ResultTable {
	if relation.Query == nil {
		return relation
	}
	query := dbconnection.SQLQuery{Text: relation.Query.Text, Params: map[string]dbconnection.SQLValue{}}
	for name, v := range values {
		if value, ok := v.(dbconnection.SQLValue); ok {
			query.Params[name] = value
		}
	}
	relation.Query = &query
	return relation
}

// assetUses 沿血缘收集加工链与 SQL 语句引用的参数。一份依赖即使被多分支引用也只收集一次。
func (t *tenantState) assetUses(ids ...string) []engine.ParameterUse {
	var uses []engine.ParameterUse
	for _, m := range t.assetFlows(ids...) {
		uses = append(uses, m.ParameterUses()...)
	}
	return append(uses, t.sqlUses(ids...)...)
}

// sqlUses 只收集血缘中 SQL 语句引用的参数。
func (t *tenantState) sqlUses(ids ...string) []engine.ParameterUse {
	lineage := map[string]bool{}
	for _, id := range ids {
		t.markAssetLineage(lineage, id)
	}
	var uses []engine.ParameterUse
	for _, id := range slices.Sorted(maps.Keys(lineage)) {
		if a := t.Datasets[id]; a != nil {
			uses = append(uses, a.SQL.uses(id)...)
		}
	}
	return uses
}

// checkSQLParams 在读取数据前核对语句参数，返回不含实参值的绑定说明。
func (t *tenantState) checkSQLParams(values map[string]any, ids ...string) ([]body, error) {
	x := &chainExecution{values: values}
	var report []body
	for _, u := range t.sqlUses(ids...) {
		if skipped(u.Param, values) {
			report = append(report, body{"name": u.Param.Name, "type": u.Param.Type, "method": u.Method, "dataset": u.Dataset, "path": "", "defaulted": false, "skipped": true, "required": false})
			continue
		}
		if _, err := x.get(u.Param); err != nil {
			return nil, err
		}
		_, explicit := values[u.Param.Name]
		report = append(report, body{"name": u.Param.Name, "type": u.Param.Type, "method": u.Method, "dataset": u.Dataset, "path": "", "defaulted": !explicit, "required": chainRequired(u.Param)})
	}
	return report, nil
}

// sqlSource 核对来源：只有数据源负责人可以编写语句，且只支持已启用的数据库连接。
func (rq *request) sqlSource(id string) (sourceRegistration, error) {
	source, ok := rq.tenant.Sources[id]
	if !ok || !rq.canManageSource(source) {
		return source, issue(403, "FORBIDDEN", "请选择自己负责的数据库数据源，只有数据源负责人可以编写 SQL", "/sql/sourceId")
	}
	if source.Connection == nil {
		return source, invalid("SQL 数据集只支持数据库数据源", "/sql/sourceId")
	}
	if source.Disabled {
		return source, issue(409, "CONFIGURATION_UNAVAILABLE", "数据源已停用", "/sql/sourceId")
	}
	return source, nil
}

// sqlProblem 把语句问题定位到编辑框，其余错误沿用来源读取的说明。
func sqlProblem(ctx context.Context, err error) error {
	var visible *dbconnection.SQLError
	if errors.As(err, &visible) {
		return invalid(visible.Message, "/sql/text")
	}
	return resultSourceError(ctx, err)
}

// parseSQLDefinition 在连接数据库前检查语句，返回按出现顺序排列的参数名。
func parseSQLDefinition(source sourceRegistration, text string) (*dbconnection.SQLText, error) {
	parsed, err := dbconnection.ParseSQL(source.Connection.ConnectorType, text)
	if err != nil {
		return nil, sqlProblem(context.Background(), err)
	}
	return parsed, nil
}

// compile 检查原语句并套用过滤参数。plain 是原语句，full 是实际执行的语句，参数以后者为准。
func (d *sqlDefinition) compile(source sourceRegistration) (plain, full *dbconnection.SQLText, err error) {
	if plain, err = parseSQLDefinition(source, d.Text); err != nil {
		return nil, nil, err
	}
	if d.statement, err = dbconnection.FilteredSQL(source.Connection.ConnectorType, d.Text, d.Filters); err != nil {
		return nil, nil, sqlProblem(context.Background(), err)
	}
	full, err = parseSQLDefinition(source, d.statement)
	return plain, full, err
}

// filterProblem 在执行失败时确认过滤参数使用的字段是否仍在原语句的输出中，给出比数据库报错更明确的说明。
func (s *Server) filterProblem(rq *request, def *sqlDefinition, values map[string]any, cause error) error {
	if len(def.Filters) == 0 || asProblem(cause).Field != "/sql/text" {
		return cause
	}
	plain := *def
	plain.statement = def.Text
	described, err := s.describeSQL(rq, &plain, values)
	if err != nil {
		return err
	}
	for _, f := range def.Filters {
		for _, name := range f.Columns {
			if !slices.ContainsFunc(described.Columns, func(c dbconnection.ResultColumn) bool { return c.Name == name }) {
				return invalid("过滤参数 "+f.Name+" 使用的字段“"+name+"”已不在语句输出中，请修改或移除该过滤参数", "/sql/text")
			}
		}
	}
	return cause
}

// canLinkParameter 判断当前账号能否在语句中使用统一参数。
// 自己负责的数据集已经关联的参数可以继续使用，他人移交或代为关联后仍能修订。
func (rq *request) canLinkParameter(p parameterAsset) bool {
	if !rq.ownerMode || rq.admin() || rq.owns(p.OwnerID) {
		return true
	}
	for _, a := range rq.tenant.Datasets {
		if a.SQL != nil && rq.owns(a.Owner) && slices.ContainsFunc(a.SQL.Parameters, func(v sqlParameter) bool { return v.ParameterID == p.ID }) {
			return true
		}
	}
	return false
}

// matchParameter 查找当前账号可用的同名统一参数。区间参数无法对应语句中的一个位置，不参与匹配。
func (rq *request) matchParameter(name string) (parameterAsset, bool) {
	for _, p := range rq.tenant.ParameterAssets {
		if p.Code == name && p.Shape != "range" && rq.canLinkParameter(p) {
			return p, true
		}
	}
	return parameterAsset{}, false
}

// sealSQLParameters 按语句中的参数逐项核对定义并返回可保存的副本。
// trial 是预览时的试算值，已提供试算值的参数允许暂不设置默认值。
func (rq *request) sealSQLParameters(names []string, defined []sqlParameter, trial map[string]any) ([]sqlParameter, error) {
	out := make([]sqlParameter, 0, len(names))
	for _, name := range names {
		index := slices.IndexFunc(defined, func(p sqlParameter) bool { return p.Name == name })
		if index < 0 {
			return nil, invalid("语句中的参数 "+name+" 尚未定义，请重新解析", "/sql/parameters")
		}
		p := defined[index]
		p.Label, p.AssetDefault = strings.TrimSpace(p.Label), nil
		if len([]rune(p.Label)) > 200 {
			return nil, invalid("参数 "+name+" 的说明不能超过 200 个字符", "/sql/parameters")
		}
		if !slices.Contains([]string{"string", "integer", "decimal", "date", "timestamp", "boolean"}, p.Type) || p.Shape != "" && p.Shape != "list" {
			return nil, invalid("参数 "+name+" 须选择有效类型，并设为单值或清单", "/sql/parameters")
		}
		if p.ParameterID != "" {
			asset, ok := rq.tenant.ParameterAssets[p.ParameterID]
			if !ok || !rq.canLinkParameter(asset) {
				return nil, invalid("参数 "+name+" 关联的统一参数不存在或无权使用", "/sql/parameters")
			}
			if asset.Code != name || asset.Type != p.Type || asset.Shape != p.Shape {
				return nil, invalid("参数 "+name+" 与统一参数的编码、类型或取值形式不一致", "/sql/parameters")
			}
			p.Default, p.AssetDefault = nil, asset.Default
			out = append(out, p)
			continue
		}
		if _, exists := rq.matchParameter(name); exists && trial == nil {
			return nil, invalid("已有同名统一参数 "+name+"，请关联该参数，或在语句中改用其他参数名", "/sql/parameters")
		}
		if len(p.Default) == 0 || string(p.Default) == "null" {
			p.Default = nil
			if _, given := trial[name]; !given && !p.Optional {
				return nil, invalid("参数 "+name+" 未关联统一参数，请设置默认值", "/sql/parameters")
			}
			out = append(out, p)
			continue
		}
		raw, err := decodeChainValue(p.Default)
		if err == nil {
			raw, err = canonicalParam(&engine.ChainParam{Name: name, Type: p.Type, Shape: p.Shape}, raw)
		}
		if err != nil {
			return nil, invalid("参数 "+name+" 的默认值与类型不匹配", "/sql/parameters")
		}
		p.Default, _ = json.Marshal(raw)
		out = append(out, p)
	}
	return out, nil
}

// markOptional 按语句重新判定各参数是否可选，不采用调用方提交的标记。
func markOptional(parsed *dbconnection.SQLText, parameters []sqlParameter) []sqlParameter {
	out := slices.Clone(parameters)
	for i := range out {
		out[i].Optional = parsed.OptionalParameter(out[i].Name)
	}
	return out
}

// describeSQL 执行一次不返回数据的查询，取得输出列。只在来源权限和参数定义已核对后调用。
func (s *Server) describeSQL(rq *request, def *sqlDefinition, values map[string]any) (dbconnection.ResultTable, error) {
	target, password, err := s.localResultCredentials(rq, def.SourceID)
	if err != nil {
		return dbconnection.ResultTable{}, err
	}
	arguments, err := def.arguments(values, true)
	if err != nil {
		return dbconnection.ResultTable{}, err
	}
	bound := bindSQLRelation(dbconnection.ResultTable{Query: &dbconnection.SQLQuery{Text: cmp.Or(def.statement, def.Text)}}, arguments)
	// 只延长响应写入时限。预览和保存在识别结构后还要继续使用请求上下文，不能在这里替换或取消它。
	_ = http.NewResponseController(rq.w).SetWriteDeadline(time.Now().Add(sqlDescribeTimeout + time.Minute))
	ctx, stop := context.WithTimeout(rq.r.Context(), sqlDescribeTimeout)
	defer stop()
	result, err := target.DescribeSQL(ctx, password, *bound.Query)
	if err != nil {
		return result, sqlProblem(ctx, err)
	}
	return result, nil
}

// sqlMetadata 为输出列生成字段。字段标识由来源和列名推算，同一列在各次修订中标识不变，下游绑定得以沿用。
func sqlMetadata(sourceID, name string, described dbconnection.ResultTable) engine.Table {
	table := engine.Table{ID: "tbl_sql_" + randomToken()[:16], SourceID: sourceID, Name: name, Kind: "table", MetadataRevision: 1, NonUniqueSortKey: true}
	ids, used := map[string]string{}, map[string]bool{"__rowKey": true}
	for _, c := range described.Columns {
		ids[c.Name] = "fld_sql_" + fingerprint([]string{sourceID, c.Name})[:16]
		table.Fields = append(table.Fields, engine.Field{ID: ids[c.Name], Alias: draftIdentifier(c.Name, 80, used), ColumnName: c.Name, Type: c.Type, Nullable: true})
	}
	for _, key := range described.SortKey {
		table.SortKeyFieldIDs = append(table.SortKeyFieldIDs, ids[key])
	}
	return table
}

// prepareSQLAsset 为本次修订建立私有的取数登记，再按普通数据集生成定义。
// 登记不出现在来源的表清单中，预览、定制、加工与分析单元沿用同一条读取路径。失败时不留下登记。
func (s *Server) prepareSQLAsset(rq *request, spec assetSpec, previous string, previewParams map[string]any) (*businessAsset, error) {
	if spec.SQL == nil {
		return nil, invalid("请填写 SQL 语句", "/sql/text")
	}
	source, err := rq.sqlSource(spec.SQL.SourceID)
	if err != nil {
		return nil, err
	}
	def := *spec.SQL
	def.Text = strings.TrimSpace(def.Text)
	_, parsed, err := def.compile(source)
	if err != nil {
		return nil, err
	}
	def.Parameters = markOptional(parsed, def.Parameters)
	if def.Parameters, err = rq.sealSQLParameters(parsed.Parameters(), def.Parameters, previewParams); err != nil {
		return nil, err
	}
	described, err := s.describeSQL(rq, &def, previewParams)
	if err != nil {
		return nil, s.filterProblem(rq, &def, previewParams, err)
	}
	// 登记只保存语句，本次试算值不能进入目录。
	described.Query = &dbconnection.SQLQuery{Text: def.statement}
	table := sqlMetadata(def.SourceID, spec.Name, described)
	for _, f := range spec.Fields {
		if !slices.ContainsFunc(table.Fields, func(v engine.Field) bool { return v.ID == f.ID }) {
			return nil, invalid("输出字段“"+f.Name+"”已不在语句结果中，请重新解析", "/fields")
		}
	}
	t := rq.tenant
	if t.ResultRegistrations == nil {
		t.ResultRegistrations = map[string]resultRegistration{}
	}
	t.ResultRegistrations[table.ID] = resultRegistration{Table: table, Relation: described, RegisteredAt: time.Now().UTC()}
	if old := t.Datasets[previous]; old != nil {
		t.copyTableGrants(old.Parent, table.ID)
	}
	spec.SQL, spec.Parent = &def, table.ID
	a, err := s.buildBusinessAsset(rq, spec, previous, previewParams)
	if err != nil {
		t.dropRegistration(table.ID)
		return nil, err
	}
	a.Chain = def.Text
	return a, nil
}

// copyTableGrants 让新修订沿用上一修订的授权与撤销记录，避免改写语句后被收回的数据重新可见。
func (t *tenantState) copyTableGrants(from, to string) {
	for _, grants := range t.MemberGrants {
		if g, ok := grants[from]; ok {
			grants[to] = g
		}
	}
	for _, caller := range t.Callers {
		if g, ok := caller.Data[from]; ok {
			caller.Data[to] = g
		}
	}
}

// dropRegistration 移除取数登记及其授权。
func (t *tenantState) dropRegistration(id string) {
	for _, grants := range t.MemberGrants {
		delete(grants, id)
	}
	for _, caller := range t.Callers {
		delete(caller.Data, id)
	}
	delete(t.ResultRegistrations, id)
}

// discardAsset 删除一份数据集修订。SQL 数据集独占自己的取数登记，须一并移除。
func (t *tenantState) discardAsset(id string) {
	if a := t.Datasets[id]; a != nil && a.SQL != nil {
		t.dropRegistration(a.Parent)
	}
	delete(t.Datasets, id)
}

// sqlIdentity 为新建的 SQL 数据集分配编码与默认名称，以语句读取的第一张表命名。
func (t *tenantState) sqlIdentity(parsed *dbconnection.SQLText) (code, name string) {
	names, codes := map[string]bool{}, map[string]bool{}
	for _, a := range t.Datasets {
		names[a.Name], codes[a.Code] = true, true
	}
	stem, title := "sql_query", "SQL 查询"
	if tables := parsed.Tables(); len(tables) > 0 {
		if v := strings.Trim(datasetCodeSeparators.ReplaceAllString(strings.ToLower(tables[0]), "_"), "_"); v != "" {
			stem = "sql_" + v
		}
		title = tables[0] + " 查询"
	}
	return draftIdentifier(stem, 64, codes), draftIdentifier(title, 40, names)
}

// completeSQLSpec 在新建时补齐未填写的编码与名称。
func (rq *request) completeSQLSpec(spec *assetSpec) error {
	if spec.SQL == nil {
		return invalid("请填写 SQL 语句", "/sql/text")
	}
	source, err := rq.sqlSource(spec.SQL.SourceID)
	if err != nil {
		return err
	}
	parsed, err := parseSQLDefinition(source, spec.SQL.Text)
	if err != nil {
		return err
	}
	code, name := rq.tenant.sqlIdentity(parsed)
	spec.Code = code
	if strings.TrimSpace(spec.Name) == "" {
		spec.Name = name
	}
	return nil
}

// sqlDraftField 比保存的字段多出列名与类型，供作者核对语句的输出。
type sqlDraftField struct {
	assetField
	ColumnName string `json:"columnName"`
	Type       string `json:"type"`
}

// sqlDraftParameter 附带同名统一参数的信息，页面据此说明参数来自哪里。
type sqlDraftParameter struct {
	sqlParameter
	Matched bool `json:"matched,omitempty"`
}

// sqlDraft 解析语句中的参数和输出列，不保存任何内容。
// 语句能够解析但数据库拒绝执行时，仍返回参数清单并附上原因，作者可先改正参数类型再重试。
func (s *Server) sqlDraft(rq *request) (any, int, error) {
	if rq.r.Method != http.MethodPost {
		return nil, 0, missing()
	}
	if err := sourceWritePermission(rq); err != nil {
		return nil, 0, err
	}
	var def sqlDefinition
	if err := rq.decode(&def); err != nil {
		return nil, 0, err
	}
	source, err := rq.sqlSource(def.SourceID)
	if err != nil {
		return nil, 0, err
	}
	def.Text = strings.TrimSpace(def.Text)
	plain, parsed, err := def.compile(source)
	if err != nil {
		return nil, 0, err
	}
	parameters := []sqlDraftParameter{}
	for _, name := range parsed.Parameters() {
		p := sqlDraftParameter{sqlParameter: sqlParameter{Name: name, Type: guessParameterType(name)}}
		if parsed.ListParameter(name) {
			p.Shape = "list"
		}
		if i := slices.IndexFunc(def.Parameters, func(v sqlParameter) bool { return v.Name == name }); i >= 0 {
			p.sqlParameter = def.Parameters[i]
		}
		p.Optional = parsed.OptionalParameter(name)
		// 同名统一参数自动关联，类型与取值形式以参数库为准。
		if asset, ok := rq.matchParameter(name); ok {
			p.Matched, p.ParameterID, p.Label = true, asset.ID, asset.Name
			p.Type, p.Shape, p.Default, p.AssetDefault = asset.Type, asset.Shape, nil, asset.Default
		} else {
			p.ParameterID, p.AssetDefault = "", nil
		}
		parameters = append(parameters, p)
	}
	code, name := rq.tenant.sqlIdentity(plain)
	sourceName := strings.TrimSpace(source.Name)
	reply := body{"parameters": parameters, "fields": []sqlDraftField{}, "code": code, "name": name, "category": draftCategory(name, sourceName),
		"tags": "SQL 数据集 " + strings.ToUpper(source.Connection.ConnectorType)}
	def.Parameters = nil
	for _, p := range parameters {
		// 默认值尚未填好时用类型样例识别结构，不因此中断解析。
		item := p.sqlParameter
		if raw, e := decodeChainValue(item.Default); e == nil {
			if _, e = canonicalParam(item.chainParam(), raw); e != nil {
				item.Default = nil
			}
		} else {
			item.Default = nil
		}
		def.Parameters = append(def.Parameters, item)
	}
	described, err := s.describeSQL(rq, &def, nil)
	if err != nil {
		err = s.filterProblem(rq, &def, nil, err)
		if p := asProblem(err); p.Field == "/sql/text" || strings.HasPrefix(p.Field, "params.") {
			reply["error"] = p.Message
			return reply, http.StatusOK, nil
		}
		return nil, 0, err
	}
	metadata := sqlMetadata(def.SourceID, name, described)
	reply["fields"] = sqlDraftFields(metadata.Fields, name, s.sqlComments(rq, &def, metadata.Fields))
	return reply, http.StatusOK, nil
}

// sqlDraftFields 为输出列填写业务名称、单位与说明。语句中已写成中文的列名照用，其余优先采用来源列的注释，
// 没有可用注释时保留列名。名称在同一数据集内不重复。
func sqlDraftFields(columns []engine.Field, title string, comments map[string]string) []sqlDraftField {
	fields := make([]sqlDraftField, len(columns))
	used := map[string]bool{"__rowKey": true}
	names := make([]chartName, len(columns))
	for i, f := range columns {
		if comment := comments[f.ColumnName]; !hasHan(f.ColumnName) {
			names[i], _ = commentName(comment)
		}
		if names[i].Name == "" {
			used[f.Alias] = true
		}
	}
	for i, f := range columns {
		comment := comments[f.ColumnName]
		item := assetField{ID: f.ID, Name: f.Alias}
		if names[i].Name != "" {
			item.Name = draftIdentifier(names[i].Name, 80, used)
		}
		if f.Type == "integer" || f.Type == "decimal" {
			item.Unit = names[i].Unit
		}
		item.Unit = cmp.Or(item.Unit, draftFieldUnit(f, title, comment))
		// 注释比名称多出的口径说明保留在说明中。
		if comment != "" && comment != names[i].Name {
			item.Description = string([]rune(comment)[:min(len([]rune(comment)), 200)])
		}
		fields[i] = sqlDraftField{assetField: item, ColumnName: f.ColumnName, Type: f.Type}
	}
	return fields
}

// sqlComments 读取输出列来源的注释。注释只用于预填名称，读取失败时沿用列名，不影响解析结果。
func (s *Server) sqlComments(rq *request, def *sqlDefinition, columns []engine.Field) map[string]string {
	target, password, err := s.localResultCredentials(rq, def.SourceID)
	if err == nil {
		ctx, cancel := context.WithTimeout(rq.r.Context(), commentBudget)
		defer cancel()
		outputs := make([]string, len(columns))
		for i, f := range columns {
			outputs[i] = f.ColumnName
		}
		var comments map[string]string
		if comments, err = target.SQLColumnComments(ctx, password, def.Text, outputs); err == nil {
			return comments
		}
	}
	slog.Warn("sql column comments unavailable", "request_id", rq.id, "source", def.SourceID, "error", err)
	return nil
}

// guessParameterType 只按常见命名给出初始类型，作者可以修改。
func guessParameterType(name string) string {
	name = strings.ToLower(name)
	switch {
	case strings.HasSuffix(name, "date"), strings.HasSuffix(name, "_day"), name == "day":
		return "date"
	case strings.HasSuffix(name, "time"), strings.HasSuffix(name, "_at"):
		return "timestamp"
	case strings.HasSuffix(name, "limit"), strings.HasSuffix(name, "count"), strings.HasSuffix(name, "year"):
		return "integer"
	}
	return "string"
}
