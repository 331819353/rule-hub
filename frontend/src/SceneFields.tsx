import { Database, ChevronDown, ChevronRight, GripVertical } from 'lucide-react'
import { type ComponentProps, type ReactNode, lazy, Suspense, useEffect, useId, useMemo, useRef, useState } from 'react'
import { admin, arrayValue, collect, isAPITable, objectValue, textValue, withBase, type JsonObject, type QueryInputFormat, type Source, type SourceTable } from './api'
import { DesignMarkdown } from './DesignMarkdown'
import { businessQueryInputs, inputFormatHint, queryInputLabel } from './FixedQueryInputs'
import { type ParameterAsset, unitParameterBindings } from './parameterAssetConfig'
import { ConditionEditor } from './RuleEditor'
import { SceneLocalParameters } from './SceneLocalParameters'
import { localParameterLabel, type SceneLocalParameter } from './localParameters'
import { boundDatasetIds, describeDatasetScope, type RuleDatasetScope } from './ruleDatasetScope'
import { rulesInPriorityOrder, withListPriority } from './rulePriority'
import { DialogHeading, AddButton, Button, Card, Empty, ErrorNotice, Guidance, HelpTip, Loading, OrderButtons, RemoveButton, Select, TextArea, TextInput, useLoad } from './ui'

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

// 按数据集标识同步字段、API 入参和历史排除项。同一张表的不同别名各有独立绑定。
// 旧单表的空标识仅指向原数据集，不能在删除后转给新的第一项。
export function withSceneDatasets(config: JsonObject, next: SceneDataset[]): JsonObject {
  const parameters = unitParameterBindings(config)
  if (!parameters.length) return { ...config, datasets: next }
  const ids = new Set(next.map(dataset => dataset.datasetId))
  const legacyId = !Array.isArray(config.datasets) ? sceneDatasets(config)[0]?.datasetId : undefined
  const unifiedParameterBindings = parameters.flatMap(parameter => {
    const targets = parameter.bindings ?? []
    const bindings = targets.flatMap(target => {
      const datasetId = target.datasetId || legacyId
      if (!datasetId || !ids.has(datasetId)) return []
      return [target.datasetId ? target : { ...target, datasetId }]
    })
    // 与手动解除最后一个绑定一致。原本没有绑定的预留参数仍保留。
    if (targets.length && !bindings.length) return []
    const excluded = parameter.excludedDatasetIds?.map(id => id || legacyId || '').filter(id => ids.has(id))
    if (!legacyId && bindings.length === targets.length && excluded?.length === parameter.excludedDatasetIds?.length) return [parameter]
    return [{ ...parameter, bindings, excludedDatasetIds: excluded?.length ? excluded : undefined }]
  })
  return { ...config, datasets: next, unifiedParameterBindings }
}

// 旧版编辑器允许保存指向已移除数据集的绑定。只在存在失效目标时重建表单，
// 正常草稿和未转换的旧单表保持原样，避免打开页面就被标记为未保存。
export function repairSceneDatasetBindings(config: JsonObject): JsonObject {
  const parameters = unitParameterBindings(config)
  if (!Array.isArray(config.datasets) || !parameters.length) return config
  const datasets = sceneDatasets(config)
  const ids = new Set(datasets.map(dataset => dataset.datasetId))
  const stale = parameters.some(parameter =>
    parameter.bindings?.some(target => !!target.datasetId && !ids.has(target.datasetId)))
  return stale ? withSceneDatasets(config, datasets) : config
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

/** 新版目录提供已排除认证和分页位置的业务入参。旧接口缺少清单时才读取已保存的结构。 */
export function useAllQueryInputs(base: string, table?: SourceTable) {
  const sourceId = isAPITable(table) && !table?.assetKind && !table?.queryInputs ? table?.sourceId : undefined
  const saved = useLoad(signal => sourceId
    ? admin<{ parameters: Record<string, unknown> }>(base + '/sources/' + encodeURIComponent(sourceId) + '/query-parameters', { signal })
      .catch(() => ({ parameters: {} }))
    : Promise.resolve({ parameters: {} }), base + '/source-parameters/' + (sourceId ?? ''))
  return table?.queryInputs ?? (sourceId && saved.loading ? null : businessQueryInputs(saved.data?.parameters ?? {}).sort())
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
function storedFilterValues(rows: FilterValueRow[], format?: QueryInputFormat): SceneDatasetAPIInputValue[] {
  return rows.flatMap(row => {
    if (typeof row !== 'string') return [row]
    // 文档内可能包含逗号和数组嵌套，整体交给服务端按声明类型解析。
    if (format === 'json' || (format === 'array' || format === 'repeat') && row.trimStart().startsWith('[')) return [{ fixed: row.trim() }]
    const parts = row.split(',').map(part => part.trim()).filter(Boolean)
    return (parts.length ? parts : ['']).map(fixed => ({ fixed }))
  })
}

// Keep each visible row independent while the surrounding form gets the API values
// on every edit. A replacement draft from the server or undo supplies its own rows.
function DatasetFilterValues({ format, values, assets, localParameters, label, readOnly, change }: {
  format?: QueryInputFormat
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
    const values = storedFilterValues(rows,format)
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
          : <input aria-label={name + '固定值'} value={text} placeholder={inputFormatHint(format)}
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
      <h4>入参过滤<HelpTip label="入参过滤说明" text="固定值、局部参数和全局参数可按顺序混用。文本和数组可用英文逗号分隔。JSON 请填写完整对象或数组。" /></h4>
      {!readOnly && !!available.length && <AddButton
        onClick={() => change([...filters, { input: available[0], values: [{ fixed: '' }] }])}>添加入参过滤</AddButton>}
    </div>
    {!inputs.length && !filters.length
      ? saved === null ? <Loading label="正在读取数据源入参" />
        : <Guidance>请先在数据源的固定查询参数中补充可过滤的入参。</Guidance>
      : !filters.length && <Empty>还没有入参过滤。</Empty>}
    {filters.length > 0 && <>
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
        <small className="muted">{inputFormatHint(table.queryInputFormats?.[item.input])}</small>
        <DatasetFilterValues format={table.queryInputFormats?.[item.input]} values={item.values} assets={assets.data ?? []} localParameters={localParameters} label={rowLabel} readOnly={readOnly}
          change={values => replace(index, { ...item, values })} />
      </div>
    })}
  </section>
}

/** 仅在主动选取来源时预选唯一可用的接口修订，保留多结果选择、数据库选择和历史绑定。 */
function sourceSelection(sourceId: string, tables: SourceTable[]) {
  const current = tables.filter(t=>t.sourceId===sourceId && t.assetKind && t.current)
  return { sourceId, tableId: current.length===1 && isAPITable(current[0]) ? current[0].tableId : '' }
}

/** 显示目录内的业务数据集并允许原有物理绑定沿用历史引用。 */
function DatasetSourceTargetFields({ dataset, sourceOptions, knownSources, tables, table, readOnly, patch }: {
  dataset: SceneDataset
  sourceOptions: [string, string][]
  knownSources: Source[]
  tables: SourceTable[]
  table?: SourceTable
  readOnly: boolean
  patch: (fields: Partial<SceneDataset>) => void
}) {
  const [search, setSearch] = useState('')
  // 新选择只提供目录中已生效的业务定义。保留当前绑定的物理标识和旧修订供历史配置继续运行。
  const choices = tables.filter(item => item.sourceId === dataset.sourceId &&
    (item.tableId === dataset.tableId || item.assetKind && item.current))
  const term = search.trim().toLowerCase()
  const visible = choices.filter(item => item.tableId === dataset.tableId ||
    [item.name, item.assetCode].some(value => value?.toLowerCase().includes(term)))
  const source = knownSources.find(item => item.sourceId === dataset.sourceId)
  return <>
    <div className="field-grid dataset-source-grid">
      <Select label="数据源" value={dataset.sourceId} disabled={readOnly} required
        onChange={e => { setSearch(''); patch(sourceSelection(e.target.value, tables)) }}>
        <option value="">选择数据源</option>
        {dataset.sourceId && !sourceOptions.some(([id]) => id === dataset.sourceId) &&
          <option value={dataset.sourceId}>{table?.sourceName || '当前数据源不可用'}</option>}
        {sourceOptions.map(([id, label]) => <option value={id} key={id}>{label}</option>)}
      </Select>
      <Select label="数据集" value={dataset.tableId} disabled={readOnly || !dataset.sourceId} required
        onChange={e => patch({ tableId: e.target.value })}>
        <option value="">从数据集目录选择</option>
        {dataset.tableId && !table && <option value={dataset.tableId}>当前数据集不可用</option>}
        {visible.map(item => <option key={item.tableId} value={item.tableId}>{item.name} · {item.assetCode || '历史绑定'}{item.assetKind && !item.current ? ' · 历史修订' : ''}</option>)}
      </Select>
    </div>
    {choices.length > 8 && <TextInput label="筛选可用数据集" value={search} onChange={e => setSearch(e.target.value)} />}
    {dataset.sourceId && !choices.length && <Guidance>该来源尚无可用数据集。请先在数据集目录建立定义。</Guidance>}
    {source?.apiAuthorized === false && <Guidance tone="warning">接口尚未获准访问。</Guidance>}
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
  const tables = tableResult.data ?? []
  const allSources = useLoad(
    signal => base && csrf ? collect<Source>(base + '/sources', signal) : Promise.resolve([] as Source[]),
    `${base}/all-active-sources/${Boolean(csrf)}`,
  )
  const activeSources = useMemo(() => (allSources.data ?? []).filter(s => s.status !== 'disabled'), [allSources.data])
  const datasets = sceneDatasets(config, tables)
  const localParameters = arrayValue<SceneLocalParameter>(config.localParameters)
  const sourceOptions = useMemo(() => {
    const map = new Map<string, string>()
    // 只列能选到当前修订的来源。已有旧绑定单独显示，避免让用户逐个试空选项。
    for (const table of tables) {
      if (table.assetKind && table.current) map.set(table.sourceId, table.sourceName || table.sourceId)
    }
    return [...map.entries()]
  }, [tables])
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
  // 批量选择与单个选择遵循同一目录约束，不在编辑单元时自动登记物理表。
  const batchPool = tables.filter(t => t.assetKind && t.current && t.sourceId === effectiveBatchSource)
  // 业务数据集始终具备独立标识，无需在选取时登记物理关系。
  const batchKey = (item: SourceTable) => item.tableId
  const visibleBatchPool = batchPool.filter(item => !batchSearch.trim() || [item.name, item.assetCode, item.sourceName].some(v => v?.toLowerCase().includes(batchSearch.trim().toLowerCase())))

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
    update([...datasets, { datasetId: datasetId(), ...sourceSelection(sourceOptions.length === 1 ? sourceOptions[0][0] : '', tables) }])
  }

  async function confirmBatchAdd() {
    if (!selectedBatchKeys.length || batchBusy) return
    const chosen = batchPool.filter(item => selectedBatchKeys.includes(batchKey(item)))
    const readyTables: SourceTable[] = chosen.filter(item => !!item.tableId)
    setBatchBusy(true)
    setBatchError(undefined)
    try {
      picker.current?.close()
      update([...datasets, ...readyTables.map(t => ({
        datasetId: datasetId(), name: t.name, sourceId: t.sourceId, tableId: t.tableId,
      }))])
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
    <Card icon={Database} title="数据范围" help={datasets.length > 0 ? '别名为数据集在范围内展示的名称，留空时使用数据集名称。新选择只显示数据集目录中的最新修订，已有绑定保持原版本。' : undefined} actions={!readOnly && <>
      <a href={withBase(base+'/datasets')} target="_blank" rel="noreferrer">数据集目录</a>
      <Button type="button" onClick={tableResult.reload}>刷新目录</Button>
      {sourceOptions.length > 0 && <Button onClick={openBatchPicker}>批量选择数据集</Button>}
      {!!sourceOptions.length && <AddButton onClick={addDataset}>添加数据集</AddButton>}
    </>}>
    <div className="fields">
      {tableResult.loading && !tables.length && <Loading label="正在读取可用数据集" />}
      <ErrorNotice error={tableResult.error} retry={tableResult.reload} />
      <ErrorNotice error={allSources.error} retry={allSources.reload} />
      {!readOnly && <dialog className="dialog dialog-panes" ref={picker} aria-labelledby={pickerTitle}>
        <DialogHeading id={pickerTitle}>批量添加数据集</DialogHeading>
        <div className="fields dialog-body">
          {sourceOptions.length > 1 && <Select label="数据源" value={effectiveBatchSource} disabled={batchBusy}
            onChange={e => { setBatchSourceId(e.target.value); setSelectedBatchKeys([]) }}>
            {sourceOptions.map(([id, label]) => <option key={id} value={id}>{label}</option>)}
          </Select>}
          {batchPool.length > 5 && <TextInput label="筛选数据集" placeholder="按名称或数据集编码筛选" value={batchSearch}
            onChange={e => setBatchSearch(e.target.value)} />}
          {tableResult.loading ? <Loading label="正在读取数据源下的数据集" /> : visibleBatchPool.length > 0 ? <>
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
                  <span>{item.name || item.table || item.tableId}<small className="subline">{item.assetCode} · v{item.metadataRevision} · {item.sourceName}</small></span>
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
      {datasets.length === 0 ? !tableResult.loading && !tableResult.error && <Empty>{readOnly ? '未配置数据集。'
        : sourceOptions.length ? '点击「添加数据集」或「批量选择数据集」选取数据。'
        : '请先在「数据集目录」新建数据集，再回到这里点击「刷新目录」。'}</Empty>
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
          <DatasetSourceTargetFields key={dataset.sourceId} dataset={dataset} sourceOptions={sourceOptions}
            knownSources={activeSources} tables={tables} table={table} readOnly={readOnly} patch={patch} />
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
      <DialogHeading id={titleId}>{label}的数据集</DialogHeading>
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
      <h3 id={titleId}>{label}<HelpTip label={label + '说明'} text="列表越靠前，优先级越高（支持拖拽、选择目标序号或折叠卡片）。" /></h3>
      <div className="actions">
        {rules.length > 2 && <Button onClick={() => {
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
