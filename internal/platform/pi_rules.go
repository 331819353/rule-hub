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
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"rulehub/internal/engine"
)

const piInputLimit = 512 << 10
const piOutputLimit = 128 << 10
const rulePreviewSampleSize = 50
const piCallBudget = 52 * time.Second

// datasetProcessingBudget bounds a processing request, including any repairs and concluding review.
const datasetProcessingBudget = 5 * time.Minute

// piTopicReportBudget is one attempt that plans, calls tools and reviews its own
// candidate. A rule that locates rows through a dimension tree needs several
// turns, and the measured runs reached 90-120 seconds, so the earlier 100 second
// window cut them off mid-work and delivered an empty card instead.
const piTopicReportBudget = 180 * time.Second

// conclusionServiceBudget bounds one published conclusion call: every dataset is
// processed first and the report is written afterwards, inside one request.
const conclusionServiceBudget = 8 * time.Minute

// piBudgetKey overrides the attempt budget for one Pi call.
type piBudgetKey struct{}

// datasetAuthoringLimit caps the whole authoring request. Every finished dataset
// is cached, so waiting longer than this only postpones the answer.
const datasetAuthoringLimit = 30 * time.Minute

// datasetAuthoringBudget leaves one planning/trial window per configured
// source for binding and trial, and a final window for the combined conclusion.
func datasetAuthoringBudget(n int) time.Duration {
	return min(max(datasetProcessingBudget, time.Duration(2*n+1)*piTopicReportBudget), datasetAuthoringLimit)
}

const piRetryDelay = 300 * time.Millisecond

// requestResponseMargin is kept between the request context deadline and the
// response write deadline so a timed-out request can still send its error.
const requestResponseMargin = 3 * time.Second

// requestDeadline sets the response write deadline and gives the request
// context a deadline just before it, so Pi retries can see how much time the
// request has left instead of running into a closed connection. The returned
// function releases the deadline's timer.
func requestDeadline(rq *request, budget time.Duration) context.CancelFunc {
	deadline := time.Now().Add(budget)
	_ = http.NewResponseController(rq.w).SetWriteDeadline(deadline)
	ctx, cancel := context.WithDeadline(rq.r.Context(), deadline.Add(-requestResponseMargin))
	rq.r = rq.r.WithContext(ctx)
	return cancel
}

const piFeedbackHeader = "X-RuleHub-Pi-Feedback"

type piRequestIDKey struct{}

// piDatasetLabelKey names the dataset a Pi call works for. Datasets of one
// preview run concurrently, so their log lines carry the name to stay readable.
type piDatasetLabelKey struct{}

// piRetryFeedbackKey carries the repair feedback a whole dataset retry sends
// with each of its Pi calls, so the model knows why the last run failed.
type piRetryFeedbackKey struct{}

// piActivityLanes numbers every Pi attempt in this process. A streamed log line
// is identified by lane and the agent's own entry number, so lines of
// concurrent or successive attempts never replace one another in the editor.
var piActivityLanes atomic.Int64

// piActivityLaneSize leaves room for every entry number of one attempt.
const piActivityLaneSize = 10_000

type piAgentClient struct {
	endpoint        string
	token           string
	http            http.Client
	analysisScripts scriptCache
}

func (s *Server) ConfigurePiAgent(endpoint, token string) error {
	if endpoint == "" && token == "" {
		return nil
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") ||
		u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.TrimSpace(token) == "" {
		return errors.New("RULEHUB_PI_URL and RULEHUB_PI_TOKEN must identify the configured Pi service")
	}
	s.piAgent = &piAgentClient{endpoint: strings.TrimRight(u.String(), "/"), token: token, http: http.Client{
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
	}}
	return nil
}

// run negotiates workflow progress only for an opted-in rule preview.
func (client *piAgentClient) run(ctx context.Context, operation string, input any, output any, checks ...func() error) error {
	var activity func(piActivity) error
	if stream, ok := ctx.Value(piPreviewActivityKey{}).(*previewStream); ok {
		if label := rulePreviewWorkflowLabels[operation]; label != "" {
			prefix := ""
			if name, _ := ctx.Value(piDatasetLabelKey{}).(string); name != "" {
				prefix = "「" + name + "」"
			}
			if err := stream.sendPiActivity(piActivity{Stage: "requested", Message: "Pi Agent · " + prefix + label}); err != nil {
				return err
			}
			activity = func(event piActivity) error {
				event.Message = prefix + event.Message
				return stream.sendPiActivity(event)
			}
		}
	}
	return client.runWithActivity(ctx, operation, input, output, activity, checks...)
}

// runWithActivity keeps one deadline across attempts and reports a retry only
// when the platform is actually starting a new Pi request.
func (client *piAgentClient) runWithActivity(ctx context.Context, operation string, input any, output any, activity func(piActivity) error, checks ...func() error) error {
	encoded, err := json.Marshal(input)
	if err != nil {
		return err
	}
	limit := piInputLimit
	if operation == "execute-analysis" || operation == "execute-step" || operation == "processed-conclusion" || operation == "repair-analysis" || operation == "unit-analysis" {
		limit = analysisInputLimit
	}
	if len(encoded) > limit {
		return issue(422, "PI_INPUT_TOO_LARGE", "规则、设计思路或数据样本超出处理上限", "")
	}
	// Each attempt gets the operation's full budget, clipped by the enclosing
	// request's own deadline. A retry starts only while the request has at
	// least half a budget left, because a model run rarely finishes in less.
	budget := piOperationBudget(operation)
	if override, ok := ctx.Value(piBudgetKey{}).(time.Duration); ok {
		budget = override
	}
	requestID, _ := ctx.Value(piRequestIDKey{}).(string)
	timing, _ := ctx.Value(topicPreviewTimingKey{}).(*topicPreviewTiming)
	attempts := piAttempts(operation)
	feedback, _ := ctx.Value(piRetryFeedbackKey{}).(string)
	for attempt := 1; attempt <= attempts; attempt++ {
		if attempt > 1 && activity != nil {
			if err := activity(piActivity{Stage: "retrying", Message: fmt.Sprintf("平台正在发起第 %d 次 Pi Agent 请求。", attempt)}); err != nil {
				return err
			}
		}
		started := time.Now()
		attemptCtx, cancelAttempt := context.WithTimeout(ctx, budget)
		err = client.runOnce(attemptCtx, requestID, operation, feedback, encoded, output, laneActivity(activity))
		cancelAttempt()
		if timing != nil {
			timing.recordPi(operation, time.Since(started))
		}
		if err == nil {
			for _, check := range checks {
				if err = check(); err != nil {
					break
				}
			}
		}
		if err == nil {
			return nil
		}
		validationFeedback := piValidationFeedback(operation, err)
		if validationFeedback == "" {
			validationFeedback = piReasonFeedback(err)
		}
		var failure *problem
		if errors.As(err, &failure) {
			slog.WarnContext(ctx, "rule processing attempt failed", "request_id", requestID, "operation", operation,
				"attempt", attempt, "code", failure.Code, "reason", failure.Details["reason"], "feedback", validationFeedback, "duration_ms", time.Since(started).Milliseconds())
		}
		if attempt == attempts || (piValidationFeedback(operation, err) == "" && !retryablePiFailure(err)) || !waitPiRetry(ctx, budget/2) {
			break
		}
		feedback = validationFeedback
	}
	return err
}

// laneActivity gives one Pi attempt its own range of log entry numbers.
func laneActivity(activity func(piActivity) error) func(piActivity) error {
	if activity == nil {
		return nil
	}
	lane := piActivityLanes.Add(1) * piActivityLaneSize
	return func(event piActivity) error {
		if event.ModelAttempt > 0 {
			event.ModelAttempt = int(lane) + event.ModelAttempt%piActivityLaneSize
		}
		return activity(event)
	}
}

// piReasonFeedback picks the repair feedback for a run that ended without a
// result, from the outcome Pi reported. Transport failures get none.
func piReasonFeedback(err error) string {
	var failure *problem
	if !errors.As(err, &failure) {
		return ""
	}
	reason, _ := failure.Details["reason"].(string)
	switch {
	case reason == "turn_limit":
		return "retry_turn_limit"
	case reason == "validation_limit" || failure.Code == "INVALID_PI_OUTPUT" || failure.Code == "CALCULATION_MISMATCH":
		return "retry_validation"
	case reason == "timeout" || failure.Code == "PI_TIMEOUT":
		return "retry_timeout"
	case reason != "" || failure.Code == "PI_RUN_FAILED":
		return "retry_incomplete"
	}
	return ""
}

func piValidationFeedback(operation string, err error) string {
	var failure *problem
	if !errors.As(err, &failure) {
		return ""
	}
	if failure.Code != "INVALID_PI_OUTPUT" && failure.Code != "PI_EMPTY_RESULT" {
		return ""
	}
	switch operation {
	case "optimize":
		return "optimization_scope"
	case "bind-data-rules":
		return "data_rule_bindings"
	case "preview", "topic-preview":
		return "preview_contract"
	case "topic-synthesis":
		return "topic_synthesis"
	case "unit-analysis":
		return "report_empty"
	case "processed-conclusion":
		if failure.Code == "PI_EMPTY_RESULT" {
			return "report_empty"
		}
		return "processed_evidence"
	default:
		return ""
	}
}

// piOperationBudget is the time one Pi attempt may take. A dataset preview
// drafts a card from up to 50 sample rows under every scoped rule, which is the
// same work as writing a conclusion: measured runs need more than a minute with
// real rules, so the short call budget cut them off before they delivered.
var piOperationBudget = func(operation string) time.Duration {
	if slices.Contains([]string{"optimize", "bind-data-rules", "topic-synthesis", "preview", "topic-preview",
		"generate-analysis", "repair-analysis", "processed-conclusion", "execute-analysis", "unit-analysis"}, operation) {
		return piTopicReportBudget
	}
	return piCallBudget
}

// piAttempts is how many times one operation may ask the model. Writing a
// conclusion keeps asking until the model delivers something usable; the
// request deadline still decides whether a retry can start. A dataset preview
// retries once, because three full attempts outlast one preview's budget.
func piAttempts(operation string) int {
	switch operation {
	case "processed-conclusion", "topic-synthesis":
		return 3
	}
	return 2
}

// waitPiRetry pauses before a retry. It refuses when the request has been
// cancelled or has less than minWindow left, so a retry that cannot finish
// is not started and the first failure is reported at once.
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

// runOnce negotiates progress when requested and validates the final JSON identically
// for a streaming Pi service and one returning only the result.
func (client *piAgentClient) runOnce(ctx context.Context, requestID, operation, feedback string, encoded []byte, output any, activity func(piActivity) error) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, client.endpoint+"/internal/v1/rules/"+operation, bytes.NewReader(encoded))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if activity != nil {
		req.Header.Set("Accept", previewStreamType)
	}
	req.Header.Set("Authorization", "Bearer "+client.token)
	if session, ok := ctx.Value(piSessionKey{}).(piSession); ok {
		req.Header.Set("X-RuleHub-Pi-Agent", session.agent)
		req.Header.Set("X-RuleHub-Pi-Session", session.id)
	}
	if requestID != "" {
		req.Header.Set("X-Request-ID", requestID)
	}
	if feedback != "" {
		req.Header.Set(piFeedbackHeader, feedback)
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
	limit := piOutputLimit
	if operation == "execute-analysis" || operation == "execute-step" {
		limit = analysisOutputLimit
	}
	format, _, _ := strings.Cut(response.Header.Get("Content-Type"), ";")
	if activity != nil && format == previewStreamType {
		result, err = readPiActivity(response.Body, activity)
		if err != nil {
			return err
		}
	} else {
		result, err = io.ReadAll(io.LimitReader(response.Body, int64(limit)+1))
		if err != nil {
			return piTransportFailure(err)
		}
	}
	if len(result) > limit || len(result) == 0 || result[0] != '{' {
		return invalidPiOutput()
	}
	target := reflect.ValueOf(output)
	if target.Kind() != reflect.Pointer || target.IsNil() {
		return errors.New("Pi output must be a non-nil pointer")
	}
	received := reflect.New(target.Elem().Type())
	decoder := json.NewDecoder(bytes.NewReader(result))
	if operation == "execute-analysis" || operation == "execute-step" {
		decoder.UseNumber()
	}
	decoder.DisallowUnknownFields()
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
		// Imported and older drafts may still carry distinct numeric priorities.
		slices.SortStableFunc(active, func(a, b engine.AgentRule) int { return cmp.Compare(b.Weight, a.Weight) })
		return active
	}
	return ruleDrafts{Logic: ordered(drafts.Logic), Style: ordered(drafts.Style)}
}

// currentRuleOptimization checks both the exact drafts and the same permitted
// dataset scopes used to accept Pi's result when it was generated.
func currentRuleOptimization(result engine.RuleOptimization, logic, style []engine.AgentRule, datasets []string) bool {
	return result.DraftFingerprint == (ruleDrafts{logic, style}).fingerprint() &&
		engine.ValidateRuleOptimization(result, logic, style, datasets...)
}

type ruleAgentInput struct {
	DraftRevision int                      `json:"draftRevision"`
	Drafts        ruleDrafts               `json:"drafts"`
	Optimization  *engine.RuleOptimization `json:"optimization,omitempty"`
	DatasetID     string                   `json:"datasetId,omitempty"`
	SampleOnly    bool                     `json:"sampleOnly,omitempty"`
	PrepareData   bool                     `json:"prepareData,omitempty"` // Accepted for older editors; preview is a separate request.
	Refresh       bool                     `json:"refresh,omitempty"`     // Explicitly generate a new polish for the rule drafts.
	// UseDrafts previews the drafts as written: the author declined the polish
	// result, or polishing produced none.
	UseDrafts bool `json:"useDrafts,omitempty"`
}

type processingFallback struct {
	Mode    string `json:"mode"`
	Message string `json:"message"`
}

type ruleAgentPreview struct {
	Title      string   `json:"title"`
	HTML       string   `json:"html"`
	SampleRows []int    `json:"sampleRows"`
	Notes      []string `json:"notes"`
}

func (preview *ruleAgentPreview) validate(sampleCount int) bool {
	if strings.TrimSpace(preview.Title) == "" || len(preview.Title) > 400 || preview.SampleRows == nil ||
		len(preview.SampleRows) > sampleCount || preview.Notes == nil || len(preview.Notes) > 20 {
		return false
	}
	for _, row := range preview.SampleRows {
		if row < 1 || row > sampleCount {
			return false
		}
	}
	for _, note := range preview.Notes {
		if strings.TrimSpace(note) == "" || len(note) > 2000 {
			return false
		}
	}
	html, valid := sanitizeRulePreviewHTML(preview.HTML)
	preview.HTML = html
	return valid
}

func (s *Server) agentScene(rq *request, kind, code string, revision int) (*object, error) {
	return s.resolveAgentScene(rq, kind, code, revision, false)
}

// previewAgentScene resolves the object a polish or preview runs on. A rule
// configuration is merged with its analysis unit's latest saved draft (see
// previewRuleConfig), so the unit's design and data scope always take effect.
func (s *Server) previewAgentScene(rq *request, kind, code string, revision int) (*object, error) {
	return s.resolveAgentScene(rq, kind, code, revision, true)
}

// resolveAgentScene checks edit access and the draft revision, then returns the
// object with its effective configuration: the bound unit version for
// releases, or the unit's latest draft when preview is set.
func (s *Server) resolveAgentScene(rq *request, kind, code string, revision int, preview bool) (*object, error) {
	obj := rq.tenant.Resources[kind][code]
	access := rq.objectAccess(obj)
	if kind == ruleConfigurations {
		access = ruleConfigurationAccess(rq, code)
	}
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
			if kind != ruleConfigurations {
				return obj, nil
			}
			effective := *obj
			var err error
			if preview {
				effective.Config, err = previewRuleConfig(rq.tenant, code, obj.Config)
			} else {
				effective.Config, err = effectiveRuleConfig(rq.tenant, obj.Config)
			}
			return &effective, err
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

func (s *Server) recheckAgentScene(rq *request, kind string, scene *object) error {
	if err := s.reloadPreviewAccess(rq); err != nil {
		return err
	}
	current, err := s.previewAgentScene(rq, kind, scene.Code, scene.DraftRevision)
	if err == nil && !sameDraft(current.Config, scene.Config) {
		return issue(409, "VERSION_CONFLICT", "分析单元版本已更新，请刷新预览", "")
	}
	return err
}

func (s *Server) sceneAgentRequest(rq *request, kind, code, operation string) (any, int, error) {
	var input ruleAgentInput
	if err := rq.decode(&input); err != nil {
		return nil, 0, err
	}
	scene, err := s.previewAgentScene(rq, kind, code, input.DraftRevision)
	if err != nil {
		return nil, 0, err
	}
	// Model work continues after the platform read transaction has closed.
	_ = http.NewResponseController(rq.w).SetWriteDeadline(time.Now().Add(piTopicReportBudget + 5*time.Second))
	cfg, err := engine.DecodeConfig(scene.Config)
	if err != nil {
		return nil, 0, err
	}
	if err := input.Drafts.validateDatasetScopes(cfg); err != nil {
		return nil, 0, err
	}
	rq.r = rq.r.WithContext(s.withAdminPiSession(rq, piRulePreview, kind, scene.Code, "draft"))
	if operation == "rule-optimization" {
		defer requestDeadline(rq, piTopicReportBudget+5*time.Second)()
		rq.acceptPreviewStream()
		return s.optimizeSceneRules(rq, kind, scene, cfg, input.Drafts, input.Refresh)
	}
	// Previews run the adopted polish result, or the drafts as written.
	input.Optimization = adoptedRuleOptimization(input)
	if kind == ruleConfigurations {
		rq.acceptRulePreviewActivity()
	}
	if operation == "rule-conclusion-preview" {
		return s.previewUnitConclusion(rq, kind, scene, cfg, input)
	}
	defer requestDeadline(rq, datasetAuthoringBudget(1))()
	return s.previewSceneRules(rq, kind, scene, cfg, input)
}

// ruleOptimizationCacheEntry binds the complete drafts and Pi inputs to the
// authenticated editor's resource and grants. Saving identical rules at a new
// revision can reuse the result because the revision itself is not a model input.
func (s *Server) ruleOptimizationCacheEntry(ctx context.Context, started time.Time, draftFingerprint string, input body) dailyCacheEntry {
	session, ok := ctx.Value(piSessionKey{}).(piSession)
	if s.dailyCache == nil || !ok || session.agent != piRulePreview || session.id == "" {
		return dailyCacheEntry{}
	}
	return newDailyCacheEntry(s.dailyCache, started, "rule-optimization", fingerprint([]any{session.id, draftFingerprint, input}))
}

// optimizationRuleText keeps rule text and declared applicability, omitting test and sample values.
func optimizationRuleText(rules []engine.AgentRule) []body {
	out := make([]body, 0, len(rules))
	for _, rule := range rules {
		text := body{"ruleId": rule.RuleID, "name": rule.Name, "instruction": rule.Instruction, "enabled": true}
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

// optimizationDatasetNames reads display names from the stored configuration and table registry.
func (s *Server) optimizationDatasetNames(rq *request, cfg engine.Config) map[string]string {
	names := map[string]string{}
	for i, ds := range sceneDatasets(cfg) {
		binding, _ := s.resolveTable(rq.tenant, ds.TableID)
		names[rulePreviewScope(cfg, ds.DatasetID)] = effectDatasetName(ds, binding.Table.Name, i)
	}
	return names
}

// optimizeSceneRules summarizes the rules and their declared scopes.
// Reuse a matching saved result before consulting the daily cache. Each
// response requires the latest draft and access check.
func (s *Server) optimizeSceneRules(rq *request, kind string, scene *object, cfg engine.Config, drafts ruleDrafts, refresh bool) (any, int, error) {
	started := time.Now()
	sent := drafts.forOptimization()
	if len(sent.Logic)+len(sent.Style) == 0 {
		return nil, 0, invalid("请至少填写一条规则草稿", "/drafts")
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
	if err := rq.tx.Commit(ctx); err != nil {
		return nil, 0, err
	}
	datasetIDs := cfg.RuleDatasetIDs()
	if saved := cfg.RuleOptimization; !refresh && saved != nil && currentRuleOptimization(*saved, drafts.Logic, drafts.Style, datasetIDs) {
		if err := s.recheckAgentScene(rq, kind, scene); err != nil {
			return nil, 0, err
		}
		if stream := rq.previewStream; stream != nil {
			if err := stream.sendPiActivity(piActivity{Stage: "cached", Message: "已沿用保存的规则润色结果。"}); err != nil {
				return nil, 0, err
			}
		}
		return saved, 200, nil
	}
	draftFingerprint := drafts.fingerprint()
	names := s.optimizationDatasetNames(rq, cfg)
	// The field dictionary comes from registered metadata only: no source query
	// and no interface call. It is part of the input, so the daily cache key
	// changes whenever a field, enumeration or interface input changes.
	fields := s.optimizationDatasetFields(rq, cfg)
	input := body{"drafts": body{"logic": optimizationRuleText(sent.Logic), "style": optimizationRuleText(sent.Style)},
		"datasets": names, "datasetFields": fields}
	cache := s.ruleOptimizationCacheEntry(ctx, started, draftFingerprint, input)
	var result engine.RuleOptimization
	hit := !refresh && readDailyCache(cache, rq, &result, func(candidate engine.RuleOptimization) bool {
		return currentRuleOptimization(candidate, drafts.Logic, drafts.Style, datasetIDs)
	})
	var optimizationErr error
	switch {
	case !hit && s.piAgent == nil:
		optimizationErr = issue(503, "PI_NOT_CONFIGURED", "当前环境尚未启用规则优化服务", "")
	case !hit:
		var activity func(piActivity) error
		if stream := rq.previewStream; stream != nil {
			activity = stream.sendPiActivity
			// Report the rule snapshot before waiting for the first model response.
			if err := activity(piActivity{Stage: "requested", Message: fmt.Sprintf(
				"已读取「%s」的规则修订 %d，包含 %d 条逻辑草稿和 %d 条样式草稿。",
				cfg.Name, scene.DraftRevision, len(sent.Logic), len(sent.Style))}); err != nil {
				return nil, 0, err
			}
		}
		optimizationErr = s.piAgent.runWithActivity(ctx, "optimize", input, &result, activity, func() error {
			for _, group := range [][]engine.RuleCard{result.LogicCards, result.StyleCards} {
				for i := range group {
					group[i].FieldBindings = nil
				}
			}
			if !result.InheritDatasetScopes(sent.Logic, sent.Style) {
				return invalidPiOutput()
			}
			return nil
		})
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
	if !reflect.DeepEqual(names, s.optimizationDatasetNames(rq, cfg)) || !reflect.DeepEqual(fields, s.optimizationDatasetFields(rq, cfg)) {
		return nil, 0, issue(409, "VERSION_CONFLICT", "数据集名称或字段已更新，请重新润色规则", "")
	}
	if hit {
		if stream := rq.previewStream; stream != nil {
			if err := stream.sendPiActivity(piActivity{Stage: "cached", Message: "规则草稿一致，已从缓存读取今天的润色结果。"}); err != nil {
				return nil, 0, err
			}
		}
	} else {
		result.DraftFingerprint = draftFingerprint
		if !refresh {
			cache.write(rq, result)
		}
	}
	return result, 200, nil
}

// processSceneDataset applies only this dataset's plan to its authorized sample.
func (s *Server) processSceneDataset(rq *request, kind string, scene *object, cfg engine.Config, input ruleAgentInput, rule body) (ruleEffectResult, error) {
	datasetID := input.DatasetID
	if datasetID == "" && len(cfg.Datasets) > 0 {
		datasetID = cfg.Datasets[0].DatasetID
	}
	cfg.AgentLogicRules, cfg.AgentStyleRules, cfg.RuleOptimization = input.Drafts.Logic, input.Drafts.Style, input.Optimization
	sample, err := s.collectEffectSample(rq, cfg, datasetID, rulePreviewSampleSize)
	if err != nil {
		return ruleEffectResult{}, err
	}
	design := rulePreviewAnalysis(cfg, scene.Config)
	var plan *datasetExecutionPlan
	if !input.SampleOnly {
		plan, err = s.configureDatasetAuthor(rq.r.Context(), cfg, datasetID, design, &sample)
		if err != nil {
			return ruleEffectResult{}, err
		}
	}
	cacheScope := fingerprint([]string{"draft", kind, scene.Code, strconv.Itoa(scene.DraftRevision)})
	// Rule configurations conclude once over all datasets, so each dataset is only processed.
	result, err := s.renderDatasetEffect(rq, sample, cfg.Name, design, rule, cacheScope, input.SampleOnly, kind == ruleConfigurations, func() error {
		return s.recheckAgentScene(rq, kind, scene)
	})
	if err != nil {
		return ruleEffectResult{}, err
	}
	if result.Fallback != nil {
		return result, nil
	}
	config := effectCardSampleConfig(effectCardConfig(cfg, design), sample.defaultsKey)
	key := sceneEffectCardKey{tenant: rq.tenant.ID, scene: scene.Code, dataset: datasetID,
		config: planCardConfig(config, plan, result.ScriptSHA256), scope: sample.scope}
	if err := s.saveDraftEffectCard(rq, kind, scene, key, sample, result.ruleEffectCard); err != nil {
		return ruleEffectResult{}, err
	}
	return result, nil
}
