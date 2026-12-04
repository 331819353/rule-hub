package platform

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"time"

	"rulehub/internal/engine"
)

// previewSceneRules exposes only conclusions for the rule editor.
func (s *Server) previewSceneRules(rq *request, kind string, scene *object, cfg engine.Config, input ruleAgentInput) (any, int, error) {
	result, err := s.cachedSceneDataset(rq, kind, scene, cfg, input)
	if err != nil {
		return nil, 0, err
	}
	if kind == ruleConfigurations {
		result = result.conclusionProjection()
	}
	return result, 200, nil
}

// cachedSceneDataset binds the edited rule snapshot and input projection to an
// editor-only sample cache. A live grant/config check gates hits and fresh rows.
func (s *Server) cachedSceneDataset(rq *request, kind string, scene *object, cfg engine.Config, input ruleAgentInput) (ruleEffectResult, error) {
	if input.DatasetID == "" && len(cfg.Datasets) > 0 {
		input.DatasetID = cfg.Datasets[0].DatasetID
	}
	scopeID := rulePreviewScope(cfg, input.DatasetID)
	var rule body
	if input.Optimization != nil {
		if err := validatePreviewRuleScopes(cfg, input, []string{scopeID}); err != nil {
			return ruleEffectResult{}, err
		}
		rule = effectRule(*input.Optimization, scopeID)
	} else {
		input.SampleOnly = true
	}
	selected, ok := cfg.ForDataset(input.DatasetID)
	if !ok {
		return ruleEffectResult{}, invalid("数据集不可用", "/datasetId")
	}
	grants := rq.userDataGrants()
	access, ok := grants[selected.DataScope.TableID]
	binding, found := s.resolveTable(rq.tenant, selected.DataScope.TableID)
	if !ok || !found || access.Revoked || binding.Disabled {
		return ruleEffectResult{}, denied()
	}
	datasets := []engine.Dataset{{TableID: binding.Table.ID}}
	scope := s.previewGrantScope(rq, datasets)
	slot := s.processedSlot(rq, time.Now(), "rule-sample-v2", rq.account.user, kind, scene.Code, scene.Config, input, rulePreviewSampleSize, scope)
	ctx := rq.r.Context()
	name := effectDatasetName(engine.Dataset{DatasetID: input.DatasetID}, binding.Table.Name, 0)
	for i, ds := range sceneDatasets(cfg) {
		if ds.DatasetID == input.DatasetID {
			name = effectDatasetName(ds, binding.Table.Name, i)
			break
		}
	}
	computed := false
	cached, status, err := reuseProcessed(ctx, slot, func() (cachedRuleSample, error) {
		computed = true
		if err := rulePreviewActivity(ctx, "executing", fmt.Sprintf("正在处理数据集「%s」。", name)); err != nil {
			return cachedRuleSample{}, err
		}
		result, err := s.processSceneDataset(rq, kind, scene, cfg, input, rule)
		if err == nil && result.Preview != nil && result.Preview.Verification != nil {
			// The verified groups are the cached data projection; never retain
			// the original Oracle samples in an intermediate artifact.
			var data conclusionDatasetInput
			for _, d := range result.Preview.Verification.Datasets {
				data.addBudgetRows(d.Groups)
			}
			rows := make([]engine.Row, 0, len(data.Rows))
			for _, row := range data.Rows {
				rows = append(rows, engine.Row{Data: row})
			}
			columns := []engine.Column{}
			for _, field := range []string{"level", "period", "channel", "sourceRowCount", "netRevenue", "budgetRevenue", "budgetGap", "attainmentRate", "dataThrough"} {
				columns = append(columns, engine.Column{Field: field, Label: field})
			}
			result.Sample = body{"columns": columns, "rows": rows}
			result.SourceRowCount = new(result.SampleCount)
			result.SampleCount = len(rows)
			result.SampleKind = "processed"
		}
		return cachedRuleSample{Result: result, Group: result.contribution}, err
	}, func(c cachedRuleSample) bool {
		return c.Result.Sample != nil && c.Result.Fallback == nil && c.Result.SampleKind != "source"
	})
	value := cached.Result
	value.contribution = cached.Group
	noteDatasetCache(rq, status)
	if !computed {
		if closeErr := rq.tx.Commit(rq.r.Context()); closeErr != nil {
			return ruleEffectResult{}, closeErr
		}
	}
	if err != nil {
		return ruleEffectResult{}, err
	}
	if err := s.recheckAgentScene(rq, kind, scene); err != nil {
		return ruleEffectResult{}, err
	}
	if s.previewGrantScope(rq, datasets) != scope {
		return ruleEffectResult{}, denied()
	}
	if !computed {
		if err := rulePreviewActivity(ctx, "cached", fmt.Sprintf("已复用数据集「%s」的加工结果。", name)); err != nil {
			return ruleEffectResult{}, err
		}
	}
	return value, nil
}

// validatePreviewRuleScopes checks the rule snapshot and all requested scopes before source reads.
func validatePreviewRuleScopes(cfg engine.Config, input ruleAgentInput, scopes []string) error {
	opt := input.Optimization
	if !currentRuleOptimization(*opt, input.Drafts.Logic, input.Drafts.Style, cfg.RuleDatasetIDs()) {
		p := invalid("润色结果与当前草稿或数据集范围不匹配", "/optimization")
		p.Details = body{"reason": "STALE_RULE_OPTIMIZATION"}
		return p
	}
	if slices.ContainsFunc(scopes, func(scope string) bool {
		return opt.HasConflictForDataset(scope, input.Drafts.Logic, input.Drafts.Style)
	}) {
		return invalid("请先处理适用于该数据集的冲突", "/optimization")
	}
	return nil
}

// previewGrantScope captures live field and row grants, table registrations and
// source settings for the datasets whose results enter this preview. A change
// to any contributor invalidates the result, even after the writer has started.
func (s *Server) previewGrantScope(rq *request, datasets []engine.Dataset) string {
	all := rq.userDataGrants()
	contributors := make(map[string]grant, len(datasets))
	for _, ds := range datasets {
		if g, ok := all[ds.TableID]; ok {
			contributors[ds.TableID] = g
		}
	}
	return s.dataGrantScope(rq.tenant, contributors)
}

// nextPreviewDataset opens only the transaction needed by the next input. Each
// caller has already released its initial transaction before starting the loop.
func (s *Server) nextPreviewDataset(rq *request, kind string, scene *object, cfg engine.Config, input ruleAgentInput) (ruleEffectResult, error) {
	ctx := rq.r.Context()
	tx, err := s.store.db.Begin(ctx)
	if err != nil {
		return ruleEffectResult{}, err
	}
	defer tx.Rollback(ctx)
	part := *rq
	part.tx = tx
	return s.cachedSceneDataset(&part, kind, scene, cfg, input)
}

// previewUnitConclusion reuses the processed datasets from the current effect
// preview. Each cache miss gets a short transaction and its own sequential scan.
func (s *Server) previewUnitConclusion(rq *request, kind string, scene *object, cfg engine.Config, input ruleAgentInput) (any, int, error) {
	if input.DatasetID != "" {
		return nil, 0, invalid("单元结论使用本单元配置的数据集", "/datasetId")
	}
	if input.Optimization == nil || input.SampleOnly {
		return nil, 0, invalid("生成结论前请先润色规则并加工数据", "/optimization")
	}
	if err := validatePreviewRuleScopes(cfg, input, cfg.RuleDatasetIDs()); err != nil {
		return nil, 0, err
	}
	datasets := sceneDatasets(cfg)
	cfg.AgentLogicRules, cfg.AgentStyleRules, cfg.RuleOptimization = input.Drafts.Logic, input.Drafts.Style, input.Optimization
	design := rulePreviewAnalysis(cfg, scene.Config)
	// Prepare each dataset's ordered logic and style before processing any of its rows.
	inputs := make([]conclusionDatasetInput, len(datasets))
	for i, ds := range datasets {
		binding, _ := s.resolveTable(rq.tenant, ds.TableID)
		inputs[i] = reportDataset(cfg, scene.Code, cfg.Name, design, ds.DatasetID, effectDatasetName(ds, binding.Table.Name, i))
	}
	ctx := rq.r.Context()
	if err := rq.tx.Commit(ctx); err != nil {
		return nil, 0, err
	}
	_ = http.NewResponseController(rq.w).SetWriteDeadline(time.Now().Add(datasetAuthoringBudget(len(datasets))))
	originalScope := s.previewGrantScope(rq, datasets)
	joint := map[string]*combinedGroup{}
	for i, ds := range datasets {
		input.DatasetID = ds.DatasetID
		value, err := s.nextPreviewDataset(rq, kind, scene, cfg, input)
		if err != nil {
			return nil, 0, err
		}
		d := &inputs[i]
		if value.Fallback != nil {
			return body{"unitConclusion": nil, "fallback": conclusionPreviewFallback(value.Fallback)}, 200, nil
		}
		if value.SampleKind != "processed" && value.SampleKind != "grouped" {
			return nil, 0, invalid("生成结论前请先完成数据加工", "/optimization")
		}
		rows, err := json.Marshal(value.Sample)
		if err != nil {
			return nil, 0, err
		}
		var sample engine.Result
		if err := decodeProcessed(rows, &sample); err != nil {
			return nil, 0, err
		}
		d.Columns, d.Partial = sample.Columns, value.Truncated || value.ScanLimited
		for _, row := range sample.Rows {
			d.Rows = append(d.Rows, row.Data)
		}
		if err := value.contribution.collect(joint, *d, i); err != nil {
			return nil, 0, err
		}
	}
	inputs = appendJointResults(inputs, joint)
	if err := rulePreviewActivity(ctx, "executing", fmt.Sprintf("已核对 %d 个数据集的加工结果，正在汇总综合结论。", len(datasets))); err != nil {
		return nil, 0, err
	}
	report, err := s.synthesizeProcessed(ctx, cfg.Name, design, inputs)
	if err != nil {
		return nil, 0, err
	}
	if err := s.recheckAgentScene(rq, kind, scene); err != nil {
		return nil, 0, err
	}
	if originalScope != s.previewGrantScope(rq, datasets) {
		return nil, 0, denied()
	}
	return body{"unitConclusion": report}, 200, nil
}
