package platform

import (
	"context"
	"encoding/json"
	"math/big"
	"net/http"
	"slices"
	"strings"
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
		profile := effectBudgetProfile(rq, binding, projection)
		testCases := make([]body, 0, 2)
		for _, rows := range packageValidationRows(script.Grain) {
			if rows == nil {
				rows = []budgetScriptRow{}
			}
			testCases = append(testCases, body{"rows": rows, "groups": referenceBudgetFixture(rows)})
		}
		scripts = append(scripts, body{
			"datasetId": script.DatasetID, "inputDatasetId": rulePreviewScope(cfg, script.DatasetID), "grain": script.Grain,
			"source": script.Source, "sha256": script.SHA256, "ruleIds": script.RuleIDs, "views": script.Views, "gapColors": script.GapColors,
			"inputColumns": body{"period": profile.period, "channel": profile.channel, "actualCents": profile.actual,
				"budgetCents": profile.budget, "through": profile.through},
			"testCases": testCases, "plan": script.Plan, "planSha256": script.PlanSHA256,
		})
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
	cache := s.topicCacheEntry(rq, now, topic, topicCode, caller, params, "processed", output, service.Code, v.Version,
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
	if output == outputConclusions {
		timeout = 105 * time.Second
	} else if output != "" {
		timeout = 80 * time.Second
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
	budgetSections := []body{}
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
		budgetResults := []body{}
		combined := map[string]*combinedGroup{}
		selectedAcross := ""
		if selected := rule.RulePackage.script(input.DatasetID); selected != nil && input.DatasetID != "" {
			selectedAcross = selected.Plan.acrossRule()
		}
		for datasetIndex, dataset := range datasets {
			script := rule.RulePackage.script(dataset.DatasetID)
			across := ""
			if script != nil {
				across = script.Plan.acrossRule()
			}
			if input.DatasetID != "" && dataset.DatasetID != input.DatasetID && (selectedAcross == "" || selectedAcross != across) {
				continue
			}
			i := slices.IndexFunc(declared, func(item publicDataset) bool { return item.DatasetID == dataset.DatasetID })
			if i < 0 || script == nil {
				return nil, sectionError(issue(409, "RULE_PACKAGE_UNAVAILABLE", "数据集缺少已发布脚本或公开字段", ""), entry.Code, true)
			}
			datasetConfig, _ := scene.ForDataset(dataset.DatasetID)
			binding, _ := s.resolveTable(rq.tenant, datasetConfig.DataScope.TableID)
			name := effectDatasetName(dataset, binding.Table.Name, datasetIndex)
			applied := subsetParams(subsetParams(params, scopedParams(cfg.Parameters, "data-services", entry.Code)), datasetConfig.Parameters())
			datasetConfig, applied, err = topic.datasetSearch(datasetConfig, entry.Code, dataset.DatasetID, params, applied, s.automaticParameters(rq, datasetConfig, caller.Data))
			if err != nil {
				return nil, sectionError(err, entry.Code, true)
			}
			var merge *combinedGroup
			if across != "" {
				merge = combined[across]
				if merge == nil {
					merge = &combinedGroup{position: len(results)}
					combined[across] = merge
					results = append(results, nil)
				}
				if err := merge.include(script.Plan, nil, dataset.DatasetID, name, script.PlanSHA256); err != nil {
					return nil, sectionError(err, entry.Code, true)
				}
			}
			result, proof, used, err := s.queryPackageDataset(rq, caller, datasetConfig, binding, name, declared[i],
				*script, rulePreviewScope(scene, dataset.DatasetID), applied, output, merge)
			if err != nil {
				return nil, sectionError(err, entry.Code, true)
			}
			if merge == nil {
				results = append(results, result)
			}
			proofs = append(proofs, proof)
			sourceRows += used
			if script.Plan.isTablePlan() || script.Plan.isAnalysis() {
				if !slices.Contains(tableSkills, script.Plan.Contract) {
					tableSkills = append(tableSkills, script.Plan.Contract)
				}
			} else {
				budgetResults = append(budgetResults, result)
			}
		}
		for _, group := range combined {
			results[group.position] = group.output(input.DatasetID, output)
		}
		if len(results) == 0 {
			return nil, missing()
		}
		if len(budgetResults) > 0 {
			budgetSections = append(budgetSections, body{"sectionCode": entry.Code, "title": entry.Title, "datasets": budgetResults})
		}
		section := body{"sectionCode": entry.Code, "title": entry.Title, "sceneCode": entry.Scene, "ruleVersion": rule.Version,
			"contract": rule.RulePackage.Contract, "datasets": results}
		if output != "" {
			section["analysisUnitVersion"] = scene.AnalysisUnitVersion
		}
		sections = append(sections, section)
	}
	if len(sections) == 0 {
		return nil, missing()
	}
	skills := tableSkills
	if len(budgetSections) > 0 {
		skills = append(skills, cfg.DataSkill)
	}
	var report *topicConclusionReport
	var reportErr error
	var fallback body
	switch output {
	case outputData:
		if err := s.applyBudgetDataSkill(ctx, design, cfg.DataSkill, budgetSections); err != nil {
			if !recoverableBudgetPresentationFailure(err) {
				return nil, err
			}
			for _, section := range sections {
				for _, dataset := range section["datasets"].([]body) {
					if groups, pending := dataset["groups"].([]dbconnection.BudgetAggregate); pending {
						renderBudgetData(dataset, groups, budgetDataPlan{})
					}
				}
			}
			fallback = body{"mode": "default-layout", "message": "已按默认顺序展示核对后的数据。"}
		}
	case outputConclusions:
		var unitErr error
		report, unitErr, reportErr = s.produceTopicConclusions(ctx, topic.Name, design, cfg.ConclusionSkill, budgetSections)
		if unitErr != nil {
			if !recoverableBudgetPresentationFailure(unitErr) {
				return nil, unitErr
			}
			fallback = body{"mode": "verified-summary", "message": "已提供核对后的单元摘要。"}
		}
		if len(budgetSections) > 0 {
			skills = append(skills, cfg.ConclusionSkill)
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
	if reportErr != nil {
		result["topicConclusionStatus"] = "unavailable"
		fallback = body{"mode": "verified-summary", "message": "已提供核对后的单元结论。"}
	}
	if fallback != nil {
		result["fallback"] = fallback
	} else {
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

func (s *Server) queryPackageDataset(rq *request, caller *caller, cfg engine.Config, binding registeredTable, name string, public publicDataset,
	script publishedRuleScript, inputID string, params map[string]any, output serviceOutput, merge *combinedGroup) (body, resultDatasetProof, int, error) {
	access, ok := caller.Data[binding.Table.ID]
	cfg, projection, err := publishedDatasetProjection(rq, cfg, binding, public, &script, access, ok)
	if err != nil {
		return nil, resultDatasetProof{}, 0, err
	}
	scan := func(visit func(engine.Result) error) error {
		return s.walkCompleteDataset(rq, cfg, public.DatasetID, caller.Data, params, engine.Options{
			PublicFieldIDs: public.Fields, IncludeSourceKeys: true,
		}, visit)
	}
	proof := resultDatasetProof{binding.Table.ID, budgetEffectScope(rq, binding, access, &budgetProfile{})}
	if script.Plan.isAnalysis() {
		data, count, err := s.completeAnalysis(rq.r.Context(), scan, script, name, output)
		return data, proof, count, err
	}
	if merge != nil {
		before := merge.data.counts.SourceRowCount
		err := script.Plan.scanDecisions(scan, outputData, merge.data.addBatch)
		return nil, proof, merge.data.counts.SourceRowCount - before, err
	}
	if script.Plan.isTablePlan() {
		var data body
		var count int
		if script.Plan.Group != nil {
			data, count, err = script.completeGroupOutput(scan, name, output)
		} else {
			data, count, err = script.completeRowOutput(scan, name, output)
		}
		return data, proof, count, err
	}
	sample := effectSample{table: binding.Table, access: access, name: name, budget: effectBudgetProfile(rq, binding, projection)}
	data, count, err := s.completeBudgetOutput(rq, scan, sample, script, inputID)
	return data, proof, count, err
}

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

func (s *Server) completeBudgetOutput(rq *request, scan datasetScan, sample effectSample, script publishedRuleScript, inputID string) (body, int, error) {
	totals := budgetTotals{}
	sourceRows, keptRows := 0, 0
	err := scan(func(page engine.Result) error {
		sourceRows += page.Examined
		if script.Plan != nil {
			var err error
			page.Rows, err = script.Plan.filterBudgetRows(page.Rows)
			if err != nil {
				return err
			}
		}
		if len(page.Rows) == 0 {
			return nil
		}
		sample.Result = page
		n, err := s.verifyPublishedBudgetBatch(rq, sample, script, inputID, totals)
		keptRows += n
		return err
	})
	if err != nil {
		return nil, 0, err
	}
	verification := "oracle_verified"
	if keptRows == 0 {
		sample.Result = engine.Result{}
		if _, err := s.verifyPublishedBudgetBatch(rq, sample, script, inputID, totals); err != nil {
			return nil, 0, err
		}
		verification = "no_data"
	}
	groups := totals.groups()
	return body{"datasetId": script.DatasetID, "name": sample.name, "grain": script.Grain, "sourceRowCount": sourceRows,
		"resultRowCount": keptRows, "droppedRowCount": sourceRows - keptRows, "planSha256": script.PlanSHA256,
		"scriptSha256": script.SHA256, "verification": verification, "groups": groups, "views": script.Views,
		"gapColors": script.GapColors, "conclusions": budgetConclusions(groups, script.Views)}, sourceRows, nil
}

func budgetConclusions(groups []dbconnection.BudgetAggregate, views []string) []body {
	out := []body{}
	worst := map[string]*big.Int{}
	for _, group := range groups {
		if group.Period == "" {
			status := "met"
			if strings.HasPrefix(group.Gap, "-") {
				status = "below"
			}
			out = append(out, body{"kind": "budgetStatus", "status": status, "evidence": group})
		}
		if group.Channel != "" && slices.Contains(views, "largestGaps") {
			gap, _ := new(big.Int).SetString(group.Gap, 10)
			if gap.Sign() < 0 && (worst[group.Period] == nil || gap.Cmp(worst[group.Period]) < 0) {
				worst[group.Period] = gap
			}
		}
	}
	previous := map[string]dbconnection.BudgetAggregate{}
	for _, group := range groups {
		if group.Channel == "" {
			continue
		}
		if gap := worst[group.Period]; gap != nil && group.Gap == gap.String() {
			out = append(out, body{"kind": "largestBudgetGap", "evidence": group})
		}
		if !slices.Contains(views, "trend") || group.Attainment == nil {
			continue
		}
		if last, ok := previous[group.Channel]; ok {
			oldRate, _ := new(big.Int).SetString(*last.Attainment, 10)
			newRate, _ := new(big.Int).SetString(*group.Attainment, 10)
			direction := map[int]string{-1: "down", 0: "flat", 1: "up"}[newRate.Cmp(oldRate)]
			out = append(out, body{"kind": "attainmentTrend", "direction": direction, "evidence": []dbconnection.BudgetAggregate{last, group}})
		}
		previous[group.Channel] = group
	}
	return out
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
		if !found || binding.Disabled || !granted || budgetEffectScope(rq, binding, access, &budgetProfile{}) != proof.scope {
			return denied()
		}
	}
	return nil
}
