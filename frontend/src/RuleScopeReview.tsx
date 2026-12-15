import { useEffect, useRef, useState } from 'react'
import { admin, type JsonObject } from './api'
import { Button, ErrorNotice } from './ui'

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
        <h3>核对规则口径</h3>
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
type Candidate = { parameters?: Record<string, { name: string; type: string; shape?: string; required?: boolean }>; candidateDigest: string; summary: string; checks: string[]; roles: number }
type Trial = {
  verifiedDigest: string
  rows: { name: string; period?: string; values: string[]; rate: string; notice: string; tone: string }[]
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
  const [params, setParams] = useState<Record<string, string>>({})
  const [approved, setApproved] = useState(false)
  const [result, setResult] = useState<Trial>()
  const [busy, setBusy] = useState('')
  const [error, setError] = useState<unknown>()
  const request = useRef<AbortController | null>(null)
  useEffect(() => () => request.current?.abort(), [])

  /** 修改参数或重新编制时，清空前一份试算及其确认。 */
  function reset() {
    setParams({})
    setCandidate(undefined)
    setApproved(false)
    setError(undefined)
    setResult(undefined)
    onVerified(undefined)
    onConfirm(false)
  }

  /** 只把候选摘要交回服务端，不传 SQL 和计算结果。关闭弹窗后忽略晚到的响应。 */
  async function submit(step: 'compile' | 'verify') {
    if (request.current || (step === 'verify' && (!approved || !candidate))) return
    const controller = new AbortController()
    request.current = controller
    setBusy(step)
    if (step === 'compile') reset()
    setError(undefined)
    try {
      const trialParams = Object.fromEntries(Object.entries(params).filter(([, v]) => v.trim()).map(([k, v]) => {
        const spec = candidate?.parameters?.[k]
        const convert = (x: string) => spec?.type === 'integer' || spec?.type === 'decimal' ? Number(x) : spec?.type === 'boolean' ? x === 'true' : x
        return [k, spec?.shape === 'list' ? v.split(/[,，]/).map(x => convert(x.trim())) : convert(v.trim())]
      }))
      const body = { draftRevision, ruleReviewDigest: review.digest, config,
        ...(review.pilot ? { period, scope } : {}), ...(step === 'verify' ? { candidateDigest: candidate?.candidateDigest, params: trialParams } : {}) }
      const options = { method: 'POST', csrf, signal: controller.signal, body }
      if (step === 'compile') {
        const plan = await admin<Candidate>(path + '/rule-compile', options)
        if (!controller.signal.aborted) setCandidate(plan)
      } else {
        const trial = await admin<Trial>(path + '/rule-verify', options)
        if (!controller.signal.aborted) {
          setResult(trial)
          onVerified(trial.verifiedDigest)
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
      <Button disabled={!!busy || disabled} onClick={() => void submit('compile')}>{busy === 'compile' ? '正在独立编制…' : candidate ? '重新编制' : '编制计算方案'}</Button>
    </div>
    {candidate && <>
      <article><p>{candidate.summary}</p><ul>{candidate.checks.map((check, index) => <li key={index}>{check}</li>)}</ul></article>
      {Object.entries(candidate.parameters ?? {}).map(([key, p]) => <label key={key} className="review-filter">
        试算参数 · {p.name}{p.required ? '（必填）' : ''}
        <input type={p.type === 'date' && p.shape !== 'list' ? 'date' : 'text'} disabled={!!busy || disabled || approved}
          placeholder={p.shape === 'list' ? '多个值以逗号分隔' : p.type === 'boolean' ? 'true 或 false' : '留空采用默认设置'}
          value={params[key] ?? ''} onChange={e => setParams({ ...params, [key]: e.target.value })} />
      </label>)}
      <label className="review-confirm"><input type="checkbox" checked={approved} disabled={disabled || !!busy}
        onChange={e => { setApproved(e.target.checked); onConfirm(false); onVerified(undefined); setResult(undefined) }} />
        我已核对计算方式和例外条件，同意试算</label>
      {approved && <h4>第二步 · 核对试算结果</h4>}
      {approved && !result && <Button disabled={!!busy || disabled} onClick={() => void submit('verify')}>{busy ? '正在核对…' : '试算并核对'}</Button>}
    </>}
    <ErrorNotice error={error} />
    {result && <div className="trial-results">
      <strong role="status">{result.rows.length} 项结果核对一致 · {stores ? '门店明细' : review.pilot ? '预算月报' : '指标试算'}</strong>
      {result.rows.map((row, index) => <div key={index} data-tone={row.tone}>
        <strong>{row.name} {row.period}</strong>
        <b>{review.pilot ? '完成率 ' : ''}{row.rate}</b>
        <span>{row.values.map(value => <span key={value}>{value}</span>)}</span>
        {row.notice && <strong>{row.notice}</strong>}
      </div>)}
    </div>}
    <label className="review-confirm">
      <input type="checkbox" checked={confirmed} disabled={disabled || !!busy || !result} onChange={event => onConfirm(event.target.checked)} />
      我已核对全部 {review.rules.length} 条规则、适用范围和试算结果，确认按以上内容发布
    </label>
  </section>
}
