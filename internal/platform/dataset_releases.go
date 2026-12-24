package platform

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"rulehub/internal/apiconnection"
	"rulehub/internal/engine"
)

// 数据集单独对外：发行版锁定数据集的一次修订，并记下公开哪些字段、哪些字段可用来筛选。
// 调用时按参数读取，只返回公开字段；完整结果存入执行记录，翻页读取同一份结果。

const (
	// datasetServiceRows 与 datasetServiceBytes 是一次调用最多返回的行数与字节数，超出时要求缩小范围，不返回截断的数据。
	datasetServiceRows  = 100000
	datasetServiceBytes = 64 << 20
	// datasetFilterMembers 是一个字段一次最多匹配的取值数。
	datasetFilterMembers = 1000
	// datasetResultID 是数据集接口唯一的数据集合编号。
	datasetResultID = "data"
	// filterShape 表示参数按字段筛选，可传单个值、数组或区间。
	filterShape = "filter"
)

// datasetSelection 是发布时选择的公开字段与可筛选字段，值为字段标识。
type datasetSelection struct {
	Fields  []string `json:"publicFieldIds"`
	Filters []string `json:"filterFieldIds"`
}

// datasetRelease 是发行版中的数据集内容。
type datasetRelease struct {
	TableID string `json:"tableId"`
	datasetSelection
	// Inputs 是发布时可传的接口入参路径，锁定后接口与文档使用同一份。加工与 SQL 数据集没有接口入参。
	Inputs []string `json:"inputs,omitempty"`
	// Required 是必须由调用方传入的接口入参：来源与数据集都没有给出固定值。
	Required []string `json:"requiredInputs,omitempty"`
}

// datasetFieldOption 是一个可公开的字段及其默认选择。
type datasetFieldOption struct {
	ID         string `json:"id"`
	Field      string `json:"field"`
	Name       string `json:"name"`
	Type       string `json:"type"`
	Public     bool   `json:"public"`
	Filterable bool   `json:"filterable"`
	// CanFilter 为假表示该字段不能用来筛选，如多值字段，或与数据集参数同名。
	CanFilter bool `json:"canFilter"`
}

// datasetContract 是发布前供核对的字段与参数。
type datasetContract struct {
	Fields     []datasetFieldOption `json:"fields"`
	Parameters []body               `json:"parameters"`

	inputs, required []string
}

// subjectRequest 处理主题、单元或数据集的发行版与接口文档，parts 从动作名称开始。
func (s *Server) subjectRequest(rq *request, key string, parts []string) (any, int, error) {
	o := rq.tenant.subject(key)
	if rq.objectAccess(o) == "" {
		return nil, 0, missing()
	}
	switch {
	case parts[0] == "api-document" && len(parts) == 1:
		return s.manageTopicAPIDoc(rq, o)
	case parts[0] == "releases":
		return s.topicReleases(rq, o, parts[1:])
	}
	return nil, 0, missing()
}

// fieldName 是字段在接口中的名称，与读取结果的列名一致。
func fieldName(f engine.Field) string { return cmp.Or(f.Alias, f.ID) }

// fieldLabel 是字段的业务名称，数据集没有填写时使用接口名称。
func (a *businessAsset) fieldLabel(f engine.Field) string {
	for _, item := range a.Fields {
		if item.ID == f.ID && item.Name != "" {
			return item.Name
		}
	}
	return fieldName(f)
}

// datasetInputs 为接口入参取对外名称，值为来源路径。与数据集参数同名时使用完整路径。
func datasetInputs(paths []string, declared map[string]previewParameter) map[string]string {
	out := map[string]string{}
	for _, path := range paths {
		name := inputLabel(path)
		if _, taken := declared[name]; taken {
			name = path
		}
		out[name] = path
	}
	return out
}

// declaredDescription 取参数的中文名称与说明，依次来自 SQL 数据集的参数与统一参数。
func (t *tenantState) declaredDescription(tableID, name string) (label, description string) {
	for _, use := range t.assetUses(tableID) {
		if use.Param.Name == name && use.Param.ID != "" {
			if p, ok := t.ParameterAssets[use.Param.ID]; ok {
				return p.Name, p.Description
			}
		}
	}
	lineage := map[string]bool{}
	t.markAssetLineage(lineage, tableID)
	for _, id := range slices.Sorted(maps.Keys(lineage)) {
		if a := t.Datasets[id]; a != nil && a.SQL != nil {
			for _, p := range a.SQL.Parameters {
				if p.Name == name && p.Label != "" {
					return p.Label, ""
				}
			}
		}
	}
	for _, p := range t.ParameterAssets {
		if p.Code == name {
			return p.Name, p.Description
		}
	}
	return "", ""
}

// datasetParameters 是对外参数说明：数据集声明的参数、接口入参与可筛选的字段。不给出默认值的内容。
func (t *tenantState) datasetParameters(a *businessAsset, release datasetRelease) []body {
	declared := t.previewParameters([]string{a.Table.ID})
	out := []body{}
	for _, name := range slices.Sorted(maps.Keys(declared)) {
		p := declared[name]
		item := body{"name": name, "type": cmp.Or(p.Type, "string"), "required": p.Required, "source": "parameter"}
		label, description := t.declaredDescription(a.Table.ID, name)
		if label != "" {
			item["label"] = label
		}
		if !p.Required {
			description = strings.TrimSpace(description + " 省略时使用数据集的默认值。")
		}
		if description != "" {
			item["description"] = description
		}
		if p.Shape != "" {
			item["shape"] = p.Shape
		}
		if p.Type == "date" {
			item["inputFormat"] = "YYYY-MM-DD"
		}
		out = append(out, item)
	}
	inputs := datasetInputs(release.Inputs, declared)
	formats := t.apiFormats(a.Table.SourceID)
	for _, name := range slices.Sorted(maps.Keys(inputs)) {
		path := inputs[name]
		item := body{"name": name, "type": "string", "required": slices.Contains(release.Required, path), "source": "input", "description": "接口入参，原样传给上游接口"}
		switch formats[path] {
		case "json":
			item["type"] = "json"
		case "array", "repeat":
			item["shape"] = "list"
		}
		out = append(out, item)
	}
	for _, f := range a.Table.Fields {
		if slices.Contains(release.Filters, f.ID) {
			item := body{"name": fieldName(f), "label": a.fieldLabel(f), "type": f.Type, "shape": filterShape, "required": false, "source": "field",
				"description": "按字段筛选：单个值为等于，数组为任一匹配，{min,max} 为区间（exclusiveMin、exclusiveMax 表示不含端点）"}
			if f.Type == "date" {
				item["inputFormat"] = "YYYY-MM-DD"
			}
			out = append(out, item)
		}
	}
	return out
}

// requiredDatasetInputs 找出省略时会以空值请求上游的接口入参。没有事务时无法读取来源配置，不作判断。
func (s *Server) requiredDatasetInputs(rq *request, a *businessAsset, paths []string) ([]string, error) {
	if len(paths) == 0 || rq.tx == nil {
		return nil, nil
	}
	var filled []string
	for x := a; x != nil; x = rq.tenant.Datasets[x.Parent] {
		for path := range x.Inputs {
			filled = append(filled, path)
		}
	}
	credentials, err := s.getAPICredentials(rq, a.Table.SourceID)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, path := range paths {
		if !overlapsInput(path, filled) && apiconnection.FixedInputBlank(credentials.QueryParams, path) {
			out = append(out, path)
		}
	}
	return out, nil
}

// datasetCandidate 汇总数据集最新修订的字段、参数与不能发布的原因。已有生效发行版时沿用它的选择，新增字段默认不公开。
func (s *Server) datasetCandidate(rq *request, code string) (releaseCandidate, error) {
	out := releaseCandidate{Units: []releaseUnit{}, Assets: []releaseAsset{}}
	t, key := rq.tenant, subjectKey(subjectDataset, code)
	a := t.latestDataset(code)
	if a == nil {
		return out, missing()
	}
	out.TopicVersion = a.Revision
	out.Assets = s.releaseAssets(rq, nil, a.Table.ID)
	if t.assetBinding(a).Disabled {
		out.Problems = append(out.Problems, "数据集的上游来源或字段结构已变化，请重新核对并保存数据集。")
	}
	view := *rq
	view.ownerMode = true
	if access, ok := view.dataGrantsFor(a.Owner, false)[a.Table.ID]; !ok || access.Revoked {
		out.Problems = append(out.Problems, "数据集负责人没有上游数据的读取权限，请先授权或移交数据集。")
	}
	if len(out.Problems) > 0 {
		return out, nil
	}
	var live *datasetRelease
	out.Changed = true
	if service := managedService(t, key); service != nil && service.CurrentVersion != nil {
		current := service.Versions[*service.CurrentVersion]
		if cfg, err := configDecode[serviceConfig](current.Config); err == nil {
			live = cfg.Dataset
			out.Changed = cfg.Version != a.Revision || !sameAssets(current.Manifest.Assets, out.Assets)
		}
	}
	paths := s.businessInputPaths(rq, t.assetBinding(a))
	required, err := s.requiredDatasetInputs(rq, a, paths)
	if err != nil {
		return out, err
	}
	contract := &datasetContract{Fields: []datasetFieldOption{}, inputs: paths, required: required}
	declared := t.previewParameters([]string{a.Table.ID})
	inputs := datasetInputs(paths, declared)
	direct := a.SQL == nil && !isAPIResultTable(t.assetBinding(a))
	for _, f := range a.Table.Fields {
		name := fieldName(f)
		_, parameter := declared[name]
		_, input := inputs[name]
		option := datasetFieldOption{ID: f.ID, Field: name, Name: a.fieldLabel(f), Type: f.Type, CanFilter: f.Type != "stringList" && !parameter && !input}
		if live != nil {
			option.Public, option.Filterable = slices.Contains(live.Fields, f.ID), slices.Contains(live.Filters, f.ID)
		} else {
			// 数据集页已把字段移出对外参数的，默认不公开；接口与 SQL 数据集已有自己的参数，默认不再加字段筛选。
			option.Public = !slices.Contains(a.ExternalExcluded, f.ID)
			option.Filterable = option.Public && direct
		}
		option.Filterable = option.Filterable && option.CanFilter
		contract.Fields = append(contract.Fields, option)
	}
	contract.Parameters = t.datasetParameters(a, datasetRelease{TableID: a.Table.ID, Inputs: paths, Required: required})
	out.Dataset = contract
	out.Digest = jsonFingerprint([]any{t.ID, key, a.Revision, out.Assets, paths, required})
	return out, nil
}

// choose 核对发布时提交的字段选择，按数据集的字段顺序返回；没有提交时使用默认选择。
func (c *datasetContract) choose(input *datasetSelection) (datasetSelection, error) {
	out := datasetSelection{Fields: []string{}, Filters: []string{}}
	public, filters := map[string]bool{}, map[string]bool{}
	if input == nil {
		for _, f := range c.Fields {
			public[f.ID], filters[f.ID] = f.Public, f.Filterable
		}
	} else {
		for _, id := range input.Fields {
			public[id] = true
		}
		for _, id := range input.Filters {
			filters[id] = true
		}
	}
	for _, f := range c.Fields {
		if filters[f.ID] && !public[f.ID] {
			return out, invalid("「"+f.Name+"」没有公开，不能用来筛选", "/dataset/filterFieldIds")
		}
		if filters[f.ID] && !f.CanFilter {
			return out, invalid("「"+f.Name+"」与数据集参数同名或为多值字段，不能用来筛选", "/dataset/filterFieldIds")
		}
		if public[f.ID] {
			out.Fields = append(out.Fields, f.ID)
		}
		if filters[f.ID] {
			out.Filters = append(out.Filters, f.ID)
		}
		delete(public, f.ID)
		delete(filters, f.ID)
	}
	if len(public)+len(filters) > 0 {
		return out, invalid("只能选择数据集当前修订中的字段", "/dataset")
	}
	if len(out.Fields) == 0 {
		return out, invalid("请至少公开一个字段", "/dataset/publicFieldIds")
	}
	return out, nil
}

// buildDatasetRelease 生成数据集受管服务的一个版本，锁定修订、上游定义与字段选择。
func (s *Server) buildDatasetRelease(rq *request, o *object, candidate releaseCandidate, selection *datasetSelection, number int) (*version, error) {
	ref := subjectReference(o.Code, candidate.TopicVersion)
	stored := ref.storedSnapshot(rq.tenant)
	a := rq.tenant.datasetRevision(ref.Code, ref.Version)
	if stored == nil || a == nil {
		return nil, missing()
	}
	chosen, err := candidate.Dataset.choose(selection)
	if err != nil {
		return nil, err
	}
	locked, err := json.Marshal(topicConfig{Name: a.Name, Description: a.Description, Sections: []section{}})
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(serviceConfig{Name: a.Name + " · 数据", Description: a.Description, Topic: o.Code, Version: ref.Version, ManagedByTopic: true,
		Sections:    []publicSection{{Code: ref.Code, Datasets: []publicDataset{{DatasetID: a.Table.ID, Fields: chosen.Fields}}}},
		LockedTopic: locked, Dataset: &datasetRelease{TableID: a.Table.ID, datasetSelection: chosen, Inputs: candidate.Dataset.inputs, Required: candidate.Dataset.required}})
	if err != nil {
		return nil, err
	}
	manifest := &releaseManifest{Current: map[string]int{ref.Kind + "/" + ref.Code: ref.Version}, Dependencies: []releaseDependency{dependencyAt(ref, stored)}, Assets: candidate.Assets}
	return &version{Version: number, Config: raw, Manifest: manifest, By: rq.account.user, ByAccount: rq.account.subject, ByName: rq.account.displayName, At: time.Now().UTC()}, nil
}

// checkDatasetRelease 阻止删除仍在对外提供或已授权给凭据的数据集修订。
func (t *tenantState) checkDatasetRelease(a *businessAsset) error {
	key := subjectKey(subjectDataset, a.Code)
	service := managedService(t, key)
	if service == nil || service.CurrentVersion == nil && !t.subjectSubscribed(key) {
		return nil
	}
	if len(releasesLocking(t, kindDatasets, a.Code, a.Revision)) == 0 {
		return nil
	}
	return issue(409, "DEPENDENCY_CONFLICT", "该数据集正在对外提供服务，请先在发行管理中停止对外，并移除 API Key 的授权。", "")
}

// lockedDataset 返回发行版锁定的数据集；rq 须已切换到发行版的视图。
func lockedDataset(t *tenantState, release *version) (*businessAsset, serviceConfig, error) {
	cfg, err := configDecode[serviceConfig](release.Config)
	if err != nil {
		return nil, cfg, err
	}
	if cfg.Dataset == nil || t.Datasets[cfg.Dataset.TableID] == nil {
		return nil, cfg, missing()
	}
	return t.Datasets[cfg.Dataset.TableID], cfg, nil
}

// datasetSearchContract 返回数据集接口的参数定义。
func (s *Server) datasetSearchContract(rq *request, release *version) (body, error) {
	if err := rq.useReleaseManifest(release); err != nil {
		return nil, err
	}
	a, cfg, err := lockedDataset(rq.tenant, release)
	if err != nil {
		return nil, err
	}
	return body{"serviceVersion": release.Version, "topicCode": cfg.Topic, "topicVersion": cfg.Version, "parameters": rq.tenant.datasetParameters(a, *cfg.Dataset)}, nil
}

// datasetQuery 是一次读取的参数：params 交给数据集，inputs 交给上游接口，config 含字段筛选。
type datasetQuery struct {
	params, inputs map[string]any
	config         engine.Config
}

// parameterProblem 统一参数错误的格式，不回显取值。
func parameterProblem(name, message string) error {
	return issue(400, "INVALID_PARAMETERS", message+"（"+name+"）", "params."+name)
}

// planDataset 在读取前校验全部参数。未声明的参数一律拒绝，不能借此探测没有公开的字段。
func (t *tenantState) planDataset(a *businessAsset, release datasetRelease, access grant, values map[string]any) (datasetQuery, error) {
	plan := datasetQuery{params: map[string]any{}, inputs: map[string]any{}, config: assetQuery(a.Table)}
	declared := t.previewParameters([]string{a.Table.ID})
	used := map[string]bool{}
	for _, use := range t.assetUses(a.Table.ID) {
		used[use.Param.Name] = true
	}
	inputs := datasetInputs(release.Inputs, declared)
	fields := map[string]engine.Field{}
	for _, f := range a.Table.Fields {
		if slices.Contains(release.Filters, f.ID) {
			fields[fieldName(f)] = f
		}
	}
	var conditions []engine.Condition
	for _, name := range slices.Sorted(maps.Keys(values)) {
		value := values[name]
		if value == nil {
			return plan, parameterProblem(name, "参数值不能为 null，不需要时请省略")
		}
		if p, ok := declared[name]; ok {
			// 加工链与 SQL 的参数在下面统一校验；只用于过滤条件的参数在这里核对类型。
			if !used[name] {
				members, list := value.([]any)
				if !list {
					members = []any{value}
				}
				for _, member := range members {
					if _, err := canonicalParam(&engine.ChainParam{Name: name, Type: p.Type}, member); err != nil {
						return plan, parameterProblem(name, err.Error())
					}
				}
			}
			plan.params[name] = value
			continue
		}
		if path, ok := inputs[name]; ok {
			if err := t.checkAPIValue(a.Table.SourceID, path, value, "params."+name); err != nil {
				return plan, parameterProblem(name, asProblem(err).Message)
			}
			plan.inputs[path] = value
			continue
		}
		field, ok := fields[name]
		if !ok {
			return plan, parameterProblem(name, "数据集没有开放此参数")
		}
		added, err := fieldConditions(name, field.ID, transportedValue(field.Type, value))
		if err != nil {
			return plan, err
		}
		check := assetQuery(a.Table)
		check.DataScope.FixedFilter = &engine.Condition{All: added}
		if _, err := engine.CheckQuery(check, a.Table, nil, assetOptions(access)); err != nil {
			return plan, parameterProblem(name, "取值与字段类型不匹配")
		}
		conditions = append(conditions, added...)
	}
	for _, path := range release.Required {
		if _, ok := plan.inputs[path]; !ok {
			name := path
			for label, candidate := range inputs {
				if candidate == path {
					name = label
				}
			}
			return plan, parameterProblem(name, "缺少必填参数")
		}
	}
	if len(conditions) > 0 {
		plan.config.DataScope.FixedFilter = &engine.Condition{All: conditions}
	}
	if _, _, err := bindMeasures(t.assetFlows(a.Table.ID), plan.params); err != nil {
		return plan, err
	}
	_, err := t.checkSQLParams(plan.params, a.Table.ID)
	return plan, err
}

// transportedValue 统一整数与小数的写法：数值与字符串都接受，调用方可以把响应中的字符串原样用来筛选。
// 引擎以数值表示整数、以字符串表示小数。
func transportedValue(kind string, value any) any {
	if kind != "integer" && kind != "decimal" {
		return value
	}
	switch v := value.(type) {
	case string:
		if _, err := strconv.ParseInt(v, 10, 64); err == nil && kind == "integer" {
			return json.Number(v)
		}
	case json.Number:
		if kind == "decimal" {
			return v.String()
		}
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = transportedValue(kind, item)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, item := range v {
			out[key] = transportedValue(kind, item)
		}
		return out
	}
	return value
}

// fieldConditions 把一个字段的取值转为筛选条件：单个值为等于，数组为任一匹配，对象为区间。
func fieldConditions(name, fieldID string, value any) ([]engine.Condition, error) {
	switch v := value.(type) {
	case []any:
		if len(v) == 0 || len(v) > datasetFilterMembers {
			return nil, parameterProblem(name, fmt.Sprintf("数组须有 1 至 %d 个取值", datasetFilterMembers))
		}
		return []engine.Condition{{FieldID: fieldID, Operator: "in", Value: v}}, nil
	case map[string]any:
		operators := map[string]string{"min": "gte", "max": "lte"}
		for key, bound := range map[string][2]string{"exclusiveMin": {"min", "gt"}, "exclusiveMax": {"max", "lt"}} {
			if raw, given := v[key]; given {
				exclusive, ok := raw.(bool)
				if !ok {
					return nil, parameterProblem(name, key+" 须为 true 或 false")
				}
				if exclusive {
					operators[bound[0]] = bound[1]
				}
			}
		}
		var out []engine.Condition
		for _, key := range slices.Sorted(maps.Keys(v)) {
			switch key {
			case "min", "max":
				if v[key] == nil {
					return nil, parameterProblem(name, key+" 不能为 null")
				}
				out = append(out, engine.Condition{FieldID: fieldID, Operator: operators[key], Value: v[key]})
			case "exclusiveMin", "exclusiveMax":
			default:
				return nil, parameterProblem(name, "区间只支持 min、max、exclusiveMin 与 exclusiveMax")
			}
		}
		if len(out) == 0 {
			return nil, parameterProblem(name, "区间须给出 min 或 max")
		}
		return out, nil
	}
	return []engine.Condition{{FieldID: fieldID, Operator: "eq", Value: value}}, nil
}

// readDataset 读取全部符合条件的行，只保留公开字段。
func (s *Server) readDataset(rq *request, a *businessAsset, release datasetRelease, grants map[string]grant, plan datasetQuery) (resultDataset, error) {
	out := resultDataset{ResultID: datasetResultID, Name: a.Name, Columns: []resultColumn{}, Rows: []body{}}
	for _, f := range a.Table.Fields {
		if slices.Contains(release.Fields, f.ID) {
			out.Columns = append(out.Columns, resultColumn{Field: fieldName(f), Name: a.fieldLabel(f), Type: f.Type})
		}
	}
	size := 0
	err := s.walkAssetQuery(rq, a, grants, plan.params, plan.inputs, &operatorRead{}, plan.config, func(batch engine.Result) error {
		available := map[string]bool{}
		for _, column := range batch.Columns {
			available[column.Field] = true
		}
		for _, column := range out.Columns {
			if !available[column.Field] {
				return denied()
			}
		}
		for _, row := range batch.Rows {
			cells := make(body, len(out.Columns))
			for _, column := range out.Columns {
				cells[column.Field] = transportScalar(row.Data[column.Field])
			}
			encoded, err := json.Marshal(cells)
			if err != nil {
				return err
			}
			size += len(encoded)
			if len(out.Rows) >= datasetServiceRows || size > datasetServiceBytes {
				return issue(422, "RESULT_TOO_LARGE", fmt.Sprintf("符合条件的数据超过单次 %d 行或 %d MB 的上限，请增加筛选条件", datasetServiceRows, datasetServiceBytes>>20), "/params")
			}
			out.Rows = append(out.Rows, cells)
		}
		return nil
	})
	out.Total = len(out.Rows)
	return out, err
}

// queryDataset 处理 POST /datasets/{code}/data：校验参数、读取、保存完整结果并返回请求的一页。
func (s *Server) queryDataset(rq *request, caller *caller, service *object, release *version, key string) (body, error) {
	var input struct {
		Params   map[string]any `json:"params"`
		ResultID string         `json:"resultId"`
		Page     *int           `json:"page"`
		PageSize *int           `json:"pageSize"`
	}
	if err := rq.decode(&input); err != nil {
		return nil, issue(400, "INVALID_PARAMETERS", "请求体只支持 params、page、pageSize 与 resultId", "")
	}
	page, err := newResultPage(input.ResultID, input.Page, input.PageSize)
	if err != nil {
		return nil, err
	}
	if page.ResultID != "" && page.ResultID != datasetResultID {
		_, err := page.selectDatasets(nil)
		return nil, err
	}
	if err := rq.useReleaseManifest(release); err != nil {
		return nil, err
	}
	if err := requireResultOutput(rq.tenant, caller, service.Code, release.Version, outputConclusions); err != nil {
		return nil, err
	}
	a, cfg, err := lockedDataset(rq.tenant, release)
	if err != nil {
		return nil, err
	}
	binding := rq.tenant.assetBinding(a)
	access, granted := caller.Data[a.Table.ID]
	if !granted || access.Revoked {
		return nil, denied()
	}
	if binding.Disabled {
		return nil, issue(409, "CONFIGURATION_UNAVAILABLE", "数据集的上游来源或字段结构已变化，请联系数据负责人", "")
	}
	plan, err := rq.tenant.planDataset(a, *cfg.Dataset, access, input.Params)
	if err != nil {
		return nil, err
	}
	out := body{"serviceVersion": release.Version, "topicVersion": cfg.Version, "title": a.Name}
	timeout := conclusionServiceBudget
	if rq.agentJob != nil {
		timeout = asyncStreamTimeout
	} else {
		_ = http.NewResponseController(rq.w).SetWriteDeadline(time.Now().Add(timeout + 15*time.Second))
	}
	ctx, cancel := context.WithTimeout(streamContext(rq.r.Context()), timeout)
	defer cancel()
	work := *rq
	work.r = rq.r.WithContext(ctx)
	rq.stage = stageLoad
	grantScope := s.dataGrantScope(rq.tenant, caller.Data)
	proofs := []resultDatasetProof{{a.Table.ID, sourceEffectScope(rq, binding, access)}}
	result, err := s.readDataset(&work, a, *cfg.Dataset, caller.Data, plan)
	if err != nil {
		return out, err
	}
	all := []resultDataset{result}
	if out["datasets"], err = page.pageOf(all); err != nil {
		return out, err
	}
	work.resultRows = all
	stored := body{"type": resultData, "title": a.Name, "datasets": resultHeaders(all)}
	return s.saveTypedResult(rq, &work, caller, service.Code, release, key, outputData, stored, out, func() error {
		return s.recheckRuleResultAccess(&work, caller, grantScope, service.Code, release, "", outputConclusions, []reference{cfg.topicReference()}, proofs)
	})
}
