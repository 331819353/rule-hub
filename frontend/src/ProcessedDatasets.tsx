import { textValue } from './api'
import { TableScroll } from './ui'

/** One step of a processed dataset, as recorded by the process_dataset MCP tool. */
export type ProcessedStep = {
  index: number
  op: 'filter' | 'derive' | 'aggregate' | 'sort' | 'select' | 'limit' | string
  ruleRef?: string
  note?: string
  inputRows: number
  outputRows: number
  detail?: Record<string, unknown>
}

/** Bounded view of a processed result set attached to a unit conclusion. */
export type ProcessedDataset = {
  id: string
  name: string
  input: string
  source: string
  sourceName?: string
  partial?: boolean
  rowCount: number
  truncated?: boolean
  columns: { field: string; label?: string; type?: string }[]
  steps: ProcessedStep[]
  rows: Record<string, unknown>[]
  rowSources?: number[][]
}

const opLabels: Record<string, string> = {
  filter: '筛选',
  derive: '派生字段',
  aggregate: '分组汇总',
  sort: '排序',
  select: '选取字段',
  limit: '截取',
}

/** Rows shown per processed dataset before the reader scrolls the table. */
const PREVIEW_ROWS = 20

function list(value: unknown): unknown[] {
  return Array.isArray(value) ? value : []
}

/**
 * Describes what one processing step did in a short business sentence, built
 * from the step's recorded detail so the reader can check it against the rule.
 */
function describeStep(step: ProcessedStep): string {
  const d = step.detail ?? {}
  switch (step.op) {
    case 'filter': {
      const count = list(d.conditions).length
      const mode = d.match === 'any' ? '满足任一' : '同时满足'
      return `${count} 个条件（${mode}），剔除 ${textValue(d.droppedRows)} 行`
    }
    case 'derive':
      if (typeof d.expr === 'string') return `新增「${textValue(d.field)}」= ${d.expr}`
      return `新增「${textValue(d.field)}」，${list(d.cases).length} 个分类分支`
    case 'aggregate': {
      const groups = list(d.groupBy).map(textValue).join('、')
      const metrics = list(d.metrics).map(m => textValue((m as Record<string, unknown>).alias)).join('、')
      return `${groups ? `按 ${groups} 分组，` : '整体汇总，'}指标 ${metrics}，得到 ${textValue(d.groups)} 组`
    }
    case 'sort':
      return list(d.orderBy).map(o => {
        const order = o as Record<string, unknown>
        return `${textValue(order.field)}${order.direction === 'desc' ? '降序' : '升序'}`
      }).join('，')
    case 'select':
      return `保留 ${list(d.fields).length} 个字段`
    case 'limit':
      return `保留前 ${textValue(d.count)} 行`
    default:
      return ''
  }
}

function ProcessedDatasetCard({ dataset }: { dataset: ProcessedDataset }) {
  const shown = dataset.rows.slice(0, PREVIEW_ROWS)
  const source = dataset.input === dataset.source ? dataset.source : `${dataset.input}（源自 ${dataset.source}）`
  return <section className="processed-dataset" aria-label={dataset.name}>
    <header className="processed-dataset-head">
      <strong>{dataset.id} · {dataset.name}</strong>
      <small>输入 {source} · 结果 {dataset.rowCount} 行{dataset.partial ? ' · 基于局部数据' : ''}</small>
    </header>
    <ol className="processed-dataset-steps">{dataset.steps.map(step => <li key={step.index}>
      <span className="processed-step-op">{opLabels[step.op] ?? step.op}</span>
      {step.ruleRef && <span className="processed-step-rule">{step.ruleRef}</span>}
      <span className="processed-step-text">{describeStep(step)}{step.note ? `（${step.note}）` : ''}</span>
      <span className="processed-step-rows">{step.inputRows} → {step.outputRows} 行</span>
    </li>)}</ol>
    {shown.length > 0 && <TableScroll label={`${dataset.name} 加工结果`}><table>
      <thead><tr>
        <th scope="col">#</th>
        {dataset.columns.map(column => <th key={column.field} scope="col">{column.label || column.field}</th>)}
        <th scope="col">来源行</th>
      </tr></thead>
      <tbody>{shown.map((row, index) => {
        const sources = dataset.rowSources?.[index] ?? []
        return <tr key={index}>
          <td className="numeric">{index + 1}</td>
          {dataset.columns.map(column => <td key={column.field}>{textValue(row[column.field]) || '—'}</td>)}
          <td>{sources.length ? `${dataset.source}: ${sources.join('、')}` : '—'}</td>
        </tr>
      })}</tbody>
    </table></TableScroll>}
    {dataset.rowCount > shown.length && <small>仅展示前 {shown.length} 行，共 {dataset.rowCount} 行。</small>}
  </section>
}

/** Collapsible list of the processed result sets behind a unit conclusion. */
export function ProcessedDatasets({ items }: { items: ProcessedDataset[] }) {
  if (!items.length) return null
  return <details className="rule-flow-disclosure">
    <summary>加工结果集（{items.length}）</summary>
    <div className="processed-datasets">{items.map(item => <ProcessedDatasetCard key={item.id} dataset={item} />)}</div>
  </details>
}
