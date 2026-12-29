import { Fragment, createElement, type ReactNode } from 'react'
import { FileBarChart2 } from 'lucide-react'
import { textValue } from './api'
import { parseInlineHtml, stripInlineHtml, type InlineHtmlNode } from './conclusionHtml'
import { ComparisonChart, type ComparisonRow } from './Visualization'
import { Badge, Guidance, TableScroll } from './ui'
import { ChainRecomputeSummary, ClaimCheckSummary, NumberCheckSummary, ProcessedDatasets, RecomputeSummary, VerificationSummary, type ChainRecompute, type ClaimCheck, type NumberCheck, type ProcessedDataset, type ProcessingVerification, type RecomputeCheck } from './ProcessedDatasets'

export type ConclusionPart = { text: string; tone?: 'met' | 'below' | 'muted' | 'info' | 'warning' | 'critical' | 'emphasis' }

function renderInlineNodes(nodes: InlineHtmlNode[], prefix = ''): ReactNode[] {
  return nodes.map((node, index) => {
    const key = `${prefix}${index}`
    if (typeof node === 'string') return <Fragment key={key}>{node}</Fragment>
    return createElement(
      node.tag,
      { key, className: node.className, style: node.style },
      ...renderInlineNodes(node.children, `${key}-`),
    )
  })
}

function renderInlineText(text: string): ReactNode {
  const nodes = parseInlineHtml(text)
  if (nodes.length === 1 && typeof nodes[0] === 'string') return nodes[0]
  return renderInlineNodes(nodes)
}

export function ConclusionText({ text, parts }: { text: string; parts?: ConclusionPart[] }) {
  if (!parts?.length || parts.map(part => part.text).join('') !== text) return renderInlineText(text)
  return parts.map((part, index) => part.tone
    ? <span key={index} className={'report-' + part.tone}>{renderInlineText(part.text)}</span>
    : <Fragment key={index}>{renderInlineText(part.text)}</Fragment>)
}

type TopicConclusionSection = {
  /** 为空时不显示标题，只显示正文。 */
  heading: string
  layout: 'paragraphs' | 'bullets' | 'table'
  items?: string[]
  columns?: string[]
  rows?: string[][]
  /** 从文字中拆出的部分记录所属板块的序号，相邻且相同的合在一处展示。 */
  splitFrom?: number
}

export type ConclusionEvidence = {
  id?: string
  datasetId?: string
  sectionCode?: string
  row?: number
  data?: Record<string, unknown>
  values?: Record<string, string>
  partial?: boolean
  /** For a processed row (p1.3): the original dataset and rows it came from. */
  sourceDataset?: string
  sourceRows?: number[]
  sourceRowCount?: number
  /** Rows of other datasets a join step took fields from: dataset id → rows. */
  joinedSources?: Record<string, number[]>
}

export type TopicConclusionReport = {
  method?: string
  title: string
  sections: TopicConclusionSection[]
  styledText?: Record<string, ConclusionPart[]>
  evidence?: ConclusionEvidence[]
  processedDatasets?: ProcessedDataset[]
  verification?: ProcessingVerification
  numberCheck?: NumberCheck
  claimCheck?: ClaimCheck
  chainRecompute?: ChainRecompute
  recompute?: RecomputeCheck
  /** Why the conclusion was delivered without passing every check. */
  unverified?: string[]
  /** 设计思路固定骨架中没有写出的行，仅在预览中提示作者。 */
  missingLines?: MissingLine[]
}

/** 固定骨架中没有写出的一行：没有命中、缺少数据，或撰写时遗漏且没有说明。 */
type MissingLine = { line: number; text: string; reason: 'no_match' | 'no_data' | 'unexplained'; detail?: string }

const missingLineReasons: Record<MissingLine['reason'], { label: string; tone: 'neutral' | 'warning' | 'danger'; hint: string }> = {
  no_match: { label: '本次未命中', tone: 'neutral', hint: '' },
  no_data: { label: '缺少数据', tone: 'warning', hint: '由撰写智能体说明，请核对数据集与规则配置。' },
  unexplained: { label: '漏写', tone: 'danger', hint: '多次退回后仍没有写出，也没有可采信的原因，请重新生成。' },
}

/** 列出结论没有写出的骨架行及原因，帮助作者区分未命中、缺少数据与漏写；这些说明不属于结论正文。 */
function MissingLines({ items }: { items: MissingLine[] }) {
  return <Guidance tone={items.some(item => item.reason !== 'no_match') ? 'warning' : 'info'}>
    <p>设计思路要求的输出有 {items.length} 行没有写入结论（仅预览可见）：</p>
    <ul className="topic-preview-notes">{items.map(item => {
      const reason = missingLineReasons[item.reason] ?? missingLineReasons.unexplained
      return <li key={item.line}><Badge tone={reason.tone}>{reason.label}</Badge> 第 {item.line} 行「{item.text}」{(item.detail || reason.hint) && '：'}{[item.detail, reason.hint].filter(Boolean).join('。')}</li>
    })}</ul>
  </Guidance>
}

/**
 * 只比较报告中明确标注的同一完成率。缺列、混合口径、过长或无法安全绘制时只显示原表。
 * 不分析自由文本、不排序、不推断达标状态，图中数值沿用原小数与百分号。
 */
function completionSeries(columns: string[], rows: string[][]) {
  const headings = columns.map(stripInlineHtml)
  const name = headings.indexOf('对象')
  const result = headings.indexOf('结果')
  const period = headings.indexOf('期间')
  if (name < 0 || result < 0 || rows.length < 2 || rows.length > 12) return
  const items: ComparisonRow[] = []
  for (const row of rows) {
    const label = stripInlineHtml(row[name] || '').trim()
    const rate = /^完成率\s*(\d{1,8}(?:\.\d{1,6})?%)$/.exec(stripInlineHtml(row[result] || '').trim())
    if (!label || !rate) return
    items.push({id: String(items.length), label, value: parseFloat(rate[1]), text: rate[1], note: stripInlineHtml(row[period] || '')})
  }
  return items
}

function ConclusionTable({ section, index, styled }: {
  section: TopicConclusionSection
  index: number
  styled: (text: string, path: string) => React.ReactNode
}) {
  const { columns = [], rows = [] } = section
  // 仅省略完全空白的可选列。保留原始列序号，确保样式、证据和导出数据仍与源报告一致。
  const hidden = columns.map((label, col) => ['期间','业务提示'].includes(stripInlineHtml(label)) &&
    rows.length > 0 && rows.every(row => !(row[col] || '').trim()))
  const numeric = columns.map((column, col) => {
    const plainCol = stripInlineHtml(column)
    if (/(?:编码|编号|代码|ID$)/i.test(plainCol)) return false
    const values = rows.map(row => stripInlineHtml(row[col] ?? '').trim()).filter(value => value && value !== '—')
    return values.length > 0 && values.every(value => /^[+−-]?(?:\d+|\d{1,3}(?:,\d{3})+)(?:\.\d+)?(?:\s*(?:%|万元|亿元|万|亿|元|台|件|单|人|次|个|百分点|pp))?$/i.test(value))
  })
  const series = completionSeries(columns, rows)
  return <div className="report-comparison" data-chart={!!series}>
    {series && <ComparisonChart title="完成率对比" series={[{label: '完成率', rows: series, color: 'blue'}]} unit="%" />}
    <TableScroll label={stripInlineHtml(section.heading) || '结论表格'}><table>
    <thead><tr>{columns.map((column, col) => !hidden[col] && <th className={numeric[col] ? 'numeric' : undefined} key={col} scope="col">
      {styled(column, `/sections/${index}/columns/${col}`)}</th>)}</tr></thead>
    <tbody>{rows.map((row, rowIndex) => <tr key={rowIndex}>
      {row.map((value, col) => !hidden[col] && <td key={col} className={numeric[col] ? 'numeric' : undefined}>
        {styled(value, `/sections/${index}/rows/${rowIndex}/${col}`)}</td>)}
    </tr>)}</tbody>
  </table></TableScroll></div>
}

function humanTechnicalLabel(prefix: string, raw: string | undefined, names?: Map<string, string>) {
  if (!raw) return ''
  const mapped = names?.get(raw)
  if (mapped) return `${prefix}「${mapped}」`
  if (/^(?:section|ds)_[0-9a-f-]{8,}$/i.test(raw)) return ''
  return `${prefix} ${raw}`
}

function EvidenceRows({ items, datasetNames, sectionNames }: {
  items: ConclusionEvidence[]
  datasetNames?: Map<string, string>
  sectionNames?: Map<string, string>
}) {
  const detailed = items.filter(item =>
    (item.values && Object.keys(item.values).length > 0) ||
    (item.data && Object.keys(item.data).length > 0) ||
    item.row !== undefined ||
    item.datasetId ||
    item.sectionCode
  )
  if (!detailed.length) return null
  return <details className="rule-flow-disclosure">
    <summary>依据证据（{detailed.length}）</summary>
    <ul className="rule-flow-notes">{detailed.map((item, index) => {
      const rawPairs = (item.values && Object.keys(item.values).length
        ? Object.entries(item.values)
        : item.data && Object.keys(item.data).length
          ? Object.entries(item.data).map(([k, v]) => [k, textValue(v)] as const)
          : []
      ).filter(([k, v]) => k.trim() !== '' || String(v).trim() !== '')
      const inlineDatasetName = rawPairs.find(([k]) => k === 'dataset')?.[1]
      const inlineUnitName = rawPairs.find(([k]) => k === 'unit')?.[1]
      const resolveDataset = (id?: string) => {
        if (!id) return ''
        const known = datasetNames?.get(id)
        if (known) return `「${known}」`
        if (/^(?:d|p)\d+$/i.test(id) && inlineDatasetName) return `「${inlineDatasetName}」`
        if (/^ds_[0-9a-f-]{8,}$/i.test(id)) return inlineDatasetName ? `「${inlineDatasetName}」` : '数据集'
        return id
      }
      const pairs = rawPairs.flatMap(([k, v]) => {
        if (k === 'dataset' && (item.sourceDataset || (item.datasetId && datasetNames?.get(item.datasetId) === String(v)))) return []
        if (k === 'unit') return []
        if (k === 'dataset') return [['结果集', String(v)] as const]
        return [[k, String(v)] as const]
      })
      const locator = [
        inlineUnitName ? `单元「${inlineUnitName}」` : humanTechnicalLabel('章节', item.sectionCode, sectionNames),
        humanTechnicalLabel('数据集', item.datasetId, datasetNames),
        item.row ? `第 ${item.row} 行` : '',
        item.sourceDataset && item.sourceRows?.length
          ? `源自 ${resolveDataset(item.sourceDataset)} 第 ${item.sourceRows.join('、')} 行${(item.sourceRowCount ?? 0) > item.sourceRows.length ? `等 ${item.sourceRowCount} 行` : ''}`
          : '',
        ...Object.entries(item.joinedSources ?? {}).map(([id, rows]) => `关联 ${resolveDataset(id)} 第 ${rows.join('、')} 行`),
      ].filter(Boolean).join(' · ')
      const formattedPairs = pairs.map(([k, v]) => k ? `${k}=${v}` : String(v)).filter(Boolean).join('，')
      return <li key={item.id ?? index}>
        {locator && <strong>{locator}</strong>}
        {locator && formattedPairs ? '：' : ''}
        {formattedPairs}
        {!locator && !formattedPairs && `证据记录 #${index + 1}`}
      </li>
    })}</ul>
  </details>
}

/** Text sections whose plain content exceeds this many characters span the full row. */
const WIDE_TEXT_LENGTH = 320

/**
 * Decides whether a section should take a full row: large tables, or text
 * sections long enough that a narrow column would force cramped wrapping.
 */
function isWideSection(section: TopicConclusionSection): boolean {
  if (section.layout === 'table') return (section.columns?.length ?? 0) > 4 || (section.rows?.length ?? 0) > 6
  const length = (section.items ?? []).reduce((sum, item) => sum + stripInlineHtml(item).length, 0)
  return length > WIDE_TEXT_LENGTH
}

type PlacedSection = { section: TopicConclusionSection; index: number }

/** 把同一板块拆开的各部分归在一起，保留原下标，样式路径仍按下标对应。 */
function groupSections(sections: TopicConclusionSection[]): PlacedSection[][] {
  const groups: PlacedSection[][] = []
  sections.forEach((section, index) => {
    if (index > 0 && section.splitFrom && section.splitFrom === sections[index - 1].splitFrom) groups[groups.length - 1].push({ section, index })
    else groups.push([{ section, index }])
  })
  return groups
}

export function TopicConclusion({ report, label = '主题结论', datasetNames, sectionNames, hideProcessed }: {
  /** 加工结果已在别处单独展示时，不在结论下重复列出。 */
  hideProcessed?: boolean
  report: TopicConclusionReport; label?: string; datasetNames?: Map<string, string>; sectionNames?: Map<string, string>
}) {
  const styled = (text: string, path: string) => <ConclusionText text={text} parts={report.styledText?.[path]} />
  const mergedDatasets = new Map<string, string>(datasetNames)
  for (const ds of report.processedDatasets ?? []) {
    if (ds.id && ds.name && !mergedDatasets.has(ds.id)) mergedDatasets.set(ds.id, ds.name)
    if (ds.source && (ds.sourceName || ds.name) && !mergedDatasets.has(ds.source)) mergedDatasets.set(ds.source, ds.sourceName || ds.name)
    for (const [jid, jname] of Object.entries(ds.joinedNames ?? {})) {
      if (jid && jname && !mergedDatasets.has(jid)) mergedDatasets.set(jid, jname)
    }
  }
  return <article className="card-stack topic-conclusion-report" aria-label={label}>
    <header className="topic-report-title">
      <span className="topic-report-symbol"><FileBarChart2 size={22} aria-hidden="true" /></span>
      <div><h3>{styled(report.title, '/title')}</h3>
        {report.evidence?.some(item => item.partial) && <small>部分结论基于本次预览样本。</small>}
        {!!report.unverified?.length && <small><span className="badge verify-critical">未验证</span> {report.unverified.join('；')}</small>}
      </div>
    </header>
    <div className="topic-report-sections">{groupSections(report.sections).map((group, order) => <section className="topic-conclusion-unit" key={order}
      data-wide={group.some(({ section }) => isWideSection(section)) || undefined}>
      {group[0].section.heading && <h4><span className="section-number" aria-hidden>{String(order + 1).padStart(2, '0')}</span>{styled(group[0].section.heading, `/sections/${group[0].index}/heading`)}</h4>}
      {group.map(({ section, index }) => <Fragment key={index}>{section.layout === 'table' ? <ConclusionTable section={section} index={index} styled={styled} /> : section.layout === 'bullets'
        ? <ul>{section.items?.map((item, position) => <li key={position}>{styled(item, `/sections/${index}/items/${position}`)}</li>)}</ul>
        : <div className="topic-report-paragraphs">{section.items?.map((item, position) => <p key={position}>{styled(item, `/sections/${index}/items/${position}`)}</p>)}</div>}</Fragment>)}
    </section>)}</div>
    {!!report.missingLines?.length && <MissingLines items={report.missingLines} />}
    {report.numberCheck && <NumberCheckSummary check={report.numberCheck} />}
    {report.chainRecompute && <ChainRecomputeSummary check={report.chainRecompute} />}
    {report.claimCheck && <ClaimCheckSummary check={report.claimCheck} />}
    {report.recompute && <RecomputeSummary check={report.recompute} />}
    {report.verification && <VerificationSummary report={report.verification} />}
    {!hideProcessed && !!report.processedDatasets?.length && <ProcessedDatasets items={report.processedDatasets} />}
    {!!report.evidence?.length && <EvidenceRows items={report.evidence} datasetNames={mergedDatasets} sectionNames={sectionNames} />}
  </article>
}
