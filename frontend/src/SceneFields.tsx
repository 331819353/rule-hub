import { type ComponentProps, type ReactNode, useId, useMemo, useRef, useState } from 'react'
import { arrayValue, objectValue, textValue, type JsonObject, type SourceTable } from './api'
import { DesignMarkdown } from './DesignMarkdown'
import { unitParameterBindings } from './parameterAssetConfig'
import { ConditionEditor } from './RuleEditor'
import { boundDatasetIds, describeDatasetScope, type RuleDatasetScope } from './ruleDatasetScope'
import { rulesInPriorityOrder, withListPriority } from './rulePriority'
import { AddButton, Button, Card, Empty, ErrorNotice, Loading, OrderButtons, RemoveButton, Select, TextArea } from './ui'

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
    return [dataset.datasetId, dataset.name || label]
  }))
}

function filterFields(value: unknown): string[] {
  const condition = objectValue(value)
  return [textValue(condition.fieldId), textValue(condition.rightFieldId), ...arrayValue<JsonObject>(condition.all).flatMap(filterFields),
    ...arrayValue<JsonObject>(condition.any).flatMap(filterFields)].filter(Boolean)
}

type DatasetValueLoader = (tableId: string, fieldId: string, signal: AbortSignal) => Promise<unknown[]>

function DatasetCondition({ tableId, loadFieldValues, ...props }: Omit<ComponentProps<typeof ConditionEditor>, 'loadFieldValues'> & {
  tableId?: string
  loadFieldValues?: DatasetValueLoader
}) {
  const loader = useMemo(() => tableId && loadFieldValues
    ? (fieldId: string, signal: AbortSignal) => loadFieldValues(tableId, fieldId, signal)
    : undefined, [tableId, loadFieldValues])
  return <ConditionEditor {...props} loadFieldValues={loader} />
}

export function SceneDatasets({ config, change, readOnly, tableResult, loadFieldValues }: SceneEditProps & {
  tableResult: { data?: SourceTable[]; loading: boolean; error?: unknown; reload: () => void }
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
      {datasets.length === 0 ? !tableResult.loading && !tableResult.error && <Empty>暂无数据集。</Empty>
        : <div className="adaptive-grid scene-dataset-grid">{datasets.map((dataset, index) => {
        const table = tables.find(item => item.tableId === dataset.tableId && item.sourceId === dataset.sourceId)
        const available = new Set(table?.fields?.map(field => field.fieldId))
        const missing = table ? [...new Set(filterFields(dataset.filter))].filter(field => !available.has(field)) : []
        const legacy = index === 0 && !!legacyTable && dataset.tableId === legacyTable
        const filterContext = { value: dataset.filter, fields: table?.fields ?? [], bindings: legacy ? arrayValue<JsonObject>(config.parameterBindings) : [] }
        const name = '数据集 ' + (index + 1)
        const patch = (fields: Partial<SceneDataset>) => update(datasets.map((item, position) => position === index ? { ...item, ...fields } : item))
        return <section className="editor-item" data-wide={Boolean(dataset.filter) || undefined} key={dataset.datasetId}>
          <div className="inline-heading"><h3>{name}</h3>{!readOnly && <RemoveButton name={'移除' + name} onClick={() => update(datasets.filter((_, position) => position !== index))} />}</div>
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
          {(Boolean(dataset.filter) || !!table?.fields?.length) && <DatasetCondition tableId={table?.tableId} loadFieldValues={loadFieldValues}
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
  const update = (next: JsonObject[]) => {
    const updated = { ...config, [key]: withListPriority(next) }
    delete updated.ruleOptimization
    change(updated)
  }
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
