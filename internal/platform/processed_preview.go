package platform

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"rulehub/internal/engine"
)

// previewSceneRules returns the existing single-dataset editor response.
func (s *Server) previewSceneRules(rq *request, kind string, scene *object, cfg engine.Config, input ruleAgentInput) (any, int, error) {
	result, err := s.cachedSceneDataset(rq, kind, scene, cfg, input)
	if err != nil {
		return nil, 0, err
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
		if !currentRuleOptimization(*input.Optimization, input.Drafts.Logic, input.Drafts.Style, cfg.RuleDatasetIDs()) {
			p := invalid("润色结果与当前草稿或数据集范围不匹配", "/optimization")
			p.Details = body{"reason": "STALE_RULE_OPTIMIZATION"}
			return ruleEffectResult{}, p
		}
		if input.Optimization.HasConflictForDataset(scopeID, input.Drafts.Logic, input.Drafts.Style) {
			return ruleEffectResult{}, invalid("请先处理适用于该数据集的冲突", "/optimization")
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
	slot := s.processedSlot(rq, time.Now(), "rule-sample", rq.account.user, kind, scene.Code, scene.Config, input, rulePreviewSampleSize, scope)
	computed := false
	cached, status, err := reuseProcessed(rq.r.Context(), slot, func() (cachedRuleSample, error) {
		computed = true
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
	return value, nil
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

// preparePolishedDatasets runs the editor's data stage after the field-aware
// polish. Expose individual failures in progress; the corresponding data card
// reports its diagnostic while the valid polish remains available for editing.
func (s *Server) preparePolishedDatasets(rq *request, kind string, scene *object, cfg engine.Config, input ruleAgentInput, polish *engine.RuleOptimization) error {
	input.PrepareData = false
	input.Optimization = polish
	originalScope := s.previewGrantScope(rq, sceneDatasets(cfg))
	report := func(message string) error {
		if rq.previewStream == nil {
			return nil
		}
		return rq.previewStream.sendPiActivity(piActivity{Stage: "executing", Message: message})
	}
	for i, ds := range sceneDatasets(cfg) {
		scope := rulePreviewScope(cfg, ds.DatasetID)
		if polish.HasConflictForDataset(scope, input.Drafts.Logic, input.Drafts.Style) {
			continue
		}
		input.DatasetID = ds.DatasetID
		binding, _ := s.resolveTable(rq.tenant, ds.TableID)
		name := effectDatasetName(ds, binding.Table.Name, i)
		if err := report(fmt.Sprintf("正在加工第 %d 个数据集「%s」。", i+1, name)); err != nil {
			return err
		}
		value, err := s.nextPreviewDataset(rq, kind, scene, cfg, input)
		message := "已完成「" + name + "」的数据加工。"
		if err != nil {
			p := asProblem(err)
			if rq.r.Context().Err() != nil || p.Status == 403 || p.Status == 404 || p.Status == 409 {
				return err
			}
			message = "「" + name + "」暂未完成加工：" + p.Message
		} else if value.Fallback != nil {
			message = "「" + name + "」：" + value.Fallback.Message
		}
		if err := report(message); err != nil {
			return err
		}
	}
	if err := s.recheckAgentScene(rq, kind, scene); err != nil {
		return err
	}
	if originalScope != s.previewGrantScope(rq, sceneDatasets(cfg)) {
		return denied()
	}
	return nil
}

// previewUnitConclusion uses the same cached dataset projections as the editor's
// data tab. Each cache miss gets a short transaction and its own sequential scan.
func (s *Server) previewUnitConclusion(rq *request, kind string, scene *object, cfg engine.Config, input ruleAgentInput) (any, int, error) {
	if input.DatasetID != "" {
		return nil, 0, invalid("单元结论使用本单元配置的数据集", "/datasetId")
	}
	ctx := rq.r.Context()
	if err := rq.tx.Commit(ctx); err != nil {
		return nil, 0, err
	}
	_ = http.NewResponseController(rq.w).SetWriteDeadline(time.Now().Add(datasetAuthoringBudget(len(sceneDatasets(cfg)))))
	originalScope := s.previewGrantScope(rq, sceneDatasets(cfg))
	cfg.AgentLogicRules, cfg.AgentStyleRules, cfg.RuleOptimization = input.Drafts.Logic, input.Drafts.Style, input.Optimization
	design := rulePreviewAnalysis(cfg, scene.Config)
	inputs := []conclusionDatasetInput{}
	joint := map[string]*combinedGroup{}
	for _, ds := range sceneDatasets(cfg) {
		input.DatasetID = ds.DatasetID
		value, err := s.nextPreviewDataset(rq, kind, scene, cfg, input)
		if err != nil {
			return nil, 0, err
		}
		binding, _ := s.resolveTable(rq.tenant, ds.TableID)
		d := reportDataset(cfg, scene.Code, cfg.Name, design, ds.DatasetID, effectDatasetName(ds, binding.Table.Name, len(inputs)))
		if value.Fallback != nil {
			return body{"unitConclusion": nil, "fallback": value.Fallback}, 200, nil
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
		if err := value.contribution.collect(joint, d, len(inputs)); err != nil {
			return nil, 0, err
		}
		inputs = append(inputs, d)
	}
	inputs = appendJointResults(inputs, joint)
	report, err := s.synthesizeProcessed(ctx, cfg.Name, design, inputs)
	if err != nil {
		return nil, 0, err
	}
	if err := s.recheckAgentScene(rq, kind, scene); err != nil {
		return nil, 0, err
	}
	if originalScope != s.previewGrantScope(rq, sceneDatasets(cfg)) {
		return nil, 0, denied()
	}
	return body{"unitConclusion": report}, 200, nil
}
