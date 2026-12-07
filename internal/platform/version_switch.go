package platform

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"

	"rulehub/internal/engine"
)

type releaseImpact struct {
	Kind    string `json:"kind"`
	Code    string `json:"code"`
	Name    string `json:"name"`
	Version int    `json:"version"`
	// Warning tells what the downstream release has to repair or publish again.
	// Nothing downstream ever blocks a release: every read resolves its own
	// published state and checks it when it is called.
	Warning string `json:"warning,omitempty"`
}

// releaseNotices lists the downstream releases that need attention.
func releaseNotices(affected []releaseImpact) []releaseImpact {
	notices := slices.DeleteFunc(slices.Clone(affected), func(item releaseImpact) bool { return item.Warning == "" })
	if notices == nil {
		return []releaseImpact{}
	}
	return notices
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

// releaseImpact lists the live releases that follow the prepared version and
// what each of them has to repair or publish again. It never blocks: reads
// resolve their own published state and reject what no longer fits.
func (s *Server) releaseImpact(rq *request, kind string, o *object, target *version) []releaseImpact {
	affected := []releaseImpact{}
	if isService(kind) {
		return affected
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
		impact := releaseImpact{Kind: related.Kind, Code: related.Code, Name: nameOf(v.Config), Version: v.Version,
			Warning: s.followedReleaseWarning(&proposedRequest, rq.tenant, &proposed, related.Kind, v)}
		affected = append(affected, impact)
	}
	slices.SortFunc(affected, func(a, b releaseImpact) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Name, b.Name), cmp.Compare(a.Code, b.Code), cmp.Compare(a.Version, b.Version))
	})
	return affected
}

// followedReleaseWarning describes what one following release has to repair or
// publish again once the prepared version becomes current.
func (s *Server) followedReleaseWarning(rq *request, before, proposed *tenantState, kind string, v *version) string {
	message := ""
	if err := s.validate(rq, kind, v.Config); err != nil {
		p := asProblem(err)
		message = p.Message
		if len(p.Issues) > 0 {
			message += " · " + p.Issues[0].Message
		}
	} else if kind == ruleConfigurations {
		message = s.followedRuleReleaseNotice(before, proposed, v)
	} else if kind == "topics" {
		if err := validateTopicReleaseSearch(proposed, v.Config); err != nil {
			message = asProblem(err).Message
		}
	}
	if message == "" {
		return ""
	}
	return message + "。发布后该下游版本需要修复或重新发布才能继续使用。"
}

// A rule configuration that follows the unit release keeps running the package
// it published. Changing datasets, fields or field types therefore never blocks
// the unit release: every read checks the published plan and answers with
// RULE_PACKAGE_SCHEMA_CHANGED or RULE_PACKAGE_UNAVAILABLE until the rules are
// published again. This notice only names what has to be published again.
func (s *Server) followedRuleReleaseNotice(before, after *tenantState, v *version) string {
	oldRaw, err := effectiveRuleConfig(before, v.Config)
	if err != nil {
		return ""
	}
	newRaw, err := effectiveRuleConfig(after, v.Config)
	if err != nil {
		return ""
	}
	oldCfg, err := engine.DecodeConfig(oldRaw)
	if err != nil {
		return ""
	}
	nextCfg, err := engine.DecodeConfig(newRaw)
	if err != nil {
		return ""
	}
	rules := append(slices.Clone(oldCfg.AgentLogicRules), oldCfg.AgentStyleRules...)
	reports, omitted := []string{}, 0
	for _, dataset := range followedRuleDatasets(oldCfg, nextCfg) {
		scope := rulePreviewScope(oldCfg, dataset.DatasetID)
		if !slices.ContainsFunc(rules, func(rule engine.AgentRule) bool {
			return rule.Enabled && rule.AppliesToDataset(scope)
		}) {
			continue
		}
		report, changed := s.followedDatasetNotice(before, after, oldCfg, nextCfg, v, dataset)
		if !changed {
			continue
		}
		if len(reports) == followedDatasetLimit {
			omitted++
			continue
		}
		reports = append(reports, report)
	}
	if len(reports) == 0 {
		return ""
	}
	message := strings.Join(reports, "；")
	if omitted > 0 {
		message += fmt.Sprintf("；另有 %d 个数据集需要重新发布", omitted)
	}
	return message
}

// followedRuleDatasets lists the datasets of both unit versions, previous ones
// first, so removed and added datasets are reported as well.
func followedRuleDatasets(oldCfg, nextCfg engine.Config) []engine.Dataset {
	datasets := slices.Clone(sceneDatasets(oldCfg))
	for _, dataset := range sceneDatasets(nextCfg) {
		if !slices.ContainsFunc(datasets, func(known engine.Dataset) bool { return known.DatasetID == dataset.DatasetID }) {
			datasets = append(datasets, dataset)
		}
	}
	return datasets
}

// followedDatasetNotice reports why the published script of one dataset can no
// longer run against the target unit version.
func (s *Server) followedDatasetNotice(before, after *tenantState, oldCfg, nextCfg engine.Config, v *version, dataset engine.Dataset) (string, bool) {
	label := dataset.Name
	if label == "" {
		label = dataset.DatasetID
	}
	newColumns, newOK := s.effectRuleColumns(after, nextCfg, dataset.DatasetID)
	if !newOK {
		return "数据集「" + label + "」在目标版本中不可用", true
	}
	script := v.RulePackage.script(dataset.DatasetID)
	if script == nil {
		return "数据集「" + label + "」没有已发布的加工脚本", true
	}
	if script.Plan == nil || !script.Plan.checkFields(newColumns) {
		oldColumns, oldOK := s.effectRuleColumns(before, oldCfg, dataset.DatasetID)
		if oldOK {
			if missing, retyped := followedFieldChanges(oldColumns, newColumns); len(missing) > 0 || len(retyped) > 0 {
				return followedFieldReport(label, missing, retyped), true
			}
		}
		return "数据集「" + label + "」的已发布执行计划与目标版本的字段不兼容", true
	}
	return "", false
}

// followedFieldChange is one column of the previous unit version that the
// target version no longer supplies with the same type.
type followedFieldChange struct {
	Name    string
	OldType string
	NewType string
}

const (
	followedDatasetLimit = 3
	followedFieldLimit   = 6
)

// followedFieldChanges separates disappeared columns from columns whose type
// changed, so the report never calls an existing field missing.
func followedFieldChanges(oldColumns, newColumns []engine.Column) ([]string, []followedFieldChange) {
	missing, retyped := []string{}, []followedFieldChange{}
	for _, oldColumn := range oldColumns {
		name := oldColumn.Label
		if name == "" {
			name = oldColumn.Field
		}
		index := slices.IndexFunc(newColumns, func(newColumn engine.Column) bool { return newColumn.Field == oldColumn.Field })
		if index < 0 {
			missing = append(missing, name)
			continue
		}
		if newColumns[index].Type != oldColumn.Type {
			retyped = append(retyped, followedFieldChange{Name: name, OldType: oldColumn.Type, NewType: newColumns[index].Type})
		}
	}
	return missing, retyped
}

func followedFieldReport(label string, missing []string, retyped []followedFieldChange) string {
	clauses := []string{}
	if len(missing) > 0 {
		clauses = append(clauses, "缺少已发布规则使用的字段 "+followedFieldNames(missing, func(name string) string { return name }))
	}
	if len(retyped) > 0 {
		clauses = append(clauses, "字段类型已变化 "+followedFieldNames(retyped, func(change followedFieldChange) string {
			return change.Name + "（" + fieldTypeLabel(change.OldType) + "→" + fieldTypeLabel(change.NewType) + "）"
		}))
	}
	return "数据集「" + label + "」" + strings.Join(clauses, "，")
}

// followedFieldNames lists at most followedFieldLimit entries and counts the rest.
func followedFieldNames[T any](items []T, name func(T) string) string {
	shown := make([]string, 0, followedFieldLimit)
	for _, item := range items[:min(len(items), followedFieldLimit)] {
		shown = append(shown, name(item))
	}
	list := strings.Join(shown, "、")
	if len(items) > len(shown) {
		list += fmt.Sprintf(" 等 %d 个", len(items))
	}
	return list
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
		affected := s.releaseImpact(rq, kind, o, target)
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
			"draftChanged": draftChanged, "affected": affected, "blocked": targetProblem != "", "targetProblem": targetProblem}, 200, nil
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
	affected := s.releaseImpact(rq, kind, o, target)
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
	response := body{"resource": s.objectView(rq, kind, o), "affected": len(affected), "draftBackedUp": draftChanged}
	if notices := releaseNotices(affected); len(notices) > 0 {
		response["notices"] = notices
	}
	return response, 200, nil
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
