package platform

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"time"

	"rulehub/internal/dbconnection"
	"rulehub/internal/engine"
)

type resultDatasetProof struct {
	tableID, scope string
}

// processedTopicResult holds the cached or freshly computed topic conclusion output.
type processedTopicResult[Section any] struct {
	QueriedAt       time.Time              `json:"queriedAt"`
	SourceRowCount  int                    `json:"sourceRowCount"`
	Sections        []Section              `json:"sections"`
	Skills          []string               `json:"skills"`
	TopicConclusion *topicConclusionReport `json:"topicConclusion,omitempty"`
}

func (data processedTopicResult[Section]) response(serviceVersion, topicVersion int, topicCode string, output serviceOutput) body {
	result := body{
		"serviceVersion": serviceVersion,
		"topicCode":      topicCode,
		"topicVersion":   topicVersion,
		"queriedAt":      data.QueriedAt,
		"complete":       true,
		"sourceRowCount": data.SourceRowCount,
		"sections":       data.Sections,
		"outputType":     outputConclusions,
		"skills":         data.Skills,
	}
	if data.TopicConclusion != nil {
		result["topicConclusion"] = data.TopicConclusion
	}
	return result
}

// queryRuleResults resolves the published conclusion service contract, checks
// the daily cache, reads authorized dataset rows, and invokes the unified Pi
// Agent via analysis-topic Skill+MCP to generate unit and topic conclusions.
func (s *Server) queryRuleResults(rq *request, caller *caller, service *object, allowed []int, explicit int, topicCode, tokenDigest string, output serviceOutput) (body, error) {
	var input struct {
		Params      map[string]any `json:"params"`
		SectionCode string         `json:"sectionCode"`
		DatasetID   string         `json:"datasetId"`
	}
	if err := rq.decode(&input); err != nil || input.Params == nil {
		return nil, issue(400, "INVALID_PARAMETERS", "请传入参数对象及可选的主题章节", "")
	}
	if input.DatasetID != "" && input.SectionCode == "" {
		return nil, invalid("选择数据集时请同时指定 sectionCode", "/sectionCode")
	}
	v, err := serviceSnapshot(service, allowed, explicit, nil)
	if err != nil {
		return nil, err
	}
	if err := rq.useReleaseManifest(v); err != nil {
		return nil, err
	}
	if err := requireResultOutput(rq.tenant, caller, service.Code, v.Version, outputConclusions); err != nil {
		return nil, err
	}
	cfg, err := configDecode[serviceConfig](v.Config)
	if err != nil {
		return nil, err
	}
	if cfg.Topic != topicCode {
		return nil, missing()
	}
	topicVersion := cfg.topicReference().storedSnapshot(rq.tenant)
	if topicVersion == nil {
		return nil, missing()
	}
	topic, err := cfg.serviceSearchTopic(rq.tenant, topicVersion.Config)
	if err != nil {
		return nil, err
	}
	params, err := topic.normalizeSearch(cfg.Parameters, cfg.Constraints, input.Params)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	cache := s.topicCacheEntry(rq, now, topic, topicCode, caller, params, "mcp-conclusions-v1", outputConclusions, service.Code, v.Version,
		topicVersion.Version, cfg, input.SectionCode, input.DatasetID)
	resolved := []reference{{"topics", topicCode, topicVersion.Version}}
	var cached processedTopicResult[json.RawMessage]
	if readDailyCache(cache.dailyCacheEntry, rq, &cached, nil) {
		if err := s.recheckRuleResultAccess(rq, caller, service.Code, v.Version, tokenDigest, outputConclusions, resolved, nil, cache); err != nil {
			return nil, err
		}
		return cached.response(v.Version, topicVersion.Version, topicCode, outputConclusions), nil
	}

	timeout := conclusionServiceBudget
	_ = http.NewResponseController(rq.w).SetWriteDeadline(now.Add(timeout + 5*time.Second))
	requestCtx := rq.r.Context()
	ctx, cancel := context.WithTimeout(requestCtx, timeout)
	defer cancel()
	resultRequest := *rq
	resultRequest.r = rq.r.WithContext(ctx)
	rq = &resultRequest

	sourceRows := 0
	sections := []body{}
	var unitOutcomes []topicUnitConclusion
	var firstFailure error
	degraded := false
	proofs := []resultDatasetProof{}
	callerGrantScope := s.dataGrantScope(rq.tenant, caller.Data)

	for _, entry := range topic.Sections {
		if input.SectionCode != "" && input.SectionCode != entry.Code {
			continue
		}
		index := slices.IndexFunc(cfg.Sections, func(section publicSection) bool { return section.Code == entry.Code })
		rule := entry.reference().snapshot(rq.tenant)
		if index < 0 || rule == nil || len(cfg.Sections[index].Datasets) == 0 {
			return nil, sectionError(issue(409, "CONFIGURATION_UNAVAILABLE", "该章节未配置可用的已发布单元或公开字段", ""), entry.Code, true)
		}
		scene, err := engine.DecodeConfig(rule.Config)
		if err != nil {
			return nil, sectionError(err, entry.Code, true)
		}
		ruleRef := entry.reference()
		ruleRef.Version = rule.Version
		resolved = append(resolved, ruleRef)
		if scene.AnalysisUnitCode != "" && scene.AnalysisUnitVersion > 0 {
			resolved = append(resolved, reference{"scenes", scene.AnalysisUnitCode, scene.AnalysisUnitVersion})
		}

		declared := cfg.Sections[index].Datasets
		datasets := sceneDatasets(scene)
		results := []body{}
		unitDesign := rulePreviewAnalysis(scene, rule.Config)
		opt := publishedEffectRules(scene)
		job := &unitAnalysisJob{
			title:        entry.Title,
			design:       unitDesign,
			logic:        scene.AgentLogicRules,
			style:        scene.AgentStyleRules,
			optimization: &opt,
			meta: mcpSessionMeta{
				TenantID:      rq.tenant.ID,
				Actor:         caller.ID,
				Mode:          "service",
				GrantScope:    callerGrantScope,
				ParamsDigest:  fingerprint(params),
				PinnedVersion: rule.Version,
			},
			cache: s.unitConclusionCacheEntry(now, rq.tenant.ID, caller.ID, entry.Code, rule.Version, rule.Config, callerGrantScope, params, topic.DailyCacheEnabled && input.DatasetID == ""),
		}
		var failures []datasetFailure
		var partials []datasetPartial

		for datasetIndex, dataset := range datasets {
			if input.DatasetID != "" && dataset.DatasetID != input.DatasetID {
				continue
			}
			datasetConfig, _ := scene.ForDataset(dataset.DatasetID)
			binding, _ := s.resolveTable(rq.tenant, datasetConfig.DataScope.TableID)
			name := effectDatasetName(dataset, binding.Table.Name, datasetIndex)
			skip := func(err error) bool {
				if !degradableDatasetError(ctx, err) {
					return false
				}
				failures = append(failures, newDatasetFailure(dataset.DatasetID, name, err))
				if firstFailure == nil {
					firstFailure = sectionError(err, entry.Code, true)
				}
				return true
			}
			i := slices.IndexFunc(declared, func(item publicDataset) bool { return item.DatasetID == dataset.DatasetID })
			if i < 0 {
				unavailable := issue(409, "CONFIGURATION_UNAVAILABLE", "数据集缺少公开字段配置", "")
				if skip(unavailable) {
					continue
				}
				return nil, sectionError(unavailable, entry.Code, true)
			}
			applied := subsetParams(subsetParams(params, scopedParams(cfg.Parameters, "conclusion-services", entry.Code)), datasetConfig.Parameters())
			datasetConfig, applied, err = topic.datasetSearch(datasetConfig, entry.Code, dataset.DatasetID, params, applied, s.automaticParameters(rq, datasetConfig, caller.Data))
			if err != nil {
				return nil, sectionError(err, entry.Code, true)
			}
			sample, proof, partial, err := s.publishedRawSample(rq, caller, datasetConfig, binding, declared[i], applied)
			if err != nil {
				if skip(err) {
					continue
				}
				return nil, sectionError(err, entry.Code, true)
			}
			results = append(results, body{
				"datasetId":      dataset.DatasetID,
				"name":           name,
				"sourceRowCount": len(sample.Rows),
				"truncated":      sample.Truncated,
				"method":         "unit-analysis",
			})
			if partial != nil {
				partials = append(partials, datasetPartial{DatasetID: dataset.DatasetID, Name: name, partialRead: *partial})
			}
			proofs = append(proofs, proof)
			sourceRows += len(sample.Rows)
			job.add(entry.Code, entry.Title, rulePreviewScope(scene, dataset.DatasetID), name, sample)
		}

		for _, failure := range failures {
			job.missing = append(job.missing, failure.note())
		}
		if len(results) == 0 && len(failures) == 0 {
			return nil, missing()
		}
		section := body{
			"sectionCode":         entry.Code,
			"title":               entry.Title,
			"sceneCode":           entry.Scene,
			"ruleVersion":         rule.Version,
			"analysisUnitVersion": scene.AnalysisUnitVersion,
			"datasets":            results,
		}
		if len(failures) > 0 {
			section["failedDatasets"] = failures
			degraded = true
		}
		if len(partials) > 0 {
			section["partialDatasets"] = partials
			degraded = true
		}
		sections = append(sections, section)

		outcome := topicUnitConclusion{
			SectionCode: entry.Code,
			Unit:        entry.Title,
			Status:      unitStatusFor(job.inputs, len(failures) == 0 && len(partials) == 0),
			design:      unitDesign,
			inputs:      job.inputs,
			Failures:    failures,
			analysis:    job,
		}
		for _, failure := range failures {
			outcome.Notes = append(outcome.Notes, failure.note())
		}
		for _, partial := range partials {
			outcome.Notes = append(outcome.Notes, partial.note())
		}
		if len(failures) > 0 && len(job.inputs) == 0 {
			outcome.Status = unitStatusFailed
		}
		unitOutcomes = append(unitOutcomes, outcome)
	}

	if len(sections) == 0 {
		return nil, missing()
	}
	if len(proofs) == 0 && firstFailure != nil {
		return nil, firstFailure
	}

	topicMeta := mcpSessionMeta{
		TenantID:      rq.tenant.ID,
		Actor:         caller.ID,
		Mode:          "service",
		GrantScope:    callerGrantScope,
		ParamsDigest:  fingerprint(params),
		PinnedVersion: topicVersion.Version,
	}
	report, reportErr := s.synthesizeTopicFromUnits(ctx, topicMeta, topic.Name, topic.DesignMarkdown, unitOutcomes)
	for i, unit := range unitOutcomes {
		if unit.Report != nil {
			sections[i]["unitConclusion"] = unit.Report
		}
		if unit.Status != unitStatusComplete {
			sections[i]["unitConclusionStatus"] = unit.Status
		}
	}
	if reportErr != nil && !recoverableConclusionFailure(reportErr) {
		return nil, reportErr
	}

	skills := []string{mcpRuleConfigDomain, mcpAnalysisDomain}
	verifyCtx, stopVerify := context.WithTimeout(requestCtx, 4*time.Second)
	defer stopVerify()
	rq.r = rq.r.WithContext(verifyCtx)
	if err := s.recheckRuleResultAccess(rq, caller, service.Code, v.Version, tokenDigest, outputConclusions, resolved, proofs, cache); err != nil {
		return nil, err
	}
	data := processedTopicResult[body]{
		QueriedAt:       now,
		SourceRowCount:  sourceRows,
		Sections:        sections,
		Skills:          skills,
		TopicConclusion: report,
	}
	result := data.response(v.Version, topicVersion.Version, topicCode, outputConclusions)
	if degraded {
		result["complete"] = false
	}
	if reportErr != nil {
		result["topicConclusionStatus"] = "unavailable"
		result["fallback"] = body{"mode": "unit-conclusions", "message": "主题综合结论暂未生成，可查看已生成的单元结论。"}
	} else if !degraded {
		cache.write(rq, data)
	}
	return result, nil
}

func (s *Server) recheckRuleResultAccess(rq *request, initialCaller *caller, serviceCode string, serviceVersion int, tokenDigest string,
	output serviceOutput, resolved []reference, proofs []resultDatasetProof, cache topicCacheEntry) error {
	latest, err := s.store.load(rq.r.Context(), rq.tx, rq.tenant.ID, false)
	if err != nil {
		return err
	}
	const kind = "conclusion-services"
	var current *caller
	if rq.apiKeyID != "" {
		access, service, release, _, err := s.topicKeyAccess(rq, latest, rq.apiKeyID, tokenDigest, rq.apiTopicCode, kind, serviceVersion)
		if err != nil {
			return err
		}
		if service.Code != serviceCode || release.Version != serviceVersion {
			return denied()
		}
		current = access
	} else {
		token := latest.Tokens[tokenDigest]
		if token == nil || token.RevokedAt != nil || !time.Now().Before(token.ExpiresAt) {
			return issue(401, "UNAUTHENTICATED", "访问令牌无效或已失效", "")
		}
		current = latest.Callers[initialCaller.ID]
		if latest.Status == "frozen" || current == nil || current.Status != "active" || token.CallerID != initialCaller.ID {
			return denied()
		}
		service := latest.Resources[kind][serviceCode]
		allowed, granted := current.Services["conclusionService/"+serviceCode]
		if !granted || service == nil || service.Disabled || (len(allowed) > 0 && !slices.Contains(allowed, serviceVersion)) ||
			snapshot(latest, kind, serviceCode, serviceVersion) == nil {
			return denied()
		}
	}
	if err := requireResultOutput(latest, current, serviceCode, serviceVersion, outputConclusions); err != nil {
		return err
	}
	if cache.client != nil {
		if s.dataGrantScope(latest, current.Data) != cache.dataScope {
			return denied()
		}
		view := request{tenant: latest}
		if err := view.useReleaseManifest(&version{Manifest: cache.manifest}); err != nil {
			return err
		}
	}
	for _, ref := range resolved {
		if ref.storedSnapshot(latest) == nil {
			return missing()
		}
	}
	rq.tenant = latest
	for _, proof := range proofs {
		binding, found := s.resolveTable(latest, proof.tableID)
		access, granted := current.Data[proof.tableID]
		if !found || binding.Disabled || !granted || sourceEffectScope(rq, binding, access) != proof.scope {
			return denied()
		}
	}
	return nil
}

var errEnoughRows = errors.New("enough rows")

func (s *Server) publishedRawSample(rq *request, actor *caller, cfg engine.Config, binding registeredTable, public publicDataset,
	params map[string]any) (effectSample, resultDatasetProof, *partialRead, error) {
	access, ok := actor.Data[binding.Table.ID]
	if binding.Disabled || !ok || access.Revoked || len(public.Fields) == 0 {
		return effectSample{}, resultDatasetProof{}, nil, denied()
	}
	proof := resultDatasetProof{binding.Table.ID, sourceEffectScope(rq, binding, access)}
	partial := &partialRead{}
	var sample effectSample
	limit := dbconnection.MaxLocalResultRows
	err := s.walkDataset(rq, cfg, public.DatasetID, actor.Data, params, engine.Options{ReadableFieldIDs: access.Readable, PublicFieldIDs: public.Fields},
		partial, func(batch engine.Result) error {
			if sample.Columns == nil {
				sample.Columns = batch.Columns
			}
			for _, row := range batch.Rows {
				if len(sample.Rows) == limit {
					sample.Truncated = true
					return errEnoughRows
				}
				sample.Rows = append(sample.Rows, row)
			}
			return nil
		})
	if err != nil && !errors.Is(err, errEnoughRows) {
		return effectSample{}, resultDatasetProof{}, nil, err
	}
	if partial.PagesRead == 0 {
		partial = nil
	}
	return sample, proof, partial, nil
}
