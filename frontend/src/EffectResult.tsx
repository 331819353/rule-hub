import { useEffect, useId, useRef, useState, type ReactNode } from 'react'
import { adminPreviewStream, APIError, defaultBusinessTimeZone, formatTime, textValue, type JsonObject } from './api'
import { makeParams } from './Preview'
import { Badge, Button, Card, Empty, Guidance, Loading, Select, TextInput, useLoad } from './ui'
import { formatParameterValue, type ParameterAsset } from './parameterAssetConfig'
import { PreviewProcessingNotice, previewProcessingFailed, withPreviewConnectionRecovery, type PreviewFallback } from './previewProcessing'
import { topicPreviewDefinitions, topicPreviewSearchConfig } from './topicPreviewSearch'
import type { UnitVersions } from './topicUnits'
import { TopicConclusion, type TopicConclusionReport } from './TopicConclusion'
import { appendPiActivity, PiAgentActivity, type PiActivity } from './PiAgentActivity'

type PreviewOutcome<T> = { data: T } | { error: unknown }

/** One dataset's status in the unit conclusion preview, as the platform reports it. */
type DatasetOutcome = {
  id: string
  name: string
  status: 'processed' | 'ready' | 'failed' | 'unconfigured'
  rows?: number
  error?: { code: string; message: string; details?: JsonObject }
  errorStatus?: number
  requestId?: string
}

type UnitConclusionResponse = {
  unitConclusion: TopicConclusionReport | null
  fallback?: PreviewFallback & { message?: string }
  datasets?: DatasetOutcome[]
  conclusionError?: string
  conclusionCode?: string
}

type RulePreviewDataset = { id: string; name: string; status: 'ready' | 'unconfigured' }

/**
 * Runs one opened unit preview via Go's rule-configuration MCP service and the
 * global unified Pi Agent, rendering the structured unit conclusion report.
 */
export function RuleEffectResults({ path, csrf, input, datasets }: {
  path: string; csrf: string; input: string; datasets: RulePreviewDataset[]
}) {
  const [conclusion, setConclusion] = useState<PreviewOutcome<UnitConclusionResponse>>()
  const [pages, setPages] = useState<PiActivity[]>([])
  const [running, setRunning] = useState(true)
  const anyReady = datasets.some(dataset => dataset.status === 'ready')

  useEffect(() => {
    const controller = new AbortController()
    const { signal } = controller
    const history: PiActivity[] = []
    setConclusion(undefined)
    setPages([])
    setRunning(anyReady)
    if (!anyReady) return () => controller.abort()

    async function run() {
      if (signal.aborted) return
      let received = false
      try {
        const data = await withPreviewConnectionRecovery(() => adminPreviewStream<UnitConclusionResponse, PiActivity>(path + '/rule-conclusion-preview', {
          method: 'POST', csrf, signal, body: JSON.parse(input),
        }, event => {
          if (signal.aborted) return
          appendPiActivity(history, event, received)
          received = true
          setPages([...history])
        }), signal, () => !received)
        if (!signal.aborted) setConclusion({ data })
      } catch (error) {
        if (!signal.aborted) setConclusion({ error })
      } finally {
        if (!signal.aborted) setRunning(false)
      }
    }

    // Strict Mode can discard the initial mount before any request is needed.
    queueMicrotask(() => void run())
    return () => controller.abort()
  }, [path, csrf, input, anyReady])

  const reported = conclusion && 'data' in conclusion ? conclusion.data.datasets ?? [] : []
  const issues = [
    ...datasets.filter(dataset => dataset.status === 'unconfigured').map(({ id, name }) => ({ key: 'u:' + id, name, unconfigured: true as const })),
    ...reported.filter(item => item.status === 'failed').map((item, index) => ({ key: 'r:' + index, name: item.name, item })),
  ]

  return <div className="rule-preview-datasets spaced" role="region" aria-label="规则预览结论">
    {running ? <PiAgentActivity pages={pages} running task="效果预览" /> : pages.length > 0 &&
      <details className="rule-flow-disclosure">
        <summary>查看本次预览进度</summary>
        <div className="rule-disclosure-content"><PiAgentActivity pages={pages} running={false} task="效果预览" /></div>
      </details>}
    {anyReady && <section className="unit-processed-conclusion" aria-label="综合结论">
      {!conclusion ? <Loading label="正在按规则分析数据集并生成单元结论" />
        : 'error' in conclusion ? <PreviewProcessingNotice error={conclusion.error} fallback="分析单元结论暂未生成。" />
        : conclusion.data.unitConclusion ? <TopicConclusion report={conclusion.data.unitConclusion} label="综合结论" />
        : conclusion.data.conclusionError ? <Guidance tone="warning">
            <p role="status">本次未能生成分析单元结论。</p>
            <p>原因：{conclusion.data.conclusionError}</p>
          </Guidance>
        : <Empty>{conclusion.data.fallback?.message || '本次分析没有符合规则的结论。'}</Empty>}
    </section>}
    {issues.length > 0 && <section aria-label="数据集问题">
      <ul className="dataset-processing">{issues.map(issue => <li key={issue.key}>
        <strong>{issue.name}</strong>
        {'unconfigured' in issue ? <span className="muted">还没有配置结果表，未参与综合结论</span>
          : issue.item.error ? <PreviewProcessingNotice fallback="此数据集未能读取，未参与综合结论。"
            error={new APIError(issue.item.errorStatus ?? 502, issue.item.requestId ?? '', issue.item.error)} />
          : <span className="muted">此数据集未能读取，未参与综合结论。</span>}
      </li>)}</ul>
    </section>}
  </div>
}

/** One analysis unit's own conclusion and how complete its data was. */
type UnitOutcome = {
  sectionCode: string
  unit: string
  status: 'complete' | 'partial' | 'missing' | 'failed'
  notes?: string[]
  conclusion?: TopicConclusionReport
}

const unitStatusLabels: Record<UnitOutcome['status'], { label: string; tone: 'success' | 'warning' | 'danger' | 'neutral' }> = {
  complete: { label: '数据完整', tone: 'success' },
  partial: { label: '部分数据', tone: 'warning' },
  missing: { label: '本次无数据', tone: 'neutral' },
  failed: { label: '结论未生成', tone: 'danger' },
}

/** Lists each unit's conclusion below the topic conclusion so the reader can
 * trace the topic findings back to the units. Collapsed when a topic
 * conclusion exists, expanded when it is the only result. */
function UnitOutcomes({ units, collapsed }: { units: UnitOutcome[]; collapsed: boolean }) {
  return <section className="card-stack topic-unit-outcomes" aria-label="各单元结论">
    <h3>各单元结论</h3>
    {units.map(unit => {
      const status = unitStatusLabels[unit.status] ?? unitStatusLabels.complete
      return <details className="topic-unit-outcome" key={unit.sectionCode} open={!collapsed || undefined}>
        <summary><span>{unit.unit}</span><Badge tone={status.tone}>{status.label}</Badge></summary>
        {!!unit.notes?.length && <ul className="muted">{unit.notes.map((note, index) => <li key={index}>{note}</li>)}</ul>}
        {unit.conclusion ? <TopicConclusion report={unit.conclusion} label={unit.unit + '结论'} />
          : !unit.notes?.length && <p className="muted">该单元本次没有可展示的结论。</p>}
      </details>
    })}
  </section>
}

type TopicPreviewResponse = {
  cachedAt?: string
  fallback?: PreviewFallback
  topicConclusion?: TopicConclusionReport
  unitConclusions?: UnitOutcome[]
  conclusionError?: string
  notices?: string[]
}

const previewBusinessDay = new Intl.DateTimeFormat('en-CA', { timeZone: defaultBusinessTimeZone, dateStyle: 'short' })
type TopicPreviewState = { key: string; status: 'data'; data: TopicPreviewResponse; signal: AbortSignal }
  | { key: string; status: 'complete'; data: TopicPreviewResponse }
  | { key: string; status: 'error'; error: unknown }

function TopicPreviewResults({ result, pending }: { result: TopicPreviewResponse; pending: boolean }) {
  const limited = Boolean(result.fallback || result.conclusionError)
  const unitOutcomes = result.unitConclusions ?? []
  const hasConclusions = Boolean(result.topicConclusion || unitOutcomes.some(unit => unit.conclusion))
  return <div className="fields topic-preview-results">
    {result.cachedAt && <small>已使用当天缓存 · 数据查询于 {formatTime(result.cachedAt)}</small>}
    {pending && <Loading label="正在生成分析结论" />}
    {!pending && limited && <Guidance><p role="status">{hasConclusions
      ? '本次分析结论暂未完整生成，可查看已有结果。' : '本次分析结论暂未完整生成。'}</p></Guidance>}
    {!pending && <section className="card-stack" aria-label="分析结论">
      {result.topicConclusion && <TopicConclusion report={result.topicConclusion} />}
      {unitOutcomes.length > 0 && <UnitOutcomes units={unitOutcomes} collapsed={Boolean(result.topicConclusion)} />}
      {!hasConclusions && !limited && <Empty>当前检索条件下暂无可展示的结论。</Empty>}
    </section>}
    {!!result.notices?.length && <Guidance><ul className="topic-preview-notes">{result.notices.map((notice, index) => <li key={index}>{notice}</li>)}</ul></Guidance>}
  </div>
}

export function TopicEffectPreview({ path, csrf, active, config, draftRevision, valid, units, assets, editorId, versionKey, backAction, closeAction }: {
  path: string
  csrf: string
  active: boolean
  config: JsonObject
  draftRevision?: number
  valid: boolean
  units: UnitVersions
  assets: ReturnType<typeof useLoad<ParameterAsset[]>>
  editorId?: string
  versionKey: string
  backAction: ReactNode
  closeAction: ReactNode
}) {
  const [retry, setRetry] = useState(0)
  // Preview the latest saved drafts of every unit's rules and analysis unit by
  // default, so edits show without publishing and rebinding versions first.
  const [useDrafts, setUseDrafts] = useState(true)
  const previewHintId = useId()
  const [result, setResult] = useState<TopicPreviewState>()
  const debounceSearch = useRef(false)
  const hasUnits = Array.isArray(config.sections) && config.sections.length > 0
  const { definitions, assetsUnavailable } = topicPreviewDefinitions(config, assets.data ?? [], units.data ?? [])
  const searchKey = JSON.stringify(definitions)
  const names = definitions.map(parameter => textValue(parameter.name)).filter(Boolean)
  const duplicate = names.find((name, index) => names.indexOf(name) !== index)
  const [previewSearch, setPreviewSearch] = useState<{ key: string } & ReturnType<typeof makeParams>>()
  const search = previewSearch?.key === searchKey ? previewSearch : undefined
  const params = search?.params && Object.keys(search.params).length ? search.params : undefined
  const body = hasUnits && valid && !units.loading && !search?.error && !assetsUnavailable && !duplicate
    ? JSON.stringify({ draftRevision, config: topicPreviewSearchConfig(config), params, useDrafts: useDrafts || undefined }) : undefined
  // Reopening the same editor after midnight must request the new business day's results.
  const cacheDay = config.dailyCacheEnabled === true ? previewBusinessDay.format(new Date()) : undefined
  const key = JSON.stringify([path, editorId, body, versionKey, retry, cacheDay])
  const current = result?.key === key && (result.status !== 'data' || !result.signal.aborted) ? result : undefined
  const settled = current?.status === 'complete' || current?.status === 'error'

  // Only overrides are sent. Clearing a field returns it to the server default.
  function updateParameters(form: HTMLFormElement, debounce: boolean) {
    const values = Object.fromEntries([...new FormData(form)].map(([name, value]) => [name, textValue(value)]))
    const overrides = definitions.filter(parameter => {
      const value = values[textValue(parameter.name)]
      const defaultText = formatParameterValue(parameter.default, textValue(parameter.shape))
      return value?.trim() && value.trim() !== defaultText
    })
    debounceSearch.current = debounce
    setPreviewSearch({ key: searchKey, ...makeParams(overrides, values) })
  }

  useEffect(() => {
    if (!active || !body || settled) return
    const controller = new AbortController()
    const { signal } = controller
    const timer = window.setTimeout(async () => {
      debounceSearch.current = false
      let retained: TopicPreviewResponse | undefined
      try {
        const data = await withPreviewConnectionRecovery(() => adminPreviewStream<TopicPreviewResponse>(path + '/effect-preview', {
          method: 'POST', csrf, body: JSON.parse(body), signal, editorId,
        }, partial => {
          if (signal.aborted) return
          retained = partial
          setResult({ key, status: 'data', data: partial, signal })
        }), signal, () => !retained)
        if (!signal.aborted) setResult({ key, status: 'complete', data })
      } catch (error) {
        if (signal.aborted) return
        if (retained && previewProcessingFailed(error)) {
          const fallback = retained.fallback ?? { mode: 'sample-only' }
          setResult({ key, status: 'complete', data: { ...retained, fallback } })
        } else {
          setResult({ key, status: 'error', error })
        }
      }
    }, debounceSearch.current ? 600 : 0)
    return () => {
      window.clearTimeout(timer)
      controller.abort()
    }
  }, [path, csrf, active, body, editorId, key, settled])
  return <Card title="效果预览" className="topic-effect-card" actions={<>{backAction}{closeAction}</>}>
    <div className="fields topic-preview-body">
      <label className="check" title="开启时使用各规则配置及其分析单元最新保存的草稿；关闭时使用主题绑定的发布版本">
        <input type="checkbox" checked={useDrafts} onChange={event => setUseDrafts(event.target.checked)} />
        使用最新草稿预览（未发布的规则与分析单元修改也会生效）
      </label>
      {!duplicate && !assetsUnavailable && definitions.length > 0 && <form key={searchKey} className="topic-preview-search" aria-label="预览检索条件" aria-describedby={previewHintId}
        onChange={event => {
          if (!(event.nativeEvent instanceof InputEvent && event.nativeEvent.isComposing)) updateParameters(event.currentTarget, true)
        }}
        onCompositionEnd={event => updateParameters(event.currentTarget, true)}
        onSubmit={event => {
          event.preventDefault()
          updateParameters(event.currentTarget, false)
          if (settled) setRetry(value => value + 1)
        }}>
        <div className="topic-preview-controls">{definitions.filter(param => textValue(param.name)).map((param, index) => {
          const name = textValue(param.name)
          const label = textValue(param.label) || textValue(param.description) || name
          const format = textValue(param.inputFormat) || (param.type === 'timestamp' ? 'RFC3339' : 'YYYYMMDD')
          const shape = textValue(param.shape)
          const shaped = shape === 'list' || shape === 'range'
          const defaultValue = formatParameterValue(param.default, shape)
          const options = Array.isArray(param.enum) ? param.enum : param.type === 'boolean' ? [true, false] : []
          const datePattern = format === 'YYYYMMDD' ? '[0-9]{8}' : format === 'YYYY/MM/DD'
            ? '[0-9]{4}/[0-9]{2}/[0-9]{2}' : '[0-9]{4}-[0-9]{2}-[0-9]{2}'
          return !shaped && options.length > 0 ? <Select key={index} name={name} label={label} defaultValue={defaultValue}>
            <option value="">请选择</option>{options.map(option => <option key={textValue(option)} value={textValue(option)}>
              {typeof option === 'boolean' ? option ? '是' : '否' : textValue(option)}
            </option>)}
          </Select> : <TextInput key={index} name={name} label={label}
            defaultValue={defaultValue}
            inputMode={shaped ? undefined : param.type === 'integer' || (param.type === 'date' && format === 'YYYYMMDD') ? 'numeric' : param.type === 'decimal' ? 'decimal' : undefined}
            placeholder={shape === 'list' ? '多个值用逗号分隔，例如 a,b,c' : shape === 'range' ? '下界,上界 或 JSON 对象'
              : param.type === 'date' || param.type === 'timestamp' ? format : undefined}
            pattern={!shaped && param.type === 'date' ? datePattern : undefined} />
        })}
          <Button primary type="submit" disabled={!valid || !hasUnits || !names.length}>按检索条件预览</Button>
        </div>
        <small id={previewHintId}>留空时使用已配置的默认值，修改后自动更新预览。</small>
        {search?.error && <Guidance tone="warning"><span role="status">{search.error}</span></Guidance>}
      </form>}
      {!hasUnits ? <Empty>添加分析单元后将自动生成主题预览。</Empty>
        : !valid ? <Guidance tone="warning">当前主题配置有待完善。</Guidance>
        : assetsUnavailable ? assets.loading ? <Loading label="正在读取检索参数" />
          : assets.error ? <PreviewProcessingNotice error={assets.error} fallback="部分统一参数不可用。" /> : <Guidance tone="warning">部分统一参数不可用。</Guidance>
        : duplicate ? <Guidance tone="warning">引用单元的检索参数 {duplicate} 声明冲突。</Guidance>
        : search?.error ? null
        : !current ? <Loading label="正在生成主题效果预览" />
        : current.status === 'error' ? <PreviewProcessingNotice error={current.error} fallback="本次暂无可展示的主题预览。" />
        : <TopicPreviewResults result={current.data} pending={current.status === 'data'} />}
    </div>
  </Card>
}
