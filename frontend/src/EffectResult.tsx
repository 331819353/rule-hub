import { FileText, Table2 } from 'lucide-react'
import { useEffect, useId, useMemo, useRef, useState, type ReactNode } from 'react'
import { admin, adminPreviewStream, APIError, defaultBusinessTimeZone, formatTime, textValue, type JsonObject } from './api'
import { makeParams, ResultsTable, type PreviewSection } from './Preview'
import { Badge, Button, Card, Empty, Guidance, Loading, Select, TextInput, useLoad } from './ui'
import { type ParameterAsset } from './parameterAssetConfig'
import { PreviewProcessingNotice, previewProcessingFailed, withPreviewConnectionRecovery, type PreviewFallback } from './previewProcessing'
import { topicPreviewDefinitions, topicPreviewSearchConfig } from './topicPreviewSearch'
import type { UnitVersions } from './topicUnits'
import { ConclusionText, TopicConclusion, type TopicConclusionReport } from './TopicConclusion'
import { RuleBudgetPreview, VerifiedBudgetEffect, type VerifiedBudgetResult } from './VerifiedBudgetEffect'

import { RuleDiagnostics, type RuleDiagnostic } from './RuleDiagnostics'

type RenderedEffect = {
  title: string
  html: string
  sampleRows: number[]
  notes: string[]
  verification?: VerifiedBudgetResult
}

export type RulePreviewView = 'data' | 'conclusions'

type RowDecision = {
  ruleId: string; ruleName?: string; field?: string; value?: unknown; operator?: string; threshold?: string
  status: 'match' | 'no_match' | 'unknown'; label?: string
}
type RowConclusion = { evidence: JsonObject; decisions: RowDecision[]; style?: NonNullable<PreviewSection['rows'][number]['style']> }
type RowResult = { sourceRowCount: number; resultRowCount: number; droppedRowCount: number; conclusions: RowConclusion[] }

type PreviewResponse = {
  capabilityGaps?: RuleDiagnostic[]
  preview: RenderedEffect | null
  fallback?: PreviewFallback
  sample: PreviewSection
  sampleKind?: 'processed' | 'source' | 'grouped'
  groupResult?: { sourceRowCount: number; keptRowCount: number; groupCount: number }
  rowResult?: RowResult
  sampleCount: number
  sourceRowCount?: number
  truncated: boolean
  scanLimited: boolean
}

type PublishedCard = { name: string; datasetId: string; refreshable?: boolean; card: Omit<PreviewResponse, 'sample'> | null }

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

/** Runs the scoped dataset request in the editor's serial queue and keeps the
 * resulting sample available when the reader switches projections. */
export function DatasetRulePreview({ path, csrf, input, datasetId, name, view, onStaleOptimization, enqueue }: {
  path: string
  csrf: string
  input: string
  datasetId?: string
  name: string
  view: RulePreviewView
  onStaleOptimization: () => boolean
  enqueue: (work: () => Promise<void>) => void
}) {
  const [response, setResponse] = useState<{ key: string; data: PreviewResponse } | { key: string; error: unknown }>()
  const previewInput = useMemo(() => JSON.parse(input), [input])
  const requestKey = JSON.stringify([path, input, datasetId])
  const alreadyRendered = response?.key === requestKey && 'data' in response

  useEffect(() => {
    if (alreadyRendered) return
    const controller = new AbortController()
    const { signal } = controller
    async function request() {
      if (signal.aborted) return
      try {
        const data = await withPreviewConnectionRecovery(() => admin<PreviewResponse>(path, {
          method: 'POST', csrf, signal, body: { ...previewInput, datasetId },
        }), signal)
        if (!signal.aborted) setResponse({ key: requestKey, data })
      } catch (error) {
        if (signal.aborted) return
        // Only stale cards can be refreshed. Conflicts and permission errors
        // keep their own message and do not start a polishing request.
        if (previewInput.optimization && error instanceof APIError && error.body.field === '/optimization' &&
          error.body.details?.reason === 'STALE_RULE_OPTIMIZATION' && onStaleOptimization()) return
        setResponse({ key: requestKey, error })
      }
    }
    enqueue(request)
    return () => controller.abort()
  }, [path, csrf, previewInput, datasetId, requestKey, alreadyRendered, onStaleOptimization, enqueue])

  if (response?.key !== requestKey) return <Loading label="效果预览渲染中" />
  if ('error' in response) return <PreviewProcessingNotice error={response.error} fallback="当前没有可展示的效果预览。" />
  const data = response.data
  return <>
    <div className="preview-summary spaced" role="status">
      <span>{data.sourceRowCount ?? data.groupResult?.sourceRowCount ?? data.rowResult?.sourceRowCount ?? data.sampleCount} 条样本</span>
      {data.groupResult && <span>{data.groupResult.groupCount} 个分组</span>}
      {data.scanLimited && <Badge tone="warning">达到扫描上限</Badge>}
      {data.truncated && <Badge>还有样本</Badge>}
    </div>
    {(view === 'data' || !data.preview?.notes?.length) && <RuleDiagnostics items={data.capabilityGaps} />}
    {data.fallback?.mode === 'oracle-only' && <Guidance><p role="status">本次预览使用 Oracle 独立复算的样本结果。</p></Guidance>}
    <RuleDatasetResult data={data} name={name} view={view} />
  </>
}

/** Requests one report after the dataset previews have settled, then reuses it
 * across tab switches until the saved revision or effective rule input changes. */
export function UnitRuleConclusion({ path, csrf, input, active, enqueue }: {
  path: string; csrf: string; input: string; active: boolean; enqueue: (work: () => Promise<void>) => void
}) {
  const key = JSON.stringify([path, input])
  const [state, setState] = useState<{key: string; report?: TopicConclusionReport; message?: string; error?: unknown}>()
  const settled = state?.key === key
  useEffect(() => {
    if (!active || settled) return
    const controller = new AbortController()
    const signal = controller.signal
    enqueue(async () => {
      if (signal.aborted) return
      try {
        const data = await admin<{unitConclusion: TopicConclusionReport | null; fallback?: PreviewFallback & {message?: string}}>(path + '/rule-conclusion-preview', {
          method: 'POST', csrf, signal, body: JSON.parse(input),
        })
        if (!signal.aborted) setState({key, report: data.unitConclusion ?? undefined, message: data.fallback?.message})
      } catch (error) {
        if (!signal.aborted) setState({key, error})
      }
    })
    return () => controller.abort()
  }, [active, settled, key, path, input, csrf, enqueue])
  if (!active) return null
  return <section className="unit-processed-conclusion" aria-label="单元综合结论">
    {!settled ? <Loading label="正在汇总加工结果" /> : state.error ?
      <PreviewProcessingNotice error={state.error} fallback="综合结论暂未生成。" /> :
      state.report ? <TopicConclusion report={state.report} label="单元综合结论" /> :
      <Empty>{state.message || '本次加工结果没有符合规则的结论。'}</Empty>}
  </section>
}

function RuleDatasetResult({ data, name, view }: { data: PreviewResponse; name: string; view: RulePreviewView }) {
  const { preview, rowResult, groupResult } = data
  if (preview?.verification) return <RuleBudgetPreview verification={preview.verification} view={view} />
  if (view === 'data') {
    if (!data.sampleCount) return <Empty>{data.sourceRowCount || rowResult?.droppedRowCount || groupResult?.sourceRowCount
      ? '本次样本经规则处理后没有保留记录。' : '当前参数下没有匹配数据。'}</Empty>
    return <div className="rule-preview-result">
      <p className="muted">{groupResult ? '分组汇总' : data.sampleKind === 'processed' ? '规则处理后的样本' : '来源数据样本'}</p>
      <ResultsTable section={data.sample} label={name + '的预览样本'} />
    </div>
  }
  if (!(data.sourceRowCount ?? groupResult?.sourceRowCount ?? rowResult?.sourceRowCount ?? data.sampleCount)) return <Empty>当前参数下没有匹配数据。</Empty>
  const summary = unwrittenRowSummary(data)
  if (summary) return <p>{summary}</p>
  if (!preview) return <Empty>本次只取得数据样本，暂无可展示的规则结论。</Empty>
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
    {effect.verification ? <VerifiedBudgetEffect verification={effect.verification} />
      : <div className="rule-preview-html" dangerouslySetInnerHTML={{ __html: effect.html }} />}
    {!!effect.notes?.length && <ul className="rule-flow-notes">{effect.notes.map((note, index) => <li key={index}>{note}</li>)}</ul>}
    {children}
  </div>
}

type TopicPreviewSample = PreviewSection & { name: string }

type TopicPreviewResponse = {
  cachedAt?: string
  preview: RenderedEffect | null
  fallback?: PreviewFallback
  otherPreview?: RenderedEffect
  otherData?: TopicPreviewSample[]
  topicConclusion?: TopicConclusionReport
  conclusionError?: string
  notices: string[]
}

type TopicPreviewView = 'conclusions' | 'data'
const previewBusinessDay = new Intl.DateTimeFormat('en-CA', { timeZone: defaultBusinessTimeZone, dateStyle: 'short' })
type TopicPreviewState = { key: string; status: 'data'; data: TopicPreviewResponse; signal: AbortSignal }
  | { key: string; status: 'complete'; data: TopicPreviewResponse }
  | { key: string; status: 'error'; error: unknown }

function TopicPreviewResults({ result, pending, selectedView, setView }: {
  result: TopicPreviewResponse; pending: boolean; selectedView?: TopicPreviewView; setView: (view: TopicPreviewView) => void
}) {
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
  const highlightedSamples = (result.otherData ?? []).map(sample => ({
    ...sample, rows: (sample.rows ?? []).filter(row => row.style?.row?.highlight || Object.values(row.style?.cells ?? {}).some(cell => cell.highlight)),
  })).filter(sample => sample.rows.length > 0)
  const limited = Boolean(result.fallback || result.conclusionError)
  const hasConclusions = Boolean(result.topicConclusion || written || unitConclusions.length || highlightedSamples.length)
  const hasData = Boolean(verified || result.otherData?.length)
  const view = selectedView ?? (pending || (limited && hasData && !hasConclusions) ? 'data' : 'conclusions')
  const limitedNotice = hasData && !hasConclusions ? '本次分析结论暂未完整生成，已保留可用数据。'
    : hasConclusions ? '本次分析结论暂未完整生成，可查看已有结果。' : '本次分析结论暂未完整生成。'
  return <div className="fields topic-preview-results">
    {result.cachedAt && <small>已使用当天缓存 · 数据查询于 {formatTime(result.cachedAt)}</small>}
    <div className="topic-results-header">
      <nav className="topic-result-tabs" aria-label="预览输出">
        <Button aria-pressed={view === 'conclusions'}
          onClick={() => setView('conclusions')}><FileText size={16} aria-hidden="true" />分析结论</Button>
        <Button aria-pressed={view === 'data'}
          onClick={() => setView('data')}><Table2 size={16} aria-hidden="true" />处理后数据</Button>
      </nav>
      {pending && <Loading label="正在生成分析结论" />}
    </div>
    {!pending && limited && <Guidance><p role="status">{limitedNotice}</p></Guidance>}
    {view === 'conclusions' ? !pending && <section className="card-stack" aria-label="分析结论">
      {datasetsByUnit.size > 0 && <Badge tone="success">基于 Oracle 已复算的数据</Badge>}
      {result.topicConclusion && <TopicConclusion report={result.topicConclusion} />}
      {!result.topicConclusion && unitConclusions.length > 0 && <div className="topic-report-sections">{unitConclusions}</div>}
      {written && <EffectContent effect={written} heading="h3" />}
      {highlightedSamples.map((sample, index) => <section className="topic-conclusion-unit" key={index}>
        <div className="inline-heading">
          <h3>{[sample.title, sample.name].filter(Boolean).join(' · ')}</h3>
          <small>命中样式规则的样本</small>
        </div>
        <ResultsTable section={sample} label={sample.name + '的样式规则命中记录'} />
      </section>)}
      {!hasConclusions && !limited && <Empty>当前检索条件下暂无可展示的结论。</Empty>}
    </section> : <section className="card-stack" aria-label="处理后数据">
      {verified && <VerifiedBudgetEffect verification={verified} />}
      {result.otherData?.map((sample, index) => <section className="topic-conclusion-unit" key={index}>
        <div className="inline-heading">
          <h3>{[sample.title, sample.name].filter(Boolean).join(' · ')}</h3>
          <small>数据样本</small>
        </div>
        <ResultsTable section={sample} label={sample.name} />
      </section>)}
      {!verified && !result.otherData?.length && <Empty>当前检索条件下没有匹配数据。</Empty>}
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
  const [view, setView] = useState<TopicPreviewView>()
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
        : <TopicPreviewResults result={current.data} pending={current.status === 'data'}
          selectedView={view} setView={setView} />}
    </div>
  </Card>
}
