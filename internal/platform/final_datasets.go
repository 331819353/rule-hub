package platform

import (
	"reflect"
	"slices"
	"strings"

	"rulehub/internal/engine"
)

// implementsRule 判断结果集是否落实了作者的规则（L、S 编号）。只标注指标需求（M）或没有标注的结果集，
// 是为撰写结论另取的数字，例如从各月汇总中取出收入最高的月份。
func (p processedDatasetSummary) implementsRule(accept func(op string) bool) bool {
	return slices.ContainsFunc(p.Steps, func(step processedStepLog) bool {
		return accept(step.Op) && slices.ContainsFunc(ruleRefs(step.RuleRef), func(ref string) bool { return ref[0] == 'L' || ref[0] == 'S' })
	})
}

// computes 判断结果集是否在输入之上产出了新内容，而不只是重新排列、筛选或取字段。
func (p processedDatasetSummary) computes() bool {
	return slices.ContainsFunc(p.Steps, func(step processedStepLog) bool {
		return !slices.Contains([]string{"sort", "select", "filter", "limit"}, step.Op)
	})
}

// stepObjects 兼容实时步骤的对象列表和历史预览反序列化后的接口列表。内容不完整时不推断等价。
func stepObjects(value any) []body {
	if rows, ok := value.([]body); ok {
		return rows
	}
	raw, _ := value.([]any)
	rows := make([]body, 0, len(raw))
	for _, v := range raw {
		row, ok := v.(body)
		if !ok {
			return nil
		}
		rows = append(rows, row)
	}
	return rows
}

// sameLimitedRanking 判断全量排序是否只是同一截取规则的辅助表。要求相同来源（由调用方检查）、
// 维度、聚合依据、排序字段及方向，且排序与截取落实同一规则。只允许附加分类标签和辅助指标。
// 不将过滤、关联、不同的派生公式或其他规则的正式榜单判作重复。
func sameLimitedRanking(full, top []processedStepLog) bool {
	if len(full) != 2 || len(top) < 3 || full[0].Op != "aggregate" || top[0].Op != "aggregate" || full[1].Op != "sort" {
		return false
	}
	a, b, order := full[0], top[0], full[1]
	if a.RuleRef == "" || a.RuleRef != b.RuleRef || a.InputRows != b.InputRows || a.OutputRows != b.OutputRows ||
		len(stringList(a.Detail["groupBy"])) == 0 || !reflect.DeepEqual(a.Detail["groupBy"], b.Detail["groupBy"]) {
		return false
	}
	sorted, limited := false, false
	for _, s := range top[1:] {
		switch s.Op {
		case "derive":
			if s.Detail["cases"] == nil {
				return false
			}
		case "sort":
			if sorted || order.RuleRef != s.RuleRef || !reflect.DeepEqual(order.Detail, s.Detail) {
				return false
			}
			sorted = true
		case "limit":
			if !sorted || limited || s.RuleRef != order.RuleRef || s.InputRows <= s.OutputRows {
				return false
			}
			limited = true
		default:
			return false
		}
	}
	if !limited {
		return false
	}
	// 排序至少使用一个相同的聚合指标。只匹配步骤日志能完整表达的聚合，不比较未记载倍率的比率。
	all := stepObjects(a.Detail["metrics"])
	keys := stepObjects(order.Detail["orderBy"])
	ranked := false
	for _, m := range stepObjects(b.Detail["metrics"]) {
		alias, _ := m["alias"].(string)
		op, _ := m["op"].(string)
		if alias == "" || !slices.Contains([]string{"sum", "avg", "count", "count_distinct", "min", "max"}, op) ||
			!slices.ContainsFunc(all, func(other body) bool { return reflect.DeepEqual(other, m) }) {
			return false
		}
		ranked = ranked || slices.ContainsFunc(keys, func(key body) bool { return key["field"] == alias })
	}
	return ranked
}

// selectedFrom 判断 full 是否只是 selected 的全量底表：两者从同一输入按相同步骤汇总，selected 再按作者的规则取前几名，
// 或只保留达到条件的对象；full 没有落实其他规则。这样的底表供计算占比使用，交付它等于绕过「只保留」的要求。
// full 若还落实了 selected 没有的规则（如另一条要求列出全部对象），仍是正式输出。
func selectedFrom(full, selected processedDatasetSummary) bool {
	prefix := full.Steps
	for len(prefix) > 0 && (prefix[len(prefix)-1].Op == "sort" || prefix[len(prefix)-1].Op == "select") {
		prefix = prefix[:len(prefix)-1]
	}
	n := len(prefix)
	if n == 0 || n >= len(selected.Steps) || prefix[n-1].Op != "aggregate" {
		return false
	}
	// 底表可以多带几项辅助指标；分组、筛选条件和入选结果用到的指标必须一致。
	if !slices.EqualFunc(prefix, selected.Steps[:n], func(a, b processedStepLog) bool {
		if a.Op != b.Op || a.InputRows != b.InputRows || a.OutputRows != b.OutputRows {
			return false
		}
		if a.Op != "aggregate" {
			return reflect.DeepEqual(a.Detail, b.Detail)
		}
		extra := stepObjects(a.Detail["metrics"])
		return reflect.DeepEqual(a.Detail["groupBy"], b.Detail["groupBy"]) && !slices.ContainsFunc(stepObjects(b.Detail["metrics"]), func(m body) bool {
			return !slices.ContainsFunc(extra, func(o body) bool { return reflect.DeepEqual(m, o) })
		})
	}) {
		return false
	}
	// 底表末尾若以自己的方式落实了规则（例如按相反方向排序），说明它是作者要求的另一份结果。
	for _, tail := range full.Steps[n:] {
		if tail.RuleRef != "" && !slices.ContainsFunc(selected.Steps[n:], func(s processedStepLog) bool {
			return s.Op == tail.Op && s.RuleRef == tail.RuleRef && reflect.DeepEqual(s.Detail, tail.Detail)
		}) {
			return false
		}
	}
	cited := map[string]bool{}
	narrowed := false
	for _, s := range selected.Steps {
		for _, ref := range ruleRefs(s.RuleRef) {
			cited[ref] = true
		}
	}
	for _, s := range selected.Steps[n:] {
		switch s.Op {
		case "filter", "limit":
			narrowed = narrowed || s.OutputRows < s.InputRows && strings.ContainsAny(s.RuleRef, "LS")
		case "sort", "select", "derive":
		default:
			return false
		}
	}
	return narrowed && !slices.ContainsFunc(full.Steps, func(s processedStepLog) bool {
		return slices.ContainsFunc(ruleRefs(s.RuleRef), func(ref string) bool { return !cited[ref] })
	})
}

// unrequestedOutputs 找出为丰富分析另做、却标成规则实现的结果：规则只要求按区域汇总收入，又多出一份按产品线汇总，
// 附带规则没有提到的指标，或完全没有标注规则。它们的数字可用于撰写，但不随单元交付，否则下游会拿到作者没有要求的表。
//
// 只在能够确定时判断：同一数据集上已有另一份结果，落实的规则不少于它，且用到的维度与指标在规则和设计思路中都写明；
// 而这一份用到了没有写明的维度或指标，也没有被其他结果使用。作者用简称时两份都对不上，保持原样。返回值为编号 → 保留的结果。
func unrequestedOutputs(items []processedDatasetSummary, texts string) map[string]string {
	intermediate := intermediateIDs(items)
	type output struct {
		item      processedDatasetSummary
		refs      []string
		unwritten int
	}
	var outputs []output
	for _, p := range items {
		if p.SupersededBy != "" || intermediate[p.ID] || p.Partial {
			continue
		}
		o := output{item: p}
		grouped := false
		for _, s := range p.Steps {
			o.refs = append(o.refs, ruleRefs(s.RuleRef)...)
			var names []string
			switch {
			case s.Op == "aggregate":
				grouped = true
				names = stringList(s.Detail["groupBy"])
			case s.Op == "derive" && grouped && s.Detail["cases"] == nil:
				// 汇总后另算的指标（如毛利额）同样须有依据；取整与改名不是新指标。
				expr, _ := s.Detail["expr"].(string)
				if field, _ := s.Detail["field"].(string); roundedField(expr) == "" {
					names = []string{measureName(engine.Column{Field: field})}
				}
			}
			for _, m := range stepObjects(s.Detail["metrics"]) {
				for _, key := range []string{"field", "denominator"} {
					if name, _ := m[key].(string); name != "" {
						names = append(names, name)
					}
				}
			}
			for _, name := range names {
				if !strings.Contains(texts, name) {
					o.unwritten++
				}
			}
		}
		if grouped {
			outputs = append(outputs, o)
		}
	}
	extra := map[string]string{}
	for _, p := range outputs {
		if p.unwritten == 0 || slices.ContainsFunc(items, func(q processedDatasetSummary) bool {
			return q.SupersededBy == "" && q.ID != p.item.ID && slices.Contains(q.upstream(), p.item.ID)
		}) {
			continue
		}
		for _, q := range outputs {
			if q.unwritten == 0 && len(q.refs) > 0 && q.item.Source == p.item.Source && !slices.ContainsFunc(p.refs, func(ref string) bool { return !slices.Contains(q.refs, ref) }) {
				extra[p.item.ID] = q.item.ID
				break
			}
		}
	}
	return extra
}

// limitPrefixes 识别同一输入的相同汇总前缀，以及受同一排序和截取规则约束的全量辅助表。
// 独立规则、不同排序依据与部分结果均保留，不按数据集名称推断用途。
func limitPrefixes(items []processedDatasetSummary) map[string]string {
	replacements := map[string]string{}
	for _, final := range items {
		if final.SupersededBy == "" && !final.Partial {
			for _, full := range items {
				if full.ID != final.ID && full.SupersededBy == "" && !full.Partial && full.Input == final.Input && full.Source == final.Source && selectedFrom(full, final) {
					replacements[full.ID] = final.ID
				}
			}
		}
		if final.SupersededBy != "" || final.Partial || !final.implementsRule(func(op string) bool { return op == "limit" }) {
			continue
		}
		for _, original := range items {
			n := len(original.Steps)
			if original.ID == final.ID || original.SupersededBy != "" || original.Partial || original.Input == "" ||
				original.Input != final.Input || original.Source != final.Source || n == 0 || n >= len(final.Steps) {
				continue
			}
			if sameLimitedRanking(original.Steps, final.Steps) {
				replacements[original.ID] = final.ID
				continue
			}
			if original.Steps[n-1].Op != "aggregate" {
				continue
			}
			if !slices.EqualFunc(original.Steps, final.Steps[:n], func(a, b processedStepLog) bool {
				return a.Op == b.Op && a.RuleRef == b.RuleRef && a.InputRows == b.InputRows && a.OutputRows == b.OutputRows &&
					slices.Contains([]string{"aggregate", "select", "filter"}, a.Op) && reflect.DeepEqual(a.Detail, b.Detail)
			}) || slices.ContainsFunc(final.Steps[n:], func(s processedStepLog) bool {
				return s.Op != "sort" && s.Op != "limit" && s.Op != "select"
			}) {
				continue
			}
			replacements[original.ID] = final.ID
		}
	}
	return replacements
}

// intermediateIDs 返回中间结果的编号，预览、发布、图表与对外数据共用。
//
// 被另一个落实规则的结果集使用的是中间结果。规则要求的结果即使又被取去计算辅助数字，仍是最终输出：
// 否则下游拿到的图表与数据会缺少规则真正要求的内容。自身不落实规则的结果集，只要仍被使用就是中间结果。
// 按规则排好顺序的结果集供人阅读，即使又被另一条规则引用（如再拆解未达标的对象）也是最终输出；
// 使用它的结果集只是重新排列或取字段时除外，那是同一份结果的整理。
func intermediateIDs(items []processedDatasetSummary) map[string]bool {
	// 有加工设计时以设计列出的输出为准，不从步骤推断。
	if slices.ContainsFunc(items, func(p processedDatasetSummary) bool { return p.Role != "" }) {
		out := map[string]bool{}
		for _, p := range items {
			if p.SupersededBy == "" && p.Role == roleIntermediate {
				out[p.ID] = true
			}
		}
		return out
	}
	// rules 落实了规则；outputs 还按规则产出了内容（汇总、计算、排序、取字段）。只按规则筛选的明细是后续统计的
	// 取数范围，被使用后仍按中间结果处理。
	known, rules, outputs, ranked := map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, p := range items {
		known[p.ID] = true
		rules[p.ID] = p.implementsRule(func(string) bool { return true })
		outputs[p.ID] = p.implementsRule(func(op string) bool { return op != "filter" })
		ranked[p.ID] = p.implementsRule(func(op string) bool { return op == "sort" })
	}
	out := map[string]bool{}
	// 旧链路可能同时保存了独立执行的全量前缀，重放也要应用与新编排相同的输出范围。
	for id := range limitPrefixes(items) {
		out[id] = true
	}
	for _, p := range items {
		if p.SupersededBy != "" {
			continue
		}
		for _, id := range p.upstream() {
			if known[id] && id != p.ID && (rules[p.ID] && !(ranked[id] && p.computes()) || !outputs[id]) {
				out[id] = true
			}
		}
	}
	return out
}
