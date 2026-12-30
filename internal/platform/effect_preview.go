package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"rulehub/internal/dbconnection"
	"rulehub/internal/engine"
)

type effectSample struct {
	engine.Result
	table       engine.Table
	access      grant
	name        string
	scope       string
	sourceScope string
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

func effectCardScope(table engine.Table, access grant) string {
	canonical := func(ids []string) []string {
		if len(ids) == 0 {
			return nil
		}
		ids = slices.Clone(ids)
		slices.Sort(ids)
		return slices.Compact(ids)
	}
	access.Organizations = canonical(access.Organizations)
	access.Usable = canonical(access.Usable)
	access.Readable = canonical(access.Readable)
	return fingerprint(struct {
		Table  engine.Table
		Access grant
	}{table, access})
}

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
	return sample, datasetProblem(err, cfg, datasetID)
}

// datasetProblem 在读取失败的说明前写明数据集名称，便于在多数据集单元中定位。
// 引擎返回的参数与配置错误先转换为平台错误；权限、取消与内部错误保持原样，不附带名称。
func datasetProblem(err error, cfg engine.Config, datasetID string) error {
	var p *problem
	var execution *engine.Error
	if err == nil || !errors.As(err, &p) && !errors.As(err, &execution) {
		return err
	}
	if p == nil {
		p = asProblem(execution)
	}
	switch p.Status {
	case 400, 409, 422, 502, 503, 504:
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

func (s *Server) collectCompleteEffectDataset(rq *request, cfg engine.Config, datasetID string) (effectSample, *partialRead, error) {
	return s.collectCompleteEffectDatasetWithParams(rq, cfg, datasetID, nil)
}

func (s *Server) collectCompleteEffectDatasetWithParams(rq *request, cfg engine.Config, datasetID string, rawParams map[string]any) (effectSample, *partialRead, error) {
	selected, ok := cfg.ForDataset(datasetID)
	if !ok {
		return effectSample{}, nil, invalid("数据集不可用", "/datasetId")
	}
	selected, params, _, err := s.prepareUnitPreview(rq, cfg, selected, datasetID, rawParams)
	if err != nil {
		return effectSample{}, nil, datasetProblem(err, cfg, datasetID)
	}
	selected, err = rulePreviewDefaultParameters(selected, params)
	if err != nil {
		return effectSample{}, nil, err
	}
	sample, partial, err := s.collectCompleteSelectedDataset(rq, cfg, selected, datasetID, params)
	return sample, partial, datasetProblem(err, cfg, datasetID)
}

func (s *Server) collectCompleteSelectedDataset(rq *request, cfg, selected engine.Config, datasetID string, params map[string]any) (effectSample, *partialRead, error) {
	grants := rq.userDataGrants()
	partial := &partialRead{}
	var result engine.Result
	err := s.walkDataset(rq, selected, datasetID, grants, params, engine.Options{IncludeSourceKeys: true}, partial, func(batch engine.Result) error {
		if result.Columns == nil {
			result.Columns = batch.Columns
		}
		result.Rows = append(result.Rows, batch.Rows...)
		result.Examined += batch.Examined
		return nil
	})
	if err != nil {
		return effectSample{}, nil, err
	}
	if partial.PagesRead == 0 {
		partial = nil
	} else {
		result.Truncated = true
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
	return effectSample{
		Result:      result,
		table:       binding.Table,
		name:        name,
		access:      access,
		scope:       effectCardScope(binding.Table, access),
		sourceScope: sourceEffectScope(rq, binding, access),
	}, partial, nil
}

func (s *Server) collectSelectedEffectSample(rq *request, cfg, selected engine.Config, datasetID string, params map[string]any, limit int) (effectSample, error) {
	grants := rq.userDataGrants()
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
	return effectSample{
		Result: result,
		table:  binding.Table,
		name:   name,
		access: access,
		scope:  effectCardScope(binding.Table, access),
	}, nil
}

func sourceEffectScope(rq *request, binding registeredTable, access grant) string {
	return fingerprint([]string{"source-scope-v1", effectCardScope(binding.Table, access), fingerprint(rq.tenant.Sources[binding.Table.SourceID])})
}

func (s *Server) verifyEffectSample(rq *request, sample effectSample) error {
	id := sample.table.ID
	binding, found := s.resolveTable(rq.tenant, id)
	if !found || binding.Disabled || (sample.sourceScope != "" && sample.sourceScope != sourceEffectScope(rq, binding, sample.access)) ||
		fingerprint(binding.Table) != fingerprint(sample.table) ||
		fingerprint(rq.userDataGrants()[id]) != fingerprint(sample.access) {
		return denied()
	}
	return nil
}

func rulePreviewScope(cfg engine.Config, datasetID string) string {
	if cfg.Datasets == nil {
		return engine.LegacyDatasetID
	}
	return datasetID
}

// publishedEffectRules returns the effective rules to apply: the current polish
// result when present, otherwise the enabled drafts as cards.
func publishedEffectRules(cfg engine.Config) engine.RuleOptimization {
	if executed, ok := standingPolish(cfg.RuleOptimization, cfg.AgentLogicRules, cfg.AgentStyleRules, cfg.RuleDatasetIDs()); ok {
		return executed
	}
	return draftRuleOptimization(ruleDrafts{Logic: cfg.AgentLogicRules, Style: cfg.AgentStyleRules})
}

func samplePreviewFallback() *processingFallback {
	return &processingFallback{Mode: "sample-only", Message: "本次预览暂未生成结论。"}
}

func conclusionPreviewFallback(fallback *processingFallback) *processingFallback {
	if fallback == nil {
		return nil
	}
	value := *fallback
	value.Message = "本次预览暂未生成结论。"
	return &value
}

func (s *Server) previewGrantScope(rq *request, datasets []engine.Dataset) string {
	grants := rq.userDataGrants()
	scopes := make([]string, 0, len(datasets))
	for _, ds := range datasets {
		binding, ok := s.resolveTable(rq.tenant, ds.TableID)
		if !ok || binding.Disabled {
			scopes = append(scopes, ds.DatasetID+":unavailable")
			continue
		}
		access, granted := grants[ds.TableID]
		if !granted || access.Revoked {
			scopes = append(scopes, ds.DatasetID+":denied")
			continue
		}
		scopes = append(scopes, ds.DatasetID+":"+sourceEffectScope(rq, binding, access))
	}
	return fingerprint(scopes)
}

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

type topicEffectInput struct {
	// Type 预览对外接口的一种输出：data 或 chart；不填为结论。
	Type          string          `json:"type,omitempty"`
	Params        map[string]any  `json:"params"`
	DraftRevision int             `json:"draftRevision"`
	Config        json.RawMessage `json:"config"`
	Version       *int            `json:"version"`
	UseDrafts     bool            `json:"useDrafts,omitempty"`
	Refresh       bool            `json:"refresh,omitempty"`
}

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

func (s *Server) collectTopicCompleteDataset(rq *request, topic topicConfig, cfg engine.Config, sectionCode, datasetID string,
	params map[string]any, explicit map[string]bool) (effectSample, *partialRead, error) {
	selected, ok := cfg.ForDataset(datasetID)
	if !ok {
		return effectSample{}, nil, invalid("数据集不可用", "/datasetId")
	}
	selected.ParameterBindings = slices.Clone(selected.ParameterBindings)
	for i := range selected.ParameterBindings {
		selected.ParameterBindings[i].Required = false
	}
	grants := rq.userDataGrants()
	selected, applied, err := topic.datasetSearchWithExplicit(selected, sectionCode, datasetID, params, explicit, nil, s.automaticParameters(rq, selected, grants))
	if err != nil {
		return effectSample{}, nil, err
	}
	return s.collectCompleteSelectedDataset(rq, cfg, selected, datasetID, applied)
}

func (s *Server) collectTopicEffectSample(rq *request, topic topicConfig, cfg engine.Config, sectionCode, datasetID string,
	params map[string]any, explicit map[string]bool, limit int) (effectSample, error) {
	selected, ok := cfg.ForDataset(datasetID)
	if !ok {
		return effectSample{}, invalid("数据集不可用", "/datasetId")
	}
	selected.ParameterBindings = slices.Clone(selected.ParameterBindings)
	for i := range selected.ParameterBindings {
		selected.ParameterBindings[i].Required = false
	}
	grants := rq.userDataGrants()
	selected, applied, err := topic.datasetSearchWithExplicit(selected, sectionCode, datasetID, params, explicit, nil, s.automaticParameters(rq, selected, grants))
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
	if input.Version == nil && topic.Compiled != nil {
		return topic, denied()
	}
	// 草稿与内部版本都跟随单元和链路的最新版本；只有旧版已编制的主题版本仍按当时固定的版本预览。
	following := topic.Compiled == nil
	if following {
		topic.discardReleaseFields()
		topic.followLatest()
	}
	if len(topic.Sections) == 0 {
		return topic, badConfig("/config/sections", "至少需要一个分析单元")
	}
	if err := topic.preparePreviewUnits(rq, input.Version == nil); err != nil {
		return topic, err
	}
	if input.Version != nil && !following {
		err := topic.validatePublishedUnifiedSearch(rq.tenant)
		return topic, err
	}
	err := topic.resolveUnifiedSearch(rq.tenant)
	return topic, err
}

func (sample effectSample) emptyPreviewNotice(unit string) string {
	label := unit + " · " + sample.name
	if sample.ScanLimited || sample.Truncated {
		return label + "在本次已扫描的范围内没有匹配记录。"
	}
	return label + "在当前数据范围和筛选条件下没有匹配记录。"
}

// topicEffectPreview always invokes the DeerFlow agent via analysis-topic
// Skill+MCP to generate fresh unit and topic conclusions from full authorized
// datasets; topic conclusions are never served from a result cache.
func (s *Server) topicEffectPreview(rq *request, code string) (any, int, error) {
	started := time.Now()
	timing := new(topicPreviewTiming)
	ctx := context.WithValue(rq.r.Context(), topicPreviewTimingKey{}, timing)
	rq.r = rq.r.WithContext(ctx)
	rq.acceptRulePreviewActivity()
	// 活动流挂在请求的上下文上，须在挂上之后再取，否则智能体的执行日志不会传到页面。
	ctx = rq.r.Context()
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
	if input.Type != "" && !slices.Contains(resultTypes, input.Type) {
		return nil, 0, invalid("预览类型仅支持结论、数据与图形卡片", "/type")
	}
	topic, err := s.resolveEffectTopic(rq, code, input)
	if err != nil {
		return nil, 0, err
	}
	if topic.Compiled == nil {
		if obj := rq.tenant.Resources["topics"][code]; obj != nil {
			prepared, e := json.Marshal(topic)
			if e != nil {
				return nil, 0, e
			}
			raw, review, e := s.compileTopic(rq, obj, prepared)
			if e != nil {
				return nil, 0, e
			}
			if review != nil {
				topic, e = configDecode[topicConfig](raw)
				if e != nil {
					return nil, 0, e
				}
			}
		} else if topic.ExecutionMode != "" {
			return nil, 0, invalid("请先保存主题再预览计算计划", "/config")
		}
	}
	if topic.Compiled != nil {
		input.UseDrafts = false
	}
	var params map[string]any
	explicitParams := make(map[string]bool, len(input.Params))
	for name := range input.Params {
		explicitParams[name] = true
	}
	if topic.hasSearchParameters() {
		if err := s.validateTopicSearch(rq, topic); err != nil {
			return nil, 0, err
		}
		params, err = topic.normalizeEffectParams(input.Params, rq.tenant.ParameterAssets)
		if err != nil {
			return nil, 0, err
		}
	}

	// 只执行本次入参命中的单元，与上线调用使用同一个判断。
	if topic, err = topic.forParams(branchInput{params, explicitParams, rq.tenant.ParameterAssets}, ""); err != nil {
		return nil, 0, err
	}

	type resolvedTopicUnit struct {
		unit       section
		version    *version
		cfg        engine.Config
		configured []engine.Dataset
		grantScope string
	}
	resolvedList := make([]resolvedTopicUnit, 0, len(topic.Sections))
	resolvedUnits := make([]json.RawMessage, 0, len(topic.Sections))
	for _, unit := range topic.Sections {
		v, cfg, err := s.topicEffectUnit(rq, unit, input.UseDrafts)
		if err != nil {
			return nil, 0, unitError(err, unit)
		}
		configured := sceneDatasets(cfg)
		grantScope := s.previewGrantScope(rq, configured)
		resolvedList = append(resolvedList, resolvedTopicUnit{
			unit:       unit,
			version:    v,
			cfg:        cfg,
			configured: configured,
			grantScope: grantScope,
		})
		resolvedUnits = append(resolvedUnits, v.Config)
	}

	// The grant scope fingerprint is kept for execution metadata and history
	// ownership; it no longer keys any cached conclusion.
	dataScope := s.dataGrantScope(rq.tenant, rq.userDataGrants())

	_ = http.NewResponseController(rq.w).SetWriteDeadline(time.Now().Add(piAnalysisTopicBudget + 15*time.Second))
	if err := rulePreviewStep(ctx, "executing", "read", fmt.Sprintf("正在读取 %d 个分析单元的数据并执行算子链路。", len(resolvedList))); err != nil {
		return nil, 0, err
	}
	samples := []effectSample{}
	notices := topic.branchNotices(s.authoredTopicDesign(ctx, rq.tenant.ID, code, topic))
	if notices == nil {
		notices = []string{}
	}
	scoped := make([]unboundUnit, len(resolvedList))
	for i, item := range resolvedList {
		scoped[i] = unboundUnit{item.unit, item.cfg}
	}
	notices = append(notices, topic.unboundNotices(scoped, func(ds engine.Dataset, index int) string {
		table, _ := s.resolveTable(rq.tenant, ds.TableID)
		return effectDatasetName(ds, table.Table.Name, index)
	})...)
	completeInputs := true
	unitOutcomes := make([]topicUnitConclusion, 0, len(resolvedList))
	for _, item := range resolvedList {
		unit, v, cfg, configured, unitGrantScope := item.unit, item.version, item.cfg, item.configured, item.grantScope
		if topic.Compiled != nil {
			outcome, markers, e := s.compiledUnit(rq, v, compiledRequest{cfg: cfg, topic: topic, unit: unit, params: params, explicit: explicitParams})
			if e != nil {
				// 写明失败的单元与原因，进度不再停在笼统的「汇总单元数据」。
				failed := unitError(e, unit)
				_ = rulePreviewStep(ctx, "failed", "read", fmt.Sprintf("「%s」加工失败：%s", unit.Title, failed.Message))
				return nil, 0, failed
			}
			if outcome.analysis != nil {
				outcome.analysis.meta = mcpSessionMeta{TenantID: rq.tenant.ID, Actor: rq.account.user, Mode: "preview", GrantScope: unitGrantScope, ParamsDigest: fingerprint(params), PinnedVersion: v.Version}
			}
			samples = append(samples, markers...)
			timing.datasets += len(markers)
			timing.rows += len(outcome.facts)
			unitOutcomes = append(unitOutcomes, outcome)
			if err := rulePreviewStep(ctx, "executing", "read", fmt.Sprintf("「%s」的数据已加工完成（%d/%d）。", unit.Title, len(unitOutcomes), len(resolvedList))); err != nil {
				return nil, 0, err
			}
			continue
		}
		unitDesign := rulePreviewAnalysis(cfg, v.Config)
		opt := publishedEffectRules(cfg)
		statements := configUnitStatements(cfg, unitDesign)
		job := &unitAnalysisJob{
			title:        unit.Title,
			design:       unitDesign,
			logic:        cfg.AgentLogicRules,
			style:        cfg.AgentStyleRules,
			optimization: &opt,
			params:       resolveUnitParameters(cfg, rq.tenant.ParameterAssets, params, explicitParams),
			meta: mcpSessionMeta{
				TenantID:      rq.tenant.ID,
				Actor:         rq.account.user,
				Mode:          "preview",
				GrantScope:    unitGrantScope,
				ParamsDigest:  fingerprint(params),
				PinnedVersion: v.Version,
			},
		}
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
			sample, partial, err := s.topicRawDataset(rq, topic, unit, cfg, dataset, params, explicitParams)
			timing.query += time.Since(queryStarted)
			if err != nil {
				if !degradableDatasetError(ctx, err) {
					return nil, 0, unitError(err, unit)
				}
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
			if partial != nil {
				dsPartial := datasetPartial{DatasetID: dataset.DatasetID, Name: name, partialRead: *partial}
				outcome.Notes = append(outcome.Notes, dsPartial.note())
				notices = append(notices, unit.Title+" · "+dsPartial.note())
				completeInputs, unitComplete = false, false
			}
			if len(sample.Rows) == 0 {
				notices = append(notices, sample.emptyPreviewNotice(unit.Title))
				outcome.Notes = append(outcome.Notes, "数据集「"+name+"」在当前条件下没有数据。")
				completeInputs, unitComplete = false, false
			}
			job.add(unit.Code, unit.Title, rulePreviewScope(cfg, dataset.DatasetID), name, sample.withStatedUnits(rq.tenant, dataset.DatasetID, statements))
		}
		outcome.inputs = job.inputs
		outcome.Status = unitStatusFor(job.inputs, unitComplete)
		if len(outcome.Failures) > 0 && len(job.inputs) == 0 {
			outcome.Status = unitStatusFailed
		}
		unitOutcomes = append(unitOutcomes, outcome)
	}
	if err := rq.tx.Commit(ctx); err != nil {
		return nil, 0, err
	}

	var topicConclusion *topicConclusionReport
	var topicConclusionErr error
	processingBudget := piAnalysisTopicBudget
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
	meta := mcpSessionMeta{
		TenantID:     rq.tenant.ID,
		Actor:        rq.account.user,
		Mode:         "preview",
		GrantScope:   dataScope,
		ParamsDigest: fingerprint(params),
	}
	if input.Version != nil {
		meta.PinnedVersion = *input.Version
	}
	// 字段名称供图形卡片与输出规划使用，需要时才查询。
	previewNames := func() chartNames {
		var tables []string
		for _, sample := range samples {
			tables = append(tables, sample.table.ID)
		}
		return s.chartNames(rq, tables, unitOutcomes)
	}
	// 数据与图形卡片只整理加工结果，不撰写结论，也不覆盖已保存的结论预览。
	if err == nil && topic.Compiled != nil && input.Type != "" && input.Type != resultConclusion {
		if err = s.recheckTopicEffectAccess(rq, code, input, topic, resolvedUnits, samples); err != nil {
			return nil, 0, err
		}
		names := previewNames()
		// 数据预览只取已保存的计划，不为排列顺序等待规划。
		var planNames func() chartNames
		if input.Type == resultChart {
			planNames = previewNames
		}
		design := s.effectiveTopicDesign(ctx, rq.tenant.ID, code, topic)
		plan := s.previewOutputPlan(processingCtx, rq, topic, design, unitOutcomes, meta, planNames)()
		return body{"generatedAt": started.UTC(), "result": typedResult(input.Type, topic.Name, unitOutcomes, names, design, plan)}, 200, nil
	}
	if err == nil && topic.Compiled != nil {
		if err = s.recheckTopicEffectAccess(rq, code, input, topic, resolvedUnits, samples); err == nil {
			design := s.effectiveTopicDesign(ctx, rq.tenant.ID, code, topic)
			// 规划与各单元结论的撰写同时进行，综合开始前取得计划。
			plan := s.previewOutputPlan(processingCtx, rq, topic, design, unitOutcomes, meta, previewNames)
			topicConclusion, err = s.composeCompiled(processingCtx, rq, topic, unitOutcomes, false, func(ctx context.Context, units []topicUnitConclusion) (*topicConclusionReport, error) {
				return s.synthesizeTopicFromUnits(withOutputPlan(ctx, plan()), meta, topic.Name, design, units)
			})
		}
	} else if err == nil {
		topicDesign := s.effectiveTopicDesign(processingCtx, rq.tenant.ID, code, topic)
		topicConclusion, topicConclusionErr = s.synthesizeTopicFromUnits(processingCtx, meta, topic.Name, topicDesign, unitOutcomes)
		if topicConclusion != nil && !completeInputs {
			notices = append(notices, "部分单元本次没有完整数据，主题结论已注明相应限制。")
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
	notices = append(notices, topicConclusion.coverageNotices()...)
	generatedAt := started.UTC()
	result := body{"preview": nil, "notices": notices, "generatedAt": generatedAt}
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
		p := asProblem(topicConclusionErr)
		result["conclusionError"] = "主题综合结论未生成：" + conclusionFailureMessage(p)
		result["conclusionCode"], result["requestId"] = p.Code, rq.id
	}
	tableScopes := s.collectEffectTableScopes(rq, samples)
	hasConclusion := topicConclusion != nil || slices.ContainsFunc(unitOutcomes, func(u topicUnitConclusion) bool { return u.Report != nil })
	if code != "" && hasConclusion && fallback == nil {
		useDrafts := input.UseDrafts
		s.saveEffectPreviewHistory(ctx, rq.tenant.ID, "topics", code, rq.account.user, dataScope, result, previewHistoryMeta{
			DraftRevision: input.DraftRevision,
			UseDrafts:     &useDrafts,
			Params:        params,
			TableScopes:   tableScopes,
		}, generatedAt)
	}
	return result, 200, nil
}

func (s *Server) recheckTopicEffectAccess(rq *request, code string, input topicEffectInput, topic topicConfig, resolvedUnits []json.RawMessage, samples []effectSample) error {
	if err := s.reloadPreviewAccess(rq); err != nil {
		return err
	}
	// 预览按提交的配置执行，开始时已核对修订号。执行期间主题自动保存只会增加修订号，不影响本次依据的配置，
	// 因此这里只重新核对权限、单元版本与数据授权。
	if obj := rq.tenant.Resources["topics"][code]; obj != nil && input.Version == nil && len(input.Config) > 0 {
		input.DraftRevision = obj.DraftRevision
	}
	current, err := s.resolveEffectTopic(rq, code, input)
	if err != nil {
		return err
	}
	if topic.branch != nil {
		in := topic.branch.input
		in.assets = rq.tenant.ParameterAssets
		if current, err = current.forParams(in, ""); err != nil {
			return err
		}
	}
	if !reflect.DeepEqual(current.Sections, topic.Sections) {
		return issue(409, "VERSION_CONFLICT", "分析单元版本已更新，请刷新预览", "")
	}
	for i, unit := range current.Sections {
		v, _, err := s.topicEffectUnit(rq, unit, input.UseDrafts)
		if err != nil {
			return unitError(err, unit)
		}
		if !sameDraft(v.Config, resolvedUnits[i]) {
			return unitError(issue(409, "VERSION_CONFLICT", "分析单元版本已更新，请刷新预览", ""), unit)
		}
	}
	for _, sample := range samples {
		if err := s.verifyEffectSample(rq, sample); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) topicRawDataset(rq *request, topic topicConfig, unit section, cfg engine.Config, ds engine.Dataset, params map[string]any, explicit map[string]bool) (effectSample, *partialRead, error) {
	binding, found := s.resolveTable(rq.tenant, ds.TableID)
	access, ok := rq.userDataGrants()[ds.TableID]
	if !found || binding.Disabled || !ok || access.Revoked {
		return effectSample{}, nil, denied()
	}
	sample, partial, err := s.collectTopicCompleteDataset(rq, topic, cfg, unit.Code, ds.DatasetID, params, explicit)
	if err != nil {
		return effectSample{}, nil, datasetProblem(err, cfg, ds.DatasetID)
	}
	sample.table, sample.access, sample.sourceScope = binding.Table, access, sourceEffectScope(rq, binding, access)
	return sample, partial, nil
}

func (s *Server) topicRawSample(rq *request, topic topicConfig, unit section, cfg engine.Config, ds engine.Dataset, params map[string]any, explicit map[string]bool, limit int) (effectSample, error) {
	binding, found := s.resolveTable(rq.tenant, ds.TableID)
	access, ok := rq.userDataGrants()[ds.TableID]
	if !found || binding.Disabled || !ok || access.Revoked {
		return effectSample{}, denied()
	}
	sample, err := s.collectTopicEffectSample(rq, topic, cfg, unit.Code, ds.DatasetID, params, explicit, limit)
	if err != nil {
		return effectSample{}, datasetProblem(err, cfg, ds.DatasetID)
	}
	sample.table, sample.access, sample.sourceScope = binding.Table, access, sourceEffectScope(rq, binding, access)
	return sample, nil
}
