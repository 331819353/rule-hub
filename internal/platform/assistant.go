package platform

import (
	"context"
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

func (s *Server) assistantRequest(rq *request, parts []string) (any, int, error) {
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

func (s *Server) explainAssistantPage(rq *request, item *assistantContext) (any, int, error) {
	var input struct {
		Prompt string `json:"prompt"`
	}
	if err := rq.decode(&input); err != nil {
		return nil, 0, err
	}
	input.Prompt = strings.TrimSpace(input.Prompt)
	if input.Prompt == "" || len(input.Prompt) > 8000 {
		return nil, 0, invalid("请输入有效的问题", "/prompt")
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
	var selected []string
	mode := "page"
	switch input.Prompt {
	case "当前发布版本和草稿修订是什么？":
		selected = []string{"status"}
	case "下一步如何操作？":
		selected = []string{"next"}
	case "当前配置包含哪些内容？":
		for _, f := range facts {
			if f.ID != "status" && f.ID != "next" {
				selected = append(selected, f.ID)
			}
		}
	default:
		mode = "fallback"
		if s.piAgent != nil {
			ctx, cancel := context.WithTimeout(s.withPiSession(rq.r.Context(), "page-help", item.Session, item.ID), 18*time.Second)
			var answer struct {
				IDs []string `json:"ids"`
			}
			err := s.piAgent.run(ctx, "page-help", body{"question": input.Prompt, "facts": facts}, &answer)
			cancel()
			if err == nil && len(answer.IDs) <= len(facts) {
				valid := true
				for i, id := range answer.IDs {
					if all[id] == "" || slices.Contains(answer.IDs[:i], id) {
						valid = false
						break
					}
				}
				if valid {
					selected = answer.IDs
					mode = "model"
				}
			}
		}
	}
	message := ""
	if len(selected) == 0 {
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
		message += all[id]
	}
	if err := s.reloadPreviewAccess(rq); err != nil {
		return nil, 0, err
	}
	current, err := s.assistantPageFacts(rq, item.Page, item.DraftRevision)
	if err != nil {
		return nil, 0, err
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
	for _, event := range []assistantEvent{{"started", body{}}, {"text", body{"delta": message, "source": mode}}, {"done", body{"state": "completed"}}} {
		event.Data["requestId"], event.Data["contextId"], event.Data["runId"], event.Data["seq"] = rq.id, item.ID, runID, len(events)+1
		events = append(events, event)
	}
	return events, 200, nil
}
