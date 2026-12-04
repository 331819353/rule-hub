package platform

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"slices"

	"rulehub/internal/engine"
)

// legacyBudgetPackageContract marks packages published with the removed Oracle
// budget template. They cannot run any more and must be published again.
const legacyBudgetPackageContract = "oracle-budget-v1"

type publishedRulePackage struct {
	Contract string                `json:"contract"`
	Scripts  []publishedRuleScript `json:"scripts"`
}

type packageSource struct {
	DatasetID string `json:"datasetId"`
	Source    string `json:"source"`
}

type publishedRuleScript struct {
	packageSource
	Specification body                  `json:"specification,omitempty"`
	DataOnly      bool                  `json:"dataOnly,omitempty"`
	SHA256        string                `json:"sha256"`
	Grain         string                `json:"grain"`
	RuleIDs       []string              `json:"ruleIds"`
	FieldIDs      []string              `json:"fieldIds"`
	Plan          *datasetExecutionPlan `json:"plan,omitempty"`
	PlanSHA256    string                `json:"planSha256,omitempty"`
}

func (p *publishedRulePackage) script(datasetID string) *publishedRuleScript {
	if p != nil && p.Contract == plannedPackageContract {
		for i := range p.Scripts {
			if p.Scripts[i].DatasetID == datasetID {
				return &p.Scripts[i]
			}
		}
	}
	return nil
}

// legacyBudget reports a package published with the removed budget template.
// The template contract appears either on the package itself or, for releases
// made after dataset plans were introduced, on an individual dataset plan.
func (p *publishedRulePackage) legacyBudget() bool {
	return p != nil && (p.Contract == legacyBudgetPackageContract || slices.ContainsFunc(p.Scripts, func(s publishedRuleScript) bool { return s.legacyBudget() }))
}

// legacyBudget reports a dataset script published with the removed budget template.
func (s publishedRuleScript) legacyBudget() bool {
	return s.Plan != nil && s.Plan.Contract == legacyBudgetPackageContract
}

// republishRequired is returned whenever a legacy budget package is used.
func republishRequired() error {
	return issue(409, "RULE_PACKAGE_REPUBLISH_REQUIRED", "该规则版本使用已停用的预算模板发布，请重新发布后再使用", "")
}

func scriptDigest(source string) string {
	hash := sha256.Sum256([]byte(source))
	return hex.EncodeToString(hash[:])
}

func checkPackageFields(rq *request, binding registeredTable, columns []engine.Column, script *publishedRuleScript) error {
	if script.legacyBudget() {
		return republishRequired()
	}
	if script.Plan != nil {
		if script.PlanSHA256 != jsonFingerprint(script.Plan) || !slices.Equal(script.Plan.fieldIDs(), script.FieldIDs) || !script.Plan.checkFields(columns) {
			return issue(409, "RULE_PACKAGE_SCHEMA_CHANGED", "数据集字段与已发布执行计划不兼容", "")
		}
		if script.Plan.isAnalysis() {
			if script.Source == "" || script.SHA256 != scriptDigest(script.Source) {
				return issue(409, "RULE_PACKAGE_SCHEMA_CHANGED", "发布的分析脚本校验失败", "")
			}
			return nil
		}
		if script.Plan.isTablePlan() {
			return nil
		}
	}
	return republishRequired()
}

func scopedPackageRuleIDs(cfg, selected engine.Config, datasetID string) []string {
	ids := []string{}
	for _, group := range [][]engine.AgentRule{cfg.AgentLogicRules, cfg.AgentStyleRules} {
		for _, rule := range group {
			if rule.Enabled && rule.AppliesToDataset(rulePreviewScope(cfg, datasetID)) {
				ids = append(ids, rule.RuleID)
			}
		}
	}
	for _, group := range [][]engine.Rule{selected.LogicRules, selected.StyleRules} {
		for _, rule := range group {
			if rule.Enabled {
				ids = append(ids, rule.RuleID)
			}
		}
	}
	slices.Sort(ids)
	return ids
}

type packageReleaseInput struct {
	sample effectSample
	spec   publishedRuleScript
	rule   body
	scope  string
	card   *ruleEffectCard
}

type rulePreflight struct {
	config   engine.Config
	design   string
	datasets []publishedRuleScript
	// gaps collects capabilities the executor could not evaluate. They are
	// persisted on release so maintainers can fill them later.
	gaps []capabilityGap
}

func (p rulePreflight) view() body {
	plans := make([]*datasetExecutionPlan, 0, len(p.datasets))
	for _, dataset := range p.datasets {
		plans = append(plans, dataset.Plan)
	}
	out := body{"datasets": plans}
	if gaps := capabilityGapView2(p.gaps); len(gaps) > 0 {
		out["capabilityGaps"] = gaps
	}
	return out
}

// capabilityGapView2 renders compile-time gaps for API responses.
func capabilityGapView2(gaps []capabilityGap) []body {
	items := make([]body, 0, len(gaps))
	for _, gap := range gaps {
		item := body{"kind": gap.Kind, "message": gap.Message}
		if gap.RuleID != "" {
			item["ruleId"] = gap.RuleID
		}
		if gap.Field != "" {
			item["field"] = gap.Field
		}
		if gap.Instruction != "" {
			item["instruction"] = gap.Instruction
		}
		if gap.DatasetID != "" {
			item["datasetId"] = gap.DatasetID
		}
		items = append(items, item)
	}
	return items
}

// The rule author must be able to both read and compute with each input.
// A nil grant is unrestricted, while an explicit empty list grants no fields.
func ruleInputFields(access grant) []string {
	if access.Usable == nil {
		return access.Readable
	}
	if access.Readable == nil {
		return access.Usable
	}
	fields := make([]string, 0, len(access.Readable))
	for _, id := range access.Readable {
		if slices.Contains(access.Usable, id) {
			fields = append(fields, id)
		}
	}
	return fields
}

// Compile the authoritative projection used by publication without querying a
// data source. Return a plan only after checking every input against both grants.
func (s *Server) preflightRuleDatasets(rq *request, raw json.RawMessage) (rulePreflight, error) {
	cfg, err := engine.DecodeConfig(raw)
	if err != nil {
		return rulePreflight{}, err
	}
	checked := rulePreflight{config: cfg, design: rulePreviewAnalysis(cfg, raw)}
	grants := rq.userDataGrants()
	rules := publishedEffectRules(cfg)
	for index, dataset := range sceneDatasets(cfg) {
		selected, _ := cfg.ForDataset(dataset.DatasetID)
		binding, found := s.resolveTable(rq.tenant, selected.DataScope.TableID)
		access, granted := grants[binding.Table.ID]
		if !found || !granted || binding.Disabled {
			return rulePreflight{}, denied()
		}
		projection, err := engine.ProjectColumns(selected, binding.Table, engine.Options{})
		if err != nil {
			return rulePreflight{}, err
		}
		visible, err := engine.ProjectColumns(selected, binding.Table, engine.Options{ReadableFieldIDs: ruleInputFields(access)})
		if err != nil {
			return rulePreflight{}, err
		}
		scoped := scopedAuthorConfig(cfg, dataset.DatasetID)
		plan, err := compileDatasetPlan(scoped, dataset.DatasetID, projection, binding.Table)
		if err != nil && len(visible) != len(projection) {
			// Only expose a diagnostic the editor could reproduce with visible
			// fields. A hidden field can otherwise change a lookup into an ambiguity.
			_, visibleErr := compileDatasetPlan(scoped, dataset.DatasetID, visible, binding.Table)
			if visibleErr == nil || visibleErr.Error() != err.Error() || asProblem(visibleErr).Field != asProblem(err).Field {
				return rulePreflight{}, denied()
			}
		}
		// Any rule the compiler rejects goes through the Pi-aware compiler, which
		// binds business terms or hands the rule to the dataset script.
		resolved := err != nil && asProblem(err).Code == "INVALID_CONFIGURATION"
		if resolved {
			plan, err = s.datasetRuleCompiler(rq.r.Context(), cfg, dataset.DatasetID, checked.design, visible, binding.Table)
		}
		if err != nil {
			return rulePreflight{}, planDatasetError(err, dataset, binding.Table, index)
		}
		if plan != nil && !plan.needsAnalysis() && (!plan.checkFields(visible) || !packageFieldsUsable(ruleInputFields(access), plan.PhysicalInputs)) {
			return rulePreflight{}, denied()
		}
		if !resolved && len(visible) != len(projection) {
			// Rebind any hints to the author's own projection before they leave Rule Hub.
			plan, err = compileDatasetPlan(scoped, dataset.DatasetID, visible, binding.Table)
			if err != nil {
				return rulePreflight{}, denied()
			}
		}
		plan, err = authoredDatasetPlan(dataset.DatasetID, plan, visible, binding.Table)
		if err != nil {
			return rulePreflight{}, err
		}
		spec := publishedRuleScript{packageSource: packageSource{DatasetID: dataset.DatasetID},
			FieldIDs: plan.fieldIDs(), RuleIDs: scopedPackageRuleIDs(cfg, selected, dataset.DatasetID),
			Plan: plan, PlanSHA256: jsonFingerprint(plan)}
		if !packageFieldsUsable(access.Usable, spec.physicalInputs()) || !packageFieldsUsable(access.Readable, spec.physicalInputs()) || !plan.checkFields(visible) {
			return rulePreflight{}, denied()
		}
		if rules.HasConflictForDataset(rulePreviewScope(cfg, dataset.DatasetID), cfg.AgentLogicRules, cfg.AgentStyleRules) {
			err := badConfig("/config/ruleOptimization", "请先处理适用规则中的冲突")
			return rulePreflight{}, planDatasetError(err, dataset, binding.Table, index)
		}
		for _, gap := range plan.Gaps {
			if gap.DatasetID == "" {
				gap.DatasetID = dataset.DatasetID
			}
			checked.gaps = append(checked.gaps, gap)
		}
		checked.datasets = append(checked.datasets, spec)
	}
	return checked, checked.validateCombinedGroups()
}

func planDatasetError(err error, dataset engine.Dataset, table engine.Table, index int) error {
	p := asProblem(err)
	if p.Status != 422 {
		return err
	}
	diagnostic := *p
	diagnostic.Details = maps.Clone(p.Details)
	if diagnostic.Details == nil {
		diagnostic.Details = body{}
	}
	if diagnostic.Code == "INVALID_CONFIGURATION" && diagnostic.Details["responsibility"] == nil {
		diagnostic.Details["responsibility"] = "business"
	}
	diagnostic.Details["datasetId"] = dataset.DatasetID
	diagnostic.Details["datasetName"] = effectDatasetName(dataset, table.Name, index)
	return &diagnostic
}

// collectReleaseInput reads one authorized sample and gives the author the same
// specification as the editor. Recheck the projection after the preflight read.
func (s *Server) collectReleaseInput(rq *request, checked rulePreflight, spec publishedRuleScript) (packageReleaseInput, error) {
	sample, err := s.collectEffectSample(rq, checked.config, spec.DatasetID, rulePreviewSampleSize)
	if err != nil {
		return packageReleaseInput{}, err
	}
	plan := spec.Plan
	if !plan.checkFields(sample.Columns) || !packageFieldsUsable(ruleInputFields(sample.access), spec.physicalInputs()) {
		return packageReleaseInput{}, denied()
	}
	rule := analysisSpecification(checked.config, checked.design, sample, plan)
	if !plan.isAnalysis() {
		return packageReleaseInput{}, issue(409, "RULE_PACKAGE_UNAVAILABLE", "每个数据集必须提供可验证的 Pi 加工脚本", "")
	}
	spec.Grain, spec.DataOnly = "dataset", true
	return packageReleaseInput{sample: sample, spec: spec, rule: rule, scope: rq.tenant.ID + "/" + sample.scope}, nil
}

// authorRuleRelease completes one dataset's trial before reading the next source.
// Release database locks during model calls, recheck access between datasets and
// keep only publication cards and access proofs once a dataset has been processed.
func (s *Server) authorRuleRelease(ctx context.Context, rq *request, checked rulePreflight, scene *object, raw json.RawMessage) (*publishedRulePackage, []packageReleaseInput, error) {
	pkg := &publishedRulePackage{Contract: plannedPackageContract}
	var inputs []packageReleaseInput
	for i, dataset := range checked.datasets {
		if i > 0 {
			if err := s.reloadPreviewAccess(rq); err != nil {
				return nil, nil, err
			}
			current, err := s.agentScene(rq, ruleConfigurations, scene.Code, scene.DraftRevision)
			if err != nil {
				return nil, nil, err
			}
			cur, err := ruleReleaseConfig(rq.tenant, current.Config)
			if err != nil || !sameDraft(cur, raw) {
				return nil, nil, issue(409, "VERSION_CONFLICT", "生成脚本期间分析单元或规则配置发生变化，请重新发布", "")
			}
			tx, err := s.store.db.Begin(ctx)
			if err != nil {
				return nil, nil, err
			}
			rq.tx = tx
		}
		item, err := s.collectReleaseInput(rq, checked, dataset)
		if err != nil {
			return nil, nil, err
		}
		if err := rq.tx.Commit(ctx); err != nil {
			return nil, nil, err
		}
		part := []packageReleaseInput{item}
		generated, err := s.generatePublishedPackage(ctx, part)
		if err != nil {
			return nil, nil, err
		}
		pkg.Scripts = append(pkg.Scripts, generated.Scripts...)
		part[0].sample.Rows, part[0].rule = nil, nil
		inputs = append(inputs, part[0])
	}
	return pkg, inputs, nil
}

func (s *Server) generatePublishedPackage(ctx context.Context, inputs []packageReleaseInput) (*publishedRulePackage, error) {
	pkg := &publishedRulePackage{Contract: plannedPackageContract}
	// Finish the script and trial for one dataset before moving to the next.
	// Each Pi request receives only that dataset's contract and authorized rows.
	for i := range inputs {
		item := &inputs[i]
		if item.spec.Plan.isAnalysis() {
			spec, result, err := s.prepareAnalysis(ctx, item.spec, item.rule, item.scope, analysisRows(item.spec.Plan.Fields, item.sample.Rows))
			if err != nil {
				return nil, err
			}
			preview := item.sample
			preview.analysis = &spec
			if err := preview.presentAnalysis(result); err != nil {
				return nil, err
			}
			item.spec = spec
			item.card = &ruleEffectCard{Preview: preview.plannedPreview, SourceRowCount: preview.analysisCount, SampleCount: len(preview.Rows),
				Truncated: preview.Truncated, ScanLimited: preview.ScanLimited, ScriptSHA256: spec.SHA256}
		} else {
			return nil, issue(409, "RULE_PACKAGE_UNAVAILABLE", "每个数据集必须提供可验证的 Pi 加工脚本", "")
		}
		pkg.Scripts = append(pkg.Scripts, item.spec)
	}
	return pkg, nil
}
