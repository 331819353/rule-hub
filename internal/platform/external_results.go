package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"time"

	"rulehub/internal/engine"
)

type resultDatasetProof struct {
	tableID, scope string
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
	params   map[string]any
	entry    section
	rule     *version
	scene    engine.Config
	datasets []plannedConclusionDataset
}

// conclusionQuery 是流式和后台调用共用的 JSON 请求结构。
type conclusionQuery struct {
	Params      map[string]any `json:"params"`
	SectionCode string         `json:"sectionCode"`
	DatasetID   string         `json:"datasetId"`
	// Type 是三个接口拆分前的输出类型选择，只接受 conclusion；其余值提示改用对应接口。
	Type string `json:"type"`
	// ResultID、Page 与 PageSize 只用于数据接口，选择返回的数据集合与页。
	ResultID string `json:"resultId"`
	Page     *int   `json:"page"`
	PageSize *int   `json:"pageSize"`
	// Refresh 只用于结论，省略时按 true 处理：按最新数据重新撰写，数据没有变化时也不沿用成品。
	// 调用方显式传 false 才沿用已有成品。用指针区分「没有填写」与「填写了 false」：
	// 数据与图形卡片接口不接受 refresh，只有显式传 true 才拒绝，省略或 false 都照常执行。
	// 后台核对成品的任务也带 true，但数据没有变化时沿用成品。
	Refresh *bool `json:"refresh"`
}

// rewrite 说明结论调用是否要求重新撰写：没有填写 refresh 时默认重新撰写，显式传 false 才沿用成品。
func (q conclusionQuery) rewrite() bool {
	return q.Refresh == nil || *q.Refresh
}

// forSubject 为单元接口补上章节：单元只有自身一个章节，不必由调用方填写，也不做主题综合。
func (q conclusionQuery) forSubject(key string) conclusionQuery {
	if kind, code := splitSubject(key); kind == subjectUnit && q.SectionCode == "" {
		q.SectionCode = code
	}
	return q
}

// resultPage 校验请求选用的字段与所调用的接口一致，并返回数据接口要读取的页。
func (q conclusionQuery) resultPage(output serviceOutput) (resultPage, error) {
	if q.Type != "" && q.Type != outputResultTypes[output] {
		return resultPage{}, issue(400, "INVALID_PARAMETERS", "结论、数据、图形卡片是独立的接口，请分别调用 /conclusions、/data、/charts，不再通过 type 选择", "/type")
	}
	if output != outputData && (q.ResultID != "" || q.Page != nil || q.PageSize != nil) {
		return resultPage{}, issue(400, "INVALID_PARAMETERS", "resultId、page 与 pageSize 仅用于数据接口 /data", "/page")
	}
	return newResultPage(q.ResultID, q.Page, q.PageSize)
}

// conclusionPlan 保存当前请求校验后的查询、授权范围和版本证据，分支只读取各自的参数。
type conclusionPlan struct {
	topic  topicConfig
	params map[string]any
	// explicit 是调用方实际传入的参数编码；params 中的其余取值来自默认值。
	explicit map[string]bool
	sections []plannedConclusionSection
	resolved []reference
}

// planConclusion 在启动 SSE 或读取上游前一次性校验主题、公开字段、数据授权及所有选中章节的算子参数。
func (s *Server) planConclusion(rq *request, caller *caller, cfg serviceConfig, topicVersion *version, input conclusionQuery) (*conclusionPlan, error) {
	topic, err := cfg.serviceSearchTopic(rq.tenant, topicVersion.Config)
	if err != nil {
		return nil, err
	}
	// 省略的参数与加工步骤取同一个默认值，否则数据会不加筛选地读入，与按默认值执行的加工口径不一致。
	params, err := topic.normalizeSearchWithPreviewDefaults(cfg.Parameters, cfg.Constraints, input.Params, topic.releasedDefaults(rq.tenant.ParameterAssets))
	if err != nil {
		return nil, err
	}
	explicit := make(map[string]bool, len(input.Params))
	for name := range input.Params {
		explicit[name] = true
	}
	// 未命中的章节不取数、不执行，也不进入综合。
	if topic, err = topic.forParams(branchInput{params, explicit, rq.tenant.ParameterAssets}, input.SectionCode); err != nil {
		return nil, err
	}

	resolved := []reference{subjectReference(cfg.Topic, topicVersion.Version)}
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
		sectionParams := params
		if !cfg.usesTopicParameters() {
			sectionParams = subsetParams(params, scopedParams(cfg.Parameters, "conclusion-services", entry.Code))
		}
		plan := plannedConclusionSection{entry: entry, rule: rule, scene: scene, params: sectionParams}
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
			datasetConfig, applied, err = topic.datasetSearchWithExplicit(datasetConfig, entry.Code, dataset.DatasetID, sectionParams, explicit, applied, s.automaticParameters(rq, datasetConfig, caller.Data))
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
		if err := plan.validateChainParams(rq.tenant, topic.Compiled != nil); err != nil {
			return nil, sectionError(err, entry.Code, true)
		}
		planned = append(planned, plan)
	}
	if len(planned) == 0 {
		return nil, missing()
	}
	if !hasReadableDataset && firstUnavailable != nil {
		return nil, firstUnavailable
	}

	return &conclusionPlan{topic: topic, params: params, explicit: explicit, sections: planned, resolved: resolved}, nil
}

// queryRuleResults validates the request and authorization up front (returning
// standard JSON errors before streaming), then serves the release's finished
// conclusion (see release_products.go), writing a new one only when the
// processed data changed, and streams
// ONLY the final conclusion via Server-Sent Events (text/event-stream) with
// periodic ": keep-alive" heartbeats while generating. Async worker jobs
// (rq.agentJob != nil) compute and persist the same conclusion-only payload
// without writing SSE events. output 为数据或图形卡片时不生成结论，以 JSON 返回，见 deliverTypedResult。
func (s *Server) queryRuleResults(rq *request, caller *caller, service *object, allowed []int, explicit int, topicCode, tokenDigest string, output serviceOutput) (body, error) {
	var input conclusionQuery
	if err := rq.decode(&input); err != nil || input.Params == nil {
		return nil, issue(400, "INVALID_PARAMETERS", "请传入参数对象及可选的主题章节", "")
	}
	input = input.forSubject(topicCode)
	if input.DatasetID != "" && input.SectionCode == "" {
		return nil, invalid("选择数据集时请同时指定 sectionCode", "/sectionCode")
	}
	page, err := input.resultPage(output)
	if err != nil {
		return nil, err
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
	execution, err := s.planConclusion(rq, caller, cfg, topicVersion, input)
	if err != nil {
		return nil, err
	}
	topic, params, planned, resolved := execution.topic, execution.params, execution.sections, execution.resolved
	if err := topic.requireOutput(output); err != nil {
		return nil, err
	}
	// 只拒绝显式传入的 true：省略时的默认值只对结论接口有意义，不能让数据与图形卡片的普通调用失败。
	if output != outputConclusions && input.Refresh != nil && *input.Refresh {
		return nil, issue(400, "INVALID_PARAMETERS", "refresh 仅用于结论接口，数据与图形卡片每次都按最新数据加工", "/refresh")
	}
	callerGrantScope := s.dataGrantScope(rq.tenant, caller.Data)
	logMeta := body{
		"serviceVersion": v.Version,
		"topicVersion":   topicVersion.Version,
	}

	// 编制过的发行版优先使用成品，见 release_products.go。
	warm := rq.agentJob != nil && rq.agentJob.purpose == jobPurposeProduct
	var ref productRef
	var product *releaseProduct
	productDelivered := func(work *request, payload conclusionPayload) error {
		return s.deliver(work, work.r.Context(), func() error {
			if err := s.recheckRuleResultAccess(work, caller, callerGrantScope, service.Code, v, tokenDigest, outputConclusions, resolved, execution.proofs(rq, caller)); err != nil {
				return err
			}
			return s.recordAgentResult(work, rq.apiKeyID, topicCode, "conclusions", service.Code, v, caller, payload.asBody())
		})
	}
	if output == outputConclusions && topic.Compiled != nil && rq.apiKeyID != "" {
		ref = productRef{tenant: rq.tenant.ID, service: service.Code, topic: topicCode, keyID: rq.apiKeyID, version: v.Version, key: productKey(execution, callerGrantScope, input), request: input}
		if product, err = s.loadProduct(rq.r.Context(), ref); err != nil {
			return nil, err
		}
		if !input.rewrite() && product.fresh(time.Now()) {
			return logMeta, s.deliverProduct(rq, product, ref, productDelivered)
		}
	}

	timeout := conclusionServiceBudget
	if rq.agentJob != nil {
		timeout = asyncStreamTimeout
	}
	rq.degraded = &degradation{}
	requestCtx := withDegradation(rq.r.Context(), rq.degraded)
	ctx, cancel := context.WithTimeout(requestCtx, timeout)
	defer cancel()
	workRQ := *rq
	workRQ.r = rq.r.WithContext(ctx)

	var sse *conclusionSSEStream
	if rq.agentJob == nil && output != outputConclusions {
		// 数据与图形卡片以普通 JSON 返回；放宽写超时，等待查数与加工完成。
		_ = http.NewResponseController(rq.w).SetWriteDeadline(time.Now().Add(timeout + 15*time.Second))
	} else if rq.agentJob == nil {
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

	rq.stage = stageLoad
	sourceRows := 0
	var unitOutcomes []topicUnitConclusion
	var firstFailure error
	proofs := []resultDatasetProof{}

	for planIdx, plan := range planned {
		entry := plan.entry
		rule := plan.rule
		scene := plan.scene
		if topic.Compiled != nil {
			started := time.Now()
			outcome, samples, e := s.compiledUnit(&workRQ, rule, compiledRequest{cfg: scene, topic: topic, unit: entry, params: plan.params, explicit: execution.explicit, actor: caller, selected: plan.datasets, allRows: output != outputConclusions})
			// 没有规则的单元不经过算子链路，不计入执行记录。
			if hasRulePackage(rule) {
				s.saveChainRun(&workRQ, chainRun{chainRunStats: outcome.run, Kind: chainRunService, Scene: entry.Scene, Topic: topicCode, Actor: caller.ID, ActorName: caller.Name,
					UnitVersion: rule.Version, ChainVersion: rule.chain, ReleaseVersion: v.Version, Started: started, Error: chainRunError(e)})
			}
			if e != nil {
				// 数据源暂时不可用时使用近期核对过的成品，并写明数据时间；要求最新数据的调用照常报错。
				if payload, ok := product.fallback(ctx, e, time.Now()); ok && !input.rewrite() {
					noteDegraded(ctx, "「"+entry.Title+"」的数据源暂时不可用，已使用此前的结论成品。", nil, e)
					if err := productDelivered(&workRQ, payload); err != nil {
						return failStream(err)
					}
					rq.tenant, rq.executionRecorded = workRQ.tenant, true
					s.touchProduct(context.WithoutCancel(requestCtx), ref, false, true)
					if sse != nil {
						_ = sse.finishConclusion(payload)
					}
					return logMeta, nil
				}
				return failStream(sectionError(e, entry.Code, true))
			}
			if outcome.analysis != nil {
				outcome.analysis.meta = mcpSessionMeta{TenantID: workRQ.tenant.ID, Actor: caller.ID, Mode: "service", GrantScope: callerGrantScope, ParamsDigest: fingerprint(plan.params), PinnedVersion: rule.Version}
			}
			for _, sample := range samples {
				proofs = append(proofs, resultDatasetProof{sample.table.ID, sample.sourceScope})
			}
			sourceRows += len(outcome.facts)
			unitOutcomes = append(unitOutcomes, outcome)
			continue
		}
		unitDesign := rulePreviewAnalysis(scene, rule.Config)
		opt := publishedEffectRules(scene)
		statements := configUnitStatements(scene, unitDesign)
		job := &unitAnalysisJob{
			title:        entry.Title,
			design:       unitDesign,
			logic:        scene.AgentLogicRules,
			style:        scene.AgentStyleRules,
			optimization: &opt,
			params:       resolveUnitParameters(scene, workRQ.tenant.ParameterAssets, params, execution.explicit),
			meta: mcpSessionMeta{
				TenantID:      workRQ.tenant.ID,
				Actor:         caller.ID,
				Mode:          "service",
				GrantScope:    callerGrantScope,
				ParamsDigest:  fingerprint(params),
				PinnedVersion: rule.Version,
			},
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
			job.add(entry.Code, entry.Title, rulePreviewScope(scene, ds.dataset.DatasetID), ds.name, sample.withStatedUnits(rq.tenant, ds.dataset.DatasetID, statements))
		}

		for _, failure := range failures {
			job.missing = append(job.missing, failure.note())
		}
		if succeededDatasets == 0 && len(failures) == 0 {
			return failStream(missing())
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

	rq.stage = stageCompose
	streamCtx := ctx
	if sse != nil {
		streamCtx = withConclusionRelay(ctx, sse)
	}

	topicMeta := mcpSessionMeta{
		TenantID:      workRQ.tenant.ID,
		Actor:         caller.ID,
		Mode:          "service",
		GrantScope:    callerGrantScope,
		ParamsDigest:  fingerprint(params),
		PinnedVersion: topicVersion.Version,
	}
	var report *topicConclusionReport
	var dataDigest string
	reused := false
	if topic.Compiled != nil {
		if err := s.recheckRuleResultAccess(&workRQ, caller, callerGrantScope, service.Code, v, tokenDigest, outputConclusions, resolved, proofs); err != nil {
			return failStream(err)
		}
		// 数据与图形卡片直接取自加工结果，不撰写结论，也不调用模型。
		if output != outputConclusions {
			title := topic.Name
			if input.SectionCode != "" && len(unitOutcomes) == 1 {
				title = unitOutcomes[0].Unit
			}
			return s.deliverTypedResult(rq, &workRQ, caller, service.Code, v, topicVersion.Version, topicCode, title, output, page, unitOutcomes, proofs, s.effectiveTopicDesign(ctx, workRQ.tenant.ID, topicCode, topic), topic.frozenOutputPlan(), func() error {
				return s.recheckRuleResultAccess(&workRQ, caller, callerGrantScope, service.Code, v, tokenDigest, outputConclusions, resolved, proofs)
			})
		}
		design := s.effectiveTopicDesign(ctx, workRQ.tenant.ID, topicCode, topic)
		if ref.key != "" {
			dataDigest = productDigest(unitOutcomes, design)
			// 后台核对（warm）只在数据变化时重写，调用方主动刷新则一律重写。
			reused = product.reusable(dataDigest, input.rewrite() && !warm)
		}
		composeCtx := streamCtx
		if sse != nil {
			composeCtx = withConclusionStatusSink(streamCtx, sse)
		}
		// 加工结果与撰写成品时相同，且不是调用方主动刷新：沿用成品，不调用模型。
		if !reused {
			report, err = s.composeCompiled(composeCtx, &workRQ, topic, unitOutcomes, input.SectionCode != "", func(ctx context.Context, units []topicUnitConclusion) (*topicConclusionReport, error) {
				return s.synthesizeTopicFromUnits(withOutputPlan(ctx, topic.frozenOutputPlan()), topicMeta, topic.Name, design, units)
			})
			if err != nil {
				return failStream(err)
			}
		}
	} else if input.SectionCode != "" && len(unitOutcomes) == 1 {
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
	if reused {
		payload = product.payload
	} else if report != nil && topic.Compiled != nil {
		payload = compiledPayload(report)
	} else if report != nil {
		payload = conclusionPayloadFromReport(report)
	} else {
		fallbackTitle := topic.Name
		if input.SectionCode != "" && len(unitOutcomes) == 1 && unitOutcomes[0].Unit != "" {
			fallbackTitle = unitOutcomes[0].Unit
		}
		payload = emptyConclusionPayload(fallbackTitle)
	}

	rq.stage = stageDeliver
	if err := s.deliver(&workRQ, requestCtx, func() error {
		if err := s.recheckRuleResultAccess(&workRQ, caller, callerGrantScope, service.Code, v, tokenDigest, outputConclusions, resolved, proofs); err != nil {
			return err
		}
		if rq.apiKeyID == "" {
			return nil
		}
		return s.recordAgentResult(&workRQ, rq.apiKeyID, topicCode, "conclusions", service.Code, v, caller, payload.asBody())
	}); err != nil {
		return failStream(err)
	}
	rq.tenant = workRQ.tenant
	rq.executionRecorded = rq.apiKeyID != ""
	if reused {
		s.touchProduct(context.WithoutCancel(requestCtx), ref, true, !warm)
	} else if ref.key != "" && report != nil {
		s.saveProduct(context.WithoutCancel(requestCtx), ref, payload, dataDigest, rq.degraded.text(), warm)
	}

	if sse != nil {
		_ = sse.finishConclusion(payload)
	}
	return logMeta, nil
}

// deliverTypedResult 保存并返回数据或图形卡片。数据完整写入执行记录，响应只带请求的页；之后凭 executionId 翻页。
// rq 是原始请求，workRQ 带有执行期限与复核后的租户状态，recheck 在保存前复核权限。
func (s *Server) deliverTypedResult(rq, workRQ *request, caller *caller, serviceCode string, v *version, topicVersion int, topicCode, title string,
	output serviceOutput, page resultPage, units []topicUnitConclusion, proofs []resultDatasetProof, design string, plan *outputPlan, recheck func() error) (body, error) {
	out := body{"serviceVersion": v.Version, "topicVersion": topicVersion, "title": title}
	stored := body{"type": outputResultTypes[output], "title": title}
	tables := make([]string, len(proofs))
	for i, proof := range proofs {
		tables[i] = proof.tableID
	}
	names := s.chartNames(workRQ, tables, units)
	if output == outputData {
		all, err := completeDatasets(units, names)
		if err != nil {
			return out, err
		}
		plan.orderData(all)
		// 先取页：数据集合编号不存在时不保存结果。
		if out["datasets"], err = page.pageOf(all); err != nil {
			return out, err
		}
		stored["datasets"], workRQ.resultRows = resultHeaders(all), all
	} else {
		charts, notes := resultCharts(units, names, design, plan)
		out["charts"], stored["charts"] = withCards(charts), charts
		if len(notes) > 0 {
			out["notes"], stored["notes"] = notes, notes
		}
	}
	return s.saveTypedResult(rq, workRQ, caller, serviceCode, v, topicCode, output, stored, out, recheck)
}

// saveTypedResult 复核权限后把结果写入执行记录，并在响应中补上执行编号。没有凭据的内部调用不保存。
func (s *Server) saveTypedResult(rq, workRQ *request, caller *caller, serviceCode string, v *version, topicCode string, output serviceOutput,
	stored, out body, recheck func() error) (body, error) {
	if rq.apiKeyID != "" {
		rq.stage = stageDeliver
		if err := s.deliver(workRQ, rq.r.Context(), func() error {
			if err := recheck(); err != nil {
				return err
			}
			return s.recordAgentResult(workRQ, rq.apiKeyID, topicCode, string(output), serviceCode, v, caller, stored)
		}); err != nil {
			return out, err
		}
		rq.executionRecorded = true
		out["executionId"], out["expiresAt"] = workRQ.executionID, workRQ.executionExpires
	}
	rq.tenant = workRQ.tenant
	return out, nil
}

func (s *Server) recheckRuleResultAccess(rq *request, initialCaller *caller, initialGrantScope, serviceCode string, release *version, tokenDigest string,
	output serviceOutput, resolved []reference, proofs []resultDatasetProof) error {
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

// validateChainParams 在启动 SSE 或发出首个请求前校验本次可见分支及上游加工的参数。
// 不对未选择的指标执行读取，也不接收调用者指定的 API 路径。
func (plan plannedConclusionSection) validateChainParams(t *tenantState, compiled bool) error {
	selected := map[string]bool{}
	var ids []string
	for _, ds := range plan.datasets {
		if ds.unavailable != nil {
			continue
		}
		selected[ds.dataset.DatasetID] = true
		ids = append(ids, ds.dataset.TableID)
	}
	measures := t.assetFlows(ids...)
	if compiled && len(plan.rule.RulePackage) > 0 {
		var pack executionPackage
		if json.Unmarshal(plan.rule.RulePackage, &pack) != nil {
			return blockedPlan("无法读取已发布算子契约")
		}
		for _, m := range pack.Measures {
			if !slices.ContainsFunc(m.SourceInputs(), func(src engine.MeasureInput) bool { return !selected[src.Dataset] }) {
				measures = append(measures, m)
			}
		}
	}
	if _, _, err := bindMeasures(measures, plan.params); err != nil {
		return err
	}
	_, err := t.checkSQLParams(plan.params, ids...)
	return err
}
