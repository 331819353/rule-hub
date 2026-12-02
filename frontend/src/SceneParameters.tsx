import { useId, useRef, useState } from 'react'
import { queryInputLabel } from './FixedQueryInputs'
import { admin, arrayValue, objectValue, type Field, type JsonObject, type SourceTable } from './api'
import { parameterBindingShape, parameterDatasetId, parameterTypeLabel, parameterTypes, rangeParameterTypes, unitParameterBindings, type ParameterAsset, type ParameterValuePair, type UnitParameterBinding, type UnitParameterTarget } from './parameterAssetConfig'
import { sceneDatasetNames, sceneDatasets, type SceneEditProps } from './SceneFields'
import { AddButton, Badge, Button, Card, Empty, ErrorNotice, Guidance, Loading, RemoveButton, Select, TableScroll, useLoad } from './ui'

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
            return <div className="parameter-value-input" key={position}>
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

function ParameterTarget({ base, target, asset, table, availableInputs, readOnly, label, change, remove }: {
  base: string; target: UnitParameterTarget; asset: ParameterAsset; table?: SourceTable; readOnly: boolean; label: string
  availableInputs: string[]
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

  if (target.apiInput) return <section className="parameter-group parameter-target" role="group" aria-label={label}>
    <div className="inline-heading"><h5>{label}</h5>
      {!readOnly && <RemoveButton name={'移除' + label} onClick={remove} />}
    </div>
    <Select label="可控 API 入参" value={target.apiInput} disabled={readOnly}
      onChange={event => change({ ...target, apiInput: event.target.value })}>
      <option value={target.apiInput}>{queryInputLabel(target.apiInput)}{table?.queryInputs?.includes(target.apiInput) ? '' : '（已不可用）'}</option>
      {availableInputs.map(path => <option key={path} value={path}>{queryInputLabel(path)}</option>)}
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

export function SceneParameters({ base, config, change, readOnly, tables, assets, catalogHref }: SceneEditProps & {
  base: string; tables: SourceTable[]; assets: ReturnType<typeof useLoad<ParameterAsset[]>>; catalogHref: React.ReactNode
}) {
  const selected = unitParameterBindings(config)
  const datasets = sceneDatasets(config, tables)
  const names = sceneDatasetNames(datasets, tables)
  const scope = objectValue(config.dataScope)
  const options = (assets.data ?? []).filter(asset => !selected.some(item => asset.parameterId === item.parameterId))
  const update = (unifiedParameterBindings: UnitParameterBinding[]) => change({ ...config, unifiedParameterBindings })
  const updateParameter = (index: number, value: UnitParameterBinding) => update(selected.map((item, i) => i === index ? value : item))
  const datasetIds = new Set(datasets.map(item => parameterDatasetId(config, item.datasetId)))

  return <Card title="统一参数" actions={catalogHref}>
    <div className="fields">
      {assets.loading && <Loading label="正在读取参数资产" />}
      <ErrorNotice error={assets.error} retry={assets.reload} />
      {!readOnly && !!options.length && <Select label="添加统一参数" value="" disabled={!datasets.length} onChange={event => {
        if (event.target.value) update([...selected, { parameterId: event.target.value, bindings: [] }])
      }}>
        <option value="">选择参数</option>
        {options.map(item => <option value={item.parameterId} key={item.parameterId}>{item.name}（{item.code}）</option>)}
      </Select>}
      {!selected.length && <Empty>{!datasets.length ? '添加数据集后可配置统一参数。' : '为单元添加可参与主题检索的参数。'}</Empty>}
      {selected.map((parameter, index) => {
        const asset = assets.data?.find(item => item.parameterId === parameter.parameterId)
        const bindings = arrayValue<UnitParameterTarget>(parameter.bindings)
        const shape = asset && parameterBindingShape(asset, bindings)
        const missing = bindings.some(target => !datasetIds.has(target.datasetId ?? ''))
        const apply = (targets: UnitParameterTarget[]) => updateParameter(index, {
          ...parameter, bindings: targets, excludedDatasetIds: undefined,
        })
        const title = asset ? asset.name + '（' + asset.code + '）' : parameter.parameterId
        return <section key={parameter.parameterId} className="parameter-group" role="group" aria-label={title}>
          <div className="inline-heading"><div className="control-row"><h3>{title}</h3>
            {asset && <Badge>{parameterTypeLabel({ ...asset, shape })}</Badge>}
          </div>
            {!readOnly && <RemoveButton name={'移除参数 ' + (asset?.name ?? parameter.parameterId)}
              onClick={() => update(selected.filter((_, i) => i !== index))} />}
          </div>
          {!asset && assets.data && <p className="field-error">此参数资产不可用。</p>}
          {asset?.description && <p className="muted">{asset.description}</p>}
          {missing && <div className="control-row"><Guidance tone="warning">部分配置引用的数据集已移除。</Guidance>
            {!readOnly && <RemoveButton name="清理已移除数据集的参数配置" onClick={() => apply(
              bindings.filter(target => datasetIds.has(target.datasetId ?? '')),
            )} />}</div>}
          {asset && datasets.length > 0 && <div className="adaptive-grid parameter-dataset-grid">{datasets.map(dataset => {
            const datasetId = parameterDatasetId(config, dataset.datasetId)
            const table = tables.find(item => item.tableId === dataset.tableId)
            const targets = bindings.map((target, position) => ({ target, position })).filter(({ target }) => (target.datasetId ?? '') === datasetId)
            const assignedInputs = selected.flatMap(parameter => arrayValue<UnitParameterTarget>(parameter.bindings))
              .filter(target => (target.datasetId ?? '') === datasetId).map(target => target.apiInput)
            const availableInputs = (table?.queryInputs ?? []).filter(path => !assignedInputs.includes(path))
            const label = names.get(dataset.datasetId) || dataset.datasetId
            const legacyScope = !Array.isArray(config.datasets) || (dataset === datasets[0] && !!dataset.tableId &&
              dataset.tableId === scope.tableId)
            const conflict = legacyScope && targets.length > 0 && arrayValue<JsonObject>(config.parameterBindings)
              .some(item => item.name === asset.code && (item.type !== asset.type || shape && shape !== 'scalar'))
            const configured = !conflict && targets.length > 0 && targets.every(({ target }) =>
              target.apiInput ? table?.queryInputs?.includes(target.apiInput) : targetConfigured(asset, target, table?.fields?.find(item => item.fieldId === target.fieldId)))
            return <section className="editor-item" data-wide={targets.some(({ target }) => usesValueMap(target)) || undefined} key={dataset.datasetId}>
              <div className="inline-heading">
                <div className="control-row"><h4>{label}</h4>
                  <Badge tone={!targets.length ? 'neutral' : configured ? 'success' : 'warning'}>{!targets.length ? '不适用' : configured ? '已关联' : '待配置'}</Badge>
                </div>
                {!readOnly && !!table?.fields?.length && <AddButton
                  onClick={() => apply([...bindings, { datasetId: datasetId || undefined, fieldId: '', operator: bindingOperators(asset, '')[0], valueSource: 'raw', transform: 'auto' }])}>添加字段关联</AddButton>}
                {!readOnly && availableInputs.length > 0 && <AddButton onClick={() => apply([...bindings, {
                  datasetId: datasetId || undefined, apiInput: availableInputs[0], fieldId: '', operator: '', transform: '',
                }])}>关联 API 入参</AddButton>}
              </div>
              {conflict && <Guidance tone="warning">统一参数与此数据集的同名原参数类型或形态冲突。请选择其他统一参数。</Guidance>}
              {targets.map(({ target, position }, mappingIndex) => <ParameterTarget base={base} asset={asset} target={target} table={table} readOnly={readOnly}
                key={position} availableInputs={availableInputs} label={(target.apiInput ? 'API 入参关联 ' : '字段关联 ') + (mappingIndex + 1)}
                change={value => apply(bindings.map((item, i) => i === position ? value : item))}
                remove={() => apply(bindings.filter((_, i) => i !== position))} />)}
            </section>
          })}</div>}
        </section>
      })}
    </div>
  </Card>
}
