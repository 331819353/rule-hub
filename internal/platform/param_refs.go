package platform

import (
	"encoding/json"
	"fmt"
	"strings"

	"rulehub/internal/engine"
)

// resolveParamRefs makes every {param:…} reference in the polished
// assertions and statements name a declared request parameter. The polisher
// sometimes writes a parameter's display name ({param:分析月份}) instead of
// its code ({param:month}); those are rewritten to the code. A reference to
// a parameter the unit does not declare ({param:上月}, {param:分析月份-1})
// can never be resolved at run time: checked anyway, it fails on every row
// and blocks the analysis, so the assertion or statement is dropped and a
// validation note tells the user why. It returns how many were dropped.
func resolveParamRefs(result *engine.RuleOptimization, params []body) int {
	codes := map[string]string{} // code or display name -> code
	for _, p := range params {
		code, _ := p["code"].(string)
		if code = strings.TrimSpace(code); code == "" {
			continue
		}
		codes[code] = code
		if name, _ := p["name"].(string); strings.TrimSpace(name) != "" {
			if _, taken := codes[strings.TrimSpace(name)]; !taken {
				codes[strings.TrimSpace(name)] = code
			}
		}
	}
	dropped, unknown := 0, map[string]bool{}
	var unknownOrder []string
	// rewrite maps every reference in v to its code; ok is false when one
	// names no declared parameter. v is round-tripped through JSON, so every
	// text field (conditions, when, values, object locators) is covered.
	rewrite := func(v any) bool {
		raw, err := json.Marshal(v)
		if err != nil {
			return false
		}
		ok := true
		out := paramRefPattern.ReplaceAllStringFunc(string(raw), func(ref string) string {
			name := strings.TrimSpace(paramRefPattern.FindStringSubmatch(ref)[1])
			code, found := codes[name]
			if !found {
				// {param:code.part} picks a part of the parameter value or
				// shifts it (unit_parameters.go); the part is kept as written
				// and must be one the platform knows.
				if base, part, ok := strings.Cut(name, "."); ok && paramParts[normalizeParamPart(part)] {
					if c, ok := codes[strings.TrimSpace(base)]; ok {
						return "{param:" + c + "." + part + "}"
					}
				}
			}
			if !found {
				ok = false
				if !unknown[name] {
					unknown[name] = true
					unknownOrder = append(unknownOrder, name)
				}
				return ref
			}
			return "{param:" + code + "}"
		})
		if ok && out != string(raw) {
			ok = json.Unmarshal([]byte(out), v) == nil
		}
		return ok
	}
	// titles 与 sources 是核对项被去除的规则标题与来源草稿，用于提示作者。
	var titles, sources []string
	for i := range result.LogicCards {
		card := &result.LogicCards[i]
		before := dropped
		kept := card.Assertions[:0]
		for _, a := range card.Assertions {
			if rewrite(&a) {
				kept = append(kept, a)
			} else {
				dropped++
			}
		}
		card.Assertions = kept
		keptStatements := card.Statements[:0]
		for _, st := range card.Statements {
			if rewrite(&st) {
				keptStatements = append(keptStatements, st)
			} else {
				dropped++
			}
		}
		card.Statements = keptStatements
		if dropped > before {
			titles = append(titles, card.Title)
			sources = append(sources, card.SourceRuleIDs...)
		}
	}
	if dropped > 0 {
		declared := "本规则配置未声明任何参数"
		if len(params) > 0 {
			var list []string
			for _, p := range params {
				code, _ := p["code"].(string)
				name, _ := p["name"].(string)
				list = append(list, fmt.Sprintf("%s（%s）", name, code))
			}
			declared = "已声明的参数为 " + strings.Join(list, "、")
		}
		result.AddAdvice(engine.RuleAdvice{
			Level: engine.AdviceRecommended, Target: engine.AdviceParameters, SourceRuleIDs: sources,
			Title: clipBytes("绑定参数 "+strings.Join(unknownOrder, "、"), 400),
			Issue: clipBytes(fmt.Sprintf("规则「%s」的 %d 条核对项引用了未声明的参数 %s，运行时无法取值，已去除；%s。",
				strings.Join(titles, "」「"), dropped, strings.Join(unknownOrder, "、"), declared), 600),
			Action: "规则需要随参数变化时，请在分析单元中绑定相应参数后重新润色；不需要时，把草稿中的参数改写为固定取值。",
		})
	}
	return dropped
}
