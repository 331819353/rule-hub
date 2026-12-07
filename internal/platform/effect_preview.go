package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	scope          string
	plannedPreview *ruleAgentPreview
	textRules      []engine.AgentRule
	rowResult      *rowPreviewResult
	groupResult    *groupCounts
	sourceScope    string
	defaultsKey    string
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

// collectEffectSample uses the configured catalog and legacy defaults when
// rule previews and release trials sample a dataset without caller input.
func (s *Server) collectEffectSample(rq *request, cfg engine.Config, datasetID string, limit int) (effectSample, error) {
	selected, ok := cfg.ForDataset(datasetID)
	if !ok {
		return effectSample{}, invalid("数据集不可用", "/datasetId")
	}
	selected, params, _, err := s.prepareUnitPreview(rq, cfg, selected, datasetID, nil)
	if err != nil {
		return effectSample{}, datasetProblem(err, cfg, datasetID)
	}
	selected, err = rulePreviewDefaultParameters(selected, params)
	if err != nil {
		return effectSample{}, err
	}
	sample, err := s.collectSelectedEffectSample(rq, cfg, selected, datasetID, params, limit)
	sample.defaultsKey = effectCardDefaultsKey(rq.tenant, cfg, datasetID)
	return sample, datasetProblem(err, cfg, datasetID)
}

// datasetProblem names the dataset whose source failed, so an operator can find
// the registration to fix without opening every dataset in the unit.
func datasetProblem(err error, cfg engine.Config, datasetID string) error {
	var p *problem
	if err == nil || !errors.As(err, &p) {
		return err
	}
	switch p.Status {
	case 409, 422, 503, 504:
	default:
		return err
	}
	name := ""
	for _, dataset := range cfg.Datasets {
		if dataset.DatasetID == datasetID && dataset.Name != "" {
			name = dataset.Name
			break
		}
	}
	if name == "" {
		return err
	}
	named := *p
	named.Message = "数据集「" + name + "」：" + p.Message
	return &named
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
	sample := effectSample{Result: result, table: binding.Table, name: name, access: access, textRules: cfg.AgentLogicRules,
		scope: effectCardScope(binding.Table, access)}
	return sample, nil
}

// sourceEffectScope binds a sample to the table, the reader's grant and the
// source connection, so a changed connection invalidates cached results.
func sourceEffectScope(rq *request, binding registeredTable, access grant) string {
	return fingerprint([]string{"source-scope-v1", effectCardScope(binding.Table, access), fingerprint(rq.tenant.Sources[binding.Table.SourceID])})
}

func (s *Server) verifyEffectSample(rq *request, sample effectSample) error {
	id := sample.table.ID
	binding, found := s.resolveTable(rq.tenant, id)
	if !found || binding.Disabled || (sample.sourceScope != "" && sample.sourceScope != sourceEffectScope(rq, binding, sample.access)) || fingerprint(binding.Table) != fingerprint(sample.table) ||
		fingerprint(rq.userDataGrants()[id]) != fingerprint(sample.access) {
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

// publishedEffectRules returns the rules that execute: the polish result when it
// is current (its conflicts are comments, and conflicted drafts without a card
// run as written), otherwise the drafts as written. A stale or missing polish
// result never stops the drafts.
func publishedEffectRules(cfg engine.Config) engine.RuleOptimization {
	if cfg.RuleOptimization != nil &&
		currentRuleOptimization(*cfg.RuleOptimization, cfg.AgentLogicRules, cfg.AgentStyleRules, cfg.RuleDatasetIDs()) {
		return executedRuleOptimization(*cfg.RuleOptimization, cfg.AgentLogicRules, cfg.AgentStyleRules)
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
		if !preview.validate(samples) {
			return invalidPiOutput()
		}
		// An answer that says nothing is rejected here, so the run is retried
		// with contract feedback instead of storing a blank card. The platform
		// never writes the text itself.
		if preview.empty() {
			return emptyPiResult()
		}
		return nil
	}); err != nil {
		return nil, err
	}
	preview.Notes = slices.DeleteFunc(preview.Notes, previewImplementationNote.MatchString)
	return preview, nil
}

// datasetEffectNeedsWriter reports whether this dataset card still needs the
// writer's conclusion. Rows without text always get one, so a script that only
// processes data cannot leave the author with a blank card. A card that applies
// no rule (sampleOnly), has no rows, or belongs to a rule configuration, whose
// text is the unit conclusion over every dataset, asks for no text.
func datasetEffectNeedsWriter(planned *ruleAgentPreview, rows int, sampleOnly, processOnly bool) bool {
	if sampleOnly || rows == 0 {
		return false
	}
	if planned != nil && !planned.empty() {
		return false
	}
	return !processOnly
}

// empty reports a rendering without text, without a note and without a cited
// sample row, so the author would only see a blank panel.
func (preview *ruleAgentPreview) empty() bool {
	return strings.TrimSpace(preview.HTML) == "" && len(preview.SampleRows) == 0 && len(preview.Notes) == 0
}

func emptyPiResult() *problem {
	return issue(502, "PI_EMPTY_RESULT", "分析模型未产出可展示的结论（没有正文、要点或样例行）", "")
}

func samplePreviewFallback() *processingFallback {
	return &processingFallback{Mode: "sample-only", Message: "效果暂未生成，当前展示按数据范围和筛选条件读取的样本。"}
}

// conclusionPreviewFallback describes the result available in a conclusion-only view.
func conclusionPreviewFallback(fallback *processingFallback) *processingFallback {
	if fallback == nil {
		return nil
	}
	value := *fallback
	value.Message = "本次预览暂未生成结论。"
	return &value
}

// renderDatasetEffect finishes one dataset's preview: it runs an authored
// script when the plan has one, then asks Pi to write the dataset's own
// effect text. A script that only processes data (dataOnly) never writes text
// itself, so an empty pre-rendered card is not a result: the writer is asked to
// describe the processed rows. sampleOnly skips the writer because no rule was
// applied, and processOnly (a rule configuration's dataset card) leaves the text
// to the unit conclusion. Both only apply where the card has no text of its own.
func (s *Server) renderDatasetEffect(rq *request, sample effectSample, name, design string, rule body, cacheScope string, sampleOnly, processOnly bool, recheck func() error) (ruleEffectResult, error) {
	ctx := rq.r.Context()
	var err error
	if err := rq.tx.Commit(ctx); err != nil {
		return ruleEffectResult{}, err
	}
	var preview *ruleAgentPreview
	var fallback *processingFallback
	if sample.analysis != nil && sample.plannedPreview == nil {
		if err := s.runSampleAuthor(ctx, &sample, rq.tenant.ID+"/"+sample.scope); err != nil {
			return ruleEffectResult{}, err
		}
	}
	describe := func() error {
		// Without rules or an authored design the default business-operations
		// design still gives the sample a meaningful preview.
		payload := sample.modelData()
		payload["scene"], payload["analysisMarkdown"], payload["rule"] = name, unitDesignOrDefault(design), rule
		preview, err = s.runEffectPreview(ctx, "preview", payload, len(sample.Rows))
		return err
	}
	switch {
	case sample.plannedPreview != nil && !sample.plannedPreview.empty():
		preview = sample.plannedPreview
	case sampleOnly:
		fallback = samplePreviewFallback()
	case datasetEffectNeedsWriter(sample.plannedPreview, len(sample.Rows), sampleOnly, processOnly):
		err = describe()
	}
	if err != nil {
		if ctx.Err() != nil || !recoverablePiFailure(err) {
			return ruleEffectResult{}, err
		}
		fallback = samplePreviewFallback()
	}
	if err := recheck(); err != nil {
		return ruleEffectResult{}, err
	}
	if err := s.verifyEffectSample(rq, sample); err != nil {
		return ruleEffectResult{}, err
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

// runSampleAuthor trials the actual dataset script before its results can enter
// either preview cache.
func (s *Server) runSampleAuthor(ctx context.Context, sample *effectSample, scope string) error {
	spec := *sample.analysis
	script, result, err := s.prepareAnalysis(ctx, spec, sample.analysisSpec, scope, analysisRows(spec.Plan.Fields, sample.Rows))
	if err != nil {
		return err
	}
	sample.analysis = &script
	return sample.presentAnalysis(result)
}

// topicEffectUnit resolves the configuration a topic preview runs for one
// section: the bound published version, or with useDrafts the latest saved
// drafts. A draft has no published scripts, so its datasets are processed by
// scripts authored for this preview. A section whose rules have no draft
// falls back to its published version.
func (s *Server) topicEffectUnit(rq *request, unit section, useDrafts bool) (*version, engine.Config, error) {
	ref := unit.reference()
	if !useDrafts {
		return s.publishedEffectUnit(rq, ref)
	}
	if !rq.canAccessReference(ref) {
		return nil, engine.Config{}, denied()
	}
	obj := rq.tenant.Resources[ref.Kind][ref.Code]
	if obj == nil || obj.DeletedAt != nil {
		return s.publishedEffectUnit(rq, ref)
	}
	raw := obj.Config
	if ref.Kind == ruleConfigurations {
		var err error
		if raw, err = previewRuleConfig(rq.tenant, ref.Code, obj.Config); err != nil {
			return nil, engine.Config{}, err
		}
	}
	cfg, err := engine.DecodeConfig(raw)
	if err == nil && !s.sceneConfigAccess(rq, cfg, false) {
		err = denied()
	}
	return &version{Config: raw}, cfg, err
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
	scope := effectCardScope(binding.Table, access)
	config := effectCardSampleConfig(effectCardConfig(cfg, design), effectCardDefaultsKey(rq.tenant, cfg, datasetID))
	key := sceneEffectCardKey{tenant: rq.tenant.ID, scene: code, version: input.Version, dataset: datasetID,
		config: version.RulePackage.cardConfig(config, datasetID), scope: scope}
	// A version published with the removed budget template cannot be previewed
	// or re-executed; it must be republished through the generic flow.
	if spec := version.RulePackage.script(datasetID); spec != nil && spec.legacyBudget() || spec == nil && version.RulePackage.legacyBudget() {
		return nil, 0, republishRequired()
	}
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
	// A blank design gets the default business-operations design when rendered.
	datasetRule := effectRule(rules, scopeID)
	rq.r = rq.r.WithContext(s.withAdminPiSession(rq, piRulePreview, kind, code, "published", strconv.Itoa(input.Version)))
	cacheScope := fingerprint([]string{"published", kind, code, strconv.Itoa(input.Version)})
	result, err := s.renderDatasetEffect(rq, sample, cfg.Name, design, datasetRule, cacheScope, false, false, func() error {
		if err := s.reloadPreviewAccess(rq); err != nil {
			return err
		}
		if rq.objectAccess(rq.tenant.Resources["scenes"][code]) != "edit" {
			return denied()
		}
		current, currentConfig, err := s.publishedEffectUnit(rq, reference{kind, code, input.Version})
		if err == nil && (!sameDraft(current.Config, version.Config) || sample.defaultsKey != effectCardDefaultsKey(rq.tenant, currentConfig, datasetID)) {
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
	// UseDrafts previews every unit with its latest saved rule draft and the
	// analysis unit's latest draft instead of the published versions the topic
	// binds. Nothing is published or rebound; the result is never cached.
	UseDrafts bool `json:"useDrafts,omitempty"`
}

// normalizeEffectParams applies the current catalog defaults without making a
// preview depend on inputs that callers must supply to the published API.
func (topic topicConfig) normalizeEffectParams(input map[string]any, assets map[string]parameterAsset) (map[string]any, error) {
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
	return topic.normalizeSearchWithPreviewDefaults(nil, nil, input, assets)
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
		params, err = topic.normalizeEffectParams(input.Params, rq.tenant.ParameterAssets)
		if err != nil {
			return nil, 0, err
		}
	}
	cache := s.topicCacheEntry(rq, started, topic, code, nil, params, "effect-preview-analysis", processedCacheVersion, input.Version)
	var cached cachedTopicPreview
	// A draft preview reflects unsaved-to-release edits, so it never reads or
	// writes the topic cache, whose key only names the bound versions.
	if !input.UseDrafts && readDailyCache(cache.dailyCacheEntry, rq, &cached, nil) && cached.Result != nil {
		// Re-resolve the edit permission, effective versions and data grants
		// against live state before exposing previously authorized samples.
		if err := s.reloadPreviewAccess(rq); err != nil {
			return nil, 0, err
		}
		current, err := s.resolveEffectTopic(rq, code, input)
		if err != nil {
			return nil, 0, err
		}
		if cache.key != s.topicCacheEntry(rq, started, current, code, nil, params, "effect-preview-analysis", processedCacheVersion, input.Version).key {
			return nil, 0, issue(409, "VERSION_CONFLICT", "主题配置或数据权限已变化，请刷新预览", "")
		}
		cached.Result["cachedAt"] = cached.QueriedAt
		return cached.Result, 200, nil
	}
	ctx = s.withTopicPreviewPiSession(rq, code, input.Version)
	rq.r = rq.r.WithContext(ctx)
	// A topic preview concludes over the complete matching data, like the
	// published conclusion service, up to the same local scan limit. Only rule
	// configuration previews work on a bounded sample (rulePreviewSampleSize).
	const topicSampleLimit = dbconnection.MaxLocalResultRows
	_ = http.NewResponseController(rq.w).SetWriteDeadline(time.Now().Add(110 * time.Second))
	samples := []effectSample{}
	resolvedUnits := make([]json.RawMessage, 0, len(topic.Sections))
	notices := []string{}
	completeInputs := true
	// Each unit's own outcome; the topic conclusion is written from these.
	unitOutcomes := make([]topicUnitConclusion, 0, len(topic.Sections))
	for _, unit := range topic.Sections {
		version, cfg, err := s.topicEffectUnit(rq, unit, input.UseDrafts)
		if err != nil {
			return nil, 0, sectionError(err, unit.Code, false)
		}
		resolvedUnits = append(resolvedUnits, version.Config)
		unitDesign := rulePreviewAnalysis(cfg, version.Config)
		// The unit's conclusion is written from the raw scoped rows of its
		// datasets, its design and its rules as authored; nothing is reduced
		// by a processing script first.
		job := &unitAnalysisJob{title: unit.Title, design: unitDesign, logic: cfg.AgentLogicRules, style: cfg.AgentStyleRules}
		configured := sceneDatasets(cfg)
		_ = http.NewResponseController(rq.w).SetWriteDeadline(time.Now().Add(datasetAuthoringBudget(len(configured))))
		outcome := topicUnitConclusion{SectionCode: unit.Code, Unit: unit.Title, design: unitDesign, analysis: job}
		unitComplete := true
		if len(configured) == 0 {
			notices = append(notices, unit.Title+"尚未配置数据集。")
			outcome.Notes = append(outcome.Notes, "该单元尚未配置数据集。")
			completeInputs, unitComplete = false, false
		}
		for i, dataset := range configured {
			binding, _ := s.resolveTable(rq.tenant, dataset.TableID)
			name := effectDatasetName(dataset, binding.Table.Name, i)
			queryStarted := time.Now()
			sample, err := s.topicRawSample(rq, topic, unit, cfg, dataset, params, topicSampleLimit)
			timing.query += time.Since(queryStarted)
			if err != nil {
				if !degradableDatasetError(ctx, err) {
					return nil, 0, sectionError(err, unit.Code, false)
				}
				// One unreachable source or stale registration only removes this
				// dataset; the unit and topic continue without it.
				failure := newDatasetFailure(dataset.DatasetID, name, err)
				outcome.Failures = append(outcome.Failures, failure)
				outcome.Notes = append(outcome.Notes, failure.note())
				notices = append(notices, unit.Title+" · "+failure.note())
				job.missing = append(job.missing, "「"+name+"」（读取失败："+datasetFailureSummary(err)+"）")
				completeInputs, unitComplete = false, false
				continue
			}
			samples = append(samples, sample)
			timing.datasets++
			timing.rows += len(sample.Rows)
			if sample.ScanLimited && len(sample.Rows) > 0 {
				notices = append(notices, unit.Title+" · "+name+"达到预览扫描上限，结论基于已读取的数据。")
			}
			if len(sample.Rows) == 0 {
				notices = append(notices, sample.emptyPreviewNotice(unit.Title, 0))
				outcome.Notes = append(outcome.Notes, "数据集「"+name+"」在当前条件下没有数据。")
				completeInputs, unitComplete = false, false
			}
			job.add(unit.Code, unit.Title, rulePreviewScope(cfg, dataset.DatasetID), name, sample)
		}
		outcome.inputs = job.inputs
		outcome.Status = unitStatusFor(job.inputs, unitComplete)
		if len(outcome.Failures) > 0 && len(job.inputs) == 0 {
			// Nothing of this unit could be read: failed, not merely missing data.
			outcome.Status = unitStatusFailed
		}
		unitOutcomes = append(unitOutcomes, outcome)
	}
	if err := rq.tx.Commit(ctx); err != nil {
		return nil, 0, err
	}
	var legacy *ruleAgentPreview
	var topicConclusion *topicConclusionReport
	var topicConclusionErr error
	// Unit conclusions run concurrently, then the topic synthesis: two model stages.
	processingBudget := 2 * piTopicReportBudget
	_ = http.NewResponseController(rq.w).SetWriteDeadline(time.Now().Add(processingBudget + 10*time.Second))
	processingCtx, stop := context.WithTimeout(ctx, processingBudget)
	defer stop()
	processingStarted := time.Now()
	if stream := rq.previewStream; stream != nil && len(samples) > 0 {
		err = s.recheckTopicEffectAccess(rq, code, input, topic, resolvedUnits, samples)
		if err == nil {
			err = stream.sendData(body{"preview": nil, "notices": notices})
			if err == nil {
				timing.firstData = time.Since(started)
			}
		}
	}
	if err == nil {
		// Every unit writes its own conclusion from its datasets, design and
		// rules; the topic conclusion is written from those. A unit without data
		// is reported as a limitation, not a blocker.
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
	}
	timing.processing = time.Since(processingStarted)
	if err != nil {
		return nil, 0, err
	}
	if topicConclusionErr != nil && (ctx.Err() != nil || !recoverableConclusionFailure(topicConclusionErr)) {
		return nil, 0, topicConclusionErr
	}
	if err := s.recheckTopicEffectAccess(rq, code, input, topic, resolvedUnits, samples); err != nil {
		return nil, 0, err
	}
	result := body{"preview": previewConclusions(legacy), "notices": notices}
	if len(unitOutcomes) > 0 {
		result["unitConclusions"] = unitOutcomes
	}
	if topicConclusion != nil {
		result["topicConclusion"] = topicConclusion
	}
	var fallback *processingFallback
	if topicConclusionErr != nil {
		fallback = samplePreviewFallback()
		result["fallback"] = conclusionPreviewFallback(fallback)
		result["conclusionError"] = "主题结论暂未生成，可查看已有的单元结论。"
	}
	if completeInputs && fallback == nil && !input.UseDrafts {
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
		v, _, err := s.topicEffectUnit(rq, unit, input.UseDrafts)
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

// topicRawSample reads one dataset of a topic unit with the topic's search
// parameters, the unit's data scope and filters applied and no rule
// processing. The sample also records the grant and source it was read under,
// so the preview can be refused if either changes before it is returned.
func (s *Server) topicRawSample(rq *request, topic topicConfig, unit section, cfg engine.Config, ds engine.Dataset, params map[string]any, limit int) (effectSample, error) {
	binding, found := s.resolveTable(rq.tenant, ds.TableID)
	access, ok := rq.userDataGrants()[ds.TableID]
	if !found || binding.Disabled || !ok || access.Revoked {
		return effectSample{}, denied()
	}
	sample, err := s.collectTopicEffectSample(rq, topic, cfg, unit.Code, ds.DatasetID, params, limit)
	if err != nil {
		return effectSample{}, datasetProblem(err, cfg, ds.DatasetID)
	}
	sample.table, sample.access, sample.sourceScope = binding.Table, access, sourceEffectScope(rq, binding, access)
	return sample, nil
}
