package platform

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"rulehub/internal/engine"
)

// Verification statuses of a unit's processing.
const (
	verificationPassed     = "passed"     // no failures and no warnings
	verificationWarnings   = "warnings"   // no failures, some warnings
	verificationFailed     = "failed"     // failures found (during the run)
	verificationUnverified = "unverified" // accepted with failures after the gate's retries
)

// Assertion result statuses.
const (
	assertionPassed        = "passed"
	assertionFailed        = "failed"
	assertionNotApplicable = "not_applicable"
	assertionUnchecked     = "unchecked"
)

// Limits that keep a verification report readable and bounded.
const (
	verificationSampleRows = 5
	// verificationMergeDatasets 是合并失败项时最多列出的数据集个数。
	verificationMergeDatasets = 6
	verificationMaxIssues     = 40
	derivedNullWarningRatio   = 0.5
	processingGateMaxRejects  = 2
	// processingGateProgressRejects bounds the extra rejections granted while
	// each resubmission still fixes something (fewer failures than the last
	// rejected one): an agent that is converging gets to finish the job.
	processingGateProgressRejects = 4
)

// allowGateRejection decides whether a failed submission is sent back:
// always within processingGateMaxRejects, and beyond that up to
// processingGateProgressRejects while the failure count keeps falling.
// rejections and last are the counts so far and the previous rejected
// submission's failure count (0 before any).
func allowGateRejection(rejections, last, failures int) bool {
	switch {
	case rejections < processingGateMaxRejects:
		return true
	case rejections < processingGateProgressRejects:
		return failures < last
	}
	return false
}

// verificationReport is the outcome of checking a unit's processing against
// its logic rules: unified checks plus every rule assertion.
type verificationReport struct {
	Status string `json:"status"`
	// Downgraded counts processed datasets built with SQL steps: their rows
	// carry no row lineage, so lineage-based assertions are skipped and the
	// conclusion is marked unverified (see mcp_process_sql.go).
	Downgraded     int                 `json:"downgraded,omitempty"`
	Failures       []verificationIssue `json:"failures,omitempty"`
	Warnings       []verificationIssue `json:"warnings,omitempty"`
	Rules          []ruleVerification  `json:"rules"`
	GateRejections int                 `json:"gateRejections,omitempty"`
	// Coverage rolls up rule implementation, assertion and data coverage.
	Coverage *coverageSummary `json:"coverage,omitempty"`
	// Unchecked 列出有核对项一次也没能执行的规则标题，结论据此标为未验证（见 uncheckedReason）。
	Unchecked []string `json:"unchecked,omitempty"`
	// OffFlow 列出没有按润色时整理的步骤加工的用途，offFlowDetails 是对应的说明（见 rule_flows.go）。
	OffFlow        []string `json:"offFlow,omitempty"`
	offFlowDetails []string
	// merged 按（代码、规则、断言）合并同一个问题的重复出现：同一条规则在多个数据集上挂错
	// 或同一条断言在多个结果上不通过，是一个待修正的问题，重复列出只会挤掉其他问题。
	merged map[string]*mergedIssue
	// warned 记住已经提示过的问题：同一条断言在多份加工结果上都无法核对时只提示一次，
	// 否则提示列表会被同一句话占满，作者看不到其他待修正项。
	warned map[string]bool
}

// mergedIssue 记录一个已列出的失败项被重复报告的次数与涉及的数据集。
type mergedIssue struct {
	index    int
	count    int
	datasets []string
}

// verificationIssue is one failure or warning, located by rule, dataset and
// assertion where it applies.
type verificationIssue struct {
	Code      string `json:"code"`
	RuleRef   string `json:"ruleRef,omitempty"`
	Dataset   string `json:"dataset,omitempty"`
	Assertion string `json:"assertion,omitempty"`
	Message   string `json:"message"`
	// shape 是隐去数值后的失败形态，只写入日志，供排查同类误判，不返回给智能体与页面。
	shape string
}

// ruleVerification summarizes one logic rule: where it applies, which
// processed datasets implement it, whether it was waived and how each of its
// assertions fared. Level says who wrote the assertions: "polish" (the
// independent polisher), "agent" (declared by the agent before processing) or
// "none".
type ruleVerification struct {
	RuleRef         string             `json:"ruleRef"`
	Title           string             `json:"title"`
	Level           string             `json:"level"`
	Datasets        []string           `json:"datasets"`
	Implementations []string           `json:"implementations,omitempty"`
	Waivers         []processingWaiver `json:"waivers,omitempty"`
	Assertions      []assertionResult  `json:"assertions,omitempty"`
	// Statements are the results of the rule's statement assertions on the
	// submitted conclusion (wording, figures, order, presence).
	Statements []assertionResult `json:"statements,omitempty"`
	// Coverage is, per dataset, the source rows the rule applies to and how
	// many of them its implementations used.
	Coverage []ruleCoverage `json:"coverage,omitempty"`
}

// assertionResult is the outcome of one assertion on one processed dataset.
type assertionResult struct {
	ID          string `json:"id"`
	Kind        string `json:"kind"`
	Description string `json:"description"`
	Source      string `json:"source"`
	Dataset     string `json:"dataset"`
	Processed   string `json:"processed,omitempty"`
	Status      string `json:"status"`
	Detail      string `json:"detail,omitempty"`
	// Object names the object a statement result is about (e.g. 海尔海外).
	Object string `json:"object,omitempty"`
	// missingField marks a total assertion found not applicable because the
	// processed result has no column for its total (not serialized).
	missingField bool
	// truncatedSkip marks a completeness or total assertion found not
	// applicable because the processed result was truncated by limit/rank
	// filtering (not serialized).
	truncatedSkip bool
	// unsatisfiable marks an assertion whose conditions match no source row:
	// the assertion itself is wrong, so it is reported as a warning with the
	// conditions spelled out instead of as a failed check of the processing.
	unsatisfiable bool
}

// processingWaiver records the agent's reason for not processing a rule on
// one dataset (DatasetID) or, when DatasetID is empty, on every dataset it
// applies to. A waiver only excuses a missing implementation: wherever the
// rule is implemented, its assertions are still checked.
type processingWaiver struct {
	RuleRef   string `json:"ruleRef"`
	DatasetID string `json:"datasetId,omitempty"`
	Reason    string `json:"reason"`
}

// waiverKey indexes waivers by rule and dataset ("" for the whole rule).
func waiverKey(rule, dataset string) string { return rule + "|" + dataset }

// logicCardRef is one logic card as the agent sees it: its id (L1…), the
// authorized datasets (d1…) it applies to and its assertions, which are the
// polisher's or, failing that, the agent's own declared before processing.
type logicCardRef struct {
	ID              string
	Card            engine.RuleCard
	Datasets        []string
	Assertions      []engine.RuleAssertion
	AssertionSource string
	// Statements check the conclusion text (polisher-generated, datasets
	// mapped to d-ids); StatementSource is "polish" or empty.
	Statements      []engine.StatementAssertion
	StatementSource string
	// Combined 是规则要求先合计再计算的数据集（见 combined_totals.go），没有这类要求时为空。
	Combined []string
	// Merge 是润色时整理的步骤要求合并的各组数据集（见 markMerged）。Combined 已识别时为空。
	Merge [][]string
}

// verifyProcessing runs the unified checks and every assertion over the
// non-superseded processed datasets. It is deterministic and cheap, so it runs
// both on demand (run_processing_plan) and at every conclusion submission.
func verifyProcessing(cards []logicCardRef, inputs []conclusionDatasetInput, processed []*processedDataset, waivers map[string]processingWaiver) verificationReport {
	report := verificationReport{Rules: make([]ruleVerification, 0, len(cards))}
	byID := map[string]conclusionDatasetInput{}
	for _, in := range inputs {
		byID[in.ID] = in
	}
	active := withJoinSources(slices.DeleteFunc(slices.Clone(processed), func(p *processedDataset) bool { return p.SupersededBy != "" }))
	known := map[string]logicCardRef{}
	for _, c := range cards {
		known[c.ID] = c
	}

	// Unified check: every step's ruleRef names a known rule that applies to
	// the processed dataset's source.
	for _, p := range active {
		for _, step := range p.Steps {
			for _, ref := range ruleRefs(step.RuleRef) {
				card, ok := known[ref]
				switch {
				case !ok && strings.HasPrefix(ref, "S"):
					// Style cards outside the chain (render rules) may be cited by helper steps.
				case !ok:
					report.fail("RULE_REF_UNKNOWN", ref, p.ID, "", fmt.Sprintf("%s 第 %d 步标注的规则 %s 不存在；ruleRef 只能填 get_unit_context 返回的规则编号。", p.ID, step.Index, ref))
				case !slices.Contains(card.Datasets, p.Source):
					hint := ""
					if notice := measureMismatchNotice(p.Source, card.Datasets, func(id string) string { return byID[id].Name }); notice != "" {
						hint = notice
					}
					report.fail("RULE_REF_SCOPE", ref, p.ID, "", fmt.Sprintf("%s 第 %d 步标注了规则 %s，但该规则只适用于数据集 %s。%s", p.ID, step.Index, ref, datasetList(card.Datasets), hint))
				}
			}
		}
		// Metamorphic relations the dataset violated (metamorphic.go).
		for _, f := range p.Metamorphic {
			report.warn("METAMORPHIC_"+strings.ToUpper(f.Relation), "", p.ID, "", p.ID+"："+f.Message)
		}
		// Trust downgrade: SQL results carry no row lineage.
		if p.sqlDowngraded() {
			report.Downgraded++
			report.warn("TRUST_DOWNGRADED", "", p.ID, "", fmt.Sprintf("%s 使用了无法逐行追溯的步骤（SQL 或没有保留行号的自订算子）：逐行断言不执行，结论将标注为未完全验证。能用 filter/derive/aggregate/window/compare_period/pivot 表达时请改用它们。", p.ID))
		}
		// Rule-independent invariants (processing_invariants.go).
		if src, ok := byID[p.Source]; ok {
			checkProcessingInvariants(p, src, &report, processed...)
		}
		// Unified warnings: derived fields that came out mostly empty.
		for _, step := range expandSteps(p.Steps) {
			if step.Op != "derive" || step.InputRows == 0 {
				continue
			}
			if nulls, ok := step.Detail["nullRows"].(int); ok && float64(nulls)/float64(step.InputRows) > derivedNullWarningRatio {
				hint := ""
				if expr, _ := step.Detail["expr"].(string); expr != "" && nulls == step.InputRows {
					hint = "expr 只计算数值，引用文字字段（如名称）时结果为空；要按条件取文字请改用 derive 的 cases，value 写「{字段}」。"
				}
				report.warn("DERIVED_MOSTLY_NULL", step.RuleRef, p.ID, "", fmt.Sprintf("%s 第 %d 步派生字段「%v」有 %d/%d 行为空，请检查表达式引用的字段。%s", p.ID, step.Index, step.Detail["field"], nulls, step.InputRows, hint))
			}
		}
	}

	// 规则在同一份结果上共同生效：各数据集的筛选范围只算一次，供下面逐条核对时取交集。
	processedByID := map[string]*processedDataset{}
	for _, p := range active {
		processedByID[p.ID] = p
	}
	scopes := map[string]map[string]ruleRowScope{}
	for _, in := range inputs {
		scopes[in.ID] = ruleRowScopes(cards, in)
	}
	for _, card := range cards {
		rv := ruleVerification{RuleRef: card.ID, Title: card.Card.Title, Level: "none", Datasets: card.Datasets}
		if len(card.Assertions) > 0 {
			rv.Level = card.AssertionSource
		}
		for _, ds := range card.Datasets {
			in, ok := byID[ds]
			if !ok {
				continue
			}
			waiver, waived := waivers[waiverKey(card.ID, ds)]
			if !waived {
				waiver, waived = waivers[waiverKey(card.ID, "")]
			}
			impls := implementations(active, card.ID, ds)
			if len(impls) == 0 && coveredByCombined(active, cards, card, ds) {
				continue
			}
			// 样式渲染规则在输出结论时生效，不属于算子链路，不要求加工步骤。
			if !waived && len(impls) == 0 && card.Card.Rendered() {
				waiver, waived = processingWaiver{RuleRef: card.ID, Reason: "样式渲染规则在输出结论时生效，不经过数据加工"}, true
			}
			if waived && len(impls) == 0 {
				waiver.DatasetID = ds
				rv.Waivers = append(rv.Waivers, waiver)
				continue
			}
			for _, p := range impls {
				rv.Implementations = append(rv.Implementations, p.ID)
				if len(p.Rows) == 0 && len(p.InputSource) > 0 {
					report.warn("RULE_RESULT_EMPTY", card.ID, p.ID, "", fmt.Sprintf("%s 实现规则 %s 后结果为空（输入 %d 行），请确认条件没有写反或取值是否与数据一致。", p.ID, card.ID, len(p.InputSource)))
				}
			}
			// Unified check: a rule that applies to a dataset with rows must be
			// implemented or explicitly waived with a reason.
			if len(impls) == 0 && len(in.Rows) > 0 {
				report.fail("RULE_NOT_IMPLEMENTED", card.ID, ds, "", fmt.Sprintf("规则 %s「%s」适用于数据集 %s，但没有任何加工步骤以 ruleRef=%s 实现它；请补上步骤，或在 waivers 中说明无需加工的理由。", card.ID, card.Card.Title, ds, card.ID))
			}
			for _, a := range card.Assertions {
				if a.DatasetID != "" && a.DatasetID != ds || partOfCombined(card, a, ds) {
					continue
				}
				if len(impls) == 0 {
					rv.Assertions = append(rv.Assertions, assertionResult{ID: a.ID, Kind: a.Kind, Description: a.Description,
						Source: card.AssertionSource, Dataset: ds, Status: assertionUnchecked, Detail: "没有实现该规则的加工结果集"})
					continue
				}
				// A total is checked on the results that carry its column: a
				// rule is often implemented by several results (a per-channel
				// detail, a top-N ranking, and a full total), and only one of
				// them holds the full total or full row set. Sibling results
				// lacking the column or truncated by limit/rank are omitted when
				// another sibling evaluated the assertion on the full result.
				results := make([]assertionResult, len(impls))
				excluded := func(dataset string, row int) bool { return filteredOut(card, scopes[dataset], row) }
				carried := false
				evaluated := false
				for i, p := range impls {
					results[i] = evaluateAssertionWithin(a, in, p, assertionScope(card.ID, p, scopes[ds]))
					if results[i].Status == assertionFailed && (a.Kind == engine.AssertionCovers || a.Kind == engine.AssertionTotal) {
						if other := uncheckableFilter(card.ID, p, cards, scopes[ds]); other != "" {
							results[i].Status = assertionNotApplicable
							results[i].Detail = fmt.Sprintf("结果还经过规则 %s 的筛选，该规则没有可逐行核对的条件，无法判断完整性与合计", other)
						}
					}
					if a.Kind == engine.AssertionCovers && results[i].Status == assertionFailed {
						if detail := cmp.Or(splitCoverage(a, in, p, impls, processedByID, assertionScope(card.ID, p, scopes[ds])),
							declaredCoverage(card, a, in, p, impls, assertionScope(card.ID, p, scopes[ds]))); detail != "" {
							results[i].Status, results[i].Detail = assertionPassed, detail
						}
					}
					if a.Kind == engine.AssertionTotal && results[i].Status == assertionFailed {
						// 合并后沿用原来的合计名称：按实际并入的数据集再核对一次，仍不相符才算不通过。
						if detail := mergedTotal(card, a, ds, p, byID, excluded); detail != "" {
							results[i].Status, results[i].Detail = assertionPassed, detail
						}
					}
					results[i].Source = card.AssertionSource
					if !results[i].missingField {
						carried = true
						if !results[i].truncatedSkip {
							evaluated = true
						}
					}
				}
				// 各结果都没有同名合计列时，才按数值查找换了叫法的合计列；有同名列的结果已核对，不必再找。
				if a.Kind == engine.AssertionTotal && !carried {
					for i, p := range impls {
						if detail := renamedTotal(card, a, ds, p, byID, excluded); results[i].missingField && detail != "" {
							results[i].Status, results[i].Detail, results[i].missingField = assertionPassed, detail, false
							carried, evaluated = true, true
						}
					}
				}
				var lacking []string
				for i, p := range impls {
					res := results[i]
					if res.missingField {
						if !carried {
							lacking = append(lacking, p.ID)
							rv.Assertions = append(rv.Assertions, res)
						}
						continue
					}
					if res.truncatedSkip && evaluated {
						continue
					}
					rv.Assertions = append(rv.Assertions, res)
					if res.unsatisfiable {
						// 断言本身写错了字段或取值：报成待作者修正的提示，不计入加工失败。
						report.warn("ASSERTION_UNSATISFIABLE", card.ID, p.ID, a.ID, fmt.Sprintf("规则 %s 断言 %s「%s」的条件在数据集 %s 的源数据中一行都不满足：%s。这多半是润色断言写错了字段或取值，请作者核对后重新润色，本次不计为加工失败。", card.ID, a.ID, a.Description, ds, res.Detail))
						continue
					}
					switch res.Status {
					case assertionFailed:
						report.fail("ASSERTION_FAILED", card.ID, p.ID, a.ID, fmt.Sprintf("规则 %s 断言 %s「%s」在 %s 上未通过：%s", card.ID, a.ID, a.Description, p.ID, res.Detail))
					case assertionNotApplicable:
						// 合计因规则自身的筛选而不可比，是预期情况而不是待修正的问题；作为提示会让智能体反复重做同样的加工。
						if res.truncatedSkip && p.BeforeGroupFilter != nil {
							continue
						}
						report.warn("ASSERTION_NOT_APPLICABLE", card.ID, p.ID, a.ID, fmt.Sprintf("规则 %s 断言 %s 无法在 %s 上检查：%s", card.ID, a.ID, p.ID, res.Detail))
					}
				}
				if len(lacking) > 0 {
					report.warn("ASSERTION_NOT_APPLICABLE", card.ID, strings.Join(lacking, ","), a.ID, fmt.Sprintf("规则 %s 断言 %s 无法检查：实现该规则的加工结果（%s）中都没有字段「%s」，请在汇总结果中以该名称输出合计", card.ID, a.ID, strings.Join(lacking, "、"), a.ResultField))
				}
			}
			if len(impls) > 0 {
				rv.Coverage = append(rv.Coverage, computeRuleCoverage(card, in, impls))
			}
			if in.Partial && len(impls) > 0 {
				report.warn("SOURCE_PARTIAL", card.ID, ds, "", fmt.Sprintf("数据集 %s 为局部数据，规则 %s 的核对结果只代表已读取的部分。", ds, card.ID))
			}
		}
		checkCombined(card, byID, active, func(dataset string, row int) bool {
			return filteredOut(card, scopes[dataset], row)
		}, &report, &rv)
		if n := uncheckedAssertions(rv.Assertions, func(r assertionResult) bool {
			p := processedByID[r.Processed]
			return p != nil && (p.sqlDowngraded() || r.truncatedSkip && p.BeforeGroupFilter != nil)
		}); n > 0 {
			report.Unchecked = append(report.Unchecked, card.Card.Title)
		}
		report.Rules = append(report.Rules, rv)
	}

	checkOutputScopes(cards, byID, active, &report)
	summarizeCoverage(&report)
	report.collapseFailures()
	switch {
	case len(report.Failures) > 0:
		report.Status = verificationFailed
	case len(report.Warnings) > 0:
		report.Status = verificationWarnings
	default:
		report.Status = verificationPassed
	}
	return report
}

func (r *verificationReport) fail(code, rule, dataset, assertion, message string) {
	key := code + "|" + rule + "|" + assertion
	if m, ok := r.merged[key]; ok {
		m.count++
		if dataset != "" && !slices.Contains(m.datasets, dataset) {
			m.datasets = append(m.datasets, dataset)
		}
		return
	}
	if len(r.Failures) >= verificationMaxIssues {
		return
	}
	r.Failures = append(r.Failures, verificationIssue{Code: code, RuleRef: rule, Dataset: dataset, Assertion: assertion, Message: message})
	if r.merged == nil {
		r.merged = map[string]*mergedIssue{}
	}
	r.merged[key] = &mergedIssue{index: len(r.Failures) - 1, count: 1}
}

// collapseFailures 把重复出现的失败项合并成一条：保留第一处的具体位置，补上同类问题的数量
// 与涉及的数据集。合并后失败列表体现的是「要改几件事」，而不是「错了多少次」。
func (r *verificationReport) collapseFailures() {
	for _, m := range r.merged {
		if m.count < 2 {
			continue
		}
		issue := &r.Failures[m.index]
		message := strings.TrimRight(issue.Message, "。")
		where := ""
		if len(m.datasets) > 0 {
			list := m.datasets
			if len(list) > verificationMergeDatasets {
				list = append(slices.Clone(list[:verificationMergeDatasets]), "…")
			}
			where = "，涉及 " + strings.Join(list, "、")
		}
		issue.Message = fmt.Sprintf("%s；同类问题共 %d 处%s。", message, m.count, where)
	}
}

func (r *verificationReport) warn(code, rule, dataset, assertion, message string) {
	if len(r.Warnings) >= verificationMaxIssues {
		return
	}
	key := strings.Join([]string{code, rule, dataset, assertion, message}, "|")
	if r.warned == nil {
		r.warned = map[string]bool{}
	}
	if r.warned[key] {
		return
	}
	r.warned[key] = true
	r.Warnings = append(r.Warnings, verificationIssue{Code: code, RuleRef: rule, Dataset: dataset, Assertion: assertion, Message: message})
}

// missingCalculation 区分「说明了无需加工的理由」和「实际算出了要求的指标」。
// 展示格式、渲染及只约束文案的规则可以不经过链路。计算卡和需要入链的指标必须至少有一份实现，
// 跨数据集的规则可以只在承载指标的数据集上计算。字段提示本身不作为阻断条件。
func missingCalculation(opt *engine.RuleOptimization, report *verificationReport) string {
	gaps := calculationGaps(opt, report)
	if len(gaps) == 0 {
		return ""
	}
	// 只有润色时已提示缺字段的规则才引导检查数据范围；其他情况是没有编排出结果，笼统归因于字段会误导作者。
	if slices.ContainsFunc(gaps, func(g calculationGap) bool { return g.Noted }) {
		return incompleteMessage(gapTitles(gaps))
	}
	return "未完成计算：" + gapTitles(gaps) + "。没有得到对应的加工结果，请重新编排；若再次出现，请在规则中写明判定条件与所用字段，重新润色后再编排。"
}

// ruleRefs 拆出一步标注的全部规则编号：组合算子一步可以实现多条规则，写作「L1、L2」。
func ruleRefs(text string) []string {
	return strings.FieldsFunc(text, func(r rune) bool { return strings.ContainsRune("、,，;； ", r) })
}

// splitCoverage 核对拆开计算再合并的结果：同一批源行分成互不重叠的几份（如五个区域一份、其余构成一份），
// 分别汇总后合并到同一份结果时，单独一份不含全部行并不是漏取。各份合起来取全、且都进入了合并后的结果时
// 返回说明，否则返回空，仍按遗漏处理。与 p 有重叠行的一份（如用作分母的全量合计）不能用来补足 p，避免掩盖真正的漏行。
func splitCoverage(a engine.RuleAssertion, src conclusionDatasetInput, p *processedDataset, impls []*processedDataset,
	byID map[string]*processedDataset, scope func(row int) bool) string {
	if p.BeforeGroupFilter != nil || truncatedSteps(p.Steps) {
		return ""
	}
	rowsOf := func(d *processedDataset) map[int]bool {
		out := map[int]bool{}
		for _, lineage := range d.Lineage {
			for _, r := range lineage {
				out[r] = true
			}
		}
		return out
	}
	own := rowsOf(p)
	for _, merged := range impls {
		parts := upstreamOf(merged, byID)
		if merged.ID == p.ID || !parts[p.ID] {
			continue
		}
		reached, together := rowsOf(merged), maps.Clone(own)
		var names []string
		// 合并的结果自己也可能直接读取其中一份（先汇总五个区域，再关联其余构成）。
		if rows, ok := ownRows(merged, src); ok && merged.Source == p.Source && !overlap(rows, own) && len(rows) > 0 {
			maps.Copy(together, rows)
			names = append(names, merged.ID)
		}
		for id := range parts {
			part := byID[id]
			if id == p.ID || part == nil || part.Source != p.Source {
				continue
			}
			rows := rowsOf(part)
			if overlap(rows, own) || len(rows) == 0 {
				continue
			}
			maps.Copy(together, rows)
			names = append(names, id)
		}
		lost := false
		for r := range together {
			lost = lost || !reached[r]
		}
		if len(names) == 0 || lost {
			continue
		}
		whole := *p
		whole.Lineage = [][]int{slices.Sorted(maps.Keys(together))}
		if res := evaluateAssertionWithin(a, src, &whole, scope); res.Status == assertionPassed {
			slices.Sort(names)
			return fmt.Sprintf("与 %s 分开计算后合并为 %s，%s", strings.Join(names, "、"), merged.ID, res.Detail)
		}
	}
	return ""
}

// declaredCoverage 核对编排者自己声明的「全部纳入」：说的是最终结果，不是每一份中间结果。只用来找出前两名名称的
// 辅助结果本来就只读取部分行。最终结果只取用 p 的文字、且自己直接读取了全部应纳入的行时返回说明，否则返回空：
// 用到 p 的数值时，p 漏行会使数值出错（如占比的分子），不能因分母取全而放过。
// 规则整理时写定的断言仍逐份核对。
func declaredCoverage(card logicCardRef, a engine.RuleAssertion, src conclusionDatasetInput, p *processedDataset, impls []*processedDataset,
	scope func(row int) bool) string {
	if card.AssertionSource != "agent" || p.Role != roleIntermediate {
		return ""
	}
	for _, final := range impls {
		if final.Role == roleIntermediate || !joinsTextOnly(final, p) {
			continue
		}
		rows, ok := ownRows(final, src)
		if !ok {
			continue
		}
		whole := *p
		whole.Lineage, whole.BeforeGroupFilter = [][]int{slices.Sorted(maps.Keys(rows))}, nil
		if res := evaluateAssertionWithin(a, src, &whole, scope); res.Status == assertionPassed {
			return fmt.Sprintf("最终结果 %s 已纳入，%s", final.ID, res.Detail)
		}
	}
	return ""
}

// joinsTextOnly 判断 final 是否直接关联了 p，并且之后的步骤没有引用从 p 带入的任何数值。
func joinsTextOnly(final, p *processedDataset) bool {
	numbers, joined := map[string]bool{}, false
	for _, step := range expandSteps(final.Steps) {
		if with, _ := step.Detail["with"].(string); step.Op == "join" && with == p.ID {
			joined = true
			fields, _ := step.Detail["fields"].(map[string]string)
			for from, to := range fields {
				numbers[to] = slices.ContainsFunc(p.Rows, func(row body) bool { _, ok := parseMCPRat(row[from]); return ok })
			}
			continue
		}
		// 说明中按「{字段}」引用，或以字段名作为取值。
		raw, _ := json.Marshal(step.Detail)
		for field, number := range numbers {
			name, _ := json.Marshal(field)
			if number && step.Op != "select" && (bytes.Contains(raw, []byte("{"+field+"}")) || bytes.Contains(raw, name)) {
				return false
			}
		}
	}
	return joined
}

// overlap 判断两组源行是否有共同的行。
func overlap(a, b map[int]bool) bool {
	for r := range a {
		if b[r] {
			return true
		}
	}
	return false
}

// upstreamOf 返回结果直接或间接用到的加工结果编号：步骤的输入，以及关联进来的结果。
func upstreamOf(p *processedDataset, byID map[string]*processedDataset) map[string]bool {
	out := map[string]bool{}
	var visit func(p *processedDataset)
	visit = func(p *processedDataset) {
		ids := []string{p.Input}
		for _, step := range expandSteps(p.Steps) {
			if with, _ := step.Detail["with"].(string); step.Op == "join" {
				ids = append(ids, with)
			}
		}
		for _, id := range ids {
			if next := byID[id]; next != nil && !out[id] {
				out[id] = true
				visit(next)
			}
		}
	}
	visit(p)
	return out
}

// implementations returns the active processed datasets over the source
// dataset whose own steps cite the rule.
func implementations(active []*processedDataset, rule, source string) []*processedDataset {
	var out []*processedDataset
	for _, p := range active {
		if p.Source != source {
			continue
		}
		if slices.ContainsFunc(p.Steps, func(s processedStepLog) bool { return slices.Contains(ruleRefs(s.RuleRef), rule) }) {
			out = append(out, p)
		}
	}
	return out
}

// evaluateAssertion checks one assertion on one processed dataset over the
// original source rows: the rows that contributed to the result (lineage) and
// the rows the processing started from (InputSource).
func evaluateAssertion(a engine.RuleAssertion, src conclusionDatasetInput, p *processedDataset) assertionResult {
	return evaluateAssertionWithin(a, src, p, nil)
}

// evaluateAssertionWithin 在 scope 范围内核对断言：covers 与 total 不计入其他规则已排除的源行（见 rule_scope.go）。
// scope 为 nil 时按全部输入行核对。
func evaluateAssertionWithin(a engine.RuleAssertion, src conclusionDatasetInput, p *processedDataset, scope func(row int) bool) assertionResult {
	res := assertionResult{ID: a.ID, Kind: a.Kind, Description: a.Description, Dataset: src.ID, Processed: p.ID}
	conds, err := compileAssertionConditions(src, a.Conditions)
	if err != nil {
		res.Status, res.Detail = assertionNotApplicable, err.Error()
		return res
	}
	anyMatch := strings.EqualFold(strings.TrimSpace(a.Match), "any")
	matches := func(row int) bool {
		if row < 1 || row > len(src.Rows) {
			return false
		}
		return matchConditions(src.Rows[row-1], conds, anyMatch)
	}
	excluded := func(row int) bool { return scope != nil && !scope(row) }
	contributing := map[int]bool{}
	for _, lineage := range p.Lineage {
		for _, r := range lineage {
			contributing[r] = true
		}
	}
	limited := truncatedSteps(p.Steps)

	switch a.Kind {
	case engine.AssertionRowsMatch, engine.AssertionRowsExclude, engine.AssertionCovers:
		if p.sqlDowngraded() {
			res.Status, res.Detail = assertionNotApplicable, "结果由 sql 步骤生成，没有逐行血缘（信任降级），无法逐行核对"
			return res
		}
	}
	switch a.Kind {
	case engine.AssertionRowsMatch, engine.AssertionRowsExclude:
		want := a.Kind == engine.AssertionRowsMatch
		var offenders []int
		for r := range contributing {
			if matches(r) != want {
				offenders = append(offenders, r)
			}
		}
		slices.Sort(offenders)
		if len(offenders) == 0 {
			res.Status = assertionPassed
			res.Detail = fmt.Sprintf("参与结果的 %d 行源数据全部符合", len(contributing))
			return res
		}
		// 「每一行都是白名单对象行」这类断言可能把字段写错：同一张卡片用显示名（name）列出白名单，
		// 却要求每一行都命中组织树里的「国内」「海尔海外」，而源数据里一行都不存在。这类断言永远不可能
		// 通过，是润色断言的错误而不是加工的错误，报成失败会让智能体反复重做同一份结果。
		if want && !anyRowMatches(src, matches) {
			res.Status = assertionNotApplicable
			res.unsatisfiable = true
			res.Detail = fmt.Sprintf("源数据集 %s 中没有任何一行满足断言条件（%s）；%s",
				src.ID, conditionSummary(a.Conditions), conditionFieldValues(src.Rows, a.Conditions))
			return res
		}
		res.Status = assertionFailed
		verb := "不满足条件"
		if !want {
			verb = "命中了应排除的条件"
		}
		res.Detail = fmt.Sprintf("参与结果的 %d 行源数据中有 %d 行%s（源行 %s）", len(contributing), len(offenders), verb, sampleRowList(offenders))
	case engine.AssertionCovers:
		stage := ""
		if p.BeforeGroupFilter != nil {
			// 按汇总结果筛去的对象不是漏取：规则要求先算全再筛选，因此核对筛选之前是否取全。
			contributing = map[int]bool{}
			for _, r := range p.BeforeGroupFilter {
				contributing[r] = true
			}
		} else if limited && p.BeforeLimit != nil {
			// 只因取前几行而减少的结果，按截取之前纳入的行核对；能证明没有漏行就算通过，否则仍按无法核对处理，
			// 因为排序类规则与筛选规则在同一条链路中时，缺少的行可能是别的规则排除的。
			stage, contributing = "截取前，", map[int]bool{}
			for _, r := range p.BeforeLimit {
				contributing[r] = true
			}
		} else if limited {
			res.Status, res.Detail = assertionNotApplicable, "结果经过截取（limit 或按名次筛选），无法核对完整性"
			res.truncatedSkip = true
			return res
		}
		var missing []int
		expected := 0
		for _, r := range p.InputSource {
			if excluded(r) {
				continue
			}
			if matches(r) || len(conds) == 0 {
				expected++
				if !contributing[r] {
					missing = append(missing, r)
				}
			}
		}
		if len(missing) == 0 {
			res.Status = assertionPassed
			res.Detail = stage + fmt.Sprintf("应纳入的 %d 行源数据均已纳入", expected)
			return res
		}
		if stage != "" {
			res.Status, res.Detail = assertionNotApplicable, "结果经过截取（limit 或按名次筛选），无法核对完整性"
			return res
		}
		res.Status = assertionFailed
		res.Detail = fmt.Sprintf("应纳入 %d 行源数据，遗漏 %d 行（源行 %s）", expected, len(missing), sampleRowList(missing))
	case engine.AssertionTotal:
		resultField, ok := resolveDatasetColumn(p.Columns, firstRow(p.Rows), a.ResultField)
		if !ok {
			res.Status, res.Detail = assertionNotApplicable, fmt.Sprintf("加工结果中没有字段「%s」", a.ResultField)
			res.missingField = true
			return res
		}
		if limited || p.BeforeGroupFilter != nil {
			res.Status, res.Detail = assertionNotApplicable, "结果只保留了部分对象（取前几名，或按汇总结果筛选），合计无法与全量重算对比"
			res.truncatedSkip = true
			return res
		}
		actual := new(big.Rat)
		for _, row := range p.Rows {
			if v, ok := parseMCPRat(row[resultField]); ok {
				actual.Add(actual, v)
			}
		}
		expected := new(big.Rat)
		count := a.Metric == "count"
		var sourceField string
		if !count {
			sourceField, ok = resolveDatasetColumn(src.Columns, firstRow(src.Rows), a.SourceField)
			if !ok {
				res.Status, res.Detail = assertionNotApplicable, fmt.Sprintf("源数据集中没有字段「%s」", a.SourceField)
				return res
			}
		}
		for _, r := range p.InputSource {
			if excluded(r) || len(conds) > 0 && !matches(r) {
				continue
			}
			if count {
				expected.Add(expected, big.NewRat(1, 1))
			} else if v, ok := parseMCPRat(src.Rows[r-1][sourceField]); ok {
				expected.Add(expected, v)
			}
		}
		from, to := fieldUnit(src.Columns, sourceField), fieldUnit(p.Columns, resultField)
		if d := unitAssertionDivisor(a, from, to); d != nil {
			expected.Quo(expected, d)
		}
		if ratClose(actual, expected) {
			res.Status = assertionPassed
			res.Detail = fmt.Sprintf("结果合计 %s 与独立重算 %s 一致", formatRatValue(actual), formatRatValue(expected))
			return res
		}
		// An assertion declared without divideBy may still name the result's
		// unit (「销售额万元」, 「÷10000 折算为万元」); the result is then correct when
		// it matches the source sum converted into that unit.
		if a.DivideBy == 0 && !count && from == "" {
			if unit, d := impliedResultUnit(a); d != nil {
				converted := new(big.Rat).Quo(expected, d)
				if ratClose(actual, converted) {
					res.Status = assertionPassed
					res.Detail = fmt.Sprintf("结果合计 %s 与独立重算 %s 按「%s」换算（÷%s）后一致", formatRatValue(actual), formatRatValue(expected), unit, d.RatString())
					return res
				}
			}
		}
		res.Status = assertionFailed
		res.Detail = fmt.Sprintf("结果中「%s」合计为 %s，按规则从源数据独立重算应为 %s", a.ResultField, formatRatValue(actual), formatRatValue(expected))
	default:
		res.Status, res.Detail = assertionNotApplicable, "未知的断言类型"
	}
	return res
}

// compileAssertionConditions resolves assertion conditions against the source
// dataset's columns.
func compileAssertionConditions(src conclusionDatasetInput, conditions []engine.AssertionCondition) ([]compiledCondition, error) {
	out := make([]compiledCondition, 0, len(conditions))
	for _, c := range conditions {
		field, ok := resolveDatasetColumn(src.Columns, firstRow(src.Rows), c.Field)
		if !ok {
			return nil, fmt.Errorf("源数据集中没有字段「%s」", c.Field)
		}
		op, ok := normalizeFilterOp(c.Op)
		if !ok {
			return nil, fmt.Errorf("不支持的运算符「%s」", c.Op)
		}
		out = append(out, compiledCondition{field: field, op: op, value: c.Value})
	}
	return out, nil
}

// ratClose compares exactly, allowing only a relative difference of 1e-9 for
// values that went through floating point at the source.
// truncatedSteps reports whether a processing keeps only part of what it
// computed: a limit step, or a filter on a ranking column (row_number, rank,
// dense_rank) made by an earlier window step — 「取前三名」 written as a
// rank followed by 名次 <= 3. Completeness (covers) and totals cannot be
// checked against the full input after either.
func truncatedSteps(steps []processedStepLog) bool {
	ranks := map[string]bool{}
	for _, s := range expandSteps(steps) {
		raw, _ := json.Marshal(s.Detail)
		var d struct {
			Windows []struct {
				Alias string `json:"alias"`
				Fn    string `json:"fn"`
			} `json:"windows"`
			Conditions []struct {
				Field string `json:"field"`
				Expr  string `json:"expr"`
			} `json:"conditions"`
		}
		_ = json.Unmarshal(raw, &d)
		switch s.Op {
		case "limit":
			return true
		case "window":
			for _, w := range d.Windows {
				if w.Fn == "row_number" || w.Fn == "rank" || w.Fn == "dense_rank" {
					ranks[w.Alias] = true
				}
			}
		case "filter":
			for _, c := range d.Conditions {
				if ranks[c.Field] {
					return true
				}
				for alias := range ranks {
					if strings.Contains(c.Expr, "{"+alias+"}") {
						return true
					}
				}
			}
		}
	}
	return false
}

// assertionDivisor returns the declared unit divisor of a total assertion,
// or nil when it converts nothing.
func assertionDivisor(a engine.RuleAssertion) *big.Rat {
	if a.DivideBy <= 0 || a.Metric == "count" {
		return nil
	}
	d := new(big.Rat)
	if d.SetFloat64(a.DivideBy) == nil {
		return nil
	}
	return d
}

// resultUnits are the Chinese magnitude units a result field may be stated in,
// longest first so 「百万」 is not read as 「万」.
var resultUnits = []struct {
	word    string
	divisor int64
}{{"百万", 1_000_000}, {"千万", 10_000_000}, {"亿", 100_000_000}, {"万", 10_000}, {"千", 1_000}}

// impliedResultUnit reads the magnitude unit a total assertion states for its
// result, first from the result field name, then from the description, and
// returns the unit with its divisor; nil when none is stated.
func impliedResultUnit(a engine.RuleAssertion) (string, *big.Rat) {
	for _, text := range []string{a.ResultField, a.Description} {
		for _, u := range resultUnits {
			if strings.Contains(text, u.word) {
				return u.word, big.NewRat(u.divisor, 1)
			}
		}
	}
	return "", nil
}

func ratClose(a, b *big.Rat) bool {
	if a.Cmp(b) == 0 {
		return true
	}
	diff := new(big.Rat).Sub(a, b)
	diff.Abs(diff)
	scale := new(big.Rat).Abs(b)
	if scale.Cmp(big.NewRat(1, 1)) < 0 {
		scale = big.NewRat(1, 1)
	}
	return diff.Cmp(new(big.Rat).Mul(scale, big.NewRat(1, 1_000_000_000))) <= 0
}

func firstRow(rows []body) []body {
	if len(rows) == 0 {
		return nil
	}
	return rows[:1]
}

// sampleRowList formats the first few row numbers, with an ellipsis when more.
func sampleRowList(rows []int) string {
	parts := make([]string, 0, verificationSampleRows)
	for i, r := range rows {
		if i == verificationSampleRows {
			parts = append(parts, "…")
			break
		}
		parts = append(parts, strconv.Itoa(r))
	}
	return strings.Join(parts, "、")
}

// wording 判断未通过项是结论的写法问题，改写文字即可；其余是加工问题，需要重新加工。
// 两类混为一谈会让智能体反复重做本来正确的加工。
func (f verificationIssue) wording() bool {
	return strings.HasPrefix(f.Code, "STATEMENT_") || f.Code == ruleWordingCode || f.Code == renderStyleCode
}

// gateFeedback turns verification failures into the feedback returned to the
// agent when its conclusion submission is held back.
func (r verificationReport) gateFeedback() string {
	var b strings.Builder
	b.WriteString("结论表述与规则不符，结论暂不交付。平台按数据判定了每个对象应命中的规则分支，请逐条修正对应对象的表述（关键词、数值、正负号、红色标注、对象顺序），数值须取自已有结果或 compute，然后重新提交结论：")
	for i, f := range r.Failures {
		if i == 10 {
			fmt.Fprintf(&b, "\n…另有 %d 项未通过", len(r.Failures)-10)
			break
		}
		b.WriteString("\n- ")
		b.WriteString(f.Message)
	}
	// A per-object checklist: an object's problems are often spread over
	// several rules, and fixing them together avoids another round.
	if list := objectChecklist(r.Failures); list != "" {
		b.WriteString("\n\n按对象汇总（请一次改全，修改后逐项自查再提交）：")
		b.WriteString(list)
	}
	return b.String()
}

// objectChecklistPattern takes the object and the problem out of a
// statement failure message (see checkConclusionStatements).
var objectChecklistPattern = regexp.MustCompile(`（对象「([^」]+)」）未通过：(.+)$`)

// objectChecklist groups statement failures by object, in first-seen order,
// one line per object. It returns "" when fewer than two failures name an
// object, since the list above already says it all.
func objectChecklist(failures []verificationIssue) string {
	var order []string
	items := map[string][]string{}
	n := 0
	for _, f := range failures {
		m := objectChecklistPattern.FindStringSubmatch(f.Message)
		if m == nil {
			continue
		}
		if _, ok := items[m[1]]; !ok {
			order = append(order, m[1])
		}
		// Keep the problem itself; the closest-text hint is long and is
		// already in the list above.
		problem := m[2]
		if i := strings.Index(problem, "（最接近的表述"); i > 0 {
			problem = problem[:i]
		}
		items[m[1]] = append(items[m[1]], problem)
		n++
	}
	if n < 2 {
		return ""
	}
	var b strings.Builder
	for _, o := range order {
		fmt.Fprintf(&b, "\n- 「%s」：%s", o, strings.Join(items[o], "；"))
	}
	return b.String()
}

// anyRowMatches 判断源数据中是否有任意一行满足断言的逐行条件。断言条件在整个数据集上都不成立时，
// 该断言写错了字段或取值，而不是加工结果有问题（见 unsatisfiable）。
func anyRowMatches(src conclusionDatasetInput, matches func(row int) bool) bool {
	for row := 1; row <= len(src.Rows); row++ {
		if matches(row) {
			return true
		}
	}
	return false
}
