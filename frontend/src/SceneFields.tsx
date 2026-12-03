import { type ComponentProps, type ReactNode, useId, useMemo, useRef, useState } from 'react'
import { admin, arrayValue, isAPITable, objectValue, textValue, type JsonObject, type SourceTable } from './api'
import { DesignMarkdown } from './DesignMarkdown'
import { controllableQueryInputs, queryInputLabel } from './FixedQueryInputs'
import { type ParameterAsset, unitParameterBindings } from './parameterAssetConfig'
import { ConditionEditor } from './RuleEditor'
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
    hint={legacy ? '原有分析说明已转换为可编辑的 Markdown。' : undefined}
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
export type SceneDatasetAPIInputParam = { input: string; parameterIds: string[] }

// One API request input, fed either by fixed text or by a parameter. Several values
// become a multi-value filter, which is why the console accepts commas between them.
export type SceneDatasetAPIInputFilter = { input: string; values: SceneDatasetAPIInputValue[] }
export type SceneDatasetAPIInputValue = { fixed?: string; parameterId?: string }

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

// A saved interface connection is where the controllable inputs come from. Every saved
// fixed query parameter is listed, together with the positions the result table already
// reports, and nothing is filtered out: the author decides what to configure.
export function useAllQueryInputs(base: string, table?: SourceTable, sourceId?: string) {
  const saved = useLoad(signal => sourceId
    ? admin<{ parameters: Record<string, unknown> }>(base + '/sources/' + encodeURIComponent(sourceId) + '/query-parameters', { signal })
      .catch(() => ({ parameters: {} }))
    : Promise.resolve({ parameters: {} }), base + '/source-parameters/' + (sourceId ?? ''))
  const paths = useMemo(() => [...new Set([
    ...controllableQueryInputs(saved.data?.parameters ?? {}),
    ...(table?.queryInputs ?? []),
  ])].sort(), [saved.data, table?.queryInputs])
  // The saved names arrive after the table, so the list waits for them once.
  return sourceId && !saved.data && saved.loading ? null : paths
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

// Multi-value inputs keep the comma form the author typed; each member becomes its own
// request value so upstream reads the shared separator exactly as before.
type FilterMember = { kind: 'fixed' | 'parameter'; text: string }

// Consecutive fixed values share one field, so a comma-separated entry round-trips as
// the author typed it while parameters keep their own row.
function filterMembers(filter: SceneDatasetAPIInputFilter): FilterMember[] {
  const members: FilterMember[] = []
  for (const value of filter.values ?? []) {
    if (value.parameterId !== undefined) {
      members.push({ kind: 'parameter', text: value.parameterId })
      continue
    }
    const last = members[members.length - 1]
    if (last?.kind === 'fixed') last.text = last.text ? last.text + ', ' + (value.fixed ?? '') : value.fixed ?? ''
    else members.push({ kind: 'fixed', text: value.fixed ?? '' })
  }
  return members
}

// A parameter still being chosen is kept; the save-time check rejects an empty one
// instead of dropping the row the author just added. A fixed value may carry several
// entries separated by commas, which travel upstream as one multi-value input.
function filterValues(members: FilterMember[]): SceneDatasetAPIInputValue[] {
  return members.flatMap<SceneDatasetAPIInputValue>(member => {
    if (member.kind === 'parameter') return [{ parameterId: member.text }]
    const fixed = member.text.split(',').map(text => text.trim()).filter(text => text !== '')
    // An untouched field stays as one empty entry so the row remains editable and the
    // save-time check can point at it.
    return (fixed.length ? fixed : ['']).map(text => ({ fixed: text }))
  })
}

function DatasetAPIInputFilters({ filter, inputs, assets, readOnly, label, change }: {
  filter?: unknown
  inputs: string[]
  assets: ParameterAsset[]
  readOnly: boolean
  label: string
  change: (filters: SceneDatasetAPIInputFilter[]) => void
}) {
  const filters = arrayValue<SceneDatasetAPIInputFilter>(filter)
  const used = new Set(filters.map(item => item.input))
  const available = inputs.filter(input => !used.has(input))
  const update = (next: SceneDatasetAPIInputFilter[]) => change(next.filter(item => item.input))

  if (!inputs.length) return <Guidance tone="info">
    此数据集使用接口数据源，但数据源的固定查询参数中还没有可过滤的入参。请先在数据源的固定查询参数中补充入参。
  </Guidance>

  return <section className="fields" aria-label={label + '的入参过滤'}>
    <div className="inline-heading">
      <h4>入参过滤</h4>
      {!readOnly && !!available.length && <AddButton
        onClick={() => update([...filters, { input: available[0], values: [{ fixed: '' }] }])}>添加入参过滤</AddButton>}
    </div>
    <p className="muted">选择入参清单中的参数名，填写固定值或选择参数管理中的参数。同一入参需要多个值时用英文逗号分隔固定值，也可再添加参数；固定值与参数可以混用。</p>
    {!filters.length && <Empty>还没有入参过滤。</Empty>}
    {filters.map((item, index) => {
      const rowLabel = '过滤项 ' + (index + 1)
      const members = filterMembers(item)
      const stale = !inputs.includes(item.input)
      const setMembers = (next: FilterMember[]) => update(filters.map((entry, position) => position === index
        ? { ...entry, values: filterValues(next) } : entry))
      return <div className="parameter-value-input" key={index}>
        <Select label={rowLabel + '的入参'} value={item.input} disabled={readOnly}
          onChange={event => update(filters.map((entry, position) => position === index ? { ...entry, input: event.target.value } : entry))}>
          {stale && <option value={item.input}>{queryInputLabel(item.input)}（已不可用）</option>}
          {inputs.map(input => <option value={input} key={input} disabled={used.has(input) && input !== item.input}>
            {queryInputLabel(input)}
          </option>)}
        </Select>
        {members.length === 0 && <small className="muted">尚未填写取值。</small>}
        {members.map((member, position) => <div className="control-row" key={position}>
          {readOnly ? <small>{member.kind === 'parameter'
            ? '参数 · ' + (assets.find(asset => asset.parameterId === member.text)?.name ?? '不可用参数')
            : '固定值 · ' + (member.text || '（空）')}</small> : <>
            <select aria-label={rowLabel + ' 第 ' + (position + 1) + ' 个取值的来源'} value={member.kind}
              onChange={event => setMembers(members.map((entry, i) => i === position
                ? { kind: event.target.value as FilterMember['kind'], text: '' } : entry))}>
              <option value="fixed">固定值</option>
              <option value="parameter">参数</option>
            </select>
            {member.kind === 'parameter'
              ? <select aria-label={rowLabel + ' 第 ' + (position + 1) + ' 个取值选择的参数'} value={member.text}
                onChange={event => setMembers(members.map((entry, i) => i === position ? { ...entry, text: event.target.value } : entry))}>
                <option value="">选择参数</option>
                {member.text && !assets.some(asset => asset.parameterId === member.text) &&
                  <option value={member.text}>当前参数不可用</option>}
                {assets.map(asset => <option value={asset.parameterId} key={asset.parameterId}>
                  {asset.name}（{asset.code}）
                </option>)}
              </select>
              : <input aria-label={rowLabel + ' 第 ' + (position + 1) + ' 个固定值'} value={member.text}
                placeholder="固定值，多个值用英文逗号分隔"
                onChange={event => setMembers(members.map((entry, i) => i === position ? { ...entry, text: event.target.value } : entry))} />}
            <RemoveButton name={rowLabel + ' 第 ' + (position + 1) + ' 个取值'} onClick={() => setMembers(members.filter((_, i) => i !== position))} />
          </>}
        </div>)}
        {!readOnly && <div className="control-row">
          <Button className="compact-button" onClick={() => setMembers([...members, { kind: 'fixed', text: '' }])}>添加固定值</Button>
          <Button className="compact-button" disabled={!assets.length}
            onClick={() => setMembers([...members, { kind: 'parameter', text: '' }])}>添加参数</Button>
          <RemoveButton name={'移除' + rowLabel} onClick={() => update(filters.filter((_, position) => position !== index))} />
        </div>}
        {members.length > 1 && <small className="muted">该入参将按下方的顺序以多值形式发送。</small>}
      </div>
    })}
  </section>
}

// Controllable inputs come first: the author picks an input of the dataset, then
// attaches parameters from the parameter library to it. Several parameters are kept
// in the configured order and shown comma-separated, which is what the request sends.
function DatasetAPIInputParams({ params, inputs, assets, readOnly, label, change }: {
  params?: unknown
  inputs: string[]
  assets: ParameterAsset[]
  readOnly: boolean
  label: string
  change: (params: SceneDatasetAPIInputParam[]) => void
}) {
  const configured = arrayValue<SceneDatasetAPIInputParam>(params)
  const valueOf = (input: string) => configured.find(item => item.input === input)?.parameterIds ?? []
  const setParams = (input: string, parameterIds: string[]) => {
    const next = configured.filter(item => item.input !== input)
    if (parameterIds.length) next.push({ input, parameterIds })
    // Keep the document order of the inputs so a reload reads the same list.
    change(inputs.filter(item => next.some(entry => entry.input === item))
      .map(item => next.find(entry => entry.input === item)!))
  }
  const nameOf = (id: string) => {
    const asset = assets.find(item => item.parameterId === id)
    return asset ? asset.name + '（' + asset.code + '）' : '不可用参数'
  }

  if (!inputs.length) return <Guidance tone="info">
    此数据集使用接口数据源，但数据源的固定查询参数中还没有可传值的可控参数。请先在数据源的固定查询参数中补充入参。
  </Guidance>

  return <section className="fields" aria-label={label + '的可控参数'}>
    <h4>可控参数</h4>
    <p className="muted">为每个可控参数选择参数管理中的参数，配置多个时按选择顺序以英文逗号拼接成一个值下发。</p>
    {inputs.map(input => {
      const ids = valueOf(input)
      const rowLabel = label + ' 可控参数 ' + queryInputLabel(input)
      return <div className="parameter-value-input" key={input}>
        <div className="control-row">
          <strong>{queryInputLabel(input)}</strong>
          {readOnly
            ? <small className="muted">{ids.length ? ids.map(nameOf).join(', ') : '未关联参数'}</small>
            : <select aria-label={rowLabel} value={ids[ids.length - 1] ?? ''}
              onChange={event => setParams(input, event.target.value ? [...ids, event.target.value] : [])}>
              <option value="">{ids.length ? '继续添加参数' : '选择参数'}</option>
              {assets.map(asset => <option value={asset.parameterId} key={asset.parameterId} disabled={ids.includes(asset.parameterId)}>
                {asset.name}（{asset.code}）
              </option>)}
            </select>}
        </div>
        {ids.length > 0 && <div className="control-row">
          <small className="muted">下发值：<strong>{ids.map(nameOf).join(', ')}</strong></small>
          {!readOnly && <RemoveButton name={'清空 ' + rowLabel + ' 已选参数'} onClick={() => setParams(input, [])} />}
        </div>}
      </div>
    })}
  </section>
}

// Both input sections of one interface dataset share the same list: every fixed query
// parameter of the connection, including the positions inside JSON values, plus any
// position the dataset already stores so a stale entry stays visible and fixable.
export function DatasetAPIInputs({ base, dataset, table, assets, readOnly, label, change }: {
  base: string
  dataset: SceneDataset
  table?: SourceTable
  assets: ParameterAsset[]
  readOnly: boolean
  label: string
  change: (fields: Pick<SceneDataset, 'apiInputFilters' | 'apiInputParams'>) => void
}) {
  const saved = useAllQueryInputs(base, table, dataset.sourceId)
  const filters = arrayValue<SceneDatasetAPIInputFilter>(dataset.apiInputFilters)
  const params = arrayValue<SceneDatasetAPIInputParam>(dataset.apiInputParams)
  const inputs = [...new Set([...(saved ?? []), ...filters.map(item => item.input), ...params.map(item => item.input)])]
    .filter((path): path is string => !!path).sort()
  return <>
    {Boolean(dataset.filter) && <Guidance tone="warning">
      此数据集使用接口数据源，已保存的筛选条件不会生效。请移除筛选条件，改在下方配置入参过滤。
    </Guidance>}
    <DatasetAPIInputFilters filter={dataset.apiInputFilters} inputs={inputs} assets={assets}
      readOnly={readOnly} label={label}
      change={apiInputFilters => change({
        apiInputFilters,
        // One input cannot both filter rows and carry parameter values.
        apiInputParams: params.filter(item => !apiInputFilters.some(filter => filter.input === item.input)),
      })} />
    <DatasetAPIInputParams params={dataset.apiInputParams} inputs={inputs} assets={assets}
      readOnly={readOnly} label={label}
      change={apiInputParams => change({
        apiInputParams,
        apiInputFilters: filters.filter(item => !apiInputParams.some(param => param.input === item.input)),
      })} />
  </>
}

export function SceneDatasets({ config, change, readOnly, tableResult, assets = [], base = '', loadFieldValues }: SceneEditProps & {
  tableResult: { data?: SourceTable[]; loading: boolean; error?: unknown; reload: () => void }
  assets?: ParameterAsset[]
  base?: string
  loadFieldValues?: DatasetValueLoader
}) {
  const tables = tableResult.data ?? []
  const datasets = sceneDatasets(config, tables)
  const sourceOptions = [...new Map(tables.map(table => [table.sourceId, table.sourceName || table.sourceId]))]
  const legacyTable = textValue(objectValue(config.dataScope).tableId)
  const update = (next: SceneDataset[]) => {
    const parameters = unitParameterBindings(config)
    const legacyId = datasets[0]?.datasetId
    if (!Array.isArray(config.datasets) && legacyId && parameters.length && next.some(dataset => dataset.datasetId === legacyId)) {
      change({ ...config, datasets: next, unifiedParameterBindings: parameters.map(parameter => ({
        ...parameter,
        bindings: (parameter.bindings ?? []).map(binding => ({ ...binding, datasetId: binding.datasetId || legacyId })),
        excludedDatasetIds: parameter.excludedDatasetIds?.map(id => id || legacyId),
      })) })
      return
    }
    change({ ...config, datasets: next })
  }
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

  return <Card title="数据范围" actions={!readOnly && <AddButton onClick={addDataset}>添加数据集</AddButton>}>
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
          <div className="selection-list dataset-batch-picker">
            {tables.map(table => <label className="check dataset-choice" key={table.tableId}>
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
          {apiTable ? <DatasetAPIInputs base={base} dataset={dataset} table={table} assets={assets} readOnly={readOnly} label={name}
            change={fields => patch({ ...fields, filter: undefined })} />
            : (Boolean(dataset.filter) || !!table?.fields?.length) && <DatasetCondition tableId={table?.tableId} loadFieldValues={loadFieldValues}
            {...filterContext} connectorType={table?.connectorType} allowParameter={legacy} readOnly={readOnly} change={filter => patch({ filter })} />}
        </section>
      })}</div>}
    </div>
  </Card>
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
  return <div className="control-row rule-dataset-scope">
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
      <div className="control-row" role="group" aria-label="数据集操作">
        <Button aria-pressed={mode === 'bind'} primary={mode === 'bind'} onClick={() => setMode('bind')}>添加</Button>
        <Button aria-pressed={mode === 'exclude'} primary={mode === 'exclude'} onClick={() => setMode('exclude')}>排除</Button>
      </div>
      {choices.length > 0 ? <fieldset className="rule-dataset-options">
        <legend>{mode === 'bind' ? '要添加的数据集' : '要排除的数据集'}</legend>
        {choices.map(([id, name]) => <label className="check dataset-choice" key={id}>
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
  // The stored polish stays on the form; the flow marks it stale until the next
  // save stores the edited rules and polishes them again.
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
