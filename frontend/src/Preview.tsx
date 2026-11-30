import { Eye, RefreshCw } from 'lucide-react'
import { useEffect, useState, type PropsWithChildren } from 'react'
import { APIError, admin, arrayValue, formatTime, objectValue, textValue, type JsonObject, type Version } from './api'
import { sceneDatasets } from './SceneFields'
import { isParameterDate, isParameterDecimal, parameterDatasetId, parameterDeclaration, parseParameterInteger, unitParameterBindings, type ParameterAsset } from './parameterAssetConfig'
import { sampleParameterLabels, sampleParams } from './templates'
import { Badge, Button, Card, Empty, ErrorNotice, Guidance, Loading, Select, TableScroll, TextInput, type useLoad } from './ui'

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

function parameterLabel(parameter: JsonObject) {
  const name = textValue(parameter.name)
  return textValue(parameter.label) || (Object.hasOwn(sampleParameterLabels, name) ? sampleParameterLabels[name] : name)
}

export function ParameterInputs({ declarations, values, setValues, children }: PropsWithChildren<ParamsProps>) {
  const sample = declarations.length === 3 && declarations.every(item => Object.hasOwn(sampleParams, textValue(item.name)))
  return <>
    {(children || declarations.length > 0) && <div className="parameter-grid">
      {children}
      {declarations.map(parameter => {
        const name = textValue(parameter.name)
        const type = textValue(parameter.type)
        const label = parameterLabel(parameter)
        const shape = textValue(parameter.shape)
        const shaped = shape === 'list' || shape === 'range'
        const dateFormat = type === 'date' ? textValue(parameter.inputFormat) : ''
        const options = Array.isArray(parameter.enum) ? parameter.enum : type === 'boolean' ? [true, false] : []
        const required = parameter.required === true
        const value = Object.hasOwn(values, name) ? values[name] : textValue(parameter.default)
        const onChange = (event: React.ChangeEvent<HTMLInputElement | HTMLSelectElement>) => setValues({ ...values, [name]: event.target.value })
        if (!shaped && options.length) return <Select label={label} key={name} value={value} required={required} onChange={onChange}>
          <option value="">选择{label}</option>
          {options.map(option => <option value={textValue(option)} key={textValue(option)}>{textValue(option)}</option>)}
        </Select>
        const format = dateFormat || (type === 'timestamp' ? textValue(parameter.inputFormat) || 'RFC3339' : '')
        const placeholder = shape === 'list' ? '逗号分隔或 JSON 数组' : shape === 'range' ? '下界,上界 或 JSON 对象'
          : format === 'RFC3339' ? 'YYYY-MM-DD HH:mm:ss' : format
        return <TextInput label={label} key={name} type={!shaped && type === 'date' && !dateFormat ? 'date' : 'text'} value={value} required={required}
          inputMode={shaped ? undefined : type === 'integer' || dateFormat === 'YYYYMMDD' || format.startsWith('epoch') ? 'numeric' : type === 'decimal' ? 'decimal' : undefined}
          onChange={onChange} hint={[format === 'RFC3339' ? '无偏移时按北京时间' : shaped && format, textValue(parameter.description)].filter(Boolean).join(' · ') || undefined} placeholder={placeholder || undefined} />
      })}
    </div>}
    {sample && <div className="control-row"><Button onClick={() => setValues({ ...values, ...sampleParams })}>填入工单样例参数</Button></div>}
  </>
}

function parseShapedParameter(raw: string, shape: string, type: string): unknown {
  const text = raw.trim()
  if (shape === 'list' && !text.startsWith('[')) return raw
  if (shape === 'range' && !text.startsWith('{')) {
    const bounds = text.split(',').map(value => value.trim())
    if (bounds.length !== 2 || !bounds.some(Boolean)) throw new Error('请用逗号分隔上下界，可留空其中一端。')
    return { min: bounds[0] || undefined, max: bounds[1] || undefined }
  }
  return JSON.parse(text, (_key, value: unknown, context?: { source?: string }) => {
    if (typeof value !== 'number' || !['integer', 'decimal', 'timestamp'].includes(type)) return value
    if (context?.source) return context.source
    if (Number.isSafeInteger(value)) return String(value)
    throw new Error('请将精确数值写成 JSON 字符串。')
  })
}

export function makeParams(declarations: JsonObject[], values: Record<string, string>, constraints: JsonObject[] = []) {
  const result: JsonObject = {}
  for (const parameter of declarations) {
    const name = textValue(parameter.name)
    if (!name) continue
    const label = parameterLabel(parameter)
    const raw = Object.hasOwn(values, name) ? values[name] : textValue(parameter.default)
    if (!raw) {
      if (parameter.required === true) return { error: '请填写' + label + '。' }
      continue
    }
    const type = textValue(parameter.type)
    const shape = textValue(parameter.shape)
    if (shape === 'list' || shape === 'range') {
      try {
        result[name] = parseShapedParameter(raw, shape, type)
      } catch (error) {
        return { error: label + '的格式无效。' + (error instanceof SyntaxError ? '请检查 JSON 格式。' : textValue((error as Error).message)) }
      }
    } else if (type === 'integer') {
      const number = parseParameterInteger(raw)
      if (number === undefined) return { error: label + '须为安全整数。' }
      result[name] = number
    } else if (type === 'boolean') {
      result[name] = raw === 'true'
    } else {
      const format = textValue(parameter.inputFormat) || 'YYYY-MM-DD'
      if (type === 'date' && !isParameterDate(raw, format)) return { error: label + '须为有效日期，格式为 ' + format + '。' }
      if (type === 'decimal' && !isParameterDecimal(raw)) return { error: label + '须为小数。' }
      result[name] = raw
    }
  }
  for (const constraint of constraints) {
    const left = textValue(constraint.left)
    const right = textValue(constraint.right)
    const a = result[left]
    const b = result[right]
    if (constraint.operator === 'lt' && Object.hasOwn(result, left) && Object.hasOwn(result, right) && textValue(a) >= textValue(b)
      && declarations.find(item => item.name === left)?.type === 'date') {
      return { error: parameterLabel({ name: left }) + '须早于' + parameterLabel({ name: right }) + '。' }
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
  const numericColumns = new Set(columns.filter(column => column.type === 'integer' || column.type === 'decimal' ||
    (!column.type && rows.some(row => typeof row.data[column.field] === 'number') &&
      rows.every(row => row.data[column.field] == null || typeof row.data[column.field] === 'number'))).map(column => column.field))
  return <TableScroll label={label}><table className="preview-data-table">
    <thead><tr>{columns.map(column => <th scope="col" key={column.field} className={numericColumns.has(column.field) ? 'numeric' : undefined}>{column.label || column.field}</th>)}
      {hasHits && <th scope="col">命中规则</th>}
    </tr></thead>
    <tbody>{rows.map((row, index) => <tr key={index} className={row.style?.row?.highlight ? 'highlight-' + row.style.row.highlight : undefined}>
      {columns.map((column, cellIndex) => {
        const color = row.style?.cells?.[column.field]?.highlight || (cellIndex === 0 ? row.style?.row?.highlight : undefined)
        const classes = [color && 'highlight-' + color, numericColumns.has(column.field) && 'numeric'].filter(Boolean).join(' ')
        return <td key={column.field} className={classes || undefined}>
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
  datasetId?: string
  limit: number
}

type PreviewProps = {
  path: string
  csrf: string
  active: boolean
  config: JsonObject
  draftRevision?: number
  dirty: boolean
  formInvalid: boolean
  versions?: Version[]
  assets: ReturnType<typeof useLoad<ParameterAsset[]>>
  settings: PreviewSettings
  setSettings: (settings: PreviewSettings) => void
}

function describeSource(source: PreviewResult['source']) {
  if (source?.version) return '发布版本 v' + source.version
  if (source?.unsaved && source.draftRevision) return '基于草稿修订 ' + source.draftRevision + ' 的当前表单'
  if (source?.unsaved) return '未保存表单'
  return source?.draftRevision ? '已保存草稿 · 修订 ' + source.draftRevision : '当前配置'
}

export function scenePreviewDataset(config: JsonObject | undefined, datasetId?: string) {
  const datasets = sceneDatasets(config)
  const dataset = datasets.find(item => item.datasetId === datasetId) ?? datasets.find(item => item.tableId) ?? datasets[0]
  const explicitDatasets = Array.isArray(config?.datasets)
  const legacyRuntime = !explicitDatasets || (dataset === datasets[0] && !!dataset?.tableId && dataset.tableId === objectValue(config?.dataScope).tableId)
  return { datasets, dataset, explicitDatasets,
    declarations: legacyRuntime ? arrayValue<JsonObject>(config?.parameterBindings) : [],
    constraints: legacyRuntime ? arrayValue<JsonObject>(config?.parameterConstraints) : [] }
}

export function Preview({ path, csrf, active, config, draftRevision, dirty, formInvalid, versions, assets, settings, setSettings }: PreviewProps) {
  const { values, datasetId, limit } = settings
  const [version, setVersion] = useState('')
  const [refresh, setRefresh] = useState(0)
  const [result, setResult] = useState<{ data: PreviewResult; key: string }>()
  const [running, setRunning] = useState(false)
  const [problem, setProblem] = useState<unknown>()
  const selectedConfig = version ? versions?.find(item => item.version === Number(version))?.config : config
  const { datasets, dataset, explicitDatasets, declarations: legacy, constraints } = scenePreviewDataset(selectedConfig, datasetId)
  const wireDatasetId = parameterDatasetId(selectedConfig, dataset?.datasetId ?? '')
  const selections = unitParameterBindings(selectedConfig).filter(item => item.bindings?.some(binding => (binding.datasetId ?? '') === wireDatasetId))
  const unified = selections.flatMap(item => {
    const asset = assets.data?.find(parameter => parameter.parameterId === item.parameterId)
    return asset ? [parameterDeclaration(asset, undefined, item.bindings)] : []
  })
  const assetsUnavailable = selections.length > unified.length
  const incompatibleLegacy = unified.find(item => legacy.some(parameter => parameter.name === item.name &&
    (parameter.type !== item.type || item.shape === 'list' || item.shape === 'range')))
  const declarations = [...legacy, ...unified.filter(item => !legacy.some(parameter => parameter.name === item.name))]
  const previewValues = { ...values }
  for (const parameter of declarations) {
    const name = textValue(parameter.name)
    if (parameter.type !== 'date' || parameter.shape === 'list' || parameter.shape === 'range' || !Object.hasOwn(previewValues, name)) continue
    const raw = previewValues[name]
    if (parameter.inputFormat === 'YYYYMMDD' && isParameterDate(raw)) previewValues[name] = raw.replaceAll('-', '')
    if (!parameter.inputFormat && isParameterDate(raw, 'YYYYMMDD')) previewValues[name] = raw.slice(0, 4) + '-' + raw.slice(4, 6) + '-' + raw.slice(6)
  }
  const params = makeParams(declarations, previewValues, constraints)
  const scope = explicitDatasets && dataset ? { datasetId: dataset.datasetId } : {}
  const validLimit = Number.isInteger(limit) && limit >= 1 && limit <= 100
  const ready = Boolean(selectedConfig) && !assetsUnavailable && !incompatibleLegacy && !params.error && (version || !formInvalid) && !!dataset?.tableId
    && validLimit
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
        if (!controller.signal.aborted) {
          setResult({ data, key: serialized })
        }
      } catch (error) {
        if (!controller.signal.aborted) {
          if (error instanceof APIError && [401, 403, 404].includes(error.status)) {
            setResult(undefined)
          }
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
  const waitingText = !dataset?.tableId ? '选择包含结果表的数据集后可预览。'
    : ready ? '准备读取结果。' : '补齐预览条件后显示结果。'

  return <Card title="应用效果" className="full-span" actions={
    <Button primary disabled={!ready} tooltip={!ready ? waitingText : undefined} onClick={() => {
      setRefresh(value => value + 1)
    }}><RefreshCw size={16} aria-hidden="true" />刷新预览</Button>
  }>
    <div className="fields">
      <ParameterInputs declarations={declarations} values={previewValues} setValues={next => setSettings({ ...settings, values: next })}>
        <Select label="配置来源" value={version} onChange={event => setVersion(event.target.value)}>
          <option value="">当前表单</option>
          {versions?.filter(item => item.status !== 'retired' && item.config).map(item => <option key={item.version} value={item.version}>发布版本 v{item.version}</option>)}
        </Select>
        <TextInput label="样本上限" type="number" min={1} max={100} aria-invalid={!validLimit || undefined}
          value={Number.isNaN(limit) ? '' : limit} hint={!validLimit ? '请输入 1–100 的整数。' : undefined}
          onChange={event => setSettings({ ...settings, limit: event.target.valueAsNumber })} />
        {explicitDatasets && datasets.length > 0 && <Select label="预览数据集" value={dataset?.datasetId ?? ''}
          onChange={event => setSettings({ ...settings, datasetId: event.target.value })}>
          {datasets.map((item, index) => <option key={item.datasetId} value={item.datasetId} disabled={!item.tableId}>{'数据集 ' + (index + 1)}</option>)}
        </Select>}
      </ParameterInputs>
      {assetsUnavailable && (assets.loading ? <Loading label="正在读取预览参数" /> : assets.error
        ? <ErrorNotice error={assets.error} retry={assets.reload} /> : <Guidance tone="warning">部分统一参数不可用。</Guidance>)}
      {incompatibleLegacy && <Guidance tone="warning">统一参数 {textValue(incompatibleLegacy.name)} 与此数据集的同名原参数类型或形态冲突。</Guidance>}
      {formInvalid && !version && <Guidance tone="warning">修正当前表单中标记的问题后可预览。</Guidance>}
      {params.error && <Guidance tone="warning">{params.error}</Guidance>}
    </div>
    {running && <Loading label="正在刷新预览" />}
    <ErrorNotice error={problem} retry={ready ? () => setRefresh(value => value + 1) : undefined} />
    {shown ? <div className="preview-results">
      <div className="preview-summary">
        <Badge tone={previous ? 'warning' : 'primary'}>{previous ? '上次成功结果' : describeSource(shown.source)}</Badge>
        <span>{formatTime(shown.queriedAt)}</span>
        {shown.appliedParams && <span>{Object.entries(shown.appliedParams).map(([name, value]) => parameterLabel({ name }) + ' ' + textValue(value)).join(' · ')}</span>}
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
    </div> : !running && !problem && <Empty><Eye size={20} aria-hidden="true" /> {waitingText}</Empty>}
  </Card>
}
