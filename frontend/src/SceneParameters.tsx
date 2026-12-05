import { useId, useRef, useState } from 'react'
import { queryInputLabel } from './FixedQueryInputs'
import { admin, arrayValue, isAPITable, objectValue, type Field, type JsonObject, type SourceTable } from './api'
import { parameterBindingShape, parameterDatasetId, parameterTypeLabel, parameterTypes, rangeParameterTypes, unitParameterBindings, type ParameterAsset, type ParameterValuePair, type UnitParameterBinding, type UnitParameterTarget } from './parameterAssetConfig'
import { sceneDatasetNames, sceneDatasets, useAllQueryInputs, withSceneDatasets, type SceneDataset, type SceneDatasetAPIInputParam, type SceneEditProps } from './SceneFields'
import { AddButton, Badge, Button, Card, Empty, ErrorNotice, Guidance, Loading, RemoveButton, Select, TableScroll, TextInput, useLoad } from './ui'

const comparisons = { eq: '等于', neq: '不等于', gte: '大于等于', gt: '大于', lte: '小于等于', lt: '小于' }
const bindingComparisons: Record<string, string> = { ...comparisons, in: '属于清单（多选）', notIn: '不属于清单（多选）', between: '落在区间内' }

export function bindingOperators(asset: ParameterAsset, fieldType: string) {
  if (asset.shape === 'list') return ['in', 'notIn']
  if (asset.shape === 'range') return ['between']
  if (asset.type === 'string' && fieldType === 'string') return ['eq', 'neq', 'in', 'notIn']
  return rangeParameterTypes.includes(fieldType) || (asset.type === 'date' && fieldType === 'string')
    ? Object.keys(comparisons) : ['eq', 'neq']
}

function fieldName(field: Field) {
  return field.label || field.alias || field.columnName || field.fieldId
}

export function supportsField(asset: ParameterAsset, fieldType: string) {
  if (!Object.hasOwn(parameterTypes, fieldType)) return false
  if (asset.shape === 'range' && !rangeParameterTypes.includes(fieldType) && !(asset.type === 'date' && fieldType === 'string')) return false
  switch (asset.type) {
    case 'string': return true
    case 'date': return ['date', 'timestamp', 'string', 'integer', 'decimal'].includes(fieldType)
    case 'integer':
    case 'decimal': return ['integer', 'decimal', 'string', 'boolean'].includes(fieldType)
    case 'boolean': return ['boolean', 'string', 'integer', 'decimal'].includes(fieldType)
    case 'timestamp': return fieldType === 'timestamp'
  }
}

function supportsValueMap(asset: ParameterAsset, field?: Field) {
  return asset.type === 'string' && asset.shape !== 'range' && field?.type === 'string'
}

function usesValueMap(target: UnitParameterTarget) {
  return target.valueSource === 'valueMap' || (target.valueSource === undefined && !!target.valueMap?.length)
}

function targetConfigured(asset: ParameterAsset, target: UnitParameterTarget, field?: Field) {
  if (!field || !target.transform) return false
  if (supportsValueMap(asset, field) && usesValueMap(target)) {
    return target.transform === 'identity' && bindingOperators(asset, field.type).includes(target.operator) &&
      (target.valueMap ?? []).every(({ from, to }) => typeof from === 'string' &&
        (typeof to === 'string' || to === null && field.nullable))
  }
  if (target.transform !== 'auto') return !!target.operator
  return supportsField(asset, field.type) && bindingOperators(asset, field.type).includes(target.operator)
}

const valuePageSize = 100

function textFieldValueLabel(value: string | null) {
  if (value === null) return 'NULL（空值）'
  if (value === '') return '空字符串'
  return /^\s|\s$|[\r\n\t]| {2}|^(NULL（空值）|空字符串)$/.test(value) ? JSON.stringify(value) : value
}

function TextValueMap({ base, tableId, field, pairs, readOnly, change }: {
  base: string; tableId: string; field: Field; pairs: ParameterValuePair[]; readOnly: boolean
  change: (pairs: ParameterValuePair[]) => void
}) {
  const result = useLoad(async signal => {
    const values = new Set<string | null>()
    let offset = 0
    while (true) {
      const query = new URLSearchParams({ fieldId: field.fieldId, limit: String(valuePageSize), offset: String(offset) })
      const page = await admin<{ values: (string | null)[]; nextOffset?: number }>(
        base + '/result-tables/' + encodeURIComponent(tableId) + '/values?' + query, { signal })
      for (const value of page.values) values.add(value)
      if (page.nextOffset === undefined) return values
      if (page.nextOffset <= offset) throw new Error('读取字段值时未能继续分页。')
      offset = page.nextOffset
    }
  }, JSON.stringify([base, tableId, field.fieldId]))

  const rows = new Map<string | null, number[]>(Array.from(result.data ?? [], value => [value, []]))
  if (result.data) pairs.forEach((pair, index) => {
    if (typeof pair.to !== 'string' && pair.to !== null) return
    const indexes = rows.get(pair.to)
    if (indexes) indexes.push(index)
    else rows.set(pair.to, [index])
  })

  function setCallerValue(to: string | null, index: number | undefined, from: string | undefined) {
    if (index === undefined) {
      if (from !== undefined) change([...pairs, { from, to }])
    } else {
      change(from === undefined ? pairs.filter((_, i) => i !== index) : pairs.map((pair, i) => i === index ? { from, to } : pair))
    }
  }

  return <div className="fields">
    {!readOnly && <Guidance>只填写需要映射的调用参数值。留空的字段值按原值匹配，同一个调用值可对应多个字段值。</Guidance>}
    {result.loading && <Loading label="正在读取全部字段值" />}
    <ErrorNotice error={result.error} retry={result.reload} />
    {result.data && rows.size === 0 && <Empty>当前字段没有取值。</Empty>}
    {rows.size > 0 && <TableScroll label="字段值映射"><table className="parameter-value-table">
      <thead><tr><th scope="col">结果表字段值</th><th scope="col">调用参数值</th></tr></thead>
      <tbody>{Array.from(rows).map(([to, indexes]) => {
        const label = textFieldValueLabel(to)
        return <tr key={JSON.stringify(to)}>
          <th scope="row">{label}{!result.data?.has(to) && <small className="muted">当前值列表中未出现</small>}</th>
          <td>{(indexes.length ? indexes : [undefined]).map((index, position) => {
            const from = index === undefined ? undefined : pairs[index]?.from
            const inputLabel = label + ' 对应的参数值' + (indexes.length > 1 ? ' ' + (position + 1) : '')
            return <div className="parameter-value-input" data-control-size="small" key={position}>
              {readOnly ? (typeof from === 'string' ? textFieldValueLabel(from) : '原值') : <>
                <input aria-label={inputLabel} value={typeof from === 'string' ? from : ''} placeholder={from === '' ? '已映射为空字符串' : '留空取原值'}
                  onChange={event => setCallerValue(to, index, event.target.value || undefined)} />
                {from === undefined && <Button aria-label={inputLabel + '设为空字符串'} className="compact-button"
                  onClick={() => setCallerValue(to, index, '')}>空字符串</Button>}
                {index !== undefined && <RemoveButton name={'清除' + inputLabel} onClick={() => setCallerValue(to, index, undefined)} />}
              </>}
            </div>
          })}</td>
        </tr>
      })}</tbody>
    </table></TableScroll>}
  </div>
}

function ParameterTarget({ base, target, asset, table, takenInputs, readOnly, label, change, remove }: {
  base: string; target: UnitParameterTarget; asset: ParameterAsset; table?: SourceTable; readOnly: boolean; label: string
  takenInputs?: string[]
  change: (value: UnitParameterTarget) => void; remove: () => void
}) {
  const allFields = table?.fields ?? []
  const fields = allFields.filter(field => supportsField(asset, field.type))
  const field = allFields.find(item => item.fieldId === target.fieldId)
  const operators = bindingOperators(asset, field?.type ?? '')
  const canMap = supportsValueMap(asset, field)
  const mapped = canMap && usesValueMap(target)
  const historicalMap = !canMap && usesValueMap(target)
  const legacy = !!field && !!target.transform && target.transform !== 'auto' && !mapped
  const dialog = useRef<HTMLDialogElement>(null)
  const dialogTitle = useId()
  const [pending, setPending] = useState<UnitParameterTarget>()
  const inputs = table?.queryInputs?.length ? table.queryInputs : target.apiInput ? [target.apiInput] : []

  if (target.apiInput) return <section className="parameter-group parameter-target" role="group" aria-label={label}>
    <div className="inline-heading"><h5>{label}</h5>
      {!readOnly && <RemoveButton name={'移除' + label} onClick={remove} />}
    </div>
    <Select label="可控参数" value={target.apiInput} disabled={readOnly}
      onChange={event => change({ ...target, apiInput: event.target.value })}>
      {/* Every controllable input is listed so one unified parameter can take several;
          positions already bound to another parameter stay visible but unselectable. */}
      {inputs.map(path => <option key={path} value={path} disabled={path !== target.apiInput && !!takenInputs?.includes(path)}>
        {queryInputLabel(path)}{table?.queryInputs?.includes(path) ? '' : '（已不可用）'}
        {path !== target.apiInput && takenInputs?.includes(path) ? '（已绑定其他统一参数）' : ''}
      </option>)}
    </Select>
  </section>

  function configure(selected: Field | undefined, source: 'raw' | 'valueMap') {
    const operators = bindingOperators(asset, selected?.type ?? '')
    const next: UnitParameterTarget = { datasetId: target.datasetId, fieldId: selected?.fieldId ?? '', valueSource: source,
      transform: source === 'raw' ? 'auto' : 'identity', fallbackToRaw: source === 'valueMap' ? true : undefined, operator: operators.includes(target.operator) ? target.operator : operators[0] }
    if (target.valueMap?.length) {
      setPending(next)
      dialog.current?.showModal()
    } else change(next)
  }

  return <section className="parameter-group parameter-target" role="group" aria-label={label}>
    <div className="inline-heading"><h5>{label}</h5>
      {!readOnly && <RemoveButton name={'移除' + label} onClick={remove} />}
    </div>
    <div className="field-grid">
      <Select label="结果表字段" value={target.fieldId} disabled={readOnly || !fields.length} onChange={event => {
        const selected = fields.find(item => item.fieldId === event.target.value)
        configure(selected, mapped && supportsValueMap(asset, selected) ? 'valueMap' : 'raw')
      }}>
        <option value="">请选择字段</option>
        {target.fieldId && !fields.some(item => item.fieldId === target.fieldId) && <option value={target.fieldId}>
          {field ? fieldName(field) + '（历史关联）' : '原字段不可用（' + target.fieldId + '）'}
        </option>}
        {fields.map(item => <option value={item.fieldId} key={item.fieldId}>
          {fieldName(item)} · {parameterTypes[item.type as keyof typeof parameterTypes]}
        </option>)}
      </Select>
      {field && !historicalMap && <Select label="值来源" value={mapped ? 'valueMap' : 'raw'} disabled={readOnly || !canMap}
        onChange={event => configure(field, event.target.value === 'valueMap' && canMap ? 'valueMap' : 'raw')}>
        <option value="raw">原值</option>
        {canMap && <option value="valueMap">按值映射</option>}
      </Select>}
      <Select label="比较方式" value={target.operator} disabled={readOnly || !field || historicalMap || operators.length === 1}
        onChange={event => change({ ...target, operator: event.target.value })}>
        {!operators.includes(target.operator) && <option value={target.operator}>{bindingComparisons[target.operator] || '原比较方式不可用'}</option>}
        {operators.map(operator => <option value={operator} key={operator}>{bindingComparisons[operator]}</option>)}
      </Select>
    </div>
    {(target.operator === 'in' || target.operator === 'notIn') &&
      <small className="muted">调用方可传 JSON 数组或逗号分隔的多个值。</small>}
    {field && (legacy ? <div className="control-row">
      <small className="muted">此关联仍使用历史转换规则。</small>
      {!readOnly && supportsField(asset, field.type) && <Button onClick={() => configure(field, 'raw')}>改用原值自动转换</Button>}
    </div> : mapped && table ? <TextValueMap key={table.tableId + '/' + field.fieldId} base={base} tableId={table.tableId} field={field}
      pairs={target.valueMap ?? []} readOnly={readOnly} change={valueMap => change({ ...target, valueSource: 'valueMap', fallbackToRaw: true, valueMap })} /> :
      <small className="muted">{field.type === 'boolean' || asset.type === 'boolean' && ['integer', 'decimal'].includes(field.type)
        ? '系统将 true 或 1 转为真，将 false 或 0 转为假。' : '系统会把调用方原值自动转换为目标字段所需格式。'}</small>)}
    {!readOnly && <dialog className="dialog" ref={dialog} aria-labelledby={dialogTitle} aria-describedby={dialogTitle + '-description'} onClose={() => setPending(undefined)}>
      <h2 id={dialogTitle}>清除当前值映射？</h2>
      <p id={dialogTitle + '-description'}>此更改会从草稿中移除当前关联已配置的值映射。</p>
      <div className="dialog-actions">
        <Button autoFocus onClick={() => dialog.current?.close()}>取消</Button>
        <Button primary onClick={() => {
          if (pending) change(pending)
          dialog.current?.close()
        }}>清除并继续</Button>
      </div>
    </dialog>}
  </section>
}

// The unified parameter page now mirrors 「数据范围」: each dataset is one card, and the
// card's only action is adding a unified parameter to that dataset. A parameter still
// belongs to the unit, so binding a second dataset reuses the same parameter entry.
export function SceneParameters({ base, config, change, readOnly, tableResult, assets, catalogHref }: SceneEditProps & {
  base: string; tableResult: ReturnType<typeof useLoad<SourceTable[]>>; assets: ReturnType<typeof useLoad<ParameterAsset[]>>; catalogHref: React.ReactNode
}) {
  const tables = tableResult.data ?? []
  const selected = unitParameterBindings(config)
  const datasets = sceneDatasets(config, tables)
  // A controllable input the author added but has not attached a parameter to yet.
  // It only lives in the editor until a parameter is chosen for it.
  const [slots, setSlots] = useState<Record<string, string[]>>({})
  const dropSlot = (datasetId: string, input: string) => setSlots(current => ({
    ...current, [datasetId]: (current[datasetId] ?? []).filter(item => item !== input) }))
  const names = sceneDatasetNames(datasets, tables)
  const update = (unifiedParameterBindings: UnitParameterBinding[]) => change({ ...config, unifiedParameterBindings })

  // Edit one target or remove this card's targets together. A shared parameter
  // remains in the unit while any other dataset still has a link to it.
  function replaceTarget(parameterIndex: number, datasetId: string, position: number | undefined, value?: UnitParameterTarget) {
    const parameter = selected[parameterIndex]
    const targets = arrayValue<UnitParameterTarget>(parameter.bindings)
    let bindings: UnitParameterTarget[]
    if (position === undefined) {
      bindings = value ? [...targets, value] : targets.filter(target => (target.datasetId ?? '') !== datasetId)
    } else {
      bindings = value
        ? targets.map((target, index) => index === position ? value : target)
        : targets.filter((_, index) => index !== position)
    }
    // Removing the last target also removes this entry. Other declarations may
    // have empty bindings of their own and stay available for later use.
    update(bindings.length
      ? selected.map((item, i) => i === parameterIndex
        ? { ...item, bindings, excludedDatasetIds: undefined }
        : item)
      : selected.filter((_, i) => i !== parameterIndex))
  }

  function addParameter(datasetId: string, parameterId: string) {
    const existing = selected.findIndex(parameter => parameter.parameterId === parameterId)
    const table = tables.find(item => item.tableId === datasets.find(dataset => dataset.datasetId === datasetId)?.tableId)
    const asset = assets.data?.find(item => item.parameterId === parameterId)
    const blank: UnitParameterTarget = isAPITable(table)
      ? { datasetId: datasetId || undefined, apiInput: table?.queryInputs?.find(path => !inputTaken(datasetId, path)) ?? '',
        fieldId: '', operator: '', transform: '' }
      : { datasetId: datasetId || undefined, fieldId: '', operator: asset ? bindingOperators(asset, '')[0] : 'eq', valueSource: 'raw', transform: 'auto' }
    if (existing < 0) {
      update([...selected, { parameterId, bindings: [blank] }])
      return
    }
    replaceTarget(existing, datasetId, undefined, blank)
  }

  // A dataset may narrow one parameter on several positions, so links are added to
  // whichever entry the card already shows.
  function addTarget(parameterIndex: number, datasetId: string, apiInput?: string) {
    const asset = assets.data?.find(item => item.parameterId === selected[parameterIndex].parameterId)
    const table = tables.find(item => item.tableId === datasets.find(dataset => dataset.datasetId === datasetId)?.tableId)
    const target: UnitParameterTarget = apiInput
      ? { datasetId: datasetId || undefined, apiInput, fieldId: '', operator: '', transform: '' }
      : { datasetId: datasetId || undefined, fieldId: '', operator: asset ? bindingOperators(asset, '')[0] : 'eq', valueSource: 'raw', transform: 'auto' }
    replaceTarget(parameterIndex, datasetId, undefined, target)
  }

  // Change or move one input in a single form update. Preserve its position, the
  // dataset's filters and bindings on every other dataset, including legacy links.
  function setInputParameters(datasetId: string, input: string, parameterIds: string[], previousInput = input) {
    const next = datasets.map(dataset => {
      if (parameterDatasetId(config, dataset.datasetId) !== datasetId) return dataset
      const params = [...(dataset.apiInputParams ?? [])]
      const index = params.findIndex(item => item.input === previousInput)
      const previous = index >= 0 ? params[index] : undefined
      if (index >= 0) params.splice(index, 1)
      if (parameterIds.length) {
        // A default stays with its parameter; one that lost its parameter goes.
        const defaults = Object.fromEntries(Object.entries(previous?.defaults ?? {}).filter(([id]) => parameterIds.includes(id)))
        params.splice(index >= 0 ? index : params.length, 0,
          { input, parameterIds, ...(Object.keys(defaults).length ? { defaults } : {}) })
      }
      return { ...dataset, apiInputParams: params.length ? params : undefined }
    })
    const bindings = selected.flatMap(parameter => {
      const targets = arrayValue<UnitParameterTarget>(parameter.bindings)
      const kept = targets.filter(target => !((target.datasetId ?? '') === datasetId && target.apiInput === previousInput))
      if (kept.length === targets.length) return [parameter]
      return kept.length ? [{ ...parameter, bindings: kept }] : []
    })
    change(withSceneDatasets({ ...config, unifiedParameterBindings: bindings }, next))
  }

  function inputTaken(datasetId: string, path: string) {
    return selected.some(parameter => arrayValue<UnitParameterTarget>(parameter.bindings)
      .some(target => (target.datasetId ?? '') === datasetId && target.apiInput === path))
  }

  // One dataset states the value it sends for a parameter the caller omits. An
  // empty field clears it, so the parameter falls back to the catalog default.
  function setInputDefault(datasetId: string, input: string, parameterId: string, value: string, bound: string[]) {
    const next = datasets.map(dataset => {
      if (parameterDatasetId(config, dataset.datasetId) !== datasetId) return dataset
      const params = [...(dataset.apiInputParams ?? [])]
      const index = params.findIndex(item => item.input === input)
      // A parameter still bound only through its own binding moves onto the
      // dataset here, which is the documented conversion.
      const entry = index >= 0 ? params[index] : { input, parameterIds: bound }
      const defaults = { ...(entry.defaults ?? {}) }
      if (value.trim()) defaults[parameterId] = value.trim()
      else delete defaults[parameterId]
      const stored = { ...entry, defaults: Object.keys(defaults).length ? defaults : undefined }
      if (index >= 0) params[index] = stored
      else params.push(stored)
      return { ...dataset, apiInputParams: params }
    })
    const bindings = selected.flatMap(parameter => {
      const targets = arrayValue<UnitParameterTarget>(parameter.bindings)
      const kept = targets.filter(target => !((target.datasetId ?? '') === datasetId && target.apiInput === input))
      if (kept.length === targets.length) return [parameter]
      return kept.length ? [{ ...parameter, bindings: kept }] : []
    })
    change(withSceneDatasets({ ...config, unifiedParameterBindings: bindings }, next))
  }

  return <Card title="统一参数" className="scene-parameters" actions={<>{catalogHref}
    {!readOnly && <Button disabled={assets.loading} onClick={assets.reload}>刷新参数列表</Button>}</>}>
    <div className="fields">
      {tableResult.loading && <Loading label="正在读取可用结果表" />}
      <ErrorNotice error={tableResult.error} retry={tableResult.reload} />
      {assets.loading && <Loading label="正在读取参数资产" />}
      <ErrorNotice error={assets.error} retry={assets.reload} />
      {!datasets.length && !tables.length && !assets.loading && <Empty>添加数据集后可配置统一参数。</Empty>}
      {datasets.length > 0 && <p className="muted">每个数据集只需关联用到的统一参数，也可以留空。调用方按参数编码传值，值会用于关联的字段或 API 入参。数据行过滤在「数据范围」中配置。</p>}
      <div className="adaptive-grid scene-dataset-grid">{datasets.map((dataset, datasetIndex) => {
        const id = parameterDatasetId(config, dataset.datasetId)
        return <DatasetParameterCard key={dataset.datasetId} dataset={dataset} config={config} base={base}
          tables={tables} assets={assets} readOnly={readOnly}
          name={names.get(dataset.datasetId) || '数据集 ' + (datasetIndex + 1)}
          slot={slots[id] ?? []}
          addSlot={input => setSlots(current => ({ ...current, [id]: [...(current[id] ?? []), input] }))}
          dropSlot={input => dropSlot(id, input)}
          moveSlot={(from, to) => setSlots(current => ({ ...current,
            [id]: [...(current[id] ?? []).filter(item => item !== from), to] }))}
          addParameter={addParameter} addTarget={addTarget} replaceTarget={replaceTarget}
          setInputParameters={setInputParameters} setInputDefault={setInputDefault} />
      })}</div>
    </div>
  </Card>
}

// Stage new assets in click order so a single confirmation appends the whole
// selection to this input. Cancelling the dialog leaves the draft untouched.
function InputParameterPicker({ available, input, label, boundCount, add }: {
  available: ParameterAsset[]; input: string; label: string; boundCount: number; add: (ids: string[]) => void
}) {
  const dialog = useRef<HTMLDialogElement>(null)
  const title = useId()
  const [selection, setSelection] = useState<string[] | null>(null)
  return <>
    <Button aria-label={label + ' 添加统一参数'} aria-haspopup="dialog" disabled={!available.length} onClick={() => {
      setSelection([])
      dialog.current?.showModal()
    }}>{available.length ? '添加统一参数' : boundCount ? '已全部添加' : '暂无可选参数'}</Button>
    <dialog ref={dialog} className="dialog" aria-labelledby={title} onClose={() => setSelection(null)}>
      {selection && <>
        <h2 id={title}>为 {queryInputLabel(input)} 添加统一参数</h2>
        <p>可勾选多项，参数按勾选顺序追加。</p>
        <div className="choice-grid">
          {available.map(asset => <label key={asset.parameterId} className="check">
            <input type="checkbox" checked={selection.includes(asset.parameterId)} onChange={event => {
              const checked = event.target.checked
              setSelection(checked ? [...selection, asset.parameterId] : selection.filter(id => id !== asset.parameterId))
            }} /><span>{asset.name}（{asset.code}）</span>
          </label>)}
        </div>
        <div className="dialog-actions">
          <Button onClick={() => dialog.current?.close()}>取消</Button>
          <Button primary disabled={!selection.length} onClick={() => {
            add(selection)
            dialog.current?.close()
          }}>添加所选参数（{selection.length}）</Button>
        </div>
      </>}
    </dialog>
  </>
}

// One dataset card of 「统一参数」. An interface dataset is laid out by controllable
// input: the author adds an input, then attaches parameters to it. The offered inputs
// are every fixed query parameter of the connection plus the positions inside its JSON
// values, so nothing is filtered out and the author configures the request freely.
function DatasetParameterCard({ dataset, config, base, tables, assets, readOnly, name, slot, addSlot, dropSlot,
  moveSlot, addParameter, addTarget, replaceTarget, setInputParameters, setInputDefault }: {
  dataset: SceneDataset
  config: JsonObject
  base: string
  tables: SourceTable[]
  assets: ReturnType<typeof useLoad<ParameterAsset[]>>
  readOnly: boolean
  name: string
  slot: string[]
  addSlot: (input: string) => void
  dropSlot: (input: string) => void
  moveSlot: (from: string, to: string) => void
  addParameter: (datasetId: string, parameterId: string) => void
  addTarget: (parameterIndex: number, datasetId: string, apiInput?: string) => void
  replaceTarget: (parameterIndex: number, datasetId: string, position: number | undefined, value?: UnitParameterTarget) => void
  setInputParameters: (datasetId: string, input: string, parameterIds: string[], previousInput?: string) => void
  setInputDefault: (datasetId: string, input: string, parameterId: string, value: string, bound: string[]) => void
}) {
  const selected = unitParameterBindings(config)
  const scope = objectValue(config.dataScope)
  const datasets = sceneDatasets(config, tables)
  const datasetId = parameterDatasetId(config, dataset.datasetId)
  const table = tables.find(item => item.tableId === dataset.tableId)
  const apiTable = isAPITable(table)
  const options = (assets.data ?? []).filter(asset => !bindingFor(selected.find(item => item.parameterId === asset.parameterId), datasetId))
  // Each input has one unified-parameter row on this card. That row can hold
  // several assets and can share the input with a dataset filter.
  const usedInputs = [...new Set([
    ...selected.flatMap(parameter => arrayValue<UnitParameterTarget>(parameter.bindings))
      .filter(target => (target.datasetId ?? '') === datasetId).map(target => target.apiInput),
    ...arrayValue<SceneDatasetAPIInputParam>(dataset.apiInputParams).map(item => item.input),
  ])].filter((path): path is string => !!path)
  // Every input the connection offers, including the ones this dataset has not bound
  // yet and the ones it already stores, so a stale position stays visible and fixable.
  const offered = [...new Set([...(useAllQueryInputs(base, table) ?? []),
    ...usedInputs, ...slot])].sort()
  // Only another unified row in this dataset occupies a position. A filter or a
  // binding in a different dataset can use the same input independently.
  const availableInputs = offered.filter(path => !usedInputs.includes(path) && !slot.includes(path))
  const entries = selected.map((parameter, position) => ({ parameter, position,
    positions: positionsFor(parameter, datasetId) })).filter(({ positions }) => positions.length > 0)
  const openSlot = availableInputs[0]
  const canAddInput = apiTable && !!openSlot
  const inputRows = apiTable ? [...new Set([...usedInputs, ...slot].filter((path): path is string => !!path))] : []
  return <section className="editor-item" data-wide={entries.some(entry => usesValueMap(entryTarget(entry))) || undefined}>
    <div className="inline-heading">
      <div className="control-row"><h3>{name}</h3>
        <Badge>{apiTable ? usedInputs.length + ' 个可控参数' : entries.length + ' 个统一参数'}</Badge>
      </div>
      {!readOnly && (apiTable
        ? canAddInput && <AddButton onClick={() => addSlot(openSlot!)}>添加可控参数</AddButton>
        : !!options.length && <Select label={name + ' 添加统一参数'} value="" onChange={event => {
          if (event.target.value) addParameter(datasetId, event.target.value)
        }}>
          <option value="">添加统一参数</option>
          {options.map(asset => <option value={asset.parameterId} key={asset.parameterId}>{asset.name}（{asset.code}）</option>)}
        </Select>)}
    </div>
    {apiTable && <Guidance>{offered.length
      ? '选择入参后可关联一个或多个统一参数。多个参数按添加顺序以英文逗号拼接。同一入参也可配置过滤值，两处的取值会一起发送。'
      : '此数据源没有可关联的固定查询参数。如需对外传参，可在数据源中添加。'}</Guidance>}
    {apiTable && !inputRows.length && <Empty>此数据集尚未添加可控参数。</Empty>}
    {apiTable && inputRows.map((input, row) => {
      // Parameters attached through their own bindings still show up here; the
      // first edit moves the whole list onto the dataset.
      const legacyIds = entries.flatMap(entry => entry.positions
        .filter(position => arrayValue<UnitParameterTarget>(entry.parameter.bindings)[position].apiInput === input)
        .map(() => entry.parameter.parameterId))
      const storedIds = dataset.apiInputParams?.find(item => item.input === input)?.parameterIds ?? []
      const bound = [...new Set([...storedIds, ...legacyIds])]
      const rowLabel = name + ' 可控参数 ' + (row + 1)
      const free = (assets.data ?? []).filter(asset => !bound.includes(asset.parameterId))
      const setRow = (parameterIds: string[]) => setInputParameters(datasetId, input, parameterIds)
      // Keep removal beside the input it deletes. The ordered links and their picker share a separate group.
      return <section className="parameter-binding" key={input} role="group" aria-label={rowLabel}>
        <div className="parameter-binding-input">
          <Select label="可控参数" aria-label={rowLabel} title={queryInputLabel(input)} value={input} disabled={readOnly} onChange={event => {
            const next = event.target.value
            if (bound.length) setInputParameters(datasetId, next, bound, input)
            if (slot.includes(input)) moveSlot(input, next)
          }}>
            {offered.map(path => <option value={path} key={path} disabled={path !== input && !availableInputs.includes(path)}>
              {queryInputLabel(path)}
            </option>)}
          </Select>
          {!readOnly && <RemoveButton name={'移除' + rowLabel} onClick={() => {
            if (bound.length) setRow([])
            dropSlot(input)
          }} />}
        </div>
        {(!readOnly || bound.length > 0) && <div className="parameter-binding-links">
          <div className="inline-heading"><strong>统一参数</strong>
            {!readOnly && <InputParameterPicker available={free} label={rowLabel} input={input} boundCount={bound.length}
              add={ids => setRow([...bound, ...ids])} />}
          </div>
          {bound.length > 0 && <ol className="bound-parameters" aria-label="统一参数" data-control-size="small">
            {bound.map(parameterId => {
              const asset = assets.data?.find(entry => entry.parameterId === parameterId)
              const title = asset ? asset.name + '（' + asset.code + '）' : parameterId
              const stored = dataset.apiInputParams?.find(item => item.input === input)?.defaults?.[parameterId] ?? ''
              return <li key={parameterId}>
                <div className="bound-parameter-info">
                  <span>{title}</span>
                  {asset && <Badge tone="success">已关联</Badge>}
                </div>
                {!readOnly && <RemoveButton name={'移除统一参数 ' + title + ' 与' + rowLabel + '的关联'}
                  onClick={() => setRow(bound.filter(item => item !== parameterId))} />}
                {/* The default belongs to the parameter, so it takes its own line
                    under the name instead of squeezing the row. */}
                {asset && <div className="bound-parameter-default">
                  <TextInput label="默认值" value={stored} readOnly={readOnly}
                    hint="调用方不传此参数时，本数据集下发该值；留空则用参数自身的默认值。"
                    onChange={event => setInputDefault(datasetId, input, parameterId, event.target.value, bound)} />
                </div>}
              </li>
            })}
          </ol>}
          {bound.length > 1 && <small>该可控参数将按此顺序以英文逗号拼接成一个值下发。</small>}
        </div>}
      </section>
    })}
    {!apiTable && !entries.length && <Empty>此数据集尚未配置统一参数。</Empty>}
    {!apiTable && entries.map(({ parameter, position: index, positions }) => {
      const asset = assets.data?.find(item => item.parameterId === parameter.parameterId)
      const targets = arrayValue<UnitParameterTarget>(parameter.bindings)
      const target = targets[positions[0]]
      const shape = asset && parameterBindingShape(asset, targets)
      const title = asset ? asset.name + '（' + asset.code + '）' : parameter.parameterId
      const field = table?.fields?.find(item => item.fieldId === target.fieldId)
      const legacyScope = !Array.isArray(config.datasets) || (dataset === datasets[0] && !!dataset.tableId &&
        dataset.tableId === scope.tableId)
      const conflict = !!asset && legacyScope && !!target && arrayValue<JsonObject>(config.parameterBindings)
        .some(item => item.name === asset.code && (item.type !== asset.type || shape && shape !== 'scalar'))
      // Every link must resolve, so a partly bound parameter reads as pending.
      const configured = !!asset && !conflict && positions.every(position => targets[position].apiInput
        ? offered.includes(targets[position].apiInput!)
        : targetConfigured(asset, targets[position], table?.fields?.find(item => item.fieldId === targets[position].fieldId)))
      const fieldTargets = apiTable && positions.some(position => !targets[position].apiInput)
      const apiPositions = positions.filter(position => !!targets[position].apiInput)
      return <section key={parameter.parameterId} className="parameter-group" role="group" aria-label={title}>
        <div className="inline-heading"><div className="control-row"><h4>{title}</h4>
          {asset && <Badge>{parameterTypeLabel({ ...asset, shape })}</Badge>}
          <Badge tone={configured ? 'success' : 'warning'}>{configured ? '已关联' : '待配置'}</Badge>
          {apiPositions.length > 0 && <Badge>{apiPositions.length + ' 个可控参数'}</Badge>}
        </div>
          {!readOnly && <div className="control-row">
            {!apiTable && !!table?.fields?.length && <AddButton onClick={() => addTarget(index, datasetId)}>添加字段关联</AddButton>}
            <RemoveButton name={'从此数据集移除参数 ' + title} onClick={() => replaceTarget(index, datasetId, undefined)} />
          </div>}
        </div>
        {!asset && assets.data && <p className="field-error">此参数资产不可用。</p>}
        {asset?.description && <p className="muted">{asset.description}</p>}
        {conflict && <Guidance tone="warning">统一参数与此数据集的同名原参数类型或形态冲突。请选择其他统一参数。</Guidance>}
        {fieldTargets && <Guidance tone="warning">此数据集不支持字段关联，请移除下方的字段关联。</Guidance>}
        {asset && positions.map(position => <ParameterTarget base={base} asset={asset} target={targets[position]} table={table}
          readOnly={readOnly} key={position}
          takenInputs={usedInputs.filter((path): path is string => !!path && !positions.some(item => targets[item].apiInput === path))}
          label={(targets[position].apiInput ? 'API 入参关联 ' : '字段关联 ') +
            (positions.filter(item => !!targets[item].apiInput === !!targets[position].apiInput && item <= position).length)}
          change={value => replaceTarget(index, datasetId, position, value)}
          remove={() => replaceTarget(index, datasetId, position)} />)}
      </section>
    })}
  </section>
}

function positionsFor(parameter: UnitParameterBinding, datasetId: string) {
  return arrayValue<UnitParameterTarget>(parameter.bindings)
    .map((target, position) => (target.datasetId ?? '') === datasetId ? position : -1).filter(position => position >= 0)
}

function positionFor(parameter: UnitParameterBinding, datasetId: string) {
  const position = arrayValue<UnitParameterTarget>(parameter.bindings).findIndex(target => (target.datasetId ?? '') === datasetId)
  return position < 0 ? undefined : position
}

function bindingFor(parameter: UnitParameterBinding | undefined, datasetId: string) {
  if (!parameter) return undefined
  const position = positionFor(parameter, datasetId)
  return position === undefined ? undefined : arrayValue<UnitParameterTarget>(parameter.bindings)[position]
}

function entryTarget(entry: { parameter: UnitParameterBinding; positions: number[] }) {
  return arrayValue<UnitParameterTarget>(entry.parameter.bindings)[entry.positions[0]]
}
