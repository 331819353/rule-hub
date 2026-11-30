import { TableScroll } from './ui'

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
  evidence?: { partial?: boolean }[]
}

export function TopicConclusion({ report }: { report: TopicConclusionReport }) {
  return <article className="card-stack topic-conclusion-report" aria-label="主题结论">
    <div className="inline-heading">
      <h3>{report.title}</h3>
      {report.evidence?.some(item => item.partial) && <small>部分结论基于本次已复算的样本。</small>}
    </div>
    <div className="topic-report-sections">{report.sections.map((section, index) => <section className="topic-conclusion-unit" key={index} data-layout={section.layout}>
      <h4>{section.heading}</h4>
      {section.layout === 'table' ? <TableScroll label={section.heading}>
        <table>
          <thead><tr>{section.columns?.map((column, position) => <th key={position} scope="col">{column}</th>)}</tr></thead>
          <tbody>{section.rows?.map((row, rowIndex) => <tr key={rowIndex}>
            {row.map((value, position) => <td key={position}>{value}</td>)}
          </tr>)}</tbody>
        </table>
      </TableScroll> : section.layout === 'bullets'
        ? <ul>{section.items?.map((item, position) => <li key={position}>{item}</li>)}</ul>
        : <div className="topic-report-paragraphs">{section.items?.map((item, position) => <p key={position}>{item}</p>)}</div>}
    </section>)}</div>
  </article>
}
