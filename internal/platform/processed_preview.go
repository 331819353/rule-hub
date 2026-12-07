package platform

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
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
		p := invalid("润色结果与当前草稿或数据集范围不匹配，请重新润色后再预览。", "/optimization")
		p.Details = body{"reason": "STALE_RULE_OPTIMIZATION"}
		return p
	}
	// Conflicts are advice: adoptedRuleOptimization has already replaced a
	// conflicting result with the drafts, so no scope is refused here.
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
	// The per-request API scope cache is a map; concurrent datasets keep their own.
	part.apiInputScopes = nil
	return s.cachedSceneDataset(&part, kind, scene, cfg, input)
}

// previewUnitConclusion reuses the processed datasets from the current effect
// preview. Each cache miss gets a short transaction and its own sequential scan.
func (s *Server) previewUnitConclusion(rq *request, kind string, scene *object, cfg engine.Config, input ruleAgentInput) (any, int, error) {
	if input.DatasetID != "" {
		return nil, 0, invalid("单元结论使用本单元配置的数据集", "/datasetId")
	}
	if input.Optimization == nil || input.SampleOnly {
		return nil, 0, invalid("生成结论前请先保存规则草稿并加工数据", "/optimization")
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
	defer requestDeadline(rq, datasetAuthoringBudget(len(datasets)))()
	ctx = rq.r.Context()
	originalScope := s.previewGrantScope(rq, datasets)
	if err := rulePreviewActivity(ctx, "executing", fmt.Sprintf("正在并行加工 %d 个数据集（最多同时 %d 个）。", len(datasets), s.previewWorkers())); err != nil {
		return nil, 0, err
	}
	outcomes := s.processPreviewDatasets(rq, kind, scene, cfg, input, datasets, inputs, nil)
	// A failed dataset gets one more run with feedback on why it failed, while
	// the request still has room for that run and the combined conclusion.
	retry := map[int]string{}
	for i, o := range outcomes {
		if o.err != nil && retryableDatasetFailure(o.err) {
			retry[i] = cmp.Or(piReasonFeedback(o.err), "retry_incomplete")
		}
	}
	if deadline, ok := ctx.Deadline(); len(retry) > 0 && ctx.Err() == nil && (!ok || time.Until(deadline) >= 2*piTopicReportBudget) {
		for _, i := range slices.Sorted(maps.Keys(retry)) {
			if err := rulePreviewActivity(ctx, "retrying", fmt.Sprintf("数据集「%s」加工失败（%s），正在带上失败原因重试一次。", inputs[i].Name, datasetFailureSummary(outcomes[i].err))); err != nil {
				return nil, 0, err
			}
		}
		again := s.processPreviewDatasets(rq, kind, scene, cfg, input, datasets, inputs, retry)
		for i := range retry {
			outcomes[i] = again[i]
		}
	}
	if ctx.Err() != nil {
		return nil, 0, ctx.Err()
	}
	included, statuses, missing, fallback, err := assembleConclusionInputs(inputs, outcomes, rq.id)
	if err != nil {
		return nil, 0, err
	}
	if fallback != nil {
		return body{"unitConclusion": nil, "fallback": conclusionPreviewFallback(fallback)}, 200, nil
	}
	if len(missing) > 0 {
		// The writer must say which datasets the conclusion does not cover.
		design = strings.TrimSpace(unitDesignOrDefault(design) + "\n\n本次未纳入综合结论的数据集：" + strings.Join(missing, "、") +
			"。结论只依据已纳入的数据集，请在开头说明缺少这些数据集，不推测其数据。")
	}
	if err := rulePreviewActivity(ctx, "executing", fmt.Sprintf("已核对 %d/%d 个数据集的加工结果，正在汇总综合结论。", countProcessed(statuses), len(datasets))); err != nil {
		return nil, 0, err
	}
	report, err := s.synthesizeProcessed(ctx, cfg.Name, design, included)
	if err != nil {
		// The processed datasets took minutes to build. A failed last model call
		// must not throw them away: return what was computed and the reason the
		// conclusion is missing, so the author sees the data and the failure.
		if ctx.Err() != nil || !recoverablePiFailure(err) {
			return nil, 0, err
		}
		p := asProblem(err)
		return body{"unitConclusion": nil, "datasets": statuses, "conclusionError": conclusionFailureMessage(p), "conclusionCode": p.Code}, 200, nil
	}
	if err := s.recheckAgentScene(rq, kind, scene); err != nil {
		return nil, 0, err
	}
	if originalScope != s.previewGrantScope(rq, datasets) {
		return nil, 0, denied()
	}
	return body{"unitConclusion": report, "datasets": statuses}, 200, nil
}

// conclusionFailureMessage names the stage that failed, so the message is not
// mistaken for "this data has no findings".
func conclusionFailureMessage(p *problem) string {
	message := p.Message
	if len(p.Issues) > 0 {
		message += " · " + p.Issues[0].Message
	}
	return message
}

// assembleConclusionInputs turns dataset outcomes into the writer's inputs.
// Processed datasets enter in order with any joint statistics; failed and
// unconfigured ones are reported in statuses and named in missing. A failure
// other than a dataset's own processing stops the preview, and so does the
// case where no dataset could be processed.
func assembleConclusionInputs(inputs []conclusionDatasetInput, outcomes []previewDatasetOutcome, requestID string) (
	included []conclusionDatasetInput, statuses []body, missing []string, fallback *processingFallback, err error) {
	var firstFailure error
	for _, o := range outcomes {
		if o.err == nil {
			continue
		}
		if !datasetProcessingFailure(o.err) {
			return nil, nil, nil, nil, o.err
		}
		firstFailure = cmp.Or(firstFailure, o.err)
	}
	joint := map[string]*combinedGroup{}
	statuses = make([]body, len(outcomes))
	for i, o := range outcomes {
		d := inputs[i]
		status := body{"id": d.Dataset, "name": d.Name}
		statuses[i] = status
		switch {
		case o.unconfigured:
			status["status"] = "unconfigured"
			missing = append(missing, "「"+d.Name+"」（尚未配置结果表）")
			continue
		case o.err != nil:
			p := asProblem(o.err)
			status["status"], status["error"], status["errorStatus"], status["requestId"] = "failed", p, p.Status, requestID
			missing = append(missing, "「"+d.Name+"」（加工失败："+datasetFailureSummary(o.err)+"）")
			continue
		}
		value := o.value
		if value.Fallback != nil {
			return nil, nil, nil, value.Fallback, nil
		}
		if value.SampleKind != "processed" && value.SampleKind != "grouped" {
			return nil, nil, nil, nil, invalid("生成结论前请先完成数据加工", "/optimization")
		}
		rows, err := json.Marshal(value.Sample)
		if err != nil {
			return nil, nil, nil, nil, err
		}
		var sample engine.Result
		if err := decodeProcessed(rows, &sample); err != nil {
			return nil, nil, nil, nil, err
		}
		d.Columns, d.Partial = sample.Columns, value.Truncated || value.ScanLimited
		for _, row := range sample.Rows {
			d.Rows = append(d.Rows, row.Data)
		}
		if err := value.contribution.collect(joint, d, len(included)); err != nil {
			return nil, nil, nil, nil, err
		}
		included = append(included, d)
		status["status"] = "processed"
		if len(value.CapabilityGaps) > 0 {
			status["capabilityGaps"] = value.CapabilityGaps
		}
	}
	if len(included) == 0 {
		if firstFailure != nil {
			return nil, nil, nil, nil, firstFailure
		}
		return nil, nil, nil, nil, invalid("没有已配置结果表的数据集，无法生成综合结论", "/datasets")
	}
	included = appendJointResults(included, joint)
	if len(missing) > 0 {
		// Joint statistics lack the missing datasets' rows.
		for i := range included {
			if strings.HasPrefix(included[i].Dataset, "combined/") {
				included[i].Partial = true
			}
		}
	}
	return included, statuses, missing, nil, nil
}

// previewDatasetConcurrency caps how many datasets one preview processes at
// once. Each dataset reads its source and then waits on the model, so a unit
// preview's wall time is the model time divided by this number: 15 datasets at
// 3 in parallel spent over three minutes on authoring alone.
const previewDatasetConcurrency = 6

// previewWorkers is how many datasets run at once. A dataset holds one pool
// connection only while it reads its source and then waits on the model, so the
// pool bounds this number apart from one connection kept for the request and one
// spare: the previous half-pool cap ran 15 datasets four at a time and spent
// extra minutes waiting.
func (s *Server) previewWorkers() int {
	if s.store.db == nil {
		return previewDatasetConcurrency
	}
	return max(1, min(previewDatasetConcurrency, int(s.store.db.Config().MaxConns)-2))
}

// previewDatasetOutcome is one dataset's processing result or failure.
type previewDatasetOutcome struct {
	value        ruleEffectResult
	err          error
	unconfigured bool
}

// processPreviewDatasets processes datasets concurrently, each in its own
// request copy and transaction. retry nil runs every dataset; otherwise only
// the listed datasets run again, each sending its repair feedback key to Pi.
func (s *Server) processPreviewDatasets(rq *request, kind string, scene *object, cfg engine.Config, input ruleAgentInput,
	datasets []engine.Dataset, inputs []conclusionDatasetInput, retry map[int]string) []previewDatasetOutcome {
	outcomes := make([]previewDatasetOutcome, len(datasets))
	var indexes []int
	for i := range datasets {
		if _, again := retry[i]; retry == nil || again {
			indexes = append(indexes, i)
		}
	}
	slots := make(chan struct{}, s.previewWorkers())
	var wg sync.WaitGroup
	for _, i := range indexes {
		ds := datasets[i]
		if ds.TableID == "" {
			outcomes[i] = previewDatasetOutcome{unconfigured: true}
			continue
		}
		wg.Add(1)
		go func(i int, ds engine.Dataset) {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			ctx := context.WithValue(rq.r.Context(), piDatasetLabelKey{}, inputs[i].Name)
			if feedback := retry[i]; feedback != "" {
				ctx = context.WithValue(ctx, piRetryFeedbackKey{}, feedback)
			}
			worker := *rq
			worker.r = rq.r.WithContext(ctx)
			worker.apiInputScopes = nil
			datasetInput := input
			datasetInput.DatasetID = ds.DatasetID
			value, err := s.nextPreviewDataset(&worker, kind, scene, cfg, datasetInput)
			outcomes[i] = previewDatasetOutcome{value: value, err: err}
		}(i, ds)
	}
	wg.Wait()
	return outcomes
}

// datasetProcessingFailure reports a failure of one dataset's own processing
// (model, sandbox, check or source), which leaves that dataset out of the
// combined conclusion instead of failing the whole preview.
func datasetProcessingFailure(err error) bool {
	var p *problem
	if !errors.As(err, &p) {
		return false
	}
	if p.Details["responsibility"] == "platform" {
		return true
	}
	switch p.Code {
	case "SOURCE_TIMEOUT", "SOURCE_UNAVAILABLE", "CALCULATION_SOURCE_CHANGED":
		return true
	}
	return false
}

// retryableDatasetFailure excludes failures another run cannot change: a model
// that is not configured or refuses the request, or input over the size limit.
func retryableDatasetFailure(err error) bool {
	if !datasetProcessingFailure(err) {
		return false
	}
	switch asProblem(err).Code {
	case "PI_NOT_CONFIGURED", "PI_PROTOCOL_ERROR", "PI_INPUT_TOO_LARGE":
		return false
	}
	return true
}

// datasetFailureSummary names a dataset failure in a few words for the log and
// the conclusion writer.
func datasetFailureSummary(err error) string {
	p := asProblem(err)
	reason, _ := p.Details["reason"].(string)
	switch {
	case reason == "timeout" || p.Code == "PI_TIMEOUT":
		return "模型超时"
	case reason == "turn_limit":
		return "模型轮次用完"
	case reason == "validation_limit" || p.Code == "INVALID_PI_OUTPUT":
		return "结果未通过校验"
	case p.Code == "PI_RATE_LIMIT":
		return "模型限流"
	case p.Code == "PI_UNAVAILABLE":
		return "分析服务不可用"
	case p.Code == "CALCULATION_MISMATCH":
		return "计算复核不一致"
	}
	return p.Message
}

// countProcessed counts the datasets that entered the conclusion.
func countProcessed(statuses []body) int {
	n := 0
	for _, status := range statuses {
		if status["status"] == "processed" {
			n++
		}
	}
	return n
}
