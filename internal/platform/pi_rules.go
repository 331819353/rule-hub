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
	"time"

	"github.com/jackc/pgx/v5"
	"rulehub/internal/engine"
)

const piInputLimit = 512 << 10
const piOutputLimit = 128 << 10
const rulePreviewSampleSize = 50
const piCallBudget = 52 * time.Second
const piTopicReportBudget = 100 * time.Second
const piRetryDelay = 300 * time.Millisecond
const piFeedbackHeader = "X-RuleHub-Pi-Feedback"

type piRequestIDKey struct{}

type piAgentClient struct {
	endpoint      string
	token         string
	http          http.Client
	budgetScripts budgetScriptCache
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

func (client *piAgentClient) run(ctx context.Context, operation string, input any, output any, checks ...func() error) error {
	encoded, err := json.Marshal(input)
	if err != nil {
		return err
	}
	if len(encoded) > piInputLimit {
		return issue(422, "PI_INPUT_TOO_LARGE", "规则、设计思路或数据样本超出处理上限", "")
	}
	budget := piCallBudget
	if operation == "topic-conclusion" {
		// Drafting, repairing evidence references, and reviewing the final
		// report share the remaining budget of the enclosing preview or query.
		budget = piTopicReportBudget
	}
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	requestID, _ := ctx.Value(piRequestIDKey{}).(string)
	timing, _ := ctx.Value(topicPreviewTimingKey{}).(*topicPreviewTiming)
	const attempts = 2
	feedback := ""
	for attempt := 1; attempt <= attempts; attempt++ {
		started := time.Now()
		err = client.runOnce(ctx, requestID, operation, feedback, encoded, output)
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
		var failure *problem
		if errors.As(err, &failure) {
			slog.WarnContext(ctx, "rule processing attempt failed", "request_id", requestID, "operation", operation,
				"attempt", attempt, "code", failure.Code, "feedback", validationFeedback, "duration_ms", time.Since(started).Milliseconds())
		}
		if attempt == attempts || (validationFeedback == "" && !retryablePiFailure(err)) || !waitPiRetry(ctx) {
			break
		}
		feedback = validationFeedback
	}
	return err
}

func piValidationFeedback(operation string, err error) string {
	var failure *problem
	if !errors.As(err, &failure) {
		return ""
	}
	if operation == "calculate" && failure.Code == "CALCULATION_MISMATCH" {
		return "calculation_mismatch"
	}
	if failure.Code != "INVALID_PI_OUTPUT" {
		return ""
	}
	switch operation {
	case "optimize":
		return "optimization_scope"
	case "preview", "topic-preview":
		return "preview_contract"
	case "conclusions":
		return "conclusion_evidence"
	case "data-layout":
		return "data_layout_contract"
	case "topic-conclusion":
		return "topic_evidence"
	case "calculate":
		return "calculation_contract"
	default:
		return ""
	}
}

func waitPiRetry(ctx context.Context) bool {
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < 5*time.Second+piRetryDelay {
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

func (client *piAgentClient) runOnce(ctx context.Context, requestID, operation, feedback string, encoded []byte, output any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, client.endpoint+"/internal/v1/rules/"+operation, bytes.NewReader(encoded))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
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
	switch response.StatusCode {
	case http.StatusOK:
	case http.StatusGatewayTimeout, http.StatusRequestTimeout:
		return piTransportFailure(context.DeadlineExceeded)
	case http.StatusTooManyRequests:
		return issue(503, "PI_RATE_LIMIT", "分析服务当前较忙", "")
	default:
		if response.StatusCode < 500 {
			return issue(503, "PI_PROTOCOL_ERROR", "分析结果暂不可用", "")
		}
		var failure struct{ Error string }
		_ = json.NewDecoder(io.LimitReader(response.Body, 2048)).Decode(&failure)
		if failure.Error == "model_output_invalid" {
			return invalidPiOutput()
		}
		if failure.Error == "model_provider_rejected" {
			return issue(503, "PI_PROTOCOL_ERROR", "分析结果暂不可用", "")
		}
		if response.StatusCode == http.StatusServiceUnavailable && failure.Error == "model_not_configured" {
			return issue(503, "PI_NOT_CONFIGURED", "分析模型尚未配置", "")
		}
		return issue(502, "PI_RUN_FAILED", "分析结果暂未生成", "")
	}
	result, err := io.ReadAll(io.LimitReader(response.Body, piOutputLimit+1))
	if err != nil {
		return piTransportFailure(err)
	}
	if len(result) > piOutputLimit || len(result) == 0 || result[0] != '{' {
		return invalidPiOutput()
	}
	target := reflect.ValueOf(output)
	if target.Kind() != reflect.Pointer || target.IsNil() {
		return errors.New("Pi output must be a non-nil pointer")
	}
	received := reflect.New(target.Elem().Type())
	decoder := json.NewDecoder(bytes.NewReader(result))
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

func currentRuleOptimization(result engine.RuleOptimization, logic, style []engine.AgentRule) bool {
	return result.DraftFingerprint == (ruleDrafts{logic, style}).fingerprint() && engine.ValidateRuleOptimization(result, logic, style)
}

type ruleAgentInput struct {
	DraftRevision int                      `json:"draftRevision"`
	Drafts        ruleDrafts               `json:"drafts"`
	Optimization  *engine.RuleOptimization `json:"optimization,omitempty"`
	DatasetID     string                   `json:"datasetId,omitempty"`
	SampleOnly    bool                     `json:"sampleOnly,omitempty"`
}

type processingFallback struct {
	Mode    string `json:"mode"`
	Message string `json:"message"`
}

type ruleAgentPreview struct {
	Title        string                `json:"title"`
	HTML         string                `json:"html"`
	SampleRows   []int                 `json:"sampleRows"`
	Notes        []string              `json:"notes"`
	Verification *verifiedBudgetEffect `json:"verification,omitempty"`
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
			effective.Config, err = effectiveRuleConfig(rq.tenant, obj.Config)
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
	current, err := s.agentScene(rq, kind, scene.Code, scene.DraftRevision)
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
	scene, err := s.agentScene(rq, kind, code, input.DraftRevision)
	if err != nil {
		return nil, 0, err
	}
	// Model work continues after the platform read transaction has closed.
	_ = http.NewResponseController(rq.w).SetWriteDeadline(time.Now().Add(60 * time.Second))
	cfg, err := engine.DecodeConfig(scene.Config)
	if err != nil {
		return nil, 0, err
	}
	if err := input.Drafts.validateDatasetScopes(cfg); err != nil {
		return nil, 0, err
	}
	rq.r = rq.r.WithContext(s.withAdminPiSession(rq, piRulePreview, kind, scene.Code, "draft"))
	if operation == "rule-optimization" {
		return s.optimizeSceneRules(rq, kind, scene, cfg, input.Drafts)
	}
	return s.previewSceneRules(rq, kind, scene, cfg, input)
}

func (s *Server) optimizeSceneRules(rq *request, kind string, scene *object, cfg engine.Config, drafts ruleDrafts) (any, int, error) {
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
	var result engine.RuleOptimization
	datasets := make(map[string]string, len(cfg.Datasets))
	// The optimizer must resolve business wording against the fields the dataset
	// actually exposes. Without them it can only echo the user's words back, and
	// a name that does not exist would later fail to compile.
	fields := make(map[string][]body, len(cfg.Datasets))
	for index, dataset := range cfg.Datasets {
		binding, _ := s.resolveTable(rq.tenant, dataset.TableID)
		datasets[dataset.DatasetID] = effectDatasetName(dataset, binding.Table.Name, index)
		fields[dataset.DatasetID] = datasetFieldCandidates(cfg, dataset.DatasetID, binding.Table)
	}
	var optimizationErr error
	if s.piAgent == nil {
		optimizationErr = issue(503, "PI_NOT_CONFIGURED", "当前环境尚未启用规则优化服务", "")
	} else {
		optimizationErr = s.piAgent.run(ctx, "optimize",
			body{"scene": cfg.Name, "datasets": datasets, "datasetIds": cfg.RuleDatasetIDs(),
				"datasetFields": fields, "drafts": sent}, &result, func() error {
				if !result.ResolveDatasetScopes(cfg.RuleDatasetIDs(), sent.Logic, sent.Style) {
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
	result.DraftFingerprint = drafts.fingerprint()
	return result, 200, nil
}

func (s *Server) previewSceneRules(rq *request, kind string, scene *object, cfg engine.Config, input ruleAgentInput) (any, int, error) {
	datasetID := input.DatasetID
	if datasetID == "" && len(cfg.Datasets) > 0 {
		datasetID = cfg.Datasets[0].DatasetID
	}
	scopeID := rulePreviewScope(cfg, datasetID)
	var rule body
	if input.Optimization != nil {
		if !currentRuleOptimization(*input.Optimization, input.Drafts.Logic, input.Drafts.Style) {
			return nil, 0, invalid("润色结果对应的草稿已变化，请刷新预览", "/optimization")
		}
		if input.Optimization.HasConflictForDataset(scopeID, input.Drafts.Logic, input.Drafts.Style) {
			return nil, 0, invalid("请先处理适用于该数据集的冲突", "/optimization")
		}
		rule = effectRule(*input.Optimization, scopeID)
	} else {
		input.SampleOnly = true
	}
	cfg.AgentLogicRules, cfg.AgentStyleRules, cfg.RuleOptimization = input.Drafts.Logic, input.Drafts.Style, input.Optimization
	sample, err := s.collectEffectSample(rq, cfg, datasetID, rulePreviewSampleSize)
	if err != nil {
		return nil, 0, err
	}
	plan, compileErr := compileDatasetPlan(cfg, datasetID, sample.Columns, sample.table, sample.budget)
	if compileErr == nil && plan != nil {
		if err := sample.applyPlan(plan); err != nil {
			return nil, 0, err
		}
		if len(plan.Steps) > 0 || len(plan.Sort) > 0 || (plan.Budget != nil && (plan.Budget.GapColors || len(plan.Budget.Views) > 0)) {
			input.SampleOnly = false
		}
	} else if compileErr != nil && sample.budget != nil {
		// A generic budget sum cannot verify an instruction that did not compile.
		input.SampleOnly = true
	}
	design := rulePreviewAnalysis(cfg, scene.Config)
	cacheScope := fingerprint([]string{"draft", kind, scene.Code, strconv.Itoa(scene.DraftRevision)})
	result, err := s.renderDatasetEffect(rq, sample, cfg.Name, design, rule, cacheScope, input.SampleOnly, func() error {
		return s.recheckAgentScene(rq, kind, scene)
	})
	if err != nil {
		return nil, 0, err
	}
	if result.Fallback != nil {
		return result, 200, nil
	}
	// Say which rules did not take effect. Without this the answer silently shows
	// unprocessed data and looks like the configuration lost data.
	if plan != nil && len(plan.Gaps) > 0 {
		if result.Preview == nil {
			result.Preview = &ruleAgentPreview{Title: cfg.Name}
		}
		result.Preview.Notes = append(planGapNotes(plan.Gaps), result.Preview.Notes...)
	}
	key := sceneEffectCardKey{tenant: rq.tenant.ID, scene: scene.Code, dataset: datasetID,
		config: planCardConfig(effectCardConfig(cfg, design), plan), scope: sample.scope}
	if err := s.saveDraftEffectCard(rq, kind, scene, key, sample, result.ruleEffectCard); err != nil {
		return nil, 0, err
	}
	return result, 200, nil
}
