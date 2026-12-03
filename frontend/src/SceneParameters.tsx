import { useId, useRef, useState } from 'react'
import { queryInputLabel } from './FixedQueryInputs'
import { admin, arrayValue, isAPITable, objectValue, type Field, type JsonObject, type SourceTable } from './api'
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

function ParameterTarget({ base, target, asset, table, availableInputs, takenInputs, readOnly, label, change, remove }: {
  base: string; target: UnitParameterTarget; asset: ParameterAsset; table?: SourceTable; readOnly: boolean; label: string
  availableInputs: string[]; takenInputs?: string[]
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
export function SceneParameters({ base, config, change, readOnly, tables, assets, catalogHref }: SceneEditProps & {
  base: string; tables: SourceTable[]; assets: ReturnType<typeof useLoad<ParameterAsset[]>>; catalogHref: React.ReactNode
}) {
  const selected = unitParameterBindings(config)
  const datasets = sceneDatasets(config, tables)
  const names = sceneDatasetNames(datasets, tables)
  const scope = objectValue(config.dataScope)
  const update = (unifiedParameterBindings: UnitParameterBinding[]) => change({ ...config, unifiedParameterBindings })
  const datasetIds = new Set(datasets.map(item => parameterDatasetId(config, item.datasetId)))
  const orphaned = selected.filter(parameter => !arrayValue<UnitParameterTarget>(parameter.bindings)
    .length && !datasets.some(dataset => bindingFor(parameter, parameterDatasetId(config, dataset.datasetId))))

  // Targets are addressed by dataset, so the same parameter entry is edited from
  // whichever card currently shows one of its links.
  function replaceTarget(parameterIndex: number, datasetId: string, position: number | undefined, value?: UnitParameterTarget) {
    const parameter = selected[parameterIndex]
    const targets = arrayValue<UnitParameterTarget>(parameter.bindings)
    const bindings = position === undefined
      ? [...targets, value as UnitParameterTarget]
      : value
        ? targets.map((target, index) => index === position ? value : target)
        : targets.filter((_, index) => index !== position)
    // A parameter with no link left is no longer part of the unit, matching the
    // server's rule that every entry must describe at least one link.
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
    const blank: UnitParameterTarget = isAPITable(table) && table?.queryInputs?.length
      ? { datasetId: datasetId || undefined, apiInput: table.queryInputs.find(path => !inputTaken(datasetId, path)) ?? table.queryInputs[0],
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

  function inputTaken(datasetId: string, path: string) {
    return selected.some(parameter => arrayValue<UnitParameterTarget>(parameter.bindings)
      .some(target => (target.datasetId ?? '') === datasetId && target.apiInput === path))
  }

  return <Card title="统一参数" actions={catalogHref}>
    <div className="fields">
      {assets.loading && <Loading label="正在读取参数资产" />}
      <ErrorNotice error={assets.error} retry={assets.reload} />
      {!!orphaned.length && <div className="control-row"><Guidance tone="warning">部分统一参数尚未关联任何数据集。</Guidance>
        {!readOnly && <RemoveButton name="清理未关联数据集的统一参数" onClick={() => update(selected.filter(parameter => !orphaned.includes(parameter)))} />}</div>}
      {!datasets.length && !tables.length && !assets.loading && <Empty>添加数据集后可配置统一参数。</Empty>}
      {datasets.length > 0 && <p className="muted">为数据集关联统一参数，用于对外传参：调用方按参数编码传值，单元再把它送到该数据集的字段或 API 入参。数据行的过滤请在「数据范围」中配置。</p>}
      <div className="adaptive-grid scene-dataset-grid">{datasets.map((dataset, datasetIndex) => {
        const datasetId = parameterDatasetId(config, dataset.datasetId)
        const table = tables.find(item => item.tableId === dataset.tableId)
        const apiTable = isAPITable(table)
        const name = names.get(dataset.datasetId) || '数据集 ' + (datasetIndex + 1)
        const options = (assets.data ?? []).filter(asset => !bindingFor(selected.find(item => item.parameterId === asset.parameterId), datasetId))
        // A controllable input reaches the upstream once, so it belongs to a single
        // unified parameter; the remaining ones stay free for a one-to-many binding.
        const usedInputs = selected.flatMap(parameter => arrayValue<UnitParameterTarget>(parameter.bindings))
          .filter(target => (target.datasetId ?? '') === datasetId).map(target => target.apiInput)
        const availableInputs = (table?.queryInputs ?? []).filter(path => !usedInputs.includes(path))
        const entries = selected.map((parameter, index) => ({ parameter, index,
          positions: positionsFor(parameter, datasetId) })).filter(({ positions }) => positions.length > 0)
        return <section className="editor-item" data-wide={entries.some(entry => usesValueMap(entryTarget(entry))) || undefined} key={dataset.datasetId}>
          <div className="inline-heading">
            <div className="control-row"><h3>{name}</h3>
              <Badge tone={!entries.length ? 'neutral' : 'success'}>{entries.length ? entries.length + ' 个参数' : '未配置'}</Badge>
            </div>
            {!readOnly && !!options.length && <Select label={name + ' 添加统一参数'} value="" onChange={event => {
              if (event.target.value) addParameter(datasetId, event.target.value)
            }}>
              <option value="">添加统一参数</option>
              {options.map(asset => <option value={asset.parameterId} key={asset.parameterId}>{asset.name}（{asset.code}）</option>)}
            </Select>}
          </div>
          {apiTable && <Guidance>{table?.queryInputs?.length
            ? '此数据集使用接口数据源：把统一参数绑定到数据源提供的可控参数。一个统一参数可同时绑定多个可控参数，同一可控参数只能绑定一个统一参数。'
            : '此数据集使用接口数据源，但数据源未提供可绑定的可控参数。'}</Guidance>}
          {!entries.length && <Empty>此数据集尚未配置统一参数。</Empty>}
          {entries.map(({ parameter, index, positions }) => {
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
              ? !!table?.queryInputs?.includes(targets[position].apiInput)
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
                  {!!availableInputs.length && <AddButton onClick={() => addTarget(index, datasetId, availableInputs[0])}>绑定可控参数</AddButton>}
                  <RemoveButton name={'从此数据集移除参数 ' + title} onClick={() => [...positions].reverse()
                    .forEach(position => replaceTarget(index, datasetId, position))} />
                </div>}
              </div>
              {!asset && assets.data && <p className="field-error">此参数资产不可用。</p>}
              {asset?.description && <p className="muted">{asset.description}</p>}
              {conflict && <Guidance tone="warning">统一参数与此数据集的同名原参数类型或形态冲突。请选择其他统一参数。</Guidance>}
              {fieldTargets && <Guidance tone="warning">此数据集不支持字段关联，请移除下方的字段关联。</Guidance>}
              {asset && positions.map(position => <ParameterTarget base={base} asset={asset} target={targets[position]} table={table}
                readOnly={readOnly} key={position} availableInputs={availableInputs}
                takenInputs={usedInputs.filter((path): path is string => !!path && !positions.some(item => targets[item].apiInput === path))}
                label={(targets[position].apiInput ? 'API 入参关联 ' : '字段关联 ') +
                  (positions.filter(item => !!targets[item].apiInput === !!targets[position].apiInput && item <= position).length)}
                change={value => replaceTarget(index, datasetId, position, value)}
                remove={() => replaceTarget(index, datasetId, position)} />)}
            </section>
          })}
        </section>
      })}</div>
    </div>
  </Card>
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
