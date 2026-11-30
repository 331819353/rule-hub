package platform

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"rulehub/internal/engine"
)

type assistantPage struct {
	Kind         string `json:"kind"`
	Mode         string `json:"mode"`
	ResourceCode string `json:"resourceCode"`
	SourceID     string `json:"sourceId"`
	Tab          string `json:"tab"`
	Version      *int   `json:"version"`
}

type assistantContext struct {
	ID, Tenant, User, Session string
	PageInstanceID            string
	Page                      assistantPage
	DraftRevision             *int
	ExpiresAt                 time.Time
	RunID                     string
	Proposal                  *assistantProposal
}

type localAssistant struct {
	mu       sync.Mutex
	contexts map[string]*assistantContext
}

type assistantForm struct {
	Revision int             `json:"formRevision"`
	Config   json.RawMessage `json:"config"`
}

type assistantProposal struct {
	ID, BaseForm string
	FormRevision int
	Config       json.RawMessage
	Changes      []body
	Operations   []assistantOperation
	CanPreview   bool
}

type assistantOperation struct {
	Type      string            `json:"type"`
	RuleID    string            `json:"ruleId"`
	Condition *engine.Condition `json:"condition,omitempty"`
	Action    *engine.Action    `json:"action,omitempty"`
}

type assistantEvent struct {
	Kind string
	Data body
}
type assistantEvents []assistantEvent

func writeAssistantEvents(w http.ResponseWriter, events assistantEvents) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	controller := http.NewResponseController(w)
	for _, event := range events {
		encoded, err := json.Marshal(event.Data)
		if err != nil {
			return
		}
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event.Kind, encoded); err != nil {
			return
		}
		_ = controller.Flush()
	}
}

func assistantResourceKind(kind string) string {
	switch kind {
	case "scene":
		return "scenes"
	case "ruleConfiguration":
		return ruleConfigurations
	case "topic":
		return "topics"
	case "ruleService":
		return "rule-services"
	case "dataService":
		return "data-services"
	case "conclusionService":
		return "conclusion-services"
	default:
		return ""
	}
}

func (s *Server) assistantAccess(rq *request, context *assistantContext) (bool, error) {
	page := context.Page
	kind := assistantResourceKind(page.Kind)
	if kind == "" {
		if !includes([]string{"dataSource", "source", "version", "tenant", "user", "workspace"}, page.Kind) {
			return false, invalid("请选择有效的助手页面", "/page/kind")
		}
		if page.Kind == "dataSource" && page.SourceID != "" {
			source, ok := s.sourceRegistration(rq.tenant, page.SourceID)
			if !ok || !s.sourceVisible(rq, source) {
				return false, missing()
			}
		}
		return false, nil
	}
	if isService(kind) && !rq.admin() {
		return false, denied()
	}
	if page.Mode == "list" {
		return false, nil
	}
	if page.Mode == "create" {
		return kind == "scenes", nil
	}
	obj := rq.tenant.Resources[kind][page.ResourceCode]
	access := rq.objectAccess(obj)
	if kind == ruleConfigurations && obj != nil {
		access = ruleConfigurationAccess(rq, obj.Code)
	}
	if access == "" {
		return false, missing()
	}
	if context.DraftRevision != nil {
		if err := checkRevision(obj, *context.DraftRevision); err != nil {
			return false, err
		}
	}
	return page.Mode == "edit" && page.Tab != "versions" && page.Version == nil && kind == "scenes" &&
		context.DraftRevision != nil && access == "edit" && s.editableConfig(rq, kind, obj.Config), nil
}

func proposalView(context *assistantContext, p *assistantProposal) body {
	return body{"proposalId": p.ID, "formRevision": p.FormRevision, "draftRevision": context.DraftRevision,
		"changes": p.Changes, "operations": p.Operations, "canPreview": p.CanPreview}
}

func (s *Server) assistantRequest(rq *request, parts []string) (any, int, error) {
	if rq.r.Method != http.MethodPost || len(parts) == 0 || parts[0] != "contexts" {
		return nil, 0, missing()
	}
	a := &s.assistant
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.contexts == nil {
		a.contexts = make(map[string]*assistantContext)
	}
	if len(parts) == 1 {
		var input struct {
			PageInstanceID string        `json:"pageInstanceId"`
			Page           assistantPage `json:"page"`
			DraftRevision  *int          `json:"draftRevision"`
		}
		if err := rq.decode(&input); err != nil {
			return nil, 0, err
		}
		if input.PageInstanceID == "" || len(input.PageInstanceID) > 128 ||
			!includes([]string{"list", "create", "view", "edit"}, input.Page.Mode) {
			return nil, 0, invalid("助手页面标识无效", "/page")
		}

		now := time.Now()
		context := &assistantContext{ID: "ctx_" + randomToken(), Tenant: rq.tenant.ID, User: rq.account.user,
			Session: rq.account.csrf, PageInstanceID: input.PageInstanceID, Page: input.Page, DraftRevision: input.DraftRevision, ExpiresAt: now.Add(30 * time.Minute)}
		edit, err := s.assistantAccess(rq, context)
		if err != nil {
			return nil, 0, err
		}
		for key, prior := range a.contexts {
			if prior.ExpiresAt.Before(now) || (prior.Session == context.Session && prior.PageInstanceID == context.PageInstanceID) {
				delete(a.contexts, key)
			}
		}
		a.contexts[context.ID] = context
		caps := []string{"explain"}
		quick := []body{{"label": "解释当前页面", "prompt": "说明此页面的使用方法"}}
		if edit {
			caps = append(caps, "proposeSceneChanges", "previewSceneProposal", "applyProposal")
			quick = append(quick, body{"label": "调整紧急工单规则", "prompt": "把 P1 和 P2 都标为紧急，紧急程度列用红色"})
		}
		return body{"contextId": context.ID, "pageTitle": assistantPageTitle(context.Page), "capabilities": caps, "quickActions": quick}, 201, nil
	}

	context := a.contexts[parts[1]]
	if context == nil || context.Tenant != rq.tenant.ID || context.User != rq.account.user || context.Session != rq.account.csrf {
		return nil, 0, missing()
	}
	if !time.Now().Before(context.ExpiresAt) {
		delete(a.contexts, parts[1])
		return nil, 0, issue(410, "ASSISTANT_CONTEXT_EXPIRED", "助手页面已过期，请重新打开", "")
	}
	edit, err := s.assistantAccess(rq, context)
	if err != nil {
		return nil, 0, err
	}
	switch {
	case len(parts) == 3 && parts[2] == "runs":
		return s.runLocalAssistant(rq, context, edit)
	case len(parts) == 5 && parts[2] == "runs" && parts[4] == "cancel" && parts[3] == context.RunID:
		return body{"runId": context.RunID, "state": "completed"}, 200, nil
	case len(parts) == 5 && parts[2] == "proposals":
		return s.localProposalOperation(rq, context, edit, parts[3], parts[4])
	}
	return nil, 0, missing()
}

func assistantPageTitle(page assistantPage) string {
	name := map[string]string{"scene": "分析单元", "ruleConfiguration": "规则配置", "topic": "分析主题", "dataSource": "数据源", "source": "数据源", "ruleService": "规则服务",
		"dataService": "数据服务", "conclusionService": "结论服务", "version": "版本", "tenant": "租户管理", "user": "成员管理"}[page.Kind]
	if name == "" {
		name = "工作区"
	}
	if page.ResourceCode != "" {
		name += " · " + page.ResourceCode
	}
	return name
}

func assistantExplanation(page assistantPage) string {
	switch page.Kind {
	case "scene":
		return "分析单元维护设计思路和数据范围。保存并发布后，可在规则配置中选择对应版本。"
	case "ruleConfiguration":
		return "绑定已发布的分析单元版本，再填写逻辑规则和样式规则。核对规则润色和效果预览后，可单独发布规则配置。"
	case "topic":
		return "在单元配置中添加已发布的规则配置卡片，拖动调整顺序，再预览主题效果。"
	case "dataSource", "source":
		return "在新增或编辑表单填写数据库连接参数，通过测试连接验证访问。凭据由表单保存。"
	case "ruleService", "dataService", "conclusionService":
		return "先绑定已发布的分析单元或分析主题版本，确认公开字段和参数，再发布并为调用方配置权限。"
	case "version":
		return "版本历史展示发布快照。恢复会生成可编辑的草稿，发布该草稿会产生新版本。"
	default:
		return "可从工作区导航进入数据源、分析单元、分析主题、服务和成员管理。可用操作取决于当前账号权限。"
	}
}

func (s *Server) runLocalAssistant(rq *request, context *assistantContext, edit bool) (any, int, error) {
	var input struct {
		Prompt string         `json:"prompt"`
		Form   *assistantForm `json:"form"`
	}
	if err := rq.decode(&input); err != nil {
		return nil, 0, err
	}
	input.Prompt = strings.TrimSpace(input.Prompt)
	if input.Prompt == "" || len(input.Prompt) > 8000 {
		return nil, 0, invalid("请输入有效的助手问题", "/prompt")
	}
	if input.Form != nil && !edit {
		return nil, 0, denied()
	}
	text := assistantExplanation(context.Page)
	var proposal *assistantProposal
	if edit && input.Form != nil && strings.Contains(strings.ToUpper(input.Prompt), "P2") {
		operations, err := ticketAssistantOperations(input.Form.Config)
		if err != nil {
			return nil, 0, err
		}
		if len(operations) > 0 {
			proposal, err = s.makeLocalProposal(rq, input.Form, operations)
			if err != nil {
				return nil, 0, err
			}
			text = "已为当前工单规则生成建议。你可以核对差异、试跑或应用到表单。"
		} else {
			text = "当前分析单元没有可用于生成工单紧急程度建议的规则。请在逻辑和样式页签核对规则。"
		}
	}

	context.RunID = "run_" + randomToken()
	context.Proposal = proposal
	events := assistantEvents{}
	add := func(kind string, data body) {
		data["requestId"], data["contextId"], data["runId"], data["seq"] = rq.id, context.ID, context.RunID, len(events)+1
		events = append(events, assistantEvent{Kind: kind, Data: data})
	}
	started := body{}
	if input.Form != nil {
		started["formRevision"] = input.Form.Revision
	}
	add("started", started)
	add("text", body{"delta": text})
	if proposal != nil {
		add("proposal", proposalView(context, proposal))
	}
	add("done", body{"state": "completed"})
	return events, 200, nil
}

func ticketAssistantOperations(raw json.RawMessage) ([]assistantOperation, error) {
	cfg, err := engine.DecodeConfig(raw)
	if err != nil {
		return nil, err
	}
	ops := []assistantOperation{}
	for _, rule := range cfg.LogicRules {
		if rule.RuleID == "logic_urgency" && rule.Condition.FieldID != "" {
			ops = append(ops, assistantOperation{Type: "updateLogicRule", RuleID: rule.RuleID,
				Condition: &engine.Condition{FieldID: rule.Condition.FieldID, Operator: "in", Value: []string{"P1", "P2"}}})
		}
	}
	for _, rule := range cfg.StyleRules {
		if rule.RuleID == "style_urgency" {
			action := rule.Action
			action.Style.Highlight = "critical"
			ops = append(ops, assistantOperation{Type: "updateStyleRule", RuleID: rule.RuleID, Action: &action})
		}
	}
	return ops, nil
}

func (s *Server) makeLocalProposal(rq *request, form *assistantForm, ops []assistantOperation) (*assistantProposal, error) {
	if form == nil || form.Revision < 1 || len(ops) == 0 {
		return nil, invalid("建议须包含表单修订和至少一项变更", "/form")
	}
	if !s.editableConfig(rq, "scenes", form.Config) {
		return nil, denied()
	}
	cfg, err := engine.DecodeConfig(form.Config)
	if err != nil {
		return nil, err
	}
	p := &assistantProposal{ID: "proposal_" + randomToken(), FormRevision: form.Revision, BaseForm: fingerprint(cfg), Operations: ops}
	for _, op := range ops {
		rules, label, key := cfg.LogicRules, "逻辑规则", "logicRules"
		switch op.Type {
		case "updateLogicRule":
		case "updateStyleRule":
			rules, label, key = cfg.StyleRules, "样式规则", "styleRules"
		default:
			return nil, badConfig("/changes", "本地助手仅支持调整现有工单规则")
		}
		index := slices.IndexFunc(rules, func(rule engine.Rule) bool { return rule.RuleID == op.RuleID })
		if index < 0 || (op.Action == nil && op.Condition == nil) {
			return nil, badConfig("/changes", "请指定存在的规则和要调整的字段")
		}
		rule := &rules[index]
		if op.Condition != nil {
			p.Changes = append(p.Changes, body{"path": fmt.Sprintf("/%s/%d/condition", key, index), "label": label + " · " + rule.Name + " · 条件", "before": rule.Condition, "after": op.Condition})
			rule.Condition = *op.Condition
		}
		if op.Action != nil {
			p.Changes = append(p.Changes, body{"path": fmt.Sprintf("/%s/%d/action", key, index), "label": label + " · " + rule.Name + " · 动作", "before": rule.Action, "after": op.Action})
			rule.Action = *op.Action
		}
	}
	cfg.DataScope.BusinessTimeZone = ""
	p.Config, err = json.Marshal(cfg)
	if err != nil {
		return nil, err
	}
	if err := s.validate(rq, "scenes", p.Config); err != nil {
		return nil, err
	}
	p.CanPreview = true
	return p, nil
}

func (s *Server) localProposalOperation(rq *request, ctx *assistantContext, edit bool, id, operation string) (any, int, error) {
	where := ctx.Proposal
	if where == nil || id != where.ID {
		return nil, 0, missing()
	}
	if !edit {
		return nil, 0, denied()
	}
	var input struct {
		Form    *assistantForm       `json:"form"`
		Changes []assistantOperation `json:"changes"`
		Params  map[string]any       `json:"params"`
		Limit   *int                 `json:"limit"`
	}
	if err := rq.decode(&input); err != nil {
		return nil, 0, err
	}
	if input.Form == nil || input.Form.Revision != where.FormRevision {
		return nil, 0, issue(409, "ASSISTANT_PROPOSAL_STALE", "表单已变更，请重新生成建议", "/form")
	}
	cfg, err := engine.DecodeConfig(input.Form.Config)
	if err != nil || fingerprint(cfg) != where.BaseForm {
		return nil, 0, issue(409, "ASSISTANT_PROPOSAL_STALE", "表单已变更，请重新生成建议", "/form")
	}
	if !s.editableConfig(rq, "scenes", where.Config) {
		return nil, 0, denied()
	}
	if err := s.validate(rq, "scenes", where.Config); err != nil {
		return nil, 0, err
	}
	switch operation {
	case "revise":
		next, err := s.makeLocalProposal(rq, input.Form, input.Changes)
		if err != nil {
			return nil, 0, err
		}
		ctx.Proposal = next
		return proposalView(ctx, next), 200, nil
	case "apply":
		return body{"proposalId": where.ID, "formRevision": where.FormRevision, "config": where.Config, "changes": where.Changes}, 200, nil
	case "preview":
		limit := 100
		if input.Limit != nil {
			limit = *input.Limit
		}
		if limit < 1 || limit > 100 || input.Params == nil {
			return nil, 0, invalid("须提供有效的参数对象和样本上限", "/params")
		}
		result, err := s.execute(rq, where.Config, rq.userDataGrants(), input.Params, engine.Options{Limit: limit})
		if err != nil {
			return nil, 0, err
		}
		rq.audit("assistant.preview", ctx.Page.ResourceCode)
		return body{"proposalId": where.ID, "preview": previewResult{Result: result, Source: body{"unsaved": true}, QueriedAt: time.Now().UTC(), SampleLimit: limit}}, 200, nil
	}
	return nil, 0, missing()
}
