package platform

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"rulehub/internal/dbconnection"
	"rulehub/internal/engine"
)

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
	visible := map[string]bool{}
	data := make([]body, 0, len(cfg.Datasets))
	for _, dataset := range sceneDatasets(cfg) {
		binding, ok := s.resolveTable(t, dataset.TableID)
		access, granted := c.Data[dataset.TableID]
		if !ok || binding.Disabled || !granted || (binding.Table.OrganizationFieldID != "" && len(access.Organizations) == 0) {
			continue
		}
		visible[dataset.DatasetID] = true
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
	allVisible := len(visible) == len(sceneDatasets(cfg))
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
			if (rule.DatasetID == "" && allVisible) || (rule.DatasetID != "" && visible[rule.DatasetID] && (datasetID == "" || rule.DatasetID == datasetID)) {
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
		access, granted := rq.tenant.MemberGrants[rq.account.user][binding.Table.ID]
		if !selected || !granted || (dataset.SourceID != "" && dataset.SourceID != binding.Table.SourceID) ||
			!grantsCoverScene(projection, binding.Table, access, edit) {
			return false
		}
	}
	if cfg.Datasets != nil && cfg.DataScope.TableID != "" && (len(cfg.Datasets) == 0 || cfg.Datasets[0].TableID != cfg.DataScope.TableID) {
		cfg.Datasets = nil
		return s.sceneConfigAccess(rq, cfg, edit)
	}
	return true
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
			for _, problem := range engine.Validate(selected, binding.Table) {
				if suffix, ok := strings.CutPrefix(problem.Field, "/config/dataScope/fixedFilter"); len(cfg.Datasets) > 0 && ok {
					problem.Field = fmt.Sprintf("/config/datasets/%d/filter%s", i, suffix)
				}
				issues = append(issues, problem)
			}
		}
	}
	if len(issues) == 0 {
		return nil
	}
	p := badConfig("/config", "规则场景配置有待修复的问题")
	p.Issues = issues
	return p
}

// sceneFieldValues returns a bounded list of values from the member's readable
// rows. A field grant to use a condition alone cannot disclose the row values.
func (s *Server) sceneFieldValues(rq *request, tableID string) (any, int, error) {
	binding, found := s.resolveTable(rq.tenant, tableID)
	table := binding.Table
	access, granted := rq.tenant.MemberGrants[rq.account.user][tableID]
	if !found || binding.Disabled || !granted || (table.OrganizationFieldID != "" && len(access.Organizations) == 0) {
		return nil, 0, missing()
	}
	fieldID := rq.r.URL.Query().Get("fieldId")
	fieldIndex := slices.IndexFunc(table.Fields, func(field engine.Field) bool { return field.ID == fieldID })
	if fieldIndex < 0 || !includes(access.Usable, fieldID) || !includes(access.Readable, fieldID) {
		return nil, 0, missing()
	}

	const limit = 50
	field := table.Fields[fieldIndex]
	ctx, cancel := context.WithTimeout(rq.r.Context(), 3*time.Second)
	defer cancel()
	if binding.Registration != nil {
		settings, password, err := s.localResultCredentials(rq, table.SourceID)
		if err != nil {
			return nil, 0, err
		}
		values, err := dbconnection.ReadLocalResultValues(ctx, settings, password, binding.Registration.Relation, table, field, access.Organizations, limit)
		if err != nil {
			return nil, 0, resultSourceError(ctx, err)
		}
		return body{"values": values}, http.StatusOK, nil
	}
	rows, err := s.source.Rows(ctx, binding.Physical.ID, access.Organizations)
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, 0, issue(504, "SOURCE_TIMEOUT", "工单源读取超时", "")
		}
		return nil, 0, issue(503, "SOURCE_UNAVAILABLE", "工单源不可用", "")
	}
	values := make([]any, 0, limit)
	physicalFieldID := binding.Physical.Fields[fieldIndex].ID
	for _, row := range rows {
		value := row[physicalFieldID]
		switch value.(type) {
		case string, bool, int64:
			if !slices.Contains(values, value) {
				values = append(values, value)
			}
		}
		if len(values) == limit {
			break
		}
	}
	return body{"values": values}, http.StatusOK, nil
}
