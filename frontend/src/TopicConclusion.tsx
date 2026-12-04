import { FileBarChart2 } from 'lucide-react'
import { TableScroll } from './ui'

export type ConclusionPart = { text: string; tone?: 'met' | 'below' | 'info' | 'warning' | 'critical' | 'emphasis' }

export function ConclusionText({ text, parts }: { text: string; parts?: ConclusionPart[] }) {
  if (!parts?.length || parts.map(part => part.text).join('') !== text) return text
  return parts.map((part, index) => part.tone === 'met' || part.tone === 'below'
    ? <span key={index} className={'budget-' + part.tone}>{part.text}</span>
    : part.tone ? <span key={index} className={'report-' + part.tone}>{part.text}</span> : part.text)
}

type TopicConclusionSection = {
  heading: string
  layout: 'paragraphs' | 'bullets' | 'table'
  items?: string[]
  columns?: string[]
  rows?: string[][]
}

export type TopicConclusionReport = {
  title: string
  sections: TopicConclusionSection[]
  styledText?: Record<string, ConclusionPart[]>
  evidence?: { partial?: boolean }[]
}

function ConclusionTable({ section, index, styled }: {
  section: TopicConclusionSection
  index: number
  styled: (text: string, path: string) => React.ReactNode
}) {
  const { columns = [], rows = [] } = section
  const numeric = columns.map((column, col) => {
    if (/(?:编码|编号|代码|ID$)/i.test(column)) return false
    const values = rows.map(row => row[col]?.trim()).filter(value => value && value !== '—')
    return values.length > 0 && values.every(value => /^[+−-]?(?:\d+|\d{1,3}(?:,\d{3})+)(?:\.\d+)?%?$/.test(value))
  })
  return <TableScroll label={section.heading}><table>
    <thead><tr>{columns.map((column, col) => <th className={numeric[col] ? 'numeric' : undefined} key={col} scope="col">
      {styled(column, `/sections/${index}/columns/${col}`)}</th>)}</tr></thead>
    <tbody>{rows.map((row, rowIndex) => <tr key={rowIndex}>
      {row.map((value, col) => <td key={col} className={numeric[col] ? 'numeric' : undefined}>
        {styled(value, `/sections/${index}/rows/${rowIndex}/${col}`)}</td>)}
    </tr>)}</tbody>
  </table></TableScroll>
}

export function TopicConclusion({ report, label = '主题结论' }: { report: TopicConclusionReport; label?: string }) {
  const styled = (text: string, path: string) => <ConclusionText text={text} parts={report.styledText?.[path]} />
  return <article className="card-stack topic-conclusion-report" aria-label={label}>
    <header className="topic-report-title">
      <span className="topic-report-symbol"><FileBarChart2 size={22} aria-hidden="true" /></span>
      <div><h3>{styled(report.title, '/title')}</h3>
        {report.evidence?.some(item => item.partial) && <small>部分结论基于本次预览样本。</small>}
      </div>
    </header>
    <div className="topic-report-sections">{report.sections.map((section, index) => <section className="topic-conclusion-unit" key={index}
      data-wide={section.layout === 'table' && ((section.columns?.length ?? 0) > 4 || (section.rows?.length ?? 0) > 6) || undefined}>
      <h4>{styled(section.heading, `/sections/${index}/heading`)}</h4>
      {section.layout === 'table' ? <ConclusionTable section={section} index={index} styled={styled} /> : section.layout === 'bullets'
        ? <ul>{section.items?.map((item, position) => <li key={position}>{styled(item, `/sections/${index}/items/${position}`)}</li>)}</ul>
        : <div className="topic-report-paragraphs">{section.items?.map((item, position) => <p key={position}>{styled(item, `/sections/${index}/items/${position}`)}</p>)}</div>}
    </section>)}</div>
  </article>
}
