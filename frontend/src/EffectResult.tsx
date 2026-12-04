import { useEffect, useId, useRef, useState, type ReactNode } from 'react'
import { admin, adminPreviewStream, APIError, defaultBusinessTimeZone, formatTime, textValue, type JsonObject } from './api'
import { makeParams } from './Preview'
import { Badge, Button, Card, Empty, Guidance, Loading, Select, TextInput, useLoad } from './ui'
import { type ParameterAsset } from './parameterAssetConfig'
import { PreviewProcessingNotice, previewProcessingFailed, withPreviewConnectionRecovery, type PreviewFallback } from './previewProcessing'
import { topicPreviewDefinitions, topicPreviewSearchConfig } from './topicPreviewSearch'
import type { UnitVersions } from './topicUnits'
import { ConclusionText, TopicConclusion, type TopicConclusionReport } from './TopicConclusion'
import { RuleBudgetPreview, type VerifiedBudgetResult } from './VerifiedBudgetEffect'

import { RuleDiagnostics, type RuleDiagnostic } from './RuleDiagnostics'
import { appendPiActivity, PiAgentActivity, type PiActivity } from './PiAgentActivity'

type RenderedEffect = {
  title: string
  html: string
  sampleRows: number[]
  notes: string[]
  verification?: VerifiedBudgetResult
}

type RowResult = { sourceRowCount: number; resultRowCount: number; droppedRowCount: number }

type PreviewResponse = {
  capabilityGaps?: RuleDiagnostic[]
  preview: RenderedEffect | null
  fallback?: PreviewFallback
  sampleKind?: 'processed' | 'source' | 'grouped'
  groupResult?: { sourceRowCount: number; keptRowCount: number; groupCount: number }
  rowResult?: RowResult
  sampleCount: number
  sourceRowCount?: number
  truncated: boolean
  scanLimited: boolean
}

type PublishedCard = { name: string; datasetId: string; refreshable?: boolean; card: PreviewResponse | null }

function unwrittenRowSummary({ rowResult, preview }: Pick<PreviewResponse, 'rowResult' | 'preview'>) {
  if (!rowResult || preview?.verification || preview?.html?.trim() || preview?.notes?.length) return
  const { sourceRowCount, resultRowCount, droppedRowCount } = rowResult
  if (![sourceRowCount, resultRowCount, droppedRowCount].every(n => Number.isSafeInteger(n) && n >= 0) ||
    sourceRowCount !== resultRowCount + droppedRowCount) return
  return '本次样本 ' + sourceRowCount + ' 条，保留 ' + resultRowCount + ' 条，剔除 ' + droppedRowCount + ' 条。'
}

export function PublishedRulePreview({ path, version }: { path: string; version: number }) {
  const url = path + '/published-rule-preview?version=' + version
  const result = useLoad(signal => withPreviewConnectionRecovery(() => admin<{ cards: PublishedCard[] }>(url, { signal }), signal), url)
  if (result.loading) return <Loading label="正在读取版本预览" />
  if (result.error) return <PreviewProcessingNotice error={result.error} fallback="当前没有可展示的版本预览。" />
  const cards = result.data?.cards ?? []
  if (!cards.length || cards.every(item => item.card === null)) {
    return <Empty>此版本尚未保存效果预览，可在规则配置的“版本”中打开对应版本的详情并补存。</Empty>
  }
  return <div className="rule-preview-datasets topic-unit-results">{cards.map(({ name, card }, index) => {
    const summary = card && unwrittenRowSummary(card)
    return <section key={index}>
      {!card?.preview?.notes?.length && <RuleDiagnostics items={card?.capabilityGaps} />}
      {cards.length > 1 && (summary || card?.preview?.title !== name) && <h4>{name}</h4>}
      {summary ? <p>{summary}</p> : card?.preview ? <EffectContent effect={card.preview} />
        : card ? <Empty>{card.sampleCount ? '此版本暂无可展示的分析结论。' : '当前口径下没有符合条件的数据。'}</Empty>
        : <Empty>此数据集暂未保存效果预览。</Empty>}
    </section>
  })}</div>
}

type PreviewOutcome<T> = { data: T } | { error: unknown }
type UnitConclusionResponse = { unitConclusion: TopicConclusionReport | null; fallback?: PreviewFallback & { message?: string } }
type RulePreviewDataset = { id: string; name: string; status: 'ready' | 'unconfigured' | 'conflicted' }

/** Runs one opened preview in dataset order and keeps a single paginated log. */
export function RuleEffectResults({ path, csrf, input, datasets, explicitDatasets, onStaleOptimization }: {
  path: string; csrf: string; input: string; datasets: RulePreviewDataset[]; explicitDatasets: boolean
  onStaleOptimization: () => boolean
}) {
  const [results, setResults] = useState<Record<string, PreviewOutcome<PreviewResponse>>>({})
  const [conclusion, setConclusion] = useState<PreviewOutcome<UnitConclusionResponse>>()
  const [pages, setPages] = useState<PiActivity[]>([])
  const [running, setRunning] = useState(true)
  const readyIDs = JSON.stringify(datasets.filter(dataset => dataset.status === 'ready').map(dataset => dataset.id))
  const allReady = datasets.every(dataset => dataset.status === 'ready')

  useEffect(() => {
    const controller = new AbortController()
    const { signal } = controller
    const requestInput = JSON.parse(input)
    const history: PiActivity[] = []
    setResults({})
    setConclusion(undefined)
    setPages([])
    setRunning(true)

    function query<Result>(action: string, body: object) {
      let received = false
      return withPreviewConnectionRecovery(() => adminPreviewStream<Result, PiActivity>(path + action, {
        method: 'POST', csrf, signal, body,
      }, event => {
        if (signal.aborted) return
        appendPiActivity(history, event, received)
        received = true
        setPages([...history])
      }), signal, () => !received)
    }

    function stale(error: unknown) {
      return error instanceof APIError && error.body.field === '/optimization' &&
        error.body.details?.reason === 'STALE_RULE_OPTIMIZATION' && onStaleOptimization()
    }

    async function run() {
      if (signal.aborted) return
      let failed = false
      try {
        for (const id of JSON.parse(readyIDs) as string[]) {
          try {
            const data = await query<PreviewResponse>('/rule-application-preview', {
              ...requestInput, datasetId: explicitDatasets ? id : undefined,
            })
            if (signal.aborted) return
            setResults(current => ({ ...current, [id]: { data } }))
          } catch (error) {
            if (signal.aborted || stale(error)) return
            setResults(current => ({ ...current, [id]: { error } }))
            failed = true
          }
        }
        if (allReady && !failed) {
          try {
            const data = await query<UnitConclusionResponse>('/rule-conclusion-preview', requestInput)
            if (!signal.aborted) setConclusion({ data })
          } catch (error) {
            if (!signal.aborted && !stale(error)) setConclusion({ error })
          }
        }
      } finally {
        if (!signal.aborted) setRunning(false)
      }
    }

    // Strict Mode can discard the initial mount before any request is needed.
    queueMicrotask(() => void run())
    return () => controller.abort()
  }, [path, csrf, input, readyIDs, allReady, explicitDatasets, onStaleOptimization])

  return <div className="rule-preview-datasets spaced" role="region" aria-label="规则预览结论">
    {running ? <PiAgentActivity pages={pages} running task="效果预览" /> : pages.length > 0 &&
      <details className="rule-flow-disclosure">
        <summary>查看本次预览进度</summary>
        <div className="rule-disclosure-content"><PiAgentActivity pages={pages} running={false} task="效果预览" /></div>
      </details>}
    {datasets.map(({ id, name, status }) => {
      const result = results[id]
      return <section key={id}>
        <h3>{name}</h3>
        {status === 'unconfigured' ? <Empty>此数据集还没有配置结果表。</Empty>
          : status === 'conflicted' ? <Empty>解决适用于此数据集的规则冲突后，可预览结论。</Empty>
          : !result ? <Loading label="正在处理数据集" />
          : 'error' in result ? <PreviewProcessingNotice error={result.error} fallback="当前没有可展示的效果预览。" />
          : <DatasetConclusion data={result.data} name={name} />}
      </section>
    })}
    {allReady && <section className="unit-processed-conclusion" aria-label="单元综合结论">
      {!conclusion ? running ? <Loading label="正在汇总加工结果" /> : <Empty>请处理数据集的问题后重新预览。</Empty>
        : 'error' in conclusion ? <PreviewProcessingNotice error={conclusion.error} fallback="综合结论暂未生成。" />
        : conclusion.data.unitConclusion ? <TopicConclusion report={conclusion.data.unitConclusion} label="单元综合结论" />
        : <Empty>{conclusion.data.fallback?.message || '本次加工结果没有符合规则的结论。'}</Empty>}
    </section>}
  </div>
}

/** Shows the statistics and verified conclusion for a completed dataset. */
function DatasetConclusion({ data, name }: { data: PreviewResponse; name: string }) {
  return <>
    <div className="preview-summary spaced" role="status">
      <span>{data.sourceRowCount ?? data.groupResult?.sourceRowCount ?? data.rowResult?.sourceRowCount ?? data.sampleCount} 条样本</span>
      {data.groupResult && <span>{data.groupResult.groupCount} 个分组</span>}
      {data.scanLimited && <Badge tone="warning">达到扫描上限</Badge>}
      {data.truncated && <Badge>还有样本</Badge>}
    </div>
    {!data.preview?.notes?.length && <RuleDiagnostics items={data.capabilityGaps} />}
    {data.fallback?.mode === 'oracle-only' && <Guidance><p role="status">本次预览使用 Oracle 独立复算的样本结果。</p></Guidance>}
    <RuleDatasetResult data={data} name={name} />
  </>
}

function RuleDatasetResult({ data, name }: { data: PreviewResponse; name: string }) {
  const { preview, rowResult, groupResult } = data
  if (preview?.verification) return <RuleBudgetPreview verification={preview.verification} view="conclusions" />
  if (!(data.sourceRowCount ?? groupResult?.sourceRowCount ?? rowResult?.sourceRowCount ?? data.sampleCount)) return <Empty>当前参数下没有匹配数据。</Empty>
  const summary = unwrittenRowSummary(data)
  if (summary) return <p>{summary}</p>
  if (!preview) return <Empty>本次暂无可展示的规则结论。</Empty>
  return <>
    {!rowResult && !groupResult && data.sampleKind !== 'processed' && <p className="muted">基于来源样本的观察</p>}
    <EffectContent effect={preview} showTitle={preview.title !== name}>
      {!rowResult && Boolean(preview.sampleRows?.length) && <small>依据样本行 {preview.sampleRows.join('、')}</small>}
    </EffectContent>
  </>
}

function EffectContent({ effect, children, heading: Heading = 'h4', showTitle = true }: {
  effect: RenderedEffect
  children?: ReactNode
  heading?: 'h3' | 'h4'
  showTitle?: boolean
}) {
  return <div className="rule-preview-result">
    {showTitle && <Heading>{effect.title}</Heading>}
    {effect.verification ? <RuleBudgetPreview verification={effect.verification} view="conclusions" />
      : <div className="rule-preview-html" dangerouslySetInnerHTML={{ __html: effect.html }} />}
    {!!effect.notes?.length && <ul className="rule-flow-notes">{effect.notes.map((note, index) => <li key={index}>{note}</li>)}</ul>}
    {children}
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
  preview: RenderedEffect | null
  fallback?: PreviewFallback
  otherPreview?: RenderedEffect
  topicConclusion?: TopicConclusionReport
  unitConclusions?: UnitOutcome[]
  conclusionError?: string
  notices: string[]
}

const previewBusinessDay = new Intl.DateTimeFormat('en-CA', { timeZone: defaultBusinessTimeZone, dateStyle: 'short' })
type TopicPreviewState = { key: string; status: 'data'; data: TopicPreviewResponse; signal: AbortSignal }
  | { key: string; status: 'complete'; data: TopicPreviewResponse }
  | { key: string; status: 'error'; error: unknown }

function TopicPreviewResults({ result, pending }: { result: TopicPreviewResponse; pending: boolean }) {
  const verified = result.preview?.verification
  const written = verified ? result.otherPreview : result.preview
  const datasetsByUnit = new Map<string, VerifiedBudgetResult['datasets']>()
  for (const dataset of verified?.datasets ?? []) {
    if (!dataset.conclusions?.length) continue
    const key = dataset.sectionCode || dataset.unit || ''
    const datasets = datasetsByUnit.get(key) ?? []
    datasets.push(dataset)
    datasetsByUnit.set(key, datasets)
  }
  const unitConclusions = [...datasetsByUnit].map(([code, datasets]) => <section className="topic-conclusion-unit" key={code}>
    {datasets[0].unit && <h3>{datasets[0].unit}</h3>}
    {datasets.map((dataset, index) => <div className="topic-conclusion-dataset" key={index}>
      <h4>{dataset.name}</h4>
      {dataset.partial && <p className="muted">以下结论基于本次已核对的样本。</p>}
      <ul>{dataset.conclusions?.map((conclusion, index) => <li key={index}>
        <ConclusionText text={conclusion.summary} parts={conclusion.summaryParts} />
      </li>)}</ul>
    </div>)}
  </section>)
  const limited = Boolean(result.fallback || result.conclusionError)
  const unitOutcomes = result.unitConclusions ?? []
  const hasConclusions = Boolean(result.topicConclusion || written || unitConclusions.length || unitOutcomes.some(unit => unit.conclusion))
  return <div className="fields topic-preview-results">
    {result.cachedAt && <small>已使用当天缓存 · 数据查询于 {formatTime(result.cachedAt)}</small>}
    {pending && <Loading label="正在生成分析结论" />}
    {!pending && limited && <Guidance><p role="status">{hasConclusions
      ? '本次分析结论暂未完整生成，可查看已有结果。' : '本次分析结论暂未完整生成。'}</p></Guidance>}
    {!pending && <section className="card-stack" aria-label="分析结论">
      {datasetsByUnit.size > 0 && <Badge tone="success">基于 Oracle 已复算的数据</Badge>}
      {result.topicConclusion && <TopicConclusion report={result.topicConclusion} />}
      {!result.topicConclusion && unitConclusions.length > 0 && <div className="topic-report-sections">{unitConclusions}</div>}
      {unitOutcomes.length > 0 && <UnitOutcomes units={unitOutcomes} collapsed={Boolean(result.topicConclusion)} />}
      {written && <EffectContent effect={written} heading="h3" />}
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
    ? JSON.stringify({ draftRevision, config: topicPreviewSearchConfig(config), params }) : undefined
  // Reopening the same editor after midnight must request the new business day's results.
  const cacheDay = config.dailyCacheEnabled === true ? previewBusinessDay.format(new Date()) : undefined
  const key = JSON.stringify([path, editorId, body, versionKey, retry, cacheDay])
  const current = result?.key === key && (result.status !== 'data' || !result.signal.aborted) ? result : undefined
  const settled = current?.status === 'complete' || current?.status === 'error'

  function updateParameters(form: HTMLFormElement, debounce: boolean) {
    const values = Object.fromEntries([...new FormData(form)].map(([name, value]) => [name, textValue(value)]))
    const overrides = definitions.filter(parameter => {
      const value = values[textValue(parameter.name)]
      return value && value !== textValue(parameter.default)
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
          const fallback = retained.fallback ?? { mode: retained.preview?.verification ? 'oracle-only' : 'sample-only' }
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
          const defaultValue = textValue(param.default)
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
            placeholder={shape === 'list' ? '逗号分隔或 JSON 数组' : shape === 'range' ? '下界,上界 或 JSON 对象'
              : param.type === 'date' || param.type === 'timestamp' ? format : undefined}
            pattern={!shaped && param.type === 'date' ? datePattern : undefined} />
        })}
          <Button primary type="submit" disabled={!valid || !hasUnits || !names.length}>按检索条件预览</Button>
        </div>
        <small id={previewHintId}>打开时使用默认参数，修改后自动更新预览。</small>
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
