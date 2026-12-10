import { ChevronDown, ChevronRight, GripVertical } from 'lucide-react'
import { type ComponentProps, type ReactNode, lazy, Suspense, useEffect, useId, useMemo, useRef, useState } from 'react'
import { admin, arrayValue, collect, ensureSourceDatasets, isAPITable, listSourceDatasets, objectValue, textValue, withBase, type JsonObject, type Source, type SourceTable } from './api'
import { DesignMarkdown } from './DesignMarkdown'
import { controllableQueryInputs, queryInputLabel } from './FixedQueryInputs'
import { type ParameterAsset, unitParameterBindings } from './parameterAssetConfig'
import { ConditionEditor } from './RuleEditor'
import { SceneLocalParameters } from './SceneLocalParameters'
import { localParameterLabel, type SceneLocalParameter } from './localParameters'
import { boundDatasetIds, describeDatasetScope, type RuleDatasetScope } from './ruleDatasetScope'
import { rulesInPriorityOrder, withListPriority } from './rulePriority'
import { AddButton, Button, Card, Empty, ErrorNotice, Guidance, Loading, OrderButtons, RemoveButton, Select, TextArea, TextInput, useLoad } from './ui'

export type SceneEditProps = { config: JsonObject; change: (value: JsonObject) => void; readOnly: boolean }

const Markdown = lazy(() => import('react-markdown'))

function previewSceneMarkdown(value: string) {
  return <div className="topic-markdown-preview" aria-label="设计思路预览">
    {value.trim() ? <Suspense fallback={<Loading label="正在渲染 Markdown" />}>
      <Markdown skipHtml components={{
        a: ({ href, children }) => <a href={href} target="_blank" rel="noreferrer">{children}</a>,
        img: ({ alt }) => <span>{alt}</span>,
      }}>{value}</Markdown>
    </Suspense> : <p className="muted">尚未填写设计思路。</p>}
  </div>
}

export function SceneAnalysis({ config, change, readOnly }: SceneEditProps) {
  const legacy = typeof config.analysisMarkdown !== 'string' && arrayValue<JsonObject>(config.analysisNotes).length > 0
  const markdown = legacy ? arrayValue<JsonObject>(config.analysisNotes).map(note => [
    textValue(note.title) ? '## ' + textValue(note.title) : '', textValue(note.description),
  ].filter(Boolean).join('\n\n')).join('\n\n') : textValue(config.analysisMarkdown)
  return <DesignMarkdown value={markdown} readOnly={readOnly} renderPreview={previewSceneMarkdown}
    hint={legacy ? '原有分析说明已转换为可编辑的 Markdown。'
      : '留空时按后台默认思路做经营情况分析（经营概况、结构与分布、趋势与变化、异常与风险、结论与建议）；填写后作为指导 Agent 分析的思路，结论由 Agent 依据数据撰写。需要固定结论板块标题时，请使用二级标题明确声明，例如：## 展示标题：经营概况 或 ## 输出标题：异常与风险。'}
    onChange={analysisMarkdown => change({ ...config, analysisMarkdown })} />
}

export type SceneDataset = {
  datasetId: string
  name?: string
  sourceId: string
  tableId: string
  filter?: unknown
  apiInputFilters?: SceneDatasetAPIInputFilter[]
  apiInputParams?: SceneDatasetAPIInputParam[]
  derivedFields?: JsonObject[]
  columns?: JsonObject[]
  logicRules?: JsonObject[]
  styleRules?: JsonObject[]
}

// A controllable input of an interface source holds the parameters attached to it.
// Several parameters are joined with commas into the one value the input receives.
// defaults states, per parameter, the value this dataset sends when the caller omits it.
export type SceneDatasetAPIInputParam = { input: string; parameterIds: string[]; defaults?: Record<string, string> }

// One API request input, fed either by fixed text or by a parameter. Several values
// become a multi-value filter, which is why the console accepts commas between them.
export type SceneDatasetAPIInputFilter = { input: string; values: SceneDatasetAPIInputValue[] }
export type SceneDatasetAPIInputValue = { fixed?: string; parameterId?: string; localParameterId?: string }

// A dataset alias is the stored display name. Keeping it separate from the result
// table means renaming a dataset does not follow the table it reads.
export const maxDatasetAliasLength = 40

export function datasetAlias(dataset: SceneDataset) {
  return dataset.name?.trim() ?? ''
}

export function sceneDatasets(config: JsonObject | undefined, tables: SourceTable[] = []): SceneDataset[] {
  if (Array.isArray(config?.datasets)) return arrayValue<SceneDataset>(config.datasets)
  const scope = objectValue(config?.dataScope)
  const tableId = textValue(scope.tableId)
  if (!tableId) return []
  const table = tables.find(item => item.tableId === tableId)
  return [{ datasetId: 'legacy_primary', name: table?.name, sourceId: table?.sourceId || '', tableId, filter: scope.fixedFilter }]
}

// On the first dataset edit, give legacy bindings their original dataset's explicit
// ID. Both the scope editor and the unified-parameter editor use the same conversion.
export function withSceneDatasets(config: JsonObject, next: SceneDataset[]): JsonObject {
  const parameters = unitParameterBindings(config)
  const legacyId = !Array.isArray(config.datasets) ? sceneDatasets(config)[0]?.datasetId : undefined
  if (!legacyId || !parameters.length || !next.some(dataset => dataset.datasetId === legacyId)) return { ...config, datasets: next }
  return { ...config, datasets: next, unifiedParameterBindings: parameters.map(parameter => ({
    ...parameter,
    bindings: (parameter.bindings ?? []).map(binding => ({ ...binding, datasetId: binding.datasetId || legacyId })),
    excludedDatasetIds: parameter.excludedDatasetIds?.map(id => id || legacyId),
  })) }
}

// A parameter used by several filters or input bindings appears once in this dataset's preview.
export function datasetAPIParameterIds(dataset?: SceneDataset): string[] {
  return [...new Set([
    ...(dataset?.apiInputParams ?? []).flatMap(input => input.parameterIds ?? []),
    ...(dataset?.apiInputFilters ?? []).flatMap(filter => (filter.values ?? []).map(value => value.parameterId)),
  ].filter((id): id is string => !!id))]
}

export function sceneDatasetNames(datasets: SceneDataset[], tables: SourceTable[] = []) {
  return new Map(datasets.map((dataset, index) => {
    const tableName = tables.find(table => table.tableId === dataset.tableId)?.name || dataset.tableId
    const label = dataset.datasetId === 'legacy_primary' ? tableName || '原有数据集'
      : '数据集 ' + (index + 1) + (tableName ? ' · ' + tableName : '（待选结果表）')
    return [dataset.datasetId, datasetAlias(dataset) || label]
  }))
}

function filterFields(value: unknown): string[] {
  const condition = objectValue(value)
  return [textValue(condition.fieldId), textValue(condition.rightFieldId), ...arrayValue<JsonObject>(condition.all).flatMap(filterFields),
    ...arrayValue<JsonObject>(condition.any).flatMap(filterFields)].filter(Boolean)
}

type DatasetValueLoader = (tableId: string, fieldId: string, signal: AbortSignal) => Promise<unknown[]>

// List the table's input paths immediately. Older result tables may only list
// root keys, so also read the API source's saved parameter structure.
export function useAllQueryInputs(base: string, table?: SourceTable) {
  const sourceId = isAPITable(table) ? table?.sourceId : undefined
  const saved = useLoad(signal => sourceId
    ? admin<{ parameters: Record<string, unknown> }>(base + '/sources/' + encodeURIComponent(sourceId) + '/query-parameters', { signal })
      .catch(() => ({ parameters: {} }))
    : Promise.resolve({ parameters: {} }), base + '/source-parameters/' + (sourceId ?? ''))
  const paths = useMemo(() => [...new Set([
    ...controllableQueryInputs(saved.data?.parameters ?? {}),
    ...(table?.queryInputs ?? []),
  ])].sort(), [saved.data, table?.queryInputs])
  // Make table metadata immediately usable while older source metadata is loading.
  return !paths.length && sourceId && saved.loading ? null : paths
}

function DatasetCondition({ tableId, loadFieldValues, ...props }: Omit<ComponentProps<typeof ConditionEditor>, 'loadFieldValues'> & {
  tableId?: string
  loadFieldValues?: DatasetValueLoader
}) {
  const loader = useMemo(() => tableId && loadFieldValues
    ? (fieldId: string, signal: AbortSignal) => loadFieldValues(tableId, fieldId, signal)
    : undefined, [tableId, loadFieldValues])
  return <ConditionEditor {...props} loadFieldValues={loader} />
}

// Strings hold exactly what the author typed into one fixed-value field. Objects are
// existing wire values or parameter selections, so editing a sibling leaves them intact.
type FilterValueRow = string | SceneDatasetAPIInputValue
type ParameterAssetList = ReturnType<typeof useLoad<ParameterAsset[]>>

// Expand only edited text into ordered request values. Keep an empty field in the
// draft so the author can fill it and the existing validation can identify it.
function storedFilterValues(rows: FilterValueRow[]): SceneDatasetAPIInputValue[] {
  return rows.flatMap(row => {
    if (typeof row !== 'string') return [row]
    const parts = row.split(',').map(part => part.trim()).filter(Boolean)
    return (parts.length ? parts : ['']).map(fixed => ({ fixed }))
  })
}

// Keep each visible row independent while the surrounding form gets the API values
// on every edit. A replacement draft from the server or undo supplies its own rows.
function DatasetFilterValues({ values, assets, localParameters, label, readOnly, change }: {
  values: SceneDatasetAPIInputValue[]
  assets: ParameterAsset[]
  localParameters: SceneLocalParameter[]
  label: string
  readOnly: boolean
  change: (values: SceneDatasetAPIInputValue[]) => void
}) {
  const [draft, setDraft] = useState<{ values: SceneDatasetAPIInputValue[]; rows: FilterValueRow[] }>()
  const rows = draft && draft.values === values ? draft.rows : values ?? []

  // Associate the raw fields with this exact revision of the parent's value list.
  function update(rows: FilterValueRow[]) {
    const values = storedFilterValues(rows)
    setDraft({ values, rows })
    change(values)
  }

  // Replace one field in place to retain the relative order of fixed and parameter values.
  function replace(index: number, value: FilterValueRow) {
    update(rows.map((row, position) => position === index ? value : row))
  }

  return <>
    {!rows.length && <small className="muted">尚未填写取值。</small>}
    {rows.map((row, index) => {
      const source = typeof row === 'string' ? 'fixed' : row.localParameterId !== undefined ? 'local' : row.parameterId !== undefined ? 'parameter' : 'fixed'
      const text = typeof row === 'string' ? row : row.localParameterId ?? row.parameterId ?? row.fixed ?? ''
      const name = label + ' 第 ' + (index + 1) + ' 个'
      const local = localParameters.find(parameter => parameter.localParameterId === text)
      if (readOnly) {
        const description = source === 'local' ? '局部参数 · ' + (local ? localParameterLabel(local) : '当前参数不可用')
          : source === 'parameter' ? '全局参数 · ' + (assets.find(asset => asset.parameterId === text)?.name ?? (text || '待选择'))
          : '固定值 · ' + (text || '（空）')
        return <small key={index}>{description}</small>
      }
      return <div className="dataset-filter-value" key={index}>
        <select aria-label={name + '取值的来源'} value={source}
          onChange={event => replace(index, event.target.value === 'local' ? { localParameterId: localParameters[0]?.localParameterId ?? '' }
            : event.target.value === 'parameter' ? { parameterId: '' } : '')}>
          <option value="fixed">固定值</option>
          <option value="parameter">全局参数</option>
          {(localParameters.length > 0 || source === 'local') && <option value="local">局部参数</option>}
        </select>
        {source === 'local'
          ? <select aria-label={name + '取值选择的局部参数'} value={text} onChange={event => replace(index, { localParameterId: event.target.value })}>
            {!local && <option value={text}>选择本单元的局部参数</option>}
            {localParameters.map(parameter => <option key={parameter.localParameterId} value={parameter.localParameterId}>{localParameterLabel(parameter)}</option>)}
          </select>
          : source === 'parameter'
          ? <select aria-label={name + '取值选择的参数'} value={text} disabled={!assets.length}
            onChange={event => replace(index, { parameterId: event.target.value })}>
            <option value="">选择参数</option>
            {text && !assets.some(asset => asset.parameterId === text) && <option value={text}>当前参数不可用</option>}
            {assets.map(asset => <option value={asset.parameterId} key={asset.parameterId}>{asset.name}（{asset.code}）</option>)}
          </select>
          : <input aria-label={name + '固定值'} value={text} placeholder="固定值，多个值用英文逗号分隔"
            onChange={event => replace(index, event.target.value)} />}
        <RemoveButton name={'移除' + name + '取值'} onClick={() => update(rows.filter((_, position) => position !== index))} />
      </div>
    })}
    {!readOnly && <div className="control-row">
      <Button onClick={() => update([...rows, ''])}>添加固定值</Button>
      <Button onClick={() => update([...rows, { parameterId: '' }])}>添加全局参数</Button>
      {localParameters.length > 0 && <Button onClick={() => update([...rows, { localParameterId: localParameters[0].localParameterId }])}>引用局部参数</Button>}
    </div>}
  </>
}

// Each dataset owns its filter rows. A unified binding may supply additional
// values for the same input, so only another filter row uses up a filter choice.
function DatasetAPIInputFilters({ base, dataset, table, assets, localParameters, readOnly, label, change }: {
  base: string
  dataset: SceneDataset
  table: SourceTable
  assets: ParameterAssetList
  localParameters: SceneLocalParameter[]
  readOnly: boolean
  label: string
  change: (filters: SceneDatasetAPIInputFilter[]) => void
}) {
  const saved = useAllQueryInputs(base, table)
  const inputs = saved ?? table.queryInputs ?? []
  const filters = arrayValue<SceneDatasetAPIInputFilter>(dataset.apiInputFilters)
  const used = new Set(filters.map(item => item.input))
  const available = inputs.filter(input => !used.has(input))

  // Keep other filters and their live editor state when one input or value changes.
  function replace(index: number, filter: SceneDatasetAPIInputFilter) {
    change(filters.map((item, position) => position === index ? filter : item))
  }

  return <section className="fields" aria-label={label + '的入参过滤'}>
    {Boolean(dataset.filter) && <Guidance tone="warning">
      此数据集使用接口数据源，已保存的筛选条件不会生效。请移除筛选条件，改在下方配置入参过滤。
    </Guidance>}
    <div className="inline-heading">
      <h4>入参过滤</h4>
      {!readOnly && !!available.length && <AddButton
        onClick={() => change([...filters, { input: available[0], values: [{ fixed: '' }] }])}>添加入参过滤</AddButton>}
    </div>
    {!inputs.length && !filters.length
      ? saved === null ? <Loading label="正在读取数据源入参" />
        : <Guidance>请先在数据源的固定查询参数中补充可过滤的入参。</Guidance>
      : !filters.length && <Empty>还没有入参过滤。</Empty>}
    {filters.length > 0 && <>
      <p className="muted">固定值、局部参数和全局参数可按顺序混用。多个固定值可分行添加，也可在同一行用英文逗号分隔。</p>
      {assets.loading && <Loading label="正在读取参数列表" />}
      {assets.error != null && <div><strong>参数列表加载失败</strong><ErrorNotice error={assets.error} retry={assets.reload} /></div>}
      {!readOnly && assets.data?.length === 0 && <div className="control-row">
        <span className="muted">当前没有可选全局参数。可在<a href={withBase(base + '/parameter-assets')} target="_blank" rel="noreferrer">参数管理</a>中创建后刷新列表。</span>
        <Button onClick={assets.reload}>刷新参数列表</Button>
      </div>}
    </>}
    {filters.map((item, index) => {
      const rowLabel = '过滤项 ' + (index + 1)
      return <div className="fields dataset-input-filter" key={item.input} role="group" aria-label={rowLabel}>
        <div className="control-row dataset-filter-heading">
          <Select label={rowLabel + '的入参'} value={item.input} disabled={readOnly}
            onChange={event => replace(index, { ...item, input: event.target.value })}>
            {!inputs.includes(item.input) && <option value={item.input}>{queryInputLabel(item.input)}（已不可用）</option>}
            {inputs.map(input => <option value={input} key={input} disabled={input !== item.input && used.has(input)}>
              {queryInputLabel(input)}
            </option>)}
          </Select>
          {!readOnly && <RemoveButton name={'移除' + rowLabel} onClick={() => change(filters.filter((_, position) => position !== index))} />}
        </div>
        <DatasetFilterValues values={item.values} assets={assets.data ?? []} localParameters={localParameters} label={rowLabel} readOnly={readOnly}
          change={values => replace(index, { ...item, values })} />
      </div>
    })}
  </section>
}

function DatasetSourceTargetFields({ base, csrf, dataset, sourceOptions, knownSources, tables, table, readOnly, patch, onMaterialized }: {
  base: string
  csrf?: string
  dataset: SceneDataset
  sourceOptions: [string, string][]
  knownSources: Source[]
  tables: SourceTable[]
  table?: SourceTable
  readOnly: boolean
  patch: (fields: Partial<SceneDataset>) => void
  onMaterialized: (items: SourceTable[]) => void
}) {
  const [ensuring, setEnsuring] = useState(false)
  const [ensureError, setEnsureError] = useState<unknown>()
  const [search, setSearch] = useState('')
  const sourceMeta = knownSources.find(item => item.sourceId === dataset.sourceId)
  const isAPI = sourceMeta?.connectorType === 'api' || isAPITable(table)
  const cachedForSource = tables.filter(item => item.sourceId === dataset.sourceId)
  const shouldDiscover = Boolean(base && csrf && dataset.sourceId && !readOnly)
  const discovered = useLoad(
    signal => shouldDiscover
      ? listSourceDatasets(base, dataset.sourceId, '', signal).catch(() => [] as SourceTable[])
      : Promise.resolve([] as SourceTable[]),
    `${base}/discover/${dataset.sourceId}/${shouldDiscover}`,
  )

  // Merge live discovered tables/views with any cached tables for this source.
  const choices = useMemo(() => {
    const out: SourceTable[] = []
    const seenIds = new Set<string>()
    const seenRels = new Set<string>()
    for (const item of discovered.data ?? []) {
      const relKey = item.schema && item.table ? `${item.schema}.${item.table}` : ''
      if (item.tableId) seenIds.add(item.tableId)
      if (relKey) seenRels.add(relKey)
      out.push(item)
    }
    for (const item of cachedForSource) {
      const relKey = item.schema && item.table ? `${item.schema}.${item.table}` : ''
      if ((item.tableId && seenIds.has(item.tableId)) || (relKey && seenRels.has(relKey))) continue
      out.push(item)
    }
    return out
  }, [discovered.data, cachedForSource])

  // Auto-select the corresponding dataset as soon as an API interface source is chosen.
  useEffect(() => {
    if (readOnly || !isAPI || !dataset.sourceId || dataset.tableId || ensuring) return
    const existing = choices.find(item => item.tableId)
    if (existing?.tableId) {
      onMaterialized([existing])
      patch({ tableId: existing.tableId })
      return
    }
    if (!base || !csrf || discovered.loading) return
    let cancelled = false
    setEnsuring(true)
    setEnsureError(undefined)
    ensureSourceDatasets(base, dataset.sourceId, csrf, { refresh: true })
      .then(items => {
        if (cancelled || !items.length) return
        onMaterialized(items)
        patch({ tableId: items[0].tableId })
      })
      .catch(err => {
        if (!cancelled) setEnsureError(err)
      })
      .finally(() => {
        if (!cancelled) setEnsuring(false)
      })
    return () => { cancelled = true }
  // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [isAPI, dataset.sourceId, dataset.tableId, choices.length, discovered.loading, readOnly])

  async function selectDatasetOption(value: string) {
    setEnsureError(undefined)
    if (!value) {
      patch({ tableId: '' })
      return
    }
    if (!value.startsWith('rel:')) {
      const picked = choices.find(item => item.tableId === value)
      if (picked) onMaterialized([picked])
      patch({ tableId: value })
      return
    }
    if (!base || !csrf) return
    const payload = JSON.parse(value.slice(4)) as { schema: string; table: string; name?: string }
    setEnsuring(true)
    try {
      const ensured = await ensureSourceDatasets(base, dataset.sourceId, csrf, { items: [payload] })
      if (ensured.length > 0) {
        onMaterialized(ensured)
        patch({ tableId: ensured[0].tableId })
      }
    } catch (err) {
      setEnsureError(err)
    } finally {
      setEnsuring(false)
    }
  }

  const term = search.trim().toLowerCase()
  const filteredChoices = choices.filter(item =>
    item.tableId === dataset.tableId || !term || [item.name, item.schema, item.table, item.tableId].some(v => v?.toLowerCase().includes(term)))

  return <>
    <div className="field-grid dataset-source-grid">
      <Select label="数据源" value={dataset.sourceId} disabled={readOnly || ensuring} required
        onChange={event => { setSearch(''); setEnsureError(undefined); patch({ sourceId: event.target.value, tableId: '' }) }}>
        <option value="">选择数据源</option>
        {dataset.sourceId && !sourceOptions.some(([id]) => id === dataset.sourceId) && <option value={dataset.sourceId}>当前数据源不可用</option>}
        {sourceOptions.map(([id, label]) => <option value={id} key={id}>{label}</option>)}
      </Select>
      <Select label="数据集" value={dataset.tableId} disabled={readOnly || !dataset.sourceId || ensuring} required
        onChange={event => void selectDatasetOption(event.target.value)}>
        <option value="">{ensuring ? '正在获取数据集字段…' : discovered.loading && !choices.length ? '正在读取数据源下的数据集…' : isAPI ? '自动获取接口数据集' : '选择表或视图'}</option>
        {dataset.tableId && !table && !filteredChoices.some(c => c.tableId === dataset.tableId) && <option value={dataset.tableId}>当前数据集不可用</option>}
        {filteredChoices.map(item => {
          const val = item.tableId || 'rel:' + JSON.stringify({ schema: item.schema ?? '', table: item.table ?? '', name: item.name })
          const title = item.name || item.table || item.tableId
          const detail = item.schema && item.table && item.name !== `${item.schema}.${item.table}` ? `（${item.schema}.${item.table}）` : ''
          return <option value={val} key={val}>{title}{detail}</option>
        })}
      </Select>
    </div>
    {!readOnly && !isAPI && choices.length > 10 && <TextInput label="快速筛选该源下的表或视图" value={search}
      placeholder={`在 ${choices.length} 个数据集中按名称搜索…`} onChange={e => setSearch(e.target.value)} />}
    <ErrorNotice error={ensureError} />
  </>
}

// Render each dataset with the filter editor appropriate for its dataset source.
export function SceneDatasets({ config, change, readOnly, tableResult, assets, base, csrf, loadFieldValues }: SceneEditProps & {
  tableResult: { data?: SourceTable[]; loading: boolean; error?: unknown; reload: () => void }
  assets: ParameterAssetList
  base: string
  csrf?: string
  loadFieldValues?: DatasetValueLoader
}) {
  const [extraTables, setExtraTables] = useState<Record<string, SourceTable>>({})
  const tables = useMemo(() => {
    const map = new Map<string, SourceTable>()
    for (const item of tableResult.data ?? []) map.set(item.tableId, item)
    for (const [id, item] of Object.entries(extraTables)) map.set(id, item)
    return [...map.values()]
  }, [tableResult.data, extraTables])
  const allSources = useLoad(
    signal => base && csrf ? collect<Source>(base + '/sources', signal).catch(() => [] as Source[]) : Promise.resolve([] as Source[]),
    `${base}/all-active-sources/${Boolean(csrf)}`,
  )
  const activeSources = useMemo(() => (allSources.data ?? []).filter(s => s.status !== 'disabled'), [allSources.data])
  const datasets = sceneDatasets(config, tables)
  const localParameters = arrayValue<SceneLocalParameter>(config.localParameters)
  const sourceOptions = useMemo(() => {
    const map = new Map<string, string>()
    for (const src of activeSources) map.set(src.sourceId, src.name || src.sourceId)
    for (const table of tables) if (!map.has(table.sourceId)) map.set(table.sourceId, table.sourceName || table.sourceId)
    return [...map.entries()]
  }, [activeSources, tables])
  const legacyTable = textValue(objectValue(config.dataScope).tableId)
  const update = (next: SceneDataset[]) => change(withSceneDatasets(config, next))
  const picker = useRef<HTMLDialogElement>(null)
  const pickerTitle = useId()
  const [batchSourceId, setBatchSourceId] = useState('')
  const [batchSearch, setBatchSearch] = useState('')
  const [selectedBatchKeys, setSelectedBatchKeys] = useState<string[]>([])
  const [batchBusy, setBatchBusy] = useState(false)
  const [batchError, setBatchError] = useState<unknown>()
  const datasetId = () => 'ds_' + crypto.randomUUID().slice(0, 12)

  const effectiveBatchSource = batchSourceId || sourceOptions[0]?.[0] || ''
  const batchDiscovered = useLoad(
    signal => base && csrf && effectiveBatchSource
      ? listSourceDatasets(base, effectiveBatchSource, '', signal).catch(() => [] as SourceTable[])
      : Promise.resolve([] as SourceTable[]),
    `${base}/batch-discover/${effectiveBatchSource}/${Boolean(csrf)}`,
  )
  const batchPool = useMemo(() => {
    if (!effectiveBatchSource) return tables
    const fromSource = batchDiscovered.data?.length ? batchDiscovered.data : tables.filter(t => t.sourceId === effectiveBatchSource)
    return fromSource
  }, [effectiveBatchSource, batchDiscovered.data, tables])
  const batchKey = (item: SourceTable) => item.tableId || `rel:${item.schema ?? ''}:${item.table ?? ''}`
  const visibleBatchPool = batchPool.filter(item => !batchSearch.trim() || [item.name, item.schema, item.table].some(v => v?.toLowerCase().includes(batchSearch.trim().toLowerCase())))

  function recordMaterialized(items: SourceTable[]) {
    if (!items.length) return
    setExtraTables(prev => {
      const next = { ...prev }
      for (const item of items) if (item.tableId) next[item.tableId] = item
      return next
    })
  }

  function openBatchPicker() {
    setSelectedBatchKeys([])
    setBatchSearch('')
    setBatchError(undefined)
    if (!batchSourceId && sourceOptions[0]) setBatchSourceId(sourceOptions[0][0])
    picker.current?.showModal()
  }

  function addDataset() {
    if (datasets.length > 0 || (!csrf && !tables.length)) {
      update([...datasets, { datasetId: datasetId(), sourceId: '', tableId: '' }])
      return
    }
    if (!csrf) {
      openBatchPicker()
      return
    }
    update([...datasets, { datasetId: datasetId(), sourceId: sourceOptions.length === 1 ? sourceOptions[0][0] : '', tableId: '' }])
  }

  async function confirmBatchAdd() {
    if (!selectedBatchKeys.length || batchBusy) return
    const chosen = batchPool.filter(item => selectedBatchKeys.includes(batchKey(item)))
    const readyTables: SourceTable[] = chosen.filter(item => !!item.tableId)
    const pendingRels = chosen.filter(item => !item.tableId && item.table).map(item => ({
      schema: item.schema ?? '', table: item.table ?? '', name: item.name,
    }))
    setBatchBusy(true)
    setBatchError(undefined)
    try {
      if (pendingRels.length > 0 && base && csrf && effectiveBatchSource) {
        const ensured = await ensureSourceDatasets(base, effectiveBatchSource, csrf, { items: pendingRels })
        recordMaterialized(ensured)
        readyTables.push(...ensured)
      }
      picker.current?.close()
      update([...datasets, ...readyTables.map(t => ({
        datasetId: datasetId(), name: t.name, sourceId: t.sourceId, tableId: t.tableId,
      }))])
      if (pendingRels.length > 0) tableResult.reload()
    } catch (err) {
      setBatchError(err)
    } finally {
      setBatchBusy(false)
    }
  }

  return <>
    <SceneLocalParameters parameters={localParameters} datasets={datasets} names={sceneDatasetNames(datasets, tables)} tables={tables}
      readOnly={readOnly} change={next => change({ ...config, localParameters: next })} bind={update}
      updateBoth={(nextParameters, nextDatasets) => change({ ...withSceneDatasets(config, nextDatasets), localParameters: nextParameters })} />
    <Card title="数据范围" actions={!readOnly && <>
      {sourceOptions.length > 0 && <Button onClick={openBatchPicker}>批量选择数据集</Button>}
      <AddButton onClick={addDataset}>添加数据集</AddButton>
    </>}>
    <div className="fields">
      {tableResult.loading && !tables.length && <Loading label="正在读取可用数据集" />}
      <ErrorNotice error={tableResult.error} retry={tableResult.reload} />
      {!readOnly && <dialog className="dialog dialog-panes" ref={picker} aria-labelledby={pickerTitle}>
        <h2 id={pickerTitle}>批量添加数据集</h2>
        <div className="fields dialog-body">
          {sourceOptions.length > 1 && <Select label="数据源" value={effectiveBatchSource} disabled={batchBusy}
            onChange={e => { setBatchSourceId(e.target.value); setSelectedBatchKeys([]) }}>
            {sourceOptions.map(([id, label]) => <option key={id} value={id}>{label}</option>)}
          </Select>}
          {batchPool.length > 5 && <TextInput label="筛选数据集" placeholder="按表名或视图名筛选" value={batchSearch}
            onChange={e => setBatchSearch(e.target.value)} />}
          {batchDiscovered.loading ? <Loading label="正在读取数据源下的数据集" /> : visibleBatchPool.length > 0 ? <>
            <div className="control-row">
              <Button onClick={() => setSelectedBatchKeys([...new Set([...selectedBatchKeys, ...visibleBatchPool.map(batchKey)])])}
                disabled={visibleBatchPool.every(t => selectedBatchKeys.includes(batchKey(t)))}>全选当前列表</Button>
              {selectedBatchKeys.length > 0 && <Button onClick={() => setSelectedBatchKeys([])}>清空选择</Button>}
              <span className="muted" role="status">已选 {selectedBatchKeys.length} 个数据集</span>
            </div>
            <div className="choice-grid dataset-batch-picker">
              {visibleBatchPool.map(item => {
                const k = batchKey(item)
                return <label className="check" key={k}>
                  <input type="checkbox" checked={selectedBatchKeys.includes(k)} onChange={event => {
                    setSelectedBatchKeys(current => event.target.checked ? [...current, k] : current.filter(id => id !== k))
                  }} />
                  <span>{item.name || item.table || item.tableId}<small className="subline">{item.schema ? `${item.schema}.${item.table}` : item.sourceName}</small></span>
                </label>
              })}
            </div>
          </> : <Empty>当前数据源下暂无匹配的数据集。</Empty>}
          <ErrorNotice error={batchError} />
        </div>
        <div className="dialog-actions">
          <Button disabled={batchBusy} onClick={() => picker.current?.close()}>取消</Button>
          <Button primary busy={batchBusy} disabled={!selectedBatchKeys.length} onClick={() => void confirmBatchAdd()}>
            {batchBusy ? '正在加载字段…' : '添加所选数据集'}
          </Button>
        </div>
      </dialog>}
      {datasets.length > 0 && <p className="muted">别名为数据集在范围内展示的名称，留空时使用源表或接口名称。连接数据源后可直接选用该源下全部表、视图或接口数据集。</p>}
      {datasets.length === 0 ? !tableResult.loading && !tableResult.error && <Empty>暂无数据集，点击右上角「添加数据集」或「批量选择数据集」从已连接的数据源中选取。</Empty>
        : <div className="adaptive-grid scene-dataset-grid">{datasets.map((dataset, index) => {
        const table = tables.find(item => item.tableId === dataset.tableId && (!dataset.sourceId || item.sourceId === dataset.sourceId))
        const available = new Set(table?.fields?.map(field => field.fieldId))
        const missing = table ? [...new Set(filterFields(dataset.filter))].filter(field => !available.has(field)) : []
        const legacy = index === 0 && !!legacyTable && dataset.tableId === legacyTable
        const apiTable = isAPITable(table)
        const filterContext = { value: dataset.filter, fields: table?.fields ?? [], bindings: legacy ? arrayValue<JsonObject>(config.parameterBindings) : [] }
        const name = '数据集 ' + (index + 1)
        const alias = datasetAlias(dataset)
        const patch = (fields: Partial<SceneDataset>) => update(datasets.map((item, position) => position === index ? { ...item, ...fields } : item))
        return <section className="editor-item" data-wide={Boolean(dataset.filter) || undefined} key={dataset.datasetId}>
          <div className="inline-heading"><h3>{name}{alias && <small className="subline">{alias}</small>}</h3>{!readOnly && <RemoveButton name={'移除' + name} onClick={() => update(datasets.filter((_, position) => position !== index))} />}</div>
          <TextInput label={name + '的别名'} value={dataset.name ?? ''} maxLength={maxDatasetAliasLength} placeholder={table?.name || '例如：工单明细'} readOnly={readOnly}
            hint={'留空时使用数据集原名称，最多 ' + maxDatasetAliasLength + ' 个字符'}
            onChange={event => patch({ name: event.target.value.trim() ? event.target.value : undefined })} />
          <DatasetSourceTargetFields base={base} csrf={csrf} dataset={dataset} sourceOptions={sourceOptions}
            knownSources={activeSources} tables={tables} table={table} readOnly={readOnly} patch={patch} onMaterialized={recordMaterialized} />
          {missing.length > 0 && <ErrorNotice error={new Error('当前数据集缺少筛选条件引用的字段，请更新筛选条件。')} />}
          {apiTable && table ? <DatasetAPIInputFilters base={base} dataset={dataset} table={table} assets={assets} localParameters={localParameters} readOnly={readOnly} label={name}
            change={apiInputFilters => patch({ apiInputFilters, filter: undefined })} />
            : (Boolean(dataset.filter) || !!table?.fields?.length) && <DatasetCondition tableId={table?.tableId} loadFieldValues={loadFieldValues}
            {...filterContext} connectorType={table?.connectorType} allowParameter={legacy} localParameters={localParameters} readOnly={readOnly} change={filter => patch({ filter })} />}
        </section>
      })}</div>}
    </div>
    </Card>
  </>
}

function defaultRuleName(instruction: string, label: string) {
  const title = instruction.trim().replace(/\s+/g, ' ')
  const characters = Array.from(title)
  return characters.length > 40 ? characters.slice(0, 40).join('') + '…' : title || label
}

function RuleDatasetPicker({ rule, label, names, readOnly, openDataScope, change, actions }: {
  rule: JsonObject
  label: string
  names: Map<string, string>
  readOnly: boolean
  openDataScope?: () => void
  change: (next: JsonObject) => void
  actions?: ReactNode
}) {
  const scope = rule as RuleDatasetScope
  const bound = boundDatasetIds(scope)
  const excluded = scope.excludedDatasetIds ?? []
  const dialog = useRef<HTMLDialogElement>(null)
  const titleId = useId()
  const [selection, setSelection] = useState<RuleDatasetScope>()
  const [mode, setMode] = useState<'bind' | 'exclude'>('bind')
  const missing = [...new Set([...bound, ...excluded])].filter(id => !names.has(id))
  const summary = describeDatasetScope(scope, names)
  const selectedBound = selection?.datasetIds ?? []
  const selectedExcluded = selection?.excludedDatasetIds ?? []
  const selected = mode === 'bind' ? selectedBound : selectedExcluded
  const choices = [...names, ...missing.filter(id => selected.includes(id)).map(id => [id, '已移除数据集 ' + id] as const)]

  function choose(id: string, checked: boolean) {
    const nextBound = checked || mode === 'bind' ? selectedBound.filter(value => value !== id) : selectedBound
    const nextExcluded = checked || mode === 'exclude' ? selectedExcluded.filter(value => value !== id) : selectedExcluded
    if (checked && mode === 'bind') nextBound.push(id)
    if (checked && mode === 'exclude') nextExcluded.push(id)
    setSelection({ datasetIds: nextBound, excludedDatasetIds: nextExcluded })
  }

  function applyScope() {
    if (JSON.stringify([bound, excluded]) !== JSON.stringify([selectedBound, selectedExcluded])) {
      const next: JsonObject = { ...rule, datasetIds: selectedBound.length ? selectedBound : undefined,
        excludedDatasetIds: selectedExcluded.length ? selectedExcluded : undefined }
      delete next.datasetId
      change(next)
    }
    dialog.current?.close()
  }

  if (readOnly) return <small className="rule-dataset-scope">作用范围 · {summary}</small>
  return <div className="control-row rule-dataset-scope" data-control-size="small">
    <Button className="compact-button" aria-haspopup="dialog" aria-label={label + '的数据集'} onClick={() => {
      setSelection({ datasetIds: bound, excludedDatasetIds: excluded })
      setMode('bind')
      dialog.current?.showModal()
    }}>数据集</Button>
    <small className="rule-dataset-description">{missing.length > 0 && <span className="field-error">有数据集待修正 · </span>}{summary}</small>
    {actions}
    <dialog className="dialog" ref={dialog} aria-labelledby={titleId} aria-describedby={titleId + '-description'}>
      <h2 id={titleId}>{label}的数据集</h2>
      <p id={titleId + '-description'} className="muted">规则未绑定任何数据集时对全部数据集生效，排除优先。</p>
      <div className="route-tabs dataset-mode" role="group" aria-label="数据集操作">
        <Button aria-pressed={mode === 'bind'} primary={mode === 'bind'} onClick={() => setMode('bind')}>添加</Button>
        <Button aria-pressed={mode === 'exclude'} primary={mode === 'exclude'} onClick={() => setMode('exclude')}>排除</Button>
      </div>
      {choices.length > 0 ? <fieldset className="rule-dataset-options choice-grid">
        <legend>{mode === 'bind' ? '要添加的数据集' : '要排除的数据集'}</legend>
        {choices.map(([id, name]) => <label className="check" key={id}>
          <input type="checkbox" checked={selected.includes(id)} onChange={event => choose(id, event.target.checked)} />
          <span>{name}</span>
        </label>)}
      </fieldset> : <Empty action={openDataScope && <Button onClick={() => {
        dialog.current?.close()
        openDataScope()
      }}>前往分析单元</Button>}>
        当前分析单元还没有数据集。
      </Empty>}
      <div className="dialog-actions">
        <Button onClick={() => dialog.current?.close()}>取消</Button>
        <Button primary onClick={applyScope}>完成</Button>
      </div>
    </dialog>
  </div>
}

export function SceneAgentRules({ config, change, readOnly, style, savedConfig, draft, tables, openDataScope }: SceneEditProps & {
  style: boolean
  savedConfig?: JsonObject
  draft?: boolean
  tables?: SourceTable[]
  openDataScope?: () => void
}) {
  const titleId = useId()
  const key = style ? 'agentStyleRules' : 'agentLogicRules'
  const name = style ? '样式规则' : '逻辑规则'
  const label = name + (draft ? '草稿' : '')
  const rules = rulesInPriorityOrder(arrayValue<JsonObject>(config[key]))
  const datasetNames = sceneDatasetNames(sceneDatasets(config), tables)
  const savedIDs = new Set(arrayValue<JsonObject>(savedConfig?.[key]).map(rule => rule.ruleId))
  const [collapsedIds, setCollapsedIds] = useState<Set<string>>(new Set())
  const [dropTarget, setDropTarget] = useState<number | null>(null)
  const dragging = useRef<number | null>(null)
  // Keep the stored polish on the form so reverting a rule edit restores it.
  // The flow hides it while the rules differ and drops it when those edits are saved.
  const update = (next: JsonObject[]) => change({ ...config, [key]: withListPriority(next) })
  const moveRule = (from: number, to: number) => {
    if (from === to || to < 0 || to >= rules.length) return
    const sorted = [...rules]
    sorted.splice(to, 0, ...sorted.splice(from, 1))
    update(sorted)
  }
  const allCollapsed = rules.length > 0 && rules.every(r => collapsedIds.has(textValue(r.ruleId)))
  return <section className="fields rule-draft-panel" aria-labelledby={titleId}>
    <div className="inline-heading rule-draft-heading">
      <div><h3 id={titleId}>{label}</h3><p className="muted">列表越靠前，优先级越高（支持拖拽、选择目标序号或折叠卡片）。</p></div>
      <div className="actions">
        {rules.length > 2 && <Button className="compact-button" onClick={() => {
          if (allCollapsed) setCollapsedIds(new Set())
          else setCollapsedIds(new Set(rules.map(r => textValue(r.ruleId)).filter(Boolean)))
        }}>{allCollapsed ? '展开全部' : '折叠全部'}</Button>}
        {!readOnly && <AddButton onClick={() => update([...rules, {
          ruleId: (style ? 'style_' : 'logic_') + crypto.randomUUID().slice(0, 12),
          name, type: 'other', enabled: true, instruction: '',
        }])}>添加{label}</AddButton>}
      </div>
    </div>
    <div className="fields">
      {!rules.length && <Empty>还没有{label}。</Empty>}
      {rules.map((rule, index) => {
        const rid = textValue(rule.ruleId) || String(index)
        const collapsed = collapsedIds.has(rid)
        const rowLabel = label + ' ' + (index + 1)
        const instruction = textValue(rule.instruction)
        const previewLine = defaultRuleName(instruction, '（尚未填写内容）')
        const editRule = (next: JsonObject) => update(rules.map((item, position) => position === index ? next : item))
        return <section className="editor-item" key={rid} data-drop-target={dropTarget === index && dragging.current !== index || undefined}
          onDragOver={event => {
            if (dragging.current === null || readOnly) return
            event.preventDefault()
            event.dataTransfer.dropEffect = 'move'
            setDropTarget(index)
          }}
          onDragLeave={event => {
            if (event.relatedTarget instanceof Node && event.currentTarget.contains(event.relatedTarget)) return
            setDropTarget(current => current === index ? null : current)
          }}
          onDrop={event => {
            if (dragging.current === null || readOnly) return
            event.preventDefault()
            moveRule(dragging.current, index)
            dragging.current = null
            setDropTarget(null)
          }}>
          {rules.length > 1 && <div className="inline-heading">
            <div className="actions" data-control-size="small">
              {!readOnly && <span className="drag-handle" draggable onDragStart={event => {
                dragging.current = index
                event.dataTransfer.effectAllowed = 'move'
                event.dataTransfer.setData('text/plain', rowLabel)
              }} onDragEnd={() => { dragging.current = null; setDropTarget(null) }} title="拖动调整规则优先级"><GripVertical size={15} aria-hidden="true" /></span>}
              <Button className="compact-button" aria-expanded={!collapsed} aria-label={(collapsed ? '展开' : '折叠') + rowLabel}
                onClick={() => setCollapsedIds(prev => {
                  const next = new Set(prev)
                  if (!next.delete(rid)) next.add(rid)
                  return next
                })}>
                {collapsed ? <ChevronRight size={15} aria-hidden="true" /> : <ChevronDown size={15} aria-hidden="true" />}
                {collapsed ? `${rowLabel}：${previewLine}` : '收起'}
              </Button>
            </div>
            {!readOnly && <select aria-label={`${rowLabel}优先级序号`} value={index}
              onChange={e => moveRule(index, Number(e.target.value))}>
              {rules.map((_, pos) => <option key={pos} value={pos}>优先级 #{pos + 1}</option>)}
            </select>}
          </div>}
          {!collapsed && <TextArea label={rowLabel} value={instruction} rows={3} required readOnly={readOnly} onChange={event => {
            const value = event.target.value
            const ruleName = !savedIDs.has(rule.ruleId) && (!rule.name || rule.name === defaultRuleName(instruction, name))
              ? defaultRuleName(value, name) : rule.name
            editRule({ ...rule, name: ruleName, instruction: value })
          }} />}
          <div className="control-row editor-rule-toolbar">
            <label className="check"><input type="checkbox" checked={rule.enabled === true} disabled={readOnly}
              onChange={e => editRule({ ...rule, enabled: e.target.checked })} />启用</label>
            {!readOnly && <><OrderButtons name={rowLabel} index={index} length={rules.length} move={moveRule} /><Button onClick={() => update([...rules.slice(0, index + 1), { ...structuredClone(rule),
              ruleId: (style ? 'style_' : 'logic_') + crypto.randomUUID().slice(0, 12), name: textValue(rule.name) + ' 副本' }, ...rules.slice(index + 1)])}>复制</Button></>}
          </div>
          <RuleDatasetPicker rule={rule} label={rowLabel} names={datasetNames} readOnly={readOnly}
            openDataScope={openDataScope} change={editRule} actions={!readOnly &&
              <RemoveButton name={'移除' + rowLabel} onClick={() => update(rules.filter((_, position) => position !== index))} />} />
        </section>
      })}
    </div>
  </section>
}
