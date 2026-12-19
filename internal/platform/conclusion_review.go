package platform

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"
)

// 结论交付前的复核编排。调用哪个智能体由平台按检查结果决定，不再用模型调度：
//
//	含比较用语            → claim-check 写成可计算的声明，平台计算真假；不成立时再由另一次核对确认
//	数字、单位、趋势或比较有错 → conclusion-revision 只修改有问题的文字，改后全部重新核对
//	没有上述信号          → 直接交付，不增加模型调用
//
// 复核有总时限与次数上限。未完成时照常交付原结论并注明，不因复核丢失结论。

const (
	reviewBudget    = 130 * time.Second // 一份结论的复核总时限
	reviewMinBudget = 15 * time.Second  // 剩余时间不足时不再启动新的智能体
	reviewMaxFixes  = 2                 // 修正次数
	reviewMaxIssues = 12                // 一次交给修正智能体的文字数；更多时由原智能体重写
	reviewMaxTexts  = 40                // 一份结论最多核对的文字段数
	claimBatchSize  = 8                 // 每批核对的用语数，各批并行以缩短等待
	claimBatches    = 4                 // 并行批数上限
)

// claimCheckReport 是比较用语核对的结果，随结论保存供页面查看，不随对外接口返回。
type claimCheckReport struct {
	Status string `json:"status"`
	// Checked 是平台计算过的用语数，Skipped 是无法用本次数据核对的用语数。
	Checked int `json:"checked"`
	Skipped int `json:"skipped,omitempty"`
	// Found 是交付前发现不成立的用语与数据依据，供作者查看修正了什么。
	Found []string `json:"found,omitempty"`
	// Corrected 是修正过的文字数，Remaining 是修正后仍不成立的用语。
	Corrected int      `json:"corrected,omitempty"`
	Remaining []string `json:"remaining,omitempty"`
	Note      string   `json:"note,omitempty"`
	Millis    int64    `json:"millis"`
}

const (
	claimsPassed     = "passed"     // 全部成立，或修正后成立
	claimsUnverified = "unverified" // 仍有不成立的用语
	claimsIncomplete = "incomplete" // 未能核对完
)

// conclusionReviewer 复核一份结论。data 提供数据与数字台账，recheck 核对数字、单位与趋势并返回仍须修改的说明。
type conclusionReviewer struct {
	s       *Server
	meta    mcpSessionMeta
	title   string
	data    *ruleConfigMCPHandler
	owners  map[string]string
	notes   []string
	recheck func(*topicConclusionReport) string
}

// run 执行一次复核技能。done 为真时，即使运行随后中断也采用已接受的提交。
func (v *conclusionReviewer) run(ctx context.Context, domain string, handler mcpHandler, budget time.Duration, done func() bool) error {
	agent := v.s.skillAgent()
	if agent == nil {
		return issue(503, "PI_NOT_CONFIGURED", "当前环境尚未启用结论复核智能体", "")
	}
	token, cleanup := v.s.mcp.register(domain, v.meta, handler, 2*budget)
	defer cleanup()
	ctx, cancel := context.WithTimeout(withoutConclusionRelay(ctx), budget)
	defer cancel()
	ctx = context.WithValue(ctx, piBudgetKey{}, budget)
	ctx = context.WithValue(ctx, piBudgetAllowanceKey{}, time.Duration(0))
	var returned json.RawMessage
	err := agent.runSkillWithActivity(ctx, unifiedAgentRequest{
		Skill: domain, MCPURL: v.s.mcpEndpointURL(domain), ExecutionToken: token, Task: &unifiedAgentTask{Title: v.title, Mode: cmp.Or(v.meta.Mode, "preview")},
	}, &returned, nil, func() error {
		if !done() {
			return invalidPiOutput()
		}
		return nil
	})
	if done() {
		return nil
	}
	if err == nil {
		err = invalidPiOutput()
	}
	return err
}

// splitClaimTexts 按用语数把文字分批，同一段文字不拆开。
func splitClaimTexts(texts []claimText) [][]claimText {
	total := 0
	for _, t := range texts {
		total += len(t.Phrases)
	}
	batches := min(claimBatches, (total+claimBatchSize-1)/claimBatchSize, len(texts))
	if batches == 0 {
		return nil
	}
	out, sizes := make([][]claimText, batches), make([]int, batches)
	for _, t := range texts {
		// 每段放入当前最小的一批，使各批完成时间接近。
		at := slices.Index(sizes, slices.Min(sizes))
		out[at], sizes[at] = append(out[at], t), sizes[at]+len(t.Phrases)
	}
	return out
}

// checkClaims 并行核对比较用语，返回不成立的用语。某一批失败不影响其他批的结果。
func (v *conclusionReviewer) checkClaims(ctx context.Context, report *topicConclusionReport, only map[string]bool, result *claimCheckReport) []falseClaim {
	texts := findClaimTexts(report, only)
	if len(texts) > reviewMaxTexts {
		result.Note = fmt.Sprintf("含比较用语的文字有 %d 段，只核对了前 %d 段", len(texts), reviewMaxTexts)
		texts = texts[:reviewMaxTexts]
	}
	checked, skipped, wrong, complete := v.runClaims(ctx, texts)
	if len(wrong) > 0 {
		// 对应错数据会把正确的句子判错，改错比漏改更糟。由看不到上次结果的智能体重新对应一遍，两次都不成立才算错误。
		_, _, second, finished := v.runClaims(ctx, disputedTexts(texts, wrong))
		confirmed := confirmedClaims(wrong, second)
		checked, skipped, complete = checked-len(wrong)+len(confirmed), skipped+len(wrong)-len(confirmed), complete && finished
		slog.InfoContext(ctx, "claims confirmed", "title", v.title, "doubted", len(wrong), "confirmed", len(confirmed))
		wrong = confirmed
	}
	if !complete {
		result.Note = "部分比较用语未能核对"
	}
	result.Checked, result.Skipped = result.Checked+checked, result.Skipped+skipped
	return wrong
}

// disputedTexts 取出含不成立用语的文字，只留下涉及的用语，交给第二次核对。
func disputedTexts(texts []claimText, wrong []falseClaim) []claimText {
	var out []claimText
	for _, t := range texts {
		phrases := slices.DeleteFunc(slices.Clone(t.Phrases), func(p string) bool {
			return !slices.ContainsFunc(wrong, func(w falseClaim) bool { return w.path == t.path && strings.Contains(w.quote, p) })
		})
		if len(phrases) > 0 {
			t.Phrases = phrases
			out = append(out, t)
		}
	}
	return out
}

// confirmedClaims 保留第二次核对也不成立的用语：同一段文字中含相同的比较用语。
func confirmedClaims(wrong, second []falseClaim) []falseClaim {
	return slices.DeleteFunc(slices.Clone(wrong), func(w falseClaim) bool {
		return !slices.ContainsFunc(second, func(x falseClaim) bool {
			return x.path == w.path && slices.ContainsFunc(claimPhrase.FindAllString(x.quote, -1), func(p string) bool { return strings.Contains(w.quote, p) })
		})
	})
}

// runClaims 分批并行核对一组文字。complete 为假表示有批次未完成，其余批次的结果照常使用。
func (v *conclusionReviewer) runClaims(ctx context.Context, texts []claimText) (checked, skipped int, wrong []falseClaim, complete bool) {
	batches := splitClaimTexts(texts)
	handlers, errs := make([]*claimCheckHandler, len(batches)), make([]error, len(batches))
	var wg sync.WaitGroup
	for i, batch := range batches {
		handlers[i] = &claimCheckHandler{data: v.data, texts: batch, owners: v.owners, claims: map[string]conclusionClaim{}, doubted: map[string]bool{}}
		wg.Go(func() {
			errs[i] = v.run(ctx, mcpClaimCheckDomain, handlers[i], claimCheckBudget, handlers[i].finished)
		})
	}
	wg.Wait()
	complete = true
	for i, h := range handlers {
		if errs[i] != nil {
			slog.WarnContext(ctx, "claim check did not finish", "texts", len(batches[i]), "error", errs[i])
			complete = false
			continue
		}
		c, s, bad := h.results()
		checked, skipped, wrong = checked+c, skipped+s, append(wrong, bad...)
	}
	return checked, skipped, wrong, complete
}

// mergeIssues 把同一段文字的问题合并，按在结论中的先后排列。
func mergeIssues(report *topicConclusionReport, pending []conclusionIssue, wrong []falseClaim) []conclusionIssue {
	problems := map[string][]string{}
	for _, p := range pending {
		problems[p.Path] = append(problems[p.Path], p.Problems...)
	}
	for _, w := range wrong {
		problems[w.path] = append(problems[w.path], fmt.Sprintf("「%s」不成立。数据：%s", w.quote, w.fact))
	}
	var out []conclusionIssue
	for _, pt := range conclusionTexts(report) {
		if list := problems[pt[0]]; len(list) > 0 {
			out = append(out, conclusionIssue{Path: pt[0], Problems: list, Claims: !slices.ContainsFunc(pending, func(p conclusionIssue) bool { return p.Path == pt[0] })})
		}
	}
	return out
}

// review 核对并按需修正结论。pending 是平台已发现的数字、单位或趋势问题。
func (v *conclusionReviewer) review(ctx context.Context, report *topicConclusionReport, pending []conclusionIssue) *topicConclusionReport {
	if len(pending) == 0 && len(findClaimTexts(report, nil)) == 0 {
		return report
	}
	started := time.Now()
	_ = rulePreviewStep(ctx, "executing", "check", "正在核对结论中的比较与名次。")
	ctx, cancel := context.WithTimeout(ctx, reviewBudget)
	defer cancel()
	result := &claimCheckReport{Status: claimsPassed}
	fixed := map[string]bool{}
	wrong := v.checkClaims(ctx, report, nil, result)
	for _, p := range pending {
		result.Found = append(result.Found, p.Problems...)
	}
	for _, w := range wrong {
		result.Found = append(result.Found, fmt.Sprintf("「%s」：%s", w.quote, w.fact))
	}
	for fixes := 0; len(pending)+len(wrong) > 0 && fixes < reviewMaxFixes; fixes++ {
		issues := mergeIssues(report, pending, wrong)
		if deadline, ok := ctx.Deadline(); len(issues) == 0 || ok && time.Until(deadline) < reviewMinBudget {
			break
		}
		_ = rulePreviewStep(ctx, "executing", "check", fmt.Sprintf("发现 %d 处表述与数据不符，正在修正。", len(issues)))
		h := &conclusionRevisionHandler{data: v.data, report: report, issues: issues, notes: v.notes, recheck: v.recheck}
		if err := v.run(ctx, mcpRevisionDomain, h, revisionBudget, func() bool { return h.accepted() != nil }); err != nil {
			slog.WarnContext(ctx, "conclusion revision did not finish", "issues", len(issues), "error", err)
			result.Note = "部分表述未能修正"
			break
		}
		report = h.accepted()
		edited := map[string]bool{}
		for _, i := range issues {
			if reason, ok := h.kept[i.Path]; ok {
				// 依据对应错了数据，原文成立：计为未能核对，不算错误。
				slog.InfoContext(ctx, "claim kept", "title", v.title, "problems", len(i.Problems), "reason_runes", len([]rune(reason)))
				result.Found = slices.DeleteFunc(result.Found, func(f string) bool {
					return strings.Contains(strings.Join(i.Problems, "\n"), strings.SplitN(f, "：", 2)[0])
				})
				result.Checked, result.Skipped = result.Checked-1, result.Skipped+1
				continue
			}
			edited[i.Path] = true
		}
		maps.Copy(fixed, edited)
		// 修正后的文字可能出现新的比较，只复核改动过的部分。
		pending, wrong = nil, nil
		if len(edited) > 0 {
			wrong = v.checkClaims(ctx, report, edited, &claimCheckReport{})
		}
	}
	for _, w := range wrong {
		result.Remaining = append(result.Remaining, fmt.Sprintf("「%s」：%s", w.quote, w.fact))
	}
	result.Corrected, result.Millis = len(fixed), time.Since(started).Milliseconds()
	switch {
	case len(result.Remaining) > 0:
		result.Status = claimsUnverified
		report.Unverified = append(report.Unverified, fmt.Sprintf("%d 处比较用语与数据不符", len(result.Remaining)))
	case result.Note != "":
		result.Status = claimsIncomplete
		report.Unverified = append(report.Unverified, result.Note)
	}
	report.ClaimCheck = result
	slog.InfoContext(ctx, "conclusion reviewed", "title", v.title, "checked", result.Checked, "skipped", result.Skipped,
		"corrected", result.Corrected, "found", len(result.Found), "remaining", len(result.Remaining), "note", result.Note, "duration_ms", result.Millis)
	return report
}

// numberIssues 把数字、归属与趋势问题按所在文字整理，交给修正智能体。没有逐条列全时 complete 为假，不适合局部修正。
func numberIssues(check *numberCheckReport, wording []numberFinding) (issues []conclusionIssue, complete bool) {
	add := func(f numberFinding, problem string) {
		for i := range issues {
			if issues[i].Path == f.Path {
				issues[i].Problems = append(issues[i].Problems, problem)
				return
			}
		}
		issues = append(issues, conclusionIssue{Path: f.Path, Problems: []string{problem}})
	}
	for _, f := range check.Unmatched {
		add(f, fmt.Sprintf("「%s」中的 %s 找不到出处：请改用数据中的数值，派生数字先用 compute 计算，无法得出的删去", f.Context, f.Text))
	}
	for _, f := range slices.Concat(check.Misattributed, check.Unclear) {
		add(f, fmt.Sprintf("「%s」中的 %s：%s", f.Context, f.Text, f.Source))
	}
	for _, f := range wording {
		add(f, "规则要求金额以元为单位，「"+f.Context+"」使用了万元或亿元：改写为完整的元金额并使用千分位")
	}
	return issues, check.Total-check.Matched <= len(check.Unmatched) && len(issues) <= reviewMaxIssues
}

// reviewUnitConclusion 复核单元预览的结论。修正不得使规则表述与样式的核对结果变差。
func (s *Server) reviewUnitConclusion(ctx context.Context, h *ruleConfigMCPHandler, report *topicConclusionReport) *topicConclusionReport {
	texts := h.job.unitTexts()
	failures := func(r *topicConclusionReport) []string {
		_, failed, _ := checkConclusionStatements(h.scopedCardRefs(), h.statementScope(), r)
		var out []string
		for _, f := range failed {
			out = append(out, f.Message)
		}
		for _, f := range checkConclusionRenders(r, renderSetsFor(h.ruleOptimization(), ""), h.renderAliases()) {
			out = append(out, f.Message)
		}
		return out
	}
	before := failures(report)
	var notes []string
	if requiresYuan(texts...) {
		notes = append(notes, yuanNotice)
	}
	reviewer := &conclusionReviewer{s: s, meta: h.job.meta, title: h.job.title, data: h, notes: notes, recheck: func(next *topicConclusionReport) string {
		if after := failures(next); len(after) > len(before) {
			return "修改后不再符合规则对表述或样式的要求：" + strings.Join(after, "；")
		}
		feedback := moneyUnitFeedback(next, texts)
		if h.numberMode != numberCheckAudit && h.numberMode != numberCheckEnforce {
			return feedback
		}
		rejections := 0
		if report.NumberCheck != nil {
			rejections = report.NumberCheck.Rejections
		}
		next.NumberCheck = h.checkNumbersAndOwners(next, h.numberMode)
		next.NumberCheck.Rejections = rejections
		if next.NumberCheck.Status == numberCheckUnmatched {
			feedback = strings.TrimSpace(next.NumberCheck.gateFeedback() + "\n" + feedback)
		}
		return feedback
	}}
	return reviewer.review(ctx, report, nil)
}
