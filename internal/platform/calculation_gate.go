package platform

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"

	"rulehub/internal/engine"
)

// 计算完整性由同一份判定贯穿整个编排：设计的核验、采用与最终检查都使用 calculationGaps。
// 任何一处放宽，都会让智能体以为已经完成，而整份结论在会话结束后才被丢弃。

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

// gapTitles 给作者列出缺失的计算。
func gapTitles(gaps []calculationGap) string {
	names := make([]string, len(gaps))
	for i, g := range gaps {
		names[i] = "「" + g.Title + "」"
	}
	return strings.Join(names, "、")
}

// stageGaps 返回还没有算出的规则与指标；主题综合等非编排任务不要求。
func (h *ruleConfigMCPHandler) stageGaps(report *verificationReport) []calculationGap {
	if !h.job.orchestrating {
		return nil
	}
	return calculationGaps(h.job.optimization, report)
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
			"%s「%s」必须算出结果，目前没有有效的加工结果实现它（适用数据集：%s），waivers 对它无效。请在承载所需字段的数据集上补充步骤，并在 ruleRef 填 %s。"+
				"规则要求的是判定或文案时，用 derive 把所需指标与判定结果算成字段，文案再依据该字段撰写。若已在其他规则的步骤中一并算出，把该步骤的 ruleRef 写成多个编号（如「L1、%s」）。",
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
	return fmt.Sprintf("%s 已标注 %s，但起始数据集不在适用范围内，不计为实现：请改以 %s 为 datasets，其他数据集用 join 的 with 关联。",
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
			notes = append(notes, w.RuleRef+" 必须算出结果，豁免无效，请按 failures 的说明补充步骤。")
			continue
		}
		h.mu.Lock()
		if h.waivers == nil {
			h.waivers = map[string]processingWaiver{}
		}
		h.waivers[waiverKey(w.RuleRef, w.DatasetID)] = w
		h.mu.Unlock()
	}
	return notes, ""
}

// logGate 记录门禁结果与未通过的规则编号，便于按请求编号排查。只写编号与代码，不写规则原文和业务数值。
func (h *ruleConfigMCPHandler) logGate(ctx context.Context, outcome string, failures []verificationIssue) {
	items := make([]string, 0, len(failures))
	for _, f := range failures {
		items = append(items, strings.TrimRight(strings.Join([]string{f.Code, f.RuleRef, f.Dataset, f.Assertion, f.shape}, ":"), ":"))
	}
	slog.WarnContext(ctx, "unit submission gate", "request_id", h.job.requestID, "stage", h.stage, "outcome", outcome,
		"failures", len(failures), "items", strings.Join(items[:min(len(items), 20)], " "))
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

// unitStageRunner 执行一次智能体会话，返回被接受的结论。
type unitStageRunner func(ctx context.Context, stage *ruleConfigMCPHandler, label string, notes []string) (*topicConclusionReport, error)
