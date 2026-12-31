import { useEffect, useEffectEvent, useId, useRef, useState } from 'react'
import { admin, APIError, formatTime, textValue, withBase, type JsonObject } from './api'
import { makeParams } from './Preview'
import { FileBarChart2, History, RefreshCw } from 'lucide-react'
import { ProcessedData, type ProcessingDesign } from './ProcessingChains'
import { ResultCharts, type ResultChart } from './ResultCharts'
import { Badge, Button, Card, Empty, ErrorNotice, Guidance, Loading, Segmented, Select, TextInput, useLoad } from './ui'
import { formatParameterValue, type ParameterAsset } from './parameterAssetConfig'
import { FailureReference, PreviewProcessingNotice, previewProcessingFailed, runAgentTask, stopAgentTask, type PreviewFallback } from './previewProcessing'
import { topicPreviewDefinitions, topicPreviewSearchConfig } from './topicPreviewSearch'
import type { UnitVersions } from './topicUnits'
import { TopicConclusion, type TopicConclusionReport } from './TopicConclusion'
import { appendPiActivity, PiAgentActivity, useFinished, type PiActivity } from './PiAgentActivity'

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
  /** 本次编排的加工设计，由服务端随预览给出；早于加工设计的历史预览没有。 */
  processingDesign?: ProcessingDesign
  /** 由加工结果生成的图形卡片；chartNotes 说明没有数据的结果与缺少中文名称的字段。 */
  charts?: ResultChart[]
  chartNotes?: string[]
  fallback?: PreviewFallback & { message?: string }
  datasets?: DatasetOutcome[]
  /** 结果依据的草稿修订；执行期间规则有改动时早于当前修订。 */
  draftRevision?: number
  conclusionError?: string
  conclusionCode?: string
  requestId?: string
  cachedAt?: string
  generatedAt?: string
  /** 编排完成后为单元最新版本自动补发的链路；没有补发时为空。 */
  publishedChain?: { version: number; unitVersion: number }
  /** 本次编排自动开发的算子。 */
  developedOperators?: { code: string; version: number; name: string; used: boolean }[]
}

type RulePreviewDataset = { id: string; name: string; status: 'ready' | 'unconfigured' }

export type RulePreviewRunRequest = {
  id: number
  input: string
  refresh: boolean
  /** 只接回进行中的任务，不发起新的编排。 */
  attach?: boolean
}

/**
 * Displays the historical unit conclusion preview or runs a manually requested
 * generation via Go's rule-configuration MCP service and the DeerFlow agent.
 */
export function RuleEffectResults({ path, csrf, datasets, history, historyLoading, runRequest, onRunningChange, onComplete, onSettled }: {
  path: string
  csrf: string
  datasets: RulePreviewDataset[]
  history?: { data: UnitConclusionResponse; generatedAt?: string; meta?: PreviewHistoryMeta }
  historyLoading?: boolean
  runRequest?: RulePreviewRunRequest
  onRunningChange?: (running: boolean) => void
  onComplete?: (data: UnitConclusionResponse, generatedAt?: string) => void
  /** 请求已有结果或失败。外层据此清除请求，避免结果区重新挂载时把同一次编排再执行一遍。 */
  onSettled?: (id: number) => void
}) {
  const [conclusion, setConclusion] = useState<PreviewOutcome<UnitConclusionResponse>>()
  const [pages, setPages] = useState<PiActivity[]>([])
  const [running, setRunning] = useState(false)
  const [fromHistory, setFromHistory] = useState(true)
  const onRunningRef = useRef(onRunningChange)
  const onCompleteRef = useRef(onComplete)
  onRunningRef.current = onRunningChange
  onCompleteRef.current = onComplete
  const onSettledRef = useRef(onSettled)
  onSettledRef.current = onSettled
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
    const begin = () => {
      setConclusion(undefined)
      setPages([])
      setRunning(true)
      setFromHistory(false)
      onRunningRef.current?.(true)
    }
    // 接回任务时先确认确有任务，收到第一条进度后才显示为进行中。
    let begun = !runRequest.attach
    if (begun) begin()

    async function run() {
      if (signal.aborted) return
      let received = false
      try {
        const payload = runRequest!.attach ? undefined : { ...JSON.parse(runRequest!.input), ...(runRequest!.refresh ? { refresh: true } : {}) }
        const data = await runAgentTask<UnitConclusionResponse, PiActivity>(path + '/rule-conclusion-preview', { csrf, signal, body: payload }, event => {
          if (signal.aborted) return
          if (!begun) { begun = true; begin() }
          appendPiActivity(historyPages, event, received)
          received = true
          setPages([...historyPages])
        }, () => { historyPages.length = 0; received = false })
        if (!signal.aborted && data) {
          setConclusion({ data })
          if (data.unitConclusion) {
            onCompleteRef.current?.(data, data.generatedAt ?? data.cachedAt)
          }
        }
      } catch (error) {
        // 没有接到任务的失败（如无编辑权限）不影响页面，历史预览照常展示。
        if (!signal.aborted && begun) setConclusion({ error })
      } finally {
        finished = true
        if (!signal.aborted && begun) {
          setRunning(false)
          onRunningRef.current?.(false)
        }
        if (!signal.aborted) onSettledRef.current?.(runRequest!.id)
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
  // 成功后短暂显示完成状态，再只留结论。
  const finished = useFinished(running, pages.length > 0 && Boolean(conclusion && 'data' in conclusion && conclusion.data.unitConclusion))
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
    {/* 执行日志只在生成期间显示，得到结论后隐藏；没有结论时保留，便于查看原因。 */}
    {(running || finished || pages.length > 0 && !(shown && 'data' in shown && shown.data.unitConclusion)) &&
      <PiAgentActivity pages={pages} running={running} finished={finished} task="效果预览" onStop={() => stopAgentTask(path + '/rule-conclusion-preview', csrf)} />}
    {shown && 'data' in shown && shown.data.unitConclusion && (showingHistory || shownCachedAt || shownTime) && <small>
      {showingHistory || fromHistory
        ? '历史预览' + (shownTime ? ' · 生成于 ' + formatTime(shownTime) : '')
        : shownCachedAt
          ? '已使用当天缓存 · 生成于 ' + formatTime(shownCachedAt)
          : shownTime ? '生成于 ' + formatTime(shownTime) : ''}
    </small>}
    {/* 生成期间只显示上方的工作日志（自带进行中标识），不再另放加载提示。 */}
    {anyReady && !running && <section className="unit-processed-conclusion" aria-label="综合结论">
      {historyLoading && !shown ? <Loading shape="report" label="正在读取历史预览" />
        : !shown ? <Empty>尚未生成效果预览，点击「开始编排」生成。</Empty>
        : 'error' in shown ? <PreviewProcessingNotice error={shown.error} fallback="分析单元结论暂未生成。" />
        : shown.data.unitConclusion ? <><DevelopedOperators items={shown.data.developedOperators} /><TopicConclusion report={shown.data.unitConclusion} label="综合结论" datasetNames={datasetNameMap} hideProcessed /></>
        : shown.data.conclusionError ? <Guidance tone="warning">
            <p role="status">本次未能生成分析单元结论。</p>
            <p>原因：{shown.data.conclusionError}</p>
            <FailureReference code={shown.data.conclusionCode} requestId={shown.data.requestId} />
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

/** 本次编排自动开发的算子。没有用到的已经停用，只作说明。 */
function DevelopedOperators({ items = [] }: { items?: { code: string; version: number; name: string; used: boolean }[] }) {
  const used = items.filter(item => item.used), unused = items.filter(item => !item.used)
  if (!items.length) return null
  return <Guidance className="developed-operators">
    {used.length > 0 && <p>现有算子无法满足规则，本次编排自动开发并发布了{used.map(item => <span key={item.code}>「<a href={withBase('/custom-operators?code=' + encodeURIComponent(item.code))}>{item.name}</a>」</span>)}，已通过测试、通用性检查与试跑，其他分析单元也可以使用。</p>}
    {unused.length > 0 && <p>开发后没有用到的{unused.map(item => `「${item.name}」`).join('')}已自动停用。</p>}
  </Guidance>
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
  conclusionCode?: string
  requestId?: string
  /** 已有部分结果但任务随后失败时的错误，仅在页面内使用。 */
  failure?: unknown
  notices?: string[]
}

const topicPreviewViews = [['conclusion', '结论'], ['data', '数据'], ['chart', '图形卡片']] as const
type TopicPreviewView = (typeof topicPreviewViews)[number][0]
type TypedView = Exclude<TopicPreviewView, 'conclusion'>

/** 数据与图形卡片预览的结果，与对外的数据接口、图形卡片接口结构一致；数据为预览上限内的行，在页面内分页。 */
type TypedResult = {
  datasets?: { sectionCode: string; sectionTitle: string; name: string; columns: { field: string; name: string; type: string }[]; rows: JsonObject[]; total: number }[]
  charts?: ResultChart[]
  notes?: string[]
}
/** body 为取得结果时的请求内容，用于判断配置或检索条件之后是否改过。 */
type TypedPreview = { body: string; loading: boolean; result?: TypedResult; generatedAt?: string; error?: unknown }

/** 图形卡片页签的内容：图形卡片列表，以及补充说明。分析单元与主题共用。 */
export function ChartView({ charts, notes }: { charts?: ResultChart[]; notes?: string[] }) {
  return <div className="fields">
    {charts?.length ? <ResultCharts charts={charts} /> : <Empty>本次结果没有可绘制的数据。</Empty>}
    {!!notes?.length && <Guidance><ul className="topic-preview-notes">{notes.map((note, index) => <li key={index}>{note}</li>)}</ul></Guidance>}
  </div>
}

/** 展示数据或图形卡片页签的内容；刷新期间保留上次结果，避免界面跳动。 */
function TypedPreviewContent({ view, preview, stale, retry }: { view: TypedView; preview: TypedPreview; stale: boolean; retry: () => void }) {
  const { result, loading, error, generatedAt } = preview
  if (!result) return error ? <ErrorNotice error={error} retry={retry} /> : <Loading label={view === 'data' ? '正在执行算子链路并读取加工后的数据' : '正在由加工后的数据生成图形卡片'} />
  return <div className="fields" aria-busy={loading}>
    {error ? <ErrorNotice error={error} retry={retry} /> : null}
    <small>{loading ? '正在刷新…' : `生成于 ${formatTime(generatedAt ?? '')}${stale ? ' · 配置或检索条件已修改，点击「刷新」更新' : ''}`}</small>
    {view === 'data' ? result.datasets?.length ? <ProcessedData items={result.datasets.map((dataset, index) => ({
      id: String(index), name: `${dataset.sectionTitle} · ${dataset.name}`, input: '', source: '', steps: [],
      rowCount: dataset.total, columns: dataset.columns.map(column => ({ field: column.field, label: column.name, type: column.type })), rows: dataset.rows,
    }))} /> : <Empty>当前检索条件下没有加工后的数据。</Empty>
      : <>
        <ChartView charts={result.charts} notes={result.notes} />
      </>}
  </div>
}

type TopicPreviewRun = {
  id: number
  /** 发起时的主题地址。新建主题自动保存后地址会变，已发起的预览仍按原地址完成，不重复执行。 */
  path: string
  body: string
  refresh: boolean
  /** 只接回进行中的任务，不发起新的生成。 */
  attach?: boolean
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

function TopicPreviewResults({ result, fromHistory, generatedAt, sectionNames }: {
  result: TopicPreviewResponse
  fromHistory?: boolean
  generatedAt?: string
  sectionNames?: Map<string, string>
}) {
  const limited = Boolean(result.fallback || result.conclusionError)
  const unitOutcomes = result.unitConclusions ?? []
  const hasConclusions = Boolean(result.topicConclusion || unitOutcomes.some(unit => unit.conclusion))
  const timestamp = generatedAt ?? result.generatedAt ?? result.cachedAt
  return <div className="fields topic-preview-results">
    {fromHistory
      ? <small className="history-stamp"><History size={16} aria-hidden />历史预览{timestamp ? ' · 生成于 ' + formatTime(timestamp) : ''}</small>
      : timestamp ? <small>生成于 {formatTime(timestamp)}</small> : null}
    {result.failure ? <PreviewProcessingNotice error={result.failure}
        fallback={hasConclusions ? '本次分析结论暂未完整生成，可查看已有结果。' : '本次分析结论暂未完整生成。'} />
      : limited && <Guidance tone={result.conclusionError ? 'warning' : 'info'}>
        <p role="status">{hasConclusions ? '本次分析结论暂未完整生成，可查看已有结果。' : '本次分析结论暂未完整生成。'}</p>
        {result.conclusionError && <p>原因：{result.conclusionError}</p>}
        <FailureReference code={result.conclusionCode} requestId={result.requestId} />
      </Guidance>}
    <section className="card-stack" aria-label="分析结论">
      {result.topicConclusion && <TopicConclusion report={result.topicConclusion} sectionNames={sectionNames} />}
      {unitOutcomes.length > 0 && <UnitOutcomes units={unitOutcomes} collapsed={Boolean(result.topicConclusion)} sectionNames={sectionNames} />}
      {!hasConclusions && !limited && <Empty kind="filter">当前检索条件下暂无可展示的结论。</Empty>}
    </section>
    {!!result.notices?.length && <Guidance><ul className="topic-preview-notes">{result.notices.map((notice, index) => <li key={index}>{notice}</li>)}</ul></Guidance>}
  </div>
}

export function TopicEffectPreview({ path, exists, csrf, active: _active, config, draftRevision, valid, units, assets, editorId }: {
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
}) {
  const previewHintId = useId()
  const [historyState, setHistoryState] = useState<TopicHistoryState>(() => exists ? { status: 'loading' } : { status: 'loaded', exists: false })
  const [runState, setRunState] = useState<TopicPreviewState>()
  // 本次生成的执行日志：生成期间逐条显示，得到结论后隐藏；失败时保留，便于查看停在哪一步。
  const [activity, setActivity] = useState<PiActivity[]>([])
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
    })
  }

  const body = !search?.error ? buildPreviewBody(params) : undefined

  // 数据与图形卡片按页签读取，不生成结论；首次打开时自动读取，之后由用户刷新。
  const [view, setView] = useState<TopicPreviewView>('conclusion')
  const [typed, setTyped] = useState<Partial<Record<TypedView, TypedPreview>>>({})
  const typedRequests = useRef<Partial<Record<TypedView, AbortController>>>({})
  const typedView = view === 'conclusion' ? undefined : view
  const typedPreview = typedView && typed[typedView]

  /** 读取一种输出；同一页签的新请求取代旧请求，期间保留已显示的内容。 */
  async function loadTyped(kind: TypedView, requestBody: string) {
    typedRequests.current[kind]?.abort()
    const controller = typedRequests.current[kind] = new AbortController()
    setTyped(current => ({ ...current, [kind]: { ...current[kind], body: requestBody, loading: true, error: undefined } }))
    try {
      const response = await admin<{ generatedAt: string; result: TypedResult }>(path + '/effect-preview', {
        method: 'POST', csrf, signal: controller.signal, body: { ...JSON.parse(requestBody), type: kind },
      })
      if (!controller.signal.aborted) setTyped(current => ({ ...current, [kind]: { body: requestBody, loading: false, result: response.result, generatedAt: response.generatedAt } }))
    } catch (error) {
      if (!controller.signal.aborted) setTyped(current => ({ ...current, [kind]: { ...current[kind], body: requestBody, loading: false, error } }))
    }
  }

  const loadFirst = useEffectEvent(() => { if (typedView && body) void loadTyped(typedView, body) })
  const needsFirstLoad = exists && typedView !== undefined && !typedPreview && body !== undefined
  useEffect(() => { if (needsFirstLoad) loadFirst() }, [needsFirstLoad, typedView])
  useEffect(() => {
    const requests = typedRequests.current
    return () => { requests.data?.abort(); requests.chart?.abort(); typedRequests.current = {}; setTyped({}) }
  }, [path])

  function triggerGenerate(refresh: boolean, explicitBody?: string) {
    const requestBody = explicitBody ?? body
    if (!requestBody) return
    const id = nextRunId.current++
    setRunRequest({ id, path, body: requestBody, refresh })
  }

  // Load persisted historical preview once per saved topic. When history exists,
  // display it immediately without generating a new preview until manually clicked.
  // 新建主题自动保存后 exists 由假变真：还没有历史记录，保留正在生成或已展示的预览。
  const wasNew = useRef(!exists)
  useEffect(() => {
    if (exists && wasNew.current) {
      wasNew.current = false
      return
    }
    setRunRequest(undefined)
    setRunState(undefined)
    setActivity([])
    if (!exists) {
      setHistoryState({ status: 'loaded', exists: false })
      return
    }
    const controller = new AbortController()
    setHistoryState({ status: 'loading' })
    // 打开页面时接回仍在进行或尚未取回结果的生成任务。
    setRunRequest({ id: nextRunId.current++, path, body: '', refresh: false, attach: true })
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
    let begun = !runRequest.attach
    if (begun) setRunState({ status: 'running' })
    let retained: TopicPreviewResponse | undefined
    let received = false
    const log: PiActivity[] = []
    setActivity([])
    async function run() {
      if (signal.aborted) return
      try {
        const payload = runRequest!.attach ? undefined : { ...JSON.parse(runRequest!.body), ...(runRequest!.refresh ? { refresh: true } : {}) }
        const data = await runAgentTask<TopicPreviewResponse, TopicPreviewResponse | PiActivity>(runRequest!.path + '/effect-preview', {
          csrf, body: payload, signal, editorId,
        }, partial => {
          if (signal.aborted) return
          if (!begun) { begun = true; setRunState({ status: 'running' }) }
          // 同一条流交替传送执行日志（含 stage）与中间结果。
          if ('stage' in partial) {
            appendPiActivity(log, partial, received)
            received = true
            setActivity([...log])
            return
          }
          received = true
          retained = partial
          setRunState({ status: 'data', data: partial, signal })
        }, () => { log.length = 0; received = false })
        if (!signal.aborted && data) {
          const generatedAt = data.generatedAt ?? data.cachedAt
          setRunState({ status: 'complete', data, fromHistory: false, generatedAt })
          const hasAny = Boolean(data.topicConclusion || data.unitConclusions?.some(unit => unit.conclusion))
          if (hasAny && !data.fallback && !data.conclusionError) {
            setHistoryState({ status: 'loaded', exists: true, data, generatedAt })
          }
        }
      } catch (error) {
        if (signal.aborted || !begun) return
        if (retained && previewProcessingFailed(error)) {
          const fallback = retained.fallback ?? { mode: 'sample-only' }
          setRunState({ status: 'complete', data: { ...retained, fallback, failure: error }, fromHistory: false })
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
  }, [csrf, editorId, runRequest])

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
  const concluded = displayed?.status === 'complete' && Boolean(displayed.data.topicConclusion || displayed.data.unitConclusions?.some(unit => unit.conclusion))
  // 检索表单的提交按钮已能读取数据、图形卡片并首次生成结论；标题栏只保留它做不到的「重新生成」。
  const searchable = !duplicate && !assetsUnavailable && definitions.length > 0
  const finished = useFinished(running, concluded && activity.length > 0)
  const sectionNames = new Map(
    (Array.isArray(config.sections) ? config.sections as JsonObject[] : [])
      .map(s => [textValue(s.sectionCode), textValue(s.title) || textValue(s.sceneCode)] as const)
      .filter(([k, v]) => Boolean(k && v)),
  )

  return <Card icon={FileBarChart2} title="效果预览" className="topic-effect-card"
    help="先取得各分析单元所引用版本的结论与加工后的数据，再按设计思路做深度分析，通常需要几分钟。单元草稿的修改发布后才会生效。" actions={<>
    {typedView ? !searchable && <Button className="compact-button" busy={typedPreview?.loading} disabled={!exists || !body || typedPreview?.loading}
      onClick={() => body && void loadTyped(typedView, body)}>{!typedPreview?.loading && <RefreshCw size={16} aria-hidden="true" />}{typedPreview?.loading ? '正在刷新…' : '刷新'}</Button>
    : (!searchable || hasHistory || hasDisplayedResult) && <Button primary={names.length === 0} className="compact-button" busy={running} disabled={!body || running}
      onClick={() => triggerGenerate(hasHistory || hasDisplayedResult)}>
      {running ? '正在生成…' : hasHistory || hasDisplayedResult ? '重新生成预览' : '生成预览'}
    </Button>}
  </>}>
    <div className="fields topic-preview-body">
      <Segmented label="预览内容" active={view}>{topicPreviewViews.map(([id, name]) =>
        <Button key={id} className="compact-button" aria-pressed={view === id} onClick={() => setView(id)}>{name}</Button>)}</Segmented>
      {searchable && <form key={searchKey} className="topic-preview-search" aria-label="预览检索条件" aria-describedby={previewHintId}
        onChange={event => {
          if (!(event.nativeEvent instanceof InputEvent && event.nativeEvent.isComposing)) updateParameters(event.currentTarget)
        }}
        onCompositionEnd={event => updateParameters(event.currentTarget)}
        onSubmit={event => {
          event.preventDefault()
          const parsed = updateParameters(event.currentTarget)
          if (parsed.error) return
          const nextBody = buildPreviewBody(parsed.params)
          if (!nextBody) return
          if (!typedView) triggerGenerate(false, nextBody)
          else if (exists) void loadTyped(typedView, nextBody)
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
          <Button primary type="submit" disabled={!valid || !hasUnits || !names.length || (typedView ? !exists || typedPreview?.loading : running)}>按检索条件预览</Button>
        </div>
        <small id={previewHintId}>留空时使用已配置的默认值，修改后点击「按检索条件预览」更新。</small>
        {search?.error && <Guidance tone="warning"><span role="status">{search.error}</span></Guidance>}
      </form>}
      {/* 生成期间显示执行日志，结论出现后隐藏；没有结论时保留，便于查看停在哪一步。 */}
      {!typedView && (running || finished || activity.length > 0 && !concluded) && <PiAgentActivity pages={activity} running={running} finished={finished} task="主题预览"
        onStop={exists ? () => stopAgentTask(path + '/effect-preview', csrf) : undefined} />}
      {typedView ? !hasUnits ? <Empty>添加分析单元后可查看{typedView === 'data' ? '数据' : '图形卡片'}。</Empty>
        : !exists ? <Empty>主题自动保存后可查看。</Empty>
        : typedPreview ? <TypedPreviewContent view={typedView} preview={typedPreview} stale={body !== undefined && body !== typedPreview.body} retry={() => void loadTyped(typedView, body ?? typedPreview.body)} />
        : duplicate ? <Guidance tone="warning">引用单元的检索参数 {duplicate} 声明冲突。</Guidance>
        : !valid ? <Guidance tone="warning">当前主题配置有待完善。</Guidance>
        : assets.error ? <PreviewProcessingNotice error={assets.error} fallback="部分统一参数不可用。" />
        : <Loading label="正在准备预览" />
        : historyState.status === 'loading' && !displayed ? <Loading shape="report" label="正在读取历史预览" />
        : !hasUnits ? <Empty>添加分析单元后可生成主题预览。</Empty>
        : !valid && !displayed ? <Guidance tone="warning">当前主题配置有待完善。</Guidance>
        : assetsUnavailable && !displayed ? assets.loading ? <Loading label="正在读取检索参数" />
          : assets.error ? <PreviewProcessingNotice error={assets.error} fallback="部分统一参数不可用。" /> : <Guidance tone="warning">部分统一参数不可用。</Guidance>
        : duplicate && !displayed ? <Guidance tone="warning">引用单元的检索参数 {duplicate} 声明冲突。</Guidance>
        : !displayed ? <Empty>尚未生成主题效果预览，点击「生成预览」开始生成。</Empty>
        : displayed.status === 'running' || displayed.status === 'data' ? null
        : displayed.status === 'error' ? <PreviewProcessingNotice error={displayed.error} fallback="本次暂无可展示的主题预览。" />
        : <TopicPreviewResults result={displayed.data} fromHistory={displayed.fromHistory} generatedAt={displayed.generatedAt}
            sectionNames={sectionNames} />}
    </div>
  </Card>
}
