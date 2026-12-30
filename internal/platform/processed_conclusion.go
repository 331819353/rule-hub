package platform

import (
	"fmt"
	"math/big"
	"slices"
	"strconv"
	"strings"

	"rulehub/internal/design"
	"rulehub/internal/engine"
)

// conclusionDatasetInput holds one authorized dataset's rows and metadata for
// MCP querying and server-side evidence grounding.
type conclusionDatasetInput struct {
	ID               string          `json:"id"`
	Section          string          `json:"sectionCode"`
	Dataset          string          `json:"datasetId"`
	SourceDatasetIDs []string        `json:"sourceDatasetIds,omitempty"`
	Unit             string          `json:"unit"`
	Name             string          `json:"name"`
	Design           string          `json:"design"`
	Columns          []engine.Column `json:"columns,omitempty"`
	Partial          bool            `json:"partial,omitempty"`
	Rows             []body          `json:"rows"`
	// key 是编排前锁定的唯一键；keys 是当前数据可用的唯一键，加工结果由步骤推出（见 dataset_keys.go）。
	key  datasetKey
	keys keyTracker

	// lineage maps each row of a processed dataset (p1) to the 1-based rows of
	// the original authorized dataset lineageSource it was derived from; nil
	// for authorized datasets, whose rows are their own source.
	lineage           [][]int
	lineageSource     string
	lineageSourceName string
	// joinedLineage maps each row to the rows of other source datasets that
	// join steps took fields from; joinedNames names those datasets.
	joinedLineage []map[string][]int
	joinedNames   map[string]string
	// intermediate 表示仍被其他结果集使用的中间结果；total 是只保留了部分行时的完整行数。
	intermediate bool
	total        int
	// output 是加工设计对这份结果的说明（粒度、字段与用途），没有设计时为 nil。
	output *design.Output
	// overall 是各数值列按同一口径重算的整体值，见 overall_values.go。
	overall map[string]*big.Rat
	// selection 说明本数据集只包含入选对象（汇总后筛选或截取），见 relation_claims.go。
	selection string
	// scope 是汇总之前的取数条件（期间、排除的渠道等），见 relation_claims.go。
	scope string
	// paired 是作者在规则中为关联这个数据集选定的对应字段，按作者指定处理，不要求覆盖推断出的唯一键；
	// 同一对应值有多行且取值不同时，关联执行仍会报错（见 duplicateKeyError），不会任取一行。
	paired [][]string
}

// processedCitation points into a specific dataset row (1-based).
type processedCitation struct {
	Dataset string `json:"dataset"`
	Row     int    `json:"row"`
}

// processedReportCandidate accepts presentation and row pointers only. All cited
// values and dataset identities in the public response are attached by the server.
type processedReportCandidate struct {
	Title      string                 `json:"title"`
	Sections   []topicConclusionBlock `json:"sections"`
	References []processedCitation    `json:"references"`
	Tones      map[string]string      `json:"tones,omitempty"`
}

// 单元结论的篇幅上限。数据集较多时常见「每个数据集一条」，上限须容得下；超出时由 conclusionSizeIssue 退回说明，不静默截掉。
const (
	unitMaxSections = 10
	unitMaxItems    = 100
	unitMaxRows     = 200
)

// conclusionSizeIssue 说明哪个板块超出篇幅上限，未超出时返回空串。
func conclusionSizeIssue(sections []topicConclusionBlock) string {
	if whole, _ := wholeSections(sections); len(whole) > unitMaxSections {
		return fmt.Sprintf("共有 %d 个板块，最多 %d 个，超出的板块不会显示。请合并相近的板块后重新提交", len(whole), unitMaxSections)
	}
	for i, b := range sections {
		if b.Layout == "table" && len(b.Rows) > unitMaxRows {
			return fmt.Sprintf("%s的表格有 %d 行，最多 %d 行，超出的行不会显示。请只列重点对象并注明总数后重新提交", sectionName(b.Heading, b.position(i)), len(b.Rows), unitMaxRows)
		}
		if b.Layout != "table" && len(b.Items) > unitMaxItems {
			return fmt.Sprintf("%s有 %d 条，最多 %d 条，超出的内容不会显示。请合并后重新提交", sectionName(b.Heading, b.position(i)), len(b.Items), unitMaxItems)
		}
	}
	return ""
}

// finish 整理提交的结论：净化文字、对齐表格并核对证据引用。篇幅超限的部分在这里截去，调用方须先用 conclusionSizeIssue 检查。
func (w processedReportCandidate) finish(inputs []conclusionDatasetInput) (*topicConclusionReport, error) {
	title := sanitizeAndClipConclusionText(w.Title, 400)
	if !slices.ContainsFunc(inputs, func(d conclusionDatasetInput) bool { return len(d.Rows) > 0 }) {
		return nil, nil
	}
	if strings.TrimSpace(stripConclusionInlineHTML(title)) != "" && len(w.Sections) == 0 && len(w.References) == 0 {
		return nil, emptyReport()
	}
	if strings.TrimSpace(stripConclusionInlineHTML(title)) == "" {
		return nil, invalidPiOutput()
	}
	report := &topicConclusionReport{Method: "unit-analysis", Title: title}
	texts := map[string]string{"/title": report.Title}
	for _, block := range w.Sections {
		if sectionsFull(report.Sections, block, unitMaxSections) {
			break
		}
		block.Heading = sanitizeAndClipConclusionText(block.Heading, 8000)
		// 标题可以留空：只要求逐行输出的设计思路不需要板块标题，正文照常保留。
		if strings.TrimSpace(stripConclusionInlineHTML(block.Heading)) == "" {
			block.Heading = ""
		}
		path := fmt.Sprintf("/sections/%d", len(report.Sections))
		switch block.Layout {
		case "table":
			columns := nonBlankStyled(block.Columns, 12)
			if len(columns) == 0 {
				continue
			}
			var rows [][]string
			for _, row := range block.Rows {
				if len(rows) >= unitMaxRows {
					break
				}
				fitted := make([]string, len(columns))
				filled := false
				for k := range columns {
					fitted[k] = "—"
					if k < len(row) {
						cell := sanitizeAndClipConclusionText(row[k], 8000)
						if strings.TrimSpace(stripConclusionInlineHTML(cell)) != "" {
							fitted[k], filled = cell, true
						}
					}
				}
				if filled {
					rows = append(rows, fitted)
				}
			}
			if len(rows) == 0 {
				continue
			}
			block.Columns, block.Rows, block.Items = columns, rows, nil
			for j, label := range columns {
				texts[fmt.Sprintf("%s/columns/%d", path, j)] = label
			}
			for j, row := range rows {
				for k, cell := range row {
					texts[fmt.Sprintf("%s/rows/%d/%d", path, j, k)] = cell
				}
			}
		default:
			items := nonBlankStyled(block.Items, unitMaxItems)
			if len(items) == 0 {
				continue
			}
			if block.Layout != "bullets" {
				block.Layout = "paragraphs"
			}
			block.Items, block.Columns, block.Rows = items, nil, nil
			for j, item := range items {
				texts[fmt.Sprintf("%s/items/%d", path, j)] = item
			}
		}
		if block.Heading != "" {
			texts[path+"/heading"] = block.Heading
		}
		report.Sections = append(report.Sections, block)
	}
	if len(report.Sections) == 0 {
		return nil, invalidPiOutput()
	}
	seen := map[processedCitation]bool{}
	refs := w.References
	valid := func(ref processedCitation) int {
		i := slices.IndexFunc(inputs, func(d conclusionDatasetInput) bool { return d.ID == ref.Dataset })
		if i < 0 || ref.Row < 1 || ref.Row > len(inputs[i].Rows) {
			return -1
		}
		return i
	}
	if !slices.ContainsFunc(refs, func(ref processedCitation) bool { return valid(ref) >= 0 }) {
		if i := slices.IndexFunc(inputs, func(d conclusionDatasetInput) bool { return len(d.Rows) > 0 }); i >= 0 {
			refs = []processedCitation{{Dataset: inputs[i].ID, Row: 1}}
		}
	}
	for _, ref := range refs {
		i := valid(ref)
		if i < 0 {
			continue
		}
		if seen[ref] || len(report.Evidence) >= 120 {
			continue
		}
		d := inputs[i]
		seen[ref] = true
		ev := topicConclusionEvidence{
			ID:               ref.Dataset + "." + strconv.Itoa(ref.Row),
			DatasetID:        d.Dataset,
			SectionCode:      d.Section,
			Row:              ref.Row,
			SourceDatasetIDs: d.SourceDatasetIDs,
			Data:             d.Rows[ref.Row-1],
			Partial:          d.Partial,
			Values:           map[string]string{"dataset": d.Name, "unit": d.Unit},
		}
		// A processed row also records the original authorized rows it came
		// from, so the evidence can be traced back to source data.
		if d.lineage != nil {
			src := d.lineage[ref.Row-1]
			ev.SourceDataset = d.lineageSource
			ev.SourceRows = slices.Clone(src[:min(len(src), evidenceSourceRowLimit)])
			ev.SourceRowCount = len(src)
			if ref.Row-1 < len(d.joinedLineage) && len(d.joinedLineage[ref.Row-1]) > 0 {
				ev.JoinedSources = map[string][]int{}
				for ds, rows := range d.joinedLineage[ref.Row-1] {
					ev.JoinedSources[ds] = slices.Clone(rows[:min(len(rows), evidenceSourceRowLimit)])
				}
			}
		}
		report.Evidence = append(report.Evidence, ev)
	}
	for path, tone := range w.Tones {
		if texts[path] != "" && slices.Contains([]string{"emphasis", "info", "warning", "critical", "met", "below"}, tone) {
			report.setStyledText(path, []conclusionPart{{Text: texts[path], Tone: tone}})
		}
	}
	return report, nil
}

func emptyReport() *problem {
	return issue(502, "PI_EMPTY_RESULT", "分析模型未产出结论内容（没有板块、要点或引用行）", "")
}

func nonBlankStyled(values []string, limit int) []string {
	var out []string
	for _, v := range values {
		if len(out) == limit {
			break
		}
		clean := sanitizeAndClipConclusionText(v, 8000)
		if strings.TrimSpace(stripConclusionInlineHTML(clean)) != "" {
			out = append(out, clean)
		}
	}
	return out
}

func nonBlank(values []string, limit int) []string {
	var out []string
	for _, v := range values {
		if len(out) == limit {
			break
		}
		if strings.TrimSpace(v) != "" {
			out = append(out, clipBytes(v, 8000))
		}
	}
	return out
}

func clipBytes(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	const ellipsis = "…"
	cut := 0
	for i := range text {
		if i > limit-len(ellipsis) {
			break
		}
		cut = i
	}
	return text[:cut] + ellipsis
}
