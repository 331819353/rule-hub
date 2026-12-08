package platform

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
	"rulehub/internal/engine"
)

// unitAnalysisBudget bounds one rule-configuration conclusion preview: reading
// the scoped datasets, then running the unified Pi Agent via rule-configuration MCP.
const unitAnalysisBudget = 2*piTopicReportBudget + 30*time.Second

// datasetOrdinal reads the number of a dataset id such as d2.
func datasetOrdinal(id string) int {
	n, _ := strconv.Atoi(strings.TrimPrefix(id, "d"))
	return n
}

// unitAnalysisJob is everything one analysis-unit conclusion is written from:
// the unit's design, its rules (polished + drafts), and the authorized rows of
// every dataset that could be read. Both rule previews and topic executions build one.
type unitAnalysisJob struct {
	title, design string
	logic, style  []engine.AgentRule
	optimization  *engine.RuleOptimization
	inputs        []conclusionDatasetInput
	// ids maps a dataset's rule scope to the id the agent sees (d1, d2, ...).
	ids map[string]string
	// missing names datasets left out of this unit, with the reason.
	missing []string
	meta    mcpSessionMeta
	cache   dailyCacheEntry
	refresh bool
}

// add appends one dataset's authorized rows.
func (job *unitAnalysisJob) add(section, unit, scope, name string, sample effectSample) {
	if job.ids == nil {
		job.ids = map[string]string{}
	}
	id := "d" + strconv.Itoa(len(job.inputs)+1)
	job.ids[scope] = id
	partial := sample.Truncated || sample.ScanLimited
	in := conclusionDatasetInput{
		ID:      id,
		Section: section,
		Unit:    unit,
		Dataset: scope,
		Name:    name,
		Columns: sample.Columns,
		Partial: partial,
		Rows:    make([]body, 0, len(sample.Rows)),
	}
	for _, row := range sample.Rows {
		in.Rows = append(in.Rows, row.Data)
	}
	job.inputs = append(job.inputs, in)
}

// hasRows reports whether any read dataset returned at least one row.
func (job *unitAnalysisJob) hasRows() bool {
	return slices.ContainsFunc(job.inputs, func(d conclusionDatasetInput) bool { return len(d.Rows) > 0 })
}

func (job *unitAnalysisJob) isComplete() bool {
	if len(job.missing) > 0 {
		return false
	}
	return !slices.ContainsFunc(job.inputs, func(d conclusionDatasetInput) bool { return d.Partial })
}

func readDailyCacheContext[T any](ctx context.Context, entry dailyCacheEntry, target *T) bool {
	if entry.client == nil || !time.Now().Before(entry.expires) {
		return false
	}
	data, err := entry.client.Get(ctx, entry.key).Bytes()
	if err != nil {
		if !errors.Is(err, redis.Nil) && ctx.Err() == nil {
			slog.Warn("unit conclusion cache read unavailable", "error", err)
		}
		return false
	}
	if !json.Valid(data) {
		return false
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var record struct{ Value *T }
	if decoder.Decode(&record) == nil && record.Value != nil {
		*target = *record.Value
		return true
	}
	return false
}

func writeDailyCacheContext(ctx context.Context, entry dailyCacheEntry, value any, replace bool) {
	if entry.client == nil || !time.Now().Before(entry.expires) || ctx.Err() != nil {
		return
	}
	data, err := json.Marshal(struct{ Value any }{value})
	if err == nil {
		args := redis.SetArgs{ExpireAt: entry.expires}
		if !replace {
			args.Mode = "NX"
		}
		err = entry.client.SetArgs(ctx, entry.key, data, args).Err()
	}
	if err != nil && !errors.Is(err, redis.Nil) && ctx.Err() == nil {
		slog.Warn("unit conclusion cache write unavailable", "error", err)
	}
}

// runUnitAnalysis invokes the global unified Pi Agent with the
// "rule-configuration" skill and a freshly minted scoped MCP execution token
// bound to /internal/v1/mcp/rule-config.
func (s *Server) runUnitAnalysis(ctx context.Context, job *unitAnalysisJob) (*topicConclusionReport, error) {
	if !job.hasRows() {
		return nil, nil
	}
	if job.cache.client != nil && job.isComplete() && !job.refresh {
		var cached topicConclusionReport
		if readDailyCacheContext(ctx, job.cache, &cached) && strings.TrimSpace(cached.Title) != "" && len(cached.Sections) > 0 {
			_ = rulePreviewActivity(ctx, "cached", "已命中当日缓存结论。")
			return &cached, nil
		}
	}
	if s.piAgent == nil {
		return nil, issue(503, "PI_NOT_CONFIGURED", "当前环境尚未启用综合结论服务", "")
	}
	handler := newRuleConfigMCPHandler(job)
	token, cleanup := s.mcp.register(mcpRuleConfigDomain, job.meta, handler, mcpDefaultTokenTTL)
	defer cleanup()

	reqBody := unifiedAgentRequest{
		Skill:          mcpRuleConfigDomain,
		MCPURL:         s.mcpEndpointURL(mcpRuleConfigDomain),
		ExecutionToken: token,
		Task: &unifiedAgentTask{
			Title: job.title,
			Mode:  cmp.Or(job.meta.Mode, "preview"),
			Notes: job.missing,
		},
	}

	var returned topicConclusionReport
	var report *topicConclusionReport
	err := s.piAgent.runSkill(ctx, reqBody, &returned, func() error {
		if accepted := handler.acceptedReport(); accepted != nil {
			report = accepted
			return nil
		}
		if strings.TrimSpace(returned.Title) != "" && len(returned.Sections) > 0 {
			r := returned
			if r.Method == "" {
				r.Method = "unit-analysis"
			}
			report = &r
			return nil
		}
		return invalidPiOutput()
	})
	if err != nil {
		return nil, err
	}
	if report != nil {
		report.Method = "unit-analysis"
		if job.cache.client != nil && job.isComplete() {
			writeDailyCacheContext(ctx, job.cache, report, job.refresh)
		}
	}
	return report, nil
}

type cachedUnitPreview struct {
	QueriedAt   time.Time              `json:"queriedAt"`
	Report      *topicConclusionReport `json:"report"`
	Datasets    []body                 `json:"datasets"`
	TableScopes map[string]string      `json:"tableScopes,omitempty"`
}

func (s *Server) unitPreviewCacheEntry(at time.Time, tenantID, actor, kind, code string, unitConfig json.RawMessage, drafts ruleDrafts, opt *engine.RuleOptimization, grantScope string, parameterAssets map[string]parameterAsset) dailyCacheEntry {
	if s.dailyCache == nil {
		return dailyCacheEntry{}
	}
	identity := fingerprint([]any{
		fingerprint(s.cursorKey), tenantID, actor, kind, code,
		fingerprint(unitConfig), drafts, opt, grantScope, parameterAssets,
	})
	return newDailyCacheEntry(s.dailyCache, at, "unit-preview-v2", identity)
}

// analyzeUnitPreview generates a unified structured unit conclusion for a rule
// configuration draft using the global unified Pi Agent via rule-configuration Skill+MCP
// over full authorized datasets, reusing today's daily cache unless refresh is requested.
func (s *Server) analyzeUnitPreview(rq *request, kind string, scene *object, cfg engine.Config, input ruleAgentInput) (any, int, error) {
	started := time.Now()
	datasets := sceneDatasets(cfg)
	design := rulePreviewAnalysis(cfg, scene.Config)
	ctx := rq.r.Context()
	if err := rq.tx.Commit(ctx); err != nil {
		return nil, 0, err
	}
	defer requestDeadline(rq, unitAnalysisBudget)()
	ctx = rq.r.Context()
	originalScope := s.previewGrantScope(rq, datasets)
	var opt *engine.RuleOptimization
	if input.Optimization != nil && currentRuleOptimization(*input.Optimization, input.Drafts.Logic, input.Drafts.Style, cfg.RuleDatasetIDs()) {
		executed := executedRuleOptimization(*input.Optimization, input.Drafts.Logic, input.Drafts.Style)
		opt = &executed
	} else {
		draftOpt := draftRuleOptimization(input.Drafts)
		opt = &draftOpt
	}

	previewCache := s.unitPreviewCacheEntry(started, rq.tenant.ID, rq.account.user, kind, scene.Code, scene.Config, input.Drafts, opt, originalScope, rq.tenant.ParameterAssets)
	var cached cachedUnitPreview
	if !input.Refresh && readDailyCache(previewCache, rq, &cached, nil) && cached.Report != nil {
		if err := s.recheckAgentScene(rq, kind, scene); err != nil {
			return nil, 0, err
		}
		if originalScope != s.previewGrantScope(rq, datasets) {
			return nil, 0, denied()
		}
		result := body{
			"unitConclusion": cached.Report,
			"datasets":       cached.Datasets,
			"cachedAt":       cached.QueriedAt,
			"generatedAt":    cached.QueriedAt,
		}
		s.saveEffectPreviewHistory(ctx, rq.tenant.ID, kind, scene.Code, rq.account.user, originalScope, result, previewHistoryMeta{
			DraftRevision: scene.DraftRevision,
			TableScopes:   cached.TableScopes,
		}, cached.QueriedAt)
		return result, 200, nil
	}

	if err := rulePreviewActivity(ctx, "executing", fmt.Sprintf("正在读取 %d 个数据集的全量授权数据。", len(datasets))); err != nil {
		return nil, 0, err
	}
	job := &unitAnalysisJob{
		title:        cfg.Name,
		design:       design,
		logic:        input.Drafts.Logic,
		style:        input.Drafts.Style,
		optimization: opt,
		meta: mcpSessionMeta{
			TenantID:   rq.tenant.ID,
			Actor:      rq.account.user,
			Mode:       "preview",
			GrantScope: originalScope,
		},
		cache:   s.unitConclusionCacheEntry(started, rq.tenant.ID, rq.account.user, scene.Code, 0, scene.Config, originalScope, nil, rq.tenant.ParameterAssets, true),
		refresh: input.Refresh,
	}
	var (
		samples  []effectSample
		statuses = make([]body, 0, len(datasets))
		first    error
	)
	for i, ds := range datasets {
		binding, _ := s.resolveTable(rq.tenant, ds.TableID)
		name := effectDatasetName(ds, binding.Table.Name, i)
		scope := rulePreviewScope(cfg, ds.DatasetID)
		status := body{"id": scope, "name": name}
		statuses = append(statuses, status)
		if ds.TableID == "" {
			status["status"] = "unconfigured"
			job.missing = append(job.missing, "「"+name+"」（尚未配置结果表）")
			continue
		}
		sample, partial, err := s.readAnalysisDataset(rq, cfg, ds.DatasetID)
		if err != nil {
			if ctx.Err() != nil || asProblem(err).Status == 403 {
				return nil, 0, err
			}
			p := asProblem(err)
			status["status"], status["error"], status["errorStatus"], status["requestId"] = "failed", p, p.Status, rq.id
			job.missing = append(job.missing, "「"+name+"」（读取失败："+datasetFailureSummary(err)+"）")
			if first == nil {
				first = err
			}
			continue
		}
		if partial != nil {
			dsPartial := datasetPartial{DatasetID: ds.DatasetID, Name: name, partialRead: *partial}
			job.missing = append(job.missing, dsPartial.note())
		}
		job.add(scene.Code, cfg.Name, scope, name, sample)
		samples = append(samples, sample)
		status["status"], status["rows"] = "processed", len(sample.Rows)
	}
	if len(job.inputs) == 0 {
		if first != nil {
			return nil, 0, first
		}
		return nil, 0, invalid("没有已配置结果表的数据集，无法生成综合结论", "/datasets")
	}
	if !job.hasRows() {
		return body{"unitConclusion": nil, "datasets": statuses, "conclusionError": "当前数据范围和过滤条件下没有数据，无法生成结论。"}, 200, nil
	}
	if s.piAgent == nil {
		return nil, 0, issue(503, "PI_NOT_CONFIGURED", "当前环境尚未启用综合结论服务", "")
	}
	if err := rulePreviewActivity(ctx, "executing", fmt.Sprintf("已读取 %d/%d 个数据集的全量数据，Pi Agent 正在通过规则配置 MCP 查数并撰写单元结论。", len(job.inputs), len(datasets))); err != nil {
		return nil, 0, err
	}
	report, err := s.runUnitAnalysis(ctx, job)
	if err != nil {
		if ctx.Err() != nil || !recoverablePiFailure(err) {
			return nil, 0, err
		}
		p := asProblem(err)
		return body{"unitConclusion": nil, "datasets": statuses, "conclusionError": conclusionFailureMessage(p), "conclusionCode": p.Code}, 200, nil
	}
	if err := s.recheckAgentScene(rq, kind, scene); err != nil {
		return nil, 0, err
	}
	for _, sample := range samples {
		if err := s.verifyEffectSample(rq, sample); err != nil {
			return nil, 0, err
		}
	}
	if originalScope != s.previewGrantScope(rq, datasets) {
		return nil, 0, denied()
	}
	generatedAt := started.UTC()
	result := body{"unitConclusion": report, "datasets": statuses, "generatedAt": generatedAt}
	tableScopes := s.collectEffectTableScopes(rq, samples)
	if report != nil {
		if job.isComplete() {
			cacheVal := cachedUnitPreview{
				QueriedAt:   generatedAt,
				Report:      report,
				Datasets:    statuses,
				TableScopes: tableScopes,
			}
			if input.Refresh {
				previewCache.overwrite(rq, cacheVal)
			} else {
				previewCache.write(rq, cacheVal)
			}
		}
		s.saveEffectPreviewHistory(ctx, rq.tenant.ID, kind, scene.Code, rq.account.user, originalScope, result, previewHistoryMeta{
			DraftRevision: scene.DraftRevision,
			TableScopes:   tableScopes,
		}, generatedAt)
	}
	return result, 200, nil
}

// readAnalysisDataset reads one dataset's complete authorized rows in its own short transaction.
func (s *Server) readAnalysisDataset(rq *request, cfg engine.Config, datasetID string) (effectSample, *partialRead, error) {
	ctx := rq.r.Context()
	tx, err := s.store.db.Begin(ctx)
	if err != nil {
		return effectSample{}, nil, err
	}
	defer tx.Rollback(ctx)
	part := *rq
	part.tx = tx
	part.apiInputScopes = nil
	return s.collectCompleteEffectDataset(&part, cfg, datasetID)
}

func conclusionFailureMessage(p *problem) string {
	switch p.Code {
	case "PI_TIMEOUT":
		return "分析超时，未能按时生成结论，请稍后重试。"
	case "PI_RATE_LIMIT":
		return "分析服务当前较忙，请稍后重试。"
	case "PI_NOT_CONFIGURED":
		return "分析模型尚未配置，暂无法生成结论。"
	default:
		if p.Message != "" {
			return p.Message
		}
		return "本次分析未能生成结论，请稍后重试。"
	}
}
