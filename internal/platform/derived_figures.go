package platform

import (
	"fmt"
	"math/big"
	"regexp"
	"slices"
	"strings"

	"rulehub/internal/engine"
)

// 结论里「空调、冰箱合计占 67.38%」「比整体低 1.14 个百分点」「区域均值 1,135.58 万元」这类数字不在表中，却能由表中的行
// 唯一算出。过去它们一律算作没有出处，整份结论退回重写；即使补调 compute，也只证明有人算过，不证明算的是句中的对象。
// 这里按句子点名的对象、指标与运算用语逐一验算：只认与文字含义相符的组合，对不上的仍按没有出处处理。

const (
	derivedMaxRows  = 24
	derivedMaxNamed = 5 // 点名对象过多时组合数大，偶然相等的可能随之上升，不再验算
)

var (
	derivedSumWords  = regexp.MustCompile(`合计|合共|总计|共计|之和|累计|加起来|两者|二者|三者|占|贡献|各自`)
	derivedMeanWords = regexp.MustCompile(`平均|均值`)
	derivedGapWords  = regexp.MustCompile(`差|高出|低于|高于|多出|少于|多于|领先|落后|高|低|多|少`)
	derivedRateWords = regexp.MustCompile(`倍|高|低|多|少|增|降`)
	derivedOverall   = regexp.MustCompile(`整体|总体|全国|全部|平均水平|大盘`)
)

// derivedTable 是一份可用于验算的完整结果：名称列、数值列与整体值。
type derivedTable struct {
	in       conclusionDatasetInput
	labels   []string
	measures []engine.Column
}

// derivedTables 选出行数不多、数据完整的结果。行太多时点名与取值都容易偶然重合。
func derivedTables(inputs []conclusionDatasetInput) []derivedTable {
	var out []derivedTable
	for _, in := range inputs {
		if in.Partial || len(in.Rows) < 2 || len(in.Rows) > derivedMaxRows || in.total > len(in.Rows) {
			continue
		}
		t := derivedTable{in: in}
		for _, c := range in.Columns {
			switch {
			case measureColumn(in, c) && !identifier(c):
				t.measures = append(t.measures, c)
			case c.Type == "string" || c.Type == "text":
				t.labels = append(t.labels, c.Field)
			}
		}
		if len(t.labels) > 0 && len(t.measures) > 0 {
			out = append(out, t)
		}
	}
	return out
}

// value 取出一个单元格的数值。
func (t derivedTable) value(row int, c engine.Column) (*big.Rat, bool) {
	return parseMCPRat(t.in.Rows[row][c.Field])
}

// named 返回文字点名的行：单一名称列时为被提到的各行；多个名称列时须全部名称都出现。
// groups 是按某个名称值归并的多行，如「华东两个组合」。
func (t derivedTable) named(text string) (rows []int, groups [][]int) {
	for i, r := range t.in.Rows {
		hit := true
		for _, f := range t.labels {
			name := strings.TrimSpace(categoryText(r[f]))
			hit = hit && len([]rune(name)) >= 2 && strings.Contains(text, name)
		}
		if hit {
			rows = append(rows, i)
		}
	}
	if len(t.labels) < 2 {
		return rows, nil
	}
	for _, f := range t.labels {
		byName := map[string][]int{}
		for i, r := range t.in.Rows {
			byName[strings.TrimSpace(categoryText(r[f]))] = append(byName[strings.TrimSpace(categoryText(r[f]))], i)
		}
		for name, members := range byName {
			if len(members) > 1 && len([]rune(name)) >= 2 && strings.Contains(text, name) {
				groups = append(groups, members)
			}
		}
	}
	return rows, groups
}

// subsets 列出至少两行的组合。点名的行不多时才展开。
func subsets(rows []int) [][]int {
	if len(rows) < 2 || len(rows) > derivedMaxNamed {
		return nil
	}
	var out [][]int
	for mask := 1; mask < 1<<len(rows); mask++ {
		var pick []int
		for i, r := range rows {
			if mask&(1<<i) != 0 {
				pick = append(pick, r)
			}
		}
		if len(pick) > 1 {
			out = append(out, pick)
		}
	}
	return out
}

// prove 在一份结果上验算一个数字，返回依据说明；不能证明时返回空串。
func (t derivedTable) prove(sentence string, n displayedNumber) string {
	measures := t.measures
	// 句中写明指标时只核对这些指标，防止用另一列的巧合值作证。
	if mentioned := slices.DeleteFunc(slices.Clone(measures), func(c engine.Column) bool { return !strings.Contains(sentence, measureName(c)) }); len(mentioned) > 0 {
		measures = mentioned
	}
	rows, groups := t.named(sentence)
	object := func(i int) string {
		var parts []string
		for _, f := range t.labels {
			parts = append(parts, categoryText(t.in.Rows[i][f]))
		}
		return strings.Join(parts, "·")
	}
	hundred := big.NewRat(100, 1)
	shown := func(v *big.Rat) bool { f, _ := v.Float64(); return displays(n, f) }
	for _, c := range measures {
		name, whole, additive := measureName(c), t.in.overall[c.Field], additiveColumn(c.Field, c)
		total, count := new(big.Rat), int64(0)
		for i := range t.in.Rows {
			if v, ok := t.value(i, c); ok {
				total.Add(total, v)
				count++
			}
		}
		if count != int64(len(t.in.Rows)) {
			continue // 有空值时合计与均值都不可靠
		}
		if additive && derivedSumWords.MatchString(sentence) {
			for _, pick := range append(subsets(rows), groups...) {
				sum, names := new(big.Rat), []string{}
				for _, i := range pick {
					v, _ := t.value(i, c)
					sum.Add(sum, v)
					names = append(names, object(i))
				}
				label := strings.Join(names, "、") + " 的" + name
				if !n.percent && shown(sum) {
					return label + "合计"
				}
				if n.percent && total.Sign() > 0 && shown(new(big.Rat).Mul(new(big.Rat).Quo(sum, total), hundred)) {
					return label + "合计占比"
				}
			}
		}
		if derivedMeanWords.MatchString(sentence) && additive && shown(new(big.Rat).Quo(total, big.NewRat(count, 1))) {
			return fmt.Sprintf("%d 个对象的%s平均", count, name)
		}
		if len(rows) > derivedMaxNamed {
			continue
		}
		for _, i := range rows {
			a, _ := t.value(i, c)
			if whole != nil && derivedOverall.MatchString(sentence) && derivedGapWords.MatchString(sentence) && shown(new(big.Rat).Sub(a, whole)) {
				return object(i) + " 的" + name + "与整体之差"
			}
			for _, j := range rows {
				b, _ := t.value(j, c)
				if i == j {
					continue
				}
				gap := new(big.Rat).Sub(a, b)
				if !n.percent && derivedGapWords.MatchString(sentence) && shown(gap) {
					return object(i) + " 与 " + object(j) + " 的" + name + "之差"
				}
				if b.Sign() <= 0 || !derivedRateWords.MatchString(sentence) {
					continue
				}
				if strings.Contains(sentence, n.text+"倍") || strings.Contains(sentence, n.text+" 倍") {
					if shown(new(big.Rat).Quo(a, b)) {
						return object(i) + " 相当于 " + object(j) + " 的" + name + "倍数"
					}
				} else if n.percent && additive && shown(new(big.Rat).Mul(new(big.Rat).Quo(gap, b), hundred)) {
					return object(i) + " 相对 " + object(j) + " 的" + name + "差幅"
				}
			}
		}
	}
	return ""
}

// figureProver 返回验算函数，供数字核对在台账中找不到出处时使用。先看所在句子，指代（两者、其）落在前文时再看整段。
func figureProver(inputs []conclusionDatasetInput) func(text string, n displayedNumber) string {
	tables := derivedTables(inputs)
	if len(tables) == 0 {
		return nil
	}
	return func(text string, n displayedNumber) string {
		runes := []rune(text)
		from, to := n.start, n.end
		for from > 0 && !strings.ContainsRune("。！？；\n", runes[from-1]) {
			from--
		}
		for to < len(runes) && !strings.ContainsRune("。！？；\n", runes[to]) {
			to++
		}
		for _, scope := range []string{string(runes[from:to]), string(runes[:to])} {
			for _, t := range tables {
				if reason := t.prove(scope, n); reason != "" {
					return "按" + t.in.Name + "验算：" + reason
				}
			}
		}
		return ""
	}
}
