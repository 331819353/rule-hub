package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	knowledge "rulehub/docs"
	"rulehub/internal/engine"
	"unicode/utf8"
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
}

type localAssistant struct {
	mu       sync.Mutex
	contexts map[string]*assistantContext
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

var assistantResources = map[string]string{"scene": "scenes", "ruleConfiguration": ruleConfigurations, "topic": "topics"}

type pageFact struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

func (s *Server) assistantPageFacts(rq *request, page assistantPage, revision *int) ([]pageFact, error) {
	if page.Kind == "project" && page.ResourceCode == "" && revision == nil {
		return nil, nil
	}
	kind := assistantResources[page.Kind]
	if kind == "" || (page.Mode != "edit" && page.Mode != "view") || page.ResourceCode == "" || page.Version != nil {
		return nil, invalid("请选择已保存的分析单元、规则配置或分析主题", "/page")
	}
	o := rq.tenant.Resources[kind][page.ResourceCode]
	if rq.objectAccess(o) == "" {
		return nil, missing()
	}
	raw := o.Config
	if !s.canViewConfig(rq, kind, raw) {
		return nil, denied()
	}
	if revision != nil {
		if err := checkRevision(o, *revision); err != nil {
			return nil, err
		}
	}
	release := "尚未发布"
	if o.CurrentVersion != nil {
		release = fmt.Sprintf("当前发布版本 v%d", *o.CurrentVersion)
	}
	facts := []pageFact{{"status", fmt.Sprintf("「%s」已保存为草稿修订 %d，%s。", nameOf(raw), o.DraftRevision, release)}}
	switch kind {
	case "topics":
		cfg, err := configDecode[topicConfig](raw)
		if err != nil {
			return nil, err
		}
		names := make([]string, 0, len(cfg.Sections))
		for _, section := range cfg.Sections {
			names = append(names, section.Title)
		}
		facts = append(facts, pageFact{"configuration", fmt.Sprintf("主题草稿有 %d 个章节%s。", len(names), factNames(names))})
		enabled := []string{}
		if settings := cfg.Outputs; settings != nil {
			if settings.Rules {
				enabled = append(enabled, "规则")
			}
			if settings.Data {
				enabled = append(enabled, "数据")
			}
			if settings.Conclusions {
				enabled = append(enabled, "结论")
			}
		}
		refs := []string{}
		for _, sec := range cfg.Sections {
			ref := sec.reference()
			if !rq.canAccessReference(ref) {
				refs = append(refs, sec.Title+"：引用不可访问")
				continue
			}
			v := ref.storedSnapshot(rq.tenant)
			if v == nil || ref.snapshot(rq.tenant) == nil {
				refs = append(refs, sec.Title+"：发布版本不可用")
			} else {
				refs = append(refs, fmt.Sprintf("%s：%s v%d", sec.Title, ref.Code, v.Version))
			}
		}
		facts = append(facts, pageFact{"dependencies", "已保存章节的引用状态" + factNames(refs) + "。"})
		facts = append(facts, pageFact{"outputs", fmt.Sprintf("当前草稿选中了 %d 种对外输出%s。发布主题后，Agent 可按订阅读取。", len(enabled), factNames(enabled))})
		facts = append(facts, pageFact{"next", "在「单元配置」确认各章节引用的规则版本，再在「对外输出」核对需要提供给 Agent 的内容。"})
	default:
		if kind == ruleConfigurations {
			var err error
			raw, err = effectiveRuleConfig(rq.tenant, raw)
			if err != nil {
				return nil, err
			}
		}
		cfg, err := engine.DecodeConfig(raw)
		if err != nil {
			return nil, err
		}
		names := []string{}
		for i, dataset := range sceneDatasets(cfg) {
			binding, ok := s.resolveTable(rq.tenant, dataset.TableID)
			if ok && !binding.Disabled {
				names = append(names, effectDatasetName(dataset, binding.Table.Name, i))
			}
		}
		facts = append(facts, pageFact{"datasets", fmt.Sprintf("当前配置有 %d 个可用数据集%s。", len(names), factNames(names))})
		if kind == ruleConfigurations {
			count := 0
			for _, group := range [][]engine.AgentRule{cfg.AgentLogicRules, cfg.AgentStyleRules} {
				for _, rule := range group {
					if rule.Enabled {
						count++
					}
				}
			}
			facts = append(facts, pageFact{"rules", fmt.Sprintf("规则配置引用分析单元 v%d，当前草稿启用了 %d 条文本规则。", cfg.AnalysisUnitVersion, count)},
				pageFact{"next", "点击「发布版本」后，平台在弹窗中校验已保存的规则，通过后直接发布。异常详情会说明是规则配置还是发布服务需要处理。"})
		} else {
			facts = append(facts, pageFact{"parameters", fmt.Sprintf("当前配置包含 %d 个统一参数绑定，%d 个单表参数绑定。", len(cfg.UnifiedParameterBindings), len(cfg.ParameterBindings))},
				pageFact{"next", "在数据范围中核对字段和筛选条件，预览样本后发布分析单元。规则配置可使用这个版本。"})
		}
	}
	return facts, nil
}

func factNames(names []string) string {
	if len(names) == 0 {
		return ""
	}
	visible := names[:min(len(names), 6)]
	summary := strings.Join(visible, "、")
	if len(names) > len(visible) {
		summary += "等"
	}
	return "（" + summary + "）"
}

var assistantTaskID = regexp.MustCompile(`^at_[a-f0-9]{32}$`)

func (s *Server) assistantRequest(rq *request, parts []string) (any, int, error) {
	if rq.r.Method == http.MethodPost && len(parts) == 1 && parts[0] == "events" {
		var event struct {
			Task    string   `json:"task"`
			Tool    string   `json:"tool"`
			Phase   string   `json:"phase"`
			Fields  []string `json:"fields"`
			Rows    *int     `json:"rows"`
			Limited *bool    `json:"limited"`
		}
		if err := rq.decode(&event); err != nil {
			return nil, 0, err
		}
		if !assistantTaskID.MatchString(event.Task) || !slices.Contains([]string{"scene", "fill", "binding", "sections", "rule", "preview", "repair", "conflict", "logs", "source", "diagnose"}, event.Tool) || !slices.Contains([]string{"proposed", "confirmed", "applied", "verified", "blocked", "cancelled", "undone"}, event.Phase) {
			return nil, 0, invalid("无效的助手操作记录", "/phase")
		}
		var fields []string
		for _, field := range event.Fields {
			if len(event.Fields) > 12 || !slices.Contains([]string{"name", "description", "sections", "datasets", "unifiedParameterBindings", "agentLogicRules", "agentStyleRules", "ruleOptimization", "previewParams"}, field) || slices.Contains(fields, field) {
				return nil, 0, invalid("无效的助手字段记录", "/fields")
			}
			fields = append(fields, field)
		}
		suffix := ""
		if len(fields) > 0 {
			slices.Sort(fields)
			suffix = "." + strings.Join(fields, "+")
		}
		if event.Rows != nil || event.Limited != nil {
			if event.Phase != "verified" || event.Tool != "preview" || event.Rows == nil || event.Limited == nil || *event.Rows < 0 || *event.Rows > 1000000 {
				return nil, 0, invalid("无效的复验记录", "/rows")
			}
			suffix += fmt.Sprintf(".rows-%d.limited-%t", *event.Rows, *event.Limited)
		}
		// Browser-reported draft activity is deliberately distinct from trusted server-side save/publish events.
		_, err := rq.tx.Exec(rq.r.Context(), `INSERT INTO rulehub_audit_events(scope_id,request_id,actor,action,object_code,occurred_at) VALUES($1,$2,$3,$4,$5,now())`, rq.tenant.ID, rq.id, rq.account.user, "assistant.client."+event.Tool+"."+event.Phase+suffix, event.Task)
		if err != nil {
			return nil, 0, err
		}
		return body{"requestId": rq.id}, 201, rq.tx.Commit(rq.r.Context())
	}
	if rq.r.Method != http.MethodPost || len(parts) == 0 || parts[0] != "contexts" {
		return nil, 0, missing()
	}
	cache := &s.assistant
	if len(parts) == 1 {
		var input struct {
			PageInstanceID string        `json:"pageInstanceId"`
			Page           assistantPage `json:"page"`
			DraftRevision  *int          `json:"draftRevision"`
		}
		if err := rq.decode(&input); err != nil {
			return nil, 0, err
		}
		if input.PageInstanceID == "" || len(input.PageInstanceID) > 128 {
			return nil, 0, invalid("助手页面标识无效", "/pageInstanceId")
		}
		if _, err := s.assistantPageFacts(rq, input.Page, input.DraftRevision); err != nil {
			return nil, 0, err
		}
		now := time.Now()
		item := &assistantContext{ID: "ctx_" + randomToken(), Tenant: rq.tenant.ID, User: rq.account.user, Session: rq.account.csrf, PageInstanceID: input.PageInstanceID, Page: input.Page, DraftRevision: input.DraftRevision, ExpiresAt: now.Add(30 * time.Minute)}
		cache.mu.Lock()
		defer cache.mu.Unlock()
		if cache.contexts == nil {
			cache.contexts = map[string]*assistantContext{}
		}
		for id, old := range cache.contexts {
			if !now.Before(old.ExpiresAt) || (old.Session == item.Session && old.PageInstanceID == item.PageInstanceID) {
				delete(cache.contexts, id)
			}
		}
		cache.contexts[item.ID] = item
		if input.Page.Kind == "project" {
			return body{"contextId": item.ID, "pageTitle": "Rule Hub 项目", "quickActions": []body{{"label": "了解配置流程", "prompt": "如何从分析单元建立规则配置和分析主题？"}}}, 201, nil
		}
		return body{"contextId": item.ID, "pageTitle": nameOf(rq.tenant.Resources[assistantResources[input.Page.Kind]][input.Page.ResourceCode].Config),
			"capabilities": []string{"explain"}, "quickActions": []body{{"label": "查看发布状态", "prompt": "当前发布版本和草稿修订是什么？"}, {"label": "查看配置", "prompt": "当前配置包含哪些内容？"}, {"label": "查看下一步", "prompt": "下一步如何操作？"}}}, 201, nil
	}
	if len(parts) != 3 || parts[2] != "runs" {
		return nil, 0, missing()
	}
	cache.mu.Lock()
	item := cache.contexts[parts[1]]
	cache.mu.Unlock()
	if item == nil || item.Session != rq.account.csrf || item.User != rq.account.user || item.Tenant != rq.tenant.ID {
		return nil, 0, missing()
	}
	if !time.Now().Before(item.ExpiresAt) {
		return nil, 0, issue(410, "ASSISTANT_CONTEXT_EXPIRED", "助手页面已过期，请重新打开", "")
	}
	return s.explainAssistantPage(rq, item)
}

// Pi may suggest search strings, never object IDs or configurations to apply.
func validTopicHints(prompt string, hints []string) bool {
	if len(hints) > 8 {
		return false
	}
	for i, h := range hints {
		if h == "" || strings.TrimSpace(h) != h || utf8.RuneCountInString(h) > 120 || !strings.Contains(prompt, h) || slices.Contains(hints[:i], h) {
			return false
		}
	}
	return true
}

func (s *Server) explainAssistantPage(rq *request, item *assistantContext) (any, int, error) {
	var input struct {
		Prompt           string `json:"prompt"`
		PreviousQuestion string `json:"previousQuestion"`
		History          []struct {
			Question string `json:"question"`
			Answer   string `json:"answer"`
		} `json:"history"`
		Fill      bool     `json:"fill"`
		TopicPlan bool     `json:"topicPlan"`
		Tools     []string `json:"tools"`
	}
	if err := rq.decode(&input); err != nil {
		return nil, 0, err
	}
	if len(input.History) > 4 {
		return nil, 0, invalid("会话上下文过长", "/history")
	}
	for _, turn := range input.History {
		if len(turn.Question) > 1600 || len(turn.Answer) > 3200 {
			return nil, 0, invalid("会话上下文过长", "/history")
		}
	}
	input.Prompt = strings.TrimSpace(input.Prompt)
	if input.Prompt == "" || len(input.Prompt) > 8000 || utf8.RuneCountInString(input.PreviousQuestion) > 500 {
		return nil, 0, invalid("请输入有效的问题", "/prompt")
	}
	if input.TopicPlan && (input.Fill || !(item.Page.Kind == "topic" && item.Page.Mode == "edit" || item.Page.Kind == "project" && item.Page.Mode == "create")) {
		return nil, 0, invalid("请从可编辑的主题表单规划章节", "/topicPlan")
	}
	facts, err := s.assistantPageFacts(rq, item.Page, item.DraftRevision)
	if err != nil {
		return nil, 0, err
	}
	// Model selection can be slow. Release the read transaction and re-check
	// the session, resource, and facts before returning any page information.
	if err := rq.tx.Commit(rq.r.Context()); err != nil {
		return nil, 0, err
	}
	all := map[string]string{}
	for _, f := range facts {
		all[f.ID] = f.Text
	}
	var proposed map[string]string
	var response string
	var selected []string
	mode := "page"
	var tools []string
	for _, t := range []string{"source", "binding", "sections", "fill", "rule", "preview", "repair"} {
		if !input.Fill && !input.TopicPlan && slices.Contains(input.Tools, t) {
			tools = append(tools, t)
		}
	}
	intent := "ask"
	var hints []string
	switch {
	case input.TopicPlan:
		mode = "fallback"
		response = "未获得可用的章节建议，请手动选择已发布的规则配置。"
		if s.piAgent != nil {
			ctx, cancel := context.WithTimeout(s.withPiSession(rq.r.Context(), "page-help", item.Session, item.ID), 45*time.Second)
			var plan struct {
				Hints []string `json:"unitHints"`
			}
			err := s.piAgent.run(ctx, "page-help", body{"topicPlan": true, "question": input.Prompt, "facts": []pageFact{}}, &plan)
			cancel()
			if err == nil && validTopicHints(input.Prompt, plan.Hints) {
				mode = "model"
				hints = plan.Hints
				response = "请核对章节顺序和固定引用版本。"
				if len(hints) == 0 {
					response = "未识别到明确的单元名称，请手动选择。"
				}
			}
		}
	case !input.Fill && len(facts) > 0 && input.Prompt == "当前发布版本和草稿修订是什么？":
		selected = []string{"status"}
	case !input.Fill && len(facts) > 0 && input.Prompt == "下一步如何操作？":
		selected = []string{"next"}
	case !input.Fill && len(facts) > 0 && input.Prompt == "当前配置包含哪些内容？":
		for _, f := range facts {
			if f.ID != "status" && f.ID != "next" {
				selected = append(selected, f.ID)
			}
		}
	default:
		evidence := append([]pageFact(nil), facts...)
		for _, p := range knowledge.Search(input.Prompt) {
			evidence = append(evidence, pageFact{p.ID, p.Text})
			all[p.ID] = p.Text
		}
		mode = "fallback"
		if s.piAgent != nil {
			ctx, cancel := context.WithTimeout(s.withPiSession(rq.r.Context(), "page-help", item.Session, item.ID), 45*time.Second)
			var answer struct {
				IDs         []string `json:"ids"`
				Answer      string   `json:"answer"`
				Name        string   `json:"name"`
				Description string   `json:"description"`
				Intent      string   `json:"intent"`
			}
			err := s.piAgent.run(ctx, "page-help", body{"project": true, "previousQuestion": input.PreviousQuestion, "history": input.History, "tools": tools, "fill": input.Fill, "question": input.Prompt, "facts": evidence}, &answer)
			cancel()
			if err == nil && len(answer.IDs) <= len(evidence) && utf8.RuneCountInString(answer.Answer) <= 2400 {
				valid := true
				for i, id := range answer.IDs {
					if all[id] == "" || slices.Contains(answer.IDs[:i], id) {
						valid = false
						break
					}
				}
				if valid {
					if slices.Contains(tools, answer.Intent) {
						intent = answer.Intent
					}
					selected = answer.IDs
					if len(selected) > 0 || input.Fill {
						response = answer.Answer
					}
					if input.Fill && utf8.RuneCountInString(answer.Name) <= 120 && utf8.RuneCountInString(answer.Description) <= 1500 {
						proposed = map[string]string{"name": answer.Name, "description": answer.Description}
					}
					mode = "model"
				}
			}
		}
		if mode == "fallback" {
			for _, p := range evidence[:min(3, len(evidence))] {
				selected = append(selected, p.ID)
			}
			response = "Pi 未返回可用结果。以下为本地参考资料，未执行修改。"
		}
	}
	message := response
	if len(selected) == 0 && message == "" {
		message = "目前可从已保存的页面配置核实以下信息。"
		if mode == "model" {
			message = "已保存的页面信息不足以回答这个问题。"
		}
		if mode != "model" {
			for _, f := range facts {
				selected = append(selected, f.ID)
			}
		}
	}
	for _, id := range selected {
		if message != "" {
			message += "\n"
		}
		if strings.HasPrefix(id, "docs/") {
			message += "[" + id + "] "
			if mode == "model" && response != "" {
				continue
			}
		}
		message += all[id]
	}
	if err := s.reloadPreviewAccess(rq); err != nil {
		return nil, 0, err
	}
	current, err := s.assistantPageFacts(rq, item.Page, item.DraftRevision)
	if err != nil {
		return nil, 0, err
	}
	if (input.Fill || input.TopicPlan) && item.Page.Kind != "project" {
		kind := assistantResources[item.Page.Kind]
		o := rq.tenant.Resources[kind][item.Page.ResourceCode]
		if item.Page.Mode != "edit" || rq.objectAccess(o) != "edit" || !s.editableConfig(rq, kind, o.Config) {
			return nil, 0, denied()
		}
	}
	if !slices.Equal(facts, current) {
		return nil, 0, issue(409, "VERSION_CONFLICT", "页面配置已更新，请重新打开助手", "")
	}
	cache := &s.assistant
	cache.mu.Lock()
	stillOpen := cache.contexts[item.ID] == item
	cache.mu.Unlock()
	if !stillOpen || !time.Now().Before(item.ExpiresAt) {
		return nil, 0, issue(410, "ASSISTANT_CONTEXT_EXPIRED", "助手页面已过期，请重新打开", "")
	}
	runID := "run_" + randomToken()
	events := assistantEvents{}
	for _, event := range []assistantEvent{{"started", body{}}, {"text", body{"delta": message, "source": mode, "proposal": proposed, "unitHints": hints, "intent": intent}}, {"done", body{"state": "completed"}}} {
		event.Data["requestId"], event.Data["contextId"], event.Data["runId"], event.Data["seq"] = rq.id, item.ID, runID, len(events)+1
		events = append(events, event)
	}
	return events, 200, nil
}
