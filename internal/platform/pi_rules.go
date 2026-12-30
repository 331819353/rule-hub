package platform

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"rulehub/internal/engine"
)

const piInputLimit = 512 << 10
const piOutputLimit = 256 << 10
const piCallBudget = 52 * time.Second

// piTopicReportBudget is one attempt for a unit-level analysis run; the
// first attempt gets piFirstAttemptBudget instead (see piAttemptBudget).
const piTopicReportBudget = 180 * time.Second

// piFirstAttemptBudget is the first attempt of a unit-level run. It is longer
// than a retry: slower models need the time to read, process, verify and
// write in one go, and a first attempt cut off by the clock throws all of
// that work away, while a retry starts with repair feedback and is shorter.
const piFirstAttemptBudget = 300 * time.Second

// piBudgetMargin is how much earlier than the platform's own attempt deadline
// Pi is told to stop, so it can report a timeout before the call is cut.
const piBudgetMargin = 5 * time.Second

// piAnalysisTopicBudget bounds a topic-level synthesis run including concurrent
// unit conclusion calls inside get_unit_conclusions (must hold the largest unit
// run, with the recompute gate, plus topic synthesis).
const piAnalysisTopicBudget = unitAnalysisMaxBudget + 60*time.Second

// conclusionServiceBudget bounds one published conclusion call.
const conclusionServiceBudget = piAnalysisTopicBudget + 30*time.Second

// piBudgetKey overrides the attempt budget for one Pi call (used in tests).
type piBudgetKey struct{}

// piBudgetAllowanceKey adds time to every attempt of one Pi call, on top of
// its normal or overridden budget: a unit stage whose submissions run the
// recompute gate gets that gate's time this way (see recomputeStageAllowance).
type piBudgetAllowanceKey struct{}

// piAttemptPlanKey 为一次运行单独指定首次与重试的时限（见 piAttemptPlan），不再叠加默认时限与额度。
type piAttemptPlanKey struct{}

// piAttemptPlan 是后台编排的时限：没有连接在等待，时限只防失控，何时停止由智能体按进展判断。
type piAttemptPlan struct {
	First, Retry time.Duration
}

// budget 返回第 attempt 次尝试的时限。
func (plan piAttemptPlan) budget(attempt int) time.Duration {
	if attempt == 1 {
		return plan.First
	}
	return plan.Retry
}

const piRetryDelay = 300 * time.Millisecond
const requestResponseMargin = 3 * time.Second

func requestDeadline(rq *request, budget time.Duration) context.CancelFunc {
	deadline := time.Now().Add(budget)
	_ = http.NewResponseController(rq.w).SetWriteDeadline(deadline)
	ctx, cancel := context.WithDeadline(rq.r.Context(), deadline.Add(-requestResponseMargin))
	rq.r = rq.r.WithContext(ctx)
	return cancel
}

const (
	piFeedbackHeader = "X-RuleHub-Pi-Feedback"
	// piBudgetHeader tells Pi how long this attempt may run (milliseconds).
	piBudgetHeader = "X-RuleHub-Pi-Budget-Ms"
)

type piRequestIDKey struct{}
type piDatasetLabelKey struct{}
type piRetryFeedbackKey struct{}

// piActivityStepKey 把一段子任务的日志归到指定的业务步骤。
type piActivityStepKey struct{}

var piActivityLanes atomic.Int64

const piActivityLaneSize = 10_000

// agentClient calls the DeerFlow agent service (POST /internal/v1/agent/run).
// The wire contract (headers, NDJSON activity, SSE conclusion stream, error
// bodies) predates the migration from Pi and keeps its names, including the
// public PI_* error codes.
type agentClient struct {
	endpoint string
	token    string
	http     http.Client
}

type unifiedAgentRequest struct {
	// accepted 仅在本进程核实本次会话已有通过校验的提交。不会序列化或信任远端自报的成功。
	accepted       func() bool
	Skill          string            `json:"skill"`
	MCPURL         string            `json:"mcpUrl,omitempty"`
	ExecutionToken string            `json:"executionToken,omitempty"`
	Task           *unifiedAgentTask `json:"task,omitempty"`
	// Input 携带无需 MCP 工具的技能上下文（如 dataset-draft 的来源结构），仅 DeerFlow 服务读取。
	Input any `json:"input,omitempty"`
}

type unifiedAgentTask struct {
	Title string   `json:"title,omitempty"`
	Mode  string   `json:"mode,omitempty"`
	Notes []string `json:"notes,omitempty"`
}

// runSkill invokes the DeerFlow agent service at POST /internal/v1/agent/run
// with a domain skill, MCP server URL, and short-lived scoped execution token.
func (client *agentClient) runSkill(ctx context.Context, reqBody unifiedAgentRequest, output any, checks ...func() error) error {
	var activity func(piActivity) error
	if stream, ok := ctx.Value(piPreviewActivityKey{}).(*previewStream); ok {
		if label := rulePreviewWorkflowLabels[reqBody.Skill]; label != "" {
			prefix := ""
			if name, _ := ctx.Value(piDatasetLabelKey{}).(string); name != "" {
				prefix = "「" + name + "」"
			}
			if err := stream.sendPiActivity(piActivity{Stage: "requested", Message: prefix + label}); err != nil {
				return err
			}
			activity = func(event piActivity) error {
				event.Message = prefix + event.Message
				return stream.sendPiActivity(event)
			}
			if step, _ := ctx.Value(piActivityStepKey{}).(string); step != "" {
				activity = activityForStep(activity, step)
			}
		}
	}
	relay := conclusionRelayFromContext(ctx)
	return client.runSkillWithStreams(ctx, reqBody, output, activity, relay, checks...)
}

func (client *agentClient) runSkillWithActivity(ctx context.Context, reqBody unifiedAgentRequest, output any, activity func(piActivity) error, checks ...func() error) error {
	return client.runSkillWithStreams(ctx, reqBody, output, activity, nil, checks...)
}

// runSkillWithStreams runs one skill with up to two attempts. When relay is set,
// Pi answers in SSE and its events go straight to the conclusion caller; once
// any event has been relayed the run is no longer retried, because the caller
// already holds that attempt's output.
func (client *agentClient) runSkillWithStreams(ctx context.Context, reqBody unifiedAgentRequest, output any, activity func(piActivity) error, relay conclusionRelay, checks ...func() error) error {
	encoded, err := json.Marshal(reqBody)
	if err != nil {
		return err
	}
	override, overridden := ctx.Value(piBudgetKey{}).(time.Duration)
	allowance, _ := ctx.Value(piBudgetAllowanceKey{}).(time.Duration)
	plan, planned := ctx.Value(piAttemptPlanKey{}).(piAttemptPlan)
	// attemptBudget 统一给出每次尝试的时限：显式覆盖优先，其次是单独指定的时限，最后按技能默认值。
	attemptBudget := func(attempt int) time.Duration {
		switch {
		case overridden:
			return override + allowance
		case planned:
			return plan.budget(attempt)
		}
		return piAttemptBudget(reqBody.Skill, attempt) + allowance
	}
	requestID, _ := ctx.Value(piRequestIDKey{}).(string)
	timing, _ := ctx.Value(topicPreviewTimingKey{}).(*topicPreviewTiming)
	attempts := 2
	feedback, _ := ctx.Value(piRetryFeedbackKey{}).(string)
	// 工具提交与传输确认是两件事。确认丢失时复用本次提交并照常执行输出检查；
	// 取消、权限错误和对外流式响应仍走原有错误路径。
	committed := func() bool {
		return relay == nil && ctx.Err() == nil && reqBody.accepted != nil && reqBody.accepted()
	}
	validate := func() error {
		for _, check := range checks {
			if err := check(); err != nil {
				return err
			}
		}
		return nil
	}
	for attempt := 1; attempt <= attempts; attempt++ {
		if attempt > 1 {
			if committed() {
				return validate()
			}
			if activity != nil {
				if err := activity(piActivity{Stage: "retrying", Message: fmt.Sprintf("平台正在发起第 %d 次智能体请求。", attempt)}); err != nil {
					return err
				}
			}
		}
		started := time.Now()
		attemptCtx, cancelAttempt := context.WithTimeout(ctx, attemptBudget(attempt))
		err = client.runOnce(attemptCtx, requestID, feedback, encoded, output, laneActivity(activity), relay)
		cancelAttempt()
		if timing != nil {
			timing.recordPi(reqBody.Skill, time.Since(started))
		}
		if err != nil && retryablePiFailure(err) && committed() {
			slog.InfoContext(ctx, "agent submission retained", "skill", reqBody.Skill, "attempt", attempt)
			return validate()
		}
		if err == nil {
			err = validate()
		}
		if err == nil {
			return nil
		}
		validationFeedback := piReasonFeedback(err)
		var failure *problem
		if errors.As(err, &failure) {
			slog.WarnContext(ctx, "agent attempt failed", "request_id", requestID, "skill", reqBody.Skill,
				"attempt", attempt, "code", failure.Code, "reason", failure.Details["reason"], "feedback", validationFeedback, "duration_ms", time.Since(started).Milliseconds())
		}
		if attempt == attempts || !retryablePiFailure(err) || (relay != nil && relay.Relayed()) || !waitPiRetry(ctx, attemptBudget(attempt+1)/2) {
			break
		}
		feedback = validationFeedback
	}
	return err
}

func laneActivity(activity func(piActivity) error) func(piActivity) error {
	if activity == nil {
		return nil
	}
	lane := piActivityLanes.Add(1) * piActivityLaneSize
	return func(event piActivity) error {
		if event.ModelAttempt > 0 {
			event.ModelAttempt = int(lane) + event.ModelAttempt%piActivityLaneSize
		}
		return activity(publicAgentActivity(event))
	}
}

func piReasonFeedback(err error) string {
	var failure *problem
	if !errors.As(err, &failure) {
		return ""
	}
	reason, _ := failure.Details["reason"].(string)
	switch {
	case reason == "turn_limit":
		return "retry_turn_limit"
	case reason == "stalled":
		return "retry_stalled"
	case reason == "context_overflow":
		return "retry_context_overflow"
	case reason == "validation_limit" || failure.Code == "INVALID_PI_OUTPUT":
		return "retry_validation"
	case reason == "timeout" || failure.Code == "PI_TIMEOUT":
		return "retry_timeout"
	case reason != "" || failure.Code == "PI_RUN_FAILED":
		return "retry_incomplete"
	}
	return ""
}

// piAttemptBudget is the time one attempt of a skill run may take: a
// unit-level run's first attempt gets the longer piFirstAttemptBudget.
func piAttemptBudget(skill string, attempt int) time.Duration {
	budget := piSkillBudget(skill)
	if attempt == 1 && skill != mcpAnalysisDomain && budget == piTopicReportBudget {
		return piFirstAttemptBudget
	}
	return budget
}

var piSkillBudget = func(skill string) time.Duration {
	if skill == mcpAnalysisDomain {
		return piAnalysisTopicBudget
	}
	return piTopicReportBudget
}

func waitPiRetry(ctx context.Context, minWindow time.Duration) bool {
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < minWindow+piRetryDelay {
		return false
	}
	timer := time.NewTimer(piRetryDelay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return ctx.Err() == nil
	}
}

func retryablePiFailure(err error) bool {
	var failure *problem
	if !errors.As(err, &failure) {
		return false
	}
	switch failure.Code {
	case "PI_RUN_FAILED", "INVALID_PI_OUTPUT", "PI_TIMEOUT", "PI_UNAVAILABLE", "PI_RATE_LIMIT":
		return true
	}
	return false
}

func recoverablePiFailure(err error) bool {
	var failure *problem
	return retryablePiFailure(err) || (errors.As(err, &failure) &&
		(failure.Code == "PI_NOT_CONFIGURED" || failure.Code == "PI_PROTOCOL_ERROR"))
}

func piTransportFailure(err error) error {
	if errors.Is(err, context.Canceled) {
		return err
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return issue(504, "PI_TIMEOUT", "分析结果暂未生成", "")
	}
	return issue(503, "PI_UNAVAILABLE", "分析结果暂不可用", "")
}

// runOnce performs one Pi request. With a relay, Pi is asked for an SSE
// conclusion stream that is forwarded verbatim; otherwise activity uses NDJSON
// and the plain result is JSON.
func (client *agentClient) runOnce(ctx context.Context, requestID, feedback string, encoded []byte, output any, activity func(piActivity) error, relay conclusionRelay) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, client.endpoint+"/internal/v1/agent/run", bytes.NewReader(encoded))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	streaming := activity != nil
	if relay != nil {
		req.Header.Set("Accept", sseContentType)
	} else if streaming {
		req.Header.Set("Accept", previewStreamType)
	} else {
		req.Header.Set("Accept", "application/json")
	}
	req.Header.Set("Authorization", "Bearer "+client.token)
	if requestID != "" {
		req.Header.Set("X-Request-ID", requestID)
	}
	if feedback != "" {
		req.Header.Set(piFeedbackHeader, feedback)
	}
	// Pi stops its run a little before the attempt's deadline so it can
	// still report what happened; without a deadline Pi uses its default.
	if deadline, ok := ctx.Deadline(); ok {
		if ms := (time.Until(deadline) - piBudgetMargin).Milliseconds(); ms >= 1000 {
			req.Header.Set(piBudgetHeader, strconv.FormatInt(ms, 10))
		}
	}
	response, err := client.http.Do(req)
	if err != nil {
		return piTransportFailure(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		var failure struct{ Error, Reason string }
		_ = json.NewDecoder(io.LimitReader(response.Body, 2048)).Decode(&failure)
		return piResponseFailure(response.StatusCode, failure.Error, failure.Reason)
	}
	var result []byte
	format, _, _ := strings.Cut(response.Header.Get("Content-Type"), ";")
	if relay != nil && strings.TrimSpace(format) == sseContentType {
		result, err = relayPiSSE(response.Body, relay)
		if err != nil {
			return err
		}
	} else if streaming && strings.TrimSpace(format) == previewStreamType {
		result, err = readPiStream(response.Body, activity)
		if err != nil {
			return err
		}
	} else {
		result, err = io.ReadAll(io.LimitReader(response.Body, int64(piOutputLimit)+1))
		if err != nil {
			return piTransportFailure(err)
		}
	}
	if len(result) > piOutputLimit || len(result) == 0 || result[0] != '{' {
		return invalidPiOutput()
	}
	if output == nil {
		return nil
	}
	target := reflect.ValueOf(output)
	if target.Kind() != reflect.Pointer || target.IsNil() {
		return errors.New("Pi output must be a non-nil pointer")
	}
	received := reflect.New(target.Elem().Type())
	decoder := json.NewDecoder(bytes.NewReader(result))
	if decoder.Decode(received.Interface()) != nil || decoder.Decode(new(any)) != io.EOF {
		return invalidPiOutput()
	}
	target.Elem().Set(received.Elem())
	return nil
}

func invalidPiOutput() *problem {
	return issue(502, "INVALID_PI_OUTPUT", "分析结果暂未生成", "")
}

type ruleDrafts struct {
	Logic []engine.AgentRule `json:"logic"`
	Style []engine.AgentRule `json:"style"`
}

func (drafts ruleDrafts) validateDatasetScopes(cfg engine.Config) error {
	allowed := cfg.RuleDatasetIDs()
	var issues []engine.Issue
	for _, group := range []struct {
		name  string
		rules []engine.AgentRule
	}{{"logic", drafts.Logic}, {"style", drafts.Style}} {
		for index, rule := range group.rules {
			issues = append(issues, rule.DatasetIssues(allowed, fmt.Sprintf("/drafts/%s/%d", group.name, index))...)
		}
	}
	if len(issues) == 0 {
		return nil
	}
	problem := invalid("请修正规则草稿中引用的数据集", "/drafts")
	problem.Issues = issues
	return problem
}

func (drafts ruleDrafts) fingerprint() string {
	return fingerprint(ruleDrafts{append([]engine.AgentRule{}, drafts.Logic...), append([]engine.AgentRule{}, drafts.Style...)})
}

func (drafts ruleDrafts) forOptimization() ruleDrafts {
	ordered := func(group []engine.AgentRule) []engine.AgentRule {
		active := make([]engine.AgentRule, 0, len(group))
		for _, rule := range group {
			if rule.Enabled {
				active = append(active, rule)
			}
		}
		slices.SortStableFunc(active, func(a, b engine.AgentRule) int { return cmp.Compare(b.Weight, a.Weight) })
		return active
	}
	return ruleDrafts{Logic: ordered(drafts.Logic), Style: ordered(drafts.Style)}
}

func currentRuleOptimization(result engine.RuleOptimization, logic, style []engine.AgentRule, datasets []string) bool {
	return result.DraftFingerprint == (ruleDrafts{logic, style}).fingerprint() &&
		engine.ValidateRuleOptimization(result, logic, style, datasets...)
}

type ruleAgentInput struct {
	DraftRevision int                      `json:"draftRevision"`
	Drafts        ruleDrafts               `json:"drafts"`
	Optimization  *engine.RuleOptimization `json:"optimization,omitempty"`
	Params        map[string]any           `json:"params,omitempty"`
	UseBoundUnit  bool                     `json:"useBoundUnit,omitempty"`
	DatasetID     string                   `json:"datasetId,omitempty"`
	SampleOnly    bool                     `json:"sampleOnly,omitempty"`
	PrepareData   bool                     `json:"prepareData,omitempty"`
	Refresh       bool                     `json:"refresh,omitempty"`
	UseDrafts     bool                     `json:"useDrafts,omitempty"`
	// Suggestion 是重新润色时用户对已生成润色规则的修改建议（见 engine.RuleOptimization.Suggestion）。
	Suggestion string `json:"suggestion,omitempty"`
}

// maxPolishDesignRunes 是交给润色技能整理指标需求的设计思路长度上限。
const maxPolishDesignRunes = 20000

// maxPolishSuggestionRunes 是修改建议的长度上限，避免把大段无关文本塞进润色上下文。
const maxPolishSuggestionRunes = 4000

// polishBaseline 把已生成的润色结果整理为再次润色的基线：总结、四类规则卡片与冲突。
// 断言准入记录、来源草稿等平台内部字段不交给技能，卡片上的断言与表述断言随卡片保留，便于技能沿用。
func polishBaseline(saved engine.RuleOptimization) body {
	return body{
		"summary":    saved.Summary,
		"logicCards": saved.LogicCards,
		"styleCards": saved.StyleCards,
		"conflicts":  saved.Conflicts,
		"metrics":    saved.Metrics,
		// 作者确认过的对应关系一并交给技能，卡片文字才会使用正确的数据集名称。
		"datasetMentions": saved.DatasetMentions,
	}
}

type processingFallback struct {
	Mode    string `json:"mode"`
	Message string `json:"message"`
}

func (s *Server) agentScene(rq *request, kind, code string, revision int) (*object, error) {
	return s.resolveAgentScene(rq, kind, code, revision, false)
}

func (s *Server) previewAgentScene(rq *request, kind, code string, revision int) (*object, error) {
	return s.resolveAgentScene(rq, kind, code, revision, true)
}

func (s *Server) resolveAgentScene(rq *request, kind, code string, revision int, preview bool) (*object, error) {
	obj := rq.tenant.Resources[kind][code]
	access := rq.objectAccess(obj)
	if obj == nil {
		return nil, missing()
	}
	switch access {
	case "":
		return nil, missing()
	case "edit":
		if s.editableConfig(rq, kind, obj.Config) {
			if err := checkRevision(obj, revision); err != nil {
				return nil, err
			}
			return obj, nil
		}
	}
	return nil, denied()
}

func (s *Server) reloadPreviewAccess(rq *request) error {
	ctx := rq.r.Context()
	cookie, err := rq.r.Cookie(sessionCookie)
	if err != nil {
		return denied()
	}
	account, err := s.store.session(ctx, cookie.Value)
	if errors.Is(err, pgx.ErrNoRows) {
		return denied()
	}
	if err != nil {
		return err
	}
	fresh, err := s.store.load(ctx, s.store.db, rq.tenant.ID, false)
	if errors.Is(err, pgx.ErrNoRows) {
		return missing()
	}
	if err != nil {
		return err
	}
	rq.account = account
	if !rq.canOpenScope(fresh) {
		return denied()
	}
	rq.tenant = fresh
	return nil
}

// recheckAgentScene 在任务结束时重新核对会话、对象权限与编辑资格，任何一项失效都不交付结果。
//
// 草稿修订只在任务开始时核对，保证依据的是用户当时看到的内容。执行期间草稿会自动保存，用户也可能继续编辑，
// 此时不作废已完成的结果：影响计算与撰写的配置没有变化时，结果视为最新修订的结果；有变化时保留开始时的修订号，
// 页面据此标为「待更新」，发布时另按链路摘要判断能否沿用（见 preview_release.go）。
func (s *Server) recheckAgentScene(rq *request, kind string, scene *object) error {
	if err := s.reloadPreviewAccess(rq); err != nil {
		return err
	}
	revision := scene.DraftRevision
	if latest := rq.tenant.Resources[kind][scene.Code]; latest != nil {
		revision = latest.DraftRevision
	}
	current, err := s.previewAgentScene(rq, kind, scene.Code, revision)
	if err != nil {
		return err
	}
	if sameAnalysisConfig(current.Config, scene.Config) {
		scene.DraftRevision = current.DraftRevision
	}
	return nil
}

// sameAnalysisConfig 判断两份草稿得到的加工结果与结论是否应当相同：链路摘要与设计思路都一致。
func sameAnalysisConfig(a, b json.RawMessage) bool {
	if sameDraft(a, b) {
		return true
	}
	left, right := chainDigest(a), chainDigest(b)
	if left == "" || left != right {
		return false
	}
	design := func(raw json.RawMessage) string {
		cfg, _ := engine.DecodeConfig(raw)
		return strings.TrimSpace(rulePreviewAnalysis(cfg, raw))
	}
	return design(a) == design(b)
}

func (s *Server) sceneAgentRequest(rq *request, kind, code, operation string) (any, int, error) {
	var input ruleAgentInput
	if err := rq.decode(&input); err != nil {
		return nil, 0, err
	}
	var scene *object
	var err error
	if input.UseBoundUnit && operation != "rule-optimization" {
		scene, err = s.agentScene(rq, kind, code, input.DraftRevision)
	} else {
		scene, err = s.previewAgentScene(rq, kind, code, input.DraftRevision)
	}
	if err != nil {
		return nil, 0, err
	}
	_ = http.NewResponseController(rq.w).SetWriteDeadline(time.Now().Add(piTopicReportBudget + 5*time.Second))
	cfg, err := engine.DecodeConfig(scene.Config)
	if err != nil {
		return nil, 0, err
	}
	// 结构化配置的规则以保存的配置为准：草稿由平台生成，没有润色，不采用请求中带来的草稿与润色结果。
	if cfg.Structured() {
		input.Drafts, input.Optimization, input.UseDrafts = ruleDrafts{Logic: cfg.AgentLogicRules}, nil, true
	}
	if err := input.Drafts.validateDatasetScopes(cfg); err != nil {
		return nil, 0, err
	}
	rq.r = rq.r.WithContext(s.withAdminPiSession(rq, piRulePreview, kind, scene.Code, "draft"))
	if operation == "rule-optimization" {
		defer requestDeadline(rq, 2*rulePolishAttemptBudget+qualifyTotalBudget+stmtQualifyBudget+15*time.Second)()
		rq.acceptPreviewStream()
		return s.optimizeSceneRules(rq, kind, scene, cfg, input.Drafts, input.Refresh, input.Suggestion)
	}
	input.Optimization = adoptedRuleOptimization(input)
	if kind == "scenes" {
		rq.acceptRulePreviewActivity()
	}
	return s.analyzeUnitPreview(rq, kind, scene, cfg, input)
}

func (s *Server) ruleOptimizationCacheEntry(ctx context.Context, started time.Time, draftFingerprint string, input body) dailyCacheEntry {
	session, ok := ctx.Value(piSessionKey{}).(piSession)
	if s.dailyCache == nil || !ok || session.agent != piRulePreview || session.id == "" {
		return dailyCacheEntry{}
	}
	return newDailyCacheEntry(s.dailyCache, started, "rule-optimization-v10", fingerprint([]any{session.id, draftFingerprint, input}))
}

// optimizationRuleText 整理交给润色技能的草稿：只给规则标识、指令与适用数据集。
// 规则名称不交给技能：页面不再单独编辑名称，旧草稿里残留的名称可能与指令不符，
// 交给技能只会被当作「名称与指令不一致」误报；指令是规则的唯一依据。
func optimizationRuleText(rules []engine.AgentRule) []body {
	out := make([]body, 0, len(rules))
	for _, rule := range rules {
		text := body{"ruleId": rule.RuleID, "instruction": rule.Instruction, "enabled": true}
		if bound := rule.BoundDatasetIDs(); len(bound) > 0 {
			text["datasetIds"] = bound
		}
		if len(rule.ExcludedDatasetIDs) > 0 {
			text["excludedDatasetIds"] = rule.ExcludedDatasetIDs
		}
		out = append(out, text)
	}
	return out
}

func (s *Server) optimizationDatasetNames(rq *request, cfg engine.Config) map[string]string {
	names := map[string]string{}
	for i, ds := range sceneDatasets(cfg) {
		binding, _ := s.resolveTable(rq.tenant, ds.TableID)
		names[rulePreviewScope(cfg, ds.DatasetID)] = effectDatasetName(ds, binding.Table.Name, i)
	}
	return names
}

// optimizeSceneRules 通过 DeerFlow 规则润色技能（rule-polish，经 MCP 读取草稿与字段字典、提交结果）
// 把逻辑与样式草稿整理为计算、过滤、展示、样式渲染四类规则卡片，平台校验覆盖与类别后，
// 再由独立的规则复核技能（rule-review）复核断言，结果按天缓存。润色不生成算子链，算子链在发布时由规则独立编制。
// optimizeSceneRules 润色规则草稿。首次润色按原流程把草稿整理为四类规则；已有润色结果时点击「重新润色」
// （refresh），把已生成的规则作为基线、连同用户的修改建议与原始草稿交给技能，在原有规则上增强。
func (s *Server) optimizeSceneRules(rq *request, kind string, scene *object, cfg engine.Config, drafts ruleDrafts, refresh bool, suggestion string) (any, int, error) {
	started := time.Now()
	suggestion = strings.TrimSpace(suggestion)
	if utf8.RuneCountInString(suggestion) > maxPolishSuggestionRunes {
		return nil, 0, invalid(fmt.Sprintf("修改建议请控制在 %d 字以内", maxPolishSuggestionRunes), "/suggestion")
	}
	sent := drafts.forOptimization()
	// 设计思路只用来整理指标需求：要哪些指标由它决定，怎么算仍由规则决定。没有规则时单独整理指标需求。
	design := strings.TrimSpace(rulePreviewAnalysis(cfg, scene.Config))
	if len(sent.Logic)+len(sent.Style) == 0 && design == "" {
		return nil, 0, invalid("请填写规则草稿，或在设计思路中写明需要的指标", "/drafts")
	}
	ids := map[string]bool{}
	for _, group := range [][]engine.AgentRule{sent.Logic, sent.Style} {
		for _, rule := range group {
			if strings.TrimSpace(rule.Instruction) == "" || strings.TrimSpace(rule.RuleID) == "" || ids[rule.RuleID] {
				return nil, 0, invalid("请补全规则草稿，规则标识须唯一", "/drafts")
			}
			ids[rule.RuleID] = true
		}
	}
	ctx := rq.r.Context()
	datasetIDs := cfg.RuleDatasetIDs()
	if saved := cfg.RuleOptimization; !refresh && saved != nil && strings.TrimSpace(saved.SourceDesign) == design && currentRuleOptimization(*saved, drafts.Logic, drafts.Style, datasetIDs) {
		if err := rq.tx.Commit(ctx); err != nil {
			return nil, 0, err
		}
		if err := s.recheckAgentScene(rq, kind, scene); err != nil {
			return nil, 0, err
		}
		if stream := rq.previewStream; stream != nil {
			if err := stream.sendPiActivity(piActivity{Stage: "cached", Message: "已沿用保存的规则润色结果。"}); err != nil {
				return nil, 0, err
			}
		}
		reused := *saved
		reused.SourceLogicRules, reused.SourceStyleRules = drafts.Logic, drafts.Style
		return &reused, 200, nil
	}
	draftFingerprint := drafts.fingerprint()
	names := s.optimizationDatasetNames(rq, cfg)
	metaFields := s.optimizationDatasetFields(rq, cfg)
	fields := s.enrichOptimizationDatasetSamples(rq, cfg, metaFields)
	if err := rq.tx.Commit(ctx); err != nil {
		return nil, 0, err
	}
	// 上次预览已用实际数据证实失效的核对条件，不再作为基线沿用，并把实际取值告诉润色与复核。
	disproved := s.disprovedChecks(rq, kind, scene, cfg.RuleOptimization, fields)
	fields = disproved.annotate(fields)
	input := body{
		"drafts":        body{"logic": optimizationRuleText(sent.Logic), "style": optimizationRuleText(sent.Style)},
		"datasets":      names,
		"datasetFields": fields,
		"parameters":    polishParameters(cfg, rq.tenant.ParameterAssets),
	}
	if design != "" {
		input["design"] = truncateRunes(design, maxPolishDesignRunes)
	}
	// 已有润色结果时重新润色：以已生成规则为基线，按修改建议增强；没有基线时修改建议无处落地，按原流程润色。
	baseline := refresh && cfg.RuleOptimization != nil
	if baseline {
		input["previous"] = polishBaseline(disproved.strip(*cfg.RuleOptimization))
		if suggestion != "" {
			input["suggestion"] = suggestion
		}
	}
	cache := s.ruleOptimizationCacheEntry(ctx, started, draftFingerprint, body{"request": input})
	var result engine.RuleOptimization
	hit := !refresh && readDailyCache(cache, rq, &result, func(candidate engine.RuleOptimization) bool {
		return currentRuleOptimization(candidate, drafts.Logic, drafts.Style, datasetIDs)
	})
	var optimizationErr error
	switch {
	case !hit && s.skillAgent() == nil:
		optimizationErr = issue(503, "PI_NOT_CONFIGURED", "当前环境尚未启用规则润色智能体", "")
	case !hit:
		var activity func(piActivity) error
		if stream := rq.previewStream; stream != nil {
			activity = stream.sendPiActivity
			message := fmt.Sprintf("已读取「%s」的规则修订 %d，正在由规则润色技能把 %d 条逻辑草稿与 %d 条样式草稿整理为计算、过滤、展示与样式渲染规则。",
				cfg.Name, scene.DraftRevision, len(sent.Logic), len(sent.Style))
			if len(sent.Logic)+len(sent.Style) == 0 {
				message = fmt.Sprintf("已读取「%s」的设计思路（修订 %d），正在由规则润色技能整理需要计算的指标。", cfg.Name, scene.DraftRevision)
			} else if baseline && suggestion != "" {
				message = fmt.Sprintf("已读取「%s」的规则修订 %d，正在由规则润色技能结合已生成的规则、修改建议与 %d 条逻辑草稿、%d 条样式草稿增强规则。",
					cfg.Name, scene.DraftRevision, len(sent.Logic), len(sent.Style))
			} else if baseline {
				message = fmt.Sprintf("已读取「%s」的规则修订 %d，正在由规则润色技能以已生成的规则为基础，对照 %d 条逻辑草稿与 %d 条样式草稿重新整理。",
					cfg.Name, scene.DraftRevision, len(sent.Logic), len(sent.Style))
			}
			if err := activity(piActivity{Stage: "requested", Step: "read", Message: message}); err != nil {
				return nil, 0, err
			}
		}
		meta := mcpSessionMeta{TenantID: rq.tenant.ID, Actor: rq.account.user, Mode: "preview"}
		result, optimizationErr = s.runRulePolish(ctx, meta, rulePolishTask{Title: cfg.Name, Input: input, Sent: sent, Fields: fields, Design: design != ""}, activity)
	}
	if optimizationErr != nil && (ctx.Err() != nil || !recoverablePiFailure(optimizationErr)) {
		return nil, 0, optimizationErr
	}
	if err := s.recheckAgentScene(rq, kind, scene); err != nil {
		return nil, 0, err
	}
	if optimizationErr != nil {
		return body{"fallback": processingFallback{Mode: "original-drafts", Message: "规则暂未润色，原始草稿已保留，规则冲突仍待核查。"},
			"drafts": drafts}, 200, nil
	}
	if !reflect.DeepEqual(names, s.optimizationDatasetNames(rq, cfg)) || !reflect.DeepEqual(metaFields, s.optimizationDatasetFields(rq, cfg)) {
		return nil, 0, issue(409, "VERSION_CONFLICT", "数据集名称或字段已更新，请重新润色规则", "")
	}
	if hit {
		if stream := rq.previewStream; stream != nil {
			if err := stream.sendPiActivity(piActivity{Stage: "cached", Message: "规则草稿一致，已从缓存读取今天的润色结果。"}); err != nil {
				return nil, 0, err
			}
		}
	} else {
		// Placeholders must name declared parameters (param_refs.go).
		if dropped := resolveParamRefs(&result, polishParameters(cfg, rq.tenant.ParameterAssets)); dropped > 0 {
			slog.InfoContext(ctx, "rule polisher checks with unknown parameters dropped", "dropped", dropped)
		}
		result = disproved.strip(result)
		if dropped := sanitizeRuleAssertions(&result, fields); dropped > 0 {
			slog.InfoContext(ctx, "rule polisher assertions dropped", "dropped", dropped)
		}
		if dropped := sanitizeRuleStatements(&result, fields); dropped > 0 {
			slog.InfoContext(ctx, "rule polisher statements dropped", "dropped", dropped)
		}
		// Admission: assertions are rewritten independently from the rule
		// text, tested on boundary data and mutants, and compared with the
		// polisher's reading (assertion_qualification.go).
		var activity func(piActivity) error
		if stream := rq.previewStream; stream != nil {
			activity = stream.sendPiActivity
		}
		// 没有配置智能体时接口值保持为 nil，复核记录标为未独立复核。
		var author assertionAuthor
		var reader statementReader
		if s.skillAgent() != nil {
			reviewer := &skillReviewer{s: s, title: cfg.Name, activity: activityForStep(activity, "review"), meta: mcpSessionMeta{TenantID: rq.tenant.ID, Actor: rq.account.user, Mode: "preview"}}
			author, reader = reviewer, reviewer
		}
		params, _ := input["parameters"].([]body)
		// 按数据集逐个整理步骤，只读卡片文字与字段，与复核同时进行；每完成一个数据集，页面就先显示它的步骤。
		arranged := func() {}
		if author != nil {
			var previous *engine.RuleOptimization
			if baseline {
				previous = cfg.RuleOptimization
			}
			var partial func(body) error
			if stream := rq.previewStream; stream != nil {
				partial = func(data body) error { return stream.sendData(body{"stage": "partial", "polish": data}) }
			}
			worker := &skillReviewer{s: s, title: cfg.Name, activity: activityForStep(activity, "arrange"), meta: mcpSessionMeta{TenantID: rq.tenant.ID, Actor: rq.account.user, Mode: "preview"}}
			arranged = worker.arrangeRuleFlows(ctx, newFlowWork(result, previous, datasetIDs, fields), &result, partial)
		}
		qualifyPolishedRules(ctx, &result, fields, params, author, reader, activity)
		arranged()
		// 独立复核者也可能写出同样的失效条件。
		result = disproved.strip(result)
		// 独立复核可能持续较久。交付和写缓存前重新检查当前会话、对象和字段权限。
		if err := s.recheckAgentScene(rq, kind, scene); err != nil {
			return nil, 0, err
		}
		if !reflect.DeepEqual(names, s.optimizationDatasetNames(rq, cfg)) || !reflect.DeepEqual(metaFields, s.optimizationDatasetFields(rq, cfg)) {
			return nil, 0, issue(409, "VERSION_CONFLICT", "数据集名称或字段已更新，请重新润色规则", "")
		}
		result.DraftFingerprint = draftFingerprint
		// 记录来源草稿：之后修改草稿，这份润色仍按来源草稿校验并持续生效，直到再次润色。
		result.SourceLogicRules, result.SourceStyleRules = drafts.Logic, drafts.Style
		// 用保存草稿时的同一校验把关：不通过的结果一保存就会被去掉，页面看起来像没有润色过，须在这里报告失败。
		if !currentRuleOptimization(result, drafts.Logic, drafts.Style, datasetIDs) {
			slog.ErrorContext(ctx, "rule polish result would not survive saving", "scene", scene.Code,
				"logic_cards", len(result.LogicCards), "style_cards", len(result.StyleCards), "metrics", len(result.Metrics))
			return nil, 0, issue(502, "INVALID_PI_OUTPUT", "润色结果没有通过保存前的校验，请重新润色", "")
		}
		// 步骤没有整理出来的结果不写缓存，下次润色重新整理。
		if !refresh && len(result.Flows) > 0 {
			cache.write(rq, result)
		}
	}
	// 新结果与缓存命中都重新核对：作者的确认只保存在单元草稿中，不在缓存里。
	settleDatasetMentions(&result, cfg.RuleOptimization, design, sent, datasetIDs, names)
	result.SourceDesign = design
	// 缓存命中的结果同样记录来源草稿（旧缓存可能没有）。
	result.SourceLogicRules, result.SourceStyleRules = drafts.Logic, drafts.Style
	return result, 200, nil
}

// qualifyPolishedRules 将相互独立的计算条件和表述条件并行复核。两路只读字段和参数，
// 分别拥有各自的规则卡片及提示缓冲区。单路内部仍按先检查再修订的顺序执行，汇合后按固定顺序合并。
func qualifyPolishedRules(ctx context.Context, result *engine.RuleOptimization, fields map[string]optimizationDataset, params []body, author assertionAuthor, reader statementReader, activity func(piActivity) error) {
	started := time.Now()
	hasStatements := slices.ContainsFunc(result.LogicCards, func(c engine.RuleCard) bool {
		return slices.ContainsFunc(c.Statements, func(s engine.StatementAssertion) bool { return s.Kind == engine.StatementKind })
	})
	var wg sync.WaitGroup
	var statements engine.RuleOptimization
	if hasStatements {
		statements = *result
		statements.LogicCards = slices.Clone(result.LogicCards)
		statements.Advice = nil
		wg.Go(func() {
			qualifyRuleStatements(ctx, &statements, fields, params, reader, activityForStep(activity, "reviewWording"))
		})
	}
	qualifyRuleAssertions(ctx, result, fields, params, author, activityForStep(activity, "reviewCalc"))
	wg.Wait()
	if hasStatements {
		for i, c := range statements.LogicCards {
			result.LogicCards[i].Statements = c.Statements
		}
		result.StatementQualification = statements.StatementQualification
		result.AddAdvice(statements.Advice...)
	}
	slog.InfoContext(ctx, "rule qualification finished", "statements", hasStatements, "duration_ms", time.Since(started).Milliseconds())
}

// conditionFieldBySamples repairs a common polish mistake: a text condition
// put on the wrong one of two parallel fields (a name such as
// "Haier-{ctx:产业名称}" on the code field ENTITY instead of ENTITY_NAME).
// When the field has sample values and none of them fits the condition's
// value(s), but every value fits the samples of exactly one other field of
// the dataset, that field is returned; otherwise field is kept. {param:…} and
// {ctx:…} placeholders match any text. Only eq / ne / in / not_in with text
// values are considered.
func conditionFieldBySamples(ds optimizationDataset, field, op string, value any) string {
	switch op {
	case "eq", "ne", "in", "not_in":
	default:
		return field
	}
	var patterns []*regexp.Regexp
	addPattern := func(v any) bool {
		text, ok := v.(string)
		if !ok || strings.TrimSpace(text) == "" {
			return false
		}
		parts := placeholderPattern.Split(text, -1)
		for i := range parts {
			parts[i] = regexp.QuoteMeta(parts[i])
		}
		patterns = append(patterns, regexp.MustCompile("^"+strings.Join(parts, ".*")+"$"))
		return true
	}
	switch v := value.(type) {
	case []any:
		for _, item := range v {
			if !addPattern(item) {
				return field
			}
		}
	default:
		if !addPattern(v) {
			return field
		}
	}
	if len(patterns) == 0 {
		return field
	}
	// fits: every pattern matches at least one known value of the field.
	fits := func(f optimizationField) (known, ok bool) {
		values := slices.Clone(f.SampleValues)
		for _, e := range f.Enum {
			if t, isText := e.(string); isText {
				values = append(values, t)
			}
		}
		if len(values) == 0 {
			return false, false
		}
		for _, p := range patterns {
			if !slices.ContainsFunc(values, p.MatchString) {
				return true, false
			}
		}
		return true, true
	}
	var current optimizationField
	for _, f := range ds.Fields {
		if f.Field == field {
			current = f
		}
	}
	if known, ok := fits(current); !known || ok {
		return field
	}
	var candidates []string
	for _, f := range ds.Fields {
		if f.Field == field {
			continue
		}
		if _, ok := fits(f); ok {
			candidates = append(candidates, f.Field)
		}
	}
	if len(candidates) == 1 {
		return candidates[0]
	}
	return field
}

// placeholderPattern matches {param:…} and {ctx:…} references in a value.
var placeholderPattern = regexp.MustCompile(`\{(?:param|ctx):[^{}]+\}`)

// nonAdditiveName reports whether a field name or label names a ratio,
// share or average — a figure whose total is not the sum of its rows.
func nonAdditiveName(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	if lower == "" {
		return false
	}
	for _, w := range []string{"率", "占比", "比例", "比重", "比值", "平均", "均值", "人均", "单价", "%"} {
		if strings.Contains(lower, w) {
			return true
		}
	}
	tokens := strings.FieldsFunc(lower, func(r rune) bool { return r < 'a' || r > 'z' })
	for _, t := range tokens {
		switch {
		case t == "rate" || t == "ratio" || t == "pct" || t == "percent" || t == "share" || t == "mean" || t == "average":
			return true
		case strings.HasPrefix(t, "avg") || strings.HasPrefix(t, "pct") || strings.HasSuffix(t, "rate") || strings.HasSuffix(t, "ratio") || strings.HasSuffix(t, "pct"):
			return true
		}
	}
	return false
}

// fieldText is a field's name with its label, for nonAdditiveName.
func fieldText(ds optimizationDataset, field string) string {
	for _, f := range ds.Fields {
		if f.Field == field {
			return f.Field + " " + f.Label
		}
	}
	return field
}

// sanitizeRuleAssertions keeps only assertions the field dictionary supports:
// a dataset the card applies to with fields available, and condition and
// source fields that exist in it (by field or label, normalized to the field).
// An assertion without a dataset is bound to the card's only dataset, or
// dropped when the card spans several. It returns how many were dropped.
func sanitizeRuleAssertions(result *engine.RuleOptimization, fields map[string]optimizationDataset) int {
	dropped := 0
	resolve := func(ds optimizationDataset, name string) (string, bool) {
		name = strings.TrimSpace(name)
		for _, f := range ds.Fields {
			if f.Field == name {
				return f.Field, true
			}
		}
		for _, f := range ds.Fields {
			if f.Label == name || strings.EqualFold(f.Field, name) {
				return f.Field, true
			}
		}
		return "", false
	}
	for i := range result.LogicCards {
		card := &result.LogicCards[i]
		var scopes []string
		for id, ds := range fields {
			if card.AppliesToDataset(id) && ds.Unavailable == "" {
				scopes = append(scopes, id)
			}
		}
		kept := make([]engine.RuleAssertion, 0, len(card.Assertions))
	next:
		for _, a := range card.Assertions {
			if a.DatasetID == "" && len(scopes) == 1 {
				a.DatasetID = scopes[0]
			}
			ds, ok := fields[a.DatasetID]
			if !ok || ds.Unavailable != "" || !card.AppliesToDataset(a.DatasetID) {
				dropped++
				continue
			}
			for j, c := range a.Conditions {
				field, ok := resolve(ds, c.Field)
				if !ok {
					dropped++
					continue next
				}
				known, complete := fieldVocabulary(ds, field)
				c.Value = vocabularyCondition(c.Op, c.Value, known, complete)
				a.Conditions[j].Value = c.Value
				a.Conditions[j].Field = conditionFieldBySamples(ds, field, c.Op, c.Value)
			}
			if a.Kind == engine.AssertionTotal && a.Metric != "count" {
				field, ok := resolve(ds, a.SourceField)
				if !ok {
					dropped++
					continue
				}
				a.SourceField = field
			}
			// A total adds the result field up; a ratio or an average (药占比,
			// 床位使用率, 平均住院日) does not add up, so such an assertion
			// would always fail and push a correct conclusion back.
			if a.Kind == engine.AssertionTotal && (nonAdditiveName(a.ResultField) || a.Metric != "count" && nonAdditiveName(fieldText(ds, a.SourceField))) {
				dropped++
				continue
			}
			a.ID = "a" + strconv.Itoa(len(kept)+1)
			kept = append(kept, a)
		}
		if len(kept) == 0 {
			kept = nil
		}
		card.Assertions = kept
	}
	return dropped
}

// polishParameters describes the unit's parameters to the polisher (code,
// name and description, not values), so statements can refer to the
// request's values as {param:code}.
func polishParameters(cfg engine.Config, assets map[string]parameterAsset) []body {
	params := resolveUnitParameters(cfg, assets, nil, nil)
	out := make([]body, 0, len(params))
	for _, p := range params {
		entry := body{"code": p.Code, "name": p.Name, "description": p.Description}
		if p.Value != nil {
			// An example value shows what kind of value {param:code} stands
			// for (e.g. a code such as BU0102 rather than a Chinese name).
			entry["exampleValue"] = p.Value
		}
		out = append(out, entry)
	}
	return out
}

// statementFieldRef matches {字段} references (not {param:…} or {ctx:…}).
var statementFieldRef = regexp.MustCompile(`\{([^{}:]+)\}`)

// dropShadowedGroups removes the branches of every group in which a branch
// without a condition (when) comes before, or ties with, another branch: the
// platform takes the first applicable branch by priority, so that branch
// would apply to every object and the later ones never could — e.g. a
// 「毛利率偏低」 branch missing its「< 18%」 condition ahead of the「≥ 18%
// 不输出」 branch, which would make the platform demand 「偏低」 of every
// region. Such a group contradicts itself; checking it would push wrong
// wording into the conclusion, so the whole group is dropped. It returns
// the statements kept and how many were dropped.
func dropShadowedGroups(statements []engine.StatementAssertion) ([]engine.StatementAssertion, int) {
	bad := map[string]bool{}
	for i, a := range statements {
		if a.Kind != engine.StatementKind || a.Group == "" || strings.TrimSpace(a.When) != "" {
			continue
		}
		for j, b := range statements {
			if i != j && b.Kind == engine.StatementKind && b.Group == a.Group && b.Priority >= a.Priority {
				bad[a.Group] = true
			}
		}
	}
	if len(bad) == 0 {
		return statements, 0
	}
	kept := statements[:0:0]
	for _, a := range statements {
		if a.Kind == engine.StatementKind && bad[a.Group] {
			continue
		}
		kept = append(kept, a)
	}
	return kept, len(statements) - len(kept)
}

// sanitizeRuleStatements keeps only statement assertions the field
// dictionary supports: bound to a dataset the card applies to (the card's
// only dataset when unset), object condition fields and expression field
// references that exist (normalized to the field), and expressions that
// parse. It renumbers each card's statements and returns how many it dropped.
func sanitizeRuleStatements(result *engine.RuleOptimization, fields map[string]optimizationDataset) int {
	dropped := 0
	resolve := func(ds optimizationDataset, name string) (string, bool) {
		name = strings.TrimSpace(name)
		for _, f := range ds.Fields {
			if f.Field == name {
				return f.Field, true
			}
		}
		for _, f := range ds.Fields {
			if f.Label == name || strings.EqualFold(f.Field, name) || f.SourceName != "" && strings.EqualFold(f.SourceName, name) {
				return f.Field, true
			}
		}
		return "", false
	}
	// card is the card whose statements are being rewritten: references to
	// another dataset ({数据集ID:字段}) must name one it applies to.
	var card *engine.RuleCard
	rewrite := func(ds optimizationDataset, expr string) (string, bool) {
		if strings.TrimSpace(expr) == "" {
			return expr, true
		}
		ok := true
		expr = foreignFieldRef.ReplaceAllStringFunc(expr, func(m string) string {
			sub := foreignFieldRef.FindStringSubmatch(m)
			id := strings.TrimSpace(sub[1])
			if id == "param" || id == "ctx" {
				return m
			}
			other, found := fields[id]
			if !found || other.Unavailable != "" || card == nil || !card.AppliesToDataset(id) {
				ok = false
				return m
			}
			field, found := resolve(other, sub[2])
			if !found {
				ok = false
				return m
			}
			return "{" + id + ":" + field + "}"
		})
		out := statementFieldRef.ReplaceAllStringFunc(expr, func(m string) string {
			field, found := resolve(ds, m[1:len(m)-1])
			if !found {
				ok = false
				return m
			}
			return "{" + field + "}"
		})
		if !ok {
			return "", false
		}
		_, _, err := compileStatementExpr(out, func(name string) (string, bool) { return name, true })
		return out, err == nil
	}
	for i := range result.LogicCards {
		card = &result.LogicCards[i]
		var scopes []string
		for id, ds := range fields {
			if card.AppliesToDataset(id) && ds.Unavailable == "" {
				scopes = append(scopes, id)
			}
		}
		kept := make([]engine.StatementAssertion, 0, len(card.Statements))
	next:
		for _, a := range card.Statements {
			if a.DatasetID == "" && len(scopes) == 1 {
				a.DatasetID = scopes[0]
			}
			ds, ok := fields[a.DatasetID]
			if !ok || ds.Unavailable != "" || !card.AppliesToDataset(a.DatasetID) {
				dropped++
				continue
			}
			known := knownFieldValues(ds)
			keptObjects := make([]engine.StatementObject, 0, len(a.Objects))
			for j := range a.Objects {
				impossible := false
				for k, c := range a.Objects[j].Conditions {
					field, ok := resolve(ds, c.Field)
					if !ok {
						dropped++
						continue next
					}
					mapped := conditionFieldBySamples(ds, field, c.Op, c.Value)
					a.Objects[j].Conditions[k].Field = mapped
					op, _ := normalizeFilterOp(c.Op)
					if vals, hasDomain := known[mapped]; hasDomain && op == "eq" {
						txt := strings.TrimSpace(cellText(c.Value))
						if txt != "" && !strings.Contains(txt, "{") && !slices.Contains(vals, txt) {
							impossible = true
						}
					}
				}
				if !impossible {
					keptObjects = append(keptObjects, a.Objects[j])
				}
			}
			if len(a.Objects) > 0 && len(keptObjects) == 0 {
				dropped++
				continue
			}
			a.Objects = keptObjects
			if a.When, ok = rewrite(ds, a.When); !ok {
				dropped++
				continue
			}
			for j := range a.Values {
				// A value may take its figure from another dataset the card
				// applies to; its field references are checked against that one.
				vds := ds
				if vid := a.Values[j].DatasetID; vid != "" && vid != a.DatasetID {
					other, ok := fields[vid]
					if !ok || other.Unavailable != "" || !card.AppliesToDataset(vid) {
						dropped++
						continue next
					}
					vds = other
				} else {
					a.Values[j].DatasetID = ""
				}
				if a.Values[j].Expr, ok = rewrite(vds, a.Values[j].Expr); !ok {
					dropped++
					continue next
				}
			}
			a.ID = "s" + strconv.Itoa(len(kept)+1)
			kept = append(kept, a)
		}
		kept, shadowed := dropShadowedGroups(kept)
		dropped += shadowed
		for j := range kept {
			kept[j].ID = "s" + strconv.Itoa(j+1)
		}
		if len(kept) == 0 {
			kept = nil
		}
		card.Statements = kept
	}
	return dropped
}
