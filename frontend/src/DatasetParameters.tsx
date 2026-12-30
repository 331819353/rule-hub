import { TriangleAlert } from 'lucide-react'
import { useId, useRef, useState } from 'react'
import { admin, arrayValue, type Field, type JsonObject, type SourceTable } from './api'
import { formatParameterValue, parameterBindingShape, parameterDatasetId, parameterTypeLabel, parameterTypes, rangeParameterTypes, unitParameterBindings, type ParameterAsset, type ParameterValuePair, type UnitParameterBinding, type UnitParameterTarget } from './parameterAssetConfig'
import { appendCondition, FieldSelect, operators, type ConditionParameters } from './RuleEditor'
import { withSceneDatasets, type SceneDataset } from './SceneFields'
import { Button, Empty, ErrorNotice, Guidance, Loading, RemoveButton, Select, TableScroll, TextInput, useLoad } from './ui'

const comparisons = { eq: '等于', neq: '不等于', gte: '大于等于', gt: '大于', lte: '小于等于', lt: '小于' }
const bindingComparisons: Record<string, string> = { ...comparisons, in: '在列表中', notIn: '不在列表中', between: '落在区间内' }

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

/** 一个数据集中由参数取值的过滤条件：parameterId 与 position 指向 unifiedParameterBindings 中的一个目标。 */
type ParameterCondition = { parameterId: string; position: number; target: UnitParameterTarget }

/** 列出数据集中由参数取值的字段条件。接口入参的绑定（apiInput）在入参过滤中显示，不在此列。 */
function parameterConditions(config: JsonObject, datasetId: string): ParameterCondition[] {
  const id = parameterDatasetId(config, datasetId)
  return unitParameterBindings(config).flatMap(({ parameterId, bindings }) => arrayValue<UnitParameterTarget>(bindings)
    .map((target, position) => ({ parameterId, position, target }))
    .filter(({ target }) => (target.datasetId ?? '') === id && !target.apiInput))
}

/** 为参数追加一个目标。参数已在单元中使用时并入原条目，同一参数只保留一个条目。 */
function withTarget(bindings: UnitParameterBinding[], parameterId: string, target: UnitParameterTarget): UnitParameterBinding[] {
  return bindings.some(item => item.parameterId === parameterId)
    ? bindings.map(item => item.parameterId === parameterId
      ? { ...item, bindings: [...arrayValue<UnitParameterTarget>(item.bindings), target], excludedDatasetIds: undefined } : item)
    : [...bindings, { parameterId, bindings: [target] }]
}

/** 改写或移除（next 为空）一个目标。参数的最后一个目标被移除时，条目一并移除。 */
function replaceTarget(bindings: UnitParameterBinding[], { parameterId, position }: ParameterCondition, next?: UnitParameterTarget): UnitParameterBinding[] {
  return bindings.flatMap(item => {
    if (item.parameterId !== parameterId) return [item]
    const targets = arrayValue<UnitParameterTarget>(item.bindings).flatMap((target, index) => index !== position ? [target] : next ? [next] : [])
    return targets.length ? [{ ...item, bindings: targets, excludedDatasetIds: undefined }] : []
  })
}

/** 新的字段条件目标：原比较方式适用于该参数时保留，否则取参数支持的第一种；取值由平台自动转换为字段类型。 */
function rawTarget(asset: ParameterAsset | undefined, fieldType: string, from: UnitParameterTarget): UnitParameterTarget {
  const allowed = asset ? bindingOperators(asset, fieldType) : [from.operator]
  return { datasetId: from.datasetId, fieldId: from.fieldId, operator: allowed.includes(from.operator) ? from.operator : allowed[0],
    valueSource: 'raw', transform: 'auto', default: from.default }
}

const sqlComparisons: Record<string, string> = { eq: '=', neq: '<>', gt: '>', gte: '>=', lt: '<', lte: '<=', in: 'IN', notIn: 'NOT IN', between: 'BETWEEN' }

/**
 * 让数据集的筛选条件可以选择参数作为取值。
 * 参数条件保存在单元的 unifiedParameterBindings 中（与已发布版本、分析主题使用同一份配置），
 * 固定值与字段条件保存在数据集的 filter 中；两者同时满足。编辑器据此把它们显示为同一组条件。
 * commit 一次写入两处，条件在两种取值方式之间切换时不会出现只改了一半的草稿。
 */
export function datasetConditionParameters({ base, config, dataset, table, assets, legacy, readOnly, commit }: {
  base: string; config: JsonObject; dataset: SceneDataset; table?: SourceTable; assets: ParameterAsset[]
  /** 旧单表的原参数仍在使用时，不能再选同名但类型不同的参数。 */
  legacy: boolean; readOnly: boolean
  commit: (filter: unknown, bindings: UnitParameterBinding[]) => void
}): ConditionParameters {
  const fields = table?.fields ?? []
  const bindings = unitParameterBindings(config)
  const conditions = parameterConditions(config, dataset.datasetId)
  const oldParameters = legacy ? arrayValue<JsonObject>(config.parameterBindings) : []
  const conflicts = (asset: ParameterAsset, shape = asset.shape) =>
    oldParameters.some(item => item.name === asset.code && (item.type !== asset.type || shape && shape !== 'scalar'))
  const find = (id: string) => assets.find(asset => asset.parameterId === id)
  /** 可用于某字段的参数：类型能转换，且该字段尚未使用；current 是当前条件已选的参数，始终保留。 */
  const available = (field?: Field, current?: string) => field ? assets.filter(asset => asset.parameterId === current ||
    supportsField(asset, field.type) && !conflicts(asset) &&
    !conditions.some(item => item.parameterId === asset.parameterId && item.target.fieldId === field.fieldId)) : []

  return {
    choices: field => available(field).map(asset => ({ value: asset.parameterId, label: `${asset.name}（${asset.code}）` })),
    add: (condition, parameterId, rest) => {
      const field = fields.find(item => item.fieldId === condition.fieldId)
      const target = rawTarget(find(parameterId), field?.type ?? '', {
        datasetId: parameterDatasetId(config, dataset.datasetId) || undefined,
        fieldId: String(condition.fieldId ?? ''), operator: String(condition.operator ?? ''), transform: 'auto',
      })
      commit(rest, withTarget(bindings, parameterId, target))
    },
    items: conditions.map(item => {
      const asset = find(item.parameterId)
      const field = fields.find(entry => entry.fieldId === item.target.fieldId)
      const update = (next?: UnitParameterTarget) => commit(dataset.filter, replaceTarget(bindings, item, next))
      return {
        key: item.parameterId + ':' + item.position,
        field, operator: sqlComparisons[item.target.operator] ?? '?', parameter: asset?.code,
        remove: () => update(),
        editor: <ParameterConditionLeaf base={base} table={table} fields={fields} field={field} asset={asset} target={item.target}
          parameterId={item.parameterId} choices={available(field, item.parameterId)} readOnly={readOnly}
          conflict={!!asset && conflicts(asset, parameterBindingShape(asset, bindings.find(entry => entry.parameterId === item.parameterId)?.bindings))}
          change={update}
          changeParameter={id => commit(dataset.filter, withTarget(replaceTarget(bindings, item), id,
            rawTarget(find(id), field?.type ?? '', { ...item.target, default: undefined })))}
          changeSource={source => {
            // 改回固定值、字段值或字段：条件移回筛选条件，字段与比较方式尽量保留。
            const operator = operators(field).includes(item.target.operator) && !(source === 'field' && ['in', 'notIn'].includes(item.target.operator))
              ? item.target.operator : 'eq'
            const condition = { fieldId: item.target.fieldId, operator, ...(source === 'field' ? { rightFieldId: '' } : { valueSource: source }) }
            commit(appendCondition(dataset.filter, condition), replaceTarget(bindings, item))
          }} />,
      }
    }),
  }
}

/** 取值来自参数的一条筛选条件。与其他条件使用同样的「字段、运算符、值来源、取值」排列，另有默认值与按值映射。 */
function ParameterConditionLeaf({ base, table, fields, field, asset, target, parameterId, choices, conflict, readOnly, change, changeParameter, changeSource }: {
  base: string; table?: SourceTable; fields: Field[]; field?: Field; asset?: ParameterAsset; target: UnitParameterTarget
  parameterId: string; choices: ParameterAsset[]; conflict: boolean; readOnly: boolean
  change: (target: UnitParameterTarget) => void; changeParameter: (id: string) => void; changeSource: (source: string) => void
}) {
  const dialog = useRef<HTMLDialogElement>(null)
  const dialogTitle = useId()
  const [pending, setPending] = useState<{ run: () => void }>()
  const shape = asset && parameterBindingShape(asset, [target])
  const allowed = asset ? bindingOperators(asset, field?.type ?? '') : []
  const canMap = !!asset && supportsValueMap(asset, field)
  const mapped = canMap && usesValueMap(target)
  const incompatible = !!asset && !!field && !supportsField(asset, field.type)
  const historical = !!asset && !!field && !incompatible && !mapped && target.transform !== 'auto'
  const incomplete = !!asset && !!field && !incompatible && !conflict && !targetConfigured(asset, target, field)

  /** 已填写按值映射时，更换字段、参数或取值方式会清掉映射，先请用户确认。 */
  function guarded(run: () => void) {
    if (!target.valueMap?.length) return run()
    setPending({ run })
    dialog.current?.showModal()
  }

  return <div className="fields condition-leaf" data-source="parameter">
    <div className="field-grid condition-controls">
      <FieldSelect label="筛选字段" value={target.fieldId} fields={asset ? fields.filter(item => supportsField(asset, item.type)) : fields} readOnly={readOnly}
        change={fieldId => { if (fieldId) guarded(() => change(rawTarget(asset, fields.find(item => item.fieldId === fieldId)?.type ?? '', { ...target, fieldId }))) }} />
      <Select label="运算符" value={target.operator} disabled={readOnly || !field || incompatible || allowed.length <= 1}
        onChange={event => change({ ...target, operator: event.target.value })}>
        {!allowed.includes(target.operator) && <option value={target.operator}>{bindingComparisons[target.operator] || '原比较方式不可用'}</option>}
        {allowed.map(operator => <option value={operator} key={operator}>{bindingComparisons[operator]}</option>)}
      </Select>
      <Select label="值来源" value="parameter" disabled={readOnly || !field}
        onChange={event => guarded(() => changeSource(event.target.value))}>
        <option value="fieldValue">字段值</option>
        <option value="fixedValue">固定值</option>
        <option value="field" disabled={!field || !fields.some(item => item.type === field.type && item.fieldId !== field.fieldId)}>字段</option>
        <option value="parameter">参数</option>
      </Select>
      <Select label="参数" value={parameterId} disabled={readOnly} title={asset?.description || undefined}
        onChange={event => guarded(() => changeParameter(event.target.value))}>
        {!asset && <option value={parameterId}>当前参数不可用</option>}
        {choices.map(item => <option key={item.parameterId} value={item.parameterId}>{item.name}（{item.code}）· {parameterTypeLabel(item)}</option>)}
      </Select>
    </div>
    <div className="field-grid condition-parameter-options">
      <TextInput label="未传值时使用" value={typeof target.default === 'string' ? target.default : formatParameterValue(target.default, shape)} readOnly={readOnly}
        placeholder={asset?.default != null ? '参数默认值：' + formatParameterValue(asset.default, asset.shape) : '不限制'}
        hint="调用方没有传入此参数时采用的取值。留空则用参数自身的默认值；两者都没有时，这条条件不生效。"
        onChange={event => change({ ...target, default: event.target.value.trim() ? event.target.value : undefined })} />
      {canMap && <Select label="取值方式" value={mapped ? 'valueMap' : 'raw'} disabled={readOnly}
        hint="按值映射：调用方传入的文字与字段中的取值不同时，逐个对应。"
        onChange={event => event.target.value === 'valueMap'
          ? change({ ...rawTarget(asset, field?.type ?? '', target), valueSource: 'valueMap', transform: 'identity', fallbackToRaw: true })
          : guarded(() => change(rawTarget(asset, field?.type ?? '', target)))}>
        <option value="raw">原值</option><option value="valueMap">按值映射</option>
      </Select>}
    </div>
    {!asset && <Guidance tone="warning">此参数已删除或无权使用，请改选其他参数。</Guidance>}
    {!field && <Guidance tone="warning">当前数据集没有字段 {target.fieldId}，请重新选择筛选字段。</Guidance>}
    {conflict && <Guidance tone="warning">此参数与本单元原有的同名参数类型不同，请改选其他参数。</Guidance>}
    {incompatible && <Guidance tone="warning">此参数的类型不能用于当前字段，请更换字段或参数。</Guidance>}
    {historical && <div className="control-row"><small className="muted">此条件仍使用旧的转换规则。</small>
      {!readOnly && <Button className="compact-button" onClick={() => change(rawTarget(asset, field.type, target))}>改为自动转换</Button>}</div>}
    {incomplete && !historical && <Guidance tone="warning">请重新选择这条条件的比较方式。</Guidance>}
    {(target.operator === 'in' || target.operator === 'notIn') && <small className="muted">调用方可传入多个值，用逗号分隔，例如 a,b,c。</small>}
    {mapped && table && field && <TextValueMap key={table.tableId + '/' + field.fieldId} base={base} tableId={table.tableId} field={field}
      pairs={target.valueMap ?? []} readOnly={readOnly} change={valueMap => change({ ...target, valueSource: 'valueMap', fallbackToRaw: true, valueMap })} />}
    {!readOnly && <dialog className="dialog" ref={dialog} aria-labelledby={dialogTitle} aria-describedby={dialogTitle + '-description'} onClose={() => setPending(undefined)}>
      <h2 id={dialogTitle} className="dialog-heading" data-danger><TriangleAlert size={21} aria-hidden />清除当前值映射？</h2>
      <p id={dialogTitle + '-description'}>此更改会移除这条条件已填写的值映射。</p>
      <div className="dialog-actions">
        <Button autoFocus onClick={() => dialog.current?.close()}>取消</Button>
        <Button className="button-danger" onClick={() => { pending?.run(); dialog.current?.close() }}>清除并继续</Button>
      </div>
    </dialog>}
  </div>
}

/** 接口数据集中一个入参使用的参数，依次为数据集上保存的与旧版单独绑定的。 */
export function inputParameterIds(config: JsonObject, dataset: SceneDataset, input: string): string[] {
  const id = parameterDatasetId(config, dataset.datasetId)
  const bound = unitParameterBindings(config).filter(item => arrayValue<UnitParameterTarget>(item.bindings)
    .some(target => (target.datasetId ?? '') === id && target.apiInput === input)).map(item => item.parameterId)
  return [...new Set([...dataset.apiInputParams?.find(item => item.input === input)?.parameterIds ?? [], ...bound])]
}

/** 接口数据集中由参数传值的入参，包括旧版单独绑定的入参。 */
export function parameterInputs(config: JsonObject, dataset: SceneDataset): string[] {
  const id = parameterDatasetId(config, dataset.datasetId)
  return [...new Set([...(dataset.apiInputParams ?? []).map(item => item.input),
    ...unitParameterBindings(config).flatMap(item => arrayValue<UnitParameterTarget>(item.bindings))
      .flatMap(target => (target.datasetId ?? '') === id && target.apiInput ? [target.apiInput] : [])])]
}

/**
 * 设置一个入参使用的参数与各自的默认值，返回新的单元配置。
 * datasets 是页面当前的数据集清单（含由旧单表转换的一项），patch 是同一数据集需要一并写入的其他改动。
 * 旧版单独绑定到该入参的条目同时移除，改由数据集统一保存；previousInput 用于更换入参时保留原位置。
 */
export function withInputParameters(config: JsonObject, datasets: SceneDataset[], dataset: SceneDataset, input: string, parameterIds: string[],
  defaults: Record<string, string>, previousInput: string, patch: Partial<SceneDataset>): JsonObject {
  const id = parameterDatasetId(config, dataset.datasetId)
  const params = [...(dataset.apiInputParams ?? [])]
  const index = params.findIndex(item => item.input === previousInput)
  if (index >= 0) params.splice(index, 1)
  if (parameterIds.length) {
    // 默认值随参数保留；参数移除后，它的默认值一并移除。
    const kept = Object.fromEntries(Object.entries(defaults).filter(([key, value]) => parameterIds.includes(key) && value.trim()))
    params.splice(index >= 0 ? index : params.length, 0, { input, parameterIds, ...(Object.keys(kept).length ? { defaults: kept } : {}) })
  }
  const bindings = unitParameterBindings(config).flatMap(item => {
    const targets = arrayValue<UnitParameterTarget>(item.bindings)
    const kept = targets.filter(target => !((target.datasetId ?? '') === id && target.apiInput === previousInput))
    return kept.length === targets.length ? [item] : kept.length ? [{ ...item, bindings: kept }] : []
  })
  return withSceneDatasets({ ...config, unifiedParameterBindings: bindings }, datasets.map(item =>
    item.datasetId === dataset.datasetId ? { ...item, ...patch, apiInputParams: params.length ? params : undefined } : item))
}
