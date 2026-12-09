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
  replaces?: string
  supersededBy?: string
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
      <small>输入 {source} · 结果 {dataset.rowCount} 行{dataset.partial ? ' · 基于局部数据' : ''}
        {dataset.replaces ? ` · 修正 ${dataset.replaces}` : ''}{dataset.supersededBy ? ` · 已被 ${dataset.supersededBy} 替换，不参与核验` : ''}</small>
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

type VerificationIssue = { code: string; ruleRef?: string; dataset?: string; assertion?: string; message: string }
type AssertionResult = {
  id: string
  kind: string
  description: string
  source: 'polish' | 'agent' | string
  dataset: string
  processed?: string
  status: 'passed' | 'failed' | 'not_applicable' | 'unchecked' | string
  detail?: string
}

/** The platform's check of a unit's processing against its logic rules. */
export type ProcessingVerification = {
  status: 'passed' | 'warnings' | 'failed' | 'unverified' | string
  failures?: VerificationIssue[]
  warnings?: VerificationIssue[]
  rules: {
    ruleRef: string
    title: string
    level: 'polish' | 'agent' | 'none' | string
    datasets: string[]
    implementations?: string[]
    waivers?: { ruleRef: string; datasetId?: string; reason: string }[]
    assertions?: AssertionResult[]
  }[]
  gateRejections?: number
}

const verificationLabels: Record<string, { text: string; tone: string }> = {
  passed: { text: '加工核验通过', tone: 'met' },
  warnings: { text: '加工核验通过（有提示）', tone: 'warning' },
  unverified: { text: '加工核验未通过，结论未经验证', tone: 'critical' },
  failed: { text: '加工核验未通过', tone: 'critical' },
}

const levelLabels: Record<string, string> = { polish: '润色断言', agent: 'Agent 自声明断言', none: '无断言' }

const assertionLabels: Record<string, string> = {
  passed: '通过', failed: '未通过', not_applicable: '无法检查', unchecked: '未检查',
}

/**
 * Shows whether the processing behind a conclusion passed the platform's
 * checks: the overall status, any failures and warnings, and each rule's
 * implementations and assertion outcomes.
 */
export function VerificationSummary({ report }: { report: ProcessingVerification }) {
  const label = verificationLabels[report.status] ?? { text: report.status, tone: 'info' }
  const checked = report.rules.reduce((sum, rule) => sum + (rule.assertions?.length ?? 0), 0)
  const passed = report.rules.reduce((sum, rule) => sum + (rule.assertions?.filter(a => a.status === 'passed').length ?? 0), 0)
  return <details className="rule-flow-disclosure" open={report.status === 'unverified' || undefined}>
    <summary><span className={`badge verify-${label.tone}`}>{label.text}</span>
      {' '}{report.rules.length} 条逻辑规则 · 断言 {passed}/{checked} 通过
      {report.gateRejections ? ` · 退回修正 ${report.gateRejections} 次` : ''}</summary>
    <div className="processed-datasets">
      {!!report.failures?.length && <section className="processed-dataset">
        <strong>未通过（{report.failures.length}）</strong>
        <ul className="rule-flow-notes">{report.failures.map((item, i) => <li key={i}>{item.message}</li>)}</ul>
      </section>}
      {!!report.warnings?.length && <section className="processed-dataset">
        <strong>提示（{report.warnings.length}）</strong>
        <ul className="rule-flow-notes">{report.warnings.map((item, i) => <li key={i}>{item.message}</li>)}</ul>
      </section>}
      <ol className="processed-dataset-steps">{report.rules.map(rule => <li key={rule.ruleRef}>
        <span className="processed-step-op">{rule.ruleRef}</span>
        <span className="processed-step-text">{rule.title}
          {rule.implementations?.length ? `（由 ${rule.implementations.join('、')} 实现）` : !rule.waivers?.length ? '（未实现）' : ''}
          {rule.waivers?.map((w, i) => <span key={i} className="muted">（{w.datasetId ? `${w.datasetId} ` : ''}无需加工：{w.reason}）</span>)}</span>
        <span className="processed-step-rule">{levelLabels[rule.level] ?? rule.level}</span>
        {!!rule.assertions?.length && <ul className="rule-flow-notes verification-assertions">{rule.assertions.map((item, i) => <li key={i}>
          <span className={`badge verify-${item.status === 'passed' ? 'met' : item.status === 'failed' ? 'critical' : 'muted'}`}>{assertionLabels[item.status] ?? item.status}</span>
          {' '}{item.description}{item.processed ? ` · ${item.processed}` : ''}{item.detail ? `：${item.detail}` : ''}
        </li>)}</ul>}
      </li>)}</ol>
    </div>
  </details>
}
