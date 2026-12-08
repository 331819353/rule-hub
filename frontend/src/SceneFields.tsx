import { type ComponentProps, type ReactNode, useId, useMemo, useRef, useState } from 'react'
import { admin, arrayValue, isAPITable, objectValue, textValue, withBase, type JsonObject, type SourceTable } from './api'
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

export function SceneAnalysis({ config, change, readOnly }: SceneEditProps) {
  const legacy = typeof config.analysisMarkdown !== 'string' && arrayValue<JsonObject>(config.analysisNotes).length > 0
  const markdown = legacy ? arrayValue<JsonObject>(config.analysisNotes).map(note => [
    textValue(note.title) ? '## ' + textValue(note.title) : '', textValue(note.description),
  ].filter(Boolean).join('\n\n')).join('\n\n') : textValue(config.analysisMarkdown)
  return <DesignMarkdown value={markdown} readOnly={readOnly}
    hint={legacy ? '原有分析说明已转换为可编辑的 Markdown。'
      : '留空时按后台默认思路做经营情况分析（经营概况、结构与分布、趋势与变化、异常与风险、结论与建议）；填写后作为指导 Agent 分析的思路（分析什么、看哪些指标、如何判断），结论由 Agent 依据数据撰写，不会原样输出设计内容。需要固定结论板块标题时，请用「展示标题」明确声明。'}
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

// Render each dataset with the filter editor appropriate for its result table.
export function SceneDatasets({ config, change, readOnly, tableResult, assets, base, loadFieldValues }: SceneEditProps & {
  tableResult: { data?: SourceTable[]; loading: boolean; error?: unknown; reload: () => void }
  assets: ParameterAssetList
  base: string
  loadFieldValues?: DatasetValueLoader
}) {
  const tables = tableResult.data ?? []
  const datasets = sceneDatasets(config, tables)
  const localParameters = arrayValue<SceneLocalParameter>(config.localParameters)
  const sourceOptions = [...new Map(tables.map(table => [table.sourceId, table.sourceName || table.sourceId]))]
  const legacyTable = textValue(objectValue(config.dataScope).tableId)
  const update = (next: SceneDataset[]) => change(withSceneDatasets(config, next))
  const picker = useRef<HTMLDialogElement>(null)
  const pickerTitle = useId()
  const [selectedTables, setSelectedTables] = useState<string[]>([])
  const selected = tables.filter(table => selectedTables.includes(table.tableId))
  const datasetId = () => 'ds_' + crypto.randomUUID().slice(0, 12)

  function addDataset() {
    if (datasets.length > 0) {
      update([...datasets, { datasetId: datasetId(), sourceId: '', tableId: '' }])
      return
    }
    setSelectedTables([])
    picker.current?.showModal()
  }

  return <>
    <SceneLocalParameters parameters={localParameters} datasets={datasets} names={sceneDatasetNames(datasets, tables)} tables={tables}
      readOnly={readOnly} change={next => change({ ...config, localParameters: next })} bind={update} />
    <Card title="数据范围" actions={!readOnly && <AddButton onClick={addDataset}>添加数据集</AddButton>}>
    <div className="fields">
      {tableResult.loading && <Loading label="正在读取可用结果表" />}
      <ErrorNotice error={tableResult.error} retry={tableResult.reload} />
      {!readOnly && !datasets.length && <dialog className="dialog" ref={picker} aria-labelledby={pickerTitle}>
        <h2 id={pickerTitle}>批量添加数据集</h2>
        {tables.length > 0 ? <>
          <div className="control-row">
            <Button onClick={() => setSelectedTables(tables.map(table => table.tableId))} disabled={selected.length === tables.length}>全选结果表</Button>
            <span className="muted" role="status">已选 {selected.length} 张表</span>
          </div>
          <div className="choice-grid dataset-batch-picker">
            {tables.map(table => <label className="check" key={table.tableId}>
              <input type="checkbox" checked={selectedTables.includes(table.tableId)} onChange={event => {
                setSelectedTables(current => event.target.checked ? [...current, table.tableId] : current.filter(id => id !== table.tableId))
              }} />
              <span>{table.name || table.tableId}<small className="subline">{table.sourceName}</small></span>
            </label>)}
          </div>
        </> : tableResult.loading ? <Loading label="正在读取可用结果表" />
          : tableResult.error ? <ErrorNotice error={tableResult.error} retry={tableResult.reload} /> : <Empty>暂无可添加的结果表。</Empty>}
        <div className="dialog-actions">
          <Button onClick={() => picker.current?.close()}>取消</Button>
          <Button primary disabled={!selected.length} onClick={() => {
            picker.current?.close()
            update(selected.map(table => ({
              datasetId: datasetId(), name: table.name, sourceId: table.sourceId, tableId: table.tableId,
            })))
          }}>添加所选数据集</Button>
        </div>
      </dialog>}
      {datasets.length > 0 && <p className="muted">别名为数据集在范围内展示的名称，留空时使用结果表名称。别名不要求唯一，规则作用范围按数据集标识识别。</p>}
      {datasets.length === 0 ? !tableResult.loading && !tableResult.error && <Empty>暂无数据集。</Empty>
        : <div className="adaptive-grid scene-dataset-grid">{datasets.map((dataset, index) => {
        const table = tables.find(item => item.tableId === dataset.tableId && item.sourceId === dataset.sourceId)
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
            hint={'留空时使用结果表名称，最多 ' + maxDatasetAliasLength + ' 个字符'}
            onChange={event => patch({ name: event.target.value.trim() ? event.target.value : undefined })} />
          <div className="field-grid dataset-source-grid">
            <Select label="数据源" value={dataset.sourceId} disabled={readOnly} required onChange={event => patch({ sourceId: event.target.value, tableId: '' })}>
              <option value="">选择数据源</option>
              {dataset.sourceId && !sourceOptions.some(([id]) => id === dataset.sourceId) && <option value={dataset.sourceId}>当前数据源不可用</option>}
              {sourceOptions.map(([id, label]) => <option value={id} key={id}>{label}</option>)}
            </Select>
            <Select label="结果表" value={dataset.tableId} disabled={readOnly || !dataset.sourceId} required onChange={event => patch({ tableId: event.target.value })}>
              <option value="">选择结果表</option>
              {dataset.tableId && !table && <option value={dataset.tableId}>当前结果表不可用</option>}
              {tables.filter(item => item.sourceId === dataset.sourceId).map(item => <option value={item.tableId} key={item.tableId}>{item.name || item.tableId}</option>)}
            </Select>
          </div>
          {missing.length > 0 && <ErrorNotice error={new Error('当前结果表缺少筛选条件引用的字段，请更新筛选条件。')} />}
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
  // Keep the stored polish on the form so reverting a rule edit restores it.
  // The flow hides it while the rules differ and drops it when those edits are saved.
  const update = (next: JsonObject[]) => change({ ...config, [key]: withListPriority(next) })
  return <section className="fields rule-draft-panel" aria-labelledby={titleId}>
    <div className="inline-heading rule-draft-heading">
      <div><h3 id={titleId}>{label}</h3><p className="muted">列表越靠前，优先级越高。</p></div>
      {!readOnly && <AddButton onClick={() => update([...rules, {
        ruleId: (style ? 'style_' : 'logic_') + crypto.randomUUID().slice(0, 12),
        name, type: 'other', enabled: true, instruction: '',
      }])}>添加{label}</AddButton>}
    </div>
    <div className="fields">
      {!rules.length && <Empty>还没有{label}。</Empty>}
      {rules.map((rule, index) => {
        const rowLabel = label + ' ' + (index + 1)
        const instruction = textValue(rule.instruction)
        const editRule = (next: JsonObject) => update(rules.map((item, position) => position === index ? next : item))
        return <section className="editor-item" key={textValue(rule.ruleId) || index}>
          <TextArea label={rowLabel} value={instruction} rows={3} required readOnly={readOnly} onChange={event => {
            const value = event.target.value
            const ruleName = !savedIDs.has(rule.ruleId) && (!rule.name || rule.name === defaultRuleName(instruction, name))
              ? defaultRuleName(value, name) : rule.name
            editRule({ ...rule, name: ruleName, instruction: value })
          }} />
          <div className="control-row editor-rule-toolbar">
            <label className="check"><input type="checkbox" checked={rule.enabled === true} disabled={readOnly}
              onChange={e => editRule({ ...rule, enabled: e.target.checked })} />启用</label>
            {!readOnly && <><OrderButtons name={rowLabel} index={index} length={rules.length} move={(from, to) => {
              const sorted = [...rules]
              sorted.splice(to, 0, ...sorted.splice(from, 1))
              update(sorted)
            }} /><Button onClick={() => update([...rules.slice(0, index + 1), { ...structuredClone(rule),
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
