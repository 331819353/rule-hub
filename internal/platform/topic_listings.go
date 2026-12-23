package platform

import (
	"context"
	"fmt"
	"log/slog"
	"math/big"
	"regexp"
	"slices"
	"strings"

	"rulehub/internal/engine"
)

// 设计思路点名要列出的明细同时属于数据与结论。计划只把它记在数据中时，结论是否附表由智能体临场决定，
// 预览与正式请求会不一致。这里由计划推出这些明细板块：撰写前写入板块安排，撰写后仍缺少时由平台按加工结果补上。
// 只依赖已有字段，因此对之前冻结的计划同样有效。

var (
	// listingRequest 匹配要求逐项列出的说法。
	listingRequest = regexp.MustCompile(`列出|列明|罗列|明细|清单|一览|逐行|逐条`)
	// listingElsewhere 表示明细只要求放在数据或图形中。
	listingElsewhere = regexp.MustCompile(`数据(?:集|集合|接口|页|部分|中|里)|接口|图`)
	// listingLimited 表示作者限定了结论的篇幅或内容，不能再增加板块。
	listingLimited = regexp.MustCompile(`(?:只|仅)(?:需|要|写|用|给|输出|保留|展示)`)
	// listingLead 是要求开头的用语，去掉后作为板块标题。
	listingLead = regexp.MustCompile(`^(?:并且|并|还|另外|最后|同时|再)*(?:需要|需|要|请)*(?:逐行|逐条)?(?:列出|列明|罗列|展示|给出|提供|附上)`)
)

// plannedListing 是结论中应有的一张明细表，对应计划点名的一份数据。
type plannedListing struct {
	plannedSection
	dataset plannedData
}

// listings 返回设计思路点名要列出、而计划没有安排板块的明细。限定了标题、数量或篇幅时以限定为准，返回空。
func (p *outputPlan) listings(design string) []plannedListing {
	if p == nil || strings.TrimSpace(design) == "" {
		return nil
	}
	text := simplify(design)
	if rule := designRuleOf(design); len(rule.Titles) > 0 || rule.Count > 0 || listingLimited.MatchString(text) {
		return nil
	}
	var out []plannedListing
	for _, item := range p.Data {
		basis := simplify(item.Basis)
		if !quotes(design, item.Basis) || !listingRequest.MatchString(basis) || slices.ContainsFunc(p.Sections, func(s plannedSection) bool { return overlaps(s.Basis, item.Basis) }) {
			continue
		}
		// 看整句是否写明放在别处或不需要，摘录可能只取了后半句。
		if slices.ContainsFunc(designSentence.Split(text, -1), func(sentence string) bool {
			at := strings.Index(sentence, basis)
			return listingElsewhere.MatchString(sentence) && quotes(sentence, basis) || at >= 0 && deniedPhrase.MatchString(sentence[:at])
		}) {
			continue
		}
		heading := strings.TrimSpace(listingLead.ReplaceAllString(strings.TrimSpace(basis), ""))
		if n := len([]rune(heading)); n < 2 || n > 16 || isLayoutHeading(heading) || slices.ContainsFunc(out, func(l plannedListing) bool { return l.Heading == heading }) {
			heading = item.Dataset
		}
		out = append(out, plannedListing{plannedSection{Heading: heading, Focus: "用表格逐行列出「" + item.Dataset + "」中的全部对象与指标", Units: []string{item.Section}, Basis: item.Basis}, item})
	}
	return out
}

// restoreListings 补上结论中缺少的明细表。放在撰写与复核之后执行，数字直接取自加工结果。
func (report *topicConclusionReport) restoreListings(ctx context.Context, plan *outputPlan, design string, units []topicUnitConclusion) {
	for _, item := range plan.listings(design) {
		at := slices.IndexFunc(units, func(u topicUnitConclusion) bool {
			return u.SectionCode == item.dataset.Section && u.material != nil && u.Report != nil
		})
		if at < 0 || len(report.Sections) >= topicMaxSections {
			continue
		}
		inputs, _ := namedInputs(units[at].material.inputs, nil)
		found := slices.IndexFunc(inputs, func(in conclusionDatasetInput) bool { return in.Name == item.dataset.Dataset })
		if found < 0 || len(inputs[found].Rows) == 0 || report.lists(inputs[found]) {
			continue
		}
		report.Sections = append(report.Sections, listingSection(item.Heading, inputs[found]))
		report.addEvidence(units[at])
		slog.InfoContext(ctx, "topic listing added from processed data", "rows", len(inputs[found].Rows))
	}
}

// lists 判断结论中是否已有一张表列出了这份数据的全部对象（最多比较一张表能容纳的行数）。
func (report *topicConclusionReport) lists(in conclusionDatasetInput) bool {
	key := slices.IndexFunc(in.Columns, func(c engine.Column) bool { return !identifier(c) && !measureColumn(in, c) })
	rows := in.Rows[:min(len(in.Rows), topicMaxRows)]
	return slices.ContainsFunc(report.Sections, func(b topicConclusionBlock) bool {
		if b.Layout != "table" || len(b.Rows) < len(rows) {
			return false
		}
		if key < 0 {
			return true
		}
		cells := map[string]bool{}
		for _, row := range b.Rows {
			for _, cell := range row {
				cells[designKey(cell)] = true
			}
		}
		return !slices.ContainsFunc(rows, func(row body) bool {
			return !cells[designKey(escapeInlineHTMLText(listedText(row[in.Columns[key].Field])))]
		})
	})
}

// listingSection 把一份加工结果排成表格，单位写在表头。行数超过上限时在标题注明完整行数。
func listingSection(heading string, in conclusionDatasetInput) topicConclusionBlock {
	total := max(in.total, len(in.Rows))
	rows := in.Rows[:min(len(in.Rows), topicMaxRows)]
	if total > len(rows) {
		heading = fmt.Sprintf("%s（共 %d 条，展示前 %d 条）", heading, total, len(rows))
	}
	block := topicConclusionBlock{Heading: escapeInlineHTMLText(heading), Layout: "table", Rows: make([][]string, len(rows)), markup: markupAll}
	for _, c := range in.Columns {
		title := c.Label
		if c.Unit != "" {
			title += "（" + c.Unit + "）"
		}
		block.Columns = append(block.Columns, escapeInlineHTMLText(title))
		numeric := measureColumn(in, c) && !identifier(c)
		// 同一列小数位数一致：金额两位，其余按实际位数，最多两位。
		decimals := 0
		if numeric && moneyMagnitude(c.Unit) > 0 {
			decimals = 2
		} else if numeric {
			for _, row := range rows {
				if v, ok := parseMCPRat(row[c.Field]); ok {
					for decimals < 2 && !new(big.Rat).Mul(v, big.NewRat([]int64{1, 10}[decimals], 1)).IsInt() {
						decimals++
					}
				}
			}
		}
		for i, row := range rows {
			text := listedText(row[c.Field])
			if v, ok := parseMCPRat(row[c.Field]); ok && numeric {
				text = briefNumber(v, decimals)
			}
			block.Rows[i] = append(block.Rows[i], escapeInlineHTMLText(text))
		}
	}
	return block
}

// listedText 返回单元格的原文，空值显示为短横线。
func listedText(value any) string {
	if isMCPNull(value) {
		return "—"
	}
	return fmt.Sprint(transportScalar(value))
}
