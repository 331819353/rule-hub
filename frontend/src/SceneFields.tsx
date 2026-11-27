import { Paperclip } from 'lucide-react'
import { type ComponentProps, useContext, useEffect, useId, useMemo, useRef, useState } from 'react'
import { arrayValue, objectValue, textValue, type JsonObject, type SourceTable } from './api'
import { ConditionEditor } from './RuleEditor'
import { AddButton, Button, Empty, ErrorNotice, FormValidityContext, RemoveButton, Select, TextArea } from './ui'

export type SceneEditProps = { config: JsonObject; change: (value: JsonObject) => void; readOnly: boolean }

const markdownMaxBytes = 256 * 1024

export function SceneAnalysis({ config, change, readOnly }: SceneEditProps) {
  const legacy = typeof config.analysisMarkdown !== 'string' && arrayValue<JsonObject>(config.analysisNotes).length > 0
  const markdown = legacy ? arrayValue<JsonObject>(config.analysisNotes).map(note => [
    textValue(note.title) ? '## ' + textValue(note.title) : '', textValue(note.description),
  ].filter(Boolean).join('\n\n')).join('\n\n') : textValue(config.analysisMarkdown)
  const oversized = new TextEncoder().encode(markdown).length > markdownMaxBytes
  const [problem, setProblem] = useState<unknown>()
  const [loading, setLoading] = useState(false)
  const fileInput = useRef<HTMLInputElement>(null)
  const fileRead = useRef(0)
  const current = useRef({ config, change, readOnly })
  current.current = { config, change, readOnly }
  const report = useContext(FormValidityContext)
  const id = useId()

  useEffect(() => {
    report(id, oversized || loading)
    return () => report(id, false)
  }, [id, report, oversized, loading])
  useEffect(() => () => { fileRead.current++ }, [])

  async function importMarkdown(file?: File) {
    const request = ++fileRead.current
    setProblem(undefined)
    setLoading(false)
    if (!file) return
    if (!/\.(md|markdown|txt)$/i.test(file.name)) {
      setProblem(new Error('请选择 .md、.markdown 或 .txt 文件。'))
      return
    }
    if (file.size > markdownMaxBytes) {
      setProblem(new Error('分析思路文件不能超过 256 KiB。'))
      return
    }
    setLoading(true)
    try {
      const content = new TextDecoder('utf-8', { fatal: true }).decode(await file.arrayBuffer())
      if (request === fileRead.current && !current.current.readOnly) {
        current.current.change({ ...current.current.config, analysisMarkdown: content })
      }
    } catch {
      if (request === fileRead.current) setProblem(new Error('无法读取文件，请使用 UTF-8 编码保存后重试。'))
    } finally {
      if (request === fileRead.current) setLoading(false)
    }
  }

  const hint = oversized ? '分析思路不能超过 256 KiB。' : legacy ? '原有分析说明已转换为可编辑的 Markdown。' : undefined

  return <div className="subsection">
    <div className="field">
      <div className="inline-heading">
        <label htmlFor={id}>分析思路（Markdown）</label>
        {!readOnly && <Button className="icon-button" aria-label="导入分析思路文件"
          title="导入 UTF-8 Markdown 或文本文件（最多 256 KiB）" disabled={loading} onClick={() => fileInput.current?.click()}>
          <Paperclip size={17} aria-hidden="true" />
        </Button>}
      </div>
      {!readOnly && <input ref={fileInput} type="file" hidden accept=".md,.markdown,.txt" onChange={event => {
        const file = event.currentTarget.files?.[0]
        event.currentTarget.value = ''
        void importMarkdown(file)
      }} />}
      <textarea id={id} rows={10} value={markdown} className="monospace" readOnly={readOnly || loading}
        aria-invalid={oversized} aria-describedby={hint ? id + '-hint' : undefined}
        onChange={event => { setProblem(undefined); change({ ...config, analysisMarkdown: event.target.value }) }} />
      {hint && <small id={id + '-hint'}>{hint}</small>}
    </div>
    <ErrorNotice error={problem} />
  </div>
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
  return [{ datasetId: 'legacy_primary', name: table?.name || '原有数据集', sourceId: table?.sourceId || '', tableId, filter: scope.fixedFilter }]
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

export function SceneDatasets({ config, change, readOnly, tables, loadFieldValues }: SceneEditProps & {
  tables: SourceTable[]
  loadFieldValues?: DatasetValueLoader
}) {
  const datasets = sceneDatasets(config, tables)
  const sourceOptions = [...new Map(tables.map(table => [table.sourceId, table.sourceName || table.sourceId]))]
  const legacyTable = textValue(objectValue(config.dataScope).tableId)
  const update = (next: SceneDataset[]) => change({ ...config, datasets: next })

  return <div className="fields">
    {!readOnly && <div className="actions"><AddButton onClick={() => update([...datasets, {
      datasetId: 'ds_' + crypto.randomUUID().slice(0, 12), sourceId: '', tableId: '',
    }])}>添加数据集</AddButton></div>}
    {!datasets.length && <Empty>添加数据集后可选择数据源和结果表。</Empty>}
    {datasets.map((dataset, index) => {
      const table = tables.find(item => item.tableId === dataset.tableId && item.sourceId === dataset.sourceId)
      const available = new Set(table?.fields?.map(field => field.fieldId))
      const missing = table ? [...new Set(filterFields(dataset.filter))].filter(field => !available.has(field)) : []
      const legacy = index === 0 && !!legacyTable && dataset.tableId === legacyTable
      const filterContext = { value: dataset.filter, fields: table?.fields ?? [], bindings: legacy ? arrayValue<JsonObject>(config.parameterBindings) : [] }
      const name = '数据集 ' + (index + 1)
      const patch = (fields: Partial<SceneDataset>) => update(datasets.map((item, position) => position === index ? { ...item, ...fields } : item))
      return <section className="editor-item" key={dataset.datasetId}>
        <div className="inline-heading"><h3>{name}</h3>{!readOnly && <RemoveButton name={'移除' + name} onClick={() => update(datasets.filter((_, position) => position !== index))} />}</div>
        <div className="field-grid">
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
          {...filterContext} allowParameter={legacy} readOnly={readOnly} change={filter => patch({ filter })} />}
      </section>
    })}
  </div>
}

function defaultRuleName(instruction: string, label: string) {
  const title = instruction.trim().replace(/\s+/g, ' ')
  const characters = Array.from(title)
  return characters.length > 40 ? characters.slice(0, 40).join('') + '…' : title || label
}

export function SceneAgentRules({ config, change, readOnly, style, savedConfig }: SceneEditProps & {
  style: boolean
  savedConfig?: JsonObject
}) {
  const key = style ? 'agentStyleRules' : 'agentLogicRules'
  const label = style ? '样式规则' : '逻辑规则'
  const rules = arrayValue<JsonObject>(config[key])
  const savedIDs = new Set(arrayValue<JsonObject>(savedConfig?.[key]).map(rule => rule.ruleId))
  const update = (next: JsonObject[]) => change({ ...config, [key]: next })
  return <div className="fields">
    {!readOnly && <div className="actions"><AddButton onClick={() => update([...rules, {
      ruleId: (style ? 'style_' : 'logic_') + crypto.randomUUID().slice(0, 12),
      name: label, type: 'other', weight: 50, enabled: true, instruction: '',
    }])}>添加{label}</AddButton></div>}
    {!rules.length && <Empty>还没有{label}。</Empty>}
    {rules.map((rule, index) => {
      const rowLabel = label + ' ' + (index + 1)
      const instruction = textValue(rule.instruction)
      return <section className={readOnly ? 'editor-item' : 'editor-item scene-rule-paragraph'} key={textValue(rule.ruleId) || index}>
        <TextArea label={rowLabel} value={instruction} rows={4} required readOnly={readOnly} onChange={event => {
          const value = event.target.value
          const name = !savedIDs.has(rule.ruleId) && (!rule.name || rule.name === defaultRuleName(instruction, label))
            ? defaultRuleName(value, label) : rule.name
          update(rules.map((item, position) => position === index ? { ...item, name, instruction: value } : item))
        }} />
        {!readOnly && <RemoveButton name={'移除' + rowLabel} onClick={() => update(rules.filter((_, position) => position !== index))} />}
      </section>
    })}
  </div>
}
