package platform

// Rule ingestion for statement assertions (表述断言). The polisher writes
// the statements — branch groups, conditions, keywords, figures — together
// with the cards, so a misread branch condition would go unnoticed. Admission
// checks the decision logic independently, in an automatic loop:
//
//  1. Independent reading: a separate model call sees only the rule text,
//     the field dictionary and the parameters, and writes the branch logic
//     (groups, priorities, when conditions, output or not). It never sees
//     the polisher's statements.
//  2. Sampled data: rows are generated around every threshold the two
//     readings' conditions mention (one factor at a time from a base row,
//     plus seeded random combinations), and the real expression evaluator
//     decides which branch each reading picks on every row.
//  3. Comparison: the readings agree when one's branch partition refines the
//     other's (a coarser or finer split of the same decision is fine); rows
//     that one reading puts together and the other separates, both ways, are
//     disagreements — a shifted threshold, a reversed comparison, a missing
//     condition.
//  4. Gaps: rows where a branch group of the polisher's statements picks no
//     branch (the rule's "otherwise" is not written, so nothing is checked).
//  5. Mutation: for each group, the conclusion writing branch B where branch
//     A is due. The statement check must catch it — A's keywords missing,
//     A's forbidden or absent words present, or A's figures different.
//
// Disagreements, gaps and surviving mutants go to a reviser (the polisher's
// model and prompt) with the concrete rows; its revision is adopted only when
// it scores better and still covers every object. Otherwise the polisher's
// statements stay and the finding becomes a validation note.

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math/big"
	"math/rand"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"rulehub/internal/engine"
)

// Limits of statement admission.
const (
	stmtRandomRows        = 300
	stmtMaxRevisions      = 2
	stmtMaxListed         = 6
	stmtQualifyBudget     = 8 * time.Minute
	statementReviseBudget = 240 * time.Second
)

// statementAuthorSystemPrompt instructs the independent reader of the
// branch logic.
const statementAuthorSystemPrompt = `你是规则判定逻辑的独立阅读者。输入是一组已经润色好的业务逻辑规则（只有规则文字）、各数据集的字段字典和本次请求的参数说明。你的任务是只根据规则文字，写出每条规则「对每个对象按什么条件输出哪种表述」的判定逻辑。你看不到任何数据，也看不到其他人写的断言。

只输出 JSON：{"cards":[{"id":"规则编号","branches":[{"group":"分组名","priority":1,"when":"条件表达式","expect":"present|absent","description":"该分支输出什么（一句话）"}],"notes":"可选"}]}

- 同一 group 内的分支互斥，按 priority 从小到大取第一个 when 成立的分支；when 留空表示兜底（只能放在该组 priority 最大的位置）。
- 规则写明「否则不输出」或只写了命中时才输出时，补一条 expect=absent 的分支覆盖其余情况，使每组覆盖所有情况。
- 可同时成立、分别判断的条件放在不同 group。
- 表达式中用 {字段} 引用字段（字段字典中的 field 原值），{param:参数编码} 引用参数，{ctx:名称} 只能引用输入 statementContext 中列出的名称（能由字段计算的指标直接写计算式，不要写成 ctx）；字段只写字段名本身，不要加数据集前缀；支持 + - * / ( )、abs、round、min、max、pct(a,b)、growth(a,b)、range_min/range_max、比较 > >= < <= == != 与 and/or/not，字段与带引号的文本只能用 == / != 比较；按对象汇总可用 sum(x)、avg(x)、count()、median(x)、all_sum/all_avg/all_median/all_min/all_max(x) 与 all_count()（整个数据集的汇总，用于与整体比较）、nth_last(k, {排序字段}, x)（按排序字段倒数第 k 行的 x，1 为最后一行，仅用于每期只有一行时按期间先后判断）、max_streak({排序字段}, 条件)（条件连续成立的最长行数，用于「连续 N 小时/期」）与 streak_start/streak_end({排序字段}, 条件)（该段首/末行的排序字段值）、rank_desc/rank_asc(值, {分区字段}, 参与条件)（对象在同分区参与对象中的名次，并列同名次）；跨期比较同一对象（同比、环比，无论是 {param:编码.prev_month}/{param:编码.prev_year} 还是规则写明的固定期间如 2026-10 与 2025-10）且对象在每期可能有多行明细或按汇总值算同比/环比时，用 sum(if({期间字段} == "本期", {数值字段}, 0)) 与 sum(if({期间字段} == "基期", {数值字段}, 0)) 分别表达当期与同期汇总，再用 (当期汇总 - 同期汇总) / abs(同期汇总) * 100 或 growth(当期汇总, 同期汇总) 表达增长率（此时同一条件中的当期利润、当期收入等也一律用 sum(if({期间字段} == "本期", {字段}, 0))，不要写成混加多期的 sum({字段})）；文本等级用 if({字段} == "值", 3, …) 映射为数字后比较，不要把字段与文本直接比大小；两个时间字段可直接比较先后。字段一律写成 {字段}，不要写不带花括号的名称。
- 阈值、比较方向（低于还是不高于、超过还是不低于）、并且还是或者，严格按规则文字。不要添加规则没有要求的数据质量条件（不为空、大于 0 等）。
- 规则没有按条件区分输出（只规定格式或固定文案）时，branches 为空数组；不论条件、总是输出的内容（如先输出一个总体指标）不写成分支。`

// statementBranchSpec is one branch of the independent reading.
type statementBranchSpec struct {
	Group       string `json:"group"`
	Priority    int    `json:"priority"`
	When        string `json:"when"`
	Expect      string `json:"expect"`
	Description string `json:"description"`
}

// statementReader writes the independent reading and revises statements.
type statementReader interface {
	readBranches(ctx context.Context, cards []qualifyCard, fields map[string]optimizationDataset, params []body, ctxVars []engine.StatementContextVar) (map[string][]statementBranchSpec, error)
	reviseStatements(ctx context.Context, card qualifyCard, current []engine.StatementAssertion, findings []string, fields map[string]optimizationDataset, params []body, context []engine.StatementContextVar) ([]engine.StatementAssertion, error)
}

// stmtBranch is a compiled branch of either reading.
type stmtBranch struct {
	group     string
	priority  int
	order     int
	when      mcpExprNode
	whenText  string
	absent    bool
	label     string
	keywords  []string
	forbidden []string
	values    []string
	objects   []string
	// cmp is when with round() removed: the readings are compared on the
	// decision itself, not on whether a figure is rounded before it is
	// compared (both are defensible readings of 保留两位小数).
	cmp mcpExprNode
	// conds are the object conditions: a branch applies only to rows of
	// one of its objects (nil: every row).
	conds [][]engine.AssertionCondition
}

// stmtReading is the compiled branch logic of one reading.
type stmtReading struct {
	groups map[string][]stmtBranch
	names  []string // group names, sorted
}

// stmtVars collects the variables and literals the readings use.
type stmtVars struct {
	numeric map[string]bool
	text    map[string][]string
	order   []string
	numbers []*big.Rat
	// known are the complete value sets of text fields (enum or few
	// samples): sampled instead of an invented "其他".
	known map[string][]string
	// denominators are fields divided by directly; a row where one is not
	// positive is degenerate (a rate of nothing) and is not judged.
	denominators []string
	// guards are "field > 0"-style conditions either reading adds; rows
	// violating one are not compared, like reconcileGuards for rows.
	guards []mcpExprNode
	// multiRowFields are text/period fields discriminated inside object
	// aggregates (e.g. sum(if({periodYm} == "2026-10", ...)) or nth_last),
	// requiring multi-row grouped object samples across their values.
	multiRowFields []string
}

// qualifyRuleStatements runs statement admission over the polished result in
// place. reader nil means no independent reading is available.
func qualifyRuleStatements(ctx context.Context, result *engine.RuleOptimization, fields map[string]optimizationDataset, params []body, reader statementReader, activity func(piActivity) error) {
	ctx, cancel := context.WithTimeout(ctx, stmtQualifyBudget)
	defer cancel()
	var cards []qualifyCard
	for i := range result.LogicCards {
		card := &result.LogicCards[i]
		if !slices.ContainsFunc(card.Statements, func(s engine.StatementAssertion) bool { return s.Kind == engine.StatementKind }) {
			continue
		}
		qc := qualifyCard{ID: "L" + strconv.Itoa(i+1), Title: card.Title, Text: card.Instruction, index: i}
		for id, ds := range fields {
			if card.AppliesToDataset(id) && ds.Unavailable == "" {
				qc.Datasets = append(qc.Datasets, id)
			}
		}
		slices.Sort(qc.Datasets)
		cards = append(cards, qc)
	}
	if len(cards) == 0 {
		return
	}
	notify := func(msg string) {
		if activity != nil {
			_ = activity(piActivity{Stage: "validating", Message: msg})
		}
	}
	var independent map[string][]statementBranchSpec
	if reader != nil {
		notify(fmt.Sprintf("正在由独立阅读者仅依据规则原文梳理 %d 条规则的表述判定逻辑。", len(cards)))
		var err error
		if independent, err = reader.readBranches(ctx, cards, fields, params, result.StatementContext); err != nil {
			slog.WarnContext(ctx, "statement reader failed", "error", err)
			independent = nil
		}
	}
	var records []engine.StatementQualification
	for _, c := range cards {
		card := &result.LogicCards[c.index]
		env := newStmtEnv(fields, c.Datasets, result.StatementContext)
		spec := independent[c.ID]
		q, findings := qualifyStatements(card.Statements, spec, env, c.index)
		q.Card, q.CardTitle = c.ID, card.Title
		if independent == nil {
			q.Note = "独立阅读不可用，仅做了分支缺口与错分支变异检查"
		}
		best, bestScore := card.Statements, stmtScore(q)
		for round := 1; round <= stmtMaxRevisions && len(findings) > 0 && reader != nil && ctx.Err() == nil; round++ {
			notify(fmt.Sprintf("规则「%s」的表述断言在抽样数据上发现 %d 个问题，正在进行第 %d 轮修订。", card.Title, len(findings), round))
			q.Rounds = round
			revised, err := reader.reviseStatements(ctx, c, best, findings, fields, params, result.StatementContext)
			if err != nil {
				slog.WarnContext(ctx, "statement revision failed", "card", c.ID, "error", err)
				break
			}
			revised = sanitizeRevisedStatements(card, revised, result.StatementContext, fields)
			if !coversObjects(revised, best) {
				q.Note = "修订版遗漏了原有对象，未采用"
				continue
			}
			nq, nf := qualifyStatements(revised, spec, env, c.index)
			if stmtScore(nq) >= bestScore {
				q.Note = "修订版没有减少问题，未采用"
				continue
			}
			best, bestScore, findings = revised, stmtScore(nq), nf
			nq.Card, nq.CardTitle, nq.Rounds, nq.Revised = c.ID, card.Title, round, true
			q = nq
		}
		if q.Status == engine.QualificationUnavailable && len(spec) > 0 {
			var dropped []string
			if best, dropped = dropUnconditionalAgainstReading(best, spec); len(dropped) > 0 {
				q.Note = strings.TrimSpace(q.Note + "；已去除没有判定条件的表述：" + strings.Join(dropped, "、"))
				if len(result.ValidationNotes) < 20 {
					result.ValidationNotes = append(result.ValidationNotes, clipBytes(fmt.Sprintf("规则「%s」的表述「%s」没有判定条件，会要求每个对象都写该表述，而独立阅读认为规则只在满足条件时输出；已去除，请确认规则表述后重新润色。", card.Title, strings.Join(dropped, "」「")), 600))
				}
			}
		}
		card.Statements = best
		if q.Status == engine.QualificationDisputed && len(result.ValidationNotes) < 20 {
			result.ValidationNotes = append(result.ValidationNotes, clipBytes(fmt.Sprintf("规则「%s」的表述判定存在两种理解（%s），暂按润色时的理解核对，请确认规则表述。", card.Title, strings.Join(q.Disagreements[:min(1, len(q.Disagreements))], "；")), 600))
		}
		records = append(records, q)
	}
	result.StatementQualification = records
}

// dropUnconditionalAgainstReading removes the stand-alone statements (no
// group, no condition) that require every object to be mentioned, when the
// independent reading — which could not be compiled, so no sampled
// comparison ran — says the rule speaks only under a condition: all its
// present branches have a when, and either there is a single one or the
// reading also lists absent branches. Such a statement is a condition the
// polisher could not express (「套餐升级的客户输出…」 written without when)
// and would fail every object the condition excludes. A reading that splits
// "every object" into several conditional present branches without absent
// ones is left alone: their union may well cover every object. It returns
// the statements kept and the descriptions of those dropped.
func dropUnconditionalAgainstReading(sts []engine.StatementAssertion, spec []statementBranchSpec) ([]engine.StatementAssertion, []string) {
	present, absent := 0, 0
	for _, b := range spec {
		switch {
		case b.Expect == "absent":
			absent++
		case strings.TrimSpace(b.When) == "":
			return sts, nil // the reading also says something unconditionally
		default:
			present++
		}
	}
	if present == 0 || present > 1 && absent == 0 {
		return sts, nil
	}
	kept := make([]engine.StatementAssertion, 0, len(sts))
	var dropped []string
	for _, st := range sts {
		if st.Kind == engine.StatementKind && st.Group == "" && strings.TrimSpace(st.When) == "" && st.Expect != "absent" {
			dropped = append(dropped, st.Description)
			continue
		}
		kept = append(kept, st)
	}
	return kept, dropped
}

// stmtScore orders admission outcomes: disagreements weigh most, then gaps,
// then surviving mutants.
func stmtScore(q engine.StatementQualification) int {
	return len(q.Disagreements)*100 + len(q.Gaps)*10 + (q.Mutants - q.Killed)
}

// coversObjects reports whether revised statements still name every object
// the current ones do.
func coversObjects(revised, current []engine.StatementAssertion) bool {
	if len(revised) == 0 {
		return false
	}
	have := map[string]bool{}
	for _, s := range revised {
		for _, o := range s.Objects {
			have[o.Name] = true
		}
	}
	for _, s := range current {
		for _, o := range s.Objects {
			if !have[o.Name] {
				return false
			}
		}
	}
	return true
}

// sanitizeRevisedStatements runs revised statements through the same
// normalization and field checks as the polisher's.
func sanitizeRevisedStatements(card *engine.RuleCard, revised []engine.StatementAssertion, ctxVars []engine.StatementContextVar, fields map[string]optimizationDataset) []engine.StatementAssertion {
	scratch := engine.RuleOptimization{StatementContext: ctxVars, LogicCards: []engine.RuleCard{{Title: card.Title, Instruction: card.Instruction,
		RuleDatasetScope: card.RuleDatasetScope, Statements: revised}}}
	scratch.DropInvalidStatements()
	sanitizeRuleStatements(&scratch, fields)
	return scratch.LogicCards[0].Statements
}

// statementVarResolver maps a variable name in an expression to a canonical
// variable: fields by field, label or source name across the card's
// datasets (a {数据集:字段} qualifier is dropped), {param:…} and {ctx:…}
// as they are written.
// With strict, a name that is not a field of those datasets fails: the
// independent reading must use the dictionary, or its comparison would pit
// an invented variable against a real field.
// A {ctx:…} name must be one of ctxNames in strict mode: a metric the
// fields compute is not a context value.
func statementVarResolver(fields map[string]optimizationDataset, datasets []string, strict bool, ctxNames []string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		name = strings.TrimSpace(name)
		if strings.HasPrefix(name, "param:") {
			return name, true
		}
		if strings.HasPrefix(name, "ctx:") {
			return name, !strict || slices.Contains(ctxNames, strings.TrimSpace(strings.TrimPrefix(name, "ctx:")))
		}
		if i := strings.Index(name, ":"); i >= 0 {
			name = strings.TrimSpace(name[i+1:])
		} else if i := strings.LastIndex(name, "."); i > 0 && slices.ContainsFunc(datasets, func(ds string) bool {
			prefix := strings.TrimSpace(name[:i])
			return prefix == ds || prefix == fields[ds].Name
		}) {
			// 数据集名称.字段, as a reader may write a qualified field.
			name = strings.TrimSpace(name[i+1:])
		}
		for _, ds := range datasets {
			for _, f := range fields[ds].Fields {
				if f.Field == name || f.Label == name || strings.EqualFold(f.Field, name) || f.SourceName != "" && strings.EqualFold(f.SourceName, name) {
					return f.Field, true
				}
			}
		}
		// The polisher's statements were field-checked in sanitizing; an
		// unknown name there is kept as a variable of its own.
		return name, !strict
	}
}

// stmtEnv is what admission needs about a card's datasets.
type stmtEnv struct {
	resolve func(string) (string, bool) // polisher's statements
	strict  func(string) (string, bool) // independent reading
	known   map[string][]string
}

// newStmtEnv builds the resolvers and known value sets of a card.
// ctxVars are the declared statement context values.
func newStmtEnv(fields map[string]optimizationDataset, datasets []string, ctxVars []engine.StatementContextVar) stmtEnv {
	var ctxNames []string
	for _, v := range ctxVars {
		ctxNames = append(ctxNames, strings.TrimSpace(v.Name))
	}
	env := stmtEnv{resolve: statementVarResolver(fields, datasets, false, nil), strict: statementVarResolver(fields, datasets, true, ctxNames), known: map[string][]string{}}
	for _, ds := range datasets {
		for f, vals := range knownFieldValues(fields[ds]) {
			env.known[f] = vals
		}
	}
	return env
}

// compileStatementReading compiles the polisher's statement branches.
func compileStatementReading(sts []engine.StatementAssertion, resolve func(string) (string, bool)) (*stmtReading, error) {
	r := &stmtReading{groups: map[string][]stmtBranch{}}
	for i, s := range sts {
		if s.Kind != engine.StatementKind {
			continue
		}
		b := stmtBranch{group: s.Group, priority: s.Priority, order: i, whenText: s.When, absent: s.Expect == engine.StatementAbsent,
			label: cmpOr(s.Description, s.ID), keywords: s.Keywords, forbidden: s.Forbidden}
		if b.group == "" {
			// An ungrouped statement is its own group: it applies or not.
			b.group = "#" + cmpOr(s.ID, strconv.Itoa(i))
		}
		for _, v := range s.Values {
			b.values = append(b.values, strings.Join(strings.Fields(v.Expr), ""))
		}
		for _, o := range s.Objects {
			b.objects = append(b.objects, o.Name)
			b.conds = append(b.conds, o.Conditions)
		}
		if strings.TrimSpace(s.When) != "" {
			node, _, err := compileStatementExpr(s.When, resolve)
			if err != nil {
				return nil, fmt.Errorf("%s when: %w", s.ID, err)
			}
			b.when, b.cmp = node, stripRound(node)
		}
		r.groups[b.group] = append(r.groups[b.group], b)
	}
	r.finish()
	return r, nil
}

// compileSpecReading compiles the independent reading.
func compileSpecReading(spec []statementBranchSpec, resolve func(string) (string, bool)) (*stmtReading, error) {
	r := &stmtReading{groups: map[string][]stmtBranch{}}
	for i, s := range spec {
		b := stmtBranch{group: cmpOr(strings.TrimSpace(s.Group), "#"+strconv.Itoa(i)), priority: s.Priority, order: i,
			whenText: s.When, absent: s.Expect == engine.StatementAbsent, label: cmpOr(s.Description, s.Group)}
		if strings.TrimSpace(s.When) != "" {
			node, _, err := compileStatementExpr(s.When, resolve)
			if err != nil {
				return nil, fmt.Errorf("branch %d when: %w", i+1, err)
			}
			b.when, b.cmp = node, stripRound(node)
		}
		r.groups[b.group] = append(r.groups[b.group], b)
	}
	// A group that only says something unconditionally is fixed output,
	// not a decision; the statements need not branch on it.
	for g, bs := range r.groups {
		if !slices.ContainsFunc(bs, func(b stmtBranch) bool { return b.when != nil }) {
			delete(r.groups, g)
		}
	}
	r.finish()
	return r, nil
}

// stripRound returns the expression with every round(x, n) replaced by x.
func stripRound(n mcpExprNode) mcpExprNode {
	switch x := n.(type) {
	case mcpExprNegate:
		return mcpExprNegate{inner: stripRound(x.inner)}
	case mcpExprBinary:
		return mcpExprBinary{op: x.op, left: stripRound(x.left), right: stripRound(x.right)}
	case mcpExprCompare:
		return mcpExprCompare{op: x.op, left: stripRound(x.left), right: stripRound(x.right)}
	case mcpExprLogic:
		return mcpExprLogic{or: x.or, left: stripRound(x.left), right: stripRound(x.right)}
	case mcpExprNot:
		return mcpExprNot{inner: stripRound(x.inner)}
	case mcpExprAggregate:
		if x.inner != nil {
			x.inner = stripRound(x.inner)
		}
		return x
	case mcpExprCall:
		if x.name == "round" && len(x.args) > 0 {
			return stripRound(x.args[0])
		}
		args := make([]mcpExprNode, len(x.args))
		for i, a := range x.args {
			args[i] = stripRound(a)
		}
		x.args = args
		return x
	}
	return n
}

// finish orders each group by priority and lists the group names.
func (r *stmtReading) finish() {
	for g, bs := range r.groups {
		slices.SortStableFunc(bs, func(a, b stmtBranch) int {
			if a.priority != b.priority {
				return a.priority - b.priority
			}
			return a.order - b.order
		})
		r.groups[g] = bs
		r.names = append(r.names, g)
	}
	slices.Sort(r.names)
}

// inScope reports whether row belongs to one of the branch's objects. Only
// conditions on sampled variables with literal values are evaluated; others
// (placeholders, fields the logic never reads) do not exclude a row.
func (b stmtBranch) inScope(row body) bool {
	if len(b.conds) == 0 {
		return true
	}
	for _, conds := range b.conds {
		ok := true
		for _, c := range conds {
			cell, sampled := row[c.Field]
			if !sampled || strings.Contains(cellText(c.Value), "{") {
				continue
			}
			op, _ := normalizeFilterOp(c.Op)
			if !conditionOnSample(cell, op, c.Value) {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

// conditionOnSample evaluates an object condition on a sampled value.
func conditionOnSample(cell any, op string, value any) bool {
	switch op {
	case "in", "not_in":
		list, _ := value.([]any)
		hit := slices.ContainsFunc(list, func(v any) bool { return cellText(v) == cellText(cell) })
		return hit == (op == "in")
	case "eq", "ne", "gt", "gte", "lt", "lte", "is_null", "is_not_null":
		return matchMCPFilter(cell, op, value)
	}
	return true
}

// scopedRow filters a multi-row sampled object down to the child rows matching
// one of the branch's object conditions (mirroring statementScope.locate at
// verification time). Single-row samples behave identically to inScope.
func (b stmtBranch) scopedRow(row body) (body, bool) {
	children := mcpGroupRows(row)
	if len(children) <= 1 {
		return row, b.inScope(row)
	}
	if len(b.conds) == 0 {
		return row, true
	}
	var kept []body
	for _, child := range children {
		if b.inScope(child) {
			kept = append(kept, child)
		}
	}
	if len(kept) == 0 {
		return nil, false
	}
	g := groupedRow(kept)
	if all, ok := row[mcpAllRowsKey].([]body); ok {
		g = withAllRows(g, all)
	}
	return g, true
}

// inAnyScope reports whether row belongs to an object of some branch.
func (r *stmtReading) inAnyScope(row body) bool {
	for _, g := range r.names {
		for _, b := range r.groups[g] {
			if _, ok := b.scopedRow(row); ok {
				return true
			}
		}
	}
	return false
}

// violatedScopeFields lists the object-condition fields that fail on row.
func (r *stmtReading) violatedScopeFields(row body) []string {
	var out []string
	children := mcpGroupRows(row)
	for _, g := range r.names {
		for _, b := range r.groups[g] {
			for _, conds := range b.conds {
				for _, c := range conds {
					if slices.Contains(out, c.Field) || strings.Contains(cellText(c.Value), "{") {
						continue
					}
					op, _ := normalizeFilterOp(c.Op)
					matchedAny := false
					sampledAny := false
					for _, child := range children {
						cell, sampled := child[c.Field]
						if !sampled {
							continue
						}
						sampledAny = true
						if conditionOnSample(cell, op, c.Value) {
							matchedAny = true
							break
						}
					}
					if sampledAny && !matchedAny {
						out = append(out, c.Field)
					}
				}
			}
		}
	}
	return out
}

// namesScopeField reports whether the branch the reading outputs on row
// selects it by text equality on one of fields: the reading makes a claim
// about rows outside the statements' objects (新店 with 同店标志 = N).
func (r *stmtReading) namesScopeField(row body, fields []string) bool {
	for _, g := range r.names {
		i := r.choose(g, row, true)
		if i < 0 || r.groups[g][i].absent || r.groups[g][i].when == nil {
			continue
		}
		hit := false
		walkStatementExpr(r.groups[g][i].when, func(n mcpExprNode) {
			if t, ok := n.(mcpExprTextCompare); ok && t.equal && slices.Contains(fields, t.field) && cellText(row[t.field]) == t.text {
				hit = true
			}
		})
		if hit {
			return true
		}
	}
	return false
}

// choose returns the branch a group picks on row (-1: none); cmp selects
// the round-free conditions used for comparing readings.
func (r *stmtReading) choose(group string, row body, cmp bool) int {
	for i, b := range r.groups[group] {
		scoped, ok := b.scopedRow(row)
		if !ok {
			continue
		}
		when := b.when
		if cmp {
			when = b.cmp
		}
		if when == nil || mcpExprHolds(when.eval(scoped)) {
			return i
		}
	}
	return -1
}

// signature is the reading's outcome on a row: per group, the output branch
// (absent branches and no branch both mean "nothing is said").
func (r *stmtReading) signature(row body) string {
	parts := make([]string, 0, len(r.names))
	for _, g := range r.names {
		i := r.choose(g, row, true)
		if i < 0 || r.groups[g][i].absent {
			parts = append(parts, "-")
			continue
		}
		parts = append(parts, g+"="+strconv.Itoa(i))
	}
	return strings.Join(parts, "|")
}

// describe names what the reading outputs on a row.
func (r *stmtReading) describe(row body) string {
	var parts []string
	for _, g := range r.names {
		i := r.choose(g, row, true)
		if i < 0 || r.groups[g][i].absent {
			continue
		}
		parts = append(parts, "「"+r.groups[g][i].label+"」")
	}
	if len(parts) == 0 {
		return "不输出判定文案"
	}
	return "输出" + strings.Join(parts, "、")
}

// defined reports whether every comparison in the reading's conditions has
// a value on row: a null comparison (a rate over zero, a missing figure)
// leaves the decision undefined, and such rows are not judged.
func (r *stmtReading) defined(row body) bool {
	for _, g := range r.names {
		for _, b := range r.groups[g] {
			scoped, inScope := b.scopedRow(row)
			if b.when == nil || !inScope {
				continue
			}
			ok := true
			walkStatementExpr(b.when, func(n mcpExprNode) {
				switch n.(type) {
				case mcpExprCompare, mcpExprTextCompare:
					if _, has := n.eval(scoped); !has {
						ok = false
					}
				}
			})
			if !ok {
				return false
			}
		}
	}
	return true
}

// collectStatementVars gathers variables, literals, denominators and guards
// of the readings; known are the fields' complete value sets.
func collectStatementVars(known map[string][]string, readings ...*stmtReading) stmtVars {
	v := stmtVars{numeric: map[string]bool{}, text: map[string][]string{}, known: known}
	seenNum := map[string]bool{}
	addNumeric := func(name string) {
		if _, ok := v.text[name]; ok {
			return
		}
		if !v.numeric[name] {
			v.numeric[name] = true
			v.order = append(v.order, name)
		}
	}
	addText := func(name, text string) {
		if v.numeric[name] {
			delete(v.numeric, name)
		} else if _, ok := v.text[name]; !ok {
			v.order = append(v.order, name)
		}
		if !slices.Contains(v.text[name], text) {
			v.text[name] = append(v.text[name], text)
		}
	}
	addNumber := func(r *big.Rat) {
		if key := r.RatString(); !seenNum[key] {
			seenNum[key] = true
			v.numbers = append(v.numbers, r)
		}
	}
	for _, r := range readings {
		if r == nil {
			continue
		}
		for _, g := range r.names {
			for _, b := range r.groups[g] {
				for _, conds := range b.conds {
					for _, c := range conds {
						op, _ := normalizeFilterOp(c.Op)
						if op != "eq" && op != "ne" && op != "in" && op != "not_in" {
							continue
						}
						vals := []any{c.Value}
						if list, ok := c.Value.([]any); ok {
							vals = list
						}
						for _, x := range vals {
							if t := cellText(x); t != "" && !strings.Contains(t, "{") {
								if _, numeric := parseMCPRat(x); !numeric {
									addText(c.Field, t)
								}
							}
						}
					}
				}
				if b.when == nil {
					continue
				}
				walkStatementExpr(b.when, func(n mcpExprNode) {
					switch x := n.(type) {
					case mcpExprTextCompare:
						addText(x.field, x.text)
					case mcpExprField:
						addNumeric(x.field)
					case mcpExprNumber:
						addNumber(x.value)
					case mcpExprBinary:
						if f, ok := x.right.(mcpExprField); ok && x.op == '/' && !slices.Contains(v.denominators, f.field) {
							v.denominators = append(v.denominators, f.field)
						}
					case mcpExprAggregate:
						if x.key != "" && !slices.Contains(v.multiRowFields, x.key) {
							v.multiRowFields = append(v.multiRowFields, x.key)
						}
						walkStatementExpr(x.inner, func(inNode mcpExprNode) {
							if tc, ok := inNode.(mcpExprTextCompare); ok && !slices.Contains(v.multiRowFields, tc.field) {
								v.multiRowFields = append(v.multiRowFields, tc.field)
							}
						})
					case mcpExprCall:
						if x.name == "pct" && len(x.args) == 2 {
							if f, ok := x.args[1].(mcpExprField); ok && !slices.Contains(v.denominators, f.field) {
								v.denominators = append(v.denominators, f.field)
							}
						}
					}
				})
				v.guards = append(v.guards, guardConjuncts(b.when)...)
			}
		}
	}
	return v
}

// guardConjuncts returns the and-conjuncts of a condition that only require
// a field to be positive, non-negative or non-zero (data-quality guards).
func guardConjuncts(n mcpExprNode) []mcpExprNode {
	switch x := n.(type) {
	case mcpExprLogic:
		if x.or {
			return nil
		}
		return append(guardConjuncts(x.left), guardConjuncts(x.right)...)
	case mcpExprCompare:
		_, field := x.left.(mcpExprField)
		num, zero := x.right.(mcpExprNumber)
		if field && zero && num.value.Sign() == 0 && (x.op == ">" || x.op == ">=" || x.op == "!=") {
			return []mcpExprNode{x}
		}
	}
	return nil
}

// degenerate reports rows whose data makes a rate meaningless: a divisor
// that is not positive.
func (v stmtVars) degenerate(row body) bool {
	for _, child := range mcpGroupRows(row) {
		for _, f := range v.denominators {
			if r, ok := parseMCPRat(child[f]); ok && r.Sign() <= 0 {
				return true
			}
		}
	}
	return false
}

// guarded reports whether row satisfies every guard either reading adds.
func (v stmtVars) guarded(row body) bool {
	for _, g := range v.guards {
		if !mcpExprHolds(g.eval(row)) {
			return false
		}
	}
	return true
}

// walkStatementExpr visits every node of an expression.
func walkStatementExpr(n mcpExprNode, visit func(mcpExprNode)) {
	if n == nil {
		return
	}
	visit(n)
	switch x := n.(type) {
	case mcpExprNegate:
		walkStatementExpr(x.inner, visit)
	case mcpExprBinary:
		walkStatementExpr(x.left, visit)
		walkStatementExpr(x.right, visit)
	case mcpExprCompare:
		walkStatementExpr(x.left, visit)
		walkStatementExpr(x.right, visit)
	case mcpExprLogic:
		walkStatementExpr(x.left, visit)
		walkStatementExpr(x.right, visit)
	case mcpExprNot:
		walkStatementExpr(x.inner, visit)
	case mcpExprAggregate:
		walkStatementExpr(x.inner, visit)
	case mcpExprCall:
		for _, a := range x.args {
			walkStatementExpr(a, visit)
		}
		for _, f := range x.fields {
			visit(mcpExprField{field: f})
		}
	}
}

// numberPool is the candidate values of a numeric variable: every literal
// and its neighbours (one step and one hundredth away, so both integer and
// decimal thresholds are straddled), its negation, and a few anchors (0, 1,
// 100 make ratios and differences land exactly on literals).
func (v stmtVars) numberPool() []string {
	seen := map[string]bool{}
	var out []string
	add := func(r *big.Rat) {
		s := formatRatValue(r)
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	for _, n := range v.numbers {
		for _, d := range []*big.Rat{big.NewRat(0, 1), big.NewRat(1, 1), big.NewRat(-1, 1), big.NewRat(1, 100), big.NewRat(-1, 100)} {
			add(new(big.Rat).Add(n, d))
		}
		add(new(big.Rat).Neg(n))
	}
	for _, a := range []int64{0, 1, -1, 2, 100, -100, 1000, -1000} {
		add(big.NewRat(a, 1))
	}
	return out
}

// textPool is the candidate values of a text variable: the literals the
// readings compare with and the field's known values; a field without
// known values also gets one value matching no literal.
func (v stmtVars) textPool(name string) []string {
	out := slices.Clone(v.text[name])
	for _, k := range v.known[name] {
		if !slices.Contains(out, k) {
			out = append(out, k)
		}
	}
	if len(v.known[name]) == 0 {
		out = append(out, "其他")
	}
	return out
}

// sampleStatementRows generates the comparison rows: a base row (numbers
// 100, text the first literal), the base with each variable set to each of
// its candidates, and seeded random combinations.
func sampleStatementRows(v stmtVars, seed int64) []body {
	pool := v.numberPool()
	base := body{}
	for _, name := range v.order {
		if v.numeric[name] {
			base[name] = "100"
		} else {
			base[name] = v.textPool(name)[0]
		}
	}
	var rows []body
	seen := map[string]bool{}
	add := func(row body) {
		key := rowKey(row, v.order)
		if !seen[key] {
			seen[key] = true
			rows = append(rows, row)
		}
	}
	clone := func(r body) body {
		out := body{}
		for k, x := range r {
			out[k] = x
		}
		return out
	}
	add(clone(base))
	for _, name := range v.order {
		cands := pool
		if !v.numeric[name] {
			cands = v.textPool(name)
		}
		for _, c := range cands {
			row := clone(base)
			row[name] = c
			add(row)
		}
	}
	rnd := rand.New(rand.NewSource(seed))
	for i := 0; i < stmtRandomRows; i++ {
		row := body{}
		for _, name := range v.order {
			if v.numeric[name] {
				row[name] = pool[rnd.Intn(len(pool))]
			} else {
				tp := v.textPool(name)
				row[name] = tp[rnd.Intn(len(tp))]
			}
		}
		add(row)
	}
	for _, mf := range v.multiRowFields {
		if v.numeric[mf] {
			continue
		}
		tp := v.textPool(mf)
		if len(tp) < 2 {
			continue
		}
		for i := 0; i < stmtRandomRows; i++ {
			shared := body{}
			for _, name := range v.order {
				if name == mf {
					continue
				}
				if !v.numeric[name] {
					otherPool := v.textPool(name)
					shared[name] = otherPool[rnd.Intn(len(otherPool))]
				} else if slices.Contains(v.denominators, name) {
					shared[name] = pool[rnd.Intn(len(pool))]
				}
			}
			children := make([]body, len(tp))
			var keyParts []string
			for k, pval := range tp {
				child := clone(shared)
				child[mf] = pval
				for _, name := range v.order {
					if name == mf || !v.numeric[name] || slices.Contains(v.denominators, name) {
						continue
					}
					child[name] = pool[rnd.Intn(len(pool))]
				}
				children[k] = child
				keyParts = append(keyParts, rowKey(child, v.order))
			}
			gkey := "grp:" + strings.Join(keyParts, "||")
			if !seen[gkey] {
				seen[gkey] = true
				rows = append(rows, groupedRow(children))
			}
		}
	}
	return rows
}

// describeStatementRow renders a sampled row by its variables.
func describeStatementRow(v stmtVars, row body) string {
	children := mcpGroupRows(row)
	if len(children) > 1 {
		lines := make([]string, 0, len(children))
		for idx, child := range children {
			parts := make([]string, 0, len(v.order))
			for _, name := range v.order {
				parts = append(parts, fmt.Sprintf("%s=%s", strings.TrimPrefix(name, "param:"), cellText(child[name])))
			}
			lines = append(lines, fmt.Sprintf("行%d(%s)", idx+1, strings.Join(parts, "，")))
		}
		return strings.Join(lines, "；")
	}
	parts := make([]string, 0, len(v.order))
	for _, name := range v.order {
		parts = append(parts, fmt.Sprintf("%s=%s", strings.TrimPrefix(name, "param:"), cellText(row[name])))
	}
	return strings.Join(parts, "，")
}

// qualifyStatements evaluates one card's statements: gaps and wrong-branch
// mutants on the polisher's reading, and the comparison with the
// independent reading (spec; nil skips it). It returns the record and the
// findings for a revision.
func qualifyStatements(sts []engine.StatementAssertion, spec []statementBranchSpec, env stmtEnv, seed int) (engine.StatementQualification, []string) {
	q := engine.StatementQualification{Status: engine.QualificationQualified}
	if spec == nil {
		q.Status = engine.QualificationUnavailable
	}
	mine, err := compileStatementReading(sts, env.resolve)
	if err != nil {
		q.Status, q.Note = engine.QualificationInvalid, err.Error()
		return q, nil
	}
	var other *stmtReading
	if len(spec) > 0 {
		if other, err = compileSpecReading(spec, env.strict); err != nil {
			// An independent reading off the field dictionary cannot be
			// compared; the other checks still run.
			other = nil
			q.Status, q.Note = engine.QualificationUnavailable, "独立阅读无法比较："+err.Error()
		}
	}
	vars := collectStatementVars(env.known, mine, other)
	rows := sampleStatementRows(vars, int64(seed)+1)
	// Each sampled row is one object; together they are the dataset the
	// all_* aggregates (全网中位数, 全院平均) read.
	all := slices.Clone(rows)
	for i := range rows {
		rows[i] = withAllRows(rows[i], all)
	}
	q.SampleRows = len(rows)
	for _, g := range mine.names {
		q.Branches += len(mine.groups[g])
	}
	var findings []string

	// Gaps: a named group whose branches leave a well-defined row of its
	// objects without a decision.
	for _, g := range mine.names {
		if strings.HasPrefix(g, "#") {
			continue
		}
		for _, row := range rows {
			if vars.degenerate(row) || !mine.defined(row) || !slices.ContainsFunc(mine.groups[g], func(b stmtBranch) bool { return b.inScope(row) }) {
				continue
			}
			if mine.choose(g, row, false) < 0 {
				q.Gaps = appendCappedN(q.Gaps, fmt.Sprintf("分组「%s」在数据（%s）上没有任何分支成立", g, describeStatementRow(vars, row)), stmtMaxListed)
				break
			}
		}
	}
	if len(q.Gaps) > 0 {
		findings = append(findings, "以下分组没有覆盖全部情况，这些对象的表述无法核对，请补上 expect=absent 的分支或写出遗漏的条件："+strings.Join(q.Gaps, "；"))
	}

	// Wrong-branch mutants; a branch whose check is the same as the due
	// one's (same words and figures) writes the same text: not a mutant.
	for _, g := range mine.names {
		bs := mine.groups[g]
		for i, due := range bs {
			for j, written := range bs {
				if i == j || due.absent && written.absent || sameCheck(due, written) {
					continue
				}
				q.Mutants++
				if branchCatches(due, written) {
					q.Killed++
				} else {
					q.Survivors = appendCappedN(q.Survivors, fmt.Sprintf("应写「%s」却写成「%s」", due.label, written.label), stmtMaxListed)
				}
			}
			// Nothing written where a branch with output is due.
			if !due.absent {
				q.Mutants++
				if len(due.keywords) > 0 || len(due.values) > 0 {
					q.Killed++
				} else {
					q.Survivors = appendCappedN(q.Survivors, fmt.Sprintf("「%s」没有固定文案或数值，漏写也无法发现", due.label), stmtMaxListed)
				}
			}
		}
	}
	if q.Killed < q.Mutants {
		findings = append(findings, "以下错误写法无法被表述断言发现，请为分支写出能区分它们的固定文案（keywords），或在不输出分支的 keywords、forbidden 中列出其他分支的判定词："+strings.Join(q.Survivors, "；"))
	}

	// Comparison with the independent reading, on rows both can judge.
	if other != nil {
		var judged []body
		for _, row := range rows {
			if !vars.degenerate(row) && vars.guarded(row) && mine.defined(row) && other.defined(row) && (mine.inAnyScope(row) || other.namesScopeField(row, mine.violatedScopeFields(row))) {
				judged = append(judged, row)
			}
		}
		lines := compareReadings(mine, other, vars, judged)
		q.Disagreements = lines
		if len(lines) > 0 {
			findings = append(findings, "按规则原文独立梳理的判定逻辑与当前表述断言在以下数据上结论不同，请对照规则原文确认哪种正确并修正（当前断言正确时保持不变）："+strings.Join(lines, "；"))
		}
	}
	switch {
	case len(q.Disagreements) > 0:
		q.Status = engine.QualificationDisputed
	case len(q.Gaps) > 0 || q.Killed < q.Mutants:
		if q.Status != engine.QualificationUnavailable {
			q.Status = engine.QualificationWeak
		}
	}
	return q, findings
}

// sameCheck reports whether two branches are the same branch listed twice
// (once per object list): same condition and same check. Branches with
// different conditions but the same check cannot be told apart and stay
// mutants.
func sameCheck(a, b stmtBranch) bool {
	return a.whenText == b.whenText && a.absent == b.absent && slices.Equal(a.keywords, b.keywords) && slices.Equal(a.forbidden, b.forbidden) && slices.Equal(a.values, b.values)
}

// branchCatches reports whether the check of branch due fails on a
// conclusion that wrote branch written instead.
func branchCatches(due, written stmtBranch) bool {
	text := strings.Join(written.keywords, "，")
	if due.absent {
		for _, k := range append(slices.Clone(due.keywords), due.forbidden...) {
			if k != "" && strings.Contains(text, k) {
				return true
			}
		}
		return false
	}
	for _, k := range due.keywords {
		if k != "" && !strings.Contains(text, k) {
			return true
		}
	}
	for _, k := range due.forbidden {
		if k != "" && strings.Contains(text, k) {
			return true
		}
	}
	// Same words: the figures tell them apart when they differ.
	return len(due.values) > 0 && !slices.Equal(due.values, written.values)
}

// compareReadings finds rows that one reading treats alike and the other
// tells apart, in both directions (neither partition refines the other).
func compareReadings(a, b *stmtReading, vars stmtVars, rows []body) []string {
	aToB := map[string]map[string]int{}
	bToA := map[string]map[string]int{}
	for i, row := range rows {
		sa, sb := a.signature(row), b.signature(row)
		if aToB[sa] == nil {
			aToB[sa] = map[string]int{}
		}
		if bToA[sb] == nil {
			bToA[sb] = map[string]int{}
		}
		if _, ok := aToB[sa][sb]; !ok {
			aToB[sa][sb] = i
		}
		if _, ok := bToA[sb][sa]; !ok {
			bToA[sb][sa] = i
		}
	}
	refines := func(m map[string]map[string]int) bool {
		for _, x := range m {
			if len(x) > 1 {
				return false
			}
		}
		return true
	}
	// A finer split is fine, except where one reading writes nothing at
	// all and the other writes something: an output the rule requires and
	// nothing checks (or one the rule does not ask for).
	var lines []string
	silent := func(sig string) bool { return strings.Trim(strings.ReplaceAll(sig, "|", ""), "-") == "" }
	for _, row := range rows {
		if silent(a.signature(row)) != silent(b.signature(row)) {
			lines = append(lines, fmt.Sprintf("数据（%s）：当前断言%s；独立梳理%s", describeStatementRow(vars, row), a.describe(row), b.describe(row)))
			break
		}
	}
	if refines(aToB) || refines(bToA) {
		return lines
	}
	// Report pairs of rows the independent reading separates but the
	// statements treat alike, and vice versa.
	describePair := func(i, j int) string {
		return fmt.Sprintf("数据（%s）与（%s）：当前断言分别%s、%s；独立梳理分别%s、%s",
			describeStatementRow(vars, rows[i]), describeStatementRow(vars, rows[j]),
			a.describe(rows[i]), a.describe(rows[j]), b.describe(rows[i]), b.describe(rows[j]))
	}
	keys := func(m map[string]map[string]int) []string {
		out := make([]string, 0, len(m))
		for k := range m {
			out = append(out, k)
		}
		slices.Sort(out)
		return out
	}
	for _, from := range []map[string]map[string]int{aToB, bToA} {
		for _, k := range keys(from) {
			m := from[k]
			if len(m) < 2 {
				continue
			}
			idx := make([]int, 0, len(m))
			for _, i := range m {
				idx = append(idx, i)
			}
			slices.Sort(idx)
			lines = appendCappedN(lines, describePair(idx[0], idx[1]), stmtMaxListed/2)
			if len(lines) >= stmtMaxListed {
				return lines
			}
		}
	}
	return lines
}

// appendCappedN appends while the list is shorter than n.
func appendCappedN(list []string, s string, n int) []string {
	if len(list) < n {
		list = append(list, s)
	}
	return list
}

// readBranches implements statementReader with the polisher's endpoint.
func (p *rulePolisher) readBranches(ctx context.Context, cards []qualifyCard, fields map[string]optimizationDataset, params []body, ctxVars []engine.StatementContextVar) (map[string][]statementBranchSpec, error) {
	dsFields := map[string]optimizationDataset{}
	for _, c := range cards {
		for _, ds := range c.Datasets {
			dsFields[ds] = fields[ds]
		}
	}
	user, err := json.Marshal(body{"cards": cards, "datasetFields": dsFields, "parameters": params, "statementContext": ctxVars})
	if err != nil {
		return nil, err
	}
	requestID, _ := ctx.Value(piRequestIDKey{}).(string)
	callCtx, cancel := context.WithTimeout(ctx, assertionAuthorBudget)
	defer cancel()
	raw, err := p.chat(callCtx, requestID, statementAuthorSystemPrompt, string(user), nil, true)
	if err != nil {
		return nil, err
	}
	var parsed struct {
		Cards []struct {
			ID       string                `json:"id"`
			Branches []statementBranchSpec `json:"branches"`
		} `json:"cards"`
	}
	if err := json.Unmarshal([]byte(stripJSONCodeFence(raw)), &parsed); err != nil {
		return nil, fmt.Errorf("statement reader output: %w", err)
	}
	out := map[string][]statementBranchSpec{}
	for _, c := range parsed.Cards {
		branches := c.Branches
		if branches == nil {
			branches = []statementBranchSpec{}
		}
		out[strings.TrimSpace(c.ID)] = branches
	}
	return out, nil
}

// jsonObject matches the outermost JSON object of a reply.
var jsonObject = regexp.MustCompile(`(?s)\{.*\}`)

// reviseStatements implements statementReader: the polisher's model with
// its own system prompt revises one card's statements against the findings.
func (p *rulePolisher) reviseStatements(ctx context.Context, card qualifyCard, current []engine.StatementAssertion, findings []string, fields map[string]optimizationDataset, params []body, ctxVars []engine.StatementContextVar) ([]engine.StatementAssertion, error) {
	dsFields := map[string]optimizationDataset{}
	for _, ds := range card.Datasets {
		dsFields[ds] = fields[ds]
	}
	user, err := json.Marshal(body{
		"task":             "revise_statements",
		"card":             body{"title": card.Title, "instruction": card.Text, "datasetIds": card.Datasets},
		"datasetFields":    dsFields,
		"parameters":       params,
		"statementContext": ctxVars,
		"statements":       current,
		"findings":         findings,
	})
	if err != nil {
		return nil, err
	}
	followup := "这是对单张逻辑卡片表述断言（statements）的复核修订任务，不是完整润色。平台在按规则变量取值抽样生成的数据上检查了当前 statements，findings 列出了发现的问题。请逐条对照该卡片的规则原文判断：问题属实就修正对应的 when、group/priority、expect、keywords、forbidden；当前断言符合规则原文时保持不变。保留全部对象（objects）及其定位条件，不要删减规则要求的表述。只输出 JSON：{\"statements\":[该卡片修订后的完整表述断言列表]}，格式与润色输出中的 statements 相同。"
	requestID, _ := ctx.Value(piRequestIDKey{}).(string)
	callCtx, cancel := context.WithTimeout(ctx, statementReviseBudget)
	defer cancel()
	raw, err := p.chat(callCtx, requestID, rulePolisherSystemPrompt, string(user), []string{followup}, true)
	if err != nil {
		return nil, err
	}
	text := stripJSONCodeFence(raw)
	if m := jsonObject.FindString(text); m != "" {
		text = m
	}
	var parsed struct {
		Statements []engine.StatementAssertion `json:"statements"`
	}
	if err := json.Unmarshal([]byte(text), &parsed); err != nil {
		return nil, fmt.Errorf("statement revision output: %w", err)
	}
	return parsed.Statements, nil
}
