import { SlidersHorizontal, TriangleAlert } from 'lucide-react'
import { useId, useRef, useState } from 'react'
import { inputFormatHint, queryInputLabel } from './FixedQueryInputs'
import { admin, arrayValue, isAPITable, objectValue, type Field, type JsonObject, type SourceTable } from './api'
import { formatParameterValue, parameterBindingShape, parameterDatasetId, parameterTypeLabel, parameterTypes, rangeParameterTypes, unitParameterBindings, type ParameterAsset, type ParameterValuePair, type UnitParameterBinding, type UnitParameterTarget } from './parameterAssetConfig'
import { sceneDatasetNames, sceneDatasets, useAllQueryInputs, withSceneDatasets, type SceneDataset, type SceneDatasetAPIInputParam, type SceneEditProps } from './SceneFields'
import { DialogHeading, AddButton, Badge, Button, Card, Empty, ErrorNotice, Guidance, HelpTip, Loading, RemoveButton, Select, TableScroll, TextInput, useLoad } from './ui'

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
      (target.valueMap ?? []).every(({ from, to }) => typeof from === 'string' && (typeof to === 'string' || to === null))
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

type BoundFieldItem = {
  parameter: UnitParameterBinding
  parameterIndex: number
  target: UnitParameterTarget
  targetPosition: number
}

function FieldBoundParameter({ base, item, asset, table, field, legacyScope, legacyBindings, rowLabel, readOnly, change, remove }: {
  base: string
  item: BoundFieldItem
  asset?: ParameterAsset
  table?: SourceTable
  field?: Field
  legacyScope: boolean
  legacyBindings: JsonObject[]
  rowLabel: string
  readOnly: boolean
  change: (value: UnitParameterTarget) => void
  remove: () => void
}) {
  const { parameter, target } = item
  const targets = arrayValue<UnitParameterTarget>(parameter.bindings)
  const shape = asset && parameterBindingShape(asset, targets)
  const title = asset ? asset.name + '（' + asset.code + '）' : parameter.parameterId
  const operators = asset ? bindingOperators(asset, field?.type ?? '') : []
  const canMap = !!asset && supportsValueMap(asset, field)
  const mapped = canMap && usesValueMap(target)
  const historicalMap = !canMap && usesValueMap(target)
  const legacy = !!field && !!target.transform && target.transform !== 'auto' && !mapped
  const conflict = !!asset && legacyScope && legacyBindings.some(binding => binding.name === asset.code && (binding.type !== asset.type || shape && shape !== 'scalar'))
  const incompatible = !!asset && !!field && !supportsField(asset, field.type)
  const configured = !!asset && !conflict && targetConfigured(asset, target, field)
  const defaultValue = typeof target.default === 'string' ? target.default : formatParameterValue(target.default, shape)
  const dialog = useRef<HTMLDialogElement>(null)
  const dialogTitle = useId()
  const [pending, setPending] = useState<UnitParameterTarget>()

  function configure(source: 'raw' | 'valueMap') {
    if (!asset) return
    const nextOperators = bindingOperators(asset, field?.type ?? '')
    const next: UnitParameterTarget = {
      datasetId: target.datasetId,
      fieldId: field?.fieldId ?? target.fieldId,
      valueSource: source,
      transform: source === 'raw' ? 'auto' : 'identity',
      fallbackToRaw: source === 'valueMap' ? true : undefined,
      operator: nextOperators.includes(target.operator) ? target.operator : nextOperators[0],
      default: target.default,
    }
    if (target.valueMap?.length && source === 'raw') {
      setPending(next)
      dialog.current?.showModal()
    } else {
      change(next)
    }
  }

  return <li className={mapped ? 'bound-parameter-wide' : undefined} role="group" aria-label={title}>
    <div className="bound-parameter-info">
      <span>{title}</span>
      {asset && <Badge>{parameterTypeLabel({ ...asset, shape })}</Badge>}
      <Badge tone={configured ? 'success' : 'warning'}>{configured ? '已关联' : '待配置'}</Badge>
    </div>
    {!readOnly && <RemoveButton name={'移除统一参数 ' + title + ' 与' + rowLabel + '的关联'} onClick={remove} />}
    {!asset && <p className="field-error bound-parameter-extra">此参数资产不可用。</p>}
    {asset?.description && <small className="muted bound-parameter-extra">{asset.description}</small>}
    {conflict && <div className="bound-parameter-extra"><Guidance tone="warning">统一参数与此数据集的同名原参数类型或形态冲突。请选择其他统一参数。</Guidance></div>}
    {incompatible && <div className="bound-parameter-extra"><Guidance tone="warning">此统一参数与当前字段类型不兼容，请切换字段或移除该关联。</Guidance></div>}
    {asset && <div className="bound-parameter-controls">
      <Select label="比较方式" value={target.operator} disabled={readOnly || !field || historicalMap || incompatible || operators.length <= 1}
        onChange={event => change({ ...target, operator: event.target.value })}>
        {!operators.includes(target.operator) && <option value={target.operator}>{bindingComparisons[target.operator] || '原比较方式不可用'}</option>}
        {operators.map(operator => <option value={operator} key={operator}>{bindingComparisons[operator]}</option>)}
      </Select>
      {field && !historicalMap && !incompatible && <Select label="值来源" value={mapped ? 'valueMap' : 'raw'} disabled={readOnly || !canMap}
        onChange={event => configure(event.target.value === 'valueMap' && canMap ? 'valueMap' : 'raw')}>
        <option value="raw">原值</option>
        {canMap && <option value="valueMap">按值映射</option>}
      </Select>}
    </div>}
    {(target.operator === 'in' || target.operator === 'notIn') &&
      <small className="muted bound-parameter-extra">调用方可传逗号分隔的多个值（如 a,b,c）或 JSON 数组。</small>}
    {asset && field && !incompatible && (legacy ? <div className="control-row bound-parameter-extra">
      <small className="muted">此关联仍使用历史转换规则。</small>
      {!readOnly && supportsField(asset, field.type) && <Button onClick={() => configure('raw')}>改用原值自动转换</Button>}
    </div> : mapped && table ? <div className="bound-parameter-extra">
      <TextValueMap key={table.tableId + '/' + field.fieldId} base={base} tableId={table.tableId} field={field}
        pairs={target.valueMap ?? []} readOnly={readOnly} change={valueMap => change({ ...target, valueSource: 'valueMap', fallbackToRaw: true, valueMap })} />
    </div> : <small className="muted bound-parameter-extra">{field.type === 'boolean' || asset.type === 'boolean' && ['integer', 'decimal'].includes(field.type)
      ? '系统将 true 或 1 转为真，将 false 或 0 转为假。' : '系统会把调用方原值自动转换为目标字段所需格式。'}</small>)}
    {asset && <div className="bound-parameter-default">
      <TextInput label="默认值" value={defaultValue} readOnly={readOnly}
        hint="调用方不传此参数时，本数据集使用该值筛选；留空则用参数自身的默认值。"
        onChange={event => change({ ...target, default: event.target.value.trim() ? event.target.value : undefined })} />
    </div>}
    {!readOnly && <dialog className="dialog" ref={dialog} aria-labelledby={dialogTitle} aria-describedby={dialogTitle + '-description'} onClose={() => setPending(undefined)}>
      <h2 id={dialogTitle} className="dialog-heading" data-danger><TriangleAlert size={21} aria-hidden />清除当前值映射？</h2>
      <p id={dialogTitle + '-description'}>此更改会从草稿中移除当前关联已配置的值映射。</p>
      <div className="dialog-actions">
        <Button autoFocus onClick={() => dialog.current?.close()}>取消</Button>
        <Button className="button-danger" onClick={() => {
          if (pending) change(pending)
          dialog.current?.close()
        }}>清除并继续</Button>
      </div>
    </dialog>}
  </li>
}

function FieldParameterRow({ base, fieldId, rowLabel, table, allFields, availableFields, boundItems, assets, legacyScope, legacyBindings, readOnly,
  onChangeField, onRemoveRow, onAttachParameters, onUpdateTarget, onRemoveTarget }: {
  base: string
  fieldId: string
  rowLabel: string
  table?: SourceTable
  allFields: Field[]
  availableFields: string[]
  boundItems: BoundFieldItem[]
  assets: ParameterAsset[]
  legacyScope: boolean
  legacyBindings: JsonObject[]
  readOnly: boolean
  onChangeField: (nextFieldId: string) => void
  onRemoveRow: () => void
  onAttachParameters: (parameterIds: string[]) => void
  onUpdateTarget: (parameterIndex: number, targetPosition: number, value: UnitParameterTarget) => void
  onRemoveTarget: (parameterIndex: number, targetPosition: number) => void
}) {
  const field = allFields.find(item => item.fieldId === fieldId)
  const boundIds = new Set(boundItems.map(item => item.parameter.parameterId))
  const unbound = assets.filter(asset => !boundIds.has(asset.parameterId))
  const freeCompatible = field ? unbound.filter(asset => supportsField(asset, field.type)) : []
  const freeIncompatible = field ? unbound.filter(asset => !supportsField(asset, field.type)) : []
  const dialog = useRef<HTMLDialogElement>(null)
  const dialogTitle = useId()
  const [pendingField, setPendingField] = useState<string>()

  function handleFieldChange(nextFieldId: string) {
    if (nextFieldId === fieldId) return
    if (boundItems.some(item => !!item.target.valueMap?.length)) {
      setPendingField(nextFieldId)
      dialog.current?.showModal()
      return
    }
    onChangeField(nextFieldId)
  }

  return <section className="parameter-binding" role="group" aria-label={rowLabel}>
    <div className="parameter-binding-input">
      <Select label="结果表字段" aria-label={rowLabel} title={field ? fieldName(field) : fieldId} value={fieldId}
        disabled={readOnly || (!allFields.length && !fieldId)} onChange={event => handleFieldChange(event.target.value)}>
        {!fieldId && <option value="">请选择字段</option>}
        {fieldId && !field && <option value={fieldId}>原字段不可用（{fieldId}）</option>}
        {allFields.map(item => <option value={item.fieldId} key={item.fieldId}
          disabled={item.fieldId !== fieldId && !availableFields.includes(item.fieldId)}>
          {fieldName(item)} · {parameterTypes[item.type as keyof typeof parameterTypes] ?? item.type}
        </option>)}
      </Select>
      {!readOnly && <RemoveButton name={'移除' + rowLabel} onClick={onRemoveRow} />}
    </div>
    {(!readOnly || boundItems.length > 0) && <div className="parameter-binding-links">
      <div className="inline-heading"><strong>统一参数</strong>
        {!readOnly && <InputParameterPicker available={freeCompatible} incompatible={freeIncompatible} label={rowLabel}
          targetLabel={field ? fieldName(field) : '该字段'} boundCount={boundItems.length} disabled={!field}
          add={onAttachParameters} />}
      </div>
      {boundItems.length > 0 && <ol className="bound-parameters" aria-label="统一参数" data-control-size="small">
        {boundItems.map(item => <FieldBoundParameter key={item.parameter.parameterId + ':' + item.targetPosition}
          base={base} item={item} asset={assets.find(entry => entry.parameterId === item.parameter.parameterId)}
          table={table} field={field} legacyScope={legacyScope} legacyBindings={legacyBindings}
          rowLabel={rowLabel} readOnly={readOnly}
          change={value => onUpdateTarget(item.parameterIndex, item.targetPosition, value)}
          remove={() => onRemoveTarget(item.parameterIndex, item.targetPosition)} />)}
      </ol>}
    </div>}
    {!readOnly && <dialog className="dialog" ref={dialog} aria-labelledby={dialogTitle} aria-describedby={dialogTitle + '-description'} onClose={() => setPendingField(undefined)}>
      <h2 id={dialogTitle} className="dialog-heading" data-danger><TriangleAlert size={21} aria-hidden />清除当前值映射？</h2>
      <p id={dialogTitle + '-description'}>切换字段会清除当前字段关联下已配置的值映射。</p>
      <div className="dialog-actions">
        <Button autoFocus onClick={() => dialog.current?.close()}>取消</Button>
        <Button className="button-danger" onClick={() => {
          if (pendingField !== undefined) onChangeField(pendingField)
          dialog.current?.close()
        }}>清除并继续</Button>
      </div>
    </dialog>}
  </section>
}

// The unified parameter page mirrors 「数据范围」: each dataset is one card laid out
// target-first (controllable API input or controllable database field -> bound unified parameters).
export function SceneParameters({ base, config, change, readOnly, tableResult, assets, manager }: SceneEditProps & {
  base: string; tableResult: ReturnType<typeof useLoad<SourceTable[]>>; assets: ReturnType<typeof useLoad<ParameterAsset[]>>; manager: React.ReactNode
}) {
  const tables = tableResult.data ?? []
  const selected = unitParameterBindings(config)
  const datasets = sceneDatasets(config, tables)
  // A controllable input or field the author added but has not attached a parameter to yet.
  // It only lives in the editor until a parameter is chosen for it.
  const [slots, setSlots] = useState<Record<string, string[]>>({})
  const dropSlot = (datasetId: string, key: string) => setSlots(current => ({
    ...current, [datasetId]: (current[datasetId] ?? []).filter(item => item !== key) }))
  const names = sceneDatasetNames(datasets, tables)
  const update = (unifiedParameterBindings: UnitParameterBinding[]) => change({ ...config, unifiedParameterBindings })

  function tableForDataset(datasetId: string) {
    const dataset = datasets.find(item => parameterDatasetId(config, item.datasetId) === datasetId)
    return tables.find(item => item.tableId === dataset?.tableId)
  }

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

  // Attach one or more unified parameters to a database field in one update.
  function attachFieldParameters(datasetId: string, fieldId: string, parameterIds: string[]) {
    if (!parameterIds.length) return
    const table = tableForDataset(datasetId)
    const field = table?.fields?.find(item => item.fieldId === fieldId)
    let next = selected.map(item => ({ ...item, bindings: [...arrayValue<UnitParameterTarget>(item.bindings)] }))
    for (const parameterId of parameterIds) {
      const asset = assets.data?.find(item => item.parameterId === parameterId)
      const operator = asset ? bindingOperators(asset, field?.type ?? '')[0] : 'eq'
      const target: UnitParameterTarget = {
        datasetId: datasetId || undefined,
        fieldId,
        operator,
        valueSource: 'raw',
        transform: 'auto',
      }
      const existing = next.findIndex(item => item.parameterId === parameterId)
      if (existing < 0) {
        next = [...next, { parameterId, bindings: [target] }]
      } else {
        next[existing] = { ...next[existing], bindings: [...next[existing].bindings, target], excludedDatasetIds: undefined }
      }
    }
    update(next)
  }

  // Move all unified parameter links on one database field row to another field.
  function moveFieldTargets(datasetId: string, previousFieldId: string, nextFieldId: string) {
    const table = tableForDataset(datasetId)
    const nextField = table?.fields?.find(item => item.fieldId === nextFieldId)
    const next = selected.map(parameter => {
      const asset = assets.data?.find(item => item.parameterId === parameter.parameterId)
      const targets = arrayValue<UnitParameterTarget>(parameter.bindings)
      let changed = false
      const bindings = targets.map(target => {
        if ((target.datasetId ?? '') !== datasetId || target.apiInput || target.fieldId !== previousFieldId) return target
        changed = true
        const operators = asset ? bindingOperators(asset, nextField?.type ?? '') : ['eq']
        return {
          datasetId: target.datasetId,
          fieldId: nextFieldId,
          operator: operators.includes(target.operator) ? target.operator : operators[0],
          valueSource: 'raw' as const,
          transform: 'auto',
          default: target.default,
        }
      })
      return changed ? { ...parameter, bindings, excludedDatasetIds: undefined } : parameter
    })
    update(next)
  }

  // Remove all unified parameter links on one database field row while keeping
  // unrelated unused parameter declarations untouched.
  function removeFieldTargets(datasetId: string, fieldId: string) {
    const next = selected.flatMap(parameter => {
      const targets = arrayValue<UnitParameterTarget>(parameter.bindings)
      const kept = targets.filter(target => !((target.datasetId ?? '') === datasetId && !target.apiInput && target.fieldId === fieldId))
      if (kept.length === targets.length) return [parameter]
      return kept.length ? [{ ...parameter, bindings: kept, excludedDatasetIds: undefined }] : []
    })
    update(next)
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

  return <Card icon={SlidersHorizontal} title="统一参数" className="scene-parameters"
    help={datasets.length > 0 ? '每个数据集只需关联用到的统一参数，也可以留空。调用方按参数编码传值，值会用于关联的字段或 API 入参。数据行过滤在「数据范围」中配置。' : undefined} actions={manager}>
    <div className="fields">
      {tableResult.loading && <Loading label="正在读取可用结果表" />}
      <ErrorNotice error={tableResult.error} retry={tableResult.reload} />
      {assets.loading && <Loading label="正在读取参数资产" />}
      <ErrorNotice error={assets.error} retry={assets.reload} />
      {!datasets.length && !tables.length && !assets.loading && <Empty>添加数据集后可配置统一参数。</Empty>}
      <div className="adaptive-grid scene-dataset-grid">{datasets.map((dataset, datasetIndex) => {
        const id = parameterDatasetId(config, dataset.datasetId)
        return <DatasetParameterCard key={dataset.datasetId} dataset={dataset} config={config} base={base}
          tables={tables} assets={assets} readOnly={readOnly}
          name={names.get(dataset.datasetId) || '数据集 ' + (datasetIndex + 1)}
          slot={slots[id] ?? []}
          addSlot={key => setSlots(current => ({ ...current, [id]: [...(current[id] ?? []), key] }))}
          dropSlot={key => dropSlot(id, key)}
          moveSlot={(from, to) => setSlots(current => ({ ...current,
            [id]: [...(current[id] ?? []).filter(item => item !== from), to] }))}
          replaceTarget={replaceTarget}
          attachFieldParameters={attachFieldParameters}
          moveFieldTargets={moveFieldTargets}
          removeFieldTargets={removeFieldTargets}
          setInputParameters={setInputParameters} setInputDefault={setInputDefault} />
      })}</div>
    </div>
  </Card>
}

// Stage new assets in click order so a single confirmation appends the whole
// selection to this target. Cancelling the dialog leaves the draft untouched.
function InputParameterPicker({ available, incompatible = [], targetLabel, label, boundCount, disabled, add }: {
  available: ParameterAsset[]
  incompatible?: ParameterAsset[]
  targetLabel: string
  label: string
  boundCount: number
  disabled?: boolean
  add: (ids: string[]) => void
}) {
  const dialog = useRef<HTMLDialogElement>(null)
  const title = useId()
  const [selection, setSelection] = useState<string[] | null>(null)
  const buttonLabel = available.length ? '添加统一参数'
    : boundCount ? '已全部添加'
    : incompatible.length ? '无兼容参数' : '暂无可选参数'
  return <>
    <Button aria-label={label + ' 添加统一参数'} aria-haspopup="dialog" disabled={disabled || !available.length} onClick={() => {
      setSelection([])
      dialog.current?.showModal()
    }}>{buttonLabel}</Button>
    <dialog ref={dialog} className="dialog" aria-labelledby={title} onClose={() => setSelection(null)}>
      {selection && <>
        <DialogHeading id={title}>为 {targetLabel} 添加统一参数</DialogHeading>
        <p>可勾选多项，参数按勾选顺序追加。</p>
        <div className="choice-grid">
          {available.map(asset => <label key={asset.parameterId} className="check">
            <input type="checkbox" checked={selection.includes(asset.parameterId)} onChange={event => {
              const checked = event.target.checked
              setSelection(checked ? [...selection, asset.parameterId] : selection.filter(id => id !== asset.parameterId))
            }} /><span>{asset.name}（{asset.code}）</span>
          </label>)}
          {incompatible.map(asset => <label key={asset.parameterId} className="check">
            <input type="checkbox" disabled checked={false} readOnly />
            <span className="muted">{asset.name}（{asset.code}）（与字段类型不兼容）</span>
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

// One dataset card of 「统一参数」. Both interface and database datasets use the
// same target-first layout: add a controllable input or result-table field, then
// attach one or more unified parameters and optional dataset-level defaults.
function DatasetParameterCard({ dataset, config, base, tables, assets, readOnly, name, slot, addSlot, dropSlot,
  moveSlot, replaceTarget, attachFieldParameters, moveFieldTargets, removeFieldTargets, setInputParameters, setInputDefault }: {
  dataset: SceneDataset
  config: JsonObject
  base: string
  tables: SourceTable[]
  assets: ReturnType<typeof useLoad<ParameterAsset[]>>
  readOnly: boolean
  name: string
  slot: string[]
  addSlot: (key: string) => void
  dropSlot: (key: string) => void
  moveSlot: (from: string, to: string) => void
  replaceTarget: (parameterIndex: number, datasetId: string, position: number | undefined, value?: UnitParameterTarget) => void
  attachFieldParameters: (datasetId: string, fieldId: string, parameterIds: string[]) => void
  moveFieldTargets: (datasetId: string, previousFieldId: string, nextFieldId: string) => void
  removeFieldTargets: (datasetId: string, fieldId: string) => void
  setInputParameters: (datasetId: string, input: string, parameterIds: string[], previousInput?: string) => void
  setInputDefault: (datasetId: string, input: string, parameterId: string, value: string, bound: string[]) => void
}) {
  const selected = unitParameterBindings(config)
  const scope = objectValue(config.dataScope)
  const datasets = sceneDatasets(config, tables)
  const datasetId = parameterDatasetId(config, dataset.datasetId)
  const table = tables.find(item => item.tableId === dataset.tableId)
  const apiTable = isAPITable(table)
  // Each API input has one unified-parameter row on this card. That row can hold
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

  // Database datasets mirror API datasets: each result-table field has one row
  // that holds its bound unified parameters, matching rules, and dataset defaults.
  const allFields = table?.fields ?? []
  const dbTargets: BoundFieldItem[] = []
  if (!apiTable) {
    selected.forEach((parameter, parameterIndex) => {
      arrayValue<UnitParameterTarget>(parameter.bindings).forEach((target, targetPosition) => {
        if ((target.datasetId ?? '') === datasetId && !target.apiInput) {
          dbTargets.push({ parameter, parameterIndex, target, targetPosition })
        }
      })
    })
  }
  const usedFields = [...new Set(dbTargets.map(item => item.target.fieldId))]
  const availableFields = allFields.map(field => field.fieldId).filter(id => !usedFields.includes(id) && !slot.includes(id))
  const openFieldSlot = availableFields[0]
  const canAddField = !apiTable && !!openFieldSlot
  const fieldRows = !apiTable ? [...new Set([...usedFields, ...slot])] : []
  const legacyScope = !Array.isArray(config.datasets) || (dataset === datasets[0] && !!dataset.tableId &&
    dataset.tableId === scope.tableId)
  const legacyBindings = arrayValue<JsonObject>(config.parameterBindings)
  const hasValueMap = dbTargets.some(item => usesValueMap(item.target))
  // 用法说明收在标题旁的问号中，各数据集卡片只显示配置本身；没有可关联项时才在正文说明原因。
  const usage = apiTable
    ? offered.length ? '选择入参后可关联一个或多个统一参数。按数据源配置的格式发送，过滤值在前，统一参数按添加顺序接在后面。' : undefined
    : allFields.length ? '选择结果表字段后可关联一个或多个统一参数。调用方按参数编码传值，可按比较方式、值映射和数据集默认值筛选该数据集。' : undefined

  return <section className="editor-item" data-wide={hasValueMap || undefined}>
    <div className="inline-heading">
      <div className="control-row"><h3>{name}</h3><HelpTip text={usage} label={name + '参数说明'} />
        <Badge>{apiTable ? usedInputs.length + ' 个可控参数' : usedFields.length + ' 个可控字段'}</Badge>
      </div>
      {!readOnly && (apiTable
        ? canAddInput && <AddButton onClick={() => addSlot(openSlot!)}>添加可控参数</AddButton>
        : canAddField && <AddButton onClick={() => addSlot(openFieldSlot!)}>添加可控字段</AddButton>)}
    </div>
    {!usage && <Guidance>{apiTable ? '此数据源没有可关联的固定查询参数。如需对外传参，可在数据源中添加。' : '此结果表没有可关联的字段。'}</Guidance>}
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
            {!readOnly && <InputParameterPicker available={free} label={rowLabel} targetLabel={queryInputLabel(input)} boundCount={bound.length}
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
          <small>传值格式　{inputFormatHint(table?.queryInputFormats?.[input])}</small>
        </div>}
      </section>
    })}
    {!apiTable && !fieldRows.length && <Empty>此数据集尚未添加可控字段。</Empty>}
    {!apiTable && fieldRows.map((fieldId, row) => {
      const boundItems = dbTargets.filter(item => item.target.fieldId === fieldId)
      const rowLabel = name + ' 可控字段 ' + (row + 1)
      return <FieldParameterRow key={fieldId || '__empty_' + row} base={base} fieldId={fieldId} rowLabel={rowLabel}
        table={table} allFields={allFields} availableFields={availableFields} boundItems={boundItems}
        assets={assets.data ?? []} legacyScope={legacyScope} legacyBindings={legacyBindings} readOnly={readOnly}
        onChangeField={nextFieldId => {
          if (boundItems.length) moveFieldTargets(datasetId, fieldId, nextFieldId)
          if (slot.includes(fieldId)) moveSlot(fieldId, nextFieldId)
        }}
        onRemoveRow={() => {
          if (boundItems.length) removeFieldTargets(datasetId, fieldId)
          dropSlot(fieldId)
        }}
        onAttachParameters={ids => {
          attachFieldParameters(datasetId, fieldId, ids)
          dropSlot(fieldId)
        }}
        onUpdateTarget={(parameterIndex, targetPosition, value) => replaceTarget(parameterIndex, datasetId, targetPosition, value)}
        onRemoveTarget={(parameterIndex, targetPosition) => replaceTarget(parameterIndex, datasetId, targetPosition)} />
    })}
  </section>
}

function positionsFor(parameter: UnitParameterBinding, datasetId: string) {
  return arrayValue<UnitParameterTarget>(parameter.bindings)
    .map((target, position) => (target.datasetId ?? '') === datasetId ? position : -1).filter(position => position >= 0)
}
