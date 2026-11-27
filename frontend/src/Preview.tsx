import { Eye, RefreshCw } from 'lucide-react'
import { useEffect, useState } from 'react'
import { APIError, admin, arrayValue, formatTime, objectValue, textValue, type JsonObject, type Version } from './api'
import { published } from './ConfigFields'
import { sceneDatasets } from './SceneFields'
import { sampleParameterLabels, sampleParams } from './templates'
import { Badge, Button, Card, Empty, ErrorNotice, Loading, Select, TableScroll, TextInput, useLoad } from './ui'

export type PreviewColumn = { fieldId?: string; field: string; label?: string; type?: string }
type Highlight = { highlight?: 'info' | 'warning' | 'critical' }
export type PreviewRow = { data: JsonObject; style?: { row?: Highlight; cells?: Record<string, Highlight> }; hits?: { name: string; ruleId: string; kind: string }[] }
export type PreviewSection = {
  sectionCode?: string
  title?: string
  sceneCode?: string
  sceneVersion?: number
  columns: PreviewColumn[]
  rows: PreviewRow[]
  sampleLimit?: number
  scanLimited?: boolean
  truncated?: boolean
  nextCursor?: string | null
}
type PreviewResult = PreviewSection & {
  source?: { version?: number; draftRevision?: number; unsaved?: boolean }
  queriedAt?: string
  appliedParams?: JsonObject
  sections?: PreviewSection[]
}

type ParamsProps = {
  declarations: JsonObject[]
  values: Record<string, string>
  setValues: (values: Record<string, string>) => void
}

export function ParameterInputs({ declarations, values, setValues }: ParamsProps) {
  const sample = declarations.length === 3 && declarations.every(item => textValue(item.name) in sampleParams)
  return <>
    <div className="parameter-grid">
      {declarations.map(parameter => {
        const name = textValue(parameter.name)
        const type = textValue(parameter.type)
        const label = sampleParameterLabels[name] || name
        const options = Array.isArray(parameter.enum) ? parameter.enum : type === 'boolean' ? [true, false] : []
        const required = parameter.required === true
        const value = values[name] ?? textValue(parameter.default)
        const onChange = (event: React.ChangeEvent<HTMLInputElement | HTMLSelectElement>) => setValues({ ...values, [name]: event.target.value })
        if (options.length) return <Select label={label} key={name} value={value} required={required} onChange={onChange}>
          <option value="">选择{label}</option>
          {options.map(option => <option value={textValue(option)} key={textValue(option)}>{textValue(option)}</option>)}
        </Select>
        return <TextInput label={label} key={name} type={type === 'date' ? 'date' : type === 'integer' ? 'number' : 'text'} value={value} required={required}
          onChange={onChange} placeholder={type === 'timestamp' ? 'RFC 3339' : undefined} />
      })}
    </div>
    {sample && <Button className="compact-button" onClick={() => setValues({ ...values, ...sampleParams })}>填入工单样例参数</Button>}
  </>
}

export function makeParams(declarations: JsonObject[], values: Record<string, string>, constraints: JsonObject[] = []) {
  const result: JsonObject = {}
  for (const parameter of declarations) {
    const name = textValue(parameter.name)
    if (!name) continue
    const label = sampleParameterLabels[name] || name
    const raw = values[name] ?? textValue(parameter.default)
    if (!raw) {
      if (parameter.required === true) return { error: '请填写' + label + '。' }
      continue
    }
    const type = textValue(parameter.type)
    if (type === 'integer') {
      const number = Number(raw)
      if (!/^-?\d+$/.test(raw) || !Number.isSafeInteger(number)) return { error: label + '须为安全整数。' }
      result[name] = number
    } else if (type === 'boolean') {
      result[name] = raw === 'true'
    } else {
      result[name] = raw
    }
  }
  for (const constraint of constraints) {
    const left = textValue(constraint.left)
    const right = textValue(constraint.right)
    const a = result[left]
    const b = result[right]
    if (constraint.operator === 'lt' && a !== undefined && b !== undefined && textValue(a) >= textValue(b)
      && declarations.find(item => item.name === left)?.type === 'date') {
      return { error: (sampleParameterLabels[left] || left) + '须早于' + (sampleParameterLabels[right] || right) + '。' }
    }
  }
  return { params: result }
}

const highlightLabels: Record<string, string> = { info: '提示', warning: '警示', critical: '严重' }

export function ResultsTable({ section, label }: { section: PreviewSection; label: string }) {
  const rows = section.rows ?? []
  const columns = section.columns ?? []
  const hasHits = rows.some(row => row.hits?.length)
  if (rows.length === 0) return <Empty>当前参数下没有匹配数据。</Empty>
  return <TableScroll label={label}><table>
    <thead><tr>{columns.map(column => <th scope="col" key={column.field}>{column.label || column.field}</th>)}
      {hasHits && <th scope="col">命中规则</th>}
    </tr></thead>
    <tbody>{rows.map((row, index) => <tr key={index} className={row.style?.row?.highlight ? 'highlight-' + row.style.row.highlight : undefined}>
      {columns.map((column, cellIndex) => {
        const color = row.style?.cells?.[column.field]?.highlight || (cellIndex === 0 ? row.style?.row?.highlight : undefined)
        return <td key={column.field} className={color ? 'highlight-' + color : undefined}>
          {row.data[column.field] == null ? '—' : textValue(row.data[column.field])}
          {color && <span className={'highlight-label tone-' + color}>{highlightLabels[color]}</span>}
        </td>
      })}
      {hasHits && <td>{row.hits?.length ? <details><summary>{row.hits.length} 条命中</summary><ul className="hit-list">
        {row.hits.map(hit => <li key={hit.ruleId}>{hit.name || hit.ruleId}<span>{hit.kind === 'logic' ? '逻辑' : '样式'}</span></li>)}
      </ul></details> : '—'}</td>}
    </tr>)}</tbody>
  </table></TableScroll>
}

export type PreviewSettings = {
  values: Record<string, string>
  section: string
  datasetId?: string
  limit: number
}

type PreviewProps = {
  type: 'scenes' | 'topics'
  base: string
  path: string
  csrf: string
  active: boolean
  config: JsonObject
  draftRevision?: number
  dirty: boolean
  formInvalid: boolean
  versions?: Version[]
  settings: PreviewSettings
  setSettings: (settings: PreviewSettings) => void
}

function describeSource(source: PreviewResult['source']) {
  if (source?.version) return '发布版本 v' + source.version
  if (source?.unsaved && source.draftRevision) return '基于草稿修订 ' + source.draftRevision + ' 的当前表单'
  if (source?.unsaved) return '未保存表单'
  return source?.draftRevision ? '已保存草稿 · 修订 ' + source.draftRevision : '当前配置'
}

export function Preview({ type, base, path, csrf, active, config, draftRevision, dirty, formInvalid, versions, settings, setSettings }: PreviewProps) {
  const { values, section, datasetId, limit } = settings
  const [version, setVersion] = useState('')
  const [refresh, setRefresh] = useState(0)
  const [result, setResult] = useState<{ data: PreviewResult; key: string }>()
  const [running, setRunning] = useState(false)
  const [problem, setProblem] = useState<unknown>()
  const selectedConfig = version ? versions?.find(item => item.version === Number(version))?.config : config
  const isTopic = type === 'topics'
  const dependencies = useLoad(signal => isTopic ? published(base, 'scenes', signal) : Promise.resolve([]), base + '/preview/' + type)
  const sections = arrayValue<JsonObject>(selectedConfig?.sections)
  const datasets = isTopic ? [] : sceneDatasets(selectedConfig)
  const dataset = datasets.find(item => item.datasetId === datasetId) ?? datasets.find(item => item.tableId) ?? datasets[0]
  const explicitDatasets = Array.isArray(selectedConfig?.datasets)
  const legacyRuntime = !explicitDatasets || (dataset === datasets[0] && !!dataset?.tableId && dataset.tableId === objectValue(selectedConfig?.dataScope).tableId)
  const childConfigs = isTopic ? sections.map(binding => dependencies.data?.find(item => item.code === binding.sceneCode && item.version === binding.sceneVersion)?.config) : []
  const declarations = isTopic
    ? [...new Map(childConfigs.flatMap(child => arrayValue<JsonObject>(child?.parameterBindings)).map(item => [textValue(item.name), item])).values()]
    : legacyRuntime ? arrayValue<JsonObject>(selectedConfig?.parameterBindings) : []
  const constraints = isTopic ? childConfigs.flatMap(child => arrayValue<JsonObject>(child?.parameterConstraints))
    : legacyRuntime ? arrayValue<JsonObject>(selectedConfig?.parameterConstraints) : []
  const params = makeParams(declarations, values, constraints)
  const currentSection = sections.some(item => item.sectionCode === section) ? section : ''
  const scope = isTopic ? currentSection ? { sectionCode: currentSection } : {} : explicitDatasets && dataset ? { datasetId: dataset.datasetId } : {}
  const ready = Boolean(selectedConfig) && !params.error && (version || !formInvalid)
    && (isTopic ? sections.length > 0 && !dependencies.loading && !dependencies.error : !!dataset?.tableId)
    && Number.isInteger(limit) && limit >= 1 && limit <= 100
  const body = version ? { version: Number(version), params: params.params, limit, ...scope }
    : { ...(draftRevision ? { draftRevision } : {}), ...(!draftRevision || dirty ? { config } : {}), params: params.params, limit, ...scope }
  const serialized = JSON.stringify(body)

  useEffect(() => {
    if (!active || !ready) {
      setRunning(false)
      setProblem(undefined)
      return
    }
    const controller = new AbortController()
    setProblem(undefined)
    setRunning(true)
    const timer = window.setTimeout(async () => {
      try {
        const data = await admin<PreviewResult>(path + '/preview', { method: 'POST', csrf, body: JSON.parse(serialized), signal: controller.signal })
        if (!controller.signal.aborted) setResult({ data, key: serialized })
      } catch (error) {
        if (!controller.signal.aborted) {
          if (error instanceof APIError && [401, 403, 404].includes(error.status)) setResult(undefined)
          setProblem(error)
        }
      } finally {
        if (!controller.signal.aborted) setRunning(false)
      }
    }, 300)
    return () => {
      window.clearTimeout(timer)
      controller.abort()
    }
  }, [active, ready, serialized, path, csrf, refresh])

  const shown = result?.data
  const output = shown ? shown.sections ?? [shown] : []
  const previous = !!shown && (result?.key !== serialized || !!problem || !ready)

  return <Card title="应用效果" className={isTopic ? 'primary-span' : 'full-span'} actions={
    <Button primary disabled={!ready} onClick={() => setRefresh(value => value + 1)}><RefreshCw size={16} />刷新预览</Button>
  }>
    <div className="fields">
      <div className="parameter-grid">
        <Select label="配置来源" value={version} onChange={event => setVersion(event.target.value)}>
          <option value="">当前表单</option>
          {versions?.filter(item => item.status !== 'retired' && item.config).map(item => <option key={item.version} value={item.version}>发布版本 v{item.version}</option>)}
        </Select>
        <TextInput label="每章样本上限" type="number" min={1} max={100} value={Number.isNaN(limit) ? '' : limit} onChange={event => setSettings({ ...settings, limit: event.target.valueAsNumber })} />
        {isTopic && <Select label="预览章节" value={currentSection} onChange={event => setSettings({ ...settings, section: event.target.value })}>
          <option value="">全部章节</option>{sections.map(item => <option key={textValue(item.sectionCode)} value={textValue(item.sectionCode)}>{textValue(item.title) || textValue(item.sectionCode)}</option>)}
        </Select>}
        {!isTopic && explicitDatasets && datasets.length > 0 && <Select label="预览数据集" value={dataset?.datasetId ?? ''}
          onChange={event => setSettings({ ...settings, datasetId: event.target.value })}>
          {datasets.map((item, index) => <option key={item.datasetId} value={item.datasetId} disabled={!item.tableId}>{'数据集 ' + (index + 1)}</option>)}
        </Select>}
      </div>
      <ParameterInputs declarations={declarations} values={values} setValues={next => setSettings({ ...settings, values: next })} />
      {formInvalid && !version && <p className="field-error">修正当前表单中标记的问题后可预览。</p>}
      {params.error && <p className="field-error" role="status">{params.error}</p>}
    </div>
    {running && <Loading label="正在刷新预览" />}
    <ErrorNotice error={problem} retry={ready ? () => setRefresh(value => value + 1) : undefined} />
    <ErrorNotice error={dependencies.error} retry={dependencies.reload} />
    {shown ? <div className="preview-results">
      <div className="preview-summary">
        <Badge tone={previous ? 'warning' : 'primary'}>{previous ? '上次成功结果' : describeSource(shown.source)}</Badge>
        <span>{formatTime(shown.queriedAt)}</span>
        {shown.appliedParams && <span>{Object.entries(shown.appliedParams).map(([key, value]) => (sampleParameterLabels[key] || key) + ' ' + textValue(value)).join(' · ')}</span>}
      </div>
      {output.map(chunk => <div className="preview-section" key={chunk.sectionCode ?? 'scene'}>
        {(chunk.title || chunk.sectionCode) && <div className="inline-heading"><h3>{chunk.title || chunk.sectionCode}</h3><Badge>{chunk.sceneCode} · v{chunk.sceneVersion}</Badge></div>}
        <div className="preview-summary">
          <span>{chunk.rows?.length ?? 0} 行</span>
          {chunk.sampleLimit && <span>样本上限 {chunk.sampleLimit}</span>}
          {chunk.scanLimited && <Badge tone="warning">达到扫描上限</Badge>}
          {chunk.truncated && <Badge tone="warning">还有候选数据</Badge>}
        </div>
        <ResultsTable section={chunk} label={chunk.title || '应用效果表格'} />
      </div>)}
    </div> : !running && !problem && <Empty><Eye size={20} aria-hidden="true" /> {ready ? '准备读取结果。' : isTopic ? '编排章节并填写参数后显示结果。' : '选定包含结果表的数据集后显示结果。'}</Empty>}
  </Card>
}
