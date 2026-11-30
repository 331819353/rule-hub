package platform

import (
	"cmp"
	"encoding/json"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"time"

	"rulehub/internal/engine"
)

type releaseImpact struct {
	Kind    string `json:"kind"`
	Code    string `json:"code"`
	Name    string `json:"name"`
	Version int    `json:"version"`
	Problem string `json:"problem,omitempty"`
}

// A fixed reference can lead to a version that follows another resource.
func followsRelease(t *tenantState, kind string, config json.RawMessage, source reference) bool {
	for _, dep := range references(kind, config) {
		if dep.Kind == source.Kind && dep.Code == source.Code && dep.Version == 0 {
			return true
		}
		if v := dep.storedSnapshot(t); v != nil && followsRelease(t, dep.Kind, v.Config, source) {
			return true
		}
	}
	return false
}

func liveReleaseReferences(t *tenantState) map[reference]*version {
	live := make(map[reference]*version)
	var visit func(reference)
	visit = func(ref reference) {
		v := ref.storedSnapshot(t)
		if v == nil {
			return
		}
		ref.Version = v.Version
		if live[ref] != nil {
			return
		}
		live[ref] = v
		for _, upstream := range references(ref.Kind, v.Config) {
			visit(upstream)
		}
	}
	for kind, objects := range t.Resources {
		for _, o := range objects {
			if o.DeletedAt != nil || o.Disabled || (o.CurrentVersion == nil && o.ManagedTopic == "") {
				continue
			}
			if o.CurrentVersion != nil {
				visit(reference{kind, o.Code, *o.CurrentVersion})
			}
			if isService(kind) {
				// Externally callable releases can be requested by number.
				for number := range o.Versions {
					visit(reference{kind, o.Code, number})
				}
			}
		}
	}
	return live
}

func (s *Server) releaseImpact(rq *request, kind string, o *object, target *version) ([]releaseImpact, *problem) {
	affected := []releaseImpact{}
	if isService(kind) {
		return affected, nil
	}
	proposed := *rq.tenant
	proposed.Resources = maps.Clone(proposed.Resources)
	if proposed.Resources == nil {
		proposed.Resources = make(map[string]map[string]*object)
	}
	proposed.Resources[kind] = maps.Clone(proposed.Resources[kind])
	if proposed.Resources[kind] == nil {
		proposed.Resources[kind] = make(map[string]*object)
	}
	next := *o
	next.Versions = maps.Clone(o.Versions)
	if next.Versions == nil {
		next.Versions = make(map[int]*version)
	}
	next.Versions[target.Version] = target
	next.CurrentVersion = &target.Version
	proposed.Resources[kind][o.Code] = &next
	proposedRequest := *rq
	proposedRequest.tenant = &proposed
	source := reference{kind, o.Code, target.Version}
	for related, v := range liveReleaseReferences(rq.tenant) {
		if !followsRelease(rq.tenant, related.Kind, v.Config, source) {
			continue
		}
		impact := releaseImpact{Kind: related.Kind, Code: related.Code, Name: nameOf(v.Config), Version: v.Version}
		err := s.validate(&proposedRequest, related.Kind, v.Config)
		if err == nil && related.Kind == ruleConfigurations {
			err = s.validateFollowedRuleFields(rq.tenant, &proposed, v.Config)
		}
		if err == nil && related.Kind == "topics" {
			err = validateTopicReleaseSearch(&proposed, v.Config)
		}
		if err != nil {
			p := asProblem(err)
			impact.Problem = p.Message
			if len(p.Issues) > 0 {
				impact.Problem += " · " + p.Issues[0].Message
			}
		}
		affected = append(affected, impact)
	}
	slices.SortFunc(affected, func(a, b releaseImpact) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Name, b.Name), cmp.Compare(a.Code, b.Code), cmp.Compare(a.Version, b.Version))
	})
	blocked := slices.DeleteFunc(slices.Clone(affected), func(item releaseImpact) bool { return item.Problem == "" })
	if len(blocked) == 0 {
		return affected, nil
	}
	p := issue(409, "FOLLOWING_DEPENDENCY_CONFLICT", "目标版本与自动跟随的下游配置不兼容", "")
	p.Details = body{"affected": blocked}
	return affected, p
}

// Enabled text rules can refer to any field supplied to them.
func (s *Server) validateFollowedRuleFields(before, after *tenantState, raw json.RawMessage) error {
	oldRaw, err := effectiveRuleConfig(before, raw)
	if err != nil {
		return nil
	}
	newRaw, err := effectiveRuleConfig(after, raw)
	if err != nil {
		return err
	}
	oldCfg, err := engine.DecodeConfig(oldRaw)
	if err != nil {
		return err
	}
	nextCfg, err := engine.DecodeConfig(newRaw)
	if err != nil {
		return err
	}
	rules := append(slices.Clone(oldCfg.AgentLogicRules), oldCfg.AgentStyleRules...)
	for _, dataset := range sceneDatasets(oldCfg) {
		scope := rulePreviewScope(oldCfg, dataset.DatasetID)
		if !slices.ContainsFunc(rules, func(rule engine.AgentRule) bool {
			return rule.Enabled && rule.AppliesToDataset(scope)
		}) {
			continue
		}
		oldColumns, oldOK := s.effectRuleColumns(before, oldCfg, dataset.DatasetID)
		newColumns, newOK := s.effectRuleColumns(after, nextCfg, dataset.DatasetID)
		if !oldOK {
			continue
		}
		label := dataset.Name
		if label == "" {
			label = dataset.DatasetID
		}
		if !newOK {
			return badConfig("/config/datasets", "目标版本缺少规则使用的数据集 "+label)
		}
		for _, oldColumn := range oldColumns {
			if !slices.ContainsFunc(newColumns, func(newColumn engine.Column) bool {
				return newColumn.Field == oldColumn.Field && newColumn.Type == oldColumn.Type
			}) {
				return badConfig("/config/datasets", "目标版本缺少规则可能使用的字段 "+oldColumn.Label)
			}
		}
	}
	return nil
}

func (s *Server) effectRuleColumns(t *tenantState, cfg engine.Config, datasetID string) ([]engine.Column, bool) {
	if len(cfg.Datasets) > 0 && datasetID == "" {
		return nil, false
	}
	selected, ok := cfg.ForDataset(datasetID)
	if !ok {
		return nil, false
	}
	table, ok := s.resolveTable(t, selected.DataScope.TableID)
	if !ok || table.Disabled {
		return nil, false
	}
	columns, err := engine.ProjectColumns(selected, table.Table, engine.Options{})
	return columns, err == nil
}

func (s *Server) switchVersion(rq *request, kind string, o *object, target *version) (any, int, error) {
	if !rq.canManageObject(kind, o) || !s.editableConfig(rq, kind, target.Config) || !s.editableConfig(rq, kind, o.Config) {
		return nil, 0, denied()
	}
	if target.Retired || o.CurrentVersion == nil {
		return nil, 0, missing()
	}
	if rq.r.Method != http.MethodGet && rq.r.Method != http.MethodPost {
		return nil, 0, missing()
	}
	draft := target.Config
	if kind == ruleConfigurations {
		var err error
		draft, err = effectiveRuleConfig(rq.tenant, target.Config)
		if err != nil {
			return nil, 0, err
		}
	}
	if kind == "topics" {
		var err error
		draft, err = topicDraftConfig(draft)
		if err != nil {
			return nil, 0, err
		}
	}
	previous := (reference{kind, o.Code, *o.CurrentVersion}).storedSnapshot(rq.tenant)
	draftChanged := previous == nil || !sameDraft(o.Config, previous.Config)
	if kind == ruleConfigurations && previous != nil {
		current, currentErr := effectiveRuleConfig(rq.tenant, previous.Config)
		edited, editErr := effectiveRuleConfig(rq.tenant, o.Config)
		if currentErr == nil && editErr == nil {
			draftChanged = !sameDraft(edited, current)
		}
	}
	if kind == "topics" && previous != nil {
		current, currentErr := configDecode[topicConfig](previous.Config)
		edited, editErr := configDecode[topicConfig](o.Config)
		if currentErr == nil && editErr == nil {
			current.discardResolvedSearch()
			edited.discardResolvedSearch()
			draftChanged = !reflect.DeepEqual(edited, current)
		}
	}
	if rq.r.Method == http.MethodGet {
		affected, blocked := s.releaseImpact(rq, kind, o, target)
		targetProblem := ""
		if err := s.validate(rq, kind, draft); err != nil {
			targetProblem = asProblem(err).Message
		}
		if targetProblem == "" && kind == "topics" {
			if err := validateTopicReleaseSearch(rq.tenant, target.Config); err != nil {
				targetProblem = asProblem(err).Message
			} else if _, err := s.prepareTopicOutputs(rq, o.Code, target); err != nil {
				targetProblem = asProblem(err).Message
			}
		}
		return body{"version": target.Version, "currentVersion": *o.CurrentVersion, "draftRevision": o.DraftRevision,
			"draftChanged": draftChanged, "affected": affected, "blocked": blocked != nil || targetProblem != "", "targetProblem": targetProblem}, 200, nil
	}

	var input struct {
		ExpectedCurrentVersion int `json:"expectedCurrentVersion"`
		ExpectedDraftRevision  int `json:"expectedDraftRevision"`
	}
	if err := rq.decode(&input); err != nil {
		return nil, 0, err
	}
	if input.ExpectedCurrentVersion < 1 || input.ExpectedDraftRevision < 1 {
		return nil, 0, invalid("请输入预期的当前版本和草稿修订", "")
	}
	if *o.CurrentVersion != input.ExpectedCurrentVersion || *o.CurrentVersion == target.Version {
		return nil, 0, issue(409, "VERSION_CONFLICT", "当前发布版本已变化，请刷新后重新选择", "")
	}
	if err := checkRevision(o, input.ExpectedDraftRevision); err != nil {
		return nil, 0, err
	}
	if err := s.validate(rq, kind, draft); err != nil {
		return nil, 0, err
	}
	affected, blocked := s.releaseImpact(rq, kind, o, target)
	if blocked != nil {
		return nil, 0, blocked
	}
	if kind == "topics" {
		if err := validateTopicReleaseSearch(rq.tenant, target.Config); err != nil {
			return nil, 0, err
		}
		outputs, err := s.prepareTopicOutputs(rq, o.Code, target)
		if err != nil {
			return nil, 0, err
		}
		applyTopicOutputs(rq.tenant, o.Code, target, outputs)
	}
	if draftChanged {
		o.DraftBackups = append(o.DraftBackups, draftBackup{ID: "draft_" + randomToken(), DraftRevision: o.DraftRevision,
			BaseVersion: *o.CurrentVersion, CreatedAt: time.Now().UTC(), Config: o.Config})
	}
	o.CurrentVersion, o.RestoredFrom, o.Config = &target.Version, &target.Version, draft
	o.DraftRevision++
	rq.tenant.ReleaseRevision++
	rq.audit(objectTypes[kind]+".version.switch", o.Code)
	return body{"resource": s.objectView(rq, kind, o), "affected": len(affected), "draftBackedUp": draftChanged}, 200, nil
}

func sameDraft(a, b json.RawMessage) bool {
	x, err := configDecode[map[string]any](a)
	if err != nil {
		return false
	}
	y, err := configDecode[map[string]any](b)
	return err == nil && reflect.DeepEqual(x, y)
}

type draftBackup struct {
	ID            string          `json:"id"`
	DraftRevision int             `json:"draftRevision"`
	BaseVersion   int             `json:"baseVersion"`
	CreatedAt     time.Time       `json:"createdAt"`
	Config        json.RawMessage `json:"config"`
}

func (s *Server) draftBackups(rq *request, kind string, o *object, parts []string) (any, int, error) {
	if rq.r.Method != http.MethodGet || len(parts) > 1 {
		return nil, 0, missing()
	}
	if rq.objectAccess(o) != "edit" {
		return nil, 0, denied()
	}
	items := []body{}
	for i := len(o.DraftBackups) - 1; i >= 0; i-- {
		backup := o.DraftBackups[i]
		if !s.canViewConfig(rq, kind, backup.Config) {
			continue
		}
		if kind == ruleConfigurations {
			cfg, err := engine.DecodeConfig(backup.Config)
			if err != nil || !s.sceneConfigAccess(rq, cfg, false) {
				continue
			}
		}
		if len(parts) == 1 {
			if parts[0] == backup.ID {
				return backup, 200, nil
			}
			continue
		}
		items = append(items, body{"id": backup.ID, "draftRevision": backup.DraftRevision, "baseVersion": backup.BaseVersion, "createdAt": backup.CreatedAt})
	}
	if len(parts) == 1 {
		return nil, 0, missing()
	}
	return listing(items), 200, nil
}
