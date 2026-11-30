package platform

import (
	"context"
	"math/big"
	"net/http"
	"slices"
	"strings"
	"time"

	"rulehub/internal/dbconnection"
	"rulehub/internal/engine"
)

const completeRuleResultLimit = 1000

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
		if err != nil || checkPackageFields(rq, binding, projection, &script) != nil || !packageFieldsUsable(opts.UsableFieldIDs, script.FieldIDs) {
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
			"testCases": testCases,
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

func completeResultError() *problem {
	return issue(422, "RESULT_INCOMPLETE", "授权查询超过可完整校验的行数，请缩小查询范围", "")
}

type resultDatasetProof struct {
	tableID, scope string
}

func (s *Server) queryRuleResults(rq *request, caller *caller, service *object, allowed []int, explicit int, topicCode, tokenDigest string, output serviceOutput) (body, error) {
	var input struct {
		Params      map[string]any `json:"params"`
		SectionCode string         `json:"sectionCode"`
	}
	if err := rq.decode(&input); err != nil || input.Params == nil {
		return nil, issue(400, "INVALID_PARAMETERS", "请传入参数对象及可选的主题章节", "")
	}
	v, err := serviceSnapshot(service, allowed, explicit, nil)
	if err != nil {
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
	remaining := completeRuleResultLimit
	sections := []body{}
	design := serviceSkillDesign{TopicDesign: topic.DesignMarkdown}
	proofs := []resultDatasetProof{}
	resolved := []reference{{"topics", topicCode, topicVersion.Version}}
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
		for datasetIndex, dataset := range datasets {
			i := slices.IndexFunc(declared, func(item publicDataset) bool { return item.DatasetID == dataset.DatasetID })
			script := rule.RulePackage.script(dataset.DatasetID)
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
			result, proof, used, err := s.queryPackageDataset(rq, caller, datasetConfig, binding, name, declared[i],
				*script, rulePreviewScope(scene, dataset.DatasetID), applied, remaining)
			if err != nil {
				return nil, sectionError(err, entry.Code, true)
			}
			results, proofs = append(results, result), append(proofs, proof)
			remaining -= used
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
	skills := []string{cfg.DataSkill}
	var report *topicConclusionReport
	var reportErr error
	var fallback body
	switch output {
	case outputData:
		if err := s.applyBudgetDataSkill(ctx, design, cfg.DataSkill, sections); err != nil {
			if !recoverablePiFailure(err) {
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
		report, unitErr, reportErr = s.produceTopicConclusions(ctx, topic.Name, design, cfg.ConclusionSkill, sections)
		if unitErr != nil {
			if !recoverablePiFailure(unitErr) {
				return nil, unitErr
			}
			fallback = body{"mode": "verified-summary", "message": "已提供核对后的单元摘要。"}
		}
		skills = append(skills, cfg.ConclusionSkill)
	}
	verifyCtx, stopVerify := context.WithTimeout(requestCtx, 4*time.Second)
	defer stopVerify()
	rq.r = rq.r.WithContext(verifyCtx)
	if err := s.recheckRuleResultAccess(rq, caller, service.Code, v.Version, tokenDigest, output, resolved, proofs); err != nil {
		return nil, err
	}
	result := body{"serviceVersion": v.Version, "topicCode": topicCode, "topicVersion": topicVersion.Version,
		"queriedAt": now, "complete": true, "sourceRowCount": completeRuleResultLimit - remaining, "sections": sections}
	if output != "" {
		result["outputType"], result["skills"] = output, skills
	}
	if report != nil {
		result["topicConclusion"] = report
	}
	if reportErr != nil {
		result["topicConclusionStatus"] = "unavailable"
		fallback = body{"mode": "verified-summary", "message": "已提供核对后的单元结论。"}
	}
	if fallback != nil {
		result["fallback"] = fallback
	}
	return result, nil
}

func (s *Server) queryPackageDataset(rq *request, caller *caller, cfg engine.Config, binding registeredTable, name string, public publicDataset,
	script publishedRuleScript, inputID string, params map[string]any, remaining int) (body, resultDatasetProof, int, error) {
	proof := resultDatasetProof{}
	access, ok := caller.Data[binding.Table.ID]
	if !ok || !packageFieldsUsable(access.Usable, script.FieldIDs) || len(public.Fields) == 0 ||
		slices.ContainsFunc(script.FieldIDs, func(id string) bool { return !slices.Contains(public.Fields, id) }) {
		return nil, proof, 0, denied()
	}
	projection, err := engine.ProjectColumns(cfg, binding.Table, engine.Options{ReadableFieldIDs: access.Readable, PublicFieldIDs: public.Fields})
	if err != nil {
		return nil, proof, 0, err
	}
	if err := checkPackageFields(rq, binding, projection, &script); err != nil {
		return nil, proof, 0, err
	}
	result, err := s.executeSelectedSceneDataset(rq, cfg, public.DatasetID, caller.Data, params, engine.Options{
		Limit: remaining + 1, ScanLimit: dbconnection.MaxLocalResultRows, PublicFieldIDs: public.Fields, IncludeSourceKeys: true,
	})
	if err != nil {
		return nil, proof, 0, err
	}
	if result.Truncated || result.ScanLimited || len(result.Rows) > remaining {
		return nil, proof, 0, completeResultError()
	}
	profile := effectBudgetProfile(rq, binding, projection)
	sample := effectSample{Result: result, table: binding.Table, access: access, name: name, budget: profile}
	input, keys, err := budgetScriptInput(sample, inputID)
	if err != nil {
		return nil, proof, 0, err
	}
	var expected [][]dbconnection.BudgetAggregate
	if err := s.recalculateBudgetBatches(rq, sample, keys, func(groups []dbconnection.BudgetAggregate) error {
		expected = append(expected, groups)
		return nil
	}); err != nil {
		return nil, proof, 0, err
	}
	totals := budgetTotals{}
	if len(expected) != (len(input.Rows)+dbconnection.OracleBudgetBatchSize-1)/dbconnection.OracleBudgetBatchSize {
		return nil, proof, 0, completeResultError()
	}
	if len(input.Rows) == 0 {
		if _, err := s.executePackageScript(rq.r.Context(), script, inputID, nil, nil); err != nil {
			return nil, proof, 0, err
		}
	}
	for index, batch := range expected {
		start := index * dbconnection.OracleBudgetBatchSize
		rows := input.Rows[start:min(start+dbconnection.OracleBudgetBatchSize, len(input.Rows))]
		if _, err := s.executePackageScript(rq.r.Context(), script, inputID, rows, batch); err != nil {
			return nil, proof, 0, err
		}
		for _, group := range batch {
			totals.add(budgetGroupKey{group.Period, group.Channel}, group.Actual, group.Budget, group.Through, group.Rows)
		}
	}
	groups := totals.groups()
	verification := "oracle_verified"
	if len(input.Rows) == 0 {
		verification = "no_data"
	}
	proof = resultDatasetProof{binding.Table.ID, budgetEffectScope(rq, binding, access, profile)}
	return body{"datasetId": public.DatasetID, "name": name, "grain": script.Grain, "sourceRowCount": len(input.Rows),
		"scriptSha256": script.SHA256, "verification": verification, "groups": groups, "views": script.Views,
		"gapColors": script.GapColors, "conclusions": budgetConclusions(groups, script.Views)}, proof, len(input.Rows), nil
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

func (s *Server) recheckRuleResultAccess(rq *request, initialCaller *caller, serviceCode string, serviceVersion int, tokenDigest string,
	output serviceOutput, resolved []reference, proofs []resultDatasetProof) error {
	latest, err := s.store.load(rq.r.Context(), rq.tx, rq.tenant.ID, false)
	if err != nil {
		return err
	}
	kind := resultServiceKind(output)
	var current *caller
	if rq.apiKeyID != "" {
		access, service, release, _, err := s.topicKeyAccess(rq, latest, rq.apiKeyID, tokenDigest, rq.apiTopicCode, kind)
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
