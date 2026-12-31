package platform

import (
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

	"rulehub/internal/engine"
)

// A unit conclusion spends time on three things: reading the unit's datasets
// before the agent starts, its longest attempt, and the retry that attempt
// budget promises. The agent's own work grows with the number of datasets — each
// one costs a read plus the turns spent judging it — so every attempt also gets
// unitDatasetAllowance on top of the flat budget.
const (
	// unitAnalysisReadAllowance is how long reading every dataset of a unit may
	// take before the agent starts; a preview reading eighteen datasets spends
	// about ninety seconds here.
	unitAnalysisReadAllowance = 150 * time.Second
	// unitAnalysisReserve is kept for the platform's own work after the agent:
	// repairing calculations, reviewing numbers and saving the result.
	unitAnalysisReserve = 30 * time.Second
	// unitAnalysisMaxBudget bounds one unit conclusion preview whatever it reads,
	// so one long run cannot hold the request open indefinitely.
	unitAnalysisMaxBudget = 900 * time.Second

	// unitBaselineDatasets stay inside the flat attempt budget.
	unitBaselineDatasets = 6
	// unitPerDatasetAllowance is the attempt time one dataset beyond the
	// baseline adds; a preview reads one dataset per query turn.
	unitPerDatasetAllowance = 10 * time.Second
	// unitMaxDatasetAllowance caps what a dataset count may add.
	unitMaxDatasetAllowance = 120 * time.Second
)

// 后台编排（已保存单元的编排预览）没有连接在等待：模型偶尔变慢时，多等几分钟通常就能得出结论。
// 因此时限只防失控，何时停止由智能体按进展判断。合计须短于后台任务的总时限 agentRunLimit。
const (
	unitDetachedAttemptBudget = 20 * time.Minute
	unitDetachedRetryBudget   = 10 * time.Minute
	unitDetachedMaxBudget     = 25 * time.Minute
)

// unitPreviewBudget 是一次单元预览的总时限：后台编排用固定上限，其余按数据集数量计算。
func unitPreviewBudget(datasets int, detached bool) time.Duration {
	if detached {
		return unitDetachedMaxBudget
	}
	return unitAnalysisBudgetFor(datasets)
}

// stageTokenTTL 让执行令牌覆盖本次请求的剩余时间，避免长时间编排在中途失去工具权限。
func stageTokenTTL(ctx context.Context) time.Duration {
	if deadline, ok := ctx.Deadline(); ok {
		return max(mcpDefaultTokenTTL, time.Until(deadline)+time.Minute)
	}
	return mcpDefaultTokenTTL
}

// unitDatasetAllowance is the extra time a unit reading datasets datasets needs
// on top of the flat attempt budget.
func unitDatasetAllowance(datasets int) time.Duration {
	return min(time.Duration(max(datasets-unitBaselineDatasets, 0))*unitPerDatasetAllowance, unitMaxDatasetAllowance)
}

// unitAttemptBudget is one attempt of a unit stage: the flat attempt budget plus
// the time the unit's datasets add to it.
func unitAttemptBudget(datasets, attempt int) time.Duration {
	return piAttemptBudget(mcpRuleConfigDomain, attempt) + unitDatasetAllowance(datasets)
}

// unitAnalysisBudgetFor bounds one unit conclusion preview: reading the
// datasets, one full stage attempt with the recompute gate's allowance, and the
// retry the attempt budget promises. The cap is what decides whether a retry
// still fits after a long first attempt (see waitPiRetry), and leaves the
// reserve for the platform's own work when it does not.
func unitAnalysisBudgetFor(datasets int) time.Duration {
	total := unitAnalysisReadAllowance + recomputeStageAllowance + unitAnalysisReserve +
		unitAttemptBudget(datasets, 1) + unitAttemptBudget(datasets, 2)
	return min(total, unitAnalysisMaxBudget)
}

// datasetOrdinal reads the number of a dataset id such as d2.
func datasetOrdinal(id string) int {
	n, _ := strconv.Atoi(strings.TrimPrefix(id, "d"))
	return n
}

// unitAnalysisJob is everything one analysis-unit conclusion is written from:
// the unit's design, its rules (polished + drafts), and the authorized rows of
// every dataset that could be read. Both rule previews and topic executions build one.
type unitAnalysisJob struct {
	// replayed 保留本次重放的步骤来源和行引用，不传给模型或对外接口。
	replayed      []*processedDataset
	title, design string
	// requestID 是发起编排的请求编号。工具调用经由另一条连接到达，日志须靠它与请求对应。
	requestID    string
	logic, style []engine.AgentRule
	optimization *engine.RuleOptimization
	inputs       []conclusionDatasetInput
	// ids maps a dataset's rule scope to the id the agent sees (d1, d2, ...).
	ids map[string]string
	// missing names datasets left out of this unit, with the reason.
	missing []string
	// params are the unit's parameter values in effect for this request.
	params []unitParameter
	meta   mcpSessionMeta
	// fullRows 为真时，结论附带在用加工结果集的全部行（受预览上限约束），供效果预览的「数据」页展示。
	fullRows bool
	// detached 为真时，编排在后台任务中执行，不受连接等待时间限制（见 unitDetachedAttemptBudget）。
	detached bool
	// timings 记录各阶段耗时，只在单元预览中启用；failed 表示没有得到结论，随耗时写入日志。
	timings *unitTimings
	failed  bool
	// joined 为真时，结论由各批内容直接合并而成（成稿没有完成），不写入当日缓存，下次预览重新撰写。
	joined bool
	// compiled 为真时，inputs 是已发布算子链的计算结果，只按设计思路撰写、不再加工（见 compiled_writing.go）。
	compiled bool
	// requirements 是发布时确认的规则文字，仅撰写任务使用：加工规则不再执行，但其中对金额单位的要求仍约束结论。
	requirements []string
	// orchestrating 为真时是作者在单元页编排：同时独立重算，并在展示前复核结论。其他路径的单元结论只是主题综合的材料。
	orchestrating bool
	// scripts 是可在加工步骤中调用的脚本算子，没有可用算子时为 nil。
	scripts *scriptSet
	// ctx 是本次任务的上下文，加工步骤据此停止等待引擎。
	ctx context.Context
	// semantic 提供算子的语义相似度，没有配置向量模型时为 nil。
	semantic func([]engine.CustomOperator, string) map[string]float64
	// develop 开发编排中缺少的算子，只在编排预览中提供。
	develop operatorDeveloper
	// developed 是本次编排开发的算子。
	developed []developedOperator
	// ruleState 是本次编排依据的规则摘要，previous 是可供沿用的上次编排，都只用于编排预览（见 unit_incremental.go）。
	ruleState *ruleState
	previous  *incrementalBase
	// folded 是与其他数据集完全相同、不再单独加工的数据集（见 unit_processing_load.go）。
	folded []foldedDataset
	// scopeNotes 记录本次按规则文字口径重绑数据集的过程，供日志与单元上下文说明（见 rule_measure_scope.go）。
	scopeNotes []string
	// amountRules 是各单元对金额写法的要求，仅主题综合使用。
	amountRules []string
	// structured 是结构化配置的规则；不为空时加工设计由平台按规则直接映射（见 structured_rules.go），不由智能体设计。
	structured []engine.StructuredRule
}

// statedText 返回设计思路与规则的原文，以及本次参数。业务人员已写明的因素和说法可以在结论中沿用，不要求数据再次证明。
func (job *unitAnalysisJob) statedText() []string {
	out := append([]string{job.design}, job.requirements...)
	for _, rule := range slices.Concat(job.logic, job.style) {
		out = append(out, rule.Instruction)
	}
	// 参数说明本次的取数范围，如「分析月份 2026-11」。
	for _, param := range job.params {
		out = append(out, fmt.Sprintf("%s %v", param.Name, param.Value))
	}
	return out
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

// lockKey 锁定刚加入的数据集的唯一键，须在智能体开始编排之前调用。
func (job *unitAnalysisJob) lockKey(declared []string, table engine.Table) error {
	in := &job.inputs[len(job.inputs)-1]
	key, err := lockDatasetKey(*in, declared, table)
	if err != nil {
		return err
	}
	in.key, in.keys = key, keyTracker{locked: true}
	if len(key.Fields) > 0 {
		in.keys.add(key.Fields)
	}
	return nil
}

// hasRows reports whether any read dataset returned at least one row.
func (job *unitAnalysisJob) hasRows() bool {
	return slices.ContainsFunc(job.inputs, func(d conclusionDatasetInput) bool { return len(d.Rows) > 0 })
}

func (job *unitAnalysisJob) isComplete() bool {
	if len(job.missing) > 0 || job.joined {
		return false
	}
	return !slices.ContainsFunc(job.inputs, func(d conclusionDatasetInput) bool { return d.Partial })
}

// runUnitAnalysis invokes the DeerFlow agent with the
// "rule-configuration" skill and a freshly minted scoped MCP execution token
// bound to /internal/v1/mcp/rule-config.
func (s *Server) runUnitAnalysis(ctx context.Context, job *unitAnalysisJob) (*topicConclusionReport, error) {
	job.ctx = ctx
	report, err := s.runUnitAnalysisStages(ctx, job)
	if err == nil && report != nil {
		// A conclusion that did not pass every check is still delivered, but
		// marked and written to the audit log with the reasons.
		if reasons := unverifiedReasons(report); len(reasons) > 0 {
			report.Unverified = append(reasons, report.Unverified...)
			s.auditUnverified(ctx, job, reasons)
		}
		// 无法检查不等于算错：只标注，不阻止发版，也不影响沿用已有设计，因此不并入 unverifiedReasons。
		if reason := uncheckedReason(report); reason != "" {
			report.Unverified = append(report.Unverified, reason)
			s.auditUnverified(ctx, job, []string{reason})
		}
		if v := report.Verification; v != nil && len(v.OffFlow) > 0 {
			reason := "「" + strings.Join(v.OffFlow[:min(len(v.OffFlow), uncheckedRulesMost)], "」「") + "」" + offFlowNotice
			report.Unverified = append(report.Unverified, reason)
			s.auditUnverified(ctx, job, []string{reason})
		}
	}
	return report, err
}

const (
	// offFlowNotice 说明实际加工与规则页展示的步骤不同，数值另有核对，因此只标注。
	offFlowNotice = "的实际加工步骤与规则页展示的不一致，请核对口径"
	// lineageNotice、uncheckedNotice 与 lengthNotice 说明核对范围或篇幅有限，不表示结论有错，因此不妨碍发版（见 releaseBlockers）。
	lineageNotice   = "缺少逐行血缘，按规则的逐行断言未能执行"
	uncheckedNotice = "的加工结果无法按规则核对，相关数值未经验证"
	lengthNotice    = "结论篇幅超出上限，部分内容没有列出"
)

// releaseBlockers 从未验证说明中取出发版前必须解决的各项。
func releaseBlockers(unverified []string) []string {
	return slices.DeleteFunc(slices.Clone(unverified), func(reason string) bool {
		return strings.HasSuffix(reason, lineageNotice) || strings.HasSuffix(reason, uncheckedNotice) || strings.HasSuffix(reason, offFlowNotice) || reason == lengthNotice
	})
}

// uncheckedRulesMost 是未验证说明中最多列出的规则名称数。
const uncheckedRulesMost = 5

// uncheckedReason 说明哪些规则的核对项没能执行，全部执行过时返回空。
func uncheckedReason(r *topicConclusionReport) string {
	if r.Verification == nil || len(r.Verification.Unchecked) == 0 {
		return ""
	}
	titles := r.Verification.Unchecked
	text := "规则「" + strings.Join(titles[:min(len(titles), uncheckedRulesMost)], "」「") + "」"
	if len(titles) > uncheckedRulesMost {
		text += fmt.Sprintf("等 %d 条", len(titles))
	}
	return text + uncheckedNotice
}

// unverifiedReasons lists the checks a delivered conclusion did not pass.
func unverifiedReasons(r *topicConclusionReport) []string {
	var out []string
	if v := r.Verification; v != nil {
		if v.Status == verificationUnverified || v.Status == verificationFailed {
			wording := 0
			for _, f := range v.Failures {
				if f.wording() {
					wording++
				}
			}
			if processing := len(v.Failures) - wording; processing > 0 || wording == 0 {
				out = append(out, fmt.Sprintf("加工核验未通过（%d 项失败）", processing))
			}
			if wording > 0 {
				out = append(out, fmt.Sprintf("%d 处表述没有按规则写明", wording))
			}
		}
		if v.Downgraded > 0 {
			out = append(out, fmt.Sprintf("%d 个加工结果集使用了 SQL 步骤或没有保留行号的自订算子，"+lineageNotice, v.Downgraded))
		}
	}
	if check := r.ClaimCheck; check != nil && (check.Status == claimsUnverified || len(check.Remaining) > 0) {
		out = append(out, "结论中仍有表述与数据不符")
	}
	if n := r.NumberCheck; n != nil && (n.Status == numberCheckUnverified || n.Status == numberCheckUnmatched) {
		if len(n.Unmatched) > 0 || len(n.Misattributed) == 0 {
			out = append(out, fmt.Sprintf("%d 个数字未能对应到加工或查询结果", len(n.Unmatched)))
		}
		if len(n.Misattributed) > 0 {
			out = append(out, fmt.Sprintf("%d 个数字与所说的对象不符", len(n.Misattributed)))
		}
	}
	if rc := r.Recompute; rc != nil && (rc.Status == recomputeUnverified || rc.Status == recomputeMismatched) {
		out = append(out, "独立重算与结论数字不一致")
	}
	return out
}

// auditUnverified writes one audit event for a conclusion delivered
// unverified. Failure to write is logged, never fails the analysis.
func (s *Server) auditUnverified(ctx context.Context, job *unitAnalysisJob, reasons []string) {
	if s.store.db == nil || job.meta.TenantID == "" {
		return
	}
	requestID, _ := ctx.Value(piRequestIDKey{}).(string)
	object := clipBytes(fmt.Sprintf("%s：%s", cmp.Or(job.title, "单元结论"), strings.Join(reasons, "；")), 1000)
	if err := s.store.audit(context.WithoutCancel(ctx), job.meta.TenantID, cmp.Or(requestID, "unit-analysis"), cmp.Or(job.meta.Actor, "system"), auditConclusionUnverified, object); err != nil {
		slog.Warn("write unverified conclusion audit", "error", err)
	}
}

// runUnitAnalysisStages runs the unit's agent stages and returns the
// accepted conclusion.
func (s *Server) runUnitAnalysisStages(ctx context.Context, job *unitAnalysisJob) (*topicConclusionReport, error) {
	if !job.hasRows() {
		return nil, nil
	}
	agent := s.skillAgent()
	if agent == nil {
		return nil, issue(503, "PI_NOT_CONFIGURED", "当前环境尚未启用综合结论服务", "")
	}
	// 规则文字要求的口径与卡片绑定的数据集不一致时，先换成同一份数据的对应口径数据集（见
	// rule_measure_scope.go）：否则规则在数据上无法执行，智能体改用正确口径的数据集又会被范围核对
	// 判成「规则不适用于该数据集」。
	if notes := alignRuleScopes(job.optimization, job.datasetNames()); len(notes) > 0 {
		job.scopeNotes = notes
		slog.InfoContext(ctx, "rule dataset scope aligned to measure", "title", job.title, "notes", notes)
	}
	job.requestID, _ = ctx.Value(piRequestIDKey{}).(string)
	handler := newRuleConfigMCPHandler(job)
	handler.numberMode = s.numberCheckMode()
	handler.unitDeadline, _ = ctx.Deadline()
	// 已发布结论的数字必须逐个对得上算子链结果，不随全局开关放宽。
	if job.compiled {
		handler.numberMode = numberCheckEnforce
	}
	// 新请求禁止启动内嵌数据库重算或数值仲裁。保留原有数字台账和行级核验。
	handler.recomputeMode = recomputeOff
	defer func() {
		job.developed = handler.developed
		if job.orchestrating {
			slog.InfoContext(ctx, "unit processing statistics", "title", job.title, "aggregate_hits", handler.reuse.aggregatesReused(), "call_hits", handler.reuse.callsReused())
		}
	}()

	// runStage executes one agent session against a stage handler with its
	// own scoped token. label names the stage in activity messages; notes go
	// to the agent with the task.
	var runStage unitStageRunner = func(ctx context.Context, stage *ruleConfigMCPHandler, label string, notes []string) (*topicConclusionReport, error) {
		token, cleanup := s.mcp.register(mcpRuleConfigDomain, job.meta, stage, stageTokenTTL(ctx))
		defer cleanup()
		// The stage budget bounds this attempt; the recompute gate keeps its own
		// run inside it. Both the Go deadline and Pi's run budget get the unit's
		// dataset allowance, so a unit that reads many datasets is not cut off
		// mid-work.
		allowance := unitDatasetAllowance(len(job.inputs))
		stageBudget := piAttemptBudget(mcpRuleConfigDomain, 1) + allowance
		if override, ok := ctx.Value(piBudgetKey{}).(time.Duration); ok {
			stageBudget = override
		} else if !stage.drafting() && stage.recomputeRun != nil &&
			stage.recomputeMode != "" && stage.recomputeMode != recomputeOff {
			// The recompute gate runs inside this stage's submissions, so each
			// attempt gets its allowance on top; it reaches both the Go attempt
			// timeout and Pi's run budget.
			stageBudget += recomputeStageAllowance
			allowance += recomputeStageAllowance
		}
		if _, overridden := ctx.Value(piBudgetKey{}).(time.Duration); stage.drafting() || job.detached && !overridden {
			plan := piAttemptPlan{First: unitDetachedAttemptBudget, Retry: unitDetachedRetryBudget}
			if stage.drafting() {
				plan = piAttemptPlan{First: batchAttemptBudget, Retry: batchRetryBudget}
			}
			ctx = context.WithValue(ctx, piAttemptPlanKey{}, plan)
			stageBudget = plan.First
		}
		ctx = context.WithValue(ctx, piBudgetAllowanceKey{}, allowance)
		stage.stageDeadline = time.Now().Add(stageBudget)
		if deadline, ok := ctx.Deadline(); ok && deadline.Before(stage.stageDeadline) {
			stage.stageDeadline = deadline
		}
		if label != "" {
			name, _ := ctx.Value(piDatasetLabelKey{}).(string)
			ctx = context.WithValue(ctx, piDatasetLabelKey{}, strings.TrimSpace(name+" · "+label))
		}
		reqBody := unifiedAgentRequest{
			Skill: mcpRuleConfigDomain,
			accepted: func() bool {
				if stage.drafting() {
					return stage.groupFinding(stage.batch) != nil
				}
				return stage.acceptedReport() != nil
			},
			MCPURL:         s.mcpEndpointURL(mcpRuleConfigDomain),
			ExecutionToken: token,
			Task: &unifiedAgentTask{
				Title: job.title,
				Mode:  cmp.Or(job.meta.Mode, "preview"),
				Notes: notes,
			},
		}
		var returned topicConclusionReport
		var report *topicConclusionReport
		err := agent.runSkill(ctx, reqBody, &returned, func() error {
			// A batch delivers its draft to the shared state only.
			if stage.drafting() {
				if stage.groupFinding(stage.batch) != nil {
					return nil
				}
				return invalidPiOutput()
			}
			if accepted := stage.acceptedReport(); accepted != nil {
				report = accepted
				return nil
			}
			if !job.orchestrating && strings.TrimSpace(returned.Title) != "" && len(returned.Sections) > 0 {
				r := returned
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
		}
		return report, nil
	}

	if gaps := handler.unreachableCalculations(); len(gaps) > 0 {
		return nil, issue(422, "CALCULATION_INCOMPLETE", unreachableMessage(gaps, job.missing), "/datasets")
	}

	var report *topicConclusionReport
	var err error
	var recomputed func(*ruleConfigMCPHandler) *chainRecomputeReport
	orchestrated := job.timings.track("orchestrate")
	if !job.compiled {
		// 独立重算与编排同时进行，等待时间基本不增加。
		designed := job.timings.track("design")
		if len(job.structured) > 0 {
			// 结构化规则的链路由平台确定性映射，没有模型参与，不需要另起一次独立重算来交叉核对。
			err = s.runStructuredDesign(ctx, job, handler)
		} else {
			recomputed = s.startChainRecompute(ctx, job)
			err = s.runProcessingDesign(ctx, job, handler)
		}
		designed()
	}
	// 数据算好之后才撰写：只有一张终表且没有设计思路时由平台成稿，结果表较多时分批，其余由一个会话撰写。
	if err == nil {
		// 点选式规则且没有设计思路：结论直接由规则结果生成，不交给模型撰写。
		if report = handler.structuredBrief(ctx); report == nil {
			report = handler.directBrief(ctx)
		}
		if report == nil {
			if batches := handler.writingBatches(); len(batches) > 0 {
				report, err = s.runBatchedWriting(ctx, job, handler, batches, runStage)
			} else {
				if !job.compiled {
					err = rulePreviewStep(ctx, "executing", "write", "正在依据加工结果撰写结论。")
				}
				if err == nil {
					notes := job.missing
					if len(job.structured) > 0 {
						notes = append([]string{structuredWritingNote}, notes...)
					}
					report, err = runStage(ctx, handler, "", notes)
				}
			}
		}
	}
	orchestrated()
	if err == nil && job.compiled {
		report = handler.settleUnit(ctx, report)
	}
	if err == nil && report != nil && job.orchestrating {
		// 没有实现核心计算时，不再复核替代分析的文字，也不把它写入预览、缓存或链路版本。
		if reason := unsupportedCalculation(job.optimization, report); reason != "" {
			if report.Verification != nil {
				handler.logGate(ctx, "discarded_incomplete", report.Verification.Failures)
			}
			err = issue(422, "CALCULATION_INCOMPLETE", reason, "/datasets")
			report = nil
		} else {
			// 显式签收的简报已核验，其他草稿按终表核对或逐句复核，最后统一汇合独立重算。
			if !report.bound {
				if bound := handler.boundUnitBrief(ctx, report); bound != nil {
					report = bound
				} else {
					reviewed := job.timings.track("review")
					report = s.reviewUnitConclusion(ctx, handler, report)
					reviewed()
				}
			}
			if reason := handler.limitedOutputProblem(report); reason != "" {
				report = nil
				err = issue(422, "CALCULATION_INCOMPLETE", "结论超出规则限定的展示范围，请重新编排。", "/agentLogicRules")
			}
		}
	}
	if recomputed != nil {
		defer job.timings.track("recompute_wait")()
		if err != nil || report == nil {
			recomputed(nil)
		} else if report.ChainRecompute = recomputed(handler); report.ChainRecompute != nil && report.ChainRecompute.Status == recomputeDiffer {
			report.Unverified = append(report.Unverified, fmt.Sprintf("独立重算有 %d 处结果不同，请确认规则口径", len(report.ChainRecompute.Differences)))
		}
	}
	return report, err
}

type cachedUnitPreview struct {
	QueriedAt   time.Time              `json:"queriedAt"`
	Report      *topicConclusionReport `json:"report"`
	Datasets    []body                 `json:"datasets"`
	TableScopes map[string]string      `json:"tableScopes,omitempty"`
	RuleState   *ruleState             `json:"ruleState,omitempty"`
}

func (s *Server) unitPreviewCacheEntry(at time.Time, tenantID, actor, kind, code string, unitConfig json.RawMessage, drafts ruleDrafts, opt *engine.RuleOptimization, grantScope string, parameterAssets map[string]parameterAsset, params map[string]any, useBoundUnit bool) dailyCacheEntry {
	if s.dailyCache == nil {
		return dailyCacheEntry{}
	}
	identity := fingerprint([]any{
		fingerprint(s.cursorKey), tenantID, actor, kind, code,
		fingerprint(unitConfig), drafts, opt, grantScope, parameterAssets, params, useBoundUnit,
	})
	return newDailyCacheEntry(s.dailyCache, at, "unit-preview-v31", identity)
}

// analyzeUnitPreview generates a unified structured unit conclusion for a rule
// configuration draft using the DeerFlow agent via rule-configuration Skill+MCP
// over full authorized datasets, reusing today's whole-preview cache unless refresh is requested.
func (s *Server) analyzeUnitPreview(rq *request, kind string, scene *object, cfg engine.Config, input ruleAgentInput) (outcome any, _ int, failure error) {
	started := time.Now()
	datasets := sceneDatasets(cfg)
	design := rulePreviewAnalysis(cfg, scene.Config)
	ctx := rq.r.Context()
	var opt *engine.RuleOptimization
	if executed, ok := standingPolish(input.Optimization, input.Drafts.Logic, input.Drafts.Style, cfg.RuleDatasetIDs()); ok {
		opt = &executed
	} else {
		draftOpt := draftRuleOptimization(input.Drafts)
		opt = &draftOpt
	}
	scripts, err := s.availableScripts(rq)
	if err != nil {
		return nil, 0, err
	}
	if err := rq.tx.Commit(ctx); err != nil {
		return nil, 0, err
	}
	// 后台编排按进展停止；其余预览按数据集数量放宽时限（见 unitPreviewBudget）。
	detached := kind == "scenes" && rq.detached
	budget := unitPreviewBudget(len(datasets), detached)
	requestID, _ := ctx.Value(piRequestIDKey{}).(string)
	slog.InfoContext(ctx, "unit analysis preview budget", "request_id", requestID, "datasets", len(datasets), "budget_ms", budget.Milliseconds())
	defer requestDeadline(rq, budget)()
	ctx = rq.r.Context()
	originalScope := s.previewGrantScope(rq, datasets)

	previewCache := s.unitPreviewCacheEntry(started, rq.tenant.ID, rq.account.user, kind, scene.Code, scene.Config, input.Drafts, opt, originalScope, rq.tenant.ParameterAssets, input.Params, input.UseBoundUnit)
	// 可用算子影响编排：发布、更新或停用后，当天的旧结果不再命中。
	cards := scripts.cards()
	previewCache.key += ":" + fingerprint(cards)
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
			"draftRevision":  scene.DraftRevision,
		}
		s.saveEffectPreviewHistory(ctx, rq.tenant.ID, kind, scene.Code, rq.account.user, originalScope, result, previewHistoryMeta{
			DraftRevision: scene.DraftRevision,
			ChainDigest:   chainDigest(scene.Config),
			TableScopes:   cached.TableScopes,
			RuleState:     cached.RuleState,
		}, cached.QueriedAt)
		if kind == "scenes" {
			if published := s.followPreviewChain(rq, scene.Code, scene.Config, cached.Report); published != nil {
				result["publishedChain"] = published
			}
		}
		return s.withUnitCharts(rq, scene.Config, result), 200, nil
	}

	// 沿用当日缓存的预览没有执行链路，到这里才开始记录。失败、取消与没有得到结论的编排同样留下记录。
	run := chainRun{Kind: chainRunOrchestrate, Scene: scene.Code, Actor: rq.account.user, ActorName: rq.account.displayName, Started: started}
	if kind == "scenes" {
		defer func() {
			run.Error = orchestrationFailure(outcome, failure)
			// 停止任务会中断到智能体的请求，返回的是连接错误；以任务本身的状态为准，不记成失败。
			if failure != nil && errors.Is(rq.r.Context().Err(), context.Canceled) {
				run.Error = chainRunCancelled
			}
			s.saveChainRun(rq, run)
		}()
	}
	if err := rulePreviewStep(ctx, "executing", "read", fmt.Sprintf("正在读取 %d 个数据集的全量授权数据。", len(datasets))); err != nil {
		return nil, 0, err
	}
	// 规则写明的实际单位优先于登记单位，与上线后的重放一致。
	statements := unitStatements(design, input.Drafts.Logic, input.Drafts.Style, opt)
	job := &unitAnalysisJob{
		title:        cfg.Name,
		design:       design,
		logic:        input.Drafts.Logic,
		style:        input.Drafts.Style,
		optimization: opt,
		fullRows:     true,
		scripts:      scripts,
		params:       resolveUnitParameters(cfg, rq.tenant.ParameterAssets, input.Params, nil),
		meta: mcpSessionMeta{
			TenantID:     rq.tenant.ID,
			Actor:        rq.account.user,
			Mode:         "preview",
			GrantScope:   originalScope,
			ParamsDigest: fingerprint(input.Params),
		},
	}
	if cfg.Structured() {
		job.structured = cfg.StructuredRules
	}
	// 与读取数据同时进行：补齐算子向量，并提前计算规则的查询向量。
	s.operatorVectors.index(s, rq.tenant.ID, rq.account.user, scripts.all())
	s.prepareOperatorQueries(job)
	timings := &unitTimings{}
	job.timings = timings
	defer func() { timings.log(ctx, cfg.Name, len(datasets), time.Since(started), failure != nil || job.failed) }()
	// 未配置结果表的数据集不读取；其余并行读取，仍按原顺序处理结果，编号与提示顺序不变。
	var readable []string
	for _, ds := range datasets {
		if ds.TableID != "" {
			readable = append(readable, ds.DatasetID)
		}
	}
	reading := time.Now()
	reads, stopReads := s.readAnalysisDatasets(rq, cfg, readable, input.Params)
	defer stopReads()
	var slowest time.Duration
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
		read := <-reads[0]
		reads = reads[1:]
		sample, partial, err := read.sample, read.partial, read.err
		slowest = max(slowest, read.elapsed)
		timings.add("read_total", read.elapsed)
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
		job.add(scene.Code, cfg.Name, scope, name, sample.withStatedUnits(rq.tenant, ds.DatasetID, statements))
		if err := job.lockKey(ds.UniqueKey, sample.table); err != nil {
			return nil, 0, invalid(err.Error(), fmt.Sprintf("/config/datasets/%d/uniqueKey", i))
		}
		locked := job.inputs[len(job.inputs)-1]
		status["uniqueKey"] = body{"fields": locked.key.Fields, "source": locked.key.Source}
		if err := rulePreviewStep(ctx, "executing", "read", keyNotice(locked)); err != nil {
			return nil, 0, err
		}
		samples = append(samples, sample)
		run.SourceRows += len(sample.Rows)
		status["status"], status["rows"] = "processed", len(sample.Rows)
	}
	timings.add("read", time.Since(reading))
	timings.add("read_slowest", slowest)
	if len(job.inputs) == 0 {
		if first != nil {
			return nil, 0, first
		}
		return nil, 0, invalid("没有已配置结果表的数据集，无法生成综合结论", "/datasets")
	}
	if !job.hasRows() {
		return body{"unitConclusion": nil, "datasets": statuses, "conclusionError": "当前数据范围和过滤条件下没有数据，无法生成结论。"}, 200, nil
	}
	if s.skillAgent() == nil {
		return nil, 0, issue(503, "PI_NOT_CONFIGURED", "当前环境尚未启用综合结论服务", "")
	}
	if err := rulePreviewStep(ctx, "executing", "read", fmt.Sprintf("已读取 %d/%d 个数据集的全量数据，正在按规则计算并撰写单元结论。", len(job.inputs), len(datasets))); err != nil {
		return nil, 0, err
	}
	job.semantic = s.operatorSimilarity(ctx, rq.tenant.ID, rq.account.user)
	if kind == "scenes" {
		job.orchestrating, job.detached = true, detached
		job.develop = s.operatorDeveloperFor(rq, cfg.Name)
		configured := map[string]engine.Dataset{}
		for _, ds := range datasets {
			configured[rulePreviewScope(cfg, ds.DatasetID)] = ds
		}
		job.foldIdentical(configured)
		for i, ds := range datasets {
			if into := job.foldedInto(rulePreviewScope(cfg, ds.DatasetID)); into != "" {
				statuses[i]["sameAs"] = job.nameOf(into)
			}
		}
		if n := len(job.folded); n > 0 {
			if err := rulePreviewStep(ctx, "executing", "read", fmt.Sprintf("%d 个数据集与其他数据集是同一张表、同一份数据，已合并，只加工一次。", n)); err != nil {
				return nil, 0, err
			}
		}
		job.ruleState = newRuleState(job, configured)
		job.previous = s.previousOrchestration(rq, kind, scene)
	}
	report, err := s.runUnitAnalysis(ctx, job)
	if len(job.developed) > 0 {
		var used []engine.CustomOperator
		if report != nil {
			used = report.ChainOperators
		}
		job.developed = s.settleDeveloped(rq, job.developed, used)
		// 可用算子已变化，结果存到新的缓存键下，下次相同的预览才能命中。
		previewCache.key = strings.TrimSuffix(previewCache.key, fingerprint(cards)) + fingerprint(s.currentOperatorCards(rq))
	}
	if err != nil {
		if ctx.Err() != nil || !recoverablePiFailure(err) {
			return nil, 0, err
		}
		p := asProblem(err)
		job.failed = true
		return body{"unitConclusion": nil, "datasets": statuses, "conclusionError": conclusionFailureMessage(p), "conclusionCode": p.Code, "requestId": rq.id}, 200, nil
	}
	run.Steps, run.OutputRows = reportRunStats(report)
	return s.finishUnitPreview(rq, kind, scene, datasets, samples, statuses, job, report, originalScope, started, previewCache, input.Refresh)
}

// previousOrchestration 读取上次的编排，供增量编排沿用；没有可用记录时返回 nil。读取失败只影响速度，不中断编排。
func (s *Server) previousOrchestration(rq *request, kind string, scene *object) *incrementalBase {
	record, found, err := s.loadEffectPreviewHistory(rq.r.Context(), rq, kind, scene.Code, scene.Config)
	if err != nil {
		slog.WarnContext(rq.r.Context(), "load previous orchestration", "code", scene.Code, "error", err)
	}
	if err != nil || !found || record.Meta.RuleState == nil {
		return nil
	}
	raw, _ := json.Marshal(record.Result["unitConclusion"])
	var report *topicConclusionReport
	if json.Unmarshal(raw, &report) != nil || report == nil {
		return nil
	}
	return &incrementalBase{state: record.Meta.RuleState, report: report}
}

// finishUnitPreview 复查版本与授权、核对样本后交付预览结果，并写入当日缓存与历史预览。
func (s *Server) finishUnitPreview(rq *request, kind string, scene *object, datasets []engine.Dataset, samples []effectSample, statuses []body, job *unitAnalysisJob, report *topicConclusionReport, originalScope string, started time.Time, previewCache dailyCacheEntry, refresh bool) (any, int, error) {
	ctx := rq.r.Context()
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
	// draftRevision 是结果依据的草稿修订：执行期间规则有改动时早于当前修订，页面据此提示「待更新」。
	result := body{"unitConclusion": report, "datasets": statuses, "generatedAt": generatedAt, "draftRevision": scene.DraftRevision}
	if len(job.developed) > 0 {
		result["developedOperators"] = job.developed
	}
	tableScopes := s.collectEffectTableScopes(rq, samples)
	if report != nil {
		if job.isComplete() {
			cacheVal := cachedUnitPreview{
				QueriedAt:   generatedAt,
				Report:      report,
				Datasets:    statuses,
				TableScopes: tableScopes,
				RuleState:   job.ruleState,
			}
			if refresh {
				previewCache.overwrite(rq, cacheVal)
			} else {
				previewCache.write(rq, cacheVal)
			}
		}
		s.saveEffectPreviewHistory(ctx, rq.tenant.ID, kind, scene.Code, rq.account.user, originalScope, result, previewHistoryMeta{
			DraftRevision: scene.DraftRevision,
			ChainDigest:   chainDigest(scene.Config),
			TableScopes:   tableScopes,
			RuleState:     job.ruleState,
		}, generatedAt)
		// 有数据集没有读到时不自动发布，留给作者确认。
		if kind == "scenes" && job.isComplete() {
			if published := s.followPreviewChain(rq, scene.Code, scene.Config, report); published != nil {
				result["publishedChain"] = published
			}
		}
	}
	return s.withUnitCharts(rq, scene.Config, result), 200, nil
}

// readAnalysisDataset reads one dataset's complete authorized rows in its own short transaction.
func (s *Server) readAnalysisDataset(rq *request, cfg engine.Config, datasetID string, params map[string]any) (effectSample, *partialRead, error) {
	ctx := rq.r.Context()
	tx, err := s.store.db.Begin(ctx)
	if err != nil {
		return effectSample{}, nil, err
	}
	defer tx.Rollback(ctx)
	part := *rq
	part.tx = tx
	part.apiInputScopes = nil
	return s.collectCompleteEffectDatasetWithParams(&part, cfg, datasetID, params)
}

// agentFailureReasons 说明智能体在 details.reason 中回报的结束原因，页面与执行记录使用同一说法。
var agentFailureReasons = map[string]string{
	"timeout":          "分析模型未在时限内完成，请稍后重试；反复出现时请把规则写得更具体，或减少数据集。",
	"turn_limit":       "分析模型在允许的对话轮次内没有完成分析，通常是规则口径不够明确，请把规则写得更具体后重试。",
	"stalled":          "分析模型连续多轮没有得到新的结果，已自动停止。请检查规则与数据集的对应关系是否明确，再重新预览。",
	"model_stopped":    "模型请求中途中断且重试未恢复，请稍后重试。",
	"incomplete":       "分析模型结束时没有提交结果，请重试。",
	"validation_limit": "模型提交的结论连续未通过平台核对，请检查规则中的字段与统计口径。",
	"context_overflow": "本次提交给模型的内容超过上限，请减少数据集或缩小数据范围。",
}

// conclusionFailureMessage 把结论失败改写为可以排查的原因：优先使用智能体回报的结束原因，再按错误码说明。
func conclusionFailureMessage(p *problem) string {
	if reason, _ := p.Details["reason"].(string); agentFailureReasons[reason] != "" {
		return agentFailureReasons[reason]
	}
	switch p.Code {
	case "PI_TIMEOUT":
		return "分析超时，未能按时生成结论，请稍后重试。"
	case "PI_RATE_LIMIT":
		return "分析服务当前较忙，请稍后重试。"
	case "PI_NOT_CONFIGURED":
		return "分析模型尚未配置，暂无法生成结论。"
	case "PI_UNAVAILABLE":
		return "分析服务暂时无法连接，请稍后重试；持续出现时请检查分析服务是否正常运行。"
	case "PI_PROTOCOL_ERROR":
		return "模型服务拒绝了本次请求，请检查模型名称、地址与访问凭证等配置。"
	case "PI_RUN_FAILED":
		return "分析模型运行失败，没有返回结论，请稍后重试；反复出现时请凭请求 ID查看服务日志。"
	case "INVALID_PI_OUTPUT":
		return "结论多次修改后仍未通过平台核对，本次没有交付。请重新编排；反复出现时，请把规则的口径写得更具体。"
	default:
		if p.Message != "" {
			return p.Message
		}
		return "本次分析未能生成结论，请稍后重试。"
	}
}
