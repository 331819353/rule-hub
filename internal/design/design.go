// Package design 定义加工设计：一个分析单元在加工数据之前，先写明输入源、加工步骤、输出，以及每份输出用在哪些
// 图形与结论中。加工、图形与撰写都以它为准，它随预览与算子链路一起保存。
//
// 本包只含契约本身与不依赖业务数据的核对；试算、规则核验与执行由调用方完成。
package design

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// 输出的用途。
const (
	UseChart      = "chart"      // 绘制图形卡片
	UseConclusion = "conclusion" // 写入单元结论
)

// Design 是一个分析单元的加工设计。
type Design struct {
	// Unit 是分析单元的名称。
	Unit string `json:"unit"`
	// Inputs 是输入源。字段、唯一键与适用规则都相同的数据集为一类，共用一套步骤。
	Inputs []Input `json:"inputs"`
	// Recipes 是加工步骤，按名称互相引用。
	Recipes []Recipe `json:"recipes"`
	// Outputs 是交付图形与结论使用的结果；没有列出的步骤只是中间结果。
	Outputs []Output `json:"outputs"`
	// Unmet 是设计思路要求、但现有数据无法满足的内容。
	Unmet []Gap `json:"unmet,omitempty"`
	// Waivers 是规则在部分数据集上无需加工的理由。
	Waivers []Waiver `json:"waivers,omitempty"`
}

// Input 是一类输入数据集。
type Input struct {
	ID       string    `json:"id"`
	Datasets []Dataset `json:"datasets"`
	// Grain 是一行数据代表的对象，即唯一键字段；没有唯一键时为空。
	Grain []string `json:"grain,omitempty"`
	Rules []string `json:"rules,omitempty"`
}

// Dataset 是输入中的一个数据集。ID 只在一次编排内有效，Scope 是它在单元配置中的固定标识。
type Dataset struct {
	ID    string `json:"id"`
	Scope string `json:"scope,omitempty"`
	Name  string `json:"name,omitempty"`
}

// Recipe 是一套加工步骤。Input 是上游步骤的名称，为空时从原始数据集开始；Datasets 是适用的类或数据集。
type Recipe struct {
	Name     string                    `json:"name"`
	Input    string                    `json:"input,omitempty"`
	Datasets []string                  `json:"datasets,omitempty"`
	Steps    json.RawMessage           `json:"steps"`
	Vars     map[string]map[string]any `json:"vars,omitempty"`
}

// Output 是一份输出：来自哪套步骤、一行代表什么、包含哪些字段、用在哪里。
type Output struct {
	From string `json:"from"`
	// Grain 是一行代表的对象；只有一行整体结果时为空。
	Grain  []string `json:"grain"`
	Fields []string `json:"fields"`
	UsedBy []Use    `json:"usedBy"`
}

// Use 是输出的一处用途。图形填写 Intent 与可选的 Card，结论填写 Focus。
type Use struct {
	Type string `json:"type"`
	// Intent 是图形要表达的内容，同时作为卡片标题。
	Intent string `json:"intent,omitempty"`
	// Card 是图形类型，省略时由平台按数据选择。
	Card string `json:"card,omitempty"`
	// Focus 是结论要回答的问题。
	Focus string `json:"focus,omitempty"`
	// Basis 是要求这处用途的设计思路原文。
	Basis string `json:"basis,omitempty"`
}

// Gap 是现有数据无法满足的一项要求。
type Gap struct {
	Basis  string `json:"basis"`
	Reason string `json:"reason"`
}

// Waiver 是对规则的豁免，可一次覆盖多个类或数据集。
type Waiver struct {
	RuleRef  string   `json:"ruleRef"`
	Datasets []string `json:"datasets,omitempty"`
	Reason   string   `json:"reason"`
}

// Joined 返回步骤中 join 引用的对象名称，「名称@d1」只取名称。
func (r Recipe) Joined() []string {
	var steps []struct {
		With string `json:"with"`
	}
	_ = json.Unmarshal(r.Steps, &steps)
	var out []string
	for _, step := range steps {
		if name, _, _ := strings.Cut(strings.TrimSpace(step.With), "@"); name != "" {
			out = append(out, name)
		}
	}
	return out
}

// Charts 返回输出的图形用途。
func (o Output) Charts() []Use {
	var out []Use
	for _, use := range o.UsedBy {
		if use.Type == UseChart {
			out = append(out, use)
		}
	}
	return out
}

// Output 返回来自指定步骤的输出，没有时为 nil。
func (d *Design) Output(recipe string) *Output {
	if d == nil {
		return nil
	}
	for i := range d.Outputs {
		if d.Outputs[i].From == recipe {
			return &d.Outputs[i]
		}
	}
	return nil
}

// HasCharts 判断设计是否安排了图形。
func (d *Design) HasCharts() bool {
	return d != nil && slices.ContainsFunc(d.Outputs, func(o Output) bool { return len(o.Charts()) > 0 })
}

// Problems 核对输出与用途是否写全：来源存在且不重复，每份输出都有用途，每套不再被引用的步骤都列为输出。
// cards 是可用的图形类型。字段、粒度与图形是否适合数据须在执行之后核对，不在此处。
func (d *Design) Problems(cards []string) []string {
	var out []string
	fail := func(format string, args ...any) { out = append(out, fmt.Sprintf(format, args...)) }
	if len(d.Outputs) == 0 {
		return []string{"没有列出 outputs：写明哪些步骤的结果交付使用，以及各用在哪些图形或结论中"}
	}
	names, used := map[string]bool{}, map[string]bool{}
	for _, r := range d.Recipes {
		names[r.Name] = true
		used[r.Input] = true
		for _, name := range r.Joined() {
			used[name] = true
		}
	}
	listed := map[string]bool{}
	for _, o := range d.Outputs {
		switch {
		case !names[o.From]:
			fail("输出「%s」没有对应的步骤：from 须写 recipes 中的名称", o.From)
			continue
		case listed[o.From]:
			fail("输出「%s」重复列出，请把各处用途合并到同一项的 usedBy", o.From)
			continue
		}
		listed[o.From] = true
		if len(o.UsedBy) == 0 {
			fail("输出「%s」没有写明用途：在 usedBy 中写它用于哪张图形或结论的哪个问题；没有用途的步骤不要列为输出", o.From)
		}
		for _, use := range o.UsedBy {
			switch {
			case use.Type != UseChart && use.Type != UseConclusion:
				fail("输出「%s」的用途类型 %q 无效，只能是 chart 或 conclusion", o.From, use.Type)
			case use.Type == UseChart && strings.TrimSpace(use.Intent) == "":
				fail("输出「%s」的图形没有写 intent（这张图要表达什么）", o.From)
			case use.Type == UseConclusion && strings.TrimSpace(use.Focus) == "":
				fail("输出「%s」的结论用途没有写 focus（要回答什么问题）", o.From)
			case use.Card != "" && !slices.Contains(cards, use.Card):
				fail("输出「%s」的图形类型 %q 无效，可用：%s", o.From, use.Card, strings.Join(cards, "、"))
			}
		}
	}
	for _, r := range d.Recipes {
		if !used[r.Name] && !listed[r.Name] {
			fail("步骤「%s」既没有被其他步骤使用，也没有列为输出：写明它的用途，或用 remove 删去", r.Name)
		}
	}
	return out
}

// Rebind 把上次的设计改用本次的数据集编号与规则编号，供修改后沿用。datasets 以数据集的固定标识为键，rules 以旧规则编号为键。
// 类会重新划分，因此适用范围与占位内容都展开为数据集。已移除的数据集从范围中去掉；步骤仍引用已移除的数据集或规则时，
// 该步骤及依赖它的步骤一并去掉，由编排者补上。返回的设计不含 Inputs，由调用方按本次的数据填写。
func (d *Design) Rebind(datasets, rules map[string]string) Design {
	members := map[string][]string{} // 旧的类编号或数据集编号 → 本次的数据集编号
	known := map[string]bool{}
	for _, in := range d.Inputs {
		known[in.ID] = true
		for _, ds := range in.Datasets {
			known[ds.ID] = true
			if id := datasets[ds.Scope]; id != "" {
				members[in.ID] = append(members[in.ID], id)
				members[ds.ID] = []string{id}
			}
		}
	}
	scope := func(ids []string) []string {
		var out []string
		for _, id := range ids {
			next := members[id]
			if !known[id] {
				next = []string{id} // 名称等不依赖编号的写法
			}
			for _, id := range next {
				if !slices.Contains(out, id) {
					out = append(out, id)
				}
			}
		}
		return out
	}
	out := Design{Unit: d.Unit, Unmet: slices.Clone(d.Unmet)}
	kept := map[string]bool{}
	recipes := make([]Recipe, 0, len(d.Recipes))
	for _, r := range d.Recipes {
		steps, ok := rebindSteps(r.Steps, members, known, rules)
		next := Recipe{Name: r.Name, Input: r.Input, Steps: steps, Datasets: scope(r.Datasets)}
		if !ok || len(r.Datasets) > 0 && len(next.Datasets) == 0 {
			continue
		}
		// 先放类的内容，再放数据集单独写明的，后者优先。
		for _, whole := range []bool{true, false} {
			for key, vars := range r.Vars {
				if whole != strings.HasPrefix(key, "k") {
					continue
				}
				for _, id := range members[key] {
					if next.Vars == nil {
						next.Vars = map[string]map[string]any{}
					}
					merged := map[string]any{}
					for k, v := range next.Vars[id] {
						merged[k] = v
					}
					for k, v := range vars {
						merged[k] = v
					}
					next.Vars[id] = merged
				}
			}
		}
		kept[r.Name] = true
		recipes = append(recipes, next)
	}
	// 去掉上游已不存在的步骤，直到不再变化。
	original := map[string]bool{}
	for _, r := range d.Recipes {
		original[r.Name] = true
	}
	for changed := true; changed; {
		changed = false
		recipes = slices.DeleteFunc(recipes, func(r Recipe) bool {
			lost := slices.ContainsFunc(append(r.Joined(), r.Input), func(name string) bool { return original[name] && !kept[name] })
			if lost {
				delete(kept, r.Name)
				changed = true
			}
			return lost
		})
	}
	out.Recipes = recipes
	for _, o := range d.Outputs {
		if kept[o.From] {
			out.Outputs = append(out.Outputs, o)
		}
	}
	for _, w := range d.Waivers {
		ref, ids := rules[w.RuleRef], scope(w.Datasets)
		if ref != "" && (len(w.Datasets) == 0 || len(ids) > 0) {
			out.Waivers = append(out.Waivers, Waiver{RuleRef: ref, Datasets: ids, Reason: w.Reason})
		}
	}
	return out
}

// rebindSteps 换掉步骤中的关联对象与规则编号；引用的数据集或规则已不存在时返回假。
func rebindSteps(raw json.RawMessage, members map[string][]string, known map[string]bool, rules map[string]string) (json.RawMessage, bool) {
	steps, err := decodeOrdered(raw)
	if err != nil {
		return nil, false
	}
	list, _ := steps.([]any)
	for _, item := range list {
		step, ok := item.(*object)
		if !ok {
			return nil, false
		}
		if with, _ := step.values["with"].(string); with != "" {
			name, on, fixed := strings.Cut(strings.TrimSpace(with), "@")
			target := name
			if fixed {
				target = on
			}
			if known[target] {
				if len(members[target]) != 1 {
					return nil, false
				}
				target = members[target][0]
				if fixed {
					target = name + "@" + target
				}
				step.values["with"] = target
			}
		}
		if text, _ := step.values["ruleRef"].(string); text != "" {
			refs := strings.FieldsFunc(text, func(r rune) bool { return strings.ContainsRune("、，,;； /+", r) })
			for i, ref := range refs {
				if strings.Contains(ref, "[[") {
					continue
				}
				if rules[ref] == "" {
					return nil, false
				}
				refs[i] = rules[ref]
			}
			step.values["ruleRef"] = strings.Join(refs, "、")
		}
	}
	out, err := json.Marshal(steps)
	return out, err == nil
}
