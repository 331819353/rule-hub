package platform

import (
	"context"
	"fmt"
	"slices"
	"time"

	"rulehub/internal/engine"
)

type resultDatasetProof struct {
	tableID, scope string
}

// cachedConclusionResult stores only the final conclusion in daily Redis cache.
type cachedConclusionResult struct {
	QueriedAt  time.Time         `json:"queriedAt"`
	Conclusion conclusionPayload `json:"conclusion"`
}

type plannedConclusionDataset struct {
	dataset       engine.Dataset
	datasetConfig engine.Config
	binding       registeredTable
	name          string
	public        *publicDataset
	applied       map[string]any
	unavailable   error
}

type plannedConclusionSection struct {
	entry    section
	rule     *version
	scene    engine.Config
	datasets []plannedConclusionDataset
}

// queryRuleResults validates the request and authorization up front (returning
// standard JSON errors before streaming), checks the daily cache, and streams
// ONLY the final conclusion via Server-Sent Events (text/event-stream) with
// periodic ": keep-alive" heartbeats while generating. Async worker jobs
// (rq.agentJob != nil) compute and persist the same conclusion-only payload
// without writing SSE events.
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

	resolved := []reference{{"topics", topicCode, topicVersion.Version}}
	planned := make([]plannedConclusionSection, 0, len(topic.Sections))
	hasReadableDataset := false
	var firstUnavailable error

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
		plan := plannedConclusionSection{entry: entry, rule: rule, scene: scene}
		for datasetIndex, dataset := range datasets {
			if input.DatasetID != "" && dataset.DatasetID != input.DatasetID {
				continue
			}
			datasetConfig, _ := scene.ForDataset(dataset.DatasetID)
			binding, _ := s.resolveTable(rq.tenant, datasetConfig.DataScope.TableID)
			name := effectDatasetName(dataset, binding.Table.Name, datasetIndex)
			i := slices.IndexFunc(declared, func(item publicDataset) bool { return item.DatasetID == dataset.DatasetID })
			if i < 0 {
				unavailable := sectionError(issue(409, "CONFIGURATION_UNAVAILABLE", "数据集缺少公开字段配置", ""), entry.Code, true)
				if firstUnavailable == nil {
					firstUnavailable = unavailable
				}
				plan.datasets = append(plan.datasets, plannedConclusionDataset{
					dataset:     dataset,
					name:        name,
					unavailable: unavailable,
				})
				continue
			}
			access, ok := caller.Data[binding.Table.ID]
			if binding.Disabled || !ok || access.Revoked || len(declared[i].Fields) == 0 {
				return nil, sectionError(denied(), entry.Code, true)
			}
			applied := subsetParams(subsetParams(params, scopedParams(cfg.Parameters, "conclusion-services", entry.Code)), datasetConfig.Parameters())
			datasetConfig, applied, err = topic.datasetSearch(datasetConfig, entry.Code, dataset.DatasetID, params, applied, s.automaticParameters(rq, datasetConfig, caller.Data))
			if err != nil {
				return nil, sectionError(err, entry.Code, true)
			}
			pub := declared[i]
			hasReadableDataset = true
			plan.datasets = append(plan.datasets, plannedConclusionDataset{
				dataset:       dataset,
				datasetConfig: datasetConfig,
				binding:       binding,
				name:          name,
				public:        &pub,
				applied:       applied,
			})
		}
		if len(plan.datasets) == 0 {
			return nil, missing()
		}
		planned = append(planned, plan)
	}
	if len(planned) == 0 {
		return nil, missing()
	}
	if !hasReadableDataset && firstUnavailable != nil {
		return nil, firstUnavailable
	}

	now := time.Now().UTC()
	callerGrantScope := s.dataGrantScope(rq.tenant, caller.Data)
	cache := s.topicCacheEntry(rq, now, topic, topicCode, caller, params, "mcp-conclusions-sse-v7", outputConclusions, service.Code, v.Version,
		topicVersion.Version, cfg, input.SectionCode, input.DatasetID)
	logMeta := body{
		"serviceVersion": v.Version,
		"topicVersion":   topicVersion.Version,
	}

	var cached cachedConclusionResult
	if readDailyCache(cache.dailyCacheEntry, rq, &cached, nil) {
		if err := s.recheckRuleResultAccess(rq, caller, callerGrantScope, service.Code, v, tokenDigest, outputConclusions, resolved, nil, cache); err != nil {
			return nil, err
		}
		if rq.apiKeyID != "" {
			if err := s.recordAgentResult(rq, rq.apiKeyID, topicCode, "conclusions", service.Code, v, caller, cached.Conclusion.asBody()); err != nil {
				return nil, err
			}
			rq.executionRecorded = true
		}
		if rq.agentJob != nil {
			return logMeta, nil
		}
		sse := newConclusionSSEStream(rq.w)
		sse.start(30 * time.Second)
		rq.sseStarted = true
		_ = sse.finishConclusion(cached.Conclusion)
		return logMeta, nil
	}

	timeout := conclusionServiceBudget
	requestCtx := rq.r.Context()
	ctx, cancel := context.WithTimeout(requestCtx, timeout)
	defer cancel()
	workRQ := *rq
	workRQ.r = rq.r.WithContext(ctx)

	var sse *conclusionSSEStream
	if rq.agentJob == nil {
		sse = newConclusionSSEStream(rq.w)
		sse.start(timeout + 15*time.Second)
		rq.sseStarted = true
		sse.startHeartbeat(ctx)
		defer sse.stopHeartbeat()
		_ = sse.SendStatus(conclusionStatus{
			Stage:   "loading_data",
			Message: "正在准备分析数据…",
		})
	}
	failStream := func(err error) (body, error) {
		if sse != nil {
			sse.finishError(err)
		}
		return logMeta, err
	}

	sourceRows := 0
	var unitOutcomes []topicUnitConclusion
	var firstFailure error
	degraded := false
	proofs := []resultDatasetProof{}

	for planIdx, plan := range planned {
		entry := plan.entry
		rule := plan.rule
		scene := plan.scene
		unitDesign := rulePreviewAnalysis(scene, rule.Config)
		opt := publishedEffectRules(scene)
		job := &unitAnalysisJob{
			title:        entry.Title,
			design:       unitDesign,
			logic:        scene.AgentLogicRules,
			style:        scene.AgentStyleRules,
			optimization: &opt,
			meta: mcpSessionMeta{
				TenantID:      workRQ.tenant.ID,
				Actor:         caller.ID,
				Mode:          "service",
				GrantScope:    callerGrantScope,
				ParamsDigest:  fingerprint(params),
				PinnedVersion: rule.Version,
			},
			cache: s.unitConclusionCacheEntry(now, workRQ.tenant.ID, caller.ID, entry.Scene, rule.Version, rule.Config, callerGrantScope, params, workRQ.tenant.ParameterAssets, input.DatasetID == ""),
		}
		var failures []datasetFailure
		var partials []datasetPartial
		succeededDatasets := 0

		for _, ds := range plan.datasets {
			skip := func(err error) bool {
				if !degradableDatasetError(ctx, err) {
					return false
				}
				failures = append(failures, newDatasetFailure(ds.dataset.DatasetID, ds.name, err))
				if firstFailure == nil {
					firstFailure = sectionError(err, entry.Code, true)
				}
				return true
			}
			if ds.unavailable != nil {
				if skip(ds.unavailable) {
					continue
				}
				return failStream(ds.unavailable)
			}
			sample, proof, partial, err := s.publishedRawDataset(&workRQ, caller, ds.datasetConfig, ds.binding, *ds.public, ds.applied)
			if err != nil {
				if skip(err) {
					continue
				}
				return failStream(sectionError(err, entry.Code, true))
			}
			succeededDatasets++
			if partial != nil {
				partials = append(partials, datasetPartial{DatasetID: ds.dataset.DatasetID, Name: ds.name, partialRead: *partial})
			}
			proofs = append(proofs, proof)
			sourceRows += len(sample.Rows)
			job.add(entry.Code, entry.Title, rulePreviewScope(scene, ds.dataset.DatasetID), ds.name, sample)
		}

		for _, failure := range failures {
			job.missing = append(job.missing, failure.note())
		}
		if succeededDatasets == 0 && len(failures) == 0 {
			return failStream(missing())
		}
		if len(failures) > 0 || len(partials) > 0 {
			degraded = true
		}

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
		if sse != nil && len(planned) > 1 {
			_ = sse.SendStatus(conclusionStatus{
				Stage:     "loading_data",
				Message:   fmt.Sprintf("数据准备进度：%d/%d", planIdx+1, len(planned)),
				Completed: planIdx + 1,
				Total:     len(planned),
			})
		}
	}

	logMeta["sourceRowCount"] = sourceRows
	if len(proofs) == 0 && firstFailure != nil {
		return failStream(firstFailure)
	}

	streamCtx := ctx
	if sse != nil {
		streamCtx = withConclusionDeltaSink(ctx, sse)
	}

	var report *topicConclusionReport
	if input.SectionCode != "" && len(unitOutcomes) == 1 {
		if unitOutcomes[0].analysis != nil && unitOutcomes[0].analysis.hasRows() {
			if sse != nil {
				_ = sse.SendStatus(conclusionStatus{
					Stage:   "analyzing",
					Message: "正在分析数据并核对指标…",
				})
			}
			if err := s.writeUnitConclusions(streamCtx, unitOutcomes); err != nil {
				return failStream(err)
			}
			report = unitOutcomes[0].Report
			if report == nil && unitOutcomes[0].Status == unitStatusFailed {
				return failStream(issue(502, "CONCLUSION_UNAVAILABLE", "该章节分析结论生成失败，请稍后重试", ""))
			}
		}
	} else {
		topicMeta := mcpSessionMeta{
			TenantID:      workRQ.tenant.ID,
			Actor:         caller.ID,
			Mode:          "service",
			GrantScope:    callerGrantScope,
			ParamsDigest:  fingerprint(params),
			PinnedVersion: topicVersion.Version,
		}
		topicStreamCtx := streamCtx
		if sse != nil {
			topicStreamCtx = withConclusionStatusSink(topicStreamCtx, sse)
			_ = sse.SendStatus(conclusionStatus{
				Stage:   "planning",
				Message: "正在读取分析主题并规划任务…",
			})
		}
		var reportErr error
		topicDesign := s.effectiveTopicDesign(ctx, workRQ.tenant.ID, topicCode, topic)
		report, reportErr = s.synthesizeTopicFromUnits(topicStreamCtx, topicMeta, topic.Name, topicDesign, unitOutcomes)
		if reportErr != nil {
			return failStream(reportErr)
		}
	}

	var payload conclusionPayload
	if report != nil {
		payload = conclusionPayloadFromReport(report)
	} else {
		fallbackTitle := topic.Name
		if input.SectionCode != "" && len(unitOutcomes) == 1 && unitOutcomes[0].Unit != "" {
			fallbackTitle = unitOutcomes[0].Unit
		}
		payload = emptyConclusionPayload(fallbackTitle)
	}

	verifyCtx, stopVerify := context.WithTimeout(requestCtx, 4*time.Second)
	defer stopVerify()
	workRQ.r = rq.r.WithContext(verifyCtx)
	if err := s.recheckRuleResultAccess(&workRQ, caller, callerGrantScope, service.Code, v, tokenDigest, outputConclusions, resolved, proofs, cache); err != nil {
		return failStream(err)
	}
	rq.tenant = workRQ.tenant

	if rq.apiKeyID != "" {
		if err := s.recordAgentResult(&workRQ, rq.apiKeyID, topicCode, "conclusions", service.Code, v, caller, payload.asBody()); err != nil {
			return failStream(err)
		}
		rq.executionRecorded = true
	}

	if !degraded {
		cache.write(&workRQ, cachedConclusionResult{
			QueriedAt:  now,
			Conclusion: payload,
		})
	}
	if sse != nil {
		_ = sse.finishConclusion(payload)
	}
	return logMeta, nil
}

func (s *Server) recheckRuleResultAccess(rq *request, initialCaller *caller, initialGrantScope, serviceCode string, release *version, tokenDigest string,
	output serviceOutput, resolved []reference, proofs []resultDatasetProof, cache topicCacheEntry) error {
	latest, err := s.store.load(rq.r.Context(), rq.tx, rq.tenant.ID, false)
	if err != nil {
		return err
	}
	serviceVersion := release.Version
	const kind = "conclusion-services"
	var current *caller
	if rq.apiKeyID != "" {
		access, service, currentRelease, _, err := s.topicKeyAccess(rq, latest, rq.apiKeyID, rq.apiTokenVersion, rq.apiTopicCode, kind, serviceVersion)
		if err != nil {
			return err
		}
		if service.Code != serviceCode || currentRelease.Version != serviceVersion {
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
	if s.dataGrantScope(latest, current.Data) != initialGrantScope {
		return denied()
	}
	view := request{tenant: latest}
	if err := view.useReleaseManifest(release); err != nil {
		return err
	}
	if cache.client != nil {
		if s.dataGrantScope(latest, current.Data) != cache.dataScope {
			return denied()
		}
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

func (s *Server) publishedRawDataset(rq *request, actor *caller, cfg engine.Config, binding registeredTable, public publicDataset,
	params map[string]any) (effectSample, resultDatasetProof, *partialRead, error) {
	access, ok := actor.Data[binding.Table.ID]
	if binding.Disabled || !ok || access.Revoked || len(public.Fields) == 0 {
		return effectSample{}, resultDatasetProof{}, nil, denied()
	}
	proof := resultDatasetProof{binding.Table.ID, sourceEffectScope(rq, binding, access)}
	partial := &partialRead{}
	var sample effectSample
	err := s.walkDataset(rq, cfg, public.DatasetID, actor.Data, params, engine.Options{ReadableFieldIDs: access.Readable, PublicFieldIDs: public.Fields},
		partial, func(batch engine.Result) error {
			if sample.Columns == nil {
				sample.Columns = batch.Columns
			}
			sample.Rows = append(sample.Rows, batch.Rows...)
			return nil
		})
	if err != nil {
		return effectSample{}, resultDatasetProof{}, nil, err
	}
	if partial.PagesRead == 0 {
		partial = nil
	} else {
		sample.Truncated = true
	}
	return sample, proof, partial, nil
}
