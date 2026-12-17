import { ClipboardCheck } from 'lucide-react'
import { useEffect, useRef, useState } from 'react'
import { admin, type JsonObject } from './api'
import { Button, ErrorNotice, TableScroll } from './ui'
import { BindingReport, type ChainBinding } from './ChainParameters'
import { OperatorReview, type OperatorPlan } from './OperatorReview'

/** 只接收服务端解析的业务说明。规则按稳定编号追踪，界面统一显示业务名称。 */
export type RuleReview = {
  digest: string
  pilot?: 'retail' | 'domestic' | 'overseas'
  unitVersion: number
  source: 'optimized' | 'draft'
  datasets: Record<string, string>
  changes?: string[]
  rules: {
    ruleId: string
    kind: 'logic' | 'style'
    name: string
    instruction: string
    applied: string[]
    excluded?: string[]
    notSelected?: string[]
    steps: { instruction: string; datasetIds: string[]; fieldBindings?: { datasetId: string; term: string; aggregation?: string }[] }[]
  }[]
}

const operations: Record<string, string> = {
  sum: '合计', avg: '平均', rows: '记录数', count: '计数', distinct: '去重计数',
  min: '最小值', max: '最大值', median: '中位数',
}

/** 展示本次发布实际采用的范围、执行说明及变更。筛选只影响阅读，不更改提交的候选。 */
export function RuleScopeReview({ review, confirmed, disabled, onConfirm, path, csrf, draftRevision, config, onVerified }: ReviewRequest & {
  confirmed: boolean; disabled: boolean; onConfirm: (checked: boolean) => void
}) {
  const [filter, setFilter] = useState('')
  const datasets = Object.entries(review.datasets)
  // 同名数据集仍可能具有不同筛选条件，按单元中的身份区分，避免同名误认。
  const name = (id: string) => {
    const label = review.datasets[id]
    return datasets.some(([other, value]) => value === label && other !== id) ? label + '（' + id + '）' : label
  }
  const names = (ids: string[]) => ids.map(name).join('、')
  const rows = filter ? review.rules.filter(rule => rule.applied.includes(filter)) : review.rules
  return <section className="rule-scope-review" aria-label="核对规则口径">
    <header>
      <div>
        <h3><ClipboardCheck size={20} aria-hidden />核对规则口径</h3>
        <p>分析单元 v{review.unitVersion} · {datasets.length} 个数据集 · {review.rules.length} 条启用规则</p>
      </div>
      <span>{review.source === 'optimized' ? '采用润色后的规则' : '采用原始规则'}</span>
    </header>
    {review.changes?.length ? <details open>
      <summary>与上版相比有 {review.changes.length} 项变化</summary>
      <ul>{review.changes.map((change, index) => <li key={index}>{change}</li>)}</ul>
    </details> : null}
    <label className="review-filter">按数据集查看
      <select value={filter} onChange={event => setFilter(event.target.value)}>
        <option value="">全部规则</option>
        {datasets.map(([id]) => <option key={id} value={id}>{name(id)}</option>)}
      </select>
      <small aria-live="polite">显示 {rows.length} 条</small>
    </label>
    <div className="review-rows">
      {rows.length === 0 && <p>没有启用的规则适用于这个数据集。</p>}
      {rows.map(rule => <article key={rule.ruleId}>
        <h4><span>{rule.kind === 'logic' ? '计算与判断' : '展示方式'}</span>{rule.name}</h4>
        <p>适用于 {names(rule.applied)}</p>
        {!!rule.excluded?.length && <p className="review-excluded">明确排除 {names(rule.excluded)}</p>}
        {!!rule.notSelected?.length && <p className="review-muted">未选用 {names(rule.notSelected)}</p>}
        {rule.steps.map((step, index) => <div className="review-instruction" key={index}>
          {rule.steps.length > 1 && <strong>{names(step.datasetIds)}</strong>}
          <p>{step.instruction}</p>
          {step.fieldBindings?.map((binding, i) => <small key={i}>{name(binding.datasetId)} · {binding.term}
            {binding.aggregation && operations[binding.aggregation] ? ' · ' + operations[binding.aggregation] : ''}</small>)}
        </div>)}
        {(rule.steps.length !== 1 || rule.steps[0].instruction !== rule.instruction) &&
          <details><summary>对照原始要求</summary><p>{rule.instruction}</p></details>}
      </article>)}
    </div>
    <RuleTrial {...{ review, path, csrf, draftRevision, disabled, config, onVerified, confirmed, onConfirm }} />
  </section>
}

type ReviewRequest = {
  review: RuleReview; path: string; draftRevision: number; csrf: string; config?: JsonObject
  onVerified: (digest?: string) => void
}
type Candidate = { operators?: OperatorPlan | null; parameters?: Record<string, { name: string; type: string; shape?: string; required?: boolean; min?: number; max?: number }>; candidateDigest: string; summary: string; checks: string[]; roles: number }
type Trial = {
  bindings?: ChainBinding[]
  operators?: { reads: number; pages: number; batches: number; rows: number; groups: number; sqlBlocks: number; millis: number } | null
  verifiedDigest: string
  rows: { name: string; period?: string; values: string[]; rate: string; notice: string; tone: string }[]
  /** 明细输出的试算结果：只返回前 20 行，total 为完整行数。 */
  tables?: { label: string; columns: string[]; rows: string[][]; total: number }[]
}

/** 第一次只核对口径，第二次结合真实试算确认。任何输入变化都撤销后续许可。 */
function RuleTrial({ review, path, draftRevision, csrf, disabled, config, onVerified, confirmed, onConfirm }: ReviewRequest & {
  disabled: boolean; confirmed: boolean; onConfirm: (approved: boolean) => void
}) {
  const stores = review.pilot === 'retail'
  const [period, setPeriod] = useState('2026-11')
  const overseas = review.pilot === 'overseas'
  const [scope, setScope] = useState(stores ? '华东' : overseas ? 'OVS0102' : 'BU01')
  const [candidate, setCandidate] = useState<Candidate>()
  const [active, setActive] = useState(0)
  const [editing, setEditing] = useState<number>()
  const [params, setParams] = useState<Record<string, string>>({})
  const [approved, setApproved] = useState(false)
  const [result, setResult] = useState<Trial>()
  const [history, setHistory] = useState<{ plan: Candidate; trial?: Trial; params: typeof params }[]>([])
  const previous = history.at(-1)
  const [busy, setBusy] = useState('')
  const [error, setError] = useState<unknown>()
  const request = useRef<AbortController | null>(null)
  useEffect(() => () => request.current?.abort(), [])

  /** 修改和撤销均不复用已验证摘要，保留的试算只供人对照。 */
  function clearApproval() {
    setApproved(false)
    setError(undefined)
    setResult(undefined)
    onVerified(undefined)
    onConfirm(false)
  }

  /** 重新编制时丢弃本次会话的所有分支和参数。 */
  function reset() {
    setParams({})
    setCandidate(undefined)
    setEditing(undefined)
    setActive(0)
    setHistory([])
    clearApproval()
  }

  /** 退回上一份服务端封存的候选，下一次试算仍须复核授权和依赖。 */
  function undo() {
    if (!previous || request.current) return
    void submit('adjust')
  }

  /** 只把候选摘要交回服务端，不传 SQL 和计算结果。关闭弹窗后忽略晚到的响应。 */
  async function submit(step: 'compile' | 'verify' | 'adjust' | 'register' | 'retire', edit?: JsonObject) {
    if (request.current || (step === 'verify' && (!approved || !candidate || editing !== undefined))) return
    const controller = new AbortController()
    request.current = controller
    setBusy(step)
    if (step === 'compile') reset()
    if (step === 'adjust' || step === 'register' || step === 'retire') clearApproval()
    setError(undefined)
    try {
      const trialParams = Object.fromEntries(Object.entries(params).filter(([k, v]) => candidate?.parameters?.[k] && v.trim()).map(([k, v]) => {
        const spec = candidate?.parameters?.[k]
        // 十进制保留原始精度。错误的布尔和整数输入不能悄悄变成 false 或 null。
        const convert = (x: string) => {
          if (spec?.type === 'integer' && /^-?\d+$/.test(x) && Number.isSafeInteger(Number(x))) return Number(x)
          if (spec?.type === 'boolean' && ['true','false'].includes(x)) return x === 'true'
          return x
        }
        if (spec?.shape === 'range') return [k, JSON.parse(v)]
        return [k, spec?.shape === 'list' ? v.split(/[,，]/).map(x => convert(x.trim())) : convert(v.trim())]
      }))
      const body = { draftRevision, ruleReviewDigest: review.digest, config,
        ...(step === 'register' ? { candidateDigest: candidate?.candidateDigest, verifiedDigest: result?.verifiedDigest } : {}),
        ...(step === 'retire' ? { candidateDigest: candidate?.candidateDigest, retire: edit } : {}),
        ...(review.pilot ? { period, scope } : {}), ...(step === 'verify' ? { candidateDigest: candidate?.candidateDigest, params: trialParams } : {}),
        ...(step === 'adjust' ? { candidateDigest: candidate?.candidateDigest, ...(edit ? { edit } : { undo: true }) } : {}) }
      const options = { method: 'POST', csrf, signal: controller.signal, body }
      if (step !== 'verify') {
        const plan = await admin<Candidate>(path + '/rule-' + step, options)
        if (!controller.signal.aborted) {
          if (step === 'adjust' && candidate) {
            setActive(edit?.fork ? (plan.operators?.metrics.length ?? 1) - 1 : Number(edit?.metric ?? 0))
            if (previous && !edit) {
              setHistory(history.slice(0, -1))
              setParams(previous.params)
            } else {
              setHistory([...history, { plan: candidate, trial: result, params }])
            }
          }
          setEditing(undefined)
          setCandidate(plan)
        }
      } else {
        const trial = await admin<Trial>(path + '/rule-verify', options)
        if (!controller.signal.aborted) {
          setResult(trial)
          if (!candidate?.operators?.draft) onVerified(trial.verifiedDigest)
        }
      }
    } catch (problem) {
      if (!controller.signal.aborted) setError(problem)
    } finally {
      request.current = null
      if (!controller.signal.aborted) setBusy('')
    }
  }

  return <section className="review-trial" aria-label="试点数据核对">
    <h4>第一步 · 核对计算口径</h4>
    <p className="review-muted">两个 AI 角色分别独立解读规则。{review.pilot ? '本次选择的月份和范围将随版本固定。' : '核对计算方式与例外后，再用授权数据试算。'}审核结果保留 30 分钟。</p>
    <div className="trial-controls">
      {review.pilot && <>
        <label>月份<select value={period} disabled={!!busy || disabled} onChange={e => { reset(); setPeriod(e.target.value) }}>
          <option value="2026-11">2026 年 11 月</option><option value="2026-10">2026 年 10 月</option>
        </select></label>
        <label>{stores ? '大区' : '产业'}<select value={scope} disabled={!!busy || disabled || (!stores && !overseas)} onChange={e => { reset(); setScope(e.target.value) }}>
          {stores ? ['华东', '华南', '华北'].map(region => <option key={region}>{region}</option>) : overseas ? ['OVS0102','OVS0103','OVS0105','OVS0107'].map(parent => <option key={parent}>{parent}</option>) : <option value="BU01">智家国内</option>}
        </select></label>
      </>}
      <Button disabled={!!busy || disabled || editing !== undefined} busy={busy === 'compile'} onClick={() => void submit('compile')}>{busy === 'compile' ? '正在独立编制…' : candidate ? '重新编制' : '编制计算方案'}</Button>
    </div>
    {candidate && <>
      <article><p>{candidate.summary}</p><ul>{candidate.checks.map((check, index) => <li key={index}>{check}</li>)}</ul></article>
      {candidate.operators && <OperatorReview key={candidate.candidateDigest} plan={candidate.operators} disabled={!!busy || disabled} active={active}
        editing={editing} error={error} onEditing={index => { clearApproval(); setEditing(index) }}
        onRetire={ref => void submit('retire', ref)}
        onApply={edit => void submit('adjust', edit)} onUndo={previous ? undo : undefined} />}
      {busy === 'adjust' && <small aria-live="polite">正在生成并校验算子链…</small>}
      {previous && <details className="operator-before">
        <summary>对照上次口径{previous.trial ? '与试算' : ''}</summary>
        <ul>{previous.plan.checks.map((check, i) => <li key={i}>{check}</li>)}</ul>
        {previous.trial && <>
          <p>上次 {previous.trial.rows.length} 项{result && ' · 本次 ' + result.rows.length + ' 项'}。两次独立取数，来源数据可能变化。</p>
          <ul>{previous.trial.rows.map((row, i) => <li key={i}>{row.values.join(' · ')} {row.name} {row.period} · {row.rate} {row.notice}</li>)}</ul>
        </>}
      </details>}
      {Object.entries(candidate.parameters ?? {}).map(([key, p]) => <label key={key} className="review-filter">
        试算参数 · {p.name}{p.required ? '（必填）' : ''}{p.min !== undefined && p.max !== undefined && ' · '+p.min+' 至 '+p.max}
        <input type={p.type === 'date' && !p.shape ? 'date' : 'text'} disabled={!!busy || disabled || approved}
          placeholder={p.shape === 'range' ? '{"min":"1","max":"10"}' : p.shape === 'list' ? '多个值以逗号分隔' : p.type === 'boolean' ? 'true 或 false' : '留空采用默认设置'}
          value={params[key] ?? ''} onChange={e => setParams({ ...params, [key]: e.target.value })} />
      </label>)}
      <label className="review-confirm"><input type="checkbox" checked={approved} disabled={disabled || !!busy || editing !== undefined}
        onChange={e => { setApproved(e.target.checked); onConfirm(false); onVerified(undefined); setResult(undefined) }} />
        我已核对计算方式和例外条件，同意试算</label>
      {approved && <h4>第二步 · 核对试算结果</h4>}
      {approved && !result && <Button disabled={!!busy || disabled} busy={busy === 'verify'} onClick={() => void submit('verify')}>{busy ? '正在核对…' : '试算并核对'}</Button>}
    </>}
    {editing === undefined && <ErrorNotice error={error} />}
    {result && <div className="trial-results">
      <strong role="status">{result.rows.length} 项结果核对一致 · {stores ? '门店明细' : review.pilot ? '预算月报' : '指标试算'}</strong>
      <BindingReport bindings={result.bindings}/>
      {result.operators && <p className="operator-stats">扫描 {result.operators.reads} 个数据集{result.operators.pages > 0 && ' · 接口 ' + result.operators.pages + ' 页'} · {result.operators.batches} 批 {result.operators.rows} 行 · {result.operators.groups} 组 · 比对 {result.operators.sqlBlocks} 条 SQL · {result.operators.millis} ms</p>}
      {result.rows.map((row, index) => <div key={index} data-tone={row.tone}>
        <strong>{row.name} {row.period}</strong>
        <b>{review.pilot ? '完成率 ' : ''}{row.rate}</b>
        <span>{row.values.map(value => <span key={value}>{value}</span>)}</span>
        {row.notice && <strong>{row.notice}</strong>}
      </div>)}
      {result.tables?.map((table, index) => <div key={'detail' + index} className="trial-detail">
        <strong>{table.label} · 明细 {table.total} 条{table.total > table.rows.length ? `，以下为前 ${table.rows.length} 条` : ''}</strong>
        <TableScroll label={table.label + '明细'}><table>
          <thead><tr>{table.columns.map((column, i) => <th key={i} scope="col">{column}</th>)}</tr></thead>
          <tbody>{table.rows.map((row, r) => <tr key={r}>{row.map((cell, c) => c === 0 ? <th key={c} scope="row">{cell}</th> : <td key={c}>{cell}</td>)}</tr>)}</tbody>
        </table></TableScroll>
      </div>)}
    </div>}
    {result && candidate?.operators?.draft && <div className="operator-draft">
      <p>试算已通过。注册后可在本账号的同单位指标上复用，当前规则需按发布版本重新试算。</p>
      <Button primary type="button" disabled={!!busy || disabled} busy={busy === 'register'} onClick={() => void submit('register')}>注册并发布算子「{candidate.operators.draft.name}」</Button>
    </div>}
    <label className="review-confirm">
      <input type="checkbox" checked={confirmed} disabled={disabled || !!busy || !result || !!candidate?.operators?.draft} onChange={event => onConfirm(event.target.checked)} />
      我已核对全部 {review.rules.length} 条规则、适用范围和试算结果，确认按以上内容发布
    </label>
  </section>
}
