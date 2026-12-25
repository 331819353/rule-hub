package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	// mcpRevisionPath / mcpRevisionDomain 是结论修正技能的 MCP 入口与会话域。
	mcpRevisionPath   = "/internal/v1/mcp/conclusion-revision"
	mcpRevisionDomain = "conclusion-revision"
	revisionBudget    = 60 * time.Second
)

// conclusionIssue 是一处须修正的文字：所在路径与全部问题。
type conclusionIssue struct {
	Path     string
	Problems []string
	// Claims 为真表示只有比较用语的问题：依据可能对应错了数据，修正智能体可以说明理由后保留原文。
	Claims bool
}

// conclusionRevisionHandler 只允许改动有问题的文字。提交后重新核对数字、单位与趋势，未通过时退回。
type conclusionRevisionHandler struct {
	data   *ruleConfigMCPHandler
	report *topicConclusionReport
	issues []conclusionIssue
	notes  []string
	// recheck 核对修改后的整份结论，返回须继续修改的说明；空串为通过。
	recheck func(*topicConclusionReport) string

	mu         sync.Mutex
	revised    *topicConclusionReport
	unresolved bool // 最后一次仍有校验错误时，不能标成已修正。
	// kept 是经判断保留原文的路径与理由。
	kept map[string]string
}

// accepted 返回修正后的结论，尚未提交时为 nil。
func (h *conclusionRevisionHandler) accepted() *topicConclusionReport {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.revised
}

// tools 列出修正域的工具。查询与计算沿用结论撰写的工具，结果登记为数字出处。
func (h *conclusionRevisionHandler) tools() []mcpToolDefinition {
	out := []mcpToolDefinition{{
		Name:        "get_revision_task",
		Description: "读取须修正的文字 edits（id、section、text、problems）、整份结论 conclusion（只供理解上下文）、数据集清单 datasets 与写作要求 requirements。",
		InputSchema: body{"type": "object", "properties": body{}, "additionalProperties": false},
	}}
	for _, tool := range h.data.baseTools() {
		if tool.Name == "query_dataset" || tool.Name == "compute" {
			out = append(out, tool)
		}
	}
	return append(out, mcpToolDefinition{
		Name:        "submit_revision",
		Description: "提交全部修正：每个 id 给出修改后的完整文字。只能修改任务列出的文字。",
		InputSchema: body{"type": "object", "properties": body{"edits": body{"type": "array", "items": body{"type": "object", "properties": body{
			"id":   body{"type": "string"},
			"text": body{"type": "string", "description": "修改后的完整文字，保留原有行内 HTML 样式"},
			"keep": body{"type": "string", "description": "仅 canKeep=true 时可用：问题依据没有对应原文、原文按数据成立时，不填 text，在此写明理由与数据"},
		}, "required": []string{"id"}}}}, "required": []string{"edits"}},
	})
}

// revisionTask 是 get_revision_task 的返回内容。须修正之处在前、数据在后，原因同 claimTask。
type revisionTask struct {
	Edits        []body `json:"edits"`
	Requirements any    `json:"requirements"`
	Parameters   any    `json:"parameters"`
	Conclusion   body   `json:"conclusion"`
	Datasets     []body `json:"datasets"`
}

// call 分派一次工具调用。
func (h *conclusionRevisionHandler) call(_ context.Context, name string, rawArgs json.RawMessage) mcpToolResult {
	switch name {
	case "get_revision_task":
		edits := make([]body, 0, len(h.issues))
		for i, issue := range h.issues {
			edits = append(edits, body{"id": fmt.Sprintf("e%d", i+1), "location": issue.Path, "text": *h.report.textAt(issue.Path), "problems": issue.Problems, "canKeep": issue.Claims})
		}
		task := revisionTask{Edits: edits, Requirements: h.notes, Parameters: h.data.job.params,
			Conclusion: body{"title": h.report.Title, "sections": h.report.Sections}}
		task.Datasets = fitClaimDatasets(claimDatasets(h.data, nil), writingContextRunes-encodedRunes(task))
		return mcpToolOK(task)
	case "query_dataset":
		return h.data.queryDataset(rawArgs)
	case "compute":
		return h.data.compute(rawArgs)
	case "submit_revision":
		return h.submit(rawArgs)
	}
	return mcpToolError(body{"error": "unknown tool: " + name})
}

// submit 把修改套用到结论副本并重新核对。
func (h *conclusionRevisionHandler) submit(rawArgs json.RawMessage) mcpToolResult {
	var input struct {
		Edits []struct{ ID, Text, Keep string } `json:"edits"`
		Final bool                              `json:"platformFinalSubmission"`
	}
	if err := json.Unmarshal(rawArgs, &input); err != nil {
		return mcpToolError(body{"accepted": false, "feedback": "edits 格式错误：" + err.Error()})
	}
	given, reasons, kept := map[string]string{}, map[string]string{}, map[string]string{}
	for _, e := range input.Edits {
		given[e.ID], reasons[e.ID] = e.Text, strings.TrimSpace(e.Keep)
	}
	next := h.report.clone()
	var missing []string
	for i, issue := range h.issues {
		id := fmt.Sprintf("e%d", i+1)
		if issue.Claims && reasons[id] != "" && strings.TrimSpace(given[id]) == "" {
			kept[issue.Path] = reasons[id]
			continue
		}
		text := sanitizeAndClipConclusionText(given[id], 8000)
		if strings.TrimSpace(stripConclusionInlineHTML(text)) == "" {
			missing = append(missing, id)
			continue
		}
		next.replaceText(issue.Path, text)
	}
	if len(missing) > 0 {
		return mcpToolError(body{"accepted": false, "feedback": "缺少这些文字的修改：" + strings.Join(missing, "、") + "。请一次提交全部 edits"})
	}
	feedback := h.recheck(next)
	if feedback != "" && input.Final {
		// 次数用完仍有数字对不上：删去所在的句子，不因一句话放弃整份结论。
		for range reviewMaxIssues {
			if feedback == "" || !next.dropFaultySentences() {
				break
			}
			feedback = h.recheck(next)
		}
	}
	if feedback != "" && !input.Final {
		return mcpToolError(body{"accepted": false, "errors": []string{feedback}, "feedback": feedback + "\n只能修改 edits 中的文字，请重新提交全部 edits。"})
	}
	h.mu.Lock()
	h.revised, h.kept, h.unresolved = next, kept, feedback != ""
	h.mu.Unlock()
	return mcpToolOK(body{"accepted": true, "conclusion": body{"edits": len(h.issues)}})
}

// dropFaultySentences 删去正文中仍有数字问题的句子，返回是否有改动。表格、标题与只有一句的段落不处理，避免留下空白或缺列。
func (report *topicConclusionReport) dropFaultySentences() bool {
	check, changed := report.NumberCheck, false
	if check == nil {
		return false
	}
	for _, f := range slices.Concat(check.Unmatched, check.Misattributed, check.Unclear) {
		text := report.textAt(f.Path)
		if !strings.Contains(f.Path, "/items/") || f.Text == "" {
			continue
		}
		var kept []string
		dropped := false
		for _, sentence := range strings.SplitAfter(*text, "。") {
			if !dropped && strings.Contains(stripConclusionInlineHTML(sentence), f.Text) {
				dropped = true
				continue
			}
			kept = append(kept, sentence)
		}
		// 句子可能落在行内标签中间，重新净化以补齐标签。
		next := sanitizeAndClipConclusionText(strings.Join(kept, ""), 8000)
		if dropped && strings.TrimSpace(stripConclusionInlineHTML(next)) != "" {
			report.replaceText(f.Path, next)
			changed = true
		}
	}
	return changed
}

// dropDisputed 删去正文中仍不成立的判断所在的句子，返回无法以删句解决的问题：位于标题、表格，或删去后整段为空。
func (report *topicConclusionReport) dropDisputed(pending []conclusionIssue, wrong []falseClaim, inputs []conclusionDatasetInput, stated ...string) ([]conclusionIssue, []falseClaim) {
	drop := func(path string, faulty func(sentence string) bool) bool {
		if !strings.Contains(path, "/items/") {
			return false
		}
		var kept []string
		dropped := false
		for _, sentence := range strings.SplitAfter(*report.textAt(path), "。") {
			if faulty(stripConclusionInlineHTML(sentence)) {
				dropped = true
				continue
			}
			kept = append(kept, sentence)
		}
		next := sanitizeAndClipConclusionText(strings.Join(kept, ""), 8000)
		if !dropped || strings.TrimSpace(stripConclusionInlineHTML(next)) == "" {
			return false
		}
		report.replaceText(path, next)
		return true
	}
	var issues []conclusionIssue
	for _, p := range pending {
		// 逐句重新检查，只删去触发问题的那一句。
		if !drop(p.Path, func(sentence string) bool {
			one := &topicConclusionReport{Sections: []topicConclusionBlock{{Heading: "核对", Layout: "bullets", Items: []string{sentence}}}}
			return len(interpretationIssues(one, inputs, stated...)) > 0
		}) {
			issues = append(issues, p)
		}
	}
	var claims []falseClaim
	for _, w := range wrong {
		if !drop(w.path, func(sentence string) bool { return strings.Contains(sentence, w.quote) }) {
			claims = append(claims, w)
		}
	}
	return issues, claims
}

// clone 复制结论的文字部分，修改副本不影响原稿。
func (report *topicConclusionReport) clone() *topicConclusionReport {
	next := *report
	next.Sections = slices.Clone(report.Sections)
	for i := range next.Sections {
		s := &next.Sections[i]
		s.Items = slices.Clone(s.Items)
		s.Rows = slices.Clone(s.Rows)
		for j := range s.Rows {
			s.Rows[j] = slices.Clone(s.Rows[j])
		}
	}
	next.StyledText = nil
	for path, parts := range report.StyledText {
		next.setStyledText(path, slices.Clone(parts))
	}
	return &next
}

// textAt 返回路径所指文字的指针，路径写法与 conclusionTexts 一致；不存在时返回指向空串的指针。
func (report *topicConclusionReport) textAt(path string) *string {
	var i, j, k int
	if path == "/title" {
		return &report.Title
	}
	section := func() *topicConclusionBlock {
		if i >= 0 && i < len(report.Sections) {
			return &report.Sections[i]
		}
		return &topicConclusionBlock{}
	}
	if n, _ := fmt.Sscanf(path, "/sections/%d/rows/%d/%d", &i, &j, &k); n == 3 {
		if s := section(); j < len(s.Rows) && k < len(s.Rows[j]) {
			return &s.Rows[j][k]
		}
	} else if n, _ := fmt.Sscanf(path, "/sections/%d/items/%d", &i, &j); n == 2 {
		if s := section(); j < len(s.Items) {
			return &s.Items[j]
		}
	} else if n, _ := fmt.Sscanf(path, "/sections/%d/columns/%d", &i, &j); n == 2 {
		if s := section(); j < len(s.Columns) {
			return &s.Columns[j]
		}
	} else if strings.HasSuffix(path, "/heading") {
		if n, _ := fmt.Sscanf(path, "/sections/%d/", &i); n == 1 {
			return &section().Heading
		}
	}
	return new(string)
}

// replaceText 替换一处文字；整段带有语气样式时同步更新，否则页面仍会显示旧文字。
func (report *topicConclusionReport) replaceText(path, text string) {
	*report.textAt(path) = text
	if parts := report.StyledText[path]; len(parts) > 0 {
		report.StyledText[path] = []conclusionPart{{Text: text, Tone: parts[0].Tone}}
	}
}
