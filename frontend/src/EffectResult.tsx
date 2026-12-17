import { useEffect, useId, useRef, useState, type ReactNode } from 'react'
import { admin, adminPreviewStream, APIError, formatTime, textValue, type JsonObject } from './api'
import { makeParams } from './Preview'
import { FileBarChart2, History } from 'lucide-react'
import { Badge, Button, Card, Empty, Guidance, Loading, Select, TextInput, useLoad } from './ui'
import { formatParameterValue, type ParameterAsset } from './parameterAssetConfig'
import { PreviewProcessingNotice, previewProcessingFailed, withPreviewConnectionRecovery, type PreviewFallback } from './previewProcessing'
import { topicPreviewDefinitions, topicPreviewSearchConfig } from './topicPreviewSearch'
import type { UnitVersions } from './topicUnits'
import { TopicConclusion, type TopicConclusionReport } from './TopicConclusion'
import { appendPiActivity, PiAgentActivity, type PiActivity } from './PiAgentActivity'

type PreviewOutcome<T> = { data: T } | { error: unknown }

export type PreviewHistoryMeta = {
  draftRevision?: number
  useDrafts?: boolean
  params?: JsonObject
}

export type PreviewHistoryResponse<T> = {
  exists: boolean
  generatedAt?: string
  result?: T
  meta?: PreviewHistoryMeta
}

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

export type UnitConclusionResponse = {
  unitConclusion: TopicConclusionReport | null
  fallback?: PreviewFallback & { message?: string }
  datasets?: DatasetOutcome[]
  conclusionError?: string
  conclusionCode?: string
  cachedAt?: string
  generatedAt?: string
}

type RulePreviewDataset = { id: string; name: string; status: 'ready' | 'unconfigured' }

export type RulePreviewRunRequest = {
  id: number
  input: string
  refresh: boolean
}

/**
 * Displays the historical unit conclusion preview or runs a manually requested
 * generation via Go's rule-configuration MCP service and the DeerFlow agent.
 */
export function RuleEffectResults({ path, csrf, datasets, history, historyLoading, runRequest, onRunningChange, onComplete }: {
  path: string
  csrf: string
  datasets: RulePreviewDataset[]
  history?: { data: UnitConclusionResponse; generatedAt?: string; meta?: PreviewHistoryMeta }
  historyLoading?: boolean
  runRequest?: RulePreviewRunRequest
  onRunningChange?: (running: boolean) => void
  onComplete?: (data: UnitConclusionResponse, generatedAt?: string) => void
}) {
  const [conclusion, setConclusion] = useState<PreviewOutcome<UnitConclusionResponse>>()
  const [pages, setPages] = useState<PiActivity[]>([])
  const [running, setRunning] = useState(false)
  const [fromHistory, setFromHistory] = useState(true)
  const onRunningRef = useRef(onRunningChange)
  const onCompleteRef = useRef(onComplete)
  onRunningRef.current = onRunningChange
  onCompleteRef.current = onComplete
  const anyReady = datasets.some(dataset => dataset.status === 'ready')

  useEffect(() => {
    setConclusion(undefined)
    setPages([])
    setRunning(false)
    setFromHistory(true)
    onRunningRef.current?.(false)
  }, [path])

  useEffect(() => {
    if (!runRequest || !anyReady) return
    const controller = new AbortController()
    const { signal } = controller
    let finished = false
    const historyPages: PiActivity[] = []
    setConclusion(undefined)
    setPages([])
    setRunning(true)
    setFromHistory(false)
    onRunningRef.current?.(true)

    async function run() {
      if (signal.aborted) return
      let received = false
      try {
        const payload = { ...JSON.parse(runRequest!.input), ...(runRequest!.refresh ? { refresh: true } : {}) }
        const data = await withPreviewConnectionRecovery(() => adminPreviewStream<UnitConclusionResponse, PiActivity>(path + '/rule-conclusion-preview', {
          method: 'POST', csrf, signal, body: payload,
        }, event => {
          if (signal.aborted) return
          appendPiActivity(historyPages, event, received)
          received = true
          setPages([...historyPages])
        }), signal, () => !received)
        if (!signal.aborted) {
          setConclusion({ data })
          if (data.unitConclusion) {
            onCompleteRef.current?.(data, data.generatedAt ?? data.cachedAt)
          }
        }
      } catch (error) {
        if (!signal.aborted) setConclusion({ error })
      } finally {
        finished = true
        if (!signal.aborted) {
          setRunning(false)
          onRunningRef.current?.(false)
        }
      }
    }

    queueMicrotask(() => void run())
    return () => {
      if (!finished) controller.abort()
      onRunningRef.current?.(false)
    }
  }, [path, csrf, runRequest, anyReady])

  const shown: PreviewOutcome<UnitConclusionResponse> | undefined = running
    ? undefined
    : conclusion ?? (history ? { data: history.data } : undefined)
  const showingHistory = !running && !conclusion && Boolean(history)
  const reported = shown && 'data' in shown ? shown.data.datasets ?? [] : []
  const issues = [
    ...datasets.filter(dataset => dataset.status === 'unconfigured').map(({ id, name }) => ({ key: 'u:' + id, name, unconfigured: true as const })),
    ...reported.filter(item => item.status === 'failed').map((item, index) => ({ key: 'r:' + index, name: item.name, item })),
  ]
  const shownTime = showingHistory
    ? history?.generatedAt ?? history?.data.generatedAt ?? history?.data.cachedAt
    : shown && 'data' in shown ? shown.data.generatedAt ?? shown.data.cachedAt : undefined
  const shownCachedAt = shown && 'data' in shown ? shown.data.cachedAt : undefined
  const datasetNameMap = new Map(datasets.map(d => [d.id, d.name]))

  return <div className="rule-preview-datasets spaced" role="region" aria-label="规则预览结论">
    {running ? <PiAgentActivity pages={pages} running task="效果预览" /> : pages.length > 0 &&
      <details className="rule-flow-disclosure">
        <summary>查看本次预览进度</summary>
        <div className="rule-disclosure-content"><PiAgentActivity pages={pages} running={false} task="效果预览" /></div>
      </details>}
    {shown && 'data' in shown && shown.data.unitConclusion && (showingHistory || shownCachedAt || shownTime) && <small>
      {showingHistory || fromHistory
        ? '历史预览' + (shownTime ? ' · 生成于 ' + formatTime(shownTime) : '')
        : shownCachedAt
          ? '已使用当天缓存 · 生成于 ' + formatTime(shownCachedAt)
          : shownTime ? '生成于 ' + formatTime(shownTime) : ''}
    </small>}
    {anyReady && <section className="unit-processed-conclusion" aria-label="综合结论">
      {running ? <Loading label="正在按规则分析全量数据并生成单元结论" />
        : historyLoading && !shown ? <Loading shape="report" label="正在读取历史预览" />
        : !shown ? <Empty>尚未生成效果预览，点击「生成预览」开始生成。</Empty>
        : 'error' in shown ? <PreviewProcessingNotice error={shown.error} fallback="分析单元结论暂未生成。" />
        : shown.data.unitConclusion ? <TopicConclusion report={shown.data.unitConclusion} label="综合结论" datasetNames={datasetNameMap} />
        : shown.data.conclusionError ? <Guidance tone="warning">
            <p role="status">本次未能生成分析单元结论。</p>
            <p>原因：{shown.data.conclusionError}</p>
          </Guidance>
        : <Empty>{shown.data.fallback?.message || '本次分析没有符合规则的结论。'}</Empty>}
    </section>}
    {issues.length > 0 && <section aria-label="数据集问题">
      <ul className="dataset-processing">{issues.map(issue => <li key={issue.key}>
        <strong>{issue.name}</strong>
        {'unconfigured' in issue ? <span className="muted">还没有选择数据集，未参与综合结论</span>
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
function UnitOutcomes({ units, collapsed, sectionNames }: { units: UnitOutcome[]; collapsed: boolean; sectionNames?: Map<string, string> }) {
  return <section className="card-stack topic-unit-outcomes" aria-label="各单元结论">
    <h3>各单元结论</h3>
    {units.map(unit => {
      const status = unitStatusLabels[unit.status] ?? unitStatusLabels.complete
      return <details className="topic-unit-outcome" key={unit.sectionCode} open={!collapsed || undefined}>
        <summary><span>{unit.unit}</span><Badge tone={status.tone}>{status.label}</Badge></summary>
        {!!unit.notes?.length && <ul className="muted">{unit.notes.map((note, index) => <li key={index}>{note}</li>)}</ul>}
        {unit.conclusion ? <TopicConclusion report={unit.conclusion} label={unit.unit + '结论'} sectionNames={sectionNames} />
          : !unit.notes?.length && <p className="muted">该单元本次没有可展示的结论。</p>}
      </details>
    })}
  </section>
}

type TopicPreviewResponse = {
  /** Only present on history saved before topic conclusions stopped being cached. */
  cachedAt?: string
  generatedAt?: string
  fallback?: PreviewFallback
  topicConclusion?: TopicConclusionReport
  unitConclusions?: UnitOutcome[]
  conclusionError?: string
  notices?: string[]
}

type TopicPreviewRun = {
  id: number
  body: string
  refresh: boolean
}

type TopicPreviewState =
  | { status: 'running' }
  | { status: 'data'; data: TopicPreviewResponse; signal: AbortSignal }
  | { status: 'complete'; data: TopicPreviewResponse; fromHistory?: boolean; generatedAt?: string }
  | { status: 'error'; error: unknown }

type TopicHistoryState =
  | { status: 'loading' }
  | { status: 'loaded'; exists: false }
  | { status: 'loaded'; exists: true; data: TopicPreviewResponse; generatedAt?: string; meta?: PreviewHistoryMeta }

function TopicPreviewResults({ result, pending, fromHistory, generatedAt, sectionNames }: {
  result: TopicPreviewResponse
  pending: boolean
  fromHistory?: boolean
  generatedAt?: string
  sectionNames?: Map<string, string>
}) {
  const limited = Boolean(result.fallback || result.conclusionError)
  const unitOutcomes = result.unitConclusions ?? []
  const hasConclusions = Boolean(result.topicConclusion || unitOutcomes.some(unit => unit.conclusion))
  const timestamp = generatedAt ?? result.generatedAt ?? result.cachedAt
  return <div className="fields topic-preview-results">
    {!pending && (fromHistory
      ? <small className="history-stamp"><History size={16} aria-hidden />历史预览{timestamp ? ' · 生成于 ' + formatTime(timestamp) : ''}</small>
      : timestamp ? <small>生成于 {formatTime(timestamp)}</small> : null)}
    {pending && <Loading label="正在按全量数据生成分析结论" />}
    {!pending && limited && <Guidance><p role="status">{hasConclusions
      ? '本次分析结论暂未完整生成，可查看已有结果。' : '本次分析结论暂未完整生成。'}</p></Guidance>}
    {!pending && <section className="card-stack" aria-label="分析结论">
      {result.topicConclusion && <TopicConclusion report={result.topicConclusion} sectionNames={sectionNames} />}
      {unitOutcomes.length > 0 && <UnitOutcomes units={unitOutcomes} collapsed={Boolean(result.topicConclusion)} sectionNames={sectionNames} />}
      {!hasConclusions && !limited && <Empty kind="filter">当前检索条件下暂无可展示的结论。</Empty>}
    </section>}
    {!!result.notices?.length && <Guidance><ul className="topic-preview-notes">{result.notices.map((notice, index) => <li key={index}>{notice}</li>)}</ul></Guidance>}
  </div>
}

export function TopicEffectPreview({ path, exists, csrf, active: _active, config, draftRevision, valid, units, assets, editorId, backAction, closeAction }: {
  path: string
  exists: boolean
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
  // Preview the latest saved drafts of every unit's rules and analysis unit by
  // default, so edits show without publishing and rebinding versions first.
  const compiled = !!config.executionMode || !!config.compiledTopicPlan
  const [useDrafts, setUseDrafts] = useState(true)
  const previewHintId = useId()
  const [historyState, setHistoryState] = useState<TopicHistoryState>(() => exists ? { status: 'loading' } : { status: 'loaded', exists: false })
  const [runState, setRunState] = useState<TopicPreviewState>()
  const [runRequest, setRunRequest] = useState<TopicPreviewRun>()
  const nextRunId = useRef(1)
  const hasUnits = Array.isArray(config.sections) && config.sections.length > 0
  const { definitions, assetsUnavailable } = topicPreviewDefinitions(config, assets.data ?? [], units.data ?? [])
  const searchKey = JSON.stringify(definitions)
  const names = definitions.map(parameter => textValue(parameter.name)).filter(Boolean)
  const duplicate = names.find((name, index) => names.indexOf(name) !== index)
  const [previewSearch, setPreviewSearch] = useState<{ key: string } & ReturnType<typeof makeParams>>()
  const search = previewSearch?.key === searchKey ? previewSearch : undefined
  const params = search?.params && Object.keys(search.params).length ? search.params : undefined

  function buildPreviewBody(overrideParams: JsonObject | undefined = params) {
    if (!hasUnits || !valid || units.loading || assetsUnavailable || duplicate) return undefined
    return JSON.stringify({
      draftRevision,
      config: topicPreviewSearchConfig(config),
      params: overrideParams && Object.keys(overrideParams).length ? overrideParams : undefined,
      useDrafts: !compiled && useDrafts || undefined,
    })
  }

  const body = !search?.error ? buildPreviewBody(params) : undefined

  function triggerGenerate(refresh: boolean, explicitBody?: string) {
    const requestBody = explicitBody ?? body
    if (!requestBody) return
    const id = nextRunId.current++
    setRunRequest({ id, body: requestBody, refresh })
  }

  // Load persisted historical preview once per saved topic. When history exists,
  // display it immediately without generating a new preview until manually clicked.
  useEffect(() => {
    setRunRequest(undefined)
    setRunState(undefined)
    if (!exists) {
      setHistoryState({ status: 'loaded', exists: false })
      return
    }
    const controller = new AbortController()
    setHistoryState({ status: 'loading' })
    admin<PreviewHistoryResponse<TopicPreviewResponse>>(path + '/effect-preview', { signal: controller.signal })
      .then(response => {
        if (controller.signal.aborted) return
        if (response.exists && response.result) {
          setHistoryState({ status: 'loaded', exists: true, data: response.result, generatedAt: response.generatedAt, meta: response.meta })
        } else {
          setHistoryState({ status: 'loaded', exists: false })
        }
      })
      .catch(() => {
        if (!controller.signal.aborted) setHistoryState({ status: 'loaded', exists: false })
      })
    return () => controller.abort()
  }, [path, exists])

  // Execute only explicitly triggered preview runs (never on incidental edits or re-opens).
  useEffect(() => {
    if (!runRequest) return
    const controller = new AbortController()
    const { signal } = controller
    let finished = false
    setRunState({ status: 'running' })
    let retained: TopicPreviewResponse | undefined
    async function run() {
      if (signal.aborted) return
      try {
        const payload = { ...JSON.parse(runRequest!.body), ...(runRequest!.refresh ? { refresh: true } : {}) }
        const data = await withPreviewConnectionRecovery(() => adminPreviewStream<TopicPreviewResponse>(path + '/effect-preview', {
          method: 'POST', csrf, body: payload, signal, editorId,
        }, partial => {
          if (signal.aborted) return
          retained = partial
          setRunState({ status: 'data', data: partial, signal })
        }), signal, () => !retained)
        if (!signal.aborted) {
          const generatedAt = data.generatedAt ?? data.cachedAt
          setRunState({ status: 'complete', data, fromHistory: false, generatedAt })
          const hasAny = Boolean(data.topicConclusion || data.unitConclusions?.some(unit => unit.conclusion))
          if (hasAny && !data.fallback && !data.conclusionError) {
            setHistoryState({ status: 'loaded', exists: true, data, generatedAt })
          }
        }
      } catch (error) {
        if (signal.aborted) return
        if (retained && previewProcessingFailed(error)) {
          const fallback = retained.fallback ?? { mode: 'sample-only' }
          setRunState({ status: 'complete', data: { ...retained, fallback }, fromHistory: false })
        } else {
          setRunState({ status: 'error', error })
        }
      } finally {
        finished = true
      }
    }
    queueMicrotask(() => void run())
    return () => {
      if (!finished) controller.abort()
    }
  }, [path, csrf, editorId, runRequest])

  function readFormParams(form: HTMLFormElement) {
    const values = Object.fromEntries([...new FormData(form)].map(([name, value]) => [name, textValue(value)]))
    const overrides = definitions.filter(parameter => {
      const value = values[textValue(parameter.name)]
      const defaultText = formatParameterValue(parameter.default, textValue(parameter.shape))
      return value?.trim() && value.trim() !== defaultText
    })
    return makeParams(overrides, values)
  }

  function updateParameters(form: HTMLFormElement) {
    const parsed = readFormParams(form)
    setPreviewSearch({ key: searchKey, ...parsed })
    return parsed
  }

  const running = runState?.status === 'running' || (runState?.status === 'data' && !runState.signal.aborted)
  const displayed: TopicPreviewState | undefined = runState
    ?? (historyState.status === 'loaded' && historyState.exists
      ? { status: 'complete', data: historyState.data, fromHistory: true, generatedAt: historyState.generatedAt }
      : undefined)
  const hasHistory = historyState.status === 'loaded' && historyState.exists
  const hasDisplayedResult = displayed?.status === 'complete'
  const sectionNames = new Map(
    (Array.isArray(config.sections) ? config.sections as JsonObject[] : [])
      .map(s => [textValue(s.sectionCode), textValue(s.title) || textValue(s.sceneCode)] as const)
      .filter(([k, v]) => Boolean(k && v)),
  )

  return <Card icon={FileBarChart2} title="效果预览" className="topic-effect-card"
    help={compiled ? '按已核对的规则发布版本预览。草稿中的规则需通过试算并发布后才会生效。' : undefined} actions={<>
    <Button primary={names.length === 0} className="compact-button" busy={running} disabled={!body || running}
      onClick={() => triggerGenerate(hasHistory || hasDisplayedResult)}>
      {running ? '正在生成…' : hasHistory || hasDisplayedResult ? '重新生成预览' : '生成预览'}
    </Button>
    {backAction}{closeAction}
  </>}>
    <div className="fields topic-preview-body">
      {compiled ? null
        : <label className="check" title="开启时使用各规则配置及其分析单元最新保存的草稿；关闭时使用主题绑定的发布版本">
        <input type="checkbox" checked={useDrafts} onChange={event => setUseDrafts(event.target.checked)} />
        使用最新草稿预览（未发布的规则与分析单元修改也会生效）
      </label>}
      {!duplicate && !assetsUnavailable && definitions.length > 0 && <form key={searchKey} className="topic-preview-search" aria-label="预览检索条件" aria-describedby={previewHintId}
        onChange={event => {
          if (!(event.nativeEvent instanceof InputEvent && event.nativeEvent.isComposing)) updateParameters(event.currentTarget)
        }}
        onCompositionEnd={event => updateParameters(event.currentTarget)}
        onSubmit={event => {
          event.preventDefault()
          const parsed = updateParameters(event.currentTarget)
          if (parsed.error) return
          const nextBody = buildPreviewBody(parsed.params)
          if (nextBody) triggerGenerate(false, nextBody)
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
          <Button primary type="submit" disabled={!valid || !hasUnits || !names.length || running}>按检索条件预览</Button>
        </div>
        <small id={previewHintId}>留空时使用已配置的默认值，修改后点击「按检索条件预览」更新。</small>
        {search?.error && <Guidance tone="warning"><span role="status">{search.error}</span></Guidance>}
      </form>}
      {historyState.status === 'loading' && !displayed ? <Loading shape="report" label="正在读取历史预览" />
        : !hasUnits ? <Empty>添加分析单元后可生成主题预览。</Empty>
        : !valid && !displayed ? <Guidance tone="warning">当前主题配置有待完善。</Guidance>
        : assetsUnavailable && !displayed ? assets.loading ? <Loading label="正在读取检索参数" />
          : assets.error ? <PreviewProcessingNotice error={assets.error} fallback="部分统一参数不可用。" /> : <Guidance tone="warning">部分统一参数不可用。</Guidance>
        : duplicate && !displayed ? <Guidance tone="warning">引用单元的检索参数 {duplicate} 声明冲突。</Guidance>
        : !displayed ? <Empty>尚未生成主题效果预览，点击「生成预览」开始生成。</Empty>
        : displayed.status === 'running' ? <Loading label="正在按全量数据生成主题效果预览" />
        : displayed.status === 'error' ? <PreviewProcessingNotice error={displayed.error} fallback="本次暂无可展示的主题预览。" />
        : <TopicPreviewResults result={displayed.data} pending={displayed.status === 'data'}
            fromHistory={displayed.status === 'complete' ? displayed.fromHistory : undefined}
            generatedAt={displayed.status === 'complete' ? displayed.generatedAt : undefined}
            sectionNames={sectionNames} />}
    </div>
  </Card>
}
