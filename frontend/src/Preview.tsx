import { Eraser, Search } from 'lucide-react'
import { Fragment, useEffect, useId, useMemo, useRef, useState, type PropsWithChildren } from 'react'
import { APIError, admin, arrayValue, defaultBusinessTimeZone, formatTime, objectValue, textValue, type JsonObject, type SourceTable, type Version } from './api'
import { datasetAPIParameterIds, sceneDatasetNames, sceneDatasets } from './SceneFields'
import { formatParameterValue, isParameterDate, isParameterDecimal, parameterAssetDefault, parameterDatasetId, parameterDeclaration, parseParameterInteger, parseShapedParameter, unitParameterBindings, type ParameterAsset } from './parameterAssetConfig'
import { Badge, Button, DateInput, Empty, ErrorNotice, Guidance, Loading, Select, TableScroll, TextInput, type useLoad } from './ui'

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
  return textValue(parameter.label) || textValue(parameter.name)
}

export function ParameterInputs({ declarations, values, setValues, children }: PropsWithChildren<ParamsProps>) {
  const inputsId = useId()
  return children || declarations.length > 0 ? <div className="parameter-grid">
      {children}
      {declarations.map((parameter, index) => {
        const name = textValue(parameter.name)
        const type = textValue(parameter.type)
        const label = parameterLabel(parameter)
        const shape = textValue(parameter.shape)
        const shaped = shape === 'list' || shape === 'range'
        const dateFormat = type === 'date' ? textValue(parameter.inputFormat) : ''
        const options = Array.isArray(parameter.enum) ? parameter.enum : type === 'boolean' ? [true, false] : []
        const required = parameter.required === true && !parameter.usesAssetDefault
        const defaultText = formatParameterValue(parameter.default, shape)
        const value = Object.hasOwn(values, name) ? values[name] : defaultText
        const onChange = (event: React.ChangeEvent<HTMLInputElement | HTMLSelectElement>) => setValues({ ...values, [name]: event.target.value })
        const defaultHint = parameter.default == null ? '' : '默认值 ' + defaultText
        if (!shaped && options.length) return <Select label={label} key={name} value={value} required={required} onChange={onChange}>
          <option value="">选择{label}</option>
          {options.map(option => <option value={textValue(option)} key={textValue(option)}>{textValue(option)}
            {defaultHint && defaultText === textValue(option) ? '（默认）' : ''}</option>)}
        </Select>
        const format = dateFormat || (type === 'timestamp' ? textValue(parameter.inputFormat) || 'RFC3339' : '')
        const placeholder = shape === 'list' ? '多个值用逗号分隔，例如 a,b,c' : shape === 'range' ? '下界,上界 或 JSON 对象'
          : format === 'RFC3339' ? 'YYYY-MM-DD HH:mm:ss' : format
        const hint = [format === 'RFC3339' ? '无偏移时按北京时间' : shaped && format, defaultHint, textValue(parameter.description)].filter(Boolean).join(' · ') || undefined
        if (!shaped && type === 'date' && (!dateFormat || ['YYYY-MM-DD', 'YYYYMMDD', 'YYYY/MM/DD'].includes(dateFormat))) return <DateInput key={name} label={label} required={required}
          inputFormat={dateFormat === 'YYYYMMDD' || dateFormat === 'YYYY/MM/DD' ? dateFormat : undefined}
          value={value} hint={hint} onValueChange={next => setValues({ ...values, [name]: next })} />
        const suggestions = arrayValue<string>(parameter.suggestions)
        const list = !shaped && suggestions.length ? inputsId + '-values-' + index : undefined
        return <Fragment key={name}><TextInput label={label} list={list} type="text" value={value} required={required}
          inputMode={shaped ? undefined : type === 'integer' || dateFormat === 'YYYYMMDD' || format.startsWith('epoch') ? 'numeric' : type === 'decimal' ? 'decimal' : undefined}
          onChange={onChange} hint={hint} placeholder={placeholder || undefined} />
          {list && <datalist id={list}>{suggestions.map(option => <option key={option} value={option} />)}</datalist>}
        </Fragment>
      })}
    </div> : null
}

// Leave catalog defaults out of the request so the preview server can apply
// the exact stored value, including when a user clears an override.
export function makeParams(declarations: JsonObject[], values: Record<string, string>, constraints: JsonObject[] = []) {
  const result: JsonObject = {}
  for (const parameter of declarations) {
    const name = textValue(parameter.name)
    if (!name) continue
    const label = parameterLabel(parameter)
    const shape = textValue(parameter.shape)
    const defaultText = formatParameterValue(parameter.default, shape)
    const raw = Object.hasOwn(values, name) ? values[name] : defaultText
    if (parameter.usesAssetDefault && (!raw.trim() || raw.trim() === defaultText)) continue
    if (!raw) {
      if (parameter.required === true) return { error: '请填写' + label + '。' }
      continue
    }
    const type = textValue(parameter.type)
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
      if (raw !== 'true' && raw !== 'false') return { error: '请选择' + label + '。' }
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
      return { error: parameterLabel(declarations.find(item => item.name === left) || { name: left }) + '须早于' +
        parameterLabel(declarations.find(item => item.name === right) || { name: right }) + '。' }
    }
  }
  return { params: result }
}

export const highlightLabels: Record<string, string> = { info: '提示', warning: '警示', critical: '严重' }

function sourceTimestampFormat(configuredZone: string) {
  const options: Intl.DateTimeFormatOptions = {
    calendar: 'gregory', numberingSystem: 'latn', hourCycle: 'h23', year: 'numeric', month: '2-digit',
    day: '2-digit', hour: '2-digit', minute: '2-digit', second: '2-digit',
  }
  if (configuredZone && !/^[+-]/.test(configuredZone)) {
    try {
      return new Intl.DateTimeFormat('zh-CN', { ...options, timeZone: configuredZone })
    } catch (error) {
      if (!(error instanceof RangeError)) throw error
    }
  }
  return new Intl.DateTimeFormat('zh-CN', { ...options, timeZone: defaultBusinessTimeZone })
}

function sourceTimestamp(value: unknown, format: Intl.DateTimeFormat) {
  const raw = textValue(value)
  const match = /^(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2})(\.\d+)?(Z|[+-]\d{2}:\d{2})$/.exec(raw)
  if (!match) return raw
  // Convert only whole seconds so Date's millisecond resolution cannot
  // round or truncate the source's fractional seconds.
  const instant = new Date(match[1] + match[3])
  if (Number.isNaN(instant.getTime())) return raw
  const parts = Object.fromEntries(format.formatToParts(instant).map(part => [part.type, part.value]))
  return <time dateTime={raw} title={raw}>{parts.year.padStart(4, '0')}-{parts.month}-{parts.day} {parts.hour}:{parts.minute}:{parts.second}{match[2]}</time>
}

export function ResultsTable({ section, label, timestampFormat }: { section: PreviewSection; label: string; timestampFormat?: Intl.DateTimeFormat }) {
  const rows = section.rows ?? []
  const columns = section.columns ?? []
  const hasHits = rows.some(row => row.hits?.length)
  if (rows.length === 0) return <Empty kind="filter">当前参数下没有匹配数据。</Empty>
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
          {row.data[column.field] == null ? '—' : timestampFormat && column.type === 'timestamp'
            ? sourceTimestamp(row.data[column.field], timestampFormat) : textValue(row.data[column.field])}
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
  /** 新建规则配置时点“生成润色”：先保存再跳转到正式地址，跳转后据此自动继续润色。 */
  polish?: boolean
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
  tables?: SourceTable[]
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

function filterConditionComplete(condition: unknown): boolean {
  if (condition === undefined || condition === null) return true
  if (typeof condition !== 'object') return false
  const cond = objectValue(condition)
  if (Array.isArray(cond.all)) return cond.all.length > 0 && cond.all.every(filterConditionComplete)
  if (Array.isArray(cond.any)) return cond.any.length > 0 && cond.any.every(filterConditionComplete)
  const fieldId = textValue(cond.fieldId).trim()
  const operator = textValue(cond.operator).trim()
  if (!fieldId || !operator) return false
  if (operator === 'isNull' || operator === 'isNotNull') return true
  if (typeof cond.rightFieldId === 'string') return cond.rightFieldId.trim() !== ''
  if (typeof cond.parameter === 'string') return cond.parameter.trim() !== ''
  if (typeof cond.localParameterId === 'string') return cond.localParameterId.trim() !== ''
  if (operator === 'in' || operator === 'notIn') {
    return Array.isArray(cond.value) && cond.value.length > 0 && cond.value.every(v => v !== undefined && v !== null)
  }
  return cond.value !== undefined && cond.value !== null && !(typeof cond.value === 'string' && cond.value === '' && cond.valueSource === 'fieldValue')
}

export function SceneDataPreview({ path, csrf, active, config, draftRevision, dirty, formInvalid, versions, tables, assets, settings, setSettings }: PreviewProps) {
  const { values, datasetId, limit } = settings
  const datasetTitleId = useId()
  const parameterTitleId = useId()
  const [version, setVersion] = useState('')
  const [refresh, setRefresh] = useState(0)
  const immediate = useRef(false)
  const [result, setResult] = useState<{ data: PreviewResult; key: string; scope: string }>()
  const [running, setRunning] = useState(false)
  const [failure, setFailure] = useState<{ key: string; error: unknown }>()
  const selectedConfig = version ? versions?.find(item => item.version === Number(version))?.config : config
  // Draft execution prepares the current scene and strips the legacy scope.
  // A selected published snapshot retains its original business time zone.
  const configuredZone = version ? textValue(objectValue(selectedConfig?.dataScope).businessTimeZone) : ''
  const timestampFormat = useMemo(() => sourceTimestampFormat(configuredZone), [configuredZone])
  const { datasets, dataset, explicitDatasets, declarations: legacy, constraints } = scenePreviewDataset(selectedConfig, datasetId)
  const datasetNames = sceneDatasetNames(datasets, tables)
  const wireDatasetId = parameterDatasetId(selectedConfig, dataset?.datasetId ?? '')
  const selections = unitParameterBindings(selectedConfig).filter(item => item.bindings?.some(binding => (binding.datasetId ?? '') === wireDatasetId))
  // Request filters and joined inputs can reference assets without a field binding.
  // Resolve these for the selected dataset even when another dataset also uses them.
  const boundIds = new Set(selections.map(item => item.parameterId))
  for (const id of datasetAPIParameterIds(dataset)) {
    if (!boundIds.has(id)) selections.push({ parameterId: id, bindings: [] })
  }
  const unified = selections.flatMap(item => {
    const asset = assets.data?.find(parameter => parameter.parameterId === item.parameterId)
    if (!asset) return []
    const declaration = parameterDeclaration(asset, undefined, item.bindings)
    const datasetBindings = (item.bindings ?? []).filter(binding => (binding.datasetId ?? '') === wireDatasetId)
    const fieldDefault = datasetBindings.find(binding => binding.default != null)?.default
    const apiDefault = dataset?.apiInputParams?.find(param => param.defaults && Object.hasOwn(param.defaults, item.parameterId))?.defaults?.[item.parameterId]
    const datasetDefault = fieldDefault ?? apiDefault
    if (datasetDefault != null) {
      Object.assign(declaration, parameterAssetDefault(
        { ...asset, default: datasetDefault },
        declaration.shape as ParameterAsset['shape'],
        textValue(declaration.inputFormat) || undefined,
      ))
    }
    if (asset.type === 'string' && (!declaration.shape || declaration.shape === 'scalar')) {
      const mapped = datasetBindings.filter(binding => binding.valueSource !== 'raw')
        .flatMap(binding => (binding.valueMap ?? []).map(pair => pair.from)).filter((value): value is string => typeof value === 'string' && value !== '')
      if (mapped.length) declaration.suggestions = [...new Set(mapped)]
    }
    return [declaration]
  })
  const assetsUnavailable = selections.length > unified.length
  const incompatibleLegacy = unified.find(item => legacy.some(parameter => parameter.name === item.name &&
    (parameter.type !== item.type || item.shape === 'list' || item.shape === 'range')))
  const declarations = [...legacy.map(parameter => {
    const shared = unified.find(item => item.name === parameter.name)
    const asset = assets.data?.find(item => item.parameterId === shared?.parameterId)
    return shared ? { ...parameter, label: parameter.label || shared.label,
      description: parameter.description || shared.description, suggestions: shared.suggestions,
      ...parameterAssetDefault(asset, undefined, textValue(parameter.inputFormat)) } : parameter
  }), ...unified.filter(item => !legacy.some(parameter => parameter.name === item.name))]
  const previewValues = { ...values }
  for (const parameter of declarations) {
    const name = textValue(parameter.name)
    if (parameter.type !== 'date' || parameter.shape === 'list' || parameter.shape === 'range' || !Object.hasOwn(previewValues, name)) continue
    const raw = previewValues[name]
    if (parameter.inputFormat === 'YYYYMMDD' && isParameterDate(raw)) previewValues[name] = raw.replaceAll('-', '')
    if (!parameter.inputFormat && isParameterDate(raw, 'YYYYMMDD')) previewValues[name] = raw.slice(0, 4) + '-' + raw.slice(4, 6) + '-' + raw.slice(6)
  }
  const params = makeParams(declarations, previewValues, constraints)
  const selection = explicitDatasets && dataset ? { datasetId: dataset.datasetId } : {}
  const validLimit = Number.isInteger(limit) && limit >= 1 && limit <= 100
  const filterComplete = Boolean(version) || filterConditionComplete(dataset?.filter)
  const ready = Boolean(selectedConfig) && !assetsUnavailable && !incompatibleLegacy && !params.error && (version || !formInvalid) && filterComplete && !!dataset?.tableId
    && validLimit
  // 查看数据不要求先取名：尚未填写名称时用占位名通过校验，表单与保存不受影响。
  const previewConfig = textValue(config.name).trim() ? config : { ...config, name: '未命名分析单元' }
  const body = version ? { version: Number(version), params: params.params, limit, ...selection }
    : { ...(draftRevision ? { draftRevision } : {}), ...(!draftRevision || dirty ? { config: previewConfig } : {}), params: params.params, limit, ...selection }
  const serialized = JSON.stringify({ ...body, sourceRows: true })
  const sourceScope = JSON.stringify([path, version || draftRevision || null, dataset?.datasetId, dataset?.tableId, dataset?.sourceId, configuredZone])
  const queryKey = path + '/preview:' + serialized

  function queryNow() {
    if (!ready) return
    immediate.current = true
    setRefresh(value => value + 1)
  }

  useEffect(() => {
    if (!active || !ready) {
      setRunning(false)
      setFailure(undefined)
      return
    }
    const controller = new AbortController()
    setFailure(undefined)
    setRunning(true)
    const wait = immediate.current ? 0 : 300
    immediate.current = false
    const timer = window.setTimeout(async () => {
      try {
        const data = await admin<PreviewResult>(path + '/preview', { method: 'POST', csrf, body: JSON.parse(serialized), signal: controller.signal })
        if (!controller.signal.aborted) {
          setResult({ data, key: queryKey, scope: sourceScope })
        }
      } catch (error) {
        if (!controller.signal.aborted) {
          if (error instanceof APIError && [401, 403, 404].includes(error.status)) {
            setResult(undefined)
          }
          setFailure({ key: queryKey, error })
        }
      } finally {
        if (!controller.signal.aborted) setRunning(false)
      }
    }, wait)
    return () => {
      window.clearTimeout(timer)
      controller.abort()
    }
  }, [active, ready, serialized, path, csrf, refresh, queryKey, sourceScope])

  const shown = result?.scope === sourceScope ? result.data : undefined
  const problem = failure?.key === queryKey ? failure.error : undefined
  const output = shown ? shown.sections ?? [shown] : []
  const previous = !!shown && (result?.key !== queryKey || !!problem || !ready)
  const hasValues = declarations.some(parameter => {
    const name = textValue(parameter.name)
    return (Object.hasOwn(previewValues, name) ? previewValues[name] : formatParameterValue(parameter.default, textValue(parameter.shape))) !== ''
  })
  const hasDefaults = declarations.some(parameter => parameter.default != null)
  const waitingText = !dataset?.tableId ? '请先在数据范围中选择数据集。'
    : !filterComplete ? '请补全当前数据集筛选条件的字段与比较值后自动刷新预览。'
    : ready ? '正在准备预览。' : '请补齐查询条件后预览数据。'

  return <div className="scene-data-preview">
    <form className="fields" aria-label="数据预览查询" onSubmit={event => { event.preventDefault(); queryNow() }}>
      {/* 先选看哪个数据集，再填它的参数，两部分各成一组。 */}
      <section className="preview-parameters" aria-labelledby={datasetTitleId}>
        <h3 id={datasetTitleId}>数据集配置</h3>
        <div className="parameter-grid">
          <Select label="配置来源" value={version} onChange={event => setVersion(event.target.value)}>
            <option value="">当前表单</option>
            {versions?.filter(item => item.status !== 'retired' && item.config).map(item => <option key={item.version} value={item.version}>发布版本 v{item.version}</option>)}
          </Select>
          {datasets.length > 0 && <Select label="预览数据集" value={dataset?.datasetId ?? ''}
            onChange={event => setSettings({ ...settings, datasetId: event.target.value })}>
            {datasets.map(item => <option key={item.datasetId} value={item.datasetId} disabled={!item.tableId}>{datasetNames.get(item.datasetId)}</option>)}
          </Select>}
          <TextInput label="样本上限" type="number" min={1} max={100} aria-invalid={!validLimit || undefined}
            value={Number.isNaN(limit) ? '' : limit} hint={!validLimit ? '请输入 1–100 的整数。' : undefined}
            onChange={event => setSettings({ ...settings, limit: event.target.valueAsNumber })} />
        </div>
      </section>
      <section className="preview-parameters" aria-labelledby={parameterTitleId}>
        <div className="preview-parameters-head"><h3 id={parameterTitleId}>参数配置</h3>
          <div className="actions">
            {declarations.length > 0 && <Button className="compact-button" disabled={!hasValues} onClick={() => {
              const cleared = { ...values }
              for (const parameter of declarations) cleared[textValue(parameter.name)] = ''
              setSettings({ ...settings, values: cleared })
            }}><Eraser size={16} aria-hidden="true" />清空参数</Button>}
            {hasDefaults && <Button className="compact-button" onClick={() => {
              const defaults = { ...values }
              for (const parameter of declarations) delete defaults[textValue(parameter.name)]
              setSettings({ ...settings, values: defaults })
            }}>恢复默认值</Button>}
          </div>
        </div>
        {declarations.length > 0
          ? <ParameterInputs declarations={declarations} values={previewValues} setValues={next => setSettings({ ...settings, values: next })} />
          : !assetsUnavailable && <p className="muted">此数据集没有需要填写的参数。</p>}
      </section>
      {assetsUnavailable && (assets.loading ? <Loading label="正在读取预览参数" /> : assets.error
        ? <ErrorNotice error={assets.error} retry={assets.reload} /> : <Guidance tone="warning">部分统一参数不可用。</Guidance>)}
      {incompatibleLegacy && <Guidance tone="warning">统一参数 {textValue(incompatibleLegacy.name)} 与此数据集的同名原参数类型或形态冲突。</Guidance>}
      {formInvalid && !version && <Guidance tone="warning">修正当前表单中标记的问题后可预览。</Guidance>}
      {params.error && <Guidance tone="warning">{params.error}</Guidance>}
      <div className="actions scene-preview-actions">
        <Button primary busy={running} type="submit" disabled={!ready} tooltip={!ready ? waitingText : undefined}><Search size={16} aria-hidden="true" />查询预览</Button>
      </div>
    </form>
    {running && <Loading shape={!shown ? 'table' : undefined} label="正在刷新预览" />}
    <ErrorNotice error={problem} retry={ready ? queryNow : undefined} />
    {shown ? <div className="preview-results">
      <div className="preview-summary">
        <Badge tone={previous ? 'warning' : 'primary'}>{previous ? '上次成功结果' : describeSource(shown.source)}</Badge>
        <span>{formatTime(shown.queriedAt)}</span>
        {shown.appliedParams && <span>{Object.entries(shown.appliedParams).map(([name, value]) =>
          parameterLabel(declarations.find(parameter => parameter.name === name) || { name }) + ' ' + formatParameterValue(value)).join(' · ')}</span>}
      </div>
      {output.map(chunk => <div className="preview-section" key={chunk.sectionCode ?? 'scene'}>
        {(chunk.title || chunk.sectionCode) && <div className="inline-heading"><h3>{chunk.title || chunk.sectionCode}</h3><Badge>{chunk.sceneCode} · v{chunk.sceneVersion}</Badge></div>}
        <div className="preview-summary">
          <span>{chunk.rows?.length ?? 0} 行</span>
          {chunk.sampleLimit && <span>样本上限 {chunk.sampleLimit}</span>}
          {chunk.columns?.some(column => column.type === 'timestamp') && <span>时间戳时区 {timestampFormat.resolvedOptions().timeZone}</span>}
          {chunk.scanLimited && <Badge tone="warning">达到扫描上限</Badge>}
          {chunk.truncated && <Badge tone="warning">还有候选数据</Badge>}
        </div>
        <ResultsTable section={chunk} label={chunk.title || '源表数据预览'} timestampFormat={timestampFormat} />
      </div>)}
    </div> : !running && !problem && <Empty>{waitingText}</Empty>}
  </div>
}
