package platform

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"rulehub/internal/engine"
)

// 计算完整性由同一份判定贯穿整个编排：核验、提交门禁、自动补做和最终检查都使用 calculationGaps。
// 任何一处放宽，都会让智能体以为已经完成，而整份结论在会话结束后才被丢弃。

const (
	// calculationGateMaxRejects 是缺少计算时退回提交的次数，单独计数，不被表述、章节等其他问题用掉。
	calculationGateMaxRejects = 3
	// calculationRepairMinimum 是启动补做所需的最短剩余时间，不足时直接说明原因。
	calculationRepairMinimum = 60 * time.Second
	// calculationRepairMargin 留给补做之后的结论复核与保存。
	calculationRepairMargin = 30 * time.Second
)

// calculationGap 是一条必须算出、但没有任何有效加工结果实现的计算规则或指标。
type calculationGap struct {
	Ref   string
	Title string
	// Noted 表示润色时已提示该规则可能缺少字段，用于给作者更准确的处理建议。
	Noted bool
}

// calculationGaps 列出没有实现的计算卡片（L1…）与须进入链路的指标（M1…）。豁免理由不算实现；
// 跨数据集的规则只要在承载指标的一个数据集上算出即可。
func calculationGaps(opt *engine.RuleOptimization, report *verificationReport) []calculationGap {
	if opt == nil {
		return nil
	}
	implemented := map[string]bool{}
	if report != nil {
		for _, rule := range report.Rules {
			if len(rule.Implementations) > 0 {
				implemented[rule.RuleRef] = true
			}
		}
	}
	var out []calculationGap
	for i, card := range opt.LogicCards {
		if ref := "L" + strconv.Itoa(i+1); card.Category == engine.CardCalculation && !implemented[ref] {
			noted := slices.ContainsFunc(opt.FieldNotes, func(n engine.RuleFieldNote) bool {
				return missingFieldSignal.MatchString(n.Message) && slices.ContainsFunc(n.SourceRuleIDs, func(id string) bool { return slices.Contains(card.SourceRuleIDs, id) })
			})
			out = append(out, calculationGap{Ref: ref, Title: card.Title, Noted: noted})
		}
	}
	for i, metric := range opt.Metrics {
		if metric.Chained() && !implemented[metricRef(i)] {
			out = append(out, calculationGap{Ref: metricRef(i), Title: metric.Name})
		}
	}
	return out
}

// gapTitles 与 gapRefs 分别给作者和智能体列出缺失项。
func gapTitles(gaps []calculationGap) string {
	names := make([]string, len(gaps))
	for i, g := range gaps {
		names[i] = "「" + g.Title + "」"
	}
	return strings.Join(names, "、")
}

func gapRefs(gaps []calculationGap) string {
	names := make([]string, len(gaps))
	for i, g := range gaps {
		names[i] = g.Ref + "「" + g.Title + "」"
	}
	return strings.Join(names, "、")
}

// stageGaps 返回当前会话负责的缺失项。分组阶段只负责自己的规则，指标由汇总阶段计算；主题综合等非编排任务不要求。
func (h *ruleConfigMCPHandler) stageGaps(report *verificationReport) []calculationGap {
	if !h.job.orchestrating {
		return nil
	}
	gaps := calculationGaps(h.job.optimization, report)
	if h.stage == unitStageGroup {
		gaps = slices.DeleteFunc(gaps, func(g calculationGap) bool { return !h.focus[g.Ref] || !h.wholeRule(g.Ref) })
	}
	return gaps
}

// reportCalculationGaps 把缺失的计算列为首要未通过项。原有的「未实现」说明会建议填写豁免理由，对计算规则无效，由这里替换；
// 排在最前可避免问题较多时被反馈的条数上限略去。
func (h *ruleConfigMCPHandler) reportCalculationGaps(report *verificationReport) {
	gaps := h.stageGaps(report)
	if len(gaps) == 0 {
		return
	}
	datasets := map[string][]string{}
	for _, card := range h.chainCardRefs() {
		datasets[card.ID] = card.Datasets
	}
	missing := map[string]bool{}
	issues := make([]verificationIssue, 0, len(gaps))
	for _, g := range gaps {
		missing[g.Ref] = true
		issues = append(issues, verificationIssue{Code: "RULE_NOT_IMPLEMENTED", RuleRef: g.Ref, Dataset: strings.Join(datasets[g.Ref], ","), Message: fmt.Sprintf(
			"%s「%s」必须算出结果，目前没有有效的加工结果实现它（适用数据集：%s），waivers 对它无效。请用 process_dataset 在承载所需字段的数据集上实现，并在相关步骤的 ruleRef 填 %s。"+
				"规则要求的是判定或文案时，用 derive 把所需指标与判定结果算成字段，文案再依据该字段撰写。若已在其他规则的步骤中一并算出，以相同步骤重新提交，把 ruleRef 写成多个编号（如「L1、%s」），并用 replaces 取代原结果。",
			g.Ref, g.Title, strings.Join(datasets[g.Ref], "、"), g.Ref, g.Ref) + h.wrongStart(g.Ref, datasets[g.Ref])})
	}
	report.Failures = append(issues, slices.DeleteFunc(report.Failures, func(f verificationIssue) bool {
		return f.Code == "RULE_NOT_IMPLEMENTED" && missing[f.RuleRef]
	})...)
	report.Failures = report.Failures[:min(len(report.Failures), verificationMaxIssues)]
	report.Status = verificationFailed
}

// wrongStart 指出已标注该规则、但起始数据集不适用的结果。规则按起始数据集核对，关联进来的数据集不算；
// 不说明原因时，智能体会以为已经实现而反复提交，或改去申请豁免。
func (h *ruleConfigMCPHandler) wrongStart(ref string, datasets []string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var ids []string
	for _, p := range h.processed {
		if p.SupersededBy == "" && p.citesRule(ref) && !slices.Contains(datasets, p.Source) {
			ids = append(ids, p.ID+"（起始数据集 "+p.Source+"）")
		}
	}
	if len(ids) == 0 {
		return ""
	}
	return fmt.Sprintf("%s 已标注 %s，但起始数据集不在适用范围内，不计为实现：请改以 %s 为 dataset 重新加工，其他数据集用 join 的 with 关联。",
		strings.Join(ids, "、"), ref, strings.Join(datasets, " 或 "))
}

// recordWaivers 记录豁免理由，返回无须或不能豁免的编号说明；编号不存在或数据集不适用时返回错误并列出可用取值。上下文会列出不进入加工链路的指标（M…）与样式（S…），
// 对它们申请豁免是多余而不是错误；若因此中断核验，智能体只能逐个试错，看不到真正缺少的规则。
func (h *ruleConfigMCPHandler) recordWaivers(waivers []processingWaiver) (notes []string, problem string) {
	known, listed := map[string][]string{}, map[string]bool{}
	for _, c := range h.chainCardRefs() {
		known[c.ID] = c.Datasets
	}
	opt := h.ruleOptimization()
	for i := range opt.Metrics {
		listed[metricRef(i)] = true
	}
	for i := range opt.StyleCards {
		listed["S"+strconv.Itoa(i+1)] = true
	}
	var missing map[string]bool
	for _, w := range waivers {
		w.RuleRef, w.Reason, w.DatasetID = strings.TrimSpace(w.RuleRef), clipBytes(strings.TrimSpace(w.Reason), 600), strings.TrimSpace(w.DatasetID)
		datasets, ok := known[w.RuleRef]
		switch {
		case !ok && listed[w.RuleRef]:
			notes = append(notes, w.RuleRef+" 不要求加工步骤，无须豁免。")
			continue
		case !ok:
			return nil, fmt.Sprintf("waiver for unknown rule %q：可用编号为 %s", w.RuleRef, strings.Join(slices.Sorted(maps.Keys(known)), "、"))
		case w.DatasetID != "" && !slices.Contains(datasets, w.DatasetID):
			// 规则本来就不适用于这个数据集，核验也不会要求它：忽略这条豁免并说明适用范围，
			// 而不是报错让智能体把同一句话反复重试（处理方案里因此空转过多次）。
			notes = append(notes, fmt.Sprintf("%s 不适用于数据集 %q（适用数据集为 %s），这条豁免无须提交。", w.RuleRef, w.DatasetID, h.datasetLabels(datasets)))
			continue
		case w.Reason == "":
			return nil, fmt.Sprintf("waiver for %s needs a reason", w.RuleRef)
		}
		if missing == nil {
			missing = map[string]bool{}
			report := h.runVerification()
			for _, g := range h.stageGaps(&report) {
				missing[g.Ref] = true
			}
		}
		// 已在某个数据集上算出的规则，可以说明其余数据集为何不需要；一处也没有算出时豁免无效。
		if missing[w.RuleRef] {
			notes = append(notes, w.RuleRef+" 必须算出结果，豁免无效，请按 failures 的说明加工。")
			continue
		}
		h.mu.Lock()
		if h.waivers == nil {
			h.waivers = map[string]processingWaiver{}
		}
		// 按数据集分组时，不指明数据集的理由只对本组有效，不能免除其他分组的加工。
		if w.DatasetID == "" && h.datasets != nil {
			for _, id := range datasets {
				w.DatasetID = id
				h.waivers[waiverKey(w.RuleRef, id)] = w
			}
		} else {
			h.waivers[waiverKey(w.RuleRef, w.DatasetID)] = w
		}
		h.mu.Unlock()
	}
	return notes, ""
}

// logGate 记录门禁结果与未通过的规则编号，便于按请求编号排查。只写编号与代码，不写规则原文和业务数值。
func (h *ruleConfigMCPHandler) logGate(ctx context.Context, outcome string, failures []verificationIssue) {
	items := make([]string, 0, len(failures))
	for _, f := range failures {
		items = append(items, strings.TrimRight(strings.Join([]string{f.Code, f.RuleRef, f.Dataset, f.Assertion}, ":"), ":"))
	}
	slog.WarnContext(ctx, "unit submission gate", "request_id", h.job.requestID, "stage", h.stage, "outcome", outcome,
		"failures", len(failures), "items", strings.Join(items[:min(len(items), 20)], " "))
}

// calculationGate 在核对章节与文字之前检查计算是否齐全。缺少计算的结论一定不能交付，先改文字只会耗尽提交次数。
// 返回空文字表示放行；次数用尽或已是最后一次提交时也放行，由平台在会话之外补做。
func (h *ruleConfigMCPHandler) calculationGate(ctx context.Context, final bool) string {
	if final || h.stage == unitStageGroup || !h.job.orchestrating {
		return ""
	}
	report := h.runVerification()
	if len(h.stageGaps(&report)) == 0 {
		return ""
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.calculationRejections >= calculationGateMaxRejects {
		return ""
	}
	h.calculationRejections++
	h.logGate(ctx, "rejected_incomplete", report.Failures)
	return report.gateFeedback()
}

// lostRules 返回 old 落实、而 next 与其他有效结果都没有落实的规则编号。调用方须持有 h.mu，next 尚未加入或已加入均可。
func (h *ruleConfigMCPHandler) lostRules(old, next *processedDataset) []string {
	var out []string
	for _, step := range old.Steps {
		for _, ref := range ruleRefs(step.RuleRef) {
			kept := next.citesRule(ref) || slices.ContainsFunc(h.processed, func(p *processedDataset) bool {
				return p != old && p != next && p.SupersededBy == "" && p.Source == old.Source && p.citesRule(ref)
			})
			if !kept && !slices.Contains(out, ref) {
				out = append(out, ref)
			}
		}
	}
	return out
}

// supersede 用 next 取代 old。next 由 old 继续加工而来、且 old 仍独自落实某些规则时，old 是必要的上游，
// 保留为中间结果而不撤下；其他情况照常取代，并返回因此失去实现的规则供平台提醒。调用方须持有 h.mu。
func (h *ruleConfigMCPHandler) supersede(old, next *processedDataset) (lost []string) {
	lost = h.lostRules(old, next)
	if len(lost) > 0 && slices.Contains(next.summary(0).upstream(), old.ID) {
		return nil
	}
	old.SupersededBy = next.ID
	return lost
}

// lostRulesNotice 说明取代之后哪些规则不再有实现，智能体可立即补上，不必等到提交时才发现。
func lostRulesNotice(old, next string, lost []string) body {
	return body{"rules": lost, "notice": fmt.Sprintf("%s 取代 %s 后，规则 %s 不再有加工结果实现。取代结果须保留原结果落实的全部规则：请补齐这些步骤后重新提交，并设置 replaces=%s。",
		next, old, strings.Join(lost, "、"), next)}
}

// unreachableCalculations 找出适用数据集一个也没有读入的计算。这类规则无论如何编排都无法实现，应在启动智能体之前说明。
func (h *ruleConfigMCPHandler) unreachableCalculations() []calculationGap {
	reachable := map[string]bool{}
	for _, card := range h.chainCardRefs() {
		reachable[card.ID] = len(card.Datasets) > 0
	}
	return slices.DeleteFunc(h.stageGaps(nil), func(g calculationGap) bool { return reachable[g.Ref] })
}

// unreachableMessage 指明数据集问题；读取失败的数据集及原因一并列出。
func unreachableMessage(gaps []calculationGap, missing []string) string {
	message := "未完成计算：" + gapTitles(gaps) + "。这些规则适用的数据集没有读入本次编排"
	if len(missing) > 0 {
		message += "（" + strings.Join(missing, "、") + "）"
	}
	return message + "。请在「数据范围」中恢复所需数据集，或调整规则的适用数据集并重新润色后再编排。"
}

// reopen 保留已有加工、查询与计算结果，重新开放提交，并给补做会话完整的退回次数。
func (h *ruleConfigMCPHandler) reopen(gaps []calculationGap) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.accepted, h.offered = nil, ""
	h.gateRejections, h.gateLastFailures, h.calculationRejections = 0, 0, 0
	h.numberRejections, h.designRejections = 0, 0
	h.verifyFailures, h.verifyRepeats = "", 0
	h.repairing = gaps
	for _, g := range gaps {
		for key := range h.waivers {
			if strings.HasPrefix(key, waiverKey(g.Ref, "")) {
				delete(h.waivers, key)
			}
		}
	}
}

// repairContext 告诉补做会话还缺哪些计算、已有哪些加工结果，避免从头重做。
func (h *ruleConfigMCPHandler) repairContext(payload body) body {
	h.mu.Lock()
	gaps := h.repairing
	h.mu.Unlock()
	if len(gaps) == 0 {
		return payload
	}
	payload["repair"] = body{"missing": gapRefs(gaps), "notice": "上一次会话没有算出这些规则，其余加工结果已保留在 processedDatasets 中，可直接使用。先补齐缺失的计算并通过 verify_processing，再提交完整的单元结论；不要只写缺失部分。"}
	if summaries := h.compactProcessed(); len(summaries) > 0 {
		payload["processedDatasets"] = summaries
	}
	return payload
}

// unitStageRunner 执行一次智能体会话，返回被接受的结论。
type unitStageRunner func(ctx context.Context, stage *ruleConfigMCPHandler, label string, notes []string) (*topicConclusionReport, error)

// repairCalculations 在提交的结论仍缺计算时自动补做一次。没有缺失、时间不足或补做失败时返回原结论，由最终检查说明原因；
// 只有任务本身被取消才返回错误。
func repairCalculations(ctx context.Context, job *unitAnalysisJob, h *ruleConfigMCPHandler, report *topicConclusionReport, run unitStageRunner) (*topicConclusionReport, error) {
	gaps := calculationGaps(job.optimization, report.Verification)
	if len(gaps) == 0 {
		return report, nil
	}
	budget := piTopicReportBudget
	if deadline, ok := ctx.Deadline(); ok {
		budget = min(budget, time.Until(deadline)-calculationRepairMargin)
	}
	if budget < calculationRepairMinimum {
		slog.WarnContext(ctx, "unit calculation repair skipped", "request_id", job.requestID, "title", job.title, "missing", gapRefs(gaps), "remaining_ms", budget.Milliseconds())
		return report, nil
	}
	if err := rulePreviewStep(ctx, "executing", "analyze", "还有计算未完成，正在自动补做："+gapTitles(gaps)+"。"); err != nil {
		return nil, err
	}
	stage := h
	if len(h.groupPlans) > 0 {
		stage = h.mergeView()
	}
	h.reopen(gaps)
	notes := append(slices.Clone(job.missing), "补做任务：上次提交没有算出 "+gapRefs(gaps)+"。先用 process_dataset 补齐，已有加工结果可直接使用，再提交完整结论。")
	repaired, err := run(context.WithValue(ctx, piBudgetKey{}, budget), stage, "补做计算", notes)
	if ctx.Err() != nil {
		return nil, errors.Join(ctx.Err(), err)
	}
	if err != nil || repaired == nil {
		slog.WarnContext(ctx, "unit calculation repair failed", "request_id", job.requestID, "title", job.title, "missing", gapRefs(gaps), "error", err)
		return report, nil
	}
	slog.InfoContext(ctx, "unit calculation repaired", "request_id", job.requestID, "title", job.title, "missing", gapRefs(gaps), "remaining", gapRefs(calculationGaps(job.optimization, repaired.Verification)))
	return repaired, nil
}
