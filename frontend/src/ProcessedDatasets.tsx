import { textValue } from './api'
import { TableScroll } from './ui'

/** One step of a processed dataset, as recorded when the platform executed the design. */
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
  supersededBy?: string
  /** 设计中的角色：交付的输出或中间结果；没有加工设计的旧记录为空。 */
  role?: 'output' | 'intermediate'
  source: string
  sourceName?: string
  partial?: boolean
  /** "downgraded" when a SQL step built the dataset: rows carry no row-level lineage. */
  trust?: string
  rowCount: number
  truncated?: boolean
  columns: { field: string; label?: string; type?: string }[]
  steps: ProcessedStep[]
  rows: Record<string, unknown>[]
  rowSources?: number[][]
  /** Per row: rows of other source datasets that join steps took fields from. */
  rowJoinedSources?: (Record<string, number[]> | null)[]
  joinedNames?: Record<string, string>
}

/** Formats one row's lineage: its own source rows, then any joined datasets. */
function lineageText(dataset: ProcessedDataset, index: number): string {
  const sources = dataset.rowSources?.[index] ?? []
  const parts = sources.length ? [`${dataset.source}: ${sources.join('、')}`] : []
  for (const [id, rows] of Object.entries(dataset.rowJoinedSources?.[index] ?? {})) {
    if (rows.length) parts.push(`${id}: ${rows.join('、')}`)
  }
  return parts.join('；') || '—'
}

const opLabels: Record<string, string> = {
  filter: '筛选',
  derive: '派生字段',
  aggregate: '分组汇总',
  sort: '排序',
  select: '选取字段',
  limit: '截取',
  join: '关联',
  window: '窗口计算',
  compare_period: '同比环比',
  pivot: '行转列',
  custom: '自订算子',
  sql: 'SQL',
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
      return `保留前 ${textValue(d.count)} 行${d.tied ? `，另有 ${textValue(d.tied)} 行与最后一名并列，未保留` : ''}`
    case 'window': {
      const parts = list(d.partitionBy).map(textValue).join('、')
      const fns = list(d.windows).map(w => textValue((w as Record<string, unknown>).alias)).join('、')
      return `${parts ? `按 ${parts} 分区，` : ''}新增 ${fns}`
    }
    case 'compare_period':
      return `按 ${textValue(d.period)} 计算${d.mode === 'yoy' ? '同比' : '环比'}（${list(d.fields).map(textValue).join('、')}），匹配到基期 ${textValue(d.matched)} 行`
    case 'pivot':
      return `按 ${list(d.groupBy).map(textValue).join('、')} 分组，把「${textValue(d.pivot)}」展开为 ${list(d.columns).length} 列`
    case 'custom':
      return `使用「${textValue(d.name) || textValue(d.operator)}」v${textValue(d.version)}${list(d.steps).length ? `，依次执行 ${list(d.steps).length} 步` : ''}`
    case 'sql':
      return `SQL 查询得到 ${textValue(d.rows)} 行（结果无逐行血缘，信任降级）`
    case 'join': {
      const fields = Object.values((d.fields ?? {}) as Record<string, unknown>).map(textValue).join('、')
      const keys = list(d.on).map(k => {
        const key = k as Record<string, unknown>
        return key.left === key.right ? textValue(key.left) : `${textValue(key.left)}=${textValue(key.right)}`
      }).join('、')
      return `按 ${keys} 关联 ${textValue(d.with)}，带入 ${fields}；匹配 ${textValue(d.matchedRows)} 行，未匹配 ${textValue(d.unmatchedRows)} 行`
    }
    default:
      return ''
  }
}

function ProcessedDatasetCard({ dataset }: { dataset: ProcessedDataset }) {
  // 仅对接口声明为数值的结果列右对齐，证据编号和原始值保持原样。
  const columnClass = (type?: string) => type === 'integer' || type === 'decimal' ? 'numeric' : undefined
  const shown = dataset.rows.slice(0, PREVIEW_ROWS)
  const source = dataset.input === dataset.source ? dataset.source : `${dataset.input}（源自 ${dataset.source}）`
  return <section className="processed-dataset" aria-label={dataset.name}>
    <header className="processed-dataset-head">
      <strong>{dataset.id} · {dataset.name}</strong>
      <small>输入 {source} · 结果 {dataset.rowCount} 行{dataset.partial ? ' · 基于局部数据' : ''}
        {dataset.trust === 'downgraded' ? ' · SQL 生成，信任降级' : ''}
        {dataset.supersededBy ? ` · 已被 ${dataset.supersededBy} 替换，不参与核验` : ''}</small>
    </header>
    <ol className="processed-dataset-steps">{dataset.steps.map(step => <li key={step.index}>
      <span className="processed-step-op">{opLabels[step.op] ?? step.op}</span>
      {step.ruleRef && <span className="processed-step-rule">{step.ruleRef}</span>}
      <span className="processed-step-text">{describeStep(step)}{step.note ? `（${step.note}）` : ''}</span>
      <span className="processed-step-rows">{step.inputRows} → {step.outputRows} 行</span>
    </li>)}</ol>
    {shown.length > 0 && <TableScroll label={`${dataset.name} 加工结果`}><table>
      <thead><tr>
        <th scope="col" className="numeric">#</th>
        {dataset.columns.map(column => <th key={column.field} scope="col" className={columnClass(column.type)}>{column.label || column.field}</th>)}
        <th scope="col">来源行</th>
      </tr></thead>
      <tbody>{shown.map((row, index) => {
        return <tr key={index}>
          <td className="numeric">{index + 1}</td>
          {dataset.columns.map(column => <td key={column.field} className={columnClass(column.type)}>{textValue(row[column.field]) || '—'}</td>)}
          <td>{lineageText(dataset, index)}</td>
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
  /** For statement results: the object the statement is about. */
  object?: string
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
    /** Statement checks of the submitted conclusion (wording, figures, order). */
    statements?: AssertionResult[]
  }[]
  gateRejections?: number
  /** Processed datasets built by SQL steps (no row lineage). */
  downgraded?: number
  coverage?: {
    rules: number; implemented: number; waived: number; unimplemented: number
    withAssertions: number; assertions: number; passed: number
    statements: number; statementsPassed: number
    applicableRows: number; coveredRows: number
  }
}

const verificationLabels: Record<string, { text: string; tone: string }> = {
  passed: { text: '加工核验通过', tone: 'met' },
  warnings: { text: '加工核验通过（有提示）', tone: 'warning' },
  unverified: { text: '加工核验未通过，结论未经验证', tone: 'critical' },
  failed: { text: '加工核验未通过', tone: 'critical' },
}

const levelLabels: Record<string, string> = { polish: '润色时生成的核对项', agent: '智能体补充的核对项', none: '没有核对项' }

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
  const statements = report.rules.reduce((sum, rule) => sum + (rule.statements?.length ?? 0), 0)
  const statementsPassed = report.rules.reduce((sum, rule) => sum + (rule.statements?.filter(a => a.status === 'passed').length ?? 0), 0)
  return <details className="rule-flow-disclosure" open={report.status === 'unverified' || undefined}>
    <summary><span className={`badge verify-${label.tone}`}>{label.text}</span>
      {' '}{report.rules.length} 条规则{checked > 0 ? ` · 核对项 ${passed}/${checked} 通过` : ''}
      {statements > 0 ? ` · 表述 ${statementsPassed}/${statements} 符合` : ''}
      {report.gateRejections ? ` · 交付前已自动修正 ${report.gateRejections} 次` : ''}</summary>
    <div className="processed-datasets">
      {report.coverage && <section className="processed-dataset">
        <strong>规则覆盖</strong>
        <ul className="rule-flow-notes">
          <li>规则 {report.coverage.rules} 条：已实现 {report.coverage.implemented}，说明无需加工 {report.coverage.waived}，未实现 {report.coverage.unimplemented}</li>
          <li>有核对项的规则 {report.coverage.withAssertions} 条，核对项 {report.coverage.passed}/{report.coverage.assertions} 通过
            {report.coverage.statements > 0 ? `，表述 ${report.coverage.statementsPassed}/${report.coverage.statements} 符合` : ''}</li>
          {report.coverage.applicableRows > 0 && <li>规则适用的源数据 {report.coverage.applicableRows} 行，加工实际使用 {report.coverage.coveredRows} 行（{Math.round(report.coverage.coveredRows / report.coverage.applicableRows * 100)}%）</li>}
          {!!report.downgraded && <li>{report.downgraded} 个加工结果由 SQL 生成，无法逐行追溯，相关规则未做逐行核对</li>}
        </ul>
      </section>}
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
        {!!rule.statements?.length && <ul className="rule-flow-notes verification-assertions">{rule.statements.map((item, i) => <li key={`s${i}`}>
          <span className={`badge verify-${item.status === 'passed' ? 'met' : item.status === 'failed' ? 'critical' : 'muted'}`}>{item.status === 'passed' ? '表述符合' : item.status === 'failed' ? '表述不符' : assertionLabels[item.status] ?? item.status}</span>
          {' '}{item.object ? `${item.object} · ` : ''}{item.description}{item.detail ? `：${item.detail}` : ''}
        </li>)}</ul>}
      </li>)}</ol>
    </div>
  </details>
}

type NumberFinding = { path: string; text: string; context: string; source?: string }

/** Reconciliation of a conclusion's figures against what the execution processed, queried or computed. */
export type NumberCheck = {
  mode: 'audit' | 'enforce' | string
  status: 'passed' | 'unmatched' | 'unverified' | string
  total: number
  matched: number
  unmatched?: NumberFinding[]
  /** 有出处但用在了错误对象上的数字，source 说明原因。 */
  misattributed?: NumberFinding[]
  /** 占比对应不到总数、需要写明基数的数字。 */
  unclear?: NumberFinding[]
  traced?: NumberFinding[]
  rejections?: number
}

const numberCheckLabels: Record<string, { text: string; tone: string }> = {
  passed: { text: '数字全部可溯源', tone: 'met' },
  unmatched: { text: '存在无法溯源的数字', tone: 'warning' },
  unverified: { text: '数字未完全验证', tone: 'critical' },
}

/**
 * Shows how many figures in the conclusion trace back to a processed dataset,
 * query result or compute result, lists the ones that do not (with their
 * surrounding text), and lets reviewers expand each traced figure's source.
 */
export function NumberCheckSummary({ check }: { check: NumberCheck }) {
  const label = numberCheckLabels[check.status] ?? { text: check.status, tone: 'info' }
  const rate = check.total ? Math.round(check.matched / check.total * 1000) / 10 : 100
  return <details className="rule-flow-disclosure" open={check.status !== 'passed' || undefined}>
    <summary><span className={`badge verify-${label.tone}`}>{label.text}</span>
      {' '}数字溯源 {check.matched}/{check.total}（{rate}%）
      {check.mode === 'audit' ? ' · 审计模式' : ''}{check.rejections ? ` · 交付前已自动修正 ${check.rejections} 次` : ''}</summary>
    <div className="processed-datasets">
      {!!check.unmatched?.length && <section className="processed-dataset">
        <strong>无法溯源（{check.total - check.matched}）</strong>
        <ul className="rule-flow-notes">{check.unmatched.map((item, i) => <li key={i}>
          <span className="badge verify-warning">{item.text}</span> {item.context}
        </li>)}</ul>
      </section>}
      {!!check.misattributed?.length && <section className="processed-dataset">
        <strong>与所说对象不符（{check.misattributed.length}）</strong>
        <ul className="rule-flow-notes">{check.misattributed.map((item, i) => <li key={i}>
          <span className="badge verify-critical">{item.text}</span> {item.context}<span className="muted"> ← {item.source}</span>
        </li>)}</ul>
      </section>}
      {!!check.unclear?.length && <section className="processed-dataset">
        <strong>占比基数不清（{check.unclear.length}）</strong>
        <ul className="rule-flow-notes">{check.unclear.map((item, i) => <li key={i}>
          <span className="badge verify-warning">{item.text}</span> {item.context}<span className="muted"> ← {item.source}</span>
        </li>)}</ul>
      </section>}
      {!!check.traced?.length && <details className="processed-dataset">
        <summary>已溯源（{check.matched}）</summary>
        <ul className="rule-flow-notes">{check.traced.map((item, i) => <li key={i}>
          <span className="badge verify-met">{item.text}</span> {item.context}
          <span className="muted"> ← {item.source}</span>
        </li>)}</ul>
      </details>}
    </div>
  </details>
}

/** 编排时由另一个智能体只依据规则再算一遍，与本链结果的比较。 */
export type ChainRecompute = {
  status: 'agree' | 'partial' | 'differ' | 'notrun' | 'nothing' | string
  compared: number
  uncompared?: string[]
  differences?: { ruleRef: string; measure: string; object?: string; current: string; independent: string }[]
  notes?: string
  millis: number
}

const chainRecomputeLabels: Record<string, { text: string; tone: string }> = {
  agree: { text: '独立重算一致', tone: 'met' },
  partial: { text: '独立重算仅部分指标可比', tone: 'warning' },
  differ: { text: '独立重算结果不同', tone: 'warning' },
  notrun: { text: '独立重算未完成', tone: 'info' },
  nothing: { text: '独立重算无可比结果', tone: 'info' },
}

/** 列出两次编排结果不同的指标与对象。不同通常说明规则有两种理解，由作者确认口径后修改规则。 */
export function ChainRecomputeSummary({ check }: { check: ChainRecompute }) {
  // 旧记录仅以已比较的指标定状态，须同时看未覆盖的数量。
  const status = check.status === 'agree' && check.uncompared?.length ? 'partial' : check.status
  const label = chainRecomputeLabels[status] ?? { text: check.status, tone: 'info' }
  return <details className="rule-flow-disclosure" open={check.status === 'differ' || undefined}>
    <summary><span className={`badge verify-${label.tone}`}>{label.text}</span>
      {' '}{check.compared} 项指标一致{check.differences?.length ? ` · ${check.differences.length} 处不同` : ''}
      {check.uncompared?.length ? ` · ${check.uncompared.length} 项无对应结果` : ''}</summary>
    {!!check.differences?.length && <div className="table-scroll"><table>
      <thead><tr><th>规则</th><th>指标</th><th>对象</th><th>本次编排</th><th>独立重算</th></tr></thead>
      <tbody>{check.differences.map((item, i) => <tr key={i}><td>{item.ruleRef}</td><td>{item.measure}</td><td>{item.object || '—'}</td><td>{item.current}</td><td>{item.independent}</td></tr>)}</tbody>
    </table></div>}
    <ul className="rule-flow-notes">
      {!!check.differences?.length && <li>独立重算也可能有误，平台不判断哪边正确。请对照规则确认口径；规则有两种理解时，写得更明确后重新编排。</li>}
      {check.notes && <li>独立重算的说明：{check.notes}</li>}
      {!!check.uncompared?.length && <li className="muted">无对应结果：{check.uncompared.join('、')}</li>}
    </ul>
  </details>
}

/** 交付前对「最高」「唯一」「均高于」等比较用语的核对与修正结果。 */
export type ClaimCheck = {
  status: 'passed' | 'unverified' | 'incomplete' | string
  checked: number
  skipped?: number
  corrected?: number
  /** 交付前发现不成立的用语与数据依据。 */
  found?: string[]
  remaining?: string[]
  note?: string
  millis: number
}

const claimCheckLabels: Record<string, { text: string; tone: string }> = {
  passed: { text: '比较用语已核对', tone: 'met' },
  unverified: { text: '比较用语与数据不符', tone: 'critical' },
  incomplete: { text: '比较用语未核对完', tone: 'warning' },
}

/** 显示核对了多少处比较用语、修正了几处，以及仍不成立的用语与数据依据。 */
export function ClaimCheckSummary({ check }: { check: ClaimCheck }) {
  // 已保存的旧结论也按实际漏核、未修正情况显示。
  const status = check.remaining?.length ? 'unverified' : check.status === 'passed' && (check.skipped || check.note) ? 'incomplete' : check.status
  const label = claimCheckLabels[status] ?? { text: check.status, tone: 'info' }
  return <details className="rule-flow-disclosure" open={status !== 'passed' || undefined}>
    <summary><span className={`badge verify-${label.tone}`}>{label.text}</span>
      {' '}按数据计算 {check.checked} 处{check.skipped ? ` · ${check.skipped} 处无法用本次数据核对` : ''}
      {check.corrected ? ` · 已修正 ${check.corrected} 段文字` : ''}</summary>
    <ul className="rule-flow-notes">
      {check.note && <li>{check.note}</li>}
      {check.remaining?.map((item, i) => <li key={i}>仍不成立：{item}</li>)}
      {!!check.corrected && !check.remaining?.length && check.found?.map((item, i) => <li key={i}>已修正：{item}</li>)}
      <li className="muted">用时 {(check.millis / 1000).toFixed(1)} 秒</li>
    </ul>
  </details>
}

/** One figure of the conclusion as the independent recompute saw and checked it. */
type RecomputeClaim = {
  id: string
  location: string
  text: string
  displayed: string
  status: 'matched' | 'mismatched' | 'disputed' | 'upheld' | 'threshold' | 'unresolved' | 'unchecked' | string
  recomputed?: string
  sql?: string
  note?: string
  dispute?: string
  /** Set when the result was recomputed for an earlier wording of the sentence (claim id). */
  reusedFrom?: string
  /** Arbitration of a disputed figure: which side follows the rules, why, and the SQL that shows it. */
  verdict?: 'conclusion' | 'recompute' | 'undetermined' | string
  verdictReason?: string
  verdictSql?: string
}

/** Comparison of the conclusion's figures with an independent recomputation from the rules and raw data. */
export type RecomputeCheck = {
  mode: 'audit' | 'enforce' | string
  status: 'passed' | 'partial' | 'mismatched' | 'disputed' | 'unverified' | 'skipped' | string
  /** Figures in the conclusion; total is how many were selected for recompute. */
  figures?: number
  total: number
  matched: number
  mismatched: number
  thresholds?: number
  disputed?: number
  /** Disputed figures that arbitration found right. */
  upheld?: number
  unchecked?: number
  runs: number
  arbitrations?: number
  rejections?: number
  notes?: string[]
  claims: RecomputeClaim[]
}

const recomputeLabels: Record<string, { text: string; tone: string }> = {
  passed: { text: '独立重算一致', tone: 'met' },
  partial: { text: '独立重算部分覆盖', tone: 'info' },
  mismatched: { text: '独立重算存在差异', tone: 'warning' },
  disputed: { text: '独立重算存在争议', tone: 'warning' },
  unverified: { text: '独立重算未通过', tone: 'critical' },
  skipped: { text: '未执行独立重算', tone: 'info' },
}

const recomputeClaimLabels: Record<string, { text: string; tone: string }> = {
  matched: { text: '一致', tone: 'met' },
  mismatched: { text: '不一致', tone: 'critical' },
  disputed: { text: '有争议', tone: 'warning' },
  upheld: { text: '仲裁维持', tone: 'met' },
  threshold: { text: '规则阈值', tone: 'info' },
  unresolved: { text: '无法推导', tone: 'info' },
  unchecked: { text: '未核对', tone: 'info' },
}

const verdictLabels: Record<string, string> = {
  conclusion: '结论正确',
  recompute: '重算正确，结论须修正',
  undetermined: '规则不足以判定',
}

/**
 * Shows how the conclusion's figures compare with an independent recompute:
 * a separate agent derived each masked figure from the rules and raw data with
 * SQL. Disagreements and disputes are listed first and open by default; each
 * claim can be expanded to see the recompute SQL and its stated basis.
 */
export function RecomputeSummary({ check }: { check: RecomputeCheck }) {
  const label = recomputeLabels[check.status] ?? { text: check.status, tone: 'info' }
  const order = ['mismatched', 'disputed', 'upheld', 'unresolved', 'unchecked', 'matched', 'threshold']
  const claims = [...check.claims].sort((a, b) => order.indexOf(a.status) - order.indexOf(b.status))
  return <details className="rule-flow-disclosure" open={(check.status !== 'passed' && check.status !== 'skipped') || undefined}>
    <summary><span className={`badge verify-${label.tone}`}>{label.text}</span>
      {' '}独立重算 {check.matched + (check.upheld ?? 0)}/{check.total - (check.thresholds ?? 0)} 一致
      {check.figures && check.figures > check.total ? ` · 覆盖 ${check.total}/${check.figures} 个数字` : ''}
      {check.thresholds ? ` · 规则阈值 ${check.thresholds}` : ''}
      {check.mismatched ? ` · 差异 ${check.mismatched}` : ''}{check.disputed ? ` · 争议 ${check.disputed}` : ''}
      {check.upheld ? ` · 仲裁维持 ${check.upheld}` : ''}
      {check.mode === 'audit' ? ' · 审计模式' : ''}{check.rejections ? ` · 交付前已自动修正 ${check.rejections} 次` : ''}</summary>
    <div className="processed-datasets">
      {!!check.notes?.length && <ul className="rule-flow-notes">{check.notes.map((note, i) => <li key={i} className="muted">{note}</li>)}</ul>}
      {!!claims.length && <ul className="rule-flow-notes">{claims.map(claim => {
        const tone = recomputeClaimLabels[claim.status] ?? { text: claim.status, tone: 'info' }
        return <li key={claim.id}>
          <span className={`badge verify-${tone.tone}`}>{claim.id} {tone.text}</span>
          {' '}{claim.location}：结论 <strong>{claim.displayed}</strong>
          {claim.recomputed !== undefined && <> · 重算 <strong>{claim.recomputed}</strong></>}
          {claim.reusedFrom && <> · 沿用改写前 {claim.reusedFrom} 的重算</>}
          <div className="muted">{claim.text}</div>
          {claim.dispute && <div>主分析的争议理由：{claim.dispute}</div>}
          {claim.verdict && <div>仲裁：{verdictLabels[claim.verdict] ?? claim.verdict}{claim.verdictReason ? `——${claim.verdictReason}` : ''}</div>}
          {claim.verdictSql && <details>
            <summary className="muted">仲裁依据 SQL</summary>
            <pre className="recompute-sql">{claim.verdictSql}</pre>
          </details>}
          {(claim.sql || claim.note) && <details>
            <summary className="muted">重算口径</summary>
            {claim.note && <div>{claim.note}</div>}
            {claim.sql && <pre className="recompute-sql">{claim.sql}</pre>}
          </details>}
        </li>
      })}</ul>}
    </div>
  </details>
}
