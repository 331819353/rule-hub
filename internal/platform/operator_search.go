package platform

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"unicode"

	"rulehub/internal/engine"
)

// 算子检索：编排智能体按业务说法查找已发布的自订算子与组合算子。关键词按词与汉字二元组匹配，
// 配置了向量模型时再叠加语义相似度；没有配置或调用失败时只用关键词，结果仍然可用。

const (
	// operatorInlineLimit 以内的算子全部随上下文给出，不需要检索；更多时只附与规则相关的几个，其余按需检索。
	operatorInlineLimit = 20
	// operatorSuggestLimit 与 operatorSearchLimit 是随上下文附带与一次检索返回的最多个数。
	operatorSuggestLimit = 10
	operatorSearchLimit  = 8
	// operatorMinScore 以下视为无关；operatorNearScore 以上视为可能已能满足需求，开发新算子前须先核对。
	operatorMinScore  = 0.12
	operatorNearScore = 0.55
)

// operatorMatch 是一条检索结果。
type operatorMatch struct {
	definition engine.CustomOperator
	score      float64
}

// textGrams 把文字拆成检索单位：字母数字按词，汉字按相邻两字（单字独立成项）。
func textGrams(text string) map[string]bool {
	out := map[string]bool{}
	var word, han []rune
	flush := func() {
		if len(word) > 0 {
			out[string(word)] = true
		}
		if len(han) == 1 {
			out[string(han)] = true
		}
		for i := 0; i+1 < len(han); i++ {
			out[string(han[i:i+2])] = true
		}
		word, han = nil, nil
	}
	for _, r := range strings.ToLower(text) {
		switch {
		case unicode.Is(unicode.Han, r):
			if len(word) > 0 {
				flush()
			}
			han = append(han, r)
		case unicode.IsLetter(r) || unicode.IsNumber(r):
			if len(han) > 0 {
				flush()
			}
			word = append(word, r)
		default:
			flush()
		}
	}
	flush()
	return out
}

// operatorText 汇总用于检索的文字：名称与描述说明用途，其余部分补充参数与输出。
func operatorText(d engine.CustomOperator) (title, rest string) {
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s %s", d.Code, categoryName(d.Category), d.Output)
	for _, p := range d.Parameters {
		fmt.Fprintf(&b, " %s %s", p.Name, p.Description)
	}
	return d.Name + " " + d.Description, b.String()
}

// keywordScores 计算各算子与查询的关键词相关度（0 至 1）。越少算子含有的词权重越高；查询较长时，
// 改看算子自身的说明有多少被查询覆盖，避免长句稀释真正相关的部分。
func keywordScores(list []engine.CustomOperator, query string) []float64 {
	wanted := textGrams(query)
	titles, rests := make([]map[string]bool, len(list)), make([]map[string]bool, len(list))
	frequency := map[string]int{}
	for i, d := range list {
		title, rest := operatorText(d)
		titles[i], rests[i] = textGrams(title), textGrams(rest)
		seen := map[string]bool{}
		for _, grams := range []map[string]bool{titles[i], rests[i]} {
			for g := range grams {
				if !seen[g] {
					seen[g] = true
					frequency[g]++
				}
			}
		}
	}
	weight := func(g string) float64 { return math.Log(1 + float64(len(list)+1)/float64(1+frequency[g])) }
	out := make([]float64, len(list))
	for i := range list {
		total, hit := 0.0, 0.0
		for g := range wanted {
			w := weight(g)
			total += w
			if titles[i][g] {
				hit += w
			} else if rests[i][g] {
				hit += 0.6 * w
			}
		}
		own, covered := 0.0, 0.0
		for g := range titles[i] {
			w := weight(g)
			own += w
			if wanted[g] {
				covered += w
			}
		}
		if total > 0 && own > 0 {
			out[i] = max(hit/total, 0.9*covered/own)
		}
	}
	return out
}

// rankOperators 按相关度排列算子；category 为空表示不限，可填类别键或中文名。semantic 提供语义相似度，可为空。
func rankOperators(list []engine.CustomOperator, query, category string, semantic func([]engine.CustomOperator, string) map[string]float64, limit int) []operatorMatch {
	category = strings.TrimSpace(category)
	for _, c := range operatorCategories {
		if category == c.Name {
			category = c.Key
		}
	}
	list = slices.DeleteFunc(slices.Clone(list), func(d engine.CustomOperator) bool { return category != "" && d.Category != category })
	if strings.TrimSpace(query) == "" || len(list) == 0 {
		return nil
	}
	scores := keywordScores(list, query)
	if semantic != nil {
		if vectors := semantic(list, query); len(vectors) > 0 {
			for i, d := range list {
				// 换算到 0 至 1 后与关键词各占一半；用词完全不同但语义相符时，仅凭语义也能排到前面。
				similarity := min(1, max(0, (vectors[d.Code]-operatorSimilarityFloor)/(operatorSimilarityFull-operatorSimilarityFloor)))
				scores[i] = max(0.5*scores[i]+0.5*similarity, 0.9*similarity)
			}
		}
	}
	var out []operatorMatch
	for i, d := range list {
		if scores[i] >= operatorMinScore {
			out = append(out, operatorMatch{d, math.Round(scores[i]*100) / 100})
		}
	}
	slices.SortStableFunc(out, func(a, b operatorMatch) int {
		if a.score != b.score {
			if a.score > b.score {
				return -1
			}
			return 1
		}
		return strings.Compare(a.definition.Code, b.definition.Code)
	})
	return out[:min(limit, len(out))]
}

// matchCards 把检索结果整理为算子说明，附相关度。
func matchCards(matches []operatorMatch) []body {
	out := make([]body, 0, len(matches))
	for _, m := range matches {
		card := scriptCard(m.definition)
		card["relevance"] = m.score
		out = append(out, card)
	}
	return out
}

// searchOperatorTool 是编排时的算子检索工具。
func searchOperatorTool() mcpToolDefinition {
	categories := make([]string, 0, len(operatorCategories))
	for _, c := range operatorCategories {
		categories = append(categories, c.Key)
	}
	return mcpToolDefinition{
		Name:        "search_operators",
		Description: "按业务说法检索已发布的自订算子与组合算子，返回最相关的几个及其用法（step 可直接用于 process_dataset）。query 描述要做的处理与输出，不要只写字段名；换一种说法可以再查。",
		InputSchema: body{"type": "object", "properties": body{
			"query":    body{"type": "string", "description": "要做的处理，例如「按金额累计占比划分 ABC 等级」"},
			"category": body{"type": "string", "enum": categories, "description": "可选：只查一个用途类别"},
		}, "required": []string{"query"}},
	}
}

// searchOperators 处理 search_operators。没有结果时说明下一步怎么做。
func (h *ruleConfigMCPHandler) searchOperators(raw json.RawMessage) mcpToolResult {
	var args struct{ Query, Category string }
	if json.Unmarshal(raw, &args) != nil || strings.TrimSpace(args.Query) == "" {
		return mcpToolError(body{"error": "请在 query 中描述要做的处理"})
	}
	matches := rankOperators(h.job.scripts.all(), truncateRunes(args.Query, 500), args.Category, h.job.semantic, operatorSearchLimit)
	out := body{"operators": matchCards(matches)}
	if len(matches) == 0 {
		out["notice"] = "没有找到相关的算子。能用内置步骤表达就直接编排"
		if h.job.develop != nil {
			out["notice"] = "没有找到相关的算子。能用内置步骤表达就直接编排；确实无法表达时用 request_operator 提交需求。"
		}
	}
	return mcpToolOK(out)
}

// operatorQueries 列出用来检索算子的文字：每条数据加工规则与指标需求各一条。
func (job *unitAnalysisJob) operatorQueries() []string {
	var queries []string
	if opt := job.optimization; opt != nil {
		for _, card := range slices.Concat(opt.LogicCards, opt.StyleCards) {
			if !card.Rendered() {
				queries = append(queries, truncateRunes(card.Title+" "+card.Instruction, 500))
			}
		}
		for _, m := range opt.Metrics {
			queries = append(queries, truncateRunes(m.Name+" "+m.Instruction, 500))
		}
	}
	return queries
}

// suggestedOperators 决定随上下文给出哪些算子：数量不多时全部给出，否则按各条规则与指标检索后合并。
func (h *ruleConfigMCPHandler) suggestedOperators() (cards []body, total int) {
	list := h.job.scripts.all()
	if len(list) <= operatorInlineLimit {
		for _, d := range list {
			cards = append(cards, scriptCard(d))
		}
		return cards, len(list)
	}
	queries := h.job.operatorQueries()
	best := map[string]operatorMatch{}
	for _, matches := range parallelRank(list, queries, h.job.semantic, 3) {
		for _, m := range matches {
			if m.score > best[m.definition.Code].score {
				best[m.definition.Code] = m
			}
		}
	}
	matches := make([]operatorMatch, 0, len(best))
	for _, m := range best {
		matches = append(matches, m)
	}
	slices.SortFunc(matches, func(a, b operatorMatch) int {
		if a.score != b.score {
			if a.score > b.score {
				return -1
			}
			return 1
		}
		return strings.Compare(a.definition.Code, b.definition.Code)
	})
	return matchCards(matches[:min(operatorSuggestLimit, len(matches))]), len(list)
}
