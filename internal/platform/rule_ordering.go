package platform

import (
	"regexp"
	"slices"
	"strconv"
	"strings"

	"rulehub/internal/engine"
)

// Each clause is parsed in full before any of its sort keys enter a release.
type orderingRequest struct {
	rule  engine.AgentRule
	path  string
	parts []string
	limit int
}

var orderClause = regexp.MustCompile(`(?i)^(?:先|再|然后|其次)?\s*(?:按(?:照)?|依(?:照)?)?\s*(.+?)\s*(?:字段)?\s*(从小到大|从大到小|升序|降序|正序|倒序|递增|递减|asc|desc)\s*(?:排序|排列|排)?$`)
var firstRows = regexp.MustCompile(`(?i)^(?:仅|只)?\s*(?:保留|取|显示|输出)?\s*(?:前\s*|top\s*)([1-9][0-9]*)\s*(?:条|行|笔|名|组)?$`)
var customOrder = regexp.MustCompile(`^(?:先|再)?(?:按|依)\s*(.+?)\s*(?:按|依)?(?:自定义|自订|指定)(?:次序|顺序)\s*[:：]?$`)
var nextOrderClause = regexp.MustCompile(`^(?:再按|再依|然[后後]按|其次按|(?:[只僅仅]?(?:保留|取|[显顯]示|[输輸]出))\s*前)`)
var businessSortField = regexp.MustCompile(`(?i)^(?:年累计|累计|年度|本年|当月|本月|月度|当日|今日|日报)?(?:实际值?|完成值|目标值?|预算(?:值|收入)?|达成率|完成率|同比|名称|actual|target|budget|rate|yoy|name)$`)

// splitOrderClauses preserves custom rank lists while splitting independent keys.
func splitOrderClauses(text string) []string {
	var parts []string
	start, depth := 0, 0
	for index, r := range text {
		switch r {
		case '[', '【', '「':
			depth++
		case ']', '】', '」':
			depth--
		case ',', '，', '、', ';', '；':
			if depth == 0 {
				parts = append(parts, strings.TrimSpace(text[start:index]))
				start = index + len(string(r))
			}
		}
		if depth == 0 && index > start && strings.ContainsRune("再然其只仅僅保取显顯输輸", r) {
			if nextOrderClause.MatchString(text[index:]) {
				head := strings.TrimSpace(text[start:index])
				// "只取前" forms one clause. A later "取前" is inside that same limit.
				if head != "" && head != "只" && head != "仅" && head != "僅" {
					head = strings.TrimSpace(strings.TrimSuffix(strings.TrimSuffix(head, "后"), "後"))
					parts = append(parts, head)
					start = index
				}
			}
		}
		if depth < 0 {
			return nil
		}
	}
	if depth != 0 {
		return nil
	}
	return append(parts, strings.TrimSpace(text[start:]))
}

// orderingText recognizes an ordering or stand-alone result limit. Delaying field
// resolution lets rules sort a computed aggregate even when entered before GROUP BY.
func orderingText(rule engine.AgentRule, path, text string) (orderingRequest, bool) {
	normalized := ruleSpelling(text)
	req := orderingRequest{rule: rule, path: path}
	if !looksLikeSort(normalized) && !firstRows.MatchString(normalized) && !orderClause.MatchString(normalized) {
		return req, false
	}
	parts := splitOrderClauses(text)
	if len(parts) == 0 {
		return req, true
	}
	last := firstRows.FindStringSubmatch(ruleSpelling(parts[len(parts)-1]))
	if last != nil {
		n, err := strconv.Atoi(last[1])
		if err != nil {
			return req, true
		}
		req.limit = n
		parts = parts[:len(parts)-1]
	}
	req.parts = parts
	return req, true
}

// parseOrderPart returns one complete field and direction. Custom rank values
// retain their original spelling because they are compared with business data.
func parseOrderPart(part string) (string, string, []string, bool) {
	if start := strings.IndexAny(part, "[【「"); start >= 0 {
		end := strings.LastIndexAny(part, "]】」")
		if end <= start {
			return "", "", nil, false
		}
		head := customOrder.FindStringSubmatch(ruleSpelling(strings.TrimSpace(part[:start])))
		endRune := []rune(part[end:])[0]
		tail := strings.TrimSpace(part[end+len(string(endRune)):])
		if head != nil && (tail == "" || tail == "排序" || tail == "排列") {
			raw := []rune(part[start:end])
			ranks := strings.FieldsFunc(string(raw[1:]), func(r rune) bool { return strings.ContainsRune("、,，>＞", r) })
			var values []string
			for _, rank := range ranks {
				value := strings.Trim(strings.TrimSpace(rank), "'\"")
				if value == "" || slices.Contains(values, value) {
					return "", "", nil, false
				}
				values = append(values, value)
			}
			if len(values) > 0 {
				return head[1], "custom", values, true
			}
		}
	}
	m := orderClause.FindStringSubmatch(ruleSpelling(part))
	if m == nil {
		return "", "", nil, false
	}
	field := strings.Trim(strings.TrimSpace(m[1]), "「」“”\"")
	return field, sortDirections[strings.ToLower(m[2])], nil, field != ""
}

// resolveOrderColumn permits exact visible names and known business synonyms.
// Arbitrary sentence fragments must not be shortened to a plausible field name.
func resolveOrderColumn(field string, cols []engine.Column) (engine.Column, []engine.Column, bool) {
	if f, ok := resolveGroupField(field, cols); ok {
		for _, col := range cols {
			if col.Field == f.Alias {
				return col, nil, true
			}
		}
	}
	if businessSortField.MatchString(strings.Join(strings.Fields(field), "")) {
		return resolveRuleField(field, cols)
	}
	return engine.Column{}, nil, false
}

// bind appends a complete ordering atomically. A malformed secondary key must
// never change the primary direction or leave a partially applied ranking.
func (req orderingRequest) bind(plan *datasetExecutionPlan, cols []engine.Column) {
	gap := func(kind, message string) {
		plan.Gaps = append(plan.Gaps, capabilityGap{RuleID: req.rule.RuleID, Kind: kind, Field: req.path + "/instruction", Instruction: req.rule.Instruction, Message: message})
	}
	invalid := "规则「" + req.rule.Name + "」的排序未生效，请为每个字段指定升序、降序或自定义顺序"
	if len(req.rule.TestCases) > 0 || len(req.parts) == 0 && req.limit == 0 {
		gap(gapKindSort, invalid)
		return
	}
	var steps []sortStep
	var notes []string
	for _, part := range req.parts {
		field, direction, custom, ok := parseOrderPart(part)
		if !ok {
			gap(gapKindSort, invalid)
			return
		}
		if plan.Group != nil {
			output := plan.groupColumns(cols)
			if col, ok := plan.Group.aggregateColumn(field, output); ok {
				steps = append(steps, sortStep{RuleID: req.rule.RuleID, FieldID: col.FieldID, Alias: col.Field, Type: col.Type, Direction: direction, Custom: custom, Output: true})
				continue
			}
		}
		step, note, err := compileSortStep(req.rule, field, direction, cols, req.path)
		if err != nil {
			gap(gapKindSort, err.Message)
			return
		}
		if step.Alias == "" {
			gap(gapKindField, note)
			return
		}
		step.Custom = custom
		if plan.Group != nil {
			if _, ok := plan.Group.groupSortField(step, plan.groupColumns(cols)); !ok {
				gap(gapKindSort, "分组排序请指定分组键、记录数或具体聚合指标，如 amount_sum 或 amount_avg")
				return
			}
		}
		if note != "" {
			notes = append(notes, note)
		}
		steps = append(steps, step)
	}
	plan.Sort = append(plan.Sort, steps...)
	if req.limit > 0 && (plan.Limit == 0 || req.limit < plan.Limit) {
		plan.Limit = req.limit
	}
	for _, note := range notes {
		gap(gapKindField, note)
	}
}

// aggregateColumn resolves the public alias, display label or a metric expressed
// using a source business name (for example 金额平均 when the label is amount).
func (g *groupPlan) aggregateColumn(name string, cols []engine.Column) (engine.Column, bool) {
	if col, ok := namedAggregate(name, cols); ok {
		return col, true
	}
	m := groupMetricExpr.FindStringSubmatch(groupOperationSpelling.Replace(ruleSpelling(name)))
	if m != nil {
		var matches []engine.Column
		for i, v := range g.Metrics {
			col := cols[len(g.Keys)+1+i]
			label := strings.TrimSpace(strings.TrimSuffix(col.Label, groupOpLabels[v.Op]))
			if v.Op == groupOps[m[2]] && (groupFieldName(v.Alias) == groupFieldName(m[1]) || groupFieldName(label) == groupFieldName(m[1])) {
				matches = append(matches, col)
			}
		}
		if len(matches) == 1 {
			return matches[0], true
		}
	}
	return engine.Column{}, false
}

// namedAggregate binds an emitted name or business label without confusing two
// operations on the same input. Generated field IDs need not be source field IDs.
func namedAggregate(name string, cols []engine.Column) (engine.Column, bool) {
	term := normalizeTerm(ruleSpelling(name))
	if term == "笔数" || term == "行数" || term == "组内笔数" {
		term = "记录数"
	}
	var found []engine.Column
	for _, col := range cols {
		if term == normalizeTerm(ruleSpelling(col.Field)) || term == normalizeTerm(ruleSpelling(col.Label)) {
			found = append(found, col)
		}
	}
	if len(found) == 1 {
		return found[0], true
	}
	return engine.Column{}, false
}
