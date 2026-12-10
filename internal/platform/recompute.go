package platform

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Independent recomputation ("重算") checks a unit conclusion's figures by a
// second, isolated path before the conclusion is delivered:
//
//  1. The figures of the submitted conclusion are turned into claims: each
//     number in a paragraph, bullet or table cell is masked as a slot
//     (【R3】%), with its location (section, row, column).
//  2. A separate recompute agent gets only the logic rules, the design, the
//     parameters, the authorized datasets (d1…) and the masked claims. It
//     never sees the main agent's processing, processed datasets or values,
//     so it cannot copy them; it derives each figure on its own with SQL over
//     an in-memory SQLite copy of the raw data (recompute_sql.go).
//  3. For each claim it submits the SQL that yields the figure; the platform
//     runs that SQL itself and takes the value from the result, so no figure
//     is typed by a model.
//  4. The platform compares each recomputed value with the displayed number
//     at its display precision and unit (the number ledger's rounding
//     windows). Disagreements go back to the main agent with the recompute
//     SQL, through the same gate as processing verification; the main agent
//     fixes its figures or disputes a claim with a reason. Results are cached
//     by claim, so a resubmission only recomputes new or reworded claims.
//
// Mode (RULEHUB_RECOMPUTE): off, audit (record only) or enforce (default:
// send disagreements back at most recomputeGateMaxRejects times, then deliver
// marked unverified).
const (
	recomputeOff     = "off"
	recomputeAudit   = "audit"
	recomputeEnforce = "enforce"
)

// Claim and overall statuses of a recompute report.
const (
	recomputeMatched    = "matched"    // recomputed value agrees with the displayed figure
	recomputeMismatched = "mismatched" // it disagrees (blocks in enforce mode)
	recomputeDisputed   = "disputed"   // it disagrees, and the main agent gave a reason
	recomputeUnresolved = "unresolved" // the recompute agent could not derive it, with a reason
	recomputeUnchecked  = "unchecked"  // no recompute result (run skipped, failed or SQL error)
	recomputeThreshold  = "threshold"  // a threshold written in the rules, confirmed by the platform
	recomputeUpheld     = "upheld"     // disputed, and arbitration found the conclusion right

	recomputePassed     = "passed"     // every claim matched
	recomputePartial    = "partial"    // no disagreement, but not every figure was checked
	recomputeUnverified = "unverified" // disagreements left after the gate's retries
	recomputeSkipped    = "skipped"    // nothing was recomputed
)

// Limits of the recompute gate.
const (
	recomputeMaxClaims      = 50                // claims sent to one recompute run
	recomputeMaxRuns        = 2                 // recompute agent runs per unit execution
	recomputeGateMaxRejects = 2                 // conclusions sent back for disagreements
	recomputeMaxBudget      = 150 * time.Second // one recompute agent run
	recomputeMinBudget      = 45 * time.Second  // below this the run is skipped
	recomputeRepairReserve  = 45 * time.Second  // left to the main agent to repair after a run
	// recomputeStageAllowance is added to a unit stage's budget when the
	// recompute gate can run in it, so the main agent's own work (including
	// rejections by earlier gates) does not leave the recompute without time.
	recomputeStageAllowance  = 180 * time.Second // recompute plus arbitration
	recomputeDesignMaxRunes  = 12000             // design text given to the recompute agent
	recomputeFeedbackClaims  = 10                // disagreements listed in one feedback
	recomputeDisputeMaxRunes = 300
)

// recomputeClaim is one figure of the conclusion to recompute.
type recomputeClaim struct {
	// ID is stable across resubmissions of the same wording (R1, R2…); the
	// slot in Masked is labelled with it.
	ID string `json:"id"`
	// Location says where the figure is: section, and row/column for tables.
	Location string `json:"location"`
	// Masked is the sentence or cell with this claim's figures as 【R…】
	// slots; the unit after a slot (%, 亿, 个百分点) stays visible.
	Masked string `json:"text"`
	// key identifies the claim across submissions: path, wording with all
	// slots blanked, and the figure's ordinal in that text.
	key  string
	path string
	// original is the unmasked sentence or cell, for the arbitration agent.
	original string
	// shown is the figure as displayed (with unit), number its parsed form.
	shown  string
	number displayedNumber
}

// recomputeAnswer is the recompute agent's result for one claim: the value
// the platform obtained by running its SQL, or the reason it was unresolved.
type recomputeAnswer struct {
	// ReusedFrom is the id of the claim this answer was computed for, when it
	// is reused for a reworded sentence at the same place (see reusable).
	ReusedFrom string
	Value      *big.Rat
	SQL        string
	Column     string
	Note       string
	Unresolved string
	// Threshold names the rule a figure is a threshold of (e.g. "L2"): the
	// figure is wording from the rules, not a result to recompute.
	Threshold string
}

// recomputeTask is everything the recompute agent may see.
type recomputeTask struct {
	Title   string
	Design  string
	Rules   []recomputeRule
	Params  []unitParameter
	Missing []string
	Inputs  []conclusionDatasetInput
	Claims  []recomputeClaim
	// Rulings are the reasons of arbitration verdicts that found the
	// conclusion right and an earlier recompute wrong (a misread column or
	// rule): a rerun for the figures still in disagreement follows them.
	Rulings []string
	// thresholds holds the numbers written in the design and rules; a claim
	// may be answered as a threshold only when its figure is one of them.
	thresholds *numberLedger
}

// recomputeRule is one logic rule as the recompute agent sees it: its text
// and the datasets it applies to, without assertions or processing hints.
type recomputeRule struct {
	ID          string   `json:"id"`
	Title       string   `json:"title"`
	Instruction string   `json:"instruction"`
	Datasets    []string `json:"datasets,omitempty"`
}

// recomputeRunner runs one recompute agent session and returns its answers
// by claim id. The server's runner is (*Server).runRecompute; tests inject
// their own.
type recomputeRunner func(ctx context.Context, task *recomputeTask, budget time.Duration) (map[string]recomputeAnswer, error)

// recomputeState is the recompute gate's state for one unit execution,
// shared by every stage (guarded by ruleConfigShared.mu).
type recomputeState struct {
	ids        map[string]string           // claim key → stable id
	results    map[string]*recomputeAnswer // claim key → answer
	attempted  map[string]bool             // claim keys sent to a run (answered or not)
	runs       int
	rejections int
	// notes explain runs that were skipped or failed, for the report.
	notes []string
	// verdicts holds arbitration verdicts by claim key; arbitrated marks
	// claim key + figure pairs already sent to arbitration; arbitrations
	// counts arbitration runs.
	verdicts     map[string]*arbitrationVerdict
	arbitrated   map[string]bool
	arbitrations int
	// rerun marks claim keys recomputed again following arbitration rulings.
	rerun map[string]bool
}

// recomputeReport is the outcome of the recompute gate, saved with the
// conclusion (internal only, like Verification and NumberCheck).
type recomputeReport struct {
	Mode   string `json:"mode"`
	Status string `json:"status"`
	// Figures is how many figures the conclusion holds; Total how many of
	// them were selected for recompute (at most recomputeMaxClaims).
	Figures    int `json:"figures"`
	Total      int `json:"total"`
	Thresholds int `json:"thresholds,omitempty"`
	Matched    int `json:"matched"`
	Mismatched int `json:"mismatched"`
	Disputed   int `json:"disputed,omitempty"`
	Upheld     int `json:"upheld,omitempty"`
	Unchecked  int `json:"unchecked,omitempty"`
	Runs       int `json:"runs"`
	// Arbitrations counts arbitration agent runs (see mcp_arbitration.go).
	Arbitrations int                    `json:"arbitrations,omitempty"`
	Rejections   int                    `json:"rejections,omitempty"`
	Notes        []string               `json:"notes,omitempty"`
	Claims       []recomputeClaimResult `json:"claims"`
}

// recomputeClaimResult is one claim's comparison.
type recomputeClaimResult struct {
	ID         string `json:"id"`
	Location   string `json:"location"`
	Text       string `json:"text"`
	Displayed  string `json:"displayed"`
	Status     string `json:"status"`
	Recomputed string `json:"recomputed,omitempty"`
	SQL        string `json:"sql,omitempty"`
	Note       string `json:"note,omitempty"`
	Dispute    string `json:"dispute,omitempty"`
	// ReusedFrom is set when the result was computed for an earlier wording
	// of the same sentence (claim id), not by a run for this claim.
	ReusedFrom string `json:"reusedFrom,omitempty"`
	// Verdict, VerdictReason and VerdictSQL record an arbitration of this
	// figure: conclusion, recompute or undetermined.
	Verdict       string `json:"verdict,omitempty"`
	VerdictReason string `json:"verdictReason,omitempty"`
	VerdictSQL    string `json:"verdictSql,omitempty"`
}

// recomputeDispute is the main agent's reason for keeping a figure the
// recompute disagreed with (submit_unit_conclusion recomputeDisputes).
type recomputeDispute struct {
	Claim  string `json:"claim"`
	Reason string `json:"reason"`
}

// ConfigureRecompute sets the independent recompute gate's mode: off, audit
// or enforce (default).
func (s *Server) ConfigureRecompute(mode string) error {
	mode = strings.ToLower(strings.TrimSpace(mode))
	switch mode {
	case "", recomputeOff, recomputeAudit, recomputeEnforce:
		s.recompute = mode
		return nil
	}
	return errors.New("RULEHUB_RECOMPUTE must be off, audit or enforce")
}

// recomputeMode returns the configured recompute mode, enforce by default.
func (s *Server) recomputeMode() string {
	if s.recompute == "" {
		return recomputeEnforce
	}
	return s.recompute
}

// recomputeSlot is the mask a claim's digits are replaced with.
func recomputeSlot(id string) string { return "【" + id + "】" }

// recomputeBlank is the mask used in claim keys, so a key does not depend on
// the ids handed out; recomputeHidden masks figures not selected for this
// run, so the recompute agent sees no figure of the conclusion.
const (
	recomputeBlank  = "【?】"
	recomputeHidden = "【*】"
)

// recomputeText is one text of the conclusion that may hold claims.
type recomputeText struct {
	path, location, text string
}

// recomputeTexts lists paragraphs and bullets first (the key statements),
// then table cells row by row. Titles, headings and column headers are left
// out: they name things rather than state figures.
func recomputeTexts(report *topicConclusionReport) []recomputeText {
	var items, cells []recomputeText
	for i, s := range report.Sections {
		heading := strings.TrimSpace(stripConclusionInlineHTML(s.Heading))
		base := fmt.Sprintf("/sections/%d", i)
		for j, item := range s.Items {
			items = append(items, recomputeText{
				path:     fmt.Sprintf("%s/items/%d", base, j),
				location: fmt.Sprintf("板块「%s」第 %d 条", heading, j+1),
				text:     stripConclusionInlineHTML(item),
			})
		}
		for r, row := range s.Rows {
			rowLabel := recomputeRowLabel(s.Columns, row)
			for c, cell := range row {
				col := ""
				if c < len(s.Columns) {
					col = strings.TrimSpace(stripConclusionInlineHTML(s.Columns[c]))
				}
				loc := fmt.Sprintf("板块「%s」表格第 %d 行", heading, r+1)
				if rowLabel != "" {
					loc += "「" + rowLabel + "」"
				}
				if col != "" {
					loc += "，列「" + col + "」"
				}
				cells = append(cells, recomputeText{
					path:     fmt.Sprintf("%s/rows/%d/%d", base, r, c),
					location: loc,
					text:     stripConclusionInlineHTML(cell),
				})
			}
		}
	}
	return append(items, cells...)
}

// recomputeRowLabel identifies a table row for the recompute agent by its
// text cells (no digits), with their column names, e.g. 「门店：广州天河店；
// 大区：华南」: a rank or other number in the first column does not say
// which object the row is. Without text cells it falls back to the first cell.
func recomputeRowLabel(columns []string, row []string) string {
	var parts []string
	for c, cell := range row {
		text := strings.TrimSpace(stripConclusionInlineHTML(cell))
		if text == "" || strings.ContainsAny(text, "0123456789") {
			continue
		}
		if c < len(columns) {
			if col := strings.TrimSpace(stripConclusionInlineHTML(columns[c])); col != "" {
				text = col + "：" + text
			}
		}
		parts = append(parts, text)
	}
	if len(parts) == 0 && len(row) > 0 {
		return strings.TrimSpace(stripConclusionInlineHTML(row[0]))
	}
	return strings.Join(parts, "；")
}

// maskRecomputeText replaces the digits of the given numbers with masks; the
// i-th number gets masks[i]. Units after the digits stay.
func maskRecomputeText(text string, nums []displayedNumber, masks []string) string {
	runes := []rune(text)
	var b strings.Builder
	last := 0
	for i, n := range nums {
		b.WriteString(string(runes[last:n.start]))
		b.WriteString(masks[i])
		last = n.end
	}
	b.WriteString(string(runes[last:]))
	return b.String()
}

// recomputeCandidate is one figure of the conclusion before selection.
type recomputeCandidate struct {
	claim   recomputeClaim
	text    int  // index of the text it appears in
	section int  // section index, for spreading the selection
	derived bool // not a raw dataset cell as displayed: computed or converted
	// tier orders selection: 0 figures from sql (trust-downgraded) results,
	// 1 other derived figures, 2 figures copied from the data.
	tier int
}

// extractRecomputeClaims turns the conclusion's figures into claims and
// returns them with the number of figures the conclusion holds. At most
// recomputeMaxClaims are selected: derived figures first (shares, growth,
// differences, unit conversions — those not found as a raw cell, so the ones
// a wrong calculation would show in), then figures copied from the data; in
// each group sections take turns, so every section is checked rather than
// only the first ones. Numbers that only match a threshold written in the
// design or rules (ledger kind "rule") are wording and stay visible; figures
// not selected are masked as 【*】 so the recompute agent cannot read them.
// raw holds every raw dataset cell (nil: treat all figures as derived).
// assign returns the stable id of a claim key.
func extractRecomputeClaims(report *topicConclusionReport, ledger, raw *numberLedger, assign func(key string) string) ([]recomputeClaim, int) {
	return extractRecomputeClaimsWith(report, ledger, raw, nil, assign)
}

// extractRecomputeClaimsWith is extractRecomputeClaims with the numbers of
// trust-downgraded (sql) results: figures found there are selected before
// every other figure, since no row-level check covered them.
func extractRecomputeClaimsWith(report *topicConclusionReport, ledger, raw, downgraded *numberLedger, assign func(key string) string) ([]recomputeClaim, int) {
	texts := recomputeTexts(report)
	var cands []recomputeCandidate
	nums := make([][]displayedNumber, len(texts))
	for ti, t := range texts {
		for _, n := range extractNumbers(t.text, true) {
			if ledger != nil {
				if e, ok := ledger.match(n); ok && e.kind == ledgerRule {
					continue
				}
			}
			nums[ti] = append(nums[ti], n)
		}
		if len(nums[ti]) == 0 {
			continue
		}
		blanks := make([]string, len(nums[ti]))
		for i := range blanks {
			blanks[i] = recomputeBlank
		}
		generic := maskRecomputeText(t.text, nums[ti], blanks)
		section := 0
		fmt.Sscanf(t.path, "/sections/%d", &section)
		for i, n := range nums[ti] {
			key := fmt.Sprintf("%s|%s|%d", t.path, generic, i)
			derived := true
			if raw != nil {
				_, inRaw := raw.match(n)
				derived = !inRaw
			}
			tier := 2
			if derived {
				tier = 1
			}
			if downgraded != nil {
				if _, inSQL := downgraded.match(n); inSQL {
					tier = 0
				}
			}
			cands = append(cands, recomputeCandidate{
				claim:   recomputeClaim{ID: assign(key), Location: t.location, key: key, path: t.path, shown: n.text, number: n},
				text:    ti,
				section: section,
				derived: derived,
				tier:    tier,
			})
		}
	}

	// Select: sql-result figures, then derived, then copied figures; within
	// each tier, sections in turn (round robin), each section's figures in
	// document order.
	selected := map[int]bool{}
	for tier := 0; tier <= 2; tier++ {
		bySection := map[int][]int{}
		var order []int
		for i, c := range cands {
			if c.tier != tier {
				continue
			}
			if _, ok := bySection[c.section]; !ok {
				order = append(order, c.section)
			}
			bySection[c.section] = append(bySection[c.section], i)
		}
		for round := 0; len(selected) < recomputeMaxClaims; round++ {
			took := false
			for _, sec := range order {
				if round < len(bySection[sec]) && len(selected) < recomputeMaxClaims {
					selected[bySection[sec][round]] = true
					took = true
				}
			}
			if !took {
				break
			}
		}
	}

	// Mask each text: selected figures get their id, the others 【*】.
	masks := make([][]string, len(texts))
	for ti := range texts {
		masks[ti] = make([]string, len(nums[ti]))
		for i := range masks[ti] {
			masks[ti][i] = recomputeHidden
		}
	}
	pos := make([]int, len(texts))
	idx := make([]int, len(cands))
	for i, c := range cands {
		idx[i] = pos[c.text]
		pos[c.text]++
		if selected[i] {
			masks[c.text][idx[i]] = recomputeSlot(c.claim.ID)
		}
	}
	out := make([]recomputeClaim, 0, len(selected))
	for i, c := range cands {
		if !selected[i] {
			continue
		}
		c.claim.Masked = maskRecomputeText(texts[c.text].text, nums[c.text], masks[c.text])
		c.claim.original = texts[c.text].text
		out = append(out, c.claim)
	}
	return out, len(cands)
}

// rawRecomputeLedger holds every cell of the raw datasets, to tell figures
// copied from the data apart from derived ones.
func rawRecomputeLedger(inputs []conclusionDatasetInput) *numberLedger {
	l := &numberLedger{}
	for _, in := range inputs {
		l.addRows(in.Rows, nil, ledgerContext, in.ID)
	}
	return l
}

// downgradedLedger holds the values of the active processed datasets built
// by sql steps (nil when there are none), for recompute priority.
func (h *ruleConfigMCPHandler) downgradedLedger() *numberLedger {
	h.mu.Lock()
	defer h.mu.Unlock()
	var l *numberLedger
	for _, p := range h.processed {
		if p.SupersededBy != "" || !p.sqlDowngraded() {
			continue
		}
		if l == nil {
			l = &numberLedger{}
		}
		l.addRows(p.Rows, nil, ledgerContext, p.ID)
	}
	return l
}

// thresholdRecomputeLedger holds the numbers written in the design and the
// rules, against which a claim the recompute agent marks as a threshold is
// checked.
func thresholdRecomputeLedger(design string, rules []recomputeRule) *numberLedger {
	l := &numberLedger{}
	l.addText(design, ledgerRule, "设计思路")
	for _, r := range rules {
		l.addText(r.Title+" "+r.Instruction, ledgerRule, "逻辑规则 "+r.ID)
	}
	return l
}

// isRecomputeThreshold reports whether a displayed figure is a number
// written in the design or rules.
func isRecomputeThreshold(l *numberLedger, n displayedNumber) bool {
	if l == nil {
		return false
	}
	_, ok := l.match(n)
	return ok
}

// recomputeMatches reports whether a recomputed value agrees with the
// displayed figure at its display precision. Signs are compared by absolute
// value, since conclusions write them in words ("下降 3.2%"); a percent may be
// recomputed as a percent or a ratio, a 万/亿 figure in that unit or in base
// units (the ledger's candidates).
func recomputeMatches(n displayedNumber, v *big.Rat) bool {
	f, _ := v.Float64()
	f = math.Abs(f)
	for _, c := range n.candidates() {
		// Extra float slack for SQLite's double arithmetic.
		slack := 1e-9 * math.Max(1, math.Abs(c.center))
		if math.Abs(f-c.center) <= c.half+slack {
			return true
		}
	}
	return false
}

// formatRecomputed shows a recomputed value with up to 6 decimals.
func formatRecomputed(v *big.Rat) string {
	s := v.FloatString(6)
	if strings.Contains(s, ".") {
		s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	}
	return s
}

// compareRecompute builds the report of the given claims against the cached
// answers. disputes are the main agent's reasons by claim id.
func compareRecompute(mode string, claims []recomputeClaim, figures int, st *recomputeState, disputes map[string]string) *recomputeReport {
	rep := &recomputeReport{Mode: mode, Figures: figures, Runs: st.runs, Rejections: st.rejections, Arbitrations: st.arbitrations, Notes: slices.Clone(st.notes), Claims: []recomputeClaimResult{}}
	for _, c := range claims {
		res := recomputeClaimResult{ID: c.ID, Location: c.Location, Text: c.Masked, Displayed: c.shown}
		ans := st.results[c.key]
		if ans != nil {
			res.ReusedFrom = ans.ReusedFrom
		}
		switch {
		case ans == nil:
			res.Status = recomputeUnchecked
		case ans.Threshold != "":
			res.Status = recomputeThreshold
			res.Note = ans.Threshold
		case ans.Unresolved != "":
			res.Status = recomputeUnresolved
			res.Note = ans.Unresolved
		case ans.Value == nil:
			res.Status = recomputeUnchecked
			res.Note = ans.Note
		default:
			res.Recomputed = formatRecomputed(ans.Value)
			res.SQL = ans.SQL
			res.Note = ans.Note
			v := st.verdicts[c.key]
			if v != nil && v.Shown != c.shown {
				v = nil // the figure changed since it was arbitrated
			}
			if v != nil {
				res.Verdict, res.VerdictReason, res.VerdictSQL = v.Side, v.Reason, v.SQL
			}
			if recomputeMatches(c.number, ans.Value) {
				res.Status = recomputeMatched
			} else if v != nil && v.Side == verdictConclusion {
				res.Status = recomputeUpheld
			} else if v != nil && v.Side == verdictRecompute {
				// Arbitration found the recompute right: a dispute no longer
				// lets the figure through.
				res.Status = recomputeMismatched
			} else if reason := disputes[c.ID]; reason != "" {
				res.Status = recomputeDisputed
				res.Dispute = reason
			} else {
				res.Status = recomputeMismatched
			}
		}
		rep.Total++
		switch res.Status {
		case recomputeMatched:
			rep.Matched++
		case recomputeMismatched:
			rep.Mismatched++
		case recomputeDisputed:
			rep.Disputed++
		case recomputeThreshold:
			rep.Thresholds++
		case recomputeUpheld:
			rep.Upheld++
		default:
			rep.Unchecked++
		}
		rep.Claims = append(rep.Claims, res)
	}
	switch {
	case rep.Total == 0 || rep.Total == rep.Unchecked && st.runs == 0:
		rep.Status = recomputeSkipped
	case rep.Mismatched > 0:
		rep.Status = recomputeMismatched
	case rep.Disputed > 0:
		rep.Status = recomputeDisputed
	case rep.Unchecked > 0 || rep.notSelected() > 0:
		rep.Status = recomputePartial
	default:
		rep.Status = recomputePassed
	}
	return rep
}

// notSelected is how many figures of the conclusion were left out of the
// recompute by the claim limit.
func (r *recomputeReport) notSelected() int { return max(0, r.Figures-r.Total) }

// gateFeedback tells the main agent which figures the independent recompute
// disagrees with, with the recompute's value and SQL, and how to respond.
func (r *recomputeReport) gateFeedback() string {
	var b strings.Builder
	fmt.Fprintf(&b, "独立重算与结论中的 %d 个数字不一致，结论暂不交付。重算由另一个 Agent 只依据规则、设计思路与原始数据集（d1…）用 SQL 独立完成，未参考你的加工过程：", r.Mismatched)
	n := 0
	for _, c := range r.Claims {
		if c.Status != recomputeMismatched {
			continue
		}
		if n == recomputeFeedbackClaims {
			fmt.Fprintf(&b, "\n…另有 %d 处", r.Mismatched-n)
			break
		}
		n++
		fmt.Fprintf(&b, "\n- %s（%s）：%s 中你写的是 %s，独立重算为 %s", c.ID, c.Location, c.Text, c.Displayed, c.Recomputed)
		if c.Note != "" {
			fmt.Fprintf(&b, "；重算口径：%s", c.Note)
		}
		if c.SQL != "" {
			fmt.Fprintf(&b, "\n  重算 SQL：%s", clipBytes(strings.Join(strings.Fields(c.SQL), " "), 600))
		}
		if c.Verdict == verdictRecompute {
			fmt.Fprintf(&b, "\n  仲裁裁定重算一方正确：%s。请按该口径修正此数字，不能再对该编号提出异议。", c.VerdictReason)
		}
	}
	b.WriteString("\n请逐条对照规则核对口径（筛选条件、分组层级、分子分母、单位与四舍五入），必要时用 query_dataset 在原始数据集上验证，修正加工或数字后重新提交。")
	b.WriteString("若核对后确认你的数字正确、重算口径有误，可在 submit_unit_conclusion 的 recomputeDisputes 中按编号（如 R3）写明依据的规则与理由，该数字将标记为有争议后交付。")
	return b.String()
}

// recomputeID returns the stable id of a claim key, assigning the next one.
func (st *recomputeState) recomputeID(key string) string {
	if id, ok := st.ids[key]; ok {
		return id
	}
	if st.ids == nil {
		st.ids = map[string]string{}
	}
	id := "R" + strconv.Itoa(len(st.ids)+1)
	st.ids[key] = id
	return id
}

// recomputeTaskFor collects what the recompute agent may see for these
// claims: rules (text only), design, parameters and the authorized datasets.
func (h *ruleConfigMCPHandler) recomputeTaskFor(claims []recomputeClaim) *recomputeTask {
	opt := h.ruleOptimization()
	rules := make([]recomputeRule, 0, len(opt.LogicCards))
	for i, card := range opt.LogicCards {
		rules = append(rules, recomputeRule{
			ID:          "L" + strconv.Itoa(i+1),
			Title:       card.Title,
			Instruction: card.Instruction,
			Datasets:    h.cardDatasets(card),
		})
	}
	design := []rune(unitDesignOrDefault(h.job.design))
	if len(design) > recomputeDesignMaxRunes {
		design = append(design[:recomputeDesignMaxRunes], []rune("…（以下省略）")...)
	}
	return &recomputeTask{
		Title:      h.job.title,
		Design:     string(design),
		Rules:      rules,
		Params:     h.job.params,
		Missing:    h.job.missing,
		Inputs:     h.job.inputs,
		Claims:     claims,
		thresholds: thresholdRecomputeLedger(unitDesignOrDefault(h.job.design), rules),
	}
}

// recomputeBudget is the time one recompute run may take: at most
// recomputeMaxBudget, and no more than the stage has left after reserving
// time for the main agent to repair its conclusion.
func (h *ruleConfigMCPHandler) recomputeBudget() time.Duration {
	if h.stageDeadline.IsZero() {
		return recomputeMaxBudget
	}
	return min(recomputeMaxBudget, time.Until(h.stageDeadline)-recomputeRepairReserve)
}

// checkRecompute runs the recompute gate on a submitted conclusion: claims
// without a cached answer are sent to a recompute run (when runs and time
// allow), then every claim is compared. It returns nil when recompute is off.
// last means the analysing agent gets no further chance to answer a
// mismatch (final submission, rejections used up, or audit mode): undisputed
// mismatches are then arbitrated rather than left standing unexamined.
func (h *ruleConfigMCPHandler) checkRecompute(ctx context.Context, report *topicConclusionReport, disputes []recomputeDispute, last bool) *recomputeReport {
	if h.recomputeMode == "" || h.recomputeMode == recomputeOff {
		return nil
	}
	ledger := h.numberLedger()
	downgraded := h.downgradedLedger()
	h.mu.Lock()
	if h.recompute == nil {
		h.recompute = &recomputeState{results: map[string]*recomputeAnswer{}, attempted: map[string]bool{}}
	}
	st := h.recompute
	claims, figures := extractRecomputeClaimsWith(report, ledger, rawRecomputeLedger(h.job.inputs), downgraded, st.recomputeID)
	var pending []recomputeClaim
	for _, c := range claims {
		if st.attempted[c.key] {
			continue
		}
		// A sentence reworded while fixing it gets new claim keys; when the
		// figure equals what was already recomputed at the same place, that
		// result is reused instead of spending a run on it.
		if a := st.reusable(c); a != nil {
			st.results[c.key] = a
			st.attempted[c.key] = true
			continue
		}
		pending = append(pending, c)
	}
	runs := st.runs
	h.mu.Unlock()

	if len(pending) > 0 {
		budget := h.recomputeBudget()
		switch {
		case h.recomputeRun == nil:
			h.addRecomputeNote("未配置独立重算服务，数字未重算")
		case runs >= recomputeMaxRuns:
			h.addRecomputeNote(fmt.Sprintf("已达到 %d 次重算上限，%d 个新数字未重算", recomputeMaxRuns, len(pending)))
		case budget < recomputeMinBudget:
			h.addRecomputeNote(fmt.Sprintf("剩余时间不足，%d 个数字未重算", len(pending)))
		default:
			h.mu.Lock()
			st.runs++
			for _, c := range pending {
				st.attempted[c.key] = true
			}
			h.mu.Unlock()
			answers, err := h.recomputeRun(ctx, h.recomputeTaskFor(pending), budget)
			h.mu.Lock()
			got := 0
			for _, c := range pending {
				if a, ok := answers[c.ID]; ok {
					a := a
					st.results[c.key] = &a
					got++
				} else if err != nil {
					// Not reached before the run ended: a later submission
					// may still recompute it while runs remain.
					delete(st.attempted, c.key)
				}
			}
			if err != nil {
				st.notes = append(st.notes, fmt.Sprintf("第 %d 次重算未完成（已取得 %d/%d 个结果）：%s", st.runs, got, len(pending), clipBytes(err.Error(), 200)))
			}
			h.mu.Unlock()
		}
	}

	byID := map[string]string{}
	for _, d := range disputes {
		id, reason := strings.ToUpper(strings.TrimSpace(d.Claim)), strings.TrimSpace(d.Reason)
		if id != "" && reason != "" {
			byID[id] = string([]rune(reason)[:min(len([]rune(reason)), recomputeDisputeMaxRunes)])
		}
	}
	h.mu.Lock()
	rep := compareRecompute(h.recomputeMode, claims, figures, st, byID)
	cases := h.arbitrationCases(claims, rep, last || h.recomputeMode != recomputeEnforce)
	h.mu.Unlock()
	// Disputed figures go to an arbitration agent; its verdicts settle them.
	// The report is rebuilt for its verdicts and any note on a skipped run.
	if len(cases) > 0 {
		h.arbitrate(ctx, cases)
		h.mu.Lock()
		rep = compareRecompute(h.recomputeMode, claims, figures, st, byID)
		h.mu.Unlock()
	}
	// When arbitration found the recompute misread the rules, the figures it
	// still disagrees on are likely the same misreading: they are recomputed
	// once more following the rulings, instead of each needing a dispute.
	if h.recomputeWithRulings(ctx, claims, rep) {
		h.mu.Lock()
		rep = compareRecompute(h.recomputeMode, claims, figures, st, byID)
		h.mu.Unlock()
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if n := rep.notSelected(); n > 0 {
		rep.Notes = append(rep.Notes, fmt.Sprintf("结论共 %d 个数字，按优先级（计算得出的数字优先、各板块轮流）选取 %d 个重算，%d 个未选取", figures, rep.Total, n))
	}
	return rep
}

// recomputeMaxRulings caps the arbitration rulings given to a rerun.
const recomputeMaxRulings = 12

// recomputeWithRulings reruns the recompute for the claims rep still finds
// mismatched (not arbitrated) once arbitration has upheld the conclusion
// against the recompute, giving the run the rulings' reasons. Each claim is
// rerun at most once; the usual run limit and time budget apply. It reports
// whether any answer was replaced.
func (h *ruleConfigMCPHandler) recomputeWithRulings(ctx context.Context, claims []recomputeClaim, rep *recomputeReport) bool {
	h.mu.Lock()
	st := h.recompute
	var rulings []string
	seen := map[string]bool{}
	keys := make([]string, 0, len(st.verdicts))
	for k := range st.verdicts {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		v := st.verdicts[k]
		reason := strings.TrimSpace(v.Reason)
		if v.Side != verdictConclusion || reason == "" || seen[reason] || len(rulings) >= recomputeMaxRulings {
			continue
		}
		seen[reason] = true
		rulings = append(rulings, clipBytes(reason, 600))
	}
	var pending []recomputeClaim
	for i, res := range rep.Claims {
		if i >= len(claims) || res.Status != recomputeMismatched || res.Verdict != "" || st.rerun[claims[i].key] {
			continue
		}
		pending = append(pending, claims[i])
	}
	runs := st.runs
	h.mu.Unlock()
	if len(rulings) == 0 || len(pending) == 0 || h.recomputeRun == nil {
		return false
	}
	budget := h.recomputeBudget()
	switch {
	case runs >= recomputeMaxRuns:
		h.addRecomputeNote(fmt.Sprintf("已达到 %d 次重算上限，%d 个不一致的数字未按仲裁口径复算", recomputeMaxRuns, len(pending)))
		return false
	case budget < recomputeMinBudget:
		h.addRecomputeNote(fmt.Sprintf("剩余时间不足，%d 个不一致的数字未按仲裁口径复算", len(pending)))
		return false
	}
	h.mu.Lock()
	st.runs++
	if st.rerun == nil {
		st.rerun = map[string]bool{}
	}
	for _, c := range pending {
		st.rerun[c.key] = true
	}
	n := st.runs
	h.mu.Unlock()
	task := h.recomputeTaskFor(pending)
	task.Rulings = rulings
	answers, err := h.recomputeRun(ctx, task, budget)
	h.mu.Lock()
	defer h.mu.Unlock()
	replaced := false
	for _, c := range pending {
		if a, ok := answers[c.ID]; ok {
			a := a
			st.results[c.key] = &a
			replaced = true
		}
	}
	if err != nil {
		st.notes = append(st.notes, fmt.Sprintf("第 %d 次重算（按仲裁口径复算）未完成：%s", n, clipBytes(err.Error(), 200)))
	}
	return replaced
}

// reusable returns, for a claim not yet recomputed, a copy of a value
// recomputed earlier for a claim at the same path (the same bullet, paragraph
// or table cell) that equals the claim's figure at its display precision.
// Only answers computed by a run are reused, never reused ones, and the copy
// records the claim it was computed for. It returns nil when none matches.
func (st *recomputeState) reusable(c recomputeClaim) *recomputeAnswer {
	keys := make([]string, 0, len(st.results))
	for k := range st.results {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		a := st.results[k]
		if a == nil || a.Value == nil || a.ReusedFrom != "" || !strings.HasPrefix(k, c.path+"|") {
			continue
		}
		if recomputeMatches(c.number, a.Value) {
			copied := *a
			copied.ReusedFrom = st.ids[k]
			return &copied
		}
	}
	return nil
}

// arbitrationCases lists the disputed claims of rep not yet arbitrated with
// their current figure. The caller holds h.mu.
// With last, undisputed mismatches are included (see checkRecompute).
func (h *ruleConfigMCPHandler) arbitrationCases(claims []recomputeClaim, rep *recomputeReport, last bool) []arbitrationCase {
	st := h.recompute
	var cases []arbitrationCase
	for i, res := range rep.Claims {
		// On the last chance, a mismatch the analysing agent did not dispute
		// is arbitrated too:
		// the recompute can misread a rule (ignore its rounding, say) as
		// easily as the conclusion can, and only a ruling against the rule
		// text tells which. A recompute found right keeps it mismatched.
		undisputed := last && res.Status == recomputeMismatched && res.Verdict == ""
		if res.Status != recomputeDisputed && !undisputed || i >= len(claims) {
			continue
		}
		if undisputed {
			res.Dispute = "结论方未对该差异提出说明，请仅依据规则原文与源数据独立判断哪个数值符合规则"
		}
		c := claims[i]
		ans := st.results[c.key]
		if ans == nil || ans.Value == nil || st.arbitrated[c.key+"|"+c.shown] {
			continue
		}
		cases = append(cases, arbitrationCase{
			ID: c.ID, Location: c.Location, Text: c.original,
			ConclusionValue: c.shown, ConclusionReason: res.Dispute,
			RecomputeValue: res.Recomputed, RecomputeSQL: ans.SQL, RecomputeNote: ans.Note,
			number: c.number, recompute: ans.Value,
		})
	}
	return cases
}

// arbitrate runs one arbitration for cases when the runner, the run limit and
// the stage's time allow, and stores the verdicts; otherwise it notes why the
// cases were not arbitrated. It reports whether any verdict was stored.
func (h *ruleConfigMCPHandler) arbitrate(ctx context.Context, cases []arbitrationCase) bool {
	budget := h.arbitrationBudget()
	h.mu.Lock()
	st := h.recompute
	switch {
	case h.arbitrationRun == nil:
		h.mu.Unlock()
		h.addRecomputeNote("未配置仲裁服务，有争议的数字未裁定")
		return false
	case st.arbitrations >= arbitrationMaxRuns:
		h.mu.Unlock()
		h.addRecomputeNote(fmt.Sprintf("已达到 %d 次仲裁上限，%d 个争议未裁定", arbitrationMaxRuns, len(cases)))
		return false
	case budget < arbitrationMinBudget:
		h.mu.Unlock()
		h.addRecomputeNote(fmt.Sprintf("剩余时间不足，%d 个争议未裁定", len(cases)))
		return false
	}
	st.arbitrations++
	if st.arbitrated == nil {
		st.arbitrated = map[string]bool{}
	}
	if st.verdicts == nil {
		st.verdicts = map[string]*arbitrationVerdict{}
	}
	byID := map[string]recomputeClaim{}
	for key, id := range st.ids {
		byID[id] = recomputeClaim{key: key}
	}
	for _, c := range cases {
		st.arbitrated[byID[c.ID].key+"|"+c.ConclusionValue] = true
	}
	n := st.arbitrations
	h.mu.Unlock()

	base := h.recomputeTaskFor(nil)
	task := &arbitrationTask{Title: base.Title, Design: base.Design, Rules: base.Rules, Params: base.Params,
		Missing: base.Missing, Inputs: base.Inputs, Cases: cases}
	verdicts, err := h.arbitrationRun(ctx, task, budget)

	h.mu.Lock()
	defer h.mu.Unlock()
	if err != nil {
		st.notes = append(st.notes, fmt.Sprintf("第 %d 次仲裁未完成：%s", n, clipBytes(err.Error(), 200)))
	}
	stored := false
	for _, c := range cases {
		if v, ok := verdicts[c.ID]; ok {
			v := v
			st.verdicts[byID[c.ID].key] = &v
			stored = true
		}
	}
	return stored
}

// arbitrationBudget is the time one arbitration run may take: at most
// arbitrationMaxBudget, leaving the main agent time to repair afterwards.
func (h *ruleConfigMCPHandler) arbitrationBudget() time.Duration {
	if h.stageDeadline.IsZero() {
		return arbitrationMaxBudget
	}
	return min(arbitrationMaxBudget, time.Until(h.stageDeadline)-recomputeRepairReserve)
}

// addRecomputeNote records why claims were not recomputed (deduplicated).
func (h *ruleConfigMCPHandler) addRecomputeNote(note string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.recompute != nil && !slices.Contains(h.recompute.notes, note) {
		h.recompute.notes = append(h.recompute.notes, note)
	}
}
