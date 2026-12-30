package platform

import (
	"strings"

	"rulehub/internal/design"
	"rulehub/internal/engine"
)

// conclusionPart is one styled run of conclusion text. Text remains available
// for plain-text consumers; rich clients render the tone.
type conclusionPart struct {
	Text       string `json:"text"`
	Tone       string `json:"tone,omitempty"`
	EvidenceID string `json:"evidenceId,omitempty"`
	Field      string `json:"field,omitempty"`
}

// partsText joins the plain text of styled runs.
func partsText(parts []conclusionPart) string {
	var b strings.Builder
	for _, p := range parts {
		b.WriteString(p.Text)
	}
	return b.String()
}

// hasStyledText reports whether any run carries a tone.
func hasStyledText(parts []conclusionPart) bool {
	for _, p := range parts {
		if p.Tone != "" {
			return true
		}
	}
	return false
}

// topicConclusionEvidence is one verified record a conclusion cites.
type topicConclusionEvidence struct {
	ID               string            `json:"id"`
	DatasetID        string            `json:"datasetId,omitempty"`
	SectionCode      string            `json:"sectionCode,omitempty"`
	Row              int               `json:"row,omitempty"`
	Data             body              `json:"data,omitempty"`
	SourceDatasetIDs []string          `json:"sourceDatasetIds,omitempty"`
	Values           map[string]string `json:"values"`
	Partial          bool              `json:"partial,omitempty"`
	// SourceDataset and SourceRows trace a processed-dataset row (p1.3) back to
	// the original authorized rows it was derived from.
	SourceDataset  string `json:"sourceDataset,omitempty"`
	SourceRows     []int  `json:"sourceRows,omitempty"`
	SourceRowCount int    `json:"sourceRowCount,omitempty"`
	// JoinedSources traces fields a join step brought in: source dataset id →
	// its rows.
	JoinedSources map[string][]int `json:"joinedSources,omitempty"`
}

// topicConclusionReport is a unit or topic conclusion: a title, laid-out
// sections, the evidence it cites and optional styled runs per text path.
type topicConclusionReport struct {
	// bound 仅由服务端在本次会话签收已核验的终表简报时设置，不能通过外部 JSON 传递。
	bound      bool
	Method     string                      `json:"method,omitempty"`
	Title      string                      `json:"title"`
	Sections   []topicConclusionBlock      `json:"sections"`
	Evidence   []topicConclusionEvidence   `json:"evidence,omitempty"`
	StyledText map[string][]conclusionPart `json:"styledText,omitempty"`
	// ProcessedDatasets are the processed result sets the unit analysis built
	// with its processing design, kept with the conclusion for preview and review.
	// Internal only: the public conclusion payload never includes them.
	ProcessedDatasets []processedDatasetSummary `json:"processedDatasets,omitempty"`
	// ChainInputs maps the steps' dataset ids to the unit's datasets, kept
	// with a preview so a release can replay its chain (internal only).
	ChainInputs map[string]string `json:"chainInputs,omitempty"`
	// ChainKeys 是编排前锁定的各数据集唯一键，随链路封存（仅内部使用）。
	ChainKeys map[string]datasetKey `json:"chainKeys,omitempty"`
	// ChainOperators 是加工步骤调用的脚本算子完整定义，随预览保存，发布链路时一并封存（仅内部使用）。
	ChainOperators []engine.CustomOperator `json:"chainOperators,omitempty"`
	// Design 是本次编排采用的加工设计，随预览与链路保存（仅内部使用，见 internal/design）。
	Design *design.Design `json:"design,omitempty"`
	// Verification is the platform's check of that processing against the
	// logic rules (internal only, like ProcessedDatasets).
	Verification *verificationReport `json:"verification,omitempty"`
	// NumberCheck reconciles the conclusion's figures against the numbers the
	// execution processed, queried or computed (internal only).
	NumberCheck *numberCheckReport `json:"numberCheck,omitempty"`
	// Recompute compares the conclusion's figures with an independent
	// recomputation from the rules and raw data (internal only).
	Recompute *recomputeReport `json:"recompute,omitempty"`
	// ChainRecompute 是编排时独立重算与本链结果的比较（仅内部使用，见 chain_recompute.go）。
	ChainRecompute *chainRecomputeReport `json:"chainRecompute,omitempty"`
	// ClaimCheck 是交付前对比较用语的核对与修正（仅内部使用，见 conclusion_review.go）。
	ClaimCheck *claimCheckReport `json:"claimCheck,omitempty"`
	// Unverified lists why the conclusion was delivered without passing
	// every check (processing verification, number reconciliation,
	// independent recompute, trust downgrade of SQL steps). Unlike the
	// internal reports above it is part of every payload, so formal (SDK /
	// published) consumers see the mark too; each case is also audited.
	Unverified []string `json:"unverified,omitempty"`
	// AppendedUnits 是综合时漏写、由平台附上结论的单元；OmittedUnits 是设计思路限定了输出内容而没有写入的单元。
	// 仅供预览提示，不随对外接口返回，见 topic_coverage.go。
	AppendedUnits []string `json:"appendedUnits,omitempty"`
	OmittedUnits  []string `json:"omittedUnits,omitempty"`
	// RemovedSections 是因设计思路没有要求而删去的自拟分节标题，见 dropStraySections。
	RemovedSections []string `json:"removedSections,omitempty"`
	// MissingLines 是设计思路固定骨架中没有写出的行及原因，仅供预览提示，不随对外接口返回，见 design_skeleton.go。
	MissingLines []missingLine `json:"missingLines,omitempty"`
	// 以下说明主题综合的恢复情况，仅供预览提示，不随对外接口返回，见 topic_recovery.go。
	// Assembled 表示由各单元结论组成，Recovered 表示由中断前保存的内容整理，Trimmed 是因没有依据而删去的处数。
	Assembled bool `json:"assembled,omitempty"`
	Recovered bool `json:"recovered,omitempty"`
	Trimmed   int  `json:"trimmed,omitempty"`
}

type topicConclusionBlock struct {
	Heading string `json:"heading"`
	// DesignBasis 是智能体提交时摘录的设计思路原文，说明为什么有这个章节；核对后清空，不随结论交付。
	DesignBasis string     `json:"designBasis,omitempty"`
	Layout      string     `json:"layout"`
	Items       []string   `json:"items,omitempty"`
	Columns     []string   `json:"columns,omitempty"`
	Rows        [][]string `json:"rows,omitempty"`
	// SplitFrom 是所属板块的序号（从 1 开始），仅当平台把文字中的表格拆成单独部分时填写；相邻且相同的属于同一板块，见 inline_table.go。
	SplitFrom int `json:"splitFrom,omitempty"`
	// markup 说明哪些文字已是平台净化过的安全行内 HTML，对外交付时不再转义（见 compiledPayload）。
	markup blockMarkup
}

// blockMarkup 是章节文字的净化程度。
type blockMarkup int

const (
	markupNone  blockMarkup = iota // 全部是普通文本，交付时转义
	markupCells                    // 单元格已转义并套用样式，标题与表头仍是普通文本
	markupAll                      // 标题、要点、表头与单元格都已净化（智能体撰写的章节）
)

// setStyledText attaches styled runs to a text path when any run has a tone.
func (report *topicConclusionReport) setStyledText(path string, parts []conclusionPart) {
	if !hasStyledText(parts) {
		return
	}
	if report.StyledText == nil {
		report.StyledText = map[string][]conclusionPart{}
	}
	report.StyledText[path] = parts
}
