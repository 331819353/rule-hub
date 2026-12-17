package platform

// Rule ingestion: admitting the row assertions of polished logic cards.
//
// The polisher writes assertions together with the cards it polishes, so a
// misreading of a rule shows up in both and goes unnoticed. Admission adds
// three independent checks, in an automatic loop:
//
//  1. An independent assertion author (a separate model call) writes the
//     assertions from the rule text and the field dictionary alone: it never
//     sees the polisher's assertions or any data.
//  2. Boundary data: rows are generated on both sides of every threshold and
//     value the assertions mention (one factor at a time), with amounts that
//     make every subset sum distinct.
//  3. Mutation testing: the reading of the rule is implemented on that data
//     (the reference), then deliberately broken — a comparison flipped
//     (> to >=, = to !=), a threshold moved one step inward (> 1000 to
//     > 1001, silently dropping valid rows), a condition or an exclusion
//     dropped, no filter, an empty result. Admissible assertions pass the reference and fail the
//     broken implementations (kill the mutants).
//
// The author's reading is also compared row by row with the polisher's.
// Assertions that fail their own reference, readings that disagree and
// mutants that survive go back to the author with the concrete rows as
// feedback, at most qualifyMaxRounds times. What is finally admitted:
//
//	qualified / weak  the author's assertions (weak: some mutants survive and
//	                  the author kept them deliberately)
//	disputed          the polisher's assertions when they pass their own
//	                  boundary and mutation tests (none otherwise), and a
//	                  validation note asking the owner to clarify the rule
//	invalid           likewise the polisher's assertions when they hold
//	unavailable       the polisher's assertions, mutation-tested on their own
//	                  (the author could not be reached)

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"time"

	"rulehub/internal/engine"
)

// Limits of assertion admission.
const (
	qualifyMaxBoundaryRows = 60
	qualifyMaxRounds       = 3 // author attempts per card
	qualifyMaxListed       = 6 // survivors / disagreements kept per record
	assertionAuthorBudget  = 150 * time.Second
	qualifyTotalBudget     = 6 * time.Minute
)

// assertionAuthorSystemPrompt instructs the independent assertion author. It
// mirrors the polisher's assertion rules so both readings are comparable.
const assertionAuthorSystemPrompt = `你是规则断言编写者。输入是一组已经润色好的业务逻辑规则（只有规则文字）、各数据集的字段字典和本次请求的参数说明（parameters）。规则提到「分析月份」「当前工厂」等请求参数时，条件值写 {param:参数编码}（日期参数可用 {param:编码.year} 等），不要写参数的名称或示例值。你的任务是只根据规则文字，为每条规则写出用于核对数据加工是否符合规则原意的断言。你看不到任何数据，也看不到其他人写的断言。

只输出 JSON：{"cards":[{"id":"规则编号","assertions":[断言…],"notes":"可选：说明为什么没有写某类断言"}]}

断言格式：{"kind":"rows_match|rows_exclude|covers|total","datasetId":"该规则适用的数据集ID","description":"一句业务描述","conditions":[{"field":"字段原值","op":"运算符","value":值}],"match":"all|any","resultField":"total：结果中的合计列名","sourceField":"total：被求和的字段","metric":"sum|count"}
- op 取 eq、ne、gt、gte、lt、lte、in、not_in、contains、not_contains、starts_with、ends_with、is_null、is_not_null；in/not_in 的 value 为数组；field 必须是该数据集字段字典中的 field 原值。
- rows_match：参与结果的每一行原始数据都满足 conditions（规则的筛选口径，如「只统计已结案工单」）。比率、占比、达标率中定义分子的条件（如「及格指成绩不低于60分」「准时指妥投不晚于承诺时间」）不是筛选口径：不满足它的行仍在分母中参与结果，不要写成 rows_match 或 rows_exclude；只有决定分母范围的条件才是筛选口径。
- rows_exclude：参与结果的原始数据都不满足 conditions（规则的排除要求，如「排除测试工单」）。
- covers：输入中满足 conditions 的原始数据都必须纳入结果（规则要求全部纳入时；规则含取前 N、排名取前几、抽样时不要写；规则按对象整体排除——如「任一科缺考的学生不参与」——时，单行条件说不清哪些行应纳入，也不要写）。
- total：结果列 resultField 的合计等于满足 conditions 的原始数据按 sourceField 求和（或 metric=count 计数）。只用于能直接相加的金额与数量，比率、占比、平均值不要写 total。当数据集含多个期间（见期间字段 sampleValues）而本条规则只汇总某一指定期间（如「汇总 2026-10 当期整体营业收入合计」，本条规则不计算跨期同比/环比）时，该指定期间也是筛选口径，rows_match、covers 和 total 的 conditions 都必须包含该期间条件（如 periodYm eq "2026-10"），不要漏写期间条件把历史同期数据混入合计；只有本条规则自身需要同时读取当期与同期计算同比/环比时，才不限制为单一期间。
- 阈值、比较方向（大于还是大于等于、低于还是不高于）、包含还是排除，严格按规则文字；文字没有说清时不写该条，在 notes 中说明。
- 不要添加规则文字没有要求的数据质量条件：例如「字段不为空」「分母大于 0」「金额大于 0」，规则原文明确写出时才写。数据缺失、除零由平台另行处理。
- 规则没有筛选、排除或汇总口径（例如只规定文案或颜色）时，assertions 为空数组。
- 每条规则在每个数据集上 0–6 条断言。

如果收到平台的核对反馈：反馈列出了按你的断言判断有问题的具体数据行。请重新逐字阅读规则文字，判断哪种理解符合规则，然后输出该规则修正后的完整断言；你确认原断言符合规则时，原样输出并在 notes 中说明理由。`

// qualifyCard is one logic card under admission.
type qualifyCard struct {
	ID       string   `json:"id"`
	Title    string   `json:"title"`
	Text     string   `json:"instruction"`
	Datasets []string `json:"datasets"`
	index    int
}

// qualifyRuleAssertions runs admission over the polished result in place:
// card assertions are replaced by the admitted ones and the records are
// stored in result.AssertionQualification. author is nil when no
// independent author is configured.
// params are the request parameters (code, type, example value), so the
// author writes {param:…} where the rule means the requested value.
func qualifyRuleAssertions(ctx context.Context, result *engine.RuleOptimization, fields map[string]optimizationDataset, params []body, author assertionAuthor, activity func(piActivity) error) {
	ctx, cancel := context.WithTimeout(ctx, qualifyTotalBudget)
	defer cancel()
	var cards []qualifyCard
	for i := range result.LogicCards {
		card := &result.LogicCards[i]
		qc := qualifyCard{ID: "L" + strconv.Itoa(i+1), Title: card.Title, Text: card.Instruction, index: i}
		for id, ds := range fields {
			if card.AppliesToDataset(id) && ds.Unavailable == "" {
				qc.Datasets = append(qc.Datasets, id)
			}
		}
		slices.Sort(qc.Datasets)
		if len(qc.Datasets) > 0 {
			cards = append(cards, qc)
		}
	}
	if len(cards) == 0 {
		return
	}
	notify := func(msg string) {
		if activity != nil {
			_ = activity(piActivity{Stage: "validating", Message: msg})
		}
	}

	// Round 1: every card; later rounds: the cards that got feedback.
	readings := map[string][]engine.RuleAssertion{} // card id → author's assertions
	rounds := map[string]int{}
	authored := false
	feedback := map[string][]string{}
	pending := cards
	for round := 1; round <= qualifyMaxRounds && len(pending) > 0 && author != nil; round++ {
		if round == 1 {
			notify(fmt.Sprintf("正在由独立断言编写者仅依据规则原文为 %d 条逻辑规则编写断言。", len(pending)))
		} else {
			notify(fmt.Sprintf("边界数据与变异测试发现 %d 条规则的断言需要修正，正在进行第 %d 轮重写。", len(pending), round))
		}
		out, err := author.author(ctx, pending, fields, params, feedback, readings)
		if err != nil {
			slog.WarnContext(ctx, "assertion author failed", "round", round, "error", err)
			break
		}
		authored = true
		for _, c := range pending {
			readings[c.ID] = out[c.ID]
			rounds[c.ID] = round
		}
		// Qualify and collect feedback for the next round.
		feedback = map[string][]string{}
		var next []qualifyCard
		for _, c := range pending {
			for _, ds := range c.Datasets {
				mine, theirs, _ := reconcileGuards(onDataset(readings[c.ID], ds), onDataset(result.LogicCards[c.index].Assertions, ds))
				q, fb := qualifyReading(fields[ds], ds, mine, theirs)
				// A weak reading gets one chance to add coverage; disputes
				// and invalid assertions get every round.
				if len(fb) > 0 && (q.Status != engine.QualificationWeak || round == 1) {
					feedback[c.ID] = append(feedback[c.ID], fb...)
				}
			}
			if len(feedback[c.ID]) > 0 {
				next = append(next, c)
			}
		}
		pending = next
	}

	// Admit per card and dataset.
	var records []engine.AssertionQualification
	for _, c := range cards {
		card := &result.LogicCards[c.index]
		polished := card.Assertions
		var admitted []engine.RuleAssertion
		for _, ds := range c.Datasets {
			// Guards only one reading adds (non-null, > 0) are not part of
			// the rule text; they are removed before comparing.
			mine, theirs, stripped := reconcileGuards(onDataset(readings[c.ID], ds), onDataset(polished, ds))
			var q engine.AssertionQualification
			switch {
			case !authored:
				if len(theirs) == 0 {
					continue
				}
				q, _ = qualifyReading(fields[ds], ds, theirs, nil)
				q.Source, q.Note = "polisher", "独立断言编写者不可用，仅对润色断言做了边界与变异测试"
				if q.Status != engine.QualificationInvalid {
					admitted = append(admitted, theirs...)
				}
				q.Status = engine.QualificationUnavailable
			case len(mine) == 0 && len(theirs) == 0:
				continue
			case len(mine) == 0:
				// The author found nothing checkable in the rule text; the
				// polisher's assertions stay only when they hold on their own.
				q, _ = qualifyReading(fields[ds], ds, theirs, nil)
				q.Source, q.Rounds = "polisher", rounds[c.ID]
				q.Note = "独立断言编写者认为规则原文没有可核对的筛选口径，保留经边界与变异测试的润色断言"
				if q.Status != engine.QualificationInvalid {
					admitted = append(admitted, theirs...)
				}
			default:
				q, _ = qualifyReading(fields[ds], ds, mine, theirs)
				q.Source, q.Rounds = "independent", rounds[c.ID]
				if len(stripped) > 0 {
					q.Note = "已去除规则原文未要求、仅一方添加的数据质量条件：" + strings.Join(stripped, "、")
				}
				switch q.Status {
				case engine.QualificationQualified, engine.QualificationWeak:
					admitted = append(admitted, mine...)
				default:
					// Disputed or invalid after every rewrite: keep the
					// polisher's assertions when they hold on their own, so a
					// card never falls back to agent-declared assertions
					// (which are weaker) because admission could not decide.
					fallback := q.Status == engine.QualificationDisputed && len(theirs) > 0
					if fallback {
						if own, _ := qualifyReading(fields[ds], ds, theirs, nil); own.Status == engine.QualificationInvalid {
							fallback = false
						}
					}
					if fallback {
						admitted = append(admitted, theirs...)
						q.Source = "polisher"
					}
					if q.Status == engine.QualificationDisputed && len(result.ValidationNotes) < 20 {
						action := "本数据集暂不生成行断言"
						if fallback {
							action = "暂按润色时的理解核对"
						}
						result.ValidationNotes = append(result.ValidationNotes, clipBytes(fmt.Sprintf("规则「%s」的筛选口径存在两种理解（%s），%s，请确认规则表述。", card.Title, strings.Join(q.Disagreements[:min(2, len(q.Disagreements))], "；"), action), 600))
					}
					if !fallback && q.Status == engine.QualificationInvalid && len(theirs) > 0 {
						if own, _ := qualifyReading(fields[ds], ds, theirs, nil); own.Status != engine.QualificationInvalid {
							admitted = append(admitted, theirs...)
							q.Source = "polisher"
						}
					}
				}
			}
			q.Card, q.CardTitle, q.DatasetID = c.ID, card.Title, ds
			records = append(records, q)
		}
		for i := range admitted {
			admitted[i].ID = "a" + strconv.Itoa(i+1)
		}
		if len(admitted) == 0 {
			admitted = nil
		}
		card.Assertions = admitted
	}
	result.AssertionQualification = records
}

// isGuardCondition reports whether a condition is a data-quality guard a
// reader tends to add on its own: a field must be present (is_not_null, not
// empty text) or a number must not be zero or negative (> 0, >= 0, != 0).
func isGuardCondition(c engine.AssertionCondition) bool {
	op, _ := normalizeFilterOp(c.Op)
	switch op {
	case "is_not_null":
		return true
	case "ne":
		if cellText(c.Value) == "" {
			return true
		}
	}
	switch op {
	case "gt", "gte", "ne":
		if rat, ok := parseMCPRat(c.Value); ok && rat.Sign() == 0 {
			return true
		}
	}
	return false
}

// conditionKey identifies a condition by field, operator and value.
func conditionKey(c engine.AssertionCondition) string {
	op, _ := normalizeFilterOp(c.Op)
	return strings.ToUpper(strings.TrimSpace(c.Field)) + "\x00" + op + "\x00" + canonicalKeyString(c.Value)
}

// reconcileGuards removes guard conditions that only one of two readings
// has: the rule text did not ask for them (otherwise both would carry
// them), and they would make the readings disagree only on degenerate rows
// (empty keys, zero amounts) and reject correct implementations. Guards
// both readings share stay. Assertions left without conditions are dropped
// unless their kind needs none (total, covers). stripped describes what
// was removed.
func reconcileGuards(a, b []engine.RuleAssertion) ([]engine.RuleAssertion, []engine.RuleAssertion, []string) {
	keys := func(as []engine.RuleAssertion) map[string]bool {
		m := map[string]bool{}
		for _, x := range as {
			for _, c := range x.Conditions {
				m[conditionKey(c)] = true
			}
		}
		return m
	}
	if len(a) == 0 || len(b) == 0 {
		return a, b, nil
	}
	ka, kb := keys(a), keys(b)
	var stripped []string
	strip := func(as []engine.RuleAssertion, other map[string]bool) []engine.RuleAssertion {
		out := make([]engine.RuleAssertion, 0, len(as))
		for _, x := range as {
			kept := make([]engine.AssertionCondition, 0, len(x.Conditions))
			for _, c := range x.Conditions {
				if isGuardCondition(c) && !other[conditionKey(c)] {
					op, _ := normalizeFilterOp(c.Op)
					if text := condText(c, op); !slices.Contains(stripped, text) {
						stripped = append(stripped, text)
					}
					continue
				}
				kept = append(kept, c)
			}
			if len(kept) == 0 && len(x.Conditions) > 0 && (x.Kind == engine.AssertionRowsMatch || x.Kind == engine.AssertionRowsExclude) {
				continue
			}
			x.Conditions = kept
			out = append(out, x)
		}
		return out
	}
	return strip(a, kb), strip(b, ka), stripped
}

// onDataset returns the assertions of one dataset.
func onDataset(as []engine.RuleAssertion, ds string) []engine.RuleAssertion {
	var out []engine.RuleAssertion
	for _, a := range as {
		if a.DatasetID == ds {
			out = append(out, a)
		}
	}
	return out
}

// selectionClause is one part of a reading's row selection: the rows must
// (or, negated, must not) satisfy the conditions.
type selectionClause struct {
	conds  []engine.AssertionCondition
	any    bool
	negate bool
}

// readingClauses derives the row selection a set of assertions implies:
// rows_match clauses, negated rows_exclude clauses; without either, the
// minimal selection covers (or, failing that, totals) require.
func readingClauses(as []engine.RuleAssertion) ([]selectionClause, bool) {
	var clauses []selectionClause
	for _, a := range as {
		anyMatch := strings.EqualFold(strings.TrimSpace(a.Match), "any")
		switch a.Kind {
		case engine.AssertionRowsMatch:
			clauses = append(clauses, selectionClause{conds: a.Conditions, any: anyMatch})
		case engine.AssertionRowsExclude:
			clauses = append(clauses, selectionClause{conds: a.Conditions, any: anyMatch, negate: true})
		}
	}
	if len(clauses) > 0 {
		return clauses, false
	}
	// Minimal selection: rows some covers (or total) assertion names. An
	// unconditional one selects everything.
	for _, kind := range []string{engine.AssertionCovers, engine.AssertionTotal} {
		var alts []engine.AssertionCondition
		found := false
		for _, a := range as {
			if a.Kind != kind {
				continue
			}
			found = true
			if len(a.Conditions) == 0 || strings.EqualFold(a.Match, "any") || len(a.Conditions) == 1 {
				if len(a.Conditions) == 0 {
					return nil, true
				}
				alts = append(alts, a.Conditions...)
				continue
			}
			// An all-of covers: keep it as its own clause.
			clauses = append(clauses, selectionClause{conds: a.Conditions})
		}
		if found {
			if len(alts) > 0 {
				clauses = append(clauses, selectionClause{conds: alts, any: true})
			}
			return clauses, true
		}
	}
	return nil, false
}

// clauseSelector compiles clauses into a row predicate over src.
func clauseSelector(src conclusionDatasetInput, clauses []selectionClause) (func(row body) bool, error) {
	type compiled struct {
		conds  []compiledCondition
		any    bool
		negate bool
	}
	cs := make([]compiled, 0, len(clauses))
	for _, c := range clauses {
		conds, err := compileAssertionConditions(src, c.conds)
		if err != nil {
			return nil, err
		}
		cs = append(cs, compiled{conds: conds, any: c.any, negate: c.negate})
	}
	return func(row body) bool {
		for _, c := range cs {
			if matchConditions(row, c.conds, c.any) == c.negate {
				return false
			}
		}
		return true
	}, nil
}

// qualifyReading tests one reading (the assertions of one card on one
// dataset) on boundary data and mutants, and compares it with another
// reading of the same rule when given. It returns the record and the
// feedback for the author (empty when nothing needs a rewrite).
func qualifyReading(ds optimizationDataset, datasetID string, mine, other []engine.RuleAssertion) (engine.AssertionQualification, []string) {
	q := engine.AssertionQualification{DatasetID: datasetID, Status: engine.QualificationQualified}
	src := boundaryDataset(ds, datasetID, mine, other)
	q.BoundaryRows = len(src.Rows)
	// Text values must be values the field actually takes, when those are
	// known: a guessed spelling (是 for Y) selects nothing in real data.
	if msgs := unknownConditionValues(ds, mine); len(msgs) > 0 {
		q.Status = engine.QualificationInvalid
		for _, m := range msgs {
			q.Survivors = appendCapped(q.Survivors, m)
		}
		return q, msgs
	}
	clauses, _ := readingClauses(mine)
	sel, err := clauseSelector(src, clauses)
	if err != nil {
		q.Status, q.Note = engine.QualificationInvalid, err.Error()
		return q, []string{"断言无法在字段字典上求值：" + err.Error()}
	}
	var feedback []string

	// The reference must pass.
	ref := selectedRows(src, sel)
	refImpl := implementReading(src, ref, mine)
	for _, a := range mine {
		if r := evaluateAssertion(a, src, refImpl); r.Status == assertionFailed {
			q.Status = engine.QualificationInvalid
			msg := fmt.Sprintf("断言「%s」与同一规则的其他断言相互矛盾：按这些断言实现时它不成立（%s）", a.Description, r.Detail)
			q.Survivors = appendCapped(q.Survivors, msg)
			feedback = append(feedback, msg)
		}
	}
	if q.Status == engine.QualificationInvalid {
		return q, feedback
	}

	// Mutants.
	for _, m := range mutateClauses(clauses) {
		msel, err := clauseSelector(src, m.clauses)
		if err != nil {
			continue
		}
		rows := selectedRows(src, msel)
		if m.all {
			rows = allRows(src)
		}
		if m.none {
			rows = nil
		}
		if slices.Equal(rows, ref) {
			q.Equivalent++
			continue
		}
		q.Mutants++
		impl := implementReading(src, rows, mine)
		killed := false
		for _, a := range mine {
			if evaluateAssertion(a, src, impl).Status == assertionFailed {
				killed = true
				break
			}
		}
		if killed {
			q.Killed++
		} else {
			q.Survivors = appendCapped(q.Survivors, m.text)
		}
	}
	// Any surviving mutant is a broken implementation the verification gate
	// would let through.
	if q.Killed < q.Mutants {
		q.Status = engine.QualificationWeak
		feedback = append(feedback, fmt.Sprintf("以下错误实现无法被现有断言发现：%s。若规则要求满足条件的数据必须全部纳入，请补充 covers（规则要求汇总金额或数量时补充 total）；若规则确实不要求，请保持断言不变并在 notes 中说明。", strings.Join(q.Survivors, "；")))
	}

	// Agreement with the other reading, row by row.
	if len(other) > 0 {
		oclauses, _ := readingClauses(other)
		if osel, err := clauseSelector(src, oclauses); err == nil && len(oclauses) > 0 && len(clauses) > 0 {
			var lines []string
			for i, row := range src.Rows {
				a, b := sel(row), osel(row)
				if a == b {
					continue
				}
				verdict := "按你的断言应纳入，另一种理解应排除"
				if !a {
					verdict = "按你的断言应排除，另一种理解应纳入"
				}
				line := fmt.Sprintf("数据行（%s）%s", describeBoundaryRow(src, i, mine, other), verdict)
				q.Disagreements = appendCapped(q.Disagreements, line)
				lines = append(lines, line)
			}
			if len(lines) > 0 {
				q.Status = engine.QualificationDisputed
				feedback = append(feedback, "对以下边界数据，你的断言与对同一规则的另一种理解结论不同，请对照规则原文确认："+strings.Join(lines[:min(len(lines), qualifyMaxListed)], "；"))
			}
		}
	}
	return q, feedback
}

// knownValuesLimit bounds the value sets treated as complete: an enum, or
// sample values of a field with few distinct values (flags, statuses).
const knownValuesLimit = 12

// unknownConditionValues lists text condition values (eq, ne, in, not_in)
// that are not among the field's known values. Placeholders ({param:…},
// {ctx:…}) and fields without a small known value set are not checked.
func unknownConditionValues(ds optimizationDataset, as []engine.RuleAssertion) []string {
	known := knownFieldValues(ds)
	var out []string
	for _, a := range as {
		for _, c := range a.Conditions {
			vals, ok := known[c.Field]
			if !ok {
				continue
			}
			op, _ := normalizeFilterOp(c.Op)
			if op != "eq" && op != "ne" && op != "in" && op != "not_in" {
				continue
			}
			candidates := []any{c.Value}
			if list, isList := c.Value.([]any); isList {
				candidates = list
			}
			for _, v := range candidates {
				text := cellText(v)
				if text == "" || strings.Contains(text, "{") {
					continue
				}
				if _, numeric := parseMCPRat(v); numeric {
					continue
				}
				if !slices.Contains(vals, text) {
					out = append(out, fmt.Sprintf("条件「%s」的取值「%s」不是字段 %s 的取值（已知取值：%s），请改用字段实际取值", condText(c, op), text, c.Field, strings.Join(vals, "、")))
				}
			}
		}
	}
	return out
}

// knownFieldValues maps each field with a small complete value set (an
// enum, or at most knownValuesLimit sample values) to those values.
func knownFieldValues(ds optimizationDataset) map[string][]string {
	known := map[string][]string{}
	for _, f := range ds.Fields {
		var vals []string
		for _, e := range f.Enum {
			vals = append(vals, cellText(e))
		}
		if len(vals) == 0 {
			vals = f.SampleValues
		}
		if len(vals) > 0 && len(vals) <= knownValuesLimit {
			known[f.Field] = vals
		}
	}
	return known
}

// appendCapped appends while the list is shorter than qualifyMaxListed.
func appendCapped(list []string, s string) []string {
	if len(list) < qualifyMaxListed {
		list = append(list, s)
	}
	return list
}

// selectedRows lists the 1-based rows of src the predicate selects.
func selectedRows(src conclusionDatasetInput, sel func(body) bool) []int {
	var out []int
	for i, r := range src.Rows {
		if sel(r) {
			out = append(out, i+1)
		}
	}
	return out
}

// allRows lists every 1-based row of src.
func allRows(src conclusionDatasetInput) []int {
	out := make([]int, len(src.Rows))
	for i := range out {
		out[i] = i + 1
	}
	return out
}

// implementReading builds the processed dataset an implementation selecting
// rows would produce: the rows themselves, plus each total assertion's
// result column carrying the row's contribution, so its sum is the
// implementation's total.
func implementReading(src conclusionDatasetInput, rows []int, as []engine.RuleAssertion) *processedDataset {
	p := &processedDataset{ID: "q1", Input: src.ID, Source: src.ID, Columns: slices.Clone(src.Columns),
		Steps: []processedStepLog{{Index: 1, Op: "filter"}}, InputSource: allRows(src)}
	for _, a := range as {
		if a.Kind == engine.AssertionTotal && a.ResultField != "" {
			p.Columns = append(p.Columns, engine.Column{Field: a.ResultField, Label: a.ResultField, Type: "decimal"})
		}
	}
	for _, r := range rows {
		data := body{}
		for k, v := range src.Rows[r-1] {
			data[k] = v
		}
		for _, a := range as {
			if a.Kind != engine.AssertionTotal || a.ResultField == "" {
				continue
			}
			if a.Metric == "count" {
				data[a.ResultField] = "1"
			} else if d := assertionDivisor(a); d != nil {
				// Keep the declared unit, so the implementation's total
				// matches the assertion's converted source sum.
				if v, ok := parseMCPRat(src.Rows[r-1][a.SourceField]); ok {
					data[a.ResultField] = formatRatValue(v.Quo(v, d))
				}
			} else {
				data[a.ResultField] = src.Rows[r-1][a.SourceField]
			}
		}
		p.Rows = append(p.Rows, data)
		p.Lineage = append(p.Lineage, []int{r})
	}
	return p
}

// clauseMutant is one deliberately broken implementation.
type clauseMutant struct {
	clauses   []selectionClause
	all, none bool
	text      string
}

// flippedOps pairs each operator with its boundary or negated variant.
var flippedOps = map[string]string{
	"gt": "gte", "gte": "gt", "lt": "lte", "lte": "lt", "eq": "ne", "ne": "eq",
	"in": "not_in", "not_in": "in", "contains": "not_contains", "not_contains": "contains",
	"is_null": "is_not_null", "is_not_null": "is_null",
}

// mutateClauses lists the mutants of a selection: every condition's
// operator flipped, every numeric threshold moved one step inward, every
// condition of a multi-condition clause dropped, every clause dropped, no
// filter and an empty result.
func mutateClauses(clauses []selectionClause) []clauseMutant {
	clone := func() []selectionClause {
		out := make([]selectionClause, len(clauses))
		for i, c := range clauses {
			out[i] = selectionClause{conds: slices.Clone(c.conds), any: c.any, negate: c.negate}
		}
		return out
	}
	var out []clauseMutant
	for i, c := range clauses {
		for j, cond := range c.conds {
			op, _ := normalizeFilterOp(cond.Op)
			if flip, ok := flippedOps[op]; ok {
				m := clone()
				m[i].conds[j].Op = flip
				out = append(out, clauseMutant{clauses: m, text: fmt.Sprintf("把「%s」写成「%s」", condText(cond, op), condText(cond, flip))})
			}
			if shifted, ok := shiftThreshold(cond, op, c.negate); ok {
				m := clone()
				m[i].conds[j] = shifted
				out = append(out, clauseMutant{clauses: m, text: fmt.Sprintf("把「%s」写成「%s」", condText(cond, op), condText(shifted, op))})
			}
			if len(c.conds) > 1 {
				m := clone()
				m[i].conds = slices.Delete(m[i].conds, j, j+1)
				out = append(out, clauseMutant{clauses: m, text: fmt.Sprintf("漏掉条件「%s」", condText(cond, op))})
			}
		}
		m := clone()
		m = slices.Delete(m, i, i+1)
		verb := "漏掉筛选"
		if c.negate {
			verb = "漏掉排除"
		}
		out = append(out, clauseMutant{clauses: m, text: fmt.Sprintf("%s「%s」", verb, clauseText(c))})
	}
	out = append(out, clauseMutant{all: true, text: "不做任何筛选"}, clauseMutant{none: true, text: "结果为空"})
	return out
}

// shiftThreshold moves a numeric threshold one step towards the inside of
// the selection (> v becomes > v+δ, < v becomes < v-δ; reversed inside an
// exclusion), so the mutant drops the rows just inside the boundary.
func shiftThreshold(c engine.AssertionCondition, op string, negate bool) (engine.AssertionCondition, bool) {
	rat, ok := parseMCPRat(c.Value)
	if !ok {
		return c, false
	}
	delta := big.NewRat(1, 1)
	if !rat.IsInt() {
		delta = big.NewRat(1, 100)
	}
	var up bool
	switch op {
	case "gt", "gte":
		up = true
	case "lt", "lte":
		up = false
	default:
		return c, false
	}
	if negate {
		up = !up
	}
	if !up {
		delta.Neg(delta)
	}
	c.Value = json.Number(formatRatValue(new(big.Rat).Add(rat, delta)))
	return c, true
}

// opWords names operators in business language.
var opWords = map[string]string{
	"eq": "等于", "ne": "不等于", "gt": "大于", "gte": "大于等于", "lt": "小于", "lte": "小于等于",
	"in": "属于", "not_in": "不属于", "contains": "包含", "not_contains": "不包含",
	"starts_with": "开头是", "ends_with": "结尾是", "is_null": "为空", "is_not_null": "不为空",
}

// condText renders a condition with the given operator.
func condText(c engine.AssertionCondition, op string) string {
	word := cmpOr(opWords[op], op)
	if op == "is_null" || op == "is_not_null" {
		return c.Field + " " + word
	}
	return fmt.Sprintf("%s %s %v", c.Field, word, c.Value)
}

// cmpOr returns a when non-empty, else b.
func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// clauseText renders a clause's conditions.
func clauseText(c selectionClause) string {
	parts := make([]string, len(c.conds))
	for i, cond := range c.conds {
		op, _ := normalizeFilterOp(cond.Op)
		parts[i] = condText(cond, op)
	}
	join := " 且 "
	if c.any {
		join = " 或 "
	}
	return strings.Join(parts, join)
}

// describeBoundaryRow renders a boundary row by the fields the readings use.
func describeBoundaryRow(src conclusionDatasetInput, i int, readings ...[]engine.RuleAssertion) string {
	var fields []string
	for _, as := range readings {
		for _, a := range as {
			for _, c := range a.Conditions {
				if !slices.Contains(fields, c.Field) {
					fields = append(fields, c.Field)
				}
			}
		}
	}
	parts := make([]string, 0, len(fields))
	for _, f := range fields {
		v := src.Rows[i][f]
		if v == nil {
			parts = append(parts, f+"=空")
		} else {
			parts = append(parts, fmt.Sprintf("%s=%s", f, cellText(v)))
		}
	}
	return strings.Join(parts, "，")
}

// boundaryDataset generates boundary rows for the conditions of the given
// readings: a base row satisfying the first reading, then the base row with
// one field set to each of its boundary values. Total source fields not
// used in conditions get powers of two, so every subset has its own sum.
func boundaryDataset(ds optimizationDataset, datasetID string, readings ...[]engine.RuleAssertion) conclusionDatasetInput {
	src := conclusionDatasetInput{ID: datasetID, Name: ds.Name}
	numeric := map[string]bool{}
	boolean := map[string]bool{}
	knownVals := knownFieldValues(ds)
	for _, f := range ds.Fields {
		typ := "string"
		switch f.Type {
		case "integer", "decimal", "number", "float", "double":
			typ, numeric[f.Field] = "decimal", true
		case "boolean":
			typ, boolean[f.Field] = "boolean", true
		}
		src.Columns = append(src.Columns, engine.Column{Field: f.Field, Label: f.Label, Type: typ})
	}
	known := map[string]bool{}
	for _, c := range src.Columns {
		known[c.Field] = true
	}
	// Candidate values per condition field, in first-use order.
	var fields []string
	cands := map[string][]any{}
	addCand := func(field string, v any) {
		for _, have := range cands[field] {
			if canonicalKeyString(have) == canonicalKeyString(v) {
				return
			}
		}
		cands[field] = append(cands[field], v)
	}
	var amountFields []string
	var all []engine.AssertionCondition
	for _, as := range readings {
		for _, a := range as {
			all = append(all, a.Conditions...)
			if a.Kind == engine.AssertionTotal && a.Metric != "count" && a.SourceField != "" && !slices.Contains(amountFields, a.SourceField) {
				amountFields = append(amountFields, a.SourceField)
			}
		}
	}
	for _, c := range all {
		if !known[c.Field] {
			// An unknown field: add a column so compilation reports it
			// consistently instead of skipping the condition.
			src.Columns = append(src.Columns, engine.Column{Field: c.Field, Label: c.Field, Type: "string"})
			known[c.Field] = true
		}
		if _, ok := cands[c.Field]; !ok {
			fields = append(fields, c.Field)
		}
		for _, v := range boundaryValuesWithDomain(c, numeric[c.Field], boolean[c.Field], knownVals[c.Field]) {
			addCand(c.Field, v)
		}
	}

	// Base row: for each field, the first candidate that satisfies every
	// condition of the first reading on that field.
	var first []engine.RuleAssertion
	if len(readings) > 0 {
		first = readings[0]
	}
	clauses, _ := readingClauses(first)
	base := body{}
	for _, c := range src.Columns {
		if numeric[c.Field] {
			base[c.Field] = json.Number("1")
		} else {
			base[c.Field] = "值"
		}
	}
	for _, f := range fields {
		base[f] = cands[f][0]
		for _, v := range cands[f] {
			if fieldSatisfies(src, f, v, clauses) {
				base[f] = v
				break
			}
		}
	}
	seen := map[string]bool{}
	add := func(row body) {
		key := rowKey(row, fields)
		if seen[key] || len(src.Rows) >= qualifyMaxBoundaryRows {
			return
		}
		seen[key] = true
		src.Rows = append(src.Rows, row)
	}
	add(base)
	for _, f := range fields {
		for _, v := range cands[f] {
			row := body{}
			for k, x := range base {
				row[k] = x
			}
			row[f] = v
			add(row)
		}
	}
	for _, f := range amountFields {
		if slices.Contains(fields, f) {
			continue
		}
		for i := range src.Rows {
			src.Rows[i][f] = json.Number(new(big.Int).Lsh(big.NewInt(1), uint(i)).String())
		}
	}
	return src
}

// fieldSatisfies reports whether value v of field f satisfies every
// non-negated, all-of clause condition on f (others are not decidable per
// field and are ignored).
func fieldSatisfies(src conclusionDatasetInput, f string, v any, clauses []selectionClause) bool {
	for _, c := range clauses {
		if c.any {
			continue
		}
		for _, cond := range c.conds {
			if cond.Field != f {
				continue
			}
			op, ok := normalizeFilterOp(cond.Op)
			if !ok {
				continue
			}
			if matchMCPFilter(v, op, cond.Value) == c.negate {
				return false
			}
		}
	}
	return true
}

// boundaryValues lists the values on both sides of one condition without known domain hints.
func boundaryValues(c engine.AssertionCondition, numericField bool) []any {
	return boundaryValuesWithDomain(c, numericField, false, nil)
}

// boundaryValuesWithDomain lists the values on both sides of one condition,
// constraining low-cardinality text or boolean fields to their known domain.
func boundaryValuesWithDomain(c engine.AssertionCondition, numericField, boolField bool, known []string) []any {
	op, _ := normalizeFilterOp(c.Op)
	var values []any
	if list, ok := c.Value.([]any); ok {
		values = list
	} else if c.Value != nil {
		values = []any{c.Value}
	}
	var out []any
	switch op {
	case "is_null", "is_not_null":
		if numericField {
			return []any{nil, json.Number("1")}
		}
		if boolField {
			return []any{nil, true}
		}
		return []any{nil, "有值"}
	}
	if boolField && (op == "eq" || op == "ne" || op == "in" || op == "not_in") {
		return []any{true, false}
	}
	useKnownDomain := !numericField && len(known) >= 2 && (op == "eq" || op == "ne" || op == "in" || op == "not_in")
	for _, v := range values {
		if rat, ok := parseMCPRat(v); ok && (numericField || op == "gt" || op == "gte" || op == "lt" || op == "lte") {
			delta := big.NewRat(1, 1)
			if !rat.IsInt() {
				delta = big.NewRat(1, 100)
			}
			for _, d := range []*big.Rat{new(big.Rat).Neg(delta), new(big.Rat), delta} {
				out = append(out, json.Number(formatRatValue(new(big.Rat).Add(rat, d))))
			}
			continue
		}
		text := cellText(v)
		switch op {
		case "contains", "not_contains":
			out = append(out, "前"+text+"后", "无关值")
		case "starts_with":
			out = append(out, text+"尾", "无关值")
		case "ends_with":
			out = append(out, "首"+text, "无关值")
		default:
			out = append(out, text)
		}
	}
	if useKnownDomain {
		for _, kv := range known {
			out = append(out, kv)
		}
		return out
	}
	if numericField {
		out = append(out, json.Number("-999999"))
	} else {
		out = append(out, "其他值")
	}
	return out
}

// assertionAuthor writes assertions for cards from their rule text alone.
// feedback holds platform findings per card id, previous the card's
// assertions of the last round.
type assertionAuthor interface {
	author(ctx context.Context, cards []qualifyCard, fields map[string]optimizationDataset, params []body, feedback map[string][]string, previous map[string][]engine.RuleAssertion) (map[string][]engine.RuleAssertion, error)
}

// author implements assertionAuthor with the polisher's model endpoint and a
// separate prompt: the request carries only the rule text and the field
// dictionary.
func (p *rulePolisher) author(ctx context.Context, cards []qualifyCard, fields map[string]optimizationDataset, params []body, feedback map[string][]string, previous map[string][]engine.RuleAssertion) (map[string][]engine.RuleAssertion, error) {
	dsFields := map[string]optimizationDataset{}
	for _, c := range cards {
		for _, ds := range c.Datasets {
			dsFields[ds] = fields[ds]
		}
	}
	input := body{"cards": cards, "datasetFields": dsFields, "parameters": params}
	user, err := json.Marshal(input)
	if err != nil {
		return nil, err
	}
	var followups []string
	if len(feedback) > 0 {
		review := make([]body, 0, len(feedback))
		for _, c := range cards {
			if fb := feedback[c.ID]; len(fb) > 0 {
				review = append(review, body{"id": c.ID, "yourAssertions": previous[c.ID], "findings": fb})
			}
		}
		encoded, _ := json.Marshal(review)
		followups = append(followups, "平台用边界数据与变异测试核对了你上一轮的断言，以下规则需要复查（只输出这些规则）："+string(encoded))
	}
	requestID, _ := ctx.Value(piRequestIDKey{}).(string)
	callCtx, cancel := context.WithTimeout(ctx, assertionAuthorBudget)
	defer cancel()
	raw, err := p.chat(callCtx, requestID, assertionAuthorSystemPrompt, string(user), followups, true)
	if err != nil {
		return nil, err
	}
	var parsed struct {
		Cards []struct {
			ID         string                 `json:"id"`
			Assertions []engine.RuleAssertion `json:"assertions"`
		} `json:"cards"`
	}
	if err := json.Unmarshal([]byte(stripJSONCodeFence(raw)), &parsed); err != nil {
		return nil, fmt.Errorf("assertion author output: %w", err)
	}
	// Reuse the polisher's sanitizing (field resolution, scope, totals on
	// ratios) on a scratch optimization holding only the authored cards.
	byID := map[string]qualifyCard{}
	for _, c := range cards {
		byID[c.ID] = c
	}
	out := map[string][]engine.RuleAssertion{}
	for _, pc := range parsed.Cards {
		c, ok := byID[strings.TrimSpace(pc.ID)]
		if !ok {
			continue
		}
		scratch := engine.RuleOptimization{LogicCards: []engine.RuleCard{{Title: c.Title, Instruction: c.Text,
			RuleDatasetScope: engine.RuleDatasetScope{DatasetIDs: c.Datasets}, Assertions: pc.Assertions}}}
		valid := scratch.LogicCards[0].Assertions[:0]
		for _, a := range scratch.LogicCards[0].Assertions {
			if a.Valid() {
				valid = append(valid, a)
			}
		}
		scratch.LogicCards[0].Assertions = valid
		sanitizeRuleAssertions(&scratch, fields)
		out[c.ID] = scratch.LogicCards[0].Assertions
	}
	return out, nil
}
