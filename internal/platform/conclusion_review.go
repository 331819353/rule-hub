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
	// disputed 是 Remaining 对应的文字位置，供主题综合删去无依据的内容（见 topic_recovery.go）。
	disputed []disputedText
}

const (
	claimsPassed     = "passed"     // 全部成立，或修正后成立
	claimsUnverified = "unverified" // 仍有不成立的用语
	claimsIncomplete = "incomplete" // 未能核对完
)

// conclusionReviewer 复核一份结论。data 提供数据与数字台账，recheck 核对数字、单位与趋势并返回仍须修改的说明。
type conclusionReviewer struct {
	s      *Server
	meta   mcpSessionMeta
	title  string
	data   *ruleConfigMCPHandler
	owners map[string]string
	notes  []string
	// stated 是材料之外作者写明的文字，如各单元的规则与设计思路。
	stated []string
	// computed 是规则步骤算出的文案，原样写入结论的句子不再另选范围重排；scopes 是规则对点名的限定。
	computed *computedWording
	scopes   []nameScope
	recheck  func(*topicConclusionReport) string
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
	// 只转发复核任务真正发生的读取、修订及提交信号，避免子任务改变主流程的阶段顺序。
	var activity func(piActivity) error
	if domain == mcpRevisionDomain {
		activity = func(e piActivity) error {
			msg := map[string]string{"read": "正在读取待修订段落的依据。", "analyze": "正在核算修订所需的数字。", "write": "正在修改有出入的文字。", "submit": "已收到修改，正在重新核对。"}[e.Step]
			if msg == "" {
				return nil
			}
			if count := writtenCount.FindString(e.Message); count != "" && e.Step == "write" {
				msg = "正在修改有出入的文字，" + count + "。"
			}
			return rulePreviewStep(ctx, e.Stage, "verifyText", msg)
		}
	}
	err := agent.runSkillWithActivity(ctx, unifiedAgentRequest{
		accepted: done,
		Skill:    domain, MCPURL: v.s.mcpEndpointURL(domain), ExecutionToken: token, Task: &unifiedAgentTask{Title: v.title, Mode: cmp.Or(v.meta.Mode, "preview")},
	}, &returned, activity, func() error {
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
	texts := v.computed.unsettled(findClaimTexts(report, only))
	for i := range texts {
		texts[i].RuleScope = claimScopeNote(texts[i].Text, v.scopes)
	}
	if len(texts) > reviewMaxTexts {
		result.Note = fmt.Sprintf("含比较用语的文字有 %d 段，只核对了前 %d 段", len(texts), reviewMaxTexts)
		texts = texts[:reviewMaxTexts]
	}
	// 首次出现疑点就开始独立复查，不等本批确认完。两道确认都保留，只是同时进行；疑点随后消除时取消。
	early := &earlyChecks{}
	defer early.cancel()
	checked, skipped, wrong, complete := v.runClaims(ctx, texts, func(doubts []falseClaim) {
		early.start(ctx, disputedTexts(texts, doubts), func(ctx context.Context, texts []claimText) ([]falseClaim, bool) {
			_, _, second, finished := v.runClaims(ctx, texts, nil)
			return second, finished
		})
	})
	if len(wrong) > 0 {
		// 对应错数据会把正确的句子判错，改错比漏改更糟。由看不到上次结果的智能体重新对应一遍，两次都不成立才算错误。
		_ = rulePreviewStep(ctx, "executing", "verifyText", fmt.Sprintf("初次核对发现 %d 处疑点，正在独立复查。", len(wrong)))
		second, finished := early.collect(wrong)
		if rest := early.uncovered(disputedTexts(texts, wrong)); len(rest) > 0 {
			_, _, more, done := v.runClaims(ctx, rest, nil)
			second, finished = append(second, more...), finished && done
		}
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

// earlyChecks 保存提前开始的独立复查。复查的智能体看不到首次结果，与依次进行时完全相同。
type earlyChecks struct {
	mu   sync.Mutex
	runs []*earlyCheck
}

// earlyCheck 是一组疑点的独立复查；done 关闭后才能读取 wrong 与 finished。
type earlyCheck struct {
	texts    []claimText
	stop     context.CancelFunc
	done     chan struct{}
	wrong    []falseClaim
	finished bool
}

// start 在后台复查一组文字。已在复查的用语不重复安排。
func (e *earlyChecks) start(ctx context.Context, texts []claimText, check func(context.Context, []claimText) ([]falseClaim, bool)) {
	if texts = e.uncovered(texts); len(texts) == 0 {
		return
	}
	ctx, stop := context.WithCancel(ctx)
	run := &earlyCheck{texts: texts, stop: stop, done: make(chan struct{})}
	e.mu.Lock()
	e.runs = append(e.runs, run)
	e.mu.Unlock()
	go func() {
		defer close(run.done)
		run.wrong, run.finished = check(ctx, texts)
	}()
}

// uncovered 返回尚未安排复查的用语。
func (e *earlyChecks) uncovered(texts []claimText) []claimText {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []claimText
	for _, t := range texts {
		t.Phrases = slices.DeleteFunc(slices.Clone(t.Phrases), func(p string) bool {
			return slices.ContainsFunc(e.runs, func(r *earlyCheck) bool {
				return slices.ContainsFunc(r.texts, func(x claimText) bool { return x.path == t.path && slices.Contains(x.Phrases, p) })
			})
		})
		if len(t.Phrases) > 0 {
			out = append(out, t)
		}
	}
	return out
}

// collect 等待与确认后的疑点有关的复查并返回其结果；只涉及已消除疑点的复查不等待。
func (e *earlyChecks) collect(wrong []falseClaim) (second []falseClaim, finished bool) {
	e.mu.Lock()
	runs := slices.Clone(e.runs)
	e.mu.Unlock()
	finished = true
	for _, r := range runs {
		if len(disputedTexts(r.texts, wrong)) == 0 {
			continue
		}
		<-r.done
		second, finished = append(second, r.wrong...), finished && r.finished
	}
	return second, finished
}

// cancel 停止不再需要的复查。
func (e *earlyChecks) cancel() {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, r := range e.runs {
		r.stop()
	}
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
// onDoubt 不为空时是首次核对，出现疑点即通知；为空时是独立复查，与首次核对同时进行，不发布进度以免两组计数混在一起。
func (v *conclusionReviewer) runClaims(ctx context.Context, texts []claimText, onDoubt func([]falseClaim)) (checked, skipped int, wrong []falseClaim, complete bool) {
	batches := splitClaimTexts(texts)
	handlers, errs := make([]*claimCheckHandler, len(batches)), make([]error, len(batches))
	var wg sync.WaitGroup
	var completeMu sync.Mutex
	finishedBatches := 0
	for i, batch := range batches {
		handlers[i] = &claimCheckHandler{data: v.data, texts: batch, owners: v.owners, claims: map[string]conclusionClaim{}, doubted: map[string]bool{}}
		// MCP 工具请求的上下文没有页面流；只通过发起这批工作的原始上下文报告计数，不转发原始问题。
		if handlers[i].onDoubt = onDoubt; onDoubt != nil {
			handlers[i].onReturn = func(attempt, count int) {
				_ = rulePreviewStep(ctx, "executing", "verifyText", fmt.Sprintf("第 %d 组有 %d 处比较需要补充依据，正在第 %d 次复查。", i+1, count, attempt))
			}
		}
		wg.Go(func() {
			errs[i] = v.run(ctx, mcpClaimCheckDomain, handlers[i], claimCheckBudget, handlers[i].finished)
			if len(batches) > 1 && onDoubt != nil {
				completeMu.Lock()
				finishedBatches++
				_ = rulePreviewStep(ctx, "reviewing", "verifyText", fmt.Sprintf("已收回 %d/%d 组核对结果，正在检查覆盖范围。", finishedBatches, len(batches)))
				completeMu.Unlock()
			}
		})
	}
	wg.Wait()
	complete = true
	for i, h := range handlers {
		if errs[i] != nil {
			// 疑点已消除而取消的复查不是故障。
			if ctx.Err() != context.Canceled {
				slog.WarnContext(ctx, "claim check did not finish", "texts", len(batches[i]), "error", errs[i])
			}
			complete = false
			for _, t := range batches[i] {
				skipped += len(t.Phrases)
			}
			continue
		}
		c, s, bad := h.results()
		// 核对智能体会补充词表之外的说法，其中取自规则文案的同样不作为错误。
		bad = slices.DeleteFunc(bad, func(w falseClaim) bool {
			return slices.ContainsFunc(batches[i], func(t claimText) bool { return t.path == w.path && v.computed.coversQuote(t.Text, w.quote) })
		})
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
	// 单元只比较正式加工结果，主题使用上游正式输出。与数字问题合并成同一次局部修订。
	inputs := v.data.job.inputs
	if len(report.ProcessedDatasets) > 0 {
		inputs = summaryInputs(report.ProcessedDatasets)
	}
	stated := append(v.data.job.statedText(), v.stated...)
	// 主题或单元名称由作者填写，其中写明的期间（如「本月经营分析」）可以沿用。
	if slices.ContainsFunc(periodWords, func(w periodWord) bool { return w.claim.MatchString(v.title) }) {
		stated = append(stated, v.title)
	}
	v.computed, v.scopes = newComputedWording(report.ProcessedDatasets, v.data.job.inputs), nameScopes(stated)
	pending = append(slices.Clone(pending), interpretationIssues(report, inputs, stated...)...)
	recheck := func(next *topicConclusionReport) string {
		feedback := v.recheck(next)
		for _, issue := range interpretationIssues(next, inputs, stated...) {
			feedback += "\n" + strings.Join(issue.Problems, "；")
		}
		return strings.TrimSpace(feedback)
	}
	if len(pending) == 0 && len(findClaimTexts(report, nil)) == 0 {
		return report
	}
	started := time.Now()
	_ = rulePreviewStep(ctx, "executing", "verifyText", "正在核对结论中的比较与名次。")
	ctx, cancel := context.WithTimeout(ctx, reviewBudget)
	defer cancel()
	result := &claimCheckReport{Status: claimsPassed}
	fixed := map[string]bool{}
	unresolved := false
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
		_ = rulePreviewStep(ctx, "executing", "revise", fmt.Sprintf("发现 %d 处表述与数据不符，正在修正。", len(issues)))
		h := &conclusionRevisionHandler{data: v.data, report: report, issues: issues, notes: v.notes, recheck: recheck}
		if err := v.run(ctx, mcpRevisionDomain, h, revisionBudget, func() bool { return h.accepted() != nil }); err != nil {
			slog.WarnContext(ctx, "conclusion revision did not finish", "issues", len(issues), "error", err)
			result.Note = "部分表述未能修正"
			break
		}
		report = h.accepted()
		if h.unresolved {
			// 不再继续修订，由下面删去仍有问题的句子；删句后仍不通过才算未解决。
			unresolved = true
			pending, wrong = interpretationIssues(report, inputs, stated...), nil
			break
		}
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
			// 重核仍可能漏答或中断，必须保留实际核对次数和未完成状态。
			_ = rulePreviewStep(ctx, "executing", "verifyText", "正在核对修订后的结论。")
			wrong = v.checkClaims(ctx, report, edited, result)
		}
	}
	// 多次修订仍不成立的判断直接删去所在句子：错误的判断不能交付，也不应因一句话放弃整份已核对的分析。
	if len(pending)+len(wrong) > 0 || unresolved {
		cleaned := report.clone()
		// 删句后的稿子未被采用时，原稿中的问题仍在，须按删句前的位置记录。
		before := disputedTextsOf(pending, wrong)
		pending, wrong = cleaned.dropDisputed(pending, wrong, inputs, stated...)
		passed := recheck(cleaned) == ""
		if !passed && cleaned.dropFaultySentences() {
			passed = recheck(cleaned) == ""
		}
		if unresolved && !passed {
			result.Note = "修订后的结论仍未通过核对"
			result.Remaining = append(result.Remaining, result.Note)
		}
		if passed {
			report = cleaned
			result.Found = append(result.Found, "已删去多次修订后仍与数据不符的句子")
			before = disputedTextsOf(pending, wrong)
		}
		result.disputed = before
	}
	// 预算耗尽或修订失败时，保留原数字、单位或趋势问题供作者查看。
	for _, p := range pending {
		result.Remaining = append(result.Remaining, p.Problems...)
	}
	for _, w := range wrong {
		delete(fixed, w.path)
		result.Remaining = append(result.Remaining, fmt.Sprintf("「%s」：%s", w.quote, w.fact))
	}
	result.Corrected, result.Millis = len(fixed), time.Since(started).Milliseconds()
	switch {
	case len(result.Remaining) > 0:
		result.Status = claimsUnverified
		// 统一由 unverifiedReasons 处理，主题综合也须检查未解决的错误。
	case result.Note != "":
		result.Status = claimsIncomplete
		report.Unverified = append(report.Unverified, result.Note)
	case result.Skipped > 0:
		result.Status = claimsIncomplete
	}
	report.ClaimCheck = result
	slog.InfoContext(ctx, "conclusion reviewed", "title", v.title, "checked", result.Checked, "skipped", result.Skipped,
		"corrected", result.Corrected, "found", len(result.Found), "remaining", len(result.Remaining), "note", result.Note, "duration_ms", result.Millis)
	return report
}

// yuanProblem 是金额单位写法问题的开头，据此与数字错误区分。
const yuanProblem = "规则要求金额以元为单位"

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
		add(f, fmt.Sprintf("「%s」中的 %s 找不到出处：请改用数据中的数值，派生数字须先计算再引用，无法得出的删去", f.Context, f.Text))
	}
	for _, f := range slices.Concat(check.Misattributed, check.Unclear) {
		add(f, fmt.Sprintf("「%s」中的 %s：%s", f.Context, f.Text, f.Source))
	}
	for _, f := range wording {
		add(f, yuanProblem+"，「"+f.Context+"」使用了万元或亿元：改写为完整的元金额并使用千分位")
	}
	return issues, check.Total-check.Matched <= len(check.Unmatched) && len(issues) <= reviewMaxIssues
}

// reviewUnitConclusion 复核单元预览的结论。修正不得使规则表述与样式的核对结果变差。
func (s *Server) reviewUnitConclusion(ctx context.Context, h *ruleConfigMCPHandler, report *topicConclusionReport) *topicConclusionReport {
	texts := h.job.unitTexts()
	failures := func(r *topicConclusionReport) []string {
		_, failed, _ := checkConclusionStatements(h.logicCardRefs(), h.statementScope(), r)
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
		opt := h.ruleOptimization()
		if problem := conditionalBadgeIssue(next, &opt, h.renderAliases()); problem != "" {
			return problem
		}
		if after := failures(next); len(after) > len(before) {
			return "修改后不再符合规则对表述或样式的要求：" + strings.Join(after, "；")
		}
		feedback := moneyUnitFeedback(next, texts)
		if issue := h.limitedOutputProblem(next); issue != "" {
			feedback += "\n" + issue
		}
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
