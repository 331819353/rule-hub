package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"rulehub/internal/dbconnection"
	"rulehub/internal/engine"
)

// Prepare drafts and new releases. Published snapshots are read without rewriting them.
func (s *Server) prepareSceneConfig(t *tenantState, raw json.RawMessage) (json.RawMessage, error) {
	prepared, err := s.withTextValueMapFallback(t, raw)
	if err != nil {
		return nil, err
	}
	// 结构化配置的规则草稿由平台按结构化规则生成。
	if prepared, err = s.withStructuredDrafts(t, prepared); err != nil {
		return nil, err
	}
	var document map[string]json.RawMessage
	if err := json.Unmarshal(prepared, &document); err != nil {
		return nil, err
	}
	changed := false
	for scopeKey, value := range document {
		if !strings.EqualFold(scopeKey, "dataScope") {
			continue
		}
		var scope map[string]json.RawMessage
		if err := json.Unmarshal(value, &scope); err != nil {
			return nil, err
		}
		previousSize := len(scope)
		for key := range scope {
			if strings.EqualFold(key, "businessTimeZone") {
				delete(scope, key)
			}
		}
		if len(scope) != previousSize {
			document[scopeKey], err = json.Marshal(scope)
			if err != nil {
				return nil, err
			}
			changed = true
		}
	}
	if changed {
		return json.Marshal(document)
	}
	return prepared, nil
}

func (s *Server) listRuleScenes(rq *request, items map[string]*object) body {
	q := rq.r.URL.Query()
	candidates := make([]sceneSearchCandidate, 0, len(items))
	for code, item := range items {
		if rq.objectAccess(item) == "" || (q.Get("code") != "" && q.Get("code") != code) ||
			(q.Get("status") != "" && q.Get("status") != objectStatus(item)) {
			continue
		}
		name := nameOf(item.Config)
		if !strings.Contains(name, q.Get("name")) {
			continue
		}
		candidate := sceneSearchCandidate{Code: code, Name: name, Revision: item.DraftRevision}
		if cfg, err := engine.DecodeConfig(item.Config); err == nil && s.sceneConfigAccess(rq, cfg, false) {
			candidate.Description, candidate.Tags = cfg.Description, cfg.Tags
		}
		candidates = append(candidates, candidate)
	}
	slices.SortFunc(candidates, func(a, b sceneSearchCandidate) int { return strings.Compare(a.Code, b.Code) })
	ranked := s.sceneSearch.rank(rq.r.Context(), s.store.db, rq.tenant.ID, q.Get("q"), q["tag"], candidates)
	visible := make(map[string]sceneSearchCandidate, len(candidates))
	for _, candidate := range candidates {
		visible[candidate.Code] = candidate
	}
	matches := make([]body, 0, len(ranked))
	for _, code := range ranked {
		o := items[code]
		row := s.objectView(rq, "scenes", o)
		delete(row, "config")
		row["description"], row["tags"] = visible[code].Description, visible[code].Tags
		matches = append(matches, row)
	}
	return listing(matches)
}

func sceneDatasets(cfg engine.Config) []engine.Dataset {
	if cfg.Datasets != nil {
		return cfg.Datasets
	}
	return []engine.Dataset{{TableID: cfg.DataScope.TableID}}
}

func agentRuleIDs(cfg engine.Config) map[string]bool {
	ids := make(map[string]bool, len(cfg.AgentLogicRules)+len(cfg.AgentStyleRules))
	for _, group := range [][]engine.AgentRule{cfg.AgentLogicRules, cfg.AgentStyleRules} {
		for _, rule := range group {
			ids[rule.RuleID] = true
		}
	}
	return ids
}

func legacyRuleIDs(cfg engine.Config, ids []string) []string {
	visible := make(map[string]bool, len(cfg.LogicRules)+len(cfg.StyleRules))
	for _, group := range [][]engine.Rule{cfg.LogicRules, cfg.StyleRules} {
		for _, rule := range group {
			visible[rule.RuleID] = true
		}
	}
	return slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return !visible[id] })
}

func (s *Server) publicAgentConfiguration(t *tenantState, c *caller, cfg engine.Config, public []string, datasetID string, out body) {
	datasetIDs := cfg.RuleDatasetIDs()
	visible := map[string]bool{}
	data := make([]body, 0, len(cfg.Datasets))
	for _, dataset := range sceneDatasets(cfg) {
		binding, ok := s.resolveTable(t, dataset.TableID)
		access, granted := c.Data[dataset.TableID]
		if !ok || binding.Disabled || !granted || (binding.Table.OrganizationFieldID != "" && len(access.Organizations) == 0) {
			continue
		}
		scopeID := dataset.DatasetID
		if cfg.Datasets == nil {
			scopeID = engine.LegacyDatasetID
		}
		visible[scopeID] = true
		if dataset.DatasetID != "" {
			name := dataset.Name
			if name == "" {
				name = binding.Table.Name
			}
			data = append(data, body{"datasetId": dataset.DatasetID, "name": name})
		}
	}
	if len(cfg.Datasets) != 0 {
		out["datasets"] = data
	}
	allVisible := len(visible) == len(datasetIDs)
	includedRules := 0
	for key, group := range map[string][]engine.AgentRule{"agentLogicRules": cfg.AgentLogicRules, "agentStyleRules": cfg.AgentStyleRules} {
		if len(group) == 0 {
			continue
		}
		rules := make([]engine.AgentRule, 0, len(group))
		for _, rule := range group {
			if !rule.Enabled || !includes(public, rule.RuleID) {
				continue
			}
			if scope, allowed := publicRuleDatasetScope(rule.RuleDatasetScope, datasetIDs, datasetID, visible); allowed {
				rule.RuleDatasetScope = scope
				// Acceptance inputs are exported with the checked package only
				// after validating the machine account's field grants.
				rule.TestCases = nil
				rules = append(rules, rule)
			}
		}
		slices.SortStableFunc(rules, func(a, b engine.AgentRule) int { return b.Weight - a.Weight })
		includedRules += len(rules)
		out[key] = rules
	}
	if includedRules > 0 && allVisible && cfg.AnalysisMarkdown != "" {
		out["analysisMarkdown"] = cfg.AnalysisMarkdown
	}
}

func publicRuleDatasetScope(scope engine.RuleDatasetScope, datasets []string, requested string, visible map[string]bool) (engine.RuleDatasetScope, bool) {
	if requested != "" && (!visible[requested] || !scope.AppliesToDataset(requested)) {
		return scope, false
	}
	matched := false
	for _, id := range datasets {
		if scope.AppliesToDataset(id) {
			if !visible[id] {
				return scope, false
			}
			matched = true
		}
	}
	if !matched {
		return scope, false
	}
	hidden := func(id string) bool { return !visible[id] }
	if hidden(scope.DatasetID) {
		scope.DatasetID = ""
	}
	scope.DatasetIDs = slices.DeleteFunc(slices.Clone(scope.DatasetIDs), hidden)
	scope.ExcludedDatasetIDs = slices.DeleteFunc(slices.Clone(scope.ExcludedDatasetIDs), hidden)
	return scope, true
}

func (s *Server) sceneConfigAccess(rq *request, cfg engine.Config, edit bool) bool {
	for _, dataset := range sceneDatasets(cfg) {
		if dataset.TableID == "" {
			continue
		}
		binding, ok := s.resolveTable(rq.tenant, dataset.TableID)
		if !ok {
			if edit || dataset.DatasetID != "" {
				return false
			}
			continue
		}
		projection, selected := cfg.ForDataset(dataset.DatasetID)
		access, granted := rq.userDataGrants()[binding.Table.ID]
		if !selected || !granted || (dataset.SourceID != "" && dataset.SourceID != binding.Table.SourceID) ||
			!grantsCoverScene(projection, binding.Table, access, edit) {
			return false
		}
		for _, parameter := range cfg.UnifiedParameterBindings {
			for _, target := range parameter.Bindings {
				if target.DatasetID == dataset.DatasetID && access.Usable != nil && !includes(access.Usable, target.FieldID) &&
					(edit || !includes(access.Readable, target.FieldID)) &&
					slices.ContainsFunc(binding.Table.Fields, func(field engine.Field) bool { return field.ID == target.FieldID }) {
					return false
				}
			}
		}
	}
	if cfg.Datasets != nil && cfg.DataScope.TableID != "" && (len(cfg.Datasets) == 0 || cfg.Datasets[0].TableID != cfg.DataScope.TableID) {
		cfg.Datasets = nil
		return s.sceneConfigAccess(rq, cfg, edit)
	}
	return true
}

// requireStructuredRules 要求点选式配置的单元至少启用一条规则才能发布：清空旧规则后的单元还没有新规则，
// 此时发布会让跟随它的主题失去计算内容。只在发布与发布前检查时调用，不影响保存和预览。
func requireStructuredRules(raw json.RawMessage) error {
	cfg, err := engine.DecodeConfig(raw)
	if err != nil {
		return err
	}
	if cfg.Structured() && !slices.ContainsFunc(cfg.StructuredRules, func(rule engine.StructuredRule) bool { return rule.Enabled }) {
		return badConfig("/config/structuredRules", "请先在「规则配置」中添加并启用规则，再发布")
	}
	return nil
}

func (s *Server) validateSceneConfig(rq *request, cfg engine.Config) error {
	issues := engine.AgentConfigIssues(cfg)
	if len(issues) == 0 {
		for i, dataset := range sceneDatasets(cfg) {
			field := "/config/dataScope/tableId"
			if len(cfg.Datasets) > 0 {
				field = fmt.Sprintf("/config/datasets/%d/tableId", i)
			}
			binding, ok := s.resolveTable(rq.tenant, dataset.TableID)
			if !ok || (dataset.SourceID != "" && dataset.SourceID != binding.Table.SourceID) {
				return badConfig(field, "请选择当前数据源下已登记的表")
			}
			if binding.Disabled {
				return issue(http.StatusConflict, "CONFIGURATION_UNAVAILABLE", "数据集的数据源已停用", field)
			}
			selected, _ := cfg.ForDataset(dataset.DatasetID)
			// An interface source receives its filters as request inputs, so a fixed
			// predicate here could never reach the upstream rows.
			if selected.DataScope.FixedFilter != nil && isAPIResultTable(binding) {
				scopeField := "/config/dataScope/fixedFilter"
				if len(cfg.Datasets) > 0 {
					scopeField = fmt.Sprintf("/config/datasets/%d/filter", i)
				}
				issues = append(issues, engine.Issue{Code: "INVALID_CONFIGURATION",
					Message: "接口数据源的数据集不支持筛选条件，请改用关联 API 入参", Field: scopeField})
			}
			for _, problem := range engine.Validate(selected, binding.Table) {
				if suffix, ok := strings.CutPrefix(problem.Field, "/config/dataScope/fixedFilter"); len(cfg.Datasets) > 0 && ok {
					problem.Field = fmt.Sprintf("/config/datasets/%d/filter%s", i, suffix)
				}
				issues = append(issues, problem)
			}
			for j, id := range dataset.UniqueKey {
				if id == apiRowKeyFieldID || slices.Index(dataset.UniqueKey, id) != j || !slices.ContainsFunc(binding.Table.Fields, func(f engine.Field) bool { return f.ID == id }) {
					issues = append(issues, engine.Issue{Code: "INVALID_CONFIGURATION", Message: "唯一键须选择该数据集中不重复的字段",
						Field: fmt.Sprintf("/config/datasets/%d/uniqueKey/%d", i, j)})
				}
			}
			issues = append(issues, s.datasetAPIInputIssues(rq, dataset, binding, i)...)
		}
		issues = append(issues, s.structuredRuleIssues(rq.tenant, cfg)...)
	}
	if len(issues) == 0 {
		return s.validateUnitParameterBindings(rq, cfg)
	}
	p := badConfig("/config", "分析单元配置有待修复的问题")
	p.Issues = issues
	return p
}

// datasetAPIInputIssues validates each position and asset against this dataset's
// own source. A position may have both a filter and a unified binding.
func (s *Server) datasetAPIInputIssues(rq *request, dataset engine.Dataset, binding registeredTable, index int) []engine.Issue {
	if len(dataset.APIInputFilters) == 0 && len(dataset.APIInputParams) == 0 {
		return nil
	}
	base := fmt.Sprintf("/config/datasets/%d", index)
	var issues []engine.Issue
	addIssue := func(field, message string) {
		issues = append(issues, engine.Issue{Code: "INVALID_CONFIGURATION", Message: message, Field: field})
	}
	if !isAPIResultTable(binding) {
		if len(dataset.APIInputFilters) > 0 {
			addIssue(base+"/apiInputFilters", "只有接口数据源的数据集可以配置入参过滤，其他数据集请使用筛选条件")
		}
		if len(dataset.APIInputParams) > 0 {
			addIssue(base+"/apiInputParams", "只有接口数据源的数据集可以配置 API 可控参数")
		}
		return issues
	}
	scope := rq.queryInputScope(s, binding.Table.SourceID)
	checkInput := func(input, path string) {
		if !slices.Contains(scope, input) {
			addIssue(path+"/input", "请选择该数据源固定查询参数中的入参位置")
		}
	}
	checkAsset := func(id, field string) {
		if _, exists := rq.tenant.ParameterAssets[id]; !exists {
			addIssue(field, "请选择参数管理中可用的参数")
		}
	}
	for j, filter := range dataset.APIInputFilters {
		path := fmt.Sprintf("%s/apiInputFilters/%d", base, j)
		checkInput(filter.Input, path)
		for k, value := range filter.Values {
			if value.Fixed != "" {
				if err := rq.tenant.checkAPIValue(binding.Table.SourceID, filter.Input, value.Fixed, path); err != nil {
					addIssue(fmt.Sprintf("%s/values/%d/fixed", path, k), asProblem(err).Message)
				}
			}
			if value.ParameterID != "" {
				checkAsset(value.ParameterID, fmt.Sprintf("%s/values/%d/parameterId", path, k))
			}
		}
	}
	for j, input := range dataset.APIInputParams {
		path := fmt.Sprintf("%s/apiInputParams/%d", base, j)
		checkInput(input.Input, path)
		for k, id := range input.ParameterIDs {
			checkAsset(id, fmt.Sprintf("%s/parameterIds/%d", path, k))
		}
	}
	return issues
}

// sceneFieldValues reads the requested field only within the member's row scope.
// A field grant to use a condition alone cannot disclose the row values.
func (s *Server) sceneFieldValues(rq *request, tableID string) (any, int, error) {
	binding, found := s.resolveTable(rq.tenant, tableID)
	table := binding.Table
	access, granted := rq.userDataGrants()[tableID]
	if !found || binding.Disabled || !granted || (table.OrganizationFieldID != "" && len(access.Organizations) == 0) {
		return nil, 0, missing()
	}
	query := rq.r.URL.Query()
	fieldID := query.Get("fieldId")
	fieldIndex := slices.IndexFunc(table.Fields, func(field engine.Field) bool { return field.ID == fieldID })
	if fieldIndex < 0 || !includes(access.Usable, fieldID) || !includes(access.Readable, fieldID) {
		return nil, 0, missing()
	}

	limit, offset := 50, 0
	paged := query.Has("limit") || query.Has("offset")
	if query.Has("limit") {
		var valid bool
		limit, valid = positive(query.Get("limit"))
		if !valid || limit > 100 {
			return nil, 0, invalid("每页条数须为 1 到 100", "/limit")
		}
	}
	if query.Has("offset") {
		var err error
		offset, err = strconv.Atoi(query.Get("offset"))
		if err != nil || offset < 0 || offset > math.MaxInt-limit {
			return nil, 0, invalid("值列表偏移量无效", "/offset")
		}
	}
	page := dbconnection.ResultValuePage{Limit: limit, Offset: offset, Sample: !paged}
	if paged {
		page.Limit++
	}
	values, err := s.readResultFieldValues(rq, binding, table.Fields[fieldIndex], access.Organizations, page, nil)
	if err != nil {
		return nil, 0, err
	}
	result := body{}
	if paged && len(values) > limit {
		result["nextOffset"] = offset + limit
		values = values[:limit]
	}
	if paged && table.Fields[fieldIndex].Type == "integer" {
		const maxSafeInteger = 9007199254740991
		for i, value := range values {
			if n, ok := value.(int64); ok && (n < -maxSafeInteger || n > maxSafeInteger) {
				values[i] = strconv.FormatInt(n, 10)
			}
		}
	}
	result["values"] = values
	return result, http.StatusOK, nil
}

func (s *Server) readResultFieldValues(rq *request, binding registeredTable, field engine.Field, organizations []string, page dbconnection.ResultValuePage, apiInputs map[string]any) ([]any, error) {
	table := binding.Table
	timeout := 3 * time.Second
	if binding.Asset != nil || binding.Registration != nil && binding.Registration.API != nil {
		timeout = apiResultTimeout
	}
	ctx, cancel := context.WithTimeout(rq.r.Context(), timeout)
	defer cancel()
	if binding.Asset != nil {
		work := *rq
		work.r = rq.r.WithContext(streamContext(ctx))
		rq = &work
		// 跨批仅保留当前枚举页所需的不同值，避免把大表全部加载到下拉选项中。
		var values []any
		seen := map[any]bool{}
		e := s.walkAssetRows(rq, binding.Asset, rq.userDataGrants(), nil, apiInputs, nil, func(batch []engine.RawRow) error {
			if len(values) >= page.Limit {
				return nil
			}
			for _, v := range distinctFieldValues(batch, field, dbconnection.ResultValuePage{Sample: page.Sample, Limit: len(batch)}) {
				if seen[v] {
					continue
				}
				seen[v] = true
				if len(seen) > page.Offset {
					values = append(values, v)
				}
				if len(values) >= page.Limit {
					break
				}
			}
			return nil
		})
		return values, e
	}
	if entry := binding.Registration; entry != nil && entry.API != nil {
		// 使用有界候选集合保留当前页和其前缀，按旧版字典序比较。后续批次只能让入选上界收紧。
		n := page.Offset + page.Limit
		values := make(map[any]bool)
		trim := func() []any {
			list := make([]any, 0, len(values))
			for v := range values {
				list = append(list, v)
			}
			slices.SortFunc(list, func(a, b any) int {
				c := strings.Compare(fmt.Sprint(a), fmt.Sprint(b))
				if c == 0 && a != b {
					if a == nil {
						return -1
					}
					return 1
				}
				return c
			})
			for _, v := range list[min(n, len(list)):] {
				delete(values, v)
			}
			return list[:min(n, len(list))]
		}
		err := s.walkAPIPage(streamContext(ctx), rq, *entry, organizations, apiInputs, nil, func(rows []engine.RawRow) error {
			for _, row := range rows {
				if x, ok := row[field.ID].(json.Number); ok {
					if v, e := x.Int64(); e == nil {
						row[field.ID] = v
					}
				}
			}
			for _, v := range distinctFieldValues(rows, field, dbconnection.ResultValuePage{Sample: page.Sample, Limit: len(rows)}) {
				values[v] = true
			}
			if len(values) > 2*n {
				trim()
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		list := trim()
		return list[min(page.Offset, len(list)):], nil
	}
	if binding.Registration != nil {
		target, password, err := s.localResultCredentials(rq, table.SourceID)
		if err != nil {
			return nil, err
		}
		values, err := target.ReadValues(ctx, password, binding.Registration.Relation, table, field, organizations, page)
		return values, resultSourceError(ctx, err)
	}
	index := slices.IndexFunc(table.Fields, func(f engine.Field) bool { return f.ID == field.ID })
	return s.sampleFieldValues(ctx, binding.Physical, index, organizations, page)
}

func (s *Server) sampleFieldValues(ctx context.Context, table engine.Table, index int, orgs []string, page dbconnection.ResultValuePage) ([]any, error) {
	rows, err := s.source.Rows(ctx, table.ID, orgs)
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, issue(504, "SOURCE_TIMEOUT", "工单源读取超时", "")
		}
		return nil, issue(503, "SOURCE_UNAVAILABLE", "工单源不可用", "")
	}
	return distinctFieldValues(rows, table.Fields[index], page), nil
}

func distinctFieldValues(rows []engine.RawRow, field engine.Field, page dbconnection.ResultValuePage) []any {
	values := make([]any, 0, page.Limit)
	seen := make(map[any]struct{})
	for _, row := range rows {
		value, exists := row[field.ID]
		switch value.(type) {
		case nil:
			if !exists || page.Sample {
				continue
			}
		case string, bool, int, int32, int64:
		default:
			continue
		}
		if _, exists := seen[value]; exists {
			continue
		}
		seen[value] = struct{}{}
		if len(seen) <= page.Offset {
			continue
		}
		values = append(values, value)
		if len(values) == page.Limit {
			break
		}
	}
	return values
}
