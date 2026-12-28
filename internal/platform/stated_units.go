package platform

import (
	"regexp"
	"slices"
	"strings"

	"rulehub/internal/engine"
)

// 接口登记的单位可能与实际不符：登记为元，数值其实是万元。作者会在规则中写明实际单位，平台须以规则为准，
// 否则提示中的登记单位与规则互相矛盾，智能体时而按元、时而按万元撰写。这里只认写得明确的说法，
// 同一数据集有互相矛盾的说明时不作更正。

var (
	// statedActual 匹配「实际为万元」「实际单位：万元」「实际上是万元」。
	statedActual = regexp.MustCompile(`(?:实际|其实|真实)(?:上)?(?:的)?(?:单位|数值|数据|口径|值)?\s*(?:均|都|应|应该)?(?:为|是|按|[:：])?\s*[「“"'（(]?(千万元|百万元|亿元|万元|千元|元)`)
	// statedSource 匹配「源数据单位为万元」「接口返回的单位是万元」。
	statedSource = regexp.MustCompile(`(?:源数据|原始数据|源头|源表|来源|数据源|接口|底表|数据集)[^。；;\n，,]{0,12}单位[^。；;\n，,\d]{0,4}?(?:为|是|[:：])\s*[「“"'（(]?(千万元|百万元|亿元|万元|千元|元)`)
	// statedFold 匹配「折亿=÷10000」「折亿时除以 1 万」。
	statedFold = regexp.MustCompile(`折(?:算)?(?:成|为|合)?\s*(亿|万)元?\s*(?:时|则|须|需|[:：=＝,，])*\s*(?:除以|÷|/)\s*([\d,]+|一)\s*(万|亿)?`)
)

// statedMoneyUnit 返回一段规则文字写明的来源金额单位；没有写明或前后矛盾时返回空串。
// 「实际为…」的说法优先于「接口单位是…」：后者可能只是在转述有误的登记单位。
func statedMoneyUnit(text string) string {
	text = simplify(text)
	var actual, source []string
	for _, at := range statedActual.FindAllStringSubmatchIndex(text, -1) {
		// 「实际为万元以上」说的是取值范围。
		if rest := text[at[3]:]; strings.HasPrefix(rest, "以") || strings.HasPrefix(rest, "级") {
			continue
		}
		actual = append(actual, text[at[2]:at[3]])
	}
	for _, m := range statedFold.FindAllStringSubmatch(text, -1) {
		if unit := foldSource(m[1], m[2], m[3]); unit != "" {
			actual = append(actual, unit)
		}
	}
	for _, m := range statedSource.FindAllStringSubmatch(text, -1) {
		source = append(source, m[1])
	}
	for _, found := range [][]string{actual, source} {
		slices.Sort(found)
		switch found = slices.Compact(found); len(found) {
		case 0:
			continue
		case 1:
			return found[0]
		}
		return ""
	}
	return ""
}

// foldSource 由折算目标与除数反推来源单位：折亿除以 10000，来源就是万元。
func foldSource(target, digits, scale string) string {
	divisor := int64(0)
	switch strings.ReplaceAll(digits, ",", "") {
	case "1", "一":
		divisor = 1
	case "10000":
		divisor = 10000
	case "100000000":
		divisor = 100000000
	}
	divisor *= map[string]int64{"": 1, "万": 10000, "亿": 100000000}[scale]
	if divisor <= 1 {
		return ""
	}
	for _, unit := range []string{"元", "千元", "万元"} {
		if moneyMagnitude(unit)*divisor == moneyMagnitude(target+"元") {
			return unit
		}
	}
	return ""
}

// unitStatement 是一条规则对来源单位的说明。fields 为空时适用于数据集的全部金额列。
type unitStatement struct {
	scope engine.RuleDatasetScope
	text  string
	unit  string
}

// unitStatements 收集分析单元中写明来源单位的规则与设计思路。
func unitStatements(design string, logic, style []engine.AgentRule, opt *engine.RuleOptimization) []unitStatement {
	var out []unitStatement
	add := func(scope engine.RuleDatasetScope, text string) {
		if unit := statedMoneyUnit(text); unit != "" {
			out = append(out, unitStatement{scope: scope, text: simplify(text), unit: unit})
		}
	}
	add(engine.RuleDatasetScope{}, design)
	for _, rules := range [][]engine.AgentRule{logic, style} {
		for _, rule := range rules {
			if rule.Enabled {
				add(rule.RuleDatasetScope, rule.Instruction)
			}
		}
	}
	if opt != nil {
		for _, cards := range [][]engine.RuleCard{opt.LogicCards, opt.StyleCards} {
			for _, card := range cards {
				add(card.RuleDatasetScope, card.Instruction)
			}
		}
	}
	return out
}

// configUnitStatements 取分析单元配置（草稿或已发布版本）中的单位说明。
func configUnitStatements(cfg engine.Config, design string) []unitStatement {
	effective := publishedEffectRules(cfg)
	return unitStatements(design, cfg.AgentLogicRules, cfg.AgentStyleRules, &effective)
}

// moneyColumn 判断一列是否为金额：登记了金额单位，或没有登记单位而名称是金额。比率、单价比和文本列不算。
func moneyColumn(c engine.Column) bool {
	if moneyMagnitude(c.Unit) > 0 {
		return true
	}
	name := c.Field + " " + c.Label
	switch strings.ToLower(c.Type) {
	case "string", "text", "date", "datetime", "timestamp", "time", "boolean", "bool":
		return false
	}
	return c.Unit == "" && monetaryName.MatchString(name) && !ratePattern.MatchString(name) && !countName.MatchString(name)
}

// statementBreak 把规则切成句子；单位说明只对同一句点名的字段有效。
var statementBreak = regexp.MustCompile(`[。；;\n]+`)

// namedInStatement 判断规则是否在写明单位的那一句里点名了这一列。接口字段常是英文编码（如 sales）且未登记单位，
// 从名称看不出是金额，只能依靠规则点名。已登记其他单位的列、文本列、比率和数量不算。
func namedInStatement(c engine.Column, st unitStatement) bool {
	switch strings.ToLower(c.Type) {
	case "string", "text", "date", "datetime", "timestamp", "time", "boolean", "bool":
		return false
	}
	name := c.Field + " " + c.Label
	if c.Unit != "" || ratePattern.MatchString(name) || countName.MatchString(name) {
		return false
	}
	for _, sentence := range statementBreak.Split(st.text, -1) {
		if statedMoneyUnit(sentence) != st.unit {
			continue
		}
		if containsName(sentence, simplify(c.Field)) || containsName(sentence, simplify(c.Label)) {
			return true
		}
	}
	return false
}

// containsName 查找字段名。英文编码须为完整单词，避免 sales 命中 salesCount。
func containsName(text, name string) bool {
	if name == "" {
		return false
	}
	word := func(b byte) bool {
		return b == '_' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
	}
	for from := 0; ; {
		at := strings.Index(text[from:], name)
		if at < 0 {
			return false
		}
		start, end := from+at, from+at+len(name)
		if !(start > 0 && word(text[start-1]) && word(name[0])) && !(end < len(text) && word(text[end]) && word(name[len(name)-1])) {
			return true
		}
		from = end
	}
}

// correctUnits 按规则写明的实际单位更正数据集的金额列。规则点名了某些列时只更正这些列；
// 适用于同一列的说明互相矛盾时保留登记单位。
func correctUnits(columns []engine.Column, dataset string, statements []unitStatement) []engine.Column {
	stated := map[string][]string{}
	for _, st := range statements {
		if !st.scope.AppliesToDataset(dataset) {
			continue
		}
		var named, all []string
		for _, c := range columns {
			if !moneyColumn(c) && !namedInStatement(c, st) {
				continue
			}
			all = append(all, c.Field)
			if label := simplify(c.Label); label != "" && strings.Contains(st.text, label) {
				named = append(named, c.Field)
			}
		}
		// 规则常顺带提到其中一两个指标，只有写成「某某列」时才算限定范围。
		if len(named) > 0 && slices.ContainsFunc(columns, func(c engine.Column) bool {
			label := simplify(c.Label)
			return label != "" && (strings.Contains(st.text, label+"列") || strings.Contains(st.text, label+"」列") || strings.Contains(st.text, label+"字段"))
		}) {
			all = named
		}
		for _, field := range all {
			if !slices.Contains(stated[field], st.unit) {
				stated[field] = append(stated[field], st.unit)
			}
		}
	}
	if len(stated) == 0 {
		return columns
	}
	out := slices.Clone(columns)
	for i := range out {
		if units := stated[out[i].Field]; len(units) == 1 {
			out[i].Unit = units[0]
		}
	}
	return out
}

// withStatedUnits 在登记单位之上套用规则写明的实际单位。预览、主题预览与上线重放走同一过程，两条链路的单位一致。
func (sample effectSample) withStatedUnits(t *tenantState, dataset string, statements []unitStatement) effectSample {
	sample = sample.withUnits(t)
	sample.Columns = correctUnits(sample.Columns, dataset, statements)
	return sample
}

// checkedUnitFields 是核对历史预览单位时使用的字段字典，单位与重放时一致。
func (s *Server) checkedUnitFields(rq *request, cfg engine.Config, design string) map[string]optimizationDataset {
	fields := s.optimizationDatasetFields(rq, cfg)
	statements := configUnitStatements(cfg, design)
	if len(statements) == 0 {
		return fields
	}
	for scope, entry := range fields {
		columns := make([]engine.Column, len(entry.Fields))
		for i, f := range entry.Fields {
			columns[i] = engine.Column{Field: f.Field, Label: f.Label, Type: f.Type, Unit: f.Unit}
		}
		entry.Fields = slices.Clone(entry.Fields)
		for i, c := range correctUnits(columns, scope, statements) {
			entry.Fields[i].Unit = c.Unit
		}
		fields[scope] = entry
	}
	return fields
}

// queryUnits 读出汇总查询结果中各指标的单位，作为按别名命名的列。
func queryUnits(res body) []engine.Column {
	metrics, _ := res["metrics"].([]body)
	var out []engine.Column
	for _, m := range metrics {
		alias, _ := m["alias"].(string)
		unit, _ := m["unit"].(string)
		if alias != "" && unit != "" {
			out = append(out, engine.Column{Field: alias, Label: alias, Type: "decimal", Unit: unit})
		}
	}
	return out
}
