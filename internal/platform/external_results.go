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

func (s *Server) exportRulePackage(rq *request, c *caller, ref ruleBinding, v *version, datasetID string) (body, error) {
	if v.RulePackage == nil {
		return nil, nil
	}
	cfg, err := engine.DecodeConfig(ref.reference().snapshot(rq.tenant).Config)
	if err != nil {
		return nil, err
	}
	scripts := []body{}
	for _, script := range v.RulePackage.Scripts {
		if datasetID != "" && datasetID != script.DatasetID {
			continue
		}
		if slices.ContainsFunc(script.RuleIDs, func(id string) bool { return !slices.Contains(ref.Public, id) }) {
			continue
		}
		selected, table, opts, err := s.sceneForDataset(rq.tenant, c, ref.reference(), script.DatasetID)
		if err != nil {
			continue
		}
		binding, _ := s.resolveTable(rq.tenant, table.ID)
		projection, err := engine.ProjectColumns(selected, table, opts)
		if err != nil || checkPackageFields(rq, binding, projection, &script) != nil || !packageFieldsUsable(opts.UsableFieldIDs, script.physicalInputs()) || !packageFieldsUsable(opts.ReadableFieldIDs, script.physicalInputs()) {
			continue
		}
		visibleRules := body{}
		s.publicAgentConfiguration(rq.tenant, c, cfg, ref.Public, script.DatasetID, visibleRules)
		visible := map[string]bool{}
		for _, key := range []string{"agentLogicRules", "agentStyleRules"} {
			group, _ := visibleRules[key].([]engine.AgentRule)
			for _, rule := range group {
				visible[rule.RuleID] = true
			}
		}
		public, err := engine.PublicRules(selected, table, legacyRuleIDs(selected, ref.Public), opts)
		if err != nil {
			continue
		}
		for _, group := range [][]map[string]any{public.LogicRules, public.StyleRules} {
			for _, rule := range group {
				id, _ := rule["ruleId"].(string)
				visible[id] = true
			}
		}
		if slices.ContainsFunc(script.RuleIDs, func(id string) bool { return !visible[id] }) {
			continue
		}
		if script.Plan.isAnalysis() {
			scripts = append(scripts, body{"datasetId": script.DatasetID, "contract": analysisContract, "ruleIds": script.RuleIDs, "plan": script.Plan,
				"planSha256": script.PlanSHA256, "source": script.Source, "sha256": script.SHA256})
			continue
		}
		if script.Plan.isTablePlan() {
			scripts = append(scripts, body{"datasetId": script.DatasetID, "ruleIds": script.RuleIDs, "plan": script.Plan, "planSha256": script.PlanSHA256})
			continue
		}
		// Legacy budget-template scripts cannot be exported; they must be republished.
	}
	if len(scripts) == 0 {
		return nil, nil
	}
	return body{"contract": v.RulePackage.Contract, "ruleVersion": v.Version, "scripts": scripts}, nil
}

func packageFieldsUsable(usable, required []string) bool {
	return usable == nil || !slices.ContainsFunc(required, func(id string) bool { return !slices.Contains(usable, id) })
}

type resultDatasetProof struct {
	tableID, scope string
}

// Fresh results assemble sections from typed rows. On cache hits, retain their
// JSON on the wire so full-volume datasets need no per-row allocations.
type processedTopicResult[Section any] struct {
	QueriedAt       time.Time              `json:"queriedAt"`
	SourceRowCount  int                    `json:"sourceRowCount"`
	Sections        []Section              `json:"sections"`
	Skills          []string               `json:"skills"`
	TopicConclusion *topicConclusionReport `json:"topicConclusion,omitempty"`
}

// response restores the public contract and the typed counters used by call logs.
func (data processedTopicResult[Section]) response(serviceVersion, topicVersion int, topicCode string, output serviceOutput) body {
	result := body{"serviceVersion": serviceVersion, "topicCode": topicCode, "topicVersion": topicVersion,
		"queriedAt": data.QueriedAt, "complete": true, "sourceRowCount": data.SourceRowCount, "sections": data.Sections}
	if output != "" {
		result["outputType"], result["skills"] = output, data.Skills
	}
	if data.TopicConclusion != nil {
		result["topicConclusion"] = data.TopicConclusion
	}
	return result
}

// queryRuleResults resolves the published contract and search inputs before a
// lookup. On a miss it executes the authorized datasets and caches the complete output.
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
	if err := requireResultOutput(rq.tenant, caller, service.Code, v.Version, output); err != nil {
		return nil, err
	}
	cfg, err := configDecode[serviceConfig](v.Config)
	if err != nil {
		return nil, err
	}
	if cfg.Topic != topicCode {
		return nil, missing()
	}
	if err := cfg.validateOutputSkills(resultServiceKind(output)); err != nil {
		return nil, err
	}
	if output == "" && cfg.DataSkill != "" {
		return nil, missing()
	}
	cfg.pinOutputSkills(resultServiceKind(output))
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
	// "raw-analysis" separates conclusions written from raw rows from earlier
	// conclusions written from processed datasets.
	cache := s.topicCacheEntry(rq, now, topic, topicCode, caller, params, processedCacheVersion, "raw-analysis", output, service.Code, v.Version,
		topicVersion.Version, cfg, input.SectionCode, input.DatasetID)
	resolved := []reference{{"topics", topicCode, topicVersion.Version}}
	var cached processedTopicResult[json.RawMessage]
	if readDailyCache(cache.dailyCacheEntry, rq, &cached, nil) {
		if err := s.recheckRuleResultAccess(rq, caller, service.Code, v.Version, tokenDigest, output, resolved, nil, cache); err != nil {
			return nil, err
		}
		return cached.response(v.Version, topicVersion.Version, topicCode, output), nil
	}
	timeout := 40 * time.Second
	if output != "" {
		// A conclusion call processes every dataset and then writes the report, so
		// it needs the dataset budget plus the delegated writing window.
		timeout = max(datasetProcessingBudget, conclusionServiceBudget)
	}
	_ = http.NewResponseController(rq.w).SetWriteDeadline(now.Add(timeout + 5*time.Second))
	requestCtx := rq.r.Context()
	ctx := s.withServiceOutputPiSession(rq, caller, resultServiceKind(output), service.Code, v.Version, topicCode, topicVersion.Version, output)
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	resultRequest := *rq
	resultRequest.r = rq.r.WithContext(ctx)
	rq = &resultRequest
	sourceRows := 0
	sections := []body{}
	var sectionInputs [][]conclusionDatasetInput
	var sectionJobs []*unitAnalysisJob
	// Per-section design and the datasets left out of it. Only the conclusion
	// output degrades: data and rule outputs still return all datasets or fail.
	var sectionDesigns []string
	var sectionFailures [][]datasetFailure
	// Datasets whose interface read stopped at a later page. The conclusion
	// output keeps the pages read; data and rule outputs never accept this.
	var sectionPartials [][]datasetPartial
	var firstFailure error
	degraded := false
	tableSkills := []string{}
	design := serviceSkillDesign{TopicDesign: topic.DesignMarkdown}
	proofs := []resultDatasetProof{}
	for _, entry := range topic.Sections {
		if input.SectionCode != "" && input.SectionCode != entry.Code {
			continue
		}
		index := slices.IndexFunc(cfg.Sections, func(section publicSection) bool { return section.Code == entry.Code })
		rule := entry.reference().snapshot(rq.tenant)
		if index < 0 || rule == nil || rule.RulePackage == nil || len(cfg.Sections[index].Datasets) == 0 {
			return nil, sectionError(issue(409, "RULE_PACKAGE_UNAVAILABLE", "该章节未配置可执行的已发布规则包", ""), entry.Code, true)
		}
		scene, err := engine.DecodeConfig(rule.Config)
		if err != nil {
			return nil, sectionError(err, entry.Code, true)
		}
		ruleRef := entry.reference()
		ruleRef.Version = rule.Version
		resolved = append(resolved, ruleRef)
		if output != "" {
			design.Units = append(design.Units, serviceUnitDesign{SectionCode: entry.Code, Title: entry.Title,
				Version: scene.AnalysisUnitVersion, Design: rulePreviewAnalysis(scene, rule.Config)})
			if scene.AnalysisUnitCode != "" && scene.AnalysisUnitVersion > 0 {
				resolved = append(resolved, reference{"scenes", scene.AnalysisUnitCode, scene.AnalysisUnitVersion})
			}
		}
		declared := cfg.Sections[index].Datasets
		datasets := sceneDatasets(scene)
		if len(declared) != len(datasets) || len(rule.RulePackage.Scripts) != len(datasets) {
			return nil, sectionError(issue(409, "RULE_PACKAGE_UNAVAILABLE", "已发布规则包须覆盖章节的所有数据集", ""), entry.Code, true)
		}
		results := []body{}
		combined := map[string]*combinedGroup{}
		var unitInputs []conclusionDatasetInput
		// The conclusion output writes each unit from the raw public rows of its
		// datasets, its design and its rules as authored, not from script output.
		job := &unitAnalysisJob{title: entry.Title, design: rulePreviewAnalysis(scene, rule.Config), logic: scene.AgentLogicRules, style: scene.AgentStyleRules}
		var failures []datasetFailure
		var partials []datasetPartial
		for datasetIndex, dataset := range datasets {
			if input.DatasetID != "" && dataset.DatasetID != input.DatasetID {
				continue
			}
			datasetConfig, _ := scene.ForDataset(dataset.DatasetID)
			binding, _ := s.resolveTable(rq.tenant, datasetConfig.DataScope.TableID)
			name := effectDatasetName(dataset, binding.Table.Name, datasetIndex)
			// skip records a dataset-confined failure of the conclusion output and
			// reports whether the section may continue without this dataset.
			skip := func(err error) bool {
				if output != outputConclusions || !degradableDatasetError(ctx, err) {
					return false
				}
				failures = append(failures, newDatasetFailure(dataset.DatasetID, name, err))
				if firstFailure == nil {
					firstFailure = sectionError(err, entry.Code, true)
				}
				return true
			}
			script := rule.RulePackage.script(dataset.DatasetID)
			i := slices.IndexFunc(declared, func(item publicDataset) bool { return item.DatasetID == dataset.DatasetID })
			if script == nil && rule.RulePackage.legacyBudget() || script != nil && script.legacyBudget() {
				if skip(republishRequired()) {
					continue
				}
				return nil, sectionError(republishRequired(), entry.Code, true)
			}
			if i < 0 || script == nil {
				unavailable := issue(409, "RULE_PACKAGE_UNAVAILABLE", "数据集缺少已发布脚本或公开字段", "")
				if skip(unavailable) {
					continue
				}
				return nil, sectionError(unavailable, entry.Code, true)
			}
			applied := subsetParams(subsetParams(params, scopedParams(cfg.Parameters, "data-services", entry.Code)), datasetConfig.Parameters())
			datasetConfig, applied, err = topic.datasetSearch(datasetConfig, entry.Code, dataset.DatasetID, params, applied, s.automaticParameters(rq, datasetConfig, caller.Data))
			if err != nil {
				return nil, sectionError(err, entry.Code, true)
			}
			if output == outputConclusions {
				sample, proof, partial, err := s.publishedRawSample(rq, caller, datasetConfig, binding, declared[i], applied)
				if err != nil {
					if skip(err) {
						continue
					}
					return nil, sectionError(err, entry.Code, true)
				}
				results = append(results, body{"datasetId": dataset.DatasetID, "name": name, "sourceRowCount": len(sample.Rows),
					"truncated": sample.Truncated, "method": "unit-analysis", "conclusions": []body{}})
				if partial != nil {
					partials = append(partials, datasetPartial{DatasetID: dataset.DatasetID, Name: name, partialRead: *partial})
				}
				proofs = append(proofs, proof)
				sourceRows += len(sample.Rows)
				job.add(entry.Code, entry.Title, rulePreviewScope(scene, dataset.DatasetID), name, sample)
				continue
			}
			snapshot, proof, err := s.publishedDatasetSnapshot(rq, now, caller, ruleRef, datasetConfig, binding, name, declared[i],
				*script, rulePreviewScope(scene, dataset.DatasetID), applied, output == outputConclusions)
			if err != nil {
				if skip(err) {
					continue
				}
				return nil, sectionError(err, entry.Code, true)
			}
			result := snapshot.output(output)
			results = append(results, result)
			if snapshot.Partial != nil {
				partials = append(partials, datasetPartial{DatasetID: dataset.DatasetID, Name: name, partialRead: *snapshot.Partial})
			}
			proofs = append(proofs, proof)
			sourceRows += snapshot.Count
			if output == outputConclusions {
				d := reportDataset(scene, entry.Code, entry.Title, rulePreviewAnalysis(scene, rule.Config), dataset.DatasetID, name)
				if err := snapshot.appendRecords(&d); err != nil {
					return nil, sectionError(err, entry.Code, true)
				}
				// Tells the unit writer these rows are only the pages read.
				d.Partial = snapshot.Partial != nil
				unitInputs = append(unitInputs, d)
				if across := script.Plan.acrossRule(); across != "" {
					g := combined[across]
					if g == nil {
						g = &combinedGroup{position: len(unitInputs) - 1}
						combined[across] = g
					}
					if err := snapshot.contribute(g, *script, name); err != nil {
						return nil, sectionError(err, entry.Code, true)
					}
				}
			}
			if !slices.Contains(tableSkills, script.Plan.Contract) {
				tableSkills = append(tableSkills, script.Plan.Contract)
			}
		}
		unitInputs = appendJointResults(unitInputs, combined)
		if output == outputConclusions {
			unitInputs = job.inputs
			for _, failure := range failures {
				job.missing = append(job.missing, failure.note())
			}
		}
		sectionJobs = append(sectionJobs, job)
		sectionInputs = append(sectionInputs, unitInputs)
		sectionDesigns = append(sectionDesigns, rulePreviewAnalysis(scene, rule.Config))
		sectionFailures = append(sectionFailures, failures)
		sectionPartials = append(sectionPartials, partials)
		if len(results) == 0 && len(failures) == 0 {
			return nil, missing()
		}
		section := body{"sectionCode": entry.Code, "title": entry.Title, "sceneCode": entry.Scene, "ruleVersion": rule.Version,
			"contract": rule.RulePackage.Contract, "datasets": results}
		if len(failures) > 0 {
			section["failedDatasets"] = failures
			degraded = true
		}
		if len(partials) > 0 {
			section["partialDatasets"] = partials
			degraded = true
		}
		if output != "" {
			section["analysisUnitVersion"] = scene.AnalysisUnitVersion
		}
		sections = append(sections, section)
	}
	if len(sections) == 0 {
		return nil, missing()
	}
	if len(proofs) == 0 && firstFailure != nil {
		// No dataset of any section could be read: report the cause, not an
		// empty conclusion.
		return nil, firstFailure
	}
	skills := tableSkills
	var report *topicConclusionReport
	var reportErr error
	var fallback body
	if output == outputConclusions {
		// Each unit writes its own conclusion; the topic conclusion is then
		// written from the topic design and those unit conclusions.
		units := make([]topicUnitConclusion, len(sectionInputs))
		for i, inputs := range sectionInputs {
			units[i] = topicUnitConclusion{SectionCode: sections[i]["sectionCode"].(string), Unit: sections[i]["title"].(string),
				Status: unitStatusFor(inputs, len(sectionFailures[i]) == 0 && len(sectionPartials[i]) == 0), design: sectionDesigns[i], inputs: inputs, Failures: sectionFailures[i],
				analysis: sectionJobs[i]}
			for _, failure := range sectionFailures[i] {
				units[i].Notes = append(units[i].Notes, failure.note())
			}
			for _, partial := range sectionPartials[i] {
				units[i].Notes = append(units[i].Notes, partial.note())
			}
			if len(sectionFailures[i]) > 0 && len(inputs) == 0 {
				units[i].Status = unitStatusFailed
			}
		}
		reportErr = s.writeUnitConclusions(ctx, units)
		for i, unit := range units {
			if unit.Report != nil {
				sections[i]["unitConclusion"] = unit.Report
			}
			if unit.Status != unitStatusComplete {
				sections[i]["unitConclusionStatus"] = unit.Status
			}
		}
		if reportErr == nil {
			report, reportErr = s.synthesizeTopicFromUnits(ctx, topic.Name, design.TopicDesign, units)
		}
		if reportErr != nil && !recoverableConclusionFailure(reportErr) {
			return nil, reportErr
		}
		if report != nil {
			skills = append(skills, "processed-conclusion")
		}
	}
	verifyCtx, stopVerify := context.WithTimeout(requestCtx, 4*time.Second)
	defer stopVerify()
	rq.r = rq.r.WithContext(verifyCtx)
	if err := s.recheckRuleResultAccess(rq, caller, service.Code, v.Version, tokenDigest, output, resolved, proofs, cache); err != nil {
		return nil, err
	}
	data := processedTopicResult[body]{QueriedAt: now, SourceRowCount: sourceRows, Sections: sections, Skills: skills, TopicConclusion: report}
	result := data.response(v.Version, topicVersion.Version, topicCode, output)
	if degraded {
		// Some datasets were left out or read only in part; the conclusions say
		// so and are not cached.
		result["complete"] = false
	}
	if reportErr != nil {
		result["topicConclusionStatus"] = "unavailable"
		fallback = body{"mode": "processed-data", "message": "数据集已完成加工，综合结论暂未生成。"}
	}
	if fallback != nil {
		result["fallback"] = fallback
	} else if !degraded {
		cache.write(rq, data)
	}
	return result, nil
}

func publishedDatasetProjection(rq *request, cfg engine.Config, binding registeredTable, public publicDataset, script *publishedRuleScript, access grant, granted bool) (engine.Config, []engine.Column, error) {
	if !granted || !packageFieldsUsable(access.Usable, script.physicalInputs()) || !packageFieldsUsable(access.Readable, script.physicalInputs()) || len(public.Fields) == 0 ||
		slices.ContainsFunc(script.FieldIDs, func(id string) bool { return !slices.Contains(public.Fields, id) }) {
		return cfg, nil, denied()
	}
	if script.Plan != nil {
		script.Plan.Native.apply(&cfg)
	}
	projection, err := engine.ProjectColumns(cfg, binding.Table, engine.Options{ReadableFieldIDs: access.Readable, PublicFieldIDs: public.Fields})
	if err != nil {
		return cfg, nil, err
	}
	if err := checkPackageFields(rq, binding, projection, script); err != nil {
		return cfg, nil, err
	}
	return cfg, projection, nil
}

// Retain only the wire representation of finished batches. Large row outputs
// need one complete JSON array, but do not need every input row and decision
// object in memory while subsequent batches run.
type encodedRows []byte

func (rows *encodedRows) add(batch []body) error {
	if len(batch) == 0 {
		return nil
	}
	data, err := json.Marshal(batch)
	if err != nil {
		return err
	}
	if len(*rows) == 0 {
		*rows = data[:len(data)-1]
	} else {
		*rows = append(*rows, ',')
		*rows = append(*rows, data[1:len(data)-1]...)
	}
	return nil
}

func (rows encodedRows) finish() json.RawMessage {
	if len(rows) == 0 {
		return json.RawMessage("[]")
	}
	return json.RawMessage(append(rows, ']'))
}

type datasetScan func(func(engine.Result) error) error

func (script publishedRuleScript) completeRowOutput(scan datasetScan, name string, output serviceOutput) (body, int, error) {
	var records, conclusions encodedRows
	sourceRows, keptRows, returned := 0, 0, 0
	err := script.Plan.scanDecisions(scan, output, func(batch decisionBatch) error {
		returned += batch.resultRows
		sourceRows += batch.sourceRows
		keptRows += batch.keptRows
		if err := records.add(batch.records); err != nil {
			return err
		}
		return conclusions.add(batch.conclusions)
	})
	if err != nil {
		return nil, 0, err
	}
	dataset := script.Plan.rowDataset(name, script.PlanSHA256, sourceRows, keptRows)
	dataset["resultRowCount"] = returned
	if output != outputConclusions {
		dataset["records"] = records.finish()
	}
	if output != outputData {
		dataset["conclusions"] = conclusions.finish()
	}
	return dataset, sourceRows, nil
}

// recheckRuleResultAccess reloads credentials, grants and releases before
// delivery. A cache hit proves its source scope using the bindings in the cache key.
func (s *Server) recheckRuleResultAccess(rq *request, initialCaller *caller, serviceCode string, serviceVersion int, tokenDigest string,
	output serviceOutput, resolved []reference, proofs []resultDatasetProof, cache topicCacheEntry) error {
	latest, err := s.store.load(rq.r.Context(), rq.tx, rq.tenant.ID, false)
	if err != nil {
		return err
	}
	kind := resultServiceKind(output)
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
		allowed, granted := current.Services[objectTypes[kind]+"/"+serviceCode]
		if !granted || service == nil || service.Disabled || (len(allowed) > 0 && !slices.Contains(allowed, serviceVersion)) ||
			snapshot(latest, kind, serviceCode, serviceVersion) == nil {
			return denied()
		}
	}
	if err := requireResultOutput(latest, current, serviceCode, serviceVersion, output); err != nil {
		return err
	}
	if cache.client != nil {
		if s.dataGrantScope(latest, current.Data) != cache.dataScope {
			return denied()
		}
		// A hit skips source reads. Revalidate the exact input releases and
		// packages from its key, including dependencies of older services.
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

// errEnoughRows stops a raw read once the conclusion row limit is reached.
var errEnoughRows = errors.New("enough rows")

// publishedRawSample reads one dataset of a published unit for the conclusion
// output: the caller's grants, the service's public fields, the data scope,
// filters and parameters apply, and no published processing script runs. At
// most MaxLocalResultRows rows are kept; a longer source marks the sample
// truncated. An interface read that fails after its first page keeps the
// pages read and reports them in the returned partial read.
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
