package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"rulehub/internal/dbconnection"
	"rulehub/internal/engine"
)

type effectSample struct {
	engine.Result
	table          engine.Table
	access         grant
	name           string
	budget         *budgetProfile
	scope          string
	budgetShape    string
	budgetColors   *bool
	budgetViews    []string
	plannedPreview *ruleAgentPreview
	textRules      []engine.AgentRule
	rowResult      *rowPreviewResult
	groupResult    *groupCounts
	sourceScope    string
	analysis       *publishedRuleScript
	analysisSpec   body
	contribution   *previewGroupContribution
	analysisCount  *int
}

func effectDatasetName(dataset engine.Dataset, tableName string, index int) string {
	if name := strings.TrimSpace(dataset.Name); name != "" {
		return name
	}
	if tableName != "" {
		return tableName
	}
	return "数据集 " + strconv.Itoa(index+1)
}

func (s *Server) collectEffectSample(rq *request, cfg engine.Config, datasetID string, limit int) (effectSample, error) {
	selected, ok := cfg.ForDataset(datasetID)
	if !ok {
		return effectSample{}, invalid("数据集不可用", "/datasetId")
	}
	selected, err := rulePreviewDefaultParameters(selected)
	if err != nil {
		return effectSample{}, err
	}
	return s.collectSelectedEffectSample(rq, cfg, selected, datasetID, nil, limit)
}

func (s *Server) collectSelectedEffectSample(rq *request, cfg, selected engine.Config, datasetID string, params map[string]any, limit int) (effectSample, error) {
	grants := rq.userDataGrants()
	// Release and editor checks consume a bounded sample. An additional source
	// row marks the sample truncated and must not reject a valid large table.
	result, err := s.executeDatasetQuery(rq, selected, datasetID, grants, params,
		engine.Options{Limit: limit, ScanLimit: dbconnection.MaxLocalResultRows, IncludeSourceKeys: true}, true)
	if err != nil {
		return effectSample{}, err
	}
	binding, _ := s.resolveTable(rq.tenant, selected.DataScope.TableID)
	name := binding.Table.Name
	for _, dataset := range cfg.Datasets {
		if dataset.DatasetID == datasetID && dataset.Name != "" {
			name = dataset.Name
			break
		}
	}
	access := grants[binding.Table.ID]
	profile := effectBudgetProfile(rq, binding, result.Columns)
	sample := effectSample{Result: result, table: binding.Table, name: name, access: access, budget: profile, textRules: cfg.AgentLogicRules,
		scope: budgetEffectScope(rq, binding, access, profile)}
	if profile != nil {
		colors := configuredBudgetColors(cfg.AgentStyleRules, rulePreviewScope(cfg, datasetID))
		sample.budgetColors = &colors
		sample.budgetShape = fingerprint(struct {
			Config  engine.Config
			Dataset string
			Columns []engine.Column
		}{cfg, datasetID, result.Columns})
	}
	return sample, nil
}

func (s *Server) verifyEffectSample(rq *request, sample effectSample) error {
	id := sample.table.ID
	binding, found := s.resolveTable(rq.tenant, id)
	if !found || binding.Disabled || (sample.sourceScope != "" && sample.sourceScope != budgetEffectScope(rq, binding, sample.access, &budgetProfile{})) || fingerprint(binding.Table) != fingerprint(sample.table) ||
		fingerprint(rq.userDataGrants()[id]) != fingerprint(sample.access) ||
		(sample.budget != nil && budgetEffectScope(rq, binding, sample.access, sample.budget) != sample.scope) {
		return denied()
	}
	return nil
}

func (sample effectSample) modelData() body {
	columns := make([]body, 0, len(sample.Columns))
	for _, column := range sample.Columns {
		columns = append(columns, body{"field": column.Field, "label": column.Label, "type": column.Type})
	}
	rows := make([]map[string]any, 0, len(sample.Rows))
	for _, row := range sample.Rows {
		rows = append(rows, row.Data)
	}
	return body{"dataset": sample.name, "columns": columns, "rows": rows}
}

func rulePreviewScope(cfg engine.Config, datasetID string) string {
	if cfg.Datasets == nil {
		return engine.LegacyDatasetID
	}
	return datasetID
}

func effectRule(optimization engine.RuleOptimization, scopeID string) body {
	logic, style := optimization.CardsForDataset(scopeID)
	if len(logic)+len(style) == 0 {
		return nil
	}
	instructions := func(cards []engine.RuleCard) []string {
		out := make([]string, 0, len(cards))
		for _, card := range cards {
			out = append(out, card.Instruction)
		}
		return out
	}
	out := body{"logic": instructions(logic), "style": instructions(style)}
	// The summary can describe other datasets or a proposal that review
	// discarded. In those cases only the resolved, scoped cards guide execution.
	if len(logic) == len(optimization.LogicCards) && len(style) == len(optimization.StyleCards) &&
		len(optimization.Conflicts) == 0 && len(optimization.ValidationNotes) == 0 && optimization.Summary != "" {
		out["summary"] = optimization.Summary
	}
	return out
}

func publishedEffectRules(cfg engine.Config) engine.RuleOptimization {
	if cfg.RuleOptimization != nil && currentRuleOptimization(*cfg.RuleOptimization, cfg.AgentLogicRules, cfg.AgentStyleRules, cfg.RuleDatasetIDs()) {
		return *cfg.RuleOptimization
	}
	cards := func(drafts []engine.AgentRule) []engine.RuleCard {
		out := make([]engine.RuleCard, 0, len(drafts))
		for _, draft := range drafts {
			if draft.Enabled && strings.TrimSpace(draft.Instruction) != "" {
				out = append(out, engine.RuleCard{Title: draft.Name, Instruction: draft.Instruction,
					RuleDatasetScope: draft.RuleDatasetScope, SourceRuleIDs: []string{draft.RuleID}})
			}
		}
		return out
	}
	return engine.RuleOptimization{LogicCards: cards(cfg.AgentLogicRules), StyleCards: cards(cfg.AgentStyleRules)}
}

func (s *Server) runEffectPreview(ctx context.Context, operation string, payload body, samples int) (*ruleAgentPreview, error) {
	if s.piAgent == nil {
		return nil, issue(503, "PI_NOT_CONFIGURED", "当前环境尚未启用效果预览服务", "")
	}
	preview := new(ruleAgentPreview)
	if err := s.piAgent.run(ctx, operation, payload, preview, func() error {
		if preview.Verification != nil || !preview.validate(samples) {
			return invalidPiOutput()
		}
		return nil
	}); err != nil {
		return nil, err
	}
	preview.Notes = slices.DeleteFunc(preview.Notes, previewImplementationNote.MatchString)
	return preview, nil
}

func samplePreviewFallback() *processingFallback {
	return &processingFallback{Mode: "sample-only", Message: "效果暂未生成，当前展示按数据范围和筛选条件读取的样本。"}
}

func oraclePreviewFallback() *processingFallback {
	return &processingFallback{Mode: "oracle-only", Message: "效果暂未完整生成，当前展示 Oracle 复算数据和可用结论。"}
}

// conclusionPreviewFallback describes the result available in a conclusion-only view.
func conclusionPreviewFallback(fallback *processingFallback) *processingFallback {
	if fallback == nil {
		return nil
	}
	value := *fallback
	if value.Mode == "oracle-only" {
		value.Message = "结论暂未完整生成，当前展示可用的 Oracle 复算结论。"
	} else {
		value.Message = "本次预览暂未生成结论。"
	}
	return &value
}

func (s *Server) renderDatasetEffect(rq *request, sample effectSample, name, design string, rule body, cacheScope string, sampleOnly bool, recheck func() error) (ruleEffectResult, error) {
	ctx := rq.r.Context()
	var budget *budgetScriptDataset
	var err error
	budgetItem, err := s.previewBudgetInput(rq, sample)
	if err != nil {
		return ruleEffectResult{}, err
	}
	if !sampleOnly && sample.plannedPreview == nil && sample.analysis == nil {
		budget, err = s.prepareBudgetScript(rq, sample, "1", "", rule)
		if err != nil {
			return ruleEffectResult{}, err
		}
	}
	if err := rq.tx.Commit(ctx); err != nil {
		return ruleEffectResult{}, err
	}
	var preview *ruleAgentPreview
	var fallback *processingFallback
	if sample.analysis != nil && sample.plannedPreview == nil {
		if err := s.runSampleAuthor(ctx, &sample, rq.tenant.ID+"/"+sample.scope, budgetItem); err != nil {
			return ruleEffectResult{}, err
		}
	}
	switch {
	case sample.plannedPreview != nil:
		preview = sample.plannedPreview
	case sampleOnly:
		fallback = samplePreviewFallback()
	case budget != nil:
		preview, err = s.runVerifiedEffect(ctx, sample.name, design, []*budgetScriptDataset{budget}, cacheScope)
	case len(sample.Rows) != 0 && (rule != nil || strings.TrimSpace(design) != ""):
		payload := sample.modelData()
		payload["scene"], payload["analysisMarkdown"], payload["rule"] = name, design, rule
		preview, err = s.runEffectPreview(ctx, "preview", payload, len(sample.Rows))
	}
	if err != nil {
		if ctx.Err() != nil || !recoverablePiFailure(err) {
			return ruleEffectResult{}, err
		}
		if budget != nil {
			preview = oracleOnlyBudgetPreview(sample.name, []*budgetScriptDataset{budget})
			fallback = oraclePreviewFallback()
		} else {
			fallback = samplePreviewFallback()
		}
	}
	if err := recheck(); err != nil {
		return ruleEffectResult{}, err
	}
	if err := s.verifyEffectSample(rq, sample); err != nil {
		return ruleEffectResult{}, err
	}
	if preview != nil && preview.Verification != nil {
		for i := range preview.Verification.Datasets {
			preview.Verification.Datasets[i].setRulePreviewConclusions(sample.budgetViews)
		}
	}
	card := ruleEffectCard{Preview: preview, SampleCount: len(sample.Rows), Truncated: sample.Truncated, ScanLimited: sample.ScanLimited}
	sampleKind := "source"
	if sample.analysis != nil {
		sampleKind = "processed"
		card.SourceRowCount, card.ScriptSHA256 = sample.analysisCount, sample.analysis.SHA256
	} else if sample.groupResult != nil {
		sampleKind = "grouped"
	} else if sample.rowResult != nil {
		sampleKind = "processed"
	}
	return ruleEffectResult{ruleEffectCard: card, Sample: body{"columns": sample.Columns, "rows": sample.Rows},
		contribution: sample.contribution, SampleKind: sampleKind, RowResult: sample.rowResult, GroupResult: sample.groupResult, Fallback: fallback}, nil
}

// previewBudgetInput captures the database-side verification while the sample
// transaction is open. Other dataset types require only their authorized rows.
func (s *Server) previewBudgetInput(rq *request, sample effectSample) (*packageReleaseInput, error) {
	if sample.analysis == nil || sample.analysis.Plan.Contract != budgetPackageContract {
		return nil, nil
	}
	id := sample.analysis.DatasetID
	if id == "" {
		id = engine.LegacyDatasetID
	}
	rule := sample.analysisSpec
	if rule == nil {
		rule = body{}
	}
	input, err := s.budgetAuthorInput(rq, sample, *sample.analysis, rule, id)
	return &input, err
}

// runSampleAuthor trials the actual dataset script before its results can enter
// either preview cache. Published Oracle scripts retain their independent check.
func (s *Server) runSampleAuthor(ctx context.Context, sample *effectSample, scope string, budget *packageReleaseInput) error {
	spec := *sample.analysis
	if budget == nil {
		script, result, err := s.prepareAnalysis(ctx, spec, sample.analysisSpec, scope, analysisRows(spec.Plan.Fields, sample.Rows))
		if err != nil {
			return err
		}
		sample.analysis = &script
		return sample.presentAnalysis(result)
	}
	if spec.Source == "" {
		pkg, err := s.generateBudgetPackage(ctx, []packageReleaseInput{*budget})
		if err != nil {
			return err
		}
		spec = pkg.Scripts[0]
	} else if _, err := s.executePackageScript(ctx, spec, budget.input.ID, budget.input.Rows, budget.input.expected); err != nil {
		return err
	}
	sample.analysis, sample.analysisCount = &spec, new(len(sample.Rows))
	dataset := presentBudgetDataset(budget.input, spec.Views, spec.GapColors)
	sample.plannedPreview = &ruleAgentPreview{Title: sample.name, SampleRows: []int{}, Notes: []string{},
		Verification: &verifiedBudgetEffect{ScriptSHA256: spec.SHA256, Datasets: []verifiedBudgetDataset{dataset}}}
	return nil
}

func (s *Server) publishedEffectUnit(rq *request, ref reference) (*version, engine.Config, error) {
	if !rq.canAccessReference(ref) {
		return nil, engine.Config{}, denied()
	}
	snapshot := ref.snapshot(rq.tenant)
	if snapshot == nil {
		return nil, engine.Config{}, missing()
	}
	cfg, err := engine.DecodeConfig(snapshot.Config)
	if err == nil && !s.sceneConfigAccess(rq, cfg, false) {
		err = denied()
	}
	return snapshot, cfg, err
}

func (s *Server) savePublishedRulePreview(rq *request, kind, code string) (any, int, error) {
	if rq.objectAccess(rq.tenant.Resources["scenes"][code]) != "edit" {
		return nil, 0, denied()
	}
	var input struct {
		Version   int    `json:"version"`
		DatasetID string `json:"datasetId"`
	}
	if err := rq.decode(&input); err != nil {
		return nil, 0, err
	}
	if input.Version < 1 {
		return nil, 0, invalid("请选择发布版本", "/version")
	}
	version, cfg, err := s.publishedEffectUnit(rq, reference{kind, code, input.Version})
	if err != nil {
		return nil, 0, err
	}
	datasetID := input.DatasetID
	if datasetID == "" && len(cfg.Datasets) != 0 {
		datasetID = cfg.Datasets[0].DatasetID
	}
	selected, ok := cfg.ForDataset(datasetID)
	if !ok {
		return nil, 0, invalid("数据集不可用", "/datasetId")
	}
	binding, exists := s.resolveTable(rq.tenant, selected.DataScope.TableID)
	access, granted := rq.userDataGrants()[selected.DataScope.TableID]
	if !exists || binding.Disabled || !granted {
		return nil, 0, denied()
	}
	if kind == ruleConfigurations {
		rq.acceptRulePreviewActivity()
	}
	design := rulePreviewAnalysis(cfg, version.Config)
	scope, _ := publishedEffectScope(rq, selected, binding, access)
	key := sceneEffectCardKey{tenant: rq.tenant.ID, scene: code, version: input.Version, dataset: datasetID,
		config: version.RulePackage.cardConfig(effectCardConfig(cfg, design), datasetID), scope: scope}
	if stored, err := key.load(rq.r.Context(), rq.tx); err != nil {
		return nil, 0, err
	} else if stored != nil && (stored.Preview != nil || stored.SampleCount == 0) {
		if spec := version.RulePackage.script(datasetID); spec != nil {
			stored.explainPlan(spec.Plan)
		}
		if err := rulePreviewActivity(rq.r.Context(), "cached", "已读取该版本保存的效果预览。"); err != nil {
			return nil, 0, err
		}
		if kind == ruleConfigurations {
			stored.Preview = previewConclusions(stored.Preview)
		}
		return stored, 200, nil
	}
	scopeID := rulePreviewScope(cfg, datasetID)
	rules := publishedEffectRules(cfg)
	if rules.HasConflictForDataset(scopeID, cfg.AgentLogicRules, cfg.AgentStyleRules) {
		return nil, 0, badConfig("/optimization", "此版本的数据集有待确认的规则冲突")
	}
	_ = http.NewResponseController(rq.w).SetWriteDeadline(time.Now().Add(datasetAuthoringBudget(1)))
	if err := rulePreviewActivity(rq.r.Context(), "executing", fmt.Sprintf("正在生成第 %d 版的效果预览。", input.Version)); err != nil {
		return nil, 0, err
	}
	sample, err := s.collectEffectSample(rq, cfg, datasetID, rulePreviewSampleSize)
	if err != nil {
		return nil, 0, err
	}
	if version.RulePackage.script(datasetID) == nil {
		if _, err := s.configureDatasetAuthor(rq.r.Context(), cfg, datasetID, design, &sample); err != nil {
			return nil, 0, err
		}
	}
	if err := s.applyPublishedPreview(rq.r.Context(), datasetID, &sample, version.RulePackage); err != nil {
		return nil, 0, err
	}
	datasetRule := effectRule(rules, scopeID)
	if datasetRule == nil && strings.TrimSpace(design) == "" {
		design = "依据采样范围，概括一至三项最有依据的业务观察。"
	}
	rq.r = rq.r.WithContext(s.withAdminPiSession(rq, piRulePreview, kind, code, "published", strconv.Itoa(input.Version)))
	cacheScope := fingerprint([]string{"published", kind, code, strconv.Itoa(input.Version)})
	result, err := s.renderDatasetEffect(rq, sample, cfg.Name, design, datasetRule, cacheScope, false, func() error {
		if err := s.reloadPreviewAccess(rq); err != nil {
			return err
		}
		if rq.objectAccess(rq.tenant.Resources["scenes"][code]) != "edit" {
			return denied()
		}
		current, _, err := s.publishedEffectUnit(rq, reference{kind, code, input.Version})
		if err == nil && !sameDraft(current.Config, version.Config) {
			return issue(409, "VERSION_CONFLICT", "分析单元版本已更新，请刷新预览", "")
		}
		return err
	})
	if err != nil {
		return nil, 0, err
	}
	if script := version.RulePackage.script(datasetID); script != nil {
		result.explainPlan(script.Plan)
	}
	if result.Fallback != nil {
		if kind == ruleConfigurations {
			result = result.conclusionProjection()
		}
		return result, 200, nil
	}
	if err := key.save(rq.r.Context(), s.store.db, result.ruleEffectCard); err != nil {
		return nil, 0, err
	}
	stored, err := key.load(rq.r.Context(), s.store.db)
	if stored != nil && kind == ruleConfigurations {
		stored.Preview = previewConclusions(stored.Preview)
	}
	return stored, 200, err
}

type topicEffectInput struct {
	Params        map[string]any  `json:"params"`
	DraftRevision int             `json:"draftRevision"`
	Config        json.RawMessage `json:"config"`
	Version       *int            `json:"version"`
}

func (topic topicConfig) normalizeEffectParams(input map[string]any) (map[string]any, error) {
	topic.SearchParameters = slices.Clone(topic.SearchParameters)
	for i := range topic.SearchParameters {
		topic.SearchParameters[i].Required = false
	}
	if topic.AutomaticSearch != nil {
		search := *topic.AutomaticSearch
		search.UnitParameters = slices.Clone(search.UnitParameters)
		for i := range search.UnitParameters {
			search.UnitParameters[i].Required = false
		}
		topic.AutomaticSearch = &search
	}
	return topic.normalizeSearch(nil, nil, input)
}

func (s *Server) collectTopicEffectSample(rq *request, topic topicConfig, cfg engine.Config, sectionCode, datasetID string,
	params map[string]any, limit int) (effectSample, error) {
	selected, ok := cfg.ForDataset(datasetID)
	if !ok {
		return effectSample{}, invalid("数据集不可用", "/datasetId")
	}
	selected.ParameterBindings = slices.Clone(selected.ParameterBindings)
	for i := range selected.ParameterBindings {
		selected.ParameterBindings[i].Required = false
	}
	grants := rq.userDataGrants()
	selected, applied, err := topic.datasetSearch(selected, sectionCode, datasetID, params, nil, s.automaticParameters(rq, selected, grants))
	if err != nil {
		return effectSample{}, err
	}
	return s.collectSelectedEffectSample(rq, cfg, selected, datasetID, applied, limit)
}

func (s *Server) resolveEffectTopic(rq *request, code string, input topicEffectInput) (topicConfig, error) {
	var topic topicConfig
	raw := input.Config
	if input.Version != nil && (code == "" || *input.Version < 1 || input.DraftRevision != 0 || len(raw) != 0) {
		return topic, invalid("请选择已有主题的一个发布版本作为预览来源", "/version")
	}
	if code != "" {
		obj := rq.tenant.Resources["topics"][code]
		if rq.objectAccess(obj) == "" {
			return topic, missing()
		}
		if rq.objectAccess(obj) != "edit" {
			return topic, denied()
		}
		if input.Version != nil {
			published := snapshot(rq.tenant, "topics", code, *input.Version)
			if published == nil {
				return topic, missing()
			}
			raw = published.Config
		} else {
			if err := checkRevision(obj, input.DraftRevision); err != nil {
				return topic, err
			}
			if len(raw) == 0 {
				raw = obj.Config
			}
		}
	} else if input.DraftRevision != 0 {
		return topic, denied()
	}
	if err := topicConfigShape(raw); err != nil {
		return topic, err
	}
	topic, _ = configDecode[topicConfig](raw)
	if len(topic.Sections) == 0 {
		return topic, badConfig("/config/sections", "至少需要一个分析单元")
	}
	for _, unit := range topic.Sections {
		if !rq.canAccessReference(unit.reference()) {
			return topic, sectionError(denied(), unit.Code, false)
		}
	}
	if err := topic.pinUnitVersions(rq.tenant); err != nil {
		return topic, err
	}
	if input.Version != nil {
		err := topic.validatePublishedUnifiedSearch(rq.tenant)
		return topic, err
	}
	err := topic.resolveUnifiedSearch(rq.tenant)
	return topic, err
}

type topicPreviewSample struct {
	SectionCode string          `json:"sectionCode"`
	Title       string          `json:"title"`
	DatasetID   string          `json:"datasetId"`
	Name        string          `json:"name"`
	Columns     []engine.Column `json:"columns"`
	Rows        []engine.Row    `json:"rows"`
}

func (sample effectSample) topicData(unit section, datasetID string) topicPreviewSample {
	rows := sample.Rows
	if rows == nil {
		rows = []engine.Row{}
	}
	return topicPreviewSample{SectionCode: unit.Code, Title: unit.Title, DatasetID: datasetID,
		Name: sample.name, Columns: sample.Columns, Rows: rows}
}

// Zero retained rows can be a query result, a bounded scan, or a rule decision.
func (sample effectSample) emptyPreviewNotice(unit string, sourceRows int) string {
	label := unit + " · " + sample.name
	switch {
	case sourceRows > 0:
		return label + "的本次样本经规则处理后没有保留记录。"
	case sample.ScanLimited || sample.Truncated:
		return label + "在本次已扫描的范围内没有匹配记录。"
	default:
		return label + "在当前数据范围和筛选条件下没有匹配记录。"
	}
}

func topicPreviewConclusionInputs(effect *verifiedBudgetEffect) (sections, outputs []body) {
	sections = []body{}
	positions := map[string]int{}
	outputs = make([]body, 0, len(effect.Datasets))
	for _, dataset := range effect.Datasets {
		position, found := positions[dataset.SectionCode]
		if !found {
			position = len(sections)
			positions[dataset.SectionCode] = position
			sections = append(sections, body{"sectionCode": dataset.SectionCode, "title": dataset.Unit, "datasets": []body{}})
		}
		output := body{"name": dataset.Name, "grain": dataset.Grain, "partial": dataset.Partial,
			"groups": dataset.Groups, "gapColors": dataset.GapColors, "conclusions": budgetConclusions(dataset.Groups, dataset.Views)}
		sections[position]["datasets"] = append(sections[position]["datasets"].([]body), output)
		outputs = append(outputs, output)
	}
	return sections, outputs
}

func (s *Server) addTopicPreviewConclusions(ctx context.Context, title string, effect *verifiedBudgetEffect, design serviceSkillDesign) (report *topicConclusionReport, unitErr, topicErr error) {
	sections, outputs := topicPreviewConclusionInputs(effect)
	report, unitErr, topicErr = s.produceTopicConclusions(ctx, title, design, budgetConclusionSkillID, sections)
	if unitErr == nil || recoverablePiFailure(unitErr) {
		for i, output := range outputs {
			effect.Datasets[i].Conclusions = output["conclusions"].([]body)
		}
	}
	return report, unitErr, topicErr
}

// cachedTopicPreview keeps the completed response and original sample time
// together. Partial stream frames and model fallbacks are never stored here.
type cachedTopicPreview struct {
	QueriedAt time.Time `json:"queriedAt"`
	Result    body      `json:"result"`
}

// topicEffectPreview reuses an authorized daily result or streams fresh evidence
// while the conclusions are generated. Only the final successful preview is cached.
func (s *Server) topicEffectPreview(rq *request, code string) (any, int, error) {
	started := time.Now()
	timing := new(topicPreviewTiming)
	ctx := context.WithValue(rq.r.Context(), topicPreviewTimingKey{}, timing)
	rq.r = rq.r.WithContext(ctx)
	rq.acceptPreviewStream()
	defer func() {
		var headers http.Header
		if rq.previewStream == nil || !rq.previewStream.started {
			headers = rq.w.Header()
		}
		timing.report(ctx, headers, rq.id, started)
	}()

	var input topicEffectInput
	if err := rq.decode(&input); err != nil {
		return nil, 0, err
	}
	topic, err := s.resolveEffectTopic(rq, code, input)
	if err != nil {
		return nil, 0, err
	}
	var params map[string]any
	if topic.hasSearchParameters() {
		if err := s.validateTopicSearch(rq, topic); err != nil {
			return nil, 0, err
		}
		params, err = topic.normalizeEffectParams(input.Params)
		if err != nil {
			return nil, 0, err
		}
	}
	cache := s.topicCacheEntry(rq, started, topic, code, nil, params, "effect-preview-conclusions", processedCacheVersion, input.Version)
	var cached cachedTopicPreview
	if readDailyCache(cache.dailyCacheEntry, rq, &cached, nil) && cached.Result != nil {
		// Re-resolve the edit permission, effective versions and data grants
		// against live state before exposing previously authorized samples.
		if err := s.reloadPreviewAccess(rq); err != nil {
			return nil, 0, err
		}
		current, err := s.resolveEffectTopic(rq, code, input)
		if err != nil {
			return nil, 0, err
		}
		if cache.key != s.topicCacheEntry(rq, started, current, code, nil, params, "effect-preview-conclusions", processedCacheVersion, input.Version).key {
			return nil, 0, issue(409, "VERSION_CONFLICT", "主题配置或数据权限已变化，请刷新预览", "")
		}
		cached.Result["cachedAt"] = cached.QueriedAt
		return cached.Result, 200, nil
	}
	ctx = s.withTopicPreviewPiSession(rq, code, input.Version)
	rq.r = rq.r.WithContext(ctx)
	const topicSampleLimit = 20
	_ = http.NewResponseController(rq.w).SetWriteDeadline(time.Now().Add(110 * time.Second))
	samples := []effectSample{}
	resolvedUnits := make([]json.RawMessage, 0, len(topic.Sections))
	var preview *ruleAgentPreview
	var fallback *processingFallback
	design := serviceSkillDesign{TopicDesign: topic.DesignMarkdown}
	hasOtherDatasets := false
	notices := []string{}
	completeInputs := true
	hasAuthored := false
	var plannedSummaries []string
	// Each unit's own outcome; the topic conclusion is written from these.
	unitOutcomes := make([]topicUnitConclusion, 0, len(topic.Sections))
	for _, unit := range topic.Sections {
		version, cfg, err := s.publishedEffectUnit(rq, unit.reference())
		if err != nil {
			return nil, 0, sectionError(err, unit.Code, false)
		}
		resolvedUnits = append(resolvedUnits, version.Config)
		rules := publishedEffectRules(cfg)
		unitDesign := rulePreviewAnalysis(cfg, version.Config)
		unitVersion := version.Version
		if cfg.AnalysisUnitVersion != 0 {
			unitVersion = cfg.AnalysisUnitVersion
		}
		design.Units = append(design.Units, serviceUnitDesign{
			SectionCode: unit.Code, Title: unit.Title, Version: unitVersion, Design: unitDesign,
		})
		unitInputs := []conclusionDatasetInput{}
		joint := map[string]*combinedGroup{}
		configured := sceneDatasets(cfg)
		_ = http.NewResponseController(rq.w).SetWriteDeadline(time.Now().Add(datasetAuthoringBudget(len(configured))))
		outcome := topicUnitConclusion{SectionCode: unit.Code, Unit: unit.Title, design: unitDesign}
		unitComplete := true
		if len(configured) == 0 {
			notices = append(notices, unit.Title+"尚未配置数据集。")
			outcome.Notes = append(outcome.Notes, "该单元尚未配置数据集。")
			completeInputs, unitComplete = false, false
		}
		for i, dataset := range configured {
			scopeID := rulePreviewScope(cfg, dataset.DatasetID)
			if rules.HasConflictForDataset(scopeID, cfg.AgentLogicRules, cfg.AgentStyleRules) {
				binding, _ := s.resolveTable(rq.tenant, dataset.TableID)
				name := effectDatasetName(dataset, binding.Table.Name, i)
				notices = append(notices, unit.Title+" · "+name+"有待确认的规则冲突。")
				outcome.Notes = append(outcome.Notes, "数据集「"+name+"」有待确认的规则冲突，未参与本次结论。")
				completeInputs, unitComplete = false, false
				continue
			}
			queryStarted := time.Now()
			artifact, proof, err := s.topicDatasetArtifact(rq, started, topic, unit, version, cfg, dataset, params, topicSampleLimit, unitDesign)
			timing.query += time.Since(queryStarted)
			if err != nil {
				return nil, 0, sectionError(err, unit.Code, false)
			}
			samples = append(samples, proof)
			hasAuthored = hasAuthored || artifact.Authored
			timing.datasets++
			timing.rows += len(artifact.Data.Rows)
			d := reportDataset(cfg, unit.Code, unit.Title, unitDesign, dataset.DatasetID, artifact.Data.Name)
			d.Partial, d.Columns = artifact.Truncated || artifact.ScanLimited, artifact.Data.Columns
			if artifact.ScanLimited && artifact.SourceRows > 0 {
				notices = append(notices, unit.Title+" · "+d.Name+"达到预览扫描上限，结果基于已读取的样本。")
			}
			if artifact.Budget != nil {
				if preview == nil {
					preview = &ruleAgentPreview{Title: topic.Name, Notes: []string{}, SampleRows: []int{}, Verification: &verifiedBudgetEffect{ScriptSHA256: artifact.ScriptHash}}
				} else {
					preview.Verification.ScriptSHA256 = ""
				}
				preview.Verification.Datasets = append(preview.Verification.Datasets, *artifact.Budget)
				if artifact.OracleOnly {
					fallback = oraclePreviewFallback()
				}
				timing.verified++
				d.addBudgetRows(artifact.Budget.Groups)
				d.Partial = d.Partial || artifact.Budget.Partial
			} else {
				hasOtherDatasets = true
				for _, row := range artifact.Data.Rows {
					d.Rows = append(d.Rows, row.Data)
				}
				if len(d.Rows) == 0 {
					sample := effectSample{name: d.Name, Result: engine.Result{Truncated: artifact.Truncated, ScanLimited: artifact.ScanLimited}}
					notices = append(notices, sample.emptyPreviewNotice(unit.Title, artifact.SourceRows))
					if artifact.SourceRows == 0 {
						outcome.Notes = append(outcome.Notes, "数据集「"+d.Name+"」在当前条件下没有数据。")
						completeInputs, unitComplete = false, false
					}
				}
				if artifact.Summary != nil && artifact.SourceRows > 0 {
					plannedSummaries = append(plannedSummaries, `<span class="heading">`+html.EscapeString(unit.Title+" · "+d.Name)+`</span>`+artifact.Summary.HTML)
				}
			}
			if err := artifact.Group.collect(joint, d, len(unitInputs)); err != nil {
				return nil, 0, err
			}
			unitInputs = append(unitInputs, d)
		}
		unitInputs = appendJointResults(unitInputs, joint)
		outcome.inputs = unitInputs
		outcome.Status = unitStatusFor(unitInputs, unitComplete)
		unitOutcomes = append(unitOutcomes, outcome)
	}
	if err := rq.tx.Commit(ctx); err != nil {
		return nil, 0, err
	}
	// Processed (non-budget) datasets build the topic conclusion from each unit's
	// conclusion; a unit without data is reported as a limitation, not a blocker.
	unitPath := hasOtherDatasets || hasAuthored && fallback == nil
	if !completeInputs && !unitPath {
		// The Oracle budget template still requires every configured dataset.
		design.TopicDesign = ""
		notices = append(notices, "主题输入不完整，本次未合成主题结论。")
	}
	var legacy *ruleAgentPreview
	var topicConclusion *topicConclusionReport
	var budgetConclusionErr, topicConclusionErr error
	// Unit conclusions run concurrently, then the topic synthesis: two model stages.
	processingBudget := 2 * piTopicReportBudget
	_ = http.NewResponseController(rq.w).SetWriteDeadline(time.Now().Add(processingBudget + 10*time.Second))
	processingCtx, stop := context.WithTimeout(ctx, processingBudget)
	defer stop()
	processingStarted := time.Now()
	if stream := rq.previewStream; err == nil && stream != nil && (preview != nil || hasOtherDatasets) {
		err = s.recheckTopicEffectAccess(rq, code, input, topic, resolvedUnits, samples)
		if err == nil {
			data := body{"preview": previewConclusions(preview), "notices": notices}
			if fallback != nil {
				data["fallback"] = conclusionPreviewFallback(fallback)
			}
			err = stream.sendData(data)
			if err == nil {
				timing.firstData = time.Since(started)
			}
		}
	}
	if err == nil {
		switch {
		case unitPath:
			if preview != nil {
				for i := range preview.Verification.Datasets {
					d := &preview.Verification.Datasets[i]
					d.setRulePreviewConclusions(d.Views)
				}
			}
			unitCtx, stopUnits := context.WithTimeout(processingCtx, piTopicReportBudget)
			err = s.writeUnitConclusions(unitCtx, unitOutcomes)
			stopUnits()
			if err != nil && ctx.Err() == nil {
				// The unit stage ran out of its share; keep what was written.
				err = nil
			}
			if err == nil {
				topicConclusion, topicConclusionErr = s.synthesizeTopicFromUnits(processingCtx, topic.Name, topic.DesignMarkdown, unitOutcomes)
				if topicConclusion != nil && !completeInputs {
					notices = append(notices, "部分单元本次没有完整数据，主题结论已注明相应限制。")
				}
			}
		case !completeInputs:
		case preview != nil && fallback == nil:
			topicConclusion, budgetConclusionErr, topicConclusionErr = s.addTopicPreviewConclusions(processingCtx, topic.Name, preview.Verification, design)
		case preview != nil && design.TopicDesign != "":
			sections, _ := topicPreviewConclusionInputs(preview.Verification)
			topicConclusion = collectTopicConclusionInput(design.TopicDesign, sections).verifiedSummary(topic.Name)
		}
	}
	timing.processing = time.Since(processingStarted)
	if err != nil {
		return nil, 0, err
	}
	for _, conclusionErr := range []error{budgetConclusionErr, topicConclusionErr} {
		if conclusionErr != nil && (ctx.Err() != nil || !recoverableBudgetPresentationFailure(conclusionErr)) {
			return nil, 0, conclusionErr
		}
	}
	if err := s.recheckTopicEffectAccess(rq, code, input, topic, resolvedUnits, samples); err != nil {
		return nil, 0, err
	}
	if topicConclusion == nil && len(plannedSummaries) > 0 {
		if legacy == nil {
			legacy = &ruleAgentPreview{Title: topic.Name, SampleRows: []int{}, Notes: []string{}}
		}
		legacy.HTML += strings.Join(plannedSummaries, "")
	}
	if preview == nil {
		preview, legacy = legacy, nil
	}
	result := body{"preview": previewConclusions(preview), "notices": notices}
	if unitPath && len(unitOutcomes) > 0 {
		result["unitConclusions"] = unitOutcomes
	}
	if topicConclusion != nil {
		result["topicConclusion"] = topicConclusion
	}
	if fallback == nil && (budgetConclusionErr != nil || topicConclusionErr != nil) {
		if preview != nil && preview.Verification != nil {
			fallback = oraclePreviewFallback()
		} else {
			fallback = samplePreviewFallback()
		}
	}
	if fallback != nil {
		result["fallback"] = conclusionPreviewFallback(fallback)
	}
	if budgetConclusionErr != nil {
		result["conclusionError"] = "结论暂未完整生成，可查看已有结论。"
	} else if topicConclusionErr != nil {
		result["conclusionError"] = "主题结论暂未生成，可查看已有的单元结论。"
	}
	if legacy != nil {
		result["otherPreview"] = legacy
	}
	if completeInputs && fallback == nil {
		cache.write(rq, cachedTopicPreview{QueriedAt: started.UTC(), Result: result})
	}
	return result, 200, nil
}

func (s *Server) recheckTopicEffectAccess(rq *request, code string, input topicEffectInput, topic topicConfig, resolvedUnits []json.RawMessage, samples []effectSample) error {
	if err := s.reloadPreviewAccess(rq); err != nil {
		return err
	}
	current, err := s.resolveEffectTopic(rq, code, input)
	if err != nil {
		return err
	}
	if !slices.Equal(current.Sections, topic.Sections) {
		return issue(409, "VERSION_CONFLICT", "分析单元版本已更新，请刷新预览", "")
	}
	for i, unit := range current.Sections {
		v, _, err := s.publishedEffectUnit(rq, unit.reference())
		if err != nil {
			return sectionError(err, unit.Code, false)
		}
		if !sameDraft(v.Config, resolvedUnits[i]) {
			return sectionError(issue(409, "VERSION_CONFLICT", "分析单元版本已更新，请刷新预览", ""), unit.Code, false)
		}
	}
	for _, sample := range samples {
		if err := s.verifyEffectSample(rq, sample); err != nil {
			return err
		}
	}
	return nil
}
