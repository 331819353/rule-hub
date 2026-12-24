package platform

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"rulehub/internal/engine"
)

// 数据集名称里的口径写法与接口「指标」参数取值：目标 S01、实际 S03、同期 S17、同比 S52、完成率 S05。
// 同一基础名称（去掉口径词后的名称）下的数据集是同一份数据的不同口径，可以直接互换：
// 「产业收入实际趋势-国内」「产业收入同比趋势-国内」都取 A03032/12099，只是指标参数不同。
var measureWords = []struct{ word, code string }{
	{"完成率", "S05"},
	{"同比", "S52"},
	{"同期", "S17"},
	{"目标", "S01"},
	{"实际", "S03"},
}

var (
	// measurePhrase 匹配「同比口径」「完成率口径」这类写法。
	measurePhrase = regexp.MustCompile(`(完成率|同比|同期|目标|实际)口径`)
	// measureCode 匹配「口径=S52」「口径为 S05」这类写法。
	measureCode = regexp.MustCompile(`口径\s*(?:[=＝为取是]\s*)?(S01|S03|S05|S17|S52)`)
	// measureSubjects 是数据集名称里的业务主题，用于在口径之外再按收入/利润区分。
	measureSubjects = []string{"收入", "利润"}
)

// measureOfDataset 返回数据集名称里的口径编码与去掉口径词的基础名称。
func measureOfDataset(name string) (code, base string) {
	for _, m := range measureWords {
		if strings.Contains(name, m.word) {
			return m.code, strings.ReplaceAll(name, m.word, "")
		}
	}
	return "", name
}

// measureWord 把口径编码翻译成规则文字里的写法，用于说明调整原因。
func measureWord(code string) string {
	for _, m := range measureWords {
		if m.code == code {
			return m.word
		}
	}
	return code
}

// requiredMeasures 取出规则文字明确要求的口径。只认「同比口径」「口径=S52」这类写明口径的写法：
// 规则里顺带提到「不过同期」「海外口径行」都不算要求某个口径，避免把不该换的数据集换掉。
func requiredMeasures(texts ...string) []string {
	var out []string
	for _, text := range texts {
		for _, m := range measurePhrase.FindAllStringSubmatch(text, -1) {
			for _, w := range measureWords {
				if w.word == m[1] {
					out = append(out, w.code)
				}
			}
		}
		for _, m := range measureCode.FindAllStringSubmatch(text, -1) {
			out = append(out, m[1])
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// requiredSubject 返回规则文字唯一指向的业务主题；同时提到收入与利润时无法判断，返回空。
func requiredSubject(texts ...string) string {
	found := ""
	for _, subject := range measureSubjects {
		for _, text := range texts {
			if !strings.Contains(text, subject) {
				continue
			}
			switch {
			case found == "":
				found = subject
			case found != subject:
				return ""
			}
		}
	}
	return found
}

// alignRuleScopes 把规则卡片的数据集范围对齐到规则文字要求的口径。
//
// 规则要求「同比口径」而卡片绑在「实际趋势」数据集上时，规则在数据上无法执行：实际数据集没有同比列，
// 智能体只能改用同比数据集取数，又会被范围核对判成「该规则不适用于该数据集」，两端都通不过。
// 口径写在接口的指标参数里，同名不同口径的数据集就是同一份数据的另一种取数方式，因此这种错配可以确定地修正。
//
// 卡片按来源规则分组后整组调整：判定卡片要求同比时，同组的文案卡片也要一起换，否则智能体在同一份结果上
// 同时标注两张卡片时仍会撞上范围核对。返回的说明按数据集名称写出调整过程，供日志与单元上下文使用。
func alignRuleScopes(opt *engine.RuleOptimization, names map[string]string) []string {
	if opt == nil || len(names) == 0 {
		return nil
	}
	type datasetInfo struct{ code, base, name string }
	info := make(map[string]datasetInfo, len(names))
	ids := make([]string, 0, len(names))
	for id, name := range names {
		code, base := measureOfDataset(name)
		info[id] = datasetInfo{code: code, base: base, name: name}
		ids = append(ids, id)
	}
	// 按数据集编号排序并在同号时按字面比较：调整结果会写进规则卡片，顺序必须稳定，
	// 否则同样的输入会算出不同的草稿指纹，预览缓存与版本比较都会跟着抖动。
	slices.SortFunc(ids, func(a, b string) int {
		if c := datasetOrdinal(a) - datasetOrdinal(b); c != 0 {
			return c
		}
		return strings.Compare(a, b)
	})

	// 同名同口径的数据集不止一个时无法判断该换成哪一个，保持原样交给作者确认。
	counts := map[string]map[string]int{}
	for _, id := range ids {
		in := info[id]
		if in.code == "" || in.base == "" {
			continue
		}
		if counts[in.base] == nil {
			counts[in.base] = map[string]int{}
		}
		counts[in.base][in.code]++
	}
	siblings := map[string]map[string]string{}
	for _, id := range ids {
		in := info[id]
		if in.code == "" || counts[in.base][in.code] != 1 {
			continue
		}
		if siblings[in.base] == nil {
			siblings[in.base] = map[string]string{}
		}
		siblings[in.base][in.code] = id
	}

	refs := make(map[*engine.RuleCard]string, len(opt.LogicCards))
	keys := make(map[*engine.RuleCard]string, len(opt.LogicCards))
	cardRefs := map[string][]string{}
	var groups [][]*engine.RuleCard
	index := map[string]int{}
	for i := range opt.LogicCards {
		card := &opt.LogicCards[i]
		ref := "L" + fmt.Sprint(i+1)
		refs[card] = ref
		key := scopeGroupKey(card, i)
		keys[card] = key
		if at, ok := index[key]; ok {
			groups[at] = append(groups[at], card)
			cardRefs[key] = append(cardRefs[key], ref)
			continue
		}
		index[key] = len(groups)
		groups = append(groups, []*engine.RuleCard{card})
		cardRefs[key] = []string{ref}
	}

	moveTo := func(card *engine.RuleCard, targets []string) {
		targetByBase := map[string]string{}
		for _, t := range targets {
			targetByBase[info[t].base] = t
		}
		move := func(id string) string {
			if id == "" || slices.Contains(targets, id) {
				return id
			}
			if t, ok := targetByBase[info[id].base]; ok {
				return t
			}
			return id
		}
		card.DatasetID = ""
		card.DatasetIDs = slices.Clone(targets)
		for i := range card.Assertions {
			card.Assertions[i].DatasetID = move(card.Assertions[i].DatasetID)
		}
		for i := range card.Statements {
			card.Statements[i].DatasetID = move(card.Statements[i].DatasetID)
			for j := range card.Statements[i].Values {
				card.Statements[i].Values[j].DatasetID = move(card.Statements[i].Values[j].DatasetID)
			}
		}
		for i := range card.Renders {
			card.Renders[i].DatasetID = move(card.Renders[i].DatasetID)
		}
	}
	labels := func(list []string) string {
		out := make([]string, 0, len(list))
		for _, id := range list {
			if in, ok := info[id]; ok {
				out = append(out, in.name)
			}
		}
		return strings.Join(out, "、")
	}

	var notes []string
	for _, group := range groups {
		var texts []string
		for _, card := range group {
			if card.Category == engine.CardDisplay || card.Category == engine.CardRender {
				continue
			}
			texts = append(texts, card.Title+"\n"+card.Instruction)
		}
		if len(texts) == 0 {
			continue
		}
		measures := requiredMeasures(texts...)
		if len(measures) != 1 {
			continue
		}
		measure := measures[0]
		subject := requiredSubject(texts...)
		// 同一组卡片换到同一批数据集只说明一次。
		noted := map[string]bool{}
		for _, card := range group {
			current := card.BoundDatasetIDs()
			if len(current) > 0 {
				if slices.ContainsFunc(current, func(id string) bool { return info[id].code == measure }) {
					continue
				}
				targets := make([]string, 0, len(current))
				resolved := true
				for _, id := range current {
					next, ok := siblings[info[id].base][measure]
					if !ok {
						resolved = false
						break
					}
					if !slices.Contains(targets, next) {
						targets = append(targets, next)
					}
				}
				if !resolved || len(targets) == 0 {
					continue
				}
				moveTo(card, targets)
				key := strings.Join(targets, ",")
				if !noted[key] {
					noted[key] = true
					notes = append(notes, fmt.Sprintf("规则 %s 要求%s口径（%s），适用数据集由「%s」调整为「%s」。",
						strings.Join(cardRefs[keys[card]], "、"), measureWord(measure), measure, labels(current), labels(targets)))
				}
				continue
			}
			// 规则没有限定数据集（等于适用全部数据集）时，按文字里的口径与主题收窄，
			// 避免在 18 个数据集上重复同一套判定。主题不唯一时不收窄。
			if subject == "" {
				continue
			}
			var targets []string
			for _, id := range ids {
				if info[id].code == measure && strings.Contains(info[id].name, subject) {
					targets = append(targets, id)
				}
			}
			if len(targets) == 0 || len(targets) >= len(ids) {
				continue
			}
			moveTo(card, targets)
			notes = append(notes, fmt.Sprintf("规则 %s 只判定%s的%s口径数据，适用数据集收窄为「%s」。",
				refs[card], subject, measureWord(measure), labels(targets)))
		}
	}
	// 另一类卡片只写了主题、没写口径，也没绑定数据集（如「以产业利润趋势数据集的单月利润额判定」）：
	// 不绑定等于在全部 18 个数据集上都要求实现，收入数据集上的「未实现」会反复打断编排。
	// 主题写得明确时按主题收窄，口径留空，由智能体按数据的实际情况取数。
	for i := range opt.LogicCards {
		card := &opt.LogicCards[i]
		if card.Category == engine.CardDisplay || card.Category == engine.CardRender || len(card.BoundDatasetIDs()) > 0 {
			continue
		}
		subject := requiredSubject(card.Title + "\n" + card.Instruction)
		if subject == "" {
			continue
		}
		var targets []string
		for _, id := range ids {
			if strings.Contains(info[id].name, subject) {
				targets = append(targets, id)
			}
		}
		if len(targets) == 0 || len(targets) >= len(ids) {
			continue
		}
		moveTo(card, targets)
		notes = append(notes, fmt.Sprintf("规则 %s 只判定%s数据，适用数据集由「全部数据集」收窄为「%s」。",
			refs[card], subject, labels(targets)))
	}
	return notes
}

// scopeGroupKey 按来源规则把同一规则的分组卡片归在一起；没有来源规则时卡片自成一组。
func scopeGroupKey(card *engine.RuleCard, at int) string {
	if len(card.SourceRuleIDs) == 0 {
		if at < 0 {
			return "card:" + card.Title
		}
		return "card:" + fmt.Sprint(at)
	}
	ids := slices.Clone(card.SourceRuleIDs)
	slices.Sort(ids)
	return strings.Join(ids, ",")
}

// datasetList 把数据集编号写成一行，用于失败项的位置说明。
func datasetList(ids []string) string {
	if len(ids) == 0 {
		return "全部数据集"
	}
	return strings.Join(ids, "、")
}

// measureMismatchNotice 说明规则适用的数据集与当前数据集口径不同，并给出可执行的改法：
// 规则要求同比而当前是实际趋势时，智能体若照规则取数只能换数据集，随后又会被范围核对判为挂错。
// 口径相同或看不出区别时返回空，不额外引导。
func measureMismatchNotice(sourceID string, targets []string, nameOf func(string) string) string {
	sourceName := nameOf(sourceID)
	code, _ := measureOfDataset(sourceName)
	if sourceName == "" || code == "" {
		return ""
	}
	moved := false
	for _, target := range targets {
		if other, _ := measureOfDataset(nameOf(target)); other != "" && other != code {
			moved = true
		}
	}
	if !moved {
		return ""
	}
	return fmt.Sprintf("数据集 %s「%s」是%s口径，与规则要求的口径不同：请在该规则适用的数据集上实现，或请作者按要求的口径重新润色这张规则的适用数据集。",
		sourceID, sourceName, measureWord(code))
}

// conditionSummary 把断言条件写成一行，便于在提示里指出可能写错的字段与取值。
func conditionSummary(conds []engine.AssertionCondition) string {
	if len(conds) == 0 {
		return "无条件"
	}
	parts := make([]string, 0, len(conds))
	for _, c := range conds {
		parts = append(parts, c.Field+" "+c.Op+" "+conditionValueText(c.Value))
	}
	return strings.Join(parts, "，")
}

// conditionFieldValues 写出条件用到的字段在源数据里的实际取值，帮助作者发现断言写错了字段或取值。
// 只列前几个不同取值：断言条件与源数据不符时，作者最需要知道的是「这个字段里到底装了什么」。
func conditionFieldValues(rows []body, conds []engine.AssertionCondition) string {
	const maxValues = 3
	parts := make([]string, 0, len(conds))
	for _, c := range conds {
		var seen []string
		for _, row := range rows {
			value, ok := row[c.Field]
			if !ok {
				continue
			}
			text := conditionValueText(value)
			if !slices.Contains(seen, text) {
				seen = append(seen, text)
			}
			if len(seen) > maxValues {
				break
			}
		}
		switch {
		case len(seen) == 0:
			parts = append(parts, fmt.Sprintf("源数据没有字段「%s」", c.Field))
		default:
			sample := seen
			more := ""
			if len(sample) > maxValues {
				sample, more = sample[:maxValues], " 等"
			}
			parts = append(parts, fmt.Sprintf("字段「%s」的实际取值是 %s%s", c.Field, strings.Join(sample, "、"), more))
		}
	}
	// 同一份数据里常有几列长得像对象名（name、entity_name、对象）：直接把取值所在的字段说出来，
	// 作者改断言时不用逐个字段试。
	if hint := conditionFieldHint(rows, conds); hint != "" {
		parts = append(parts, hint)
	}
	return strings.Join(parts, "；")
}

// conditionFieldHint 找出真正装着断言取值的字段，用于提示「断言写错了字段」的具体改法。
// 只处理取值清单（in）这类能明确比对的写法，其余比较无法判定，宁可不提示。
func conditionFieldHint(rows []body, conds []engine.AssertionCondition) string {
	for _, c := range conds {
		wanted := conditionValues(c.Value)
		if c.Op != "in" || len(wanted) == 0 {
			continue
		}
		fields := make([]string, 0, 16)
		for _, row := range rows {
			for field := range row {
				if field != c.Field && !slices.Contains(fields, field) {
					fields = append(fields, field)
				}
			}
		}
		slices.Sort(fields)
		for _, field := range fields {
			have := map[string]bool{}
			for _, row := range rows {
				have[conditionValueText(row[field])] = true
			}
			matched := true
			for _, want := range wanted {
				if !have[want] {
					matched = false
					break
				}
			}
			if matched {
				return fmt.Sprintf("这些取值出现在字段「%s」上，断言可以改在该字段", field)
			}
		}
	}
	return ""
}

// conditionValues 拆出取值清单，非清单写法返回空。
func conditionValues(value any) []string {
	switch v := value.(type) {
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			out = append(out, conditionValueText(item))
		}
		return out
	case []string:
		return v
	default:
		return nil
	}
}

// conditionValueText 写出条件的取值，列表按用、分隔。
func conditionValueText(value any) string {
	switch v := value.(type) {
	case nil:
		return "空"
	case []any:
		items := make([]string, 0, len(v))
		for _, item := range v {
			items = append(items, fmt.Sprint(item))
		}
		return strings.Join(items, "、")
	case []string:
		return strings.Join(v, "、")
	default:
		return fmt.Sprint(v)
	}
}
