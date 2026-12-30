import { Database } from 'lucide-react'
import { type ComponentProps, type ReactNode, lazy, Suspense, useEffect, useEffectEvent, useId, useMemo, useRef, useState } from 'react'
import { admin, arrayValue, isAPITable, objectValue, textValue, withBase, type JsonObject, type QueryInputFormat, type SourceTable } from './api'
import { DesignMarkdown } from './DesignMarkdown'
import { businessQueryInputs, inputFormatHint, queryInputLabel } from './FixedQueryInputs'
import { datasetConditionParameters, inputParameterIds, parameterInputs, withInputParameters } from './DatasetParameters'
import { formatParameterValue, type ParameterAsset, unitParameterBindings } from './parameterAssetConfig'
import { ConditionEditor } from './RuleEditor'
import { localParameterLabel, type SceneLocalParameter } from './localParameters'
import { DatasetChips } from './DatasetChips'
import type { DraftRequest } from './RuleAdvice'
import { boundDatasetIds, type RuleDatasetScope } from './ruleDatasetScope'
import { rulesInPriorityOrder, withListPriority } from './rulePriority'
import { useListMotion } from './Motion'
import { DialogHeading, AddButton, Badge, Button, Card, Empty, ErrorNotice, Guidance, HelpTip, Loading, RemoveButton, Select, TextArea, TextInput, useLoad } from './ui'

export type SceneEditProps = { config: JsonObject; change: (value: JsonObject) => void; readOnly: boolean }

const Markdown = lazy(() => import('react-markdown'))

function previewSceneMarkdown(value: string) {
  return <div className="topic-markdown-preview" aria-label="设计思路预览">
    {value.trim() ? <Suspense fallback={<Loading label="正在渲染 Markdown" />}>
      <Markdown skipHtml components={{
        a: ({ href, children }) => <a href={href} target="_blank" rel="noreferrer">{children}</a>,
        img: ({ alt }) => <span>{alt}</span>,
      }}>{value}</Markdown>
    </Suspense> : <p className="muted">尚未填写设计思路。</p>}
  </div>
}

export function SceneAnalysis({ config, change, readOnly }: SceneEditProps) {
  const legacy = typeof config.analysisMarkdown !== 'string' && arrayValue<JsonObject>(config.analysisNotes).length > 0
  const markdown = legacy ? arrayValue<JsonObject>(config.analysisNotes).map(note => [
    textValue(note.title) ? '## ' + textValue(note.title) : '', textValue(note.description),
  ].filter(Boolean).join('\n\n')).join('\n\n') : textValue(config.analysisMarkdown)
  return <DesignMarkdown value={markdown} readOnly={readOnly} renderPreview={previewSceneMarkdown}
    hint={legacy ? '原有分析说明已转换为可编辑的 Markdown。'
      : ['· 设计思路类似给 AI 的提示词：写明需要哪些指标、按什么思路展开、写哪些内容、怎样排版。',
        '· 这里点名的指标会在润色时整理为「指标需求」，与规则一起生成算子链路；没有规则时也可以只按这些指标生成。',
        '· 指标怎样算请写在「规则配置」中：筛选范围、特殊口径和排序以规则为准；口径不明确的指标不会计算，会提示补充规则。',
        '· 发布到分析主题后同样生效：AI 只用算子链算好的结果撰写，数字核对未通过时改为展示指标表；留空则直接展示指标表。',
        '· 留空时，效果预览按默认思路撰写：经营概况、结构与分布、趋势与变化、异常与风险、结论与建议。',
        '· 写明要哪些内容或格式时，只输出这些，不会增加其他章节；只写方向时由 AI 组织章节。',
        '· 固定章节标题：在「## 展示标题」下逐行列出，例如「- 经营概况」「- 异常与风险」，结论只包含这些章节并保持顺序。',
        '· 指定图形卡片类型：如「各品牌的实际、同比、完成率用组合图」「费用类型用饼图」「不要使用饼图」，可用柱状图、条形图、折线图、组合图、饼图、瀑布图；不写时按数据选择。'].join('\n')}
    onChange={analysisMarkdown => change({ ...config, analysisMarkdown })} />
}

export type SceneDataset = {
  datasetId: string
  name?: string
  sourceId: string
  tableId: string
  filter?: unknown
  /** 作者指定的唯一键字段标识；留空时平台在编排前按数据库主键或全部维度锁定。 */
  uniqueKey?: string[]
  apiInputFilters?: SceneDatasetAPIInputFilter[]
  apiInputParams?: SceneDatasetAPIInputParam[]
  derivedFields?: JsonObject[]
  columns?: JsonObject[]
  logicRules?: JsonObject[]
  styleRules?: JsonObject[]
}

// A controllable input of an interface source holds the parameters attached to it.
// Several parameters are joined with commas into the one value the input receives.
// defaults states, per parameter, the value this dataset sends when the caller omits it.
export type SceneDatasetAPIInputParam = { input: string; parameterIds: string[]; defaults?: Record<string, string> }

// One API request input, fed either by fixed text or by a parameter. Several values
// become a multi-value filter, which is why the console accepts commas between them.
export type SceneDatasetAPIInputFilter = { input: string; values: SceneDatasetAPIInputValue[] }
export type SceneDatasetAPIInputValue = { fixed?: string; parameterId?: string; localParameterId?: string }

// A dataset alias is the stored display name. Keeping it separate from the result
// table means renaming a dataset does not follow the table it reads.
export const maxDatasetAliasLength = 40

export function datasetAlias(dataset: SceneDataset) {
  return dataset.name?.trim() ?? ''
}

export function sceneDatasets(config: JsonObject | undefined, tables: SourceTable[] = []): SceneDataset[] {
  if (Array.isArray(config?.datasets)) return arrayValue<SceneDataset>(config.datasets)
  const scope = objectValue(config?.dataScope)
  const tableId = textValue(scope.tableId)
  if (!tableId) return []
  const table = tables.find(item => item.tableId === tableId)
  return [{ datasetId: 'legacy_primary', name: table?.name, sourceId: table?.sourceId || '', tableId, filter: scope.fixedFilter }]
}

// 按数据集标识同步字段、API 入参和历史排除项。同一张表的不同别名各有独立绑定。
// 旧单表的空标识仅指向原数据集，不能在删除后转给新的第一项。
export function withSceneDatasets(config: JsonObject, next: SceneDataset[]): JsonObject {
  const parameters = unitParameterBindings(config)
  if (!parameters.length) return { ...config, datasets: next }
  const ids = new Set(next.map(dataset => dataset.datasetId))
  const legacyId = !Array.isArray(config.datasets) ? sceneDatasets(config)[0]?.datasetId : undefined
  const unifiedParameterBindings = parameters.flatMap(parameter => {
    const targets = parameter.bindings ?? []
    const bindings = targets.flatMap(target => {
      const datasetId = target.datasetId || legacyId
      if (!datasetId || !ids.has(datasetId)) return []
      return [target.datasetId ? target : { ...target, datasetId }]
    })
    // 与手动解除最后一个绑定一致。原本没有绑定的预留参数仍保留。
    if (targets.length && !bindings.length) return []
    const excluded = parameter.excludedDatasetIds?.map(id => id || legacyId || '').filter(id => ids.has(id))
    if (!legacyId && bindings.length === targets.length && excluded?.length === parameter.excludedDatasetIds?.length) return [parameter]
    return [{ ...parameter, bindings, excludedDatasetIds: excluded?.length ? excluded : undefined }]
  })
  return { ...config, datasets: next, unifiedParameterBindings }
}

// 旧版编辑器允许保存指向已移除数据集的绑定。只在存在失效目标时重建表单，
// 正常草稿和未转换的旧单表保持原样，避免打开页面就被标记为未保存。
export function repairSceneDatasetBindings(config: JsonObject): JsonObject {
  const parameters = unitParameterBindings(config)
  if (!Array.isArray(config.datasets) || !parameters.length) return config
  const datasets = sceneDatasets(config)
  const ids = new Set(datasets.map(dataset => dataset.datasetId))
  const stale = parameters.some(parameter =>
    parameter.bindings?.some(target => !!target.datasetId && !ids.has(target.datasetId)))
  return stale ? withSceneDatasets(config, datasets) : config
}

// A parameter used by several filters or input bindings appears once in this dataset's preview.
export function datasetAPIParameterIds(dataset?: SceneDataset): string[] {
  return [...new Set([
    ...(dataset?.apiInputParams ?? []).flatMap(input => input.parameterIds ?? []),
    ...(dataset?.apiInputFilters ?? []).flatMap(filter => (filter.values ?? []).map(value => value.parameterId)),
  ].filter((id): id is string => !!id))]
}

export function sceneDatasetNames(datasets: SceneDataset[], tables: SourceTable[] = []) {
  return new Map(datasets.map((dataset, index) => {
    const tableName = tables.find(table => table.tableId === dataset.tableId)?.name || dataset.tableId
    const label = dataset.datasetId === 'legacy_primary' ? tableName || '原有数据集'
      : '数据集 ' + (index + 1) + (tableName ? ' · ' + tableName : '（待选结果表）')
    return [dataset.datasetId, datasetAlias(dataset) || label]
  }))
}

function filterFields(value: unknown): string[] {
  const condition = objectValue(value)
  return [textValue(condition.fieldId), textValue(condition.rightFieldId), ...arrayValue<JsonObject>(condition.all).flatMap(filterFields),
    ...arrayValue<JsonObject>(condition.any).flatMap(filterFields)].filter(Boolean)
}

type DatasetValueLoader = (tableId: string, fieldId: string, signal: AbortSignal) => Promise<unknown[]>

/** 新版目录提供已排除认证和分页位置的业务入参。旧接口缺少清单时才读取已保存的结构。 */
export function useAllQueryInputs(base: string, table?: SourceTable) {
  const sourceId = isAPITable(table) && !table?.assetKind && !table?.queryInputs ? table?.sourceId : undefined
  const saved = useLoad(signal => sourceId
    ? admin<{ parameters: Record<string, unknown> }>(base + '/sources/' + encodeURIComponent(sourceId) + '/query-parameters', { signal })
      .catch(() => ({ parameters: {} }))
    : Promise.resolve({ parameters: {} }), base + '/source-parameters/' + (sourceId ?? ''))
  return table?.queryInputs ?? (sourceId && saved.loading ? null : businessQueryInputs(saved.data?.parameters ?? {}).sort())
}

function DatasetCondition({ tableId, loadFieldValues, ...props }: Omit<ComponentProps<typeof ConditionEditor>, 'loadFieldValues'> & {
  tableId?: string
  loadFieldValues?: DatasetValueLoader
}) {
  const loader = useMemo(() => tableId && loadFieldValues
    ? (fieldId: string, signal: AbortSignal) => loadFieldValues(tableId, fieldId, signal)
    : undefined, [tableId, loadFieldValues])
  return <ConditionEditor {...props} loadFieldValues={loader} />
}

// Strings hold exactly what the author typed into one fixed-value field. Objects are
// existing wire values or parameter selections, so editing a sibling leaves them intact.
type FilterValueRow = string | SceneDatasetAPIInputValue
type ParameterAssetList = ReturnType<typeof useLoad<ParameterAsset[]>>

// Expand only edited text into ordered request values. Keep an empty field in the
// draft so the author can fill it and the existing validation can identify it.
function storedFilterValues(rows: FilterValueRow[], format?: QueryInputFormat): SceneDatasetAPIInputValue[] {
  return rows.flatMap(row => {
    if (typeof row !== 'string') return [row]
    // 文档内可能包含逗号和数组嵌套，整体交给服务端按声明类型解析。
    if (format === 'json' || (format === 'array' || format === 'repeat') && row.trimStart().startsWith('[')) return [{ fixed: row.trim() }]
    const parts = row.split(',').map(part => part.trim()).filter(Boolean)
    return (parts.length ? parts : ['']).map(fixed => ({ fixed }))
  })
}

// Keep each visible row independent while the surrounding form gets the API values
// on every edit. A replacement draft from the server or undo supplies its own rows.
function DatasetFilterValues({ format, values, assets, localParameters, label, readOnly, hasParameters, change, pickParameter, children }: {
  format?: QueryInputFormat
  values: SceneDatasetAPIInputValue[]
  assets: ParameterAsset[]
  localParameters: SceneLocalParameter[]
  label: string
  readOnly: boolean
  /** 同一入参另有参数取值时，没有固定值也是完整的配置。 */
  hasParameters: boolean
  change: (values: SceneDatasetAPIInputValue[]) => void
  /** 改用参数取值：values 是去掉当前项后的取值，随后由用户选择参数。 */
  pickParameter: (values: SceneDatasetAPIInputValue[]) => void
  /** 参数取值的各行，接在固定值之后、添加按钮之前。 */
  children?: ReactNode
}) {
  const [draft, setDraft] = useState<{ values: SceneDatasetAPIInputValue[]; rows: FilterValueRow[] }>()
  const rows = draft && draft.values === values ? draft.rows : values ?? []

  // Associate the raw fields with this exact revision of the parent's value list.
  function update(rows: FilterValueRow[]) {
    const values = storedFilterValues(rows,format)
    setDraft({ values, rows })
    change(values)
  }

  // Replace one field in place to retain the relative order of fixed and parameter values.
  function replace(index: number, value: FilterValueRow) {
    update(rows.map((row, position) => position === index ? value : row))
  }

  return <>
    {!rows.length && !hasParameters && <small className="muted">尚未填写取值。</small>}
    {rows.map((row, index) => {
      const source = typeof row === 'string' ? 'fixed' : row.localParameterId !== undefined ? 'local' : row.parameterId !== undefined ? 'parameter' : 'fixed'
      const text = typeof row === 'string' ? row : row.localParameterId ?? row.parameterId ?? row.fixed ?? ''
      const name = label + ' 第 ' + (index + 1) + ' 个'
      const local = localParameters.find(parameter => parameter.localParameterId === text)
      if (readOnly) {
        const description = source === 'local' ? '局部参数 · ' + (local ? localParameterLabel(local) : '当前参数不可用')
          : source === 'parameter' ? '参数 · ' + (assets.find(asset => asset.parameterId === text)?.name ?? (text || '待选择'))
          : '固定值 · ' + (text || '（空）')
        return <small key={index}>{description}</small>
      }
      return <div className="dataset-filter-value" key={index}>
        <select aria-label={name + '取值的来源'} value={source}
          onChange={event => {
            // 固定值改为参数时交给参数行选择；选定前不写入空的参数引用。
            if (event.target.value === 'parameter') pickParameter(storedFilterValues(rows.filter((_, position) => position !== index), format))
            else replace(index, event.target.value === 'local' ? { localParameterId: localParameters[0]?.localParameterId ?? '' } : '')
          }}>
          <option value="fixed">固定值</option>
          <option value="parameter">参数</option>
          {(localParameters.length > 0 || source === 'local') && <option value="local">局部参数</option>}
        </select>
        {source === 'local'
          ? <select aria-label={name + '取值选择的局部参数'} value={text} onChange={event => replace(index, { localParameterId: event.target.value })}>
            {!local && <option value={text}>选择本单元的局部参数</option>}
            {localParameters.map(parameter => <option key={parameter.localParameterId} value={parameter.localParameterId}>{localParameterLabel(parameter)}</option>)}
          </select>
          : source === 'parameter'
          ? <select aria-label={name + '取值选择的参数'} value={text} disabled={!assets.length}
            onChange={event => replace(index, { parameterId: event.target.value })}>
            <option value="">选择参数</option>
            {text && !assets.some(asset => asset.parameterId === text) && <option value={text}>当前参数不可用</option>}
            {assets.map(asset => <option value={asset.parameterId} key={asset.parameterId}>{asset.name}（{asset.code}）</option>)}
          </select>
          : <input aria-label={name + '固定值'} value={text} placeholder={inputFormatHint(format)}
            onChange={event => replace(index, event.target.value)} />}
        <RemoveButton name={'移除' + name + '取值'} onClick={() => update(rows.filter((_, position) => position !== index))} />
      </div>
    })}
    {children}
    {!readOnly && <div className="control-row">
      <Button onClick={() => update([...rows, ''])}>添加固定值</Button>
      <Button onClick={() => pickParameter(storedFilterValues(rows, format))}>添加参数</Button>
      {localParameters.length > 0 && <Button onClick={() => update([...rows, { localParameterId: localParameters[0].localParameterId }])}>引用局部参数</Button>}
    </div>}
  </>
}

/** 入参过滤中取值来自参数的一行：选择参数，并可填写调用方未传值时采用的取值。 */
function InputParameterRow({ asset, parameterId, choices, value, name, readOnly, choose, setDefault, useFixed, remove }: {
  asset?: ParameterAsset; parameterId: string; choices: ParameterAsset[]; value: string; name: string; readOnly: boolean
  choose: (id: string) => void; setDefault?: (value: string) => void; useFixed: () => void; remove: () => void
}) {
  if (readOnly) return <small>参数 · {asset?.name ?? '当前参数不可用'}{value && '（未传值时使用 ' + value + '）'}</small>
  return <div className="dataset-filter-value" data-default={setDefault ? '' : undefined}>
    <select aria-label={name + '取值的来源'} value="parameter" onChange={useFixed}>
      <option value="fixed">固定值</option><option value="parameter">参数</option>
    </select>
    <select aria-label={name + '选择的参数'} value={parameterId} onChange={event => { if (event.target.value) choose(event.target.value) }}>
      {!parameterId && <option value="">请选择参数</option>}
      {parameterId && !asset && <option value={parameterId}>当前参数不可用</option>}
      {choices.map(item => <option key={item.parameterId} value={item.parameterId}>{item.name}（{item.code}）</option>)}
    </select>
    {setDefault && <input aria-label={name + '未传值时使用的取值'} value={value} onChange={event => setDefault(event.target.value)}
      placeholder={asset?.default != null ? '未传值时用「' + formatParameterValue(asset.default, asset.shape) + '」' : '未传值时不过滤'} />}
    <RemoveButton name={'移除' + name + '取值'} onClick={remove} />
  </div>
}

/**
 * 接口数据集的入参过滤。每个入参一组，取值可以是固定值或参数，多个值按顺序合并：固定值在前，参数在后。
 * 固定值保存在 apiInputFilters；参数与其默认值保存在 apiInputParams，与已发布版本使用的格式一致。
 * 旧草稿写在 apiInputFilters 中的参数仍按原位置显示。
 */
function DatasetAPIInputFilters({ base, config, datasets, dataset, table, assets, localParameters, readOnly, label, change }: {
  base: string
  config: JsonObject
  datasets: SceneDataset[]
  dataset: SceneDataset
  table: SourceTable
  assets: ParameterAssetList
  localParameters: SceneLocalParameter[]
  readOnly: boolean
  label: string
  change: (config: JsonObject) => void
}) {
  const saved = useAllQueryInputs(base, table)
  const inputs = saved ?? table.queryInputs ?? []
  const filters = arrayValue<SceneDatasetAPIInputFilter>(dataset.apiInputFilters)
  // 已点「参数」但尚未选定是哪一个的入参，只记在页面上，选定后才写入草稿。
  const [choosing, setChoosing] = useState<string[]>([])
  const rows = [...new Set([...filters.map(item => item.input), ...parameterInputs(config, dataset), ...choosing])]
  const used = new Set(rows)
  const available = inputs.filter(input => !used.has(input))
  const stopChoosing = (input: string) => setChoosing(current => current.filter(item => item !== input))

  /** 写入一个入参的固定值与参数。没有固定值时不保留空的过滤项，除非该入参还没有任何取值。 */
  function store(input: string, values: SceneDatasetAPIInputValue[], ids: string[], { defaults, from = input, keepEmpty = false }: {
    defaults?: Record<string, string>; from?: string; keepEmpty?: boolean } = {}) {
    const entry = values.length || keepEmpty ? [{ input, values }] : []
    const exists = filters.some(item => item.input === from)
    const next = exists ? filters.flatMap(item => item.input === from ? entry : [item]) : [...filters, ...entry]
    const stored = dataset.apiInputParams?.find(item => item.input === from)?.defaults ?? {}
    change(withInputParameters(config, datasets, dataset, input, ids, defaults ?? stored, from, { filter: undefined, apiInputFilters: next.length ? next : undefined }))
  }

  return <section className="fields" aria-label={label + '的入参过滤'}>
    {Boolean(dataset.filter) && <Guidance tone="warning">
      此数据集使用接口数据源，已保存的筛选条件不会生效。请移除筛选条件，改在下方配置入参过滤。
    </Guidance>}
    <div className="inline-heading">
      <h4>入参过滤<HelpTip label="入参过滤说明" text={'取值可以是固定值，也可以是参数；选参数时由调用方传入。\n参数右侧可填写调用方未传值时采用的取值；留空则用参数自身的默认值，两者都没有时不传此入参。\n同一入参有多个取值时，固定值在前，参数依次接在后面。文本和数组可用英文逗号分隔，JSON 请填写完整对象或数组。'} /></h4>
      {!readOnly && !!available.length && <AddButton
        onClick={() => store(available[0], [{ fixed: '' }], [])}>添加入参过滤</AddButton>}
    </div>
    {!inputs.length && !rows.length
      ? saved === null ? <Loading label="正在读取数据源入参" />
        : <Guidance>请先在数据源的固定查询参数中补充可过滤的入参。</Guidance>
      : !rows.length && <Empty>还没有入参过滤。</Empty>}
    {rows.length > 0 && <>
      {assets.loading && <Loading label="正在读取参数列表" />}
      {assets.error != null && <div><strong>参数列表加载失败</strong><ErrorNotice error={assets.error} retry={assets.reload} /></div>}
      {!readOnly && assets.data?.length === 0 && <span className="muted">还没有可选的参数，可点击右上方「参数管理」新增。</span>}
    </>}
    {rows.map((input, index) => {
      const rowLabel = '过滤项 ' + (index + 1)
      const values = filters.find(item => item.input === input)?.values ?? noInputValues
      const ids = inputParameterIds(config, dataset, input)
      const defaults = dataset.apiInputParams?.find(item => item.input === input)?.defaults ?? {}
      const picking = choosing.includes(input)
      const taken = new Set([...ids, ...values.map(value => value.parameterId)])
      const choices = (current?: string) => (assets.data ?? []).filter(asset => asset.parameterId === current || !taken.has(asset.parameterId))
      return <div className="fields dataset-input-filter" key={input} role="group" aria-label={rowLabel}>
        <div className="control-row dataset-filter-heading">
          <Select label={rowLabel + '的入参'} value={input} disabled={readOnly}
            onChange={event => {
              const next = event.target.value
              setChoosing(current => current.map(item => item === input ? next : item))
              if (values.length || ids.length) store(next, values, ids, { from: input })
            }}>
            {!inputs.includes(input) && <option value={input}>{queryInputLabel(input)}（已不可用）</option>}
            {inputs.map(item => <option value={item} key={item} disabled={item !== input && used.has(item)}>
              {queryInputLabel(item)}
            </option>)}
          </Select>
          {!readOnly && <RemoveButton name={'移除' + rowLabel} onClick={() => { stopChoosing(input); store(input, [], []) }} />}
        </div>
        <small className="muted">{inputFormatHint(table.queryInputFormats?.[input])}</small>
        <DatasetFilterValues format={table.queryInputFormats?.[input]} values={values} assets={assets.data ?? []} localParameters={localParameters} label={rowLabel} readOnly={readOnly}
          hasParameters={ids.length > 0 || picking}
          change={next => store(input, next, ids, { keepEmpty: !ids.length && !picking })}
          pickParameter={next => {
            setChoosing(current => current.includes(input) ? current : [...current, input])
            if (next.length !== values.length) store(input, next, ids)
          }}>
        {ids.map((id, position) => <InputParameterRow key={id} parameterId={id} asset={assets.data?.find(asset => asset.parameterId === id)}
          choices={choices(id)} value={defaults[id] ?? ''} name={rowLabel + ' 第 ' + (values.length + position + 1) + ' 个'} readOnly={readOnly}
          choose={next => store(input, values, ids.map(item => item === id ? next : item))}
          setDefault={value => store(input, values, ids, { defaults: { ...defaults, [id]: value.trim() } })}
          useFixed={() => store(input, [...values, { fixed: '' }], ids.filter(item => item !== id))}
          remove={() => store(input, values, ids.filter(item => item !== id), { keepEmpty: !values.length && ids.length === 1 })} />)}
        {picking && !readOnly && <InputParameterRow parameterId="" choices={choices()} value="" name={rowLabel + ' 新增'} readOnly={false}
          choose={id => { stopChoosing(input); store(input, values, [...ids, id]) }}
          useFixed={() => { stopChoosing(input); store(input, [...values, { fixed: '' }], ids) }}
          remove={() => { stopChoosing(input); if (!values.length && !ids.length) store(input, [], []) }} />}
        </DatasetFilterValues>
      </div>
    })}
  </section>
}

/** 没有固定值的入参共用同一个空列表，避免每次渲染都被当作外部改动而重置输入中的内容。 */
const noInputValues: SceneDatasetAPIInputValue[] = []

/**
 * 直接从数据集目录选择数据集，无需先选数据源。
 * 候选为目录中全部已生效的业务数据集（跨来源），选中后由数据集自身带出所属来源；
 * 当前已绑定的物理标识或旧修订仍保留在候选中，供历史配置继续运行。
 */
function DatasetTargetField({ dataset, tables, table, readOnly, patch }: {
  dataset: SceneDataset
  tables: SourceTable[]
  table?: SourceTable
  readOnly: boolean
  patch: (fields: Partial<SceneDataset>) => void
}) {
  const [search, setSearch] = useState('')
  // 新选择只提供目录中已生效的业务定义；当前绑定无论是否最新都保留，避免历史配置被清空。
  const choices = tables.filter(item => item.assetKind && item.current ||
    item.tableId === dataset.tableId && (!dataset.sourceId || item.sourceId === dataset.sourceId))
  const term = search.trim().toLowerCase()
  const visible = choices.filter(item => item.tableId === dataset.tableId ||
    [item.name, item.assetCode, item.sourceName].some(value => value?.toLowerCase().includes(term)))
  /** 按数据集标识找到目录条目，同时写入其所属来源，保持 sourceId 与 tableId 一致。 */
  function choose(tableId: string) {
    const picked = choices.find(item => item.tableId === tableId)
    patch({ tableId, sourceId: picked?.sourceId ?? '' })
  }
  return <>
    {choices.length > 8 && <TextInput label="筛选可用数据集" type="search" placeholder="按名称、编码或来源筛选" value={search} onChange={e => setSearch(e.target.value)} />}
    <Select label="数据集" value={dataset.tableId} disabled={readOnly} required onChange={e => choose(e.target.value)}>
      <option value="">从数据集目录选择</option>
      {dataset.tableId && !table && <option value={dataset.tableId}>当前数据集不可用</option>}
      {visible.map(item => <option key={item.sourceId + '/' + item.tableId} value={item.tableId}>
        {item.name} · {item.assetCode || '历史绑定'}{item.assetKind && !item.current ? ' · 历史修订' : ''}{item.sourceName ? ' · ' + item.sourceName : ''}
      </option>)}
    </Select>
    {!readOnly && !choices.length && <Guidance>暂无可用数据集。请先在数据集目录建立定义。</Guidance>}
  </>
}

// Render each dataset with the filter editor appropriate for its dataset source.
export function SceneDatasets({ config, change, readOnly, tableResult, assets, base, loadFieldValues, manager }: SceneEditProps & {
  tableResult: { data?: SourceTable[]; loading: boolean; error?: unknown; reload: () => void }
  assets: ParameterAssetList
  base: string
  loadFieldValues?: DatasetValueLoader
  /** 参数管理入口。新增或修改参数后，本页可选的参数随即刷新。 */
  manager?: ReactNode
}) {
  const tables = tableResult.data ?? []
  const datasets = sceneDatasets(config, tables)
  const localParameters = arrayValue<SceneLocalParameter>(config.localParameters)
  const legacyTable = textValue(objectValue(config.dataScope).tableId)
  const update = (next: SceneDataset[]) => change(withSceneDatasets(config, next))
  const picker = useRef<HTMLDialogElement>(null)
  const pickerTitle = useId()
  const [batchSearch, setBatchSearch] = useState('')
  const [selectedBatchKeys, setSelectedBatchKeys] = useState<string[]>([])
  const [batchBusy, setBatchBusy] = useState(false)
  const [batchError, setBatchError] = useState<unknown>()
  const datasetId = () => 'ds_' + crypto.randomUUID().slice(0, 12)

  // 批量选择与单个选择遵循同一目录约束，不在编辑单元时自动登记物理表。直接列出全部数据集，可按名称、编码或来源查找。
  const selectable = tables.filter(t => t.assetKind && t.current)
  const batchPool = selectable
  // 业务数据集始终具备独立标识，无需在选取时登记物理关系。
  const batchKey = (item: SourceTable) => item.tableId
  const visibleBatchPool = batchPool.filter(item => !batchSearch.trim() || [item.name, item.assetCode, item.sourceName].some(v => v?.toLowerCase().includes(batchSearch.trim().toLowerCase())))

  // 从数据集详情进入新建单元时带上数据集，自动选入一次，无需再从清单中查找。
  const preset = useEffectEvent(() => {
    const wanted = new URLSearchParams(window.location.search).get('dataset')
    const table = wanted ? selectable.find(item => item.tableId === wanted) : undefined
    if (readOnly || !table || datasets.length) return
    update([{ datasetId: datasetId(), name: table.name, sourceId: table.sourceId, tableId: table.tableId }])
  })
  const presetReady = selectable.length > 0
  useEffect(() => { if (presetReady) preset() }, [presetReady])

  /** 打开批量选择时重新读取数据集清单，刚新建的数据集无需另点“刷新”即可出现。 */
  function openBatchPicker() {
    tableResult.reload()
    setSelectedBatchKeys([])
    setBatchSearch('')
    setBatchError(undefined)
    picker.current?.showModal()
  }


  async function confirmBatchAdd() {
    if (!selectedBatchKeys.length || batchBusy) return
    const chosen = selectable.filter(item => selectedBatchKeys.includes(batchKey(item)))
    const readyTables: SourceTable[] = chosen.filter(item => !!item.tableId)
    setBatchBusy(true)
    setBatchError(undefined)
    try {
      picker.current?.close()
      update([...datasets, ...readyTables.map(t => ({
        datasetId: datasetId(), name: t.name, sourceId: t.sourceId, tableId: t.tableId,
      }))])
    } catch (err) {
      setBatchError(err)
    } finally {
      setBatchBusy(false)
    }
  }

  return <>
    <Card icon={Database} title="数据集设置" help={datasets.length > 0 ? '别名为数据集在范围内展示的名称，留空时使用数据集名称。新选择只显示数据集目录中的最新修订，已有绑定保持原版本。' : undefined} actions={!readOnly && <>
      {datasets.length > 0 && manager}
      {selectable.length > 0 && <Button onClick={openBatchPicker}>批量选择数据集</Button>}
    </>}>
    <div className="fields">
      {tableResult.loading && !tables.length && <Loading label="正在读取可用数据集" />}
      <ErrorNotice error={tableResult.error} retry={tableResult.reload} />
      {!readOnly && <dialog className="dialog dialog-panes" ref={picker} aria-labelledby={pickerTitle}>
        <DialogHeading id={pickerTitle}>批量添加数据集</DialogHeading>
        <div className="fields dialog-body">
          <div className="field-grid">
          {selectable.length > 5 && <TextInput label="筛选数据集" type="search" placeholder="按名称、编码或来源筛选" value={batchSearch} autoFocus
            onChange={e => setBatchSearch(e.target.value)} />}
          </div>
          {tableResult.loading ? <Loading label="正在读取数据集清单" /> : visibleBatchPool.length > 0 ? <>
            <div className="control-row">
              <Button onClick={() => setSelectedBatchKeys([...new Set([...selectedBatchKeys, ...visibleBatchPool.map(batchKey)])])}
                disabled={visibleBatchPool.every(t => selectedBatchKeys.includes(batchKey(t)))}>全选当前列表</Button>
              {selectedBatchKeys.length > 0 && <Button onClick={() => setSelectedBatchKeys([])}>清空选择</Button>}
              <span className="muted" role="status">已选 {selectedBatchKeys.length} 个数据集</span>
            </div>
            <div className="choice-grid dataset-batch-picker">
              {visibleBatchPool.map(item => {
                const k = batchKey(item)
                return <label className="check" key={k}>
                  <input type="checkbox" checked={selectedBatchKeys.includes(k)} onChange={event => {
                    setSelectedBatchKeys(current => event.target.checked ? [...current, k] : current.filter(id => id !== k))
                  }} />
                  <span>{item.name || item.table || item.tableId}<small className="subline">{item.assetCode} · v{item.metadataRevision} · {item.sourceName}</small></span>
                </label>
              })}
            </div>
          </> : <Empty kind="filter">没有匹配的数据集，请换个名称、编码或来源。</Empty>}
          <ErrorNotice error={batchError} />
        </div>
        <div className="dialog-actions">
          <Button disabled={batchBusy} onClick={() => picker.current?.close()}>取消</Button>
          <Button primary busy={batchBusy} disabled={!selectedBatchKeys.length} onClick={() => void confirmBatchAdd()}>
            {batchBusy ? '正在加载字段…' : '添加所选数据集'}
          </Button>
        </div>
      </dialog>}
      {datasets.length === 0 ? !tableResult.loading && !tableResult.error && <Empty>{readOnly ? '未配置数据集。'
        : selectable.length ? '数据集会在「规则配置」中随规则自动加入；也可以点击「批量选择数据集」直接选取。'
        : '暂无可用数据集，请先在数据集目录中新建。'}</Empty>
        : <div className="adaptive-grid scene-dataset-grid">{datasets.map((dataset, index) => {
        const table = tables.find(item => item.tableId === dataset.tableId && (!dataset.sourceId || item.sourceId === dataset.sourceId))
        const available = new Set(table?.fields?.map(field => field.fieldId))
        const missing = table ? [...new Set(filterFields(dataset.filter))].filter(field => !available.has(field)) : []
        const legacy = index === 0 && !!legacyTable && dataset.tableId === legacyTable
        const apiTable = isAPITable(table)
        const filterContext = { value: dataset.filter, fields: table?.fields ?? [], bindings: legacy ? arrayValue<JsonObject>(config.parameterBindings) : [] }
        const name = '数据集 ' + (index + 1)
        const alias = datasetAlias(dataset)
        const patch = (fields: Partial<SceneDataset>) => update(datasets.map((item, position) => position === index ? { ...item, ...fields } : item))
        // 别名常由原数据集名称带入。改选数据集时，别名若只是某个数据集的原名称就一并清除，避免仍显示成旧数据集；自定义的别名保留。
        // 唯一键引用原数据集的字段，改选后一并清除。
        const patchTarget = (fields: Partial<SceneDataset>) => patch('tableId' in fields && fields.tableId !== dataset.tableId
          ? { ...fields, uniqueKey: undefined, ...(tables.some(item => item.name === alias) ? { name: undefined } : {}) } : fields)
        const misleading = !!table && !!alias && alias !== table.name && tables.some(item => item.tableId !== table.tableId && item.name === alias)
        // 参数条件与固定条件分两处保存，这里一次写入，条件切换取值方式时草稿始终完整。
        const parameters = datasetConditionParameters({ base, config, dataset, table, assets: assets.data ?? [], readOnly,
          legacy: legacy || !Array.isArray(config.datasets),
          commit: (filter, unifiedParameterBindings) => change(withSceneDatasets({ ...config, unifiedParameterBindings },
            datasets.map((item, position) => position === index ? { ...item, filter } : item))) })
        return <section className="editor-item" data-wide={Boolean(dataset.filter) || parameters.items.length > 0 || undefined} key={dataset.datasetId}>
          <div className="inline-heading"><h3>{name}{alias && <small className="subline">{alias}</small>}</h3>{!readOnly && <RemoveButton name={'移除' + name} onClick={() => update(datasets.filter((_, position) => position !== index))} />}</div>
          <TextInput label={name + '的别名'} value={dataset.name ?? ''} maxLength={maxDatasetAliasLength} placeholder={table?.name || '例如：工单明细'} readOnly={readOnly}
            hint={'留空时使用数据集原名称，最多 ' + maxDatasetAliasLength + ' 个字符'}
            onChange={event => patch({ name: event.target.value.trim() ? event.target.value : undefined })} />
          {misleading && <Guidance tone="warning">别名与另一个数据集「{alias}」同名，实际引用的是「{table.name}」。{!readOnly && <> <Button className="compact-button" onClick={() => patch({ name: undefined })}>改用原名称</Button></>}</Guidance>}
          <DatasetTargetField dataset={dataset}
            tables={tables} table={table} readOnly={readOnly} patch={patchTarget} />
          {missing.length > 0 && <ErrorNotice error={new Error('当前数据集缺少筛选条件引用的字段，请更新筛选条件。')} />}
          {!!table?.fields?.length && <DatasetUniqueKey label={name} fields={table.fields} value={dataset.uniqueKey ?? []} readOnly={readOnly}
            change={uniqueKey => patch({ uniqueKey: uniqueKey.length ? uniqueKey : undefined })} />}
          {apiTable && table ? <DatasetAPIInputFilters base={base} config={config} datasets={datasets} dataset={dataset} table={table} assets={assets} localParameters={localParameters} readOnly={readOnly} label={name}
            change={change} />
            : (Boolean(dataset.filter) || !!table?.fields?.length || parameters.items.length > 0) && <DatasetCondition tableId={table?.tableId} loadFieldValues={loadFieldValues}
            {...filterContext} connectorType={table?.connectorType} allowParameter={legacy} parameters={parameters} localParameters={localParameters} readOnly={readOnly} change={filter => patch({ filter })} />}
        </section>
      })}</div>}
    </div>
    </Card>
  </>
}

/** 平台为接口数据追加的行号，不是业务字段，不能作唯一键。 */
const platformRowKey = '__rulehub_row_key'

/** 指定数据集的唯一键：折叠时显示当前选择，展开后勾选字段。 */
function DatasetUniqueKey({ label, fields, value, readOnly, change }: {
  label: string; fields: NonNullable<SourceTable['fields']>; value: string[]; readOnly: boolean; change: (next: string[]) => void
}) {
  const choices = fields.filter(field => field.fieldId !== platformRowKey)
  const text = (field: (typeof fields)[number]) => field.label || field.alias || field.columnName || field.fieldId
  const chosen = value.map(id => { const field = fields.find(item => item.fieldId === id); return field ? text(field) : '已移除字段 ' + id })
  const missing = value.filter(id => !choices.some(field => field.fieldId === id))
  return <details className="rule-flow-disclosure">
    <summary>唯一键 · {chosen.length ? chosen.join('、') : '编排前自动锁定'}</summary>
    <fieldset className="management-options" disabled={readOnly}>
      <legend className="field-label"><span>{label}的唯一键</span><HelpTip label="唯一键说明"
        text={'选择合起来只对应一行的字段，例如「组织、产业、月份」。编排前会用实际数据核实，关联与同比环比都须包含它。\n留空时平台自动锁定：优先用数据库主键，否则取全部维度字段。'} /></legend>
      <div className="choice-grid">
        {choices.map(field => <label className="check" key={field.fieldId}>
          <input type="checkbox" checked={value.includes(field.fieldId)}
            onChange={event => change(event.target.checked ? [...value, field.fieldId] : value.filter(id => id !== field.fieldId))} />
          <span>{text(field)}</span>
        </label>)}
        {missing.map(id => <label className="check" key={id}>
          <input type="checkbox" checked onChange={() => change(value.filter(item => item !== id))} /><span>已移除字段 {id}</span>
        </label>)}
      </div>
    </fieldset>
  </details>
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

  if (readOnly) return <div className="rule-dataset-scope"><small>作用范围</small><DatasetChips scope={scope} names={names} /></div>
  return <div className="control-row rule-dataset-scope" data-control-size="small">
    <Button className="compact-button" aria-haspopup="dialog" aria-label={label + '的数据集'} onClick={() => {
      setSelection({ datasetIds: bound, excludedDatasetIds: excluded })
      setMode('bind')
      dialog.current?.showModal()
    }}>数据集</Button>
    <DatasetChips scope={scope} names={names} />
    {actions}
    <dialog className="dialog" ref={dialog} aria-labelledby={titleId} aria-describedby={titleId + '-description'}>
      <DialogHeading id={titleId}>{label}的数据集</DialogHeading>
      <p id={titleId + '-description'} className="muted">规则未绑定任何数据集时对全部数据集生效，排除优先。</p>
      <div className="route-tabs dataset-mode" role="group" aria-label="数据集操作">
        <Button aria-pressed={mode === 'bind'} primary={mode === 'bind'} onClick={() => setMode('bind')}>添加</Button>
        <Button aria-pressed={mode === 'exclude'} primary={mode === 'exclude'} onClick={() => setMode('exclude')}>排除</Button>
      </div>
      {choices.length > 0 ? <fieldset className="rule-dataset-options choice-grid">
        <legend>{mode === 'bind' ? '要添加的数据集' : '要排除的数据集'}</legend>
        {choices.map(([id, name]) => <label className="check" key={id}>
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

/**
 * 逻辑或样式规则草稿的列表：每条规则一项，先逐个列出作用的数据集胶囊，再显示规则内容（单行截断）与删除图标；
 * 数据集较多、同一行放不下时，规则内容换到下一行。
 * 点击一行打开对话框查看全文并修改（启用、数据集、优先级、复制）；新建规则同样在对话框中填写，
 * 确认后才加入列表。列表越靠前优先级越高，可拖动行调整。request 由修改建议发出：打开对应草稿的对话框并填入参考写法。
 */
export function SceneAgentRules({ config, change, readOnly, style, savedConfig, draft, tables, openDataScope, request }: SceneEditProps & {
  request?: DraftRequest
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
  const [dropTarget, setDropTarget] = useState<number | null>(null)
  // 正在编辑的规则：index 为 -1 表示新建。对话框改动只作用于这份副本，确认后才写回列表。
  // original 是填入参考写法前的原文，在对话框中对照显示。
  const [editing, setEditing] = useState<{ index: number; rule: JsonObject; priority: number; original?: string }>()
  const dragging = useRef<number | null>(null)
  const list = useRef<HTMLOListElement>(null)
  useListMotion(list, ':scope > li')
  // Keep the stored polish on the form so reverting a rule edit restores it.
  // The flow hides it while the rules differ and drops it when those edits are saved.
  const update = (next: JsonObject[]) => change({ ...config, [key]: withListPriority(next) })
  const moveRule = (from: number, to: number) => {
    if (from === to || to < 0 || to >= rules.length) return
    const sorted = [...rules]
    sorted.splice(to, 0, ...sorted.splice(from, 1))
    update(sorted)
  }
  const newRule = (): JsonObject => ({ ruleId: (style ? 'style_' : 'logic_') + crypto.randomUUID().slice(0, 12), name, type: 'other', enabled: true, instruction: '' })
  // 从修改建议打开：修改时用参考写法替换对话框中的文字，新增时连同适用的数据集一起填好；确认后才写回草稿。
  const openRequest = useEffectEvent((next: DraftRequest) => {
    if (next.style !== style || readOnly) return
    const index = next.ruleId ? rules.findIndex(rule => rule.ruleId === next.ruleId) : -1
    if (next.ruleId && index < 0) return
    const base = index < 0 ? newRule() : structuredClone(rules[index])
    const rule = { ...base, ...(next.instruction ? { instruction: next.instruction, name: defaultRuleName(next.instruction, name) } : {}),
      ...(index < 0 && next.datasetIds?.length ? { datasetIds: next.datasetIds } : {}) }
    setEditing({ index, rule, priority: index < 0 ? rules.length : index,
      original: index >= 0 && next.instruction ? textValue(base.instruction) : undefined })
  })
  useEffect(() => { if (request) openRequest(request) }, [request])
  /** 确认对话框：新建时追加到指定优先级，修改时替换原规则并按所选优先级移动。 */
  const applyEditing = () => {
    if (!editing) return
    const next = editing.index < 0 ? [...rules, editing.rule] : rules.map((item, position) => position === editing.index ? editing.rule : item)
    const from = editing.index < 0 ? next.length - 1 : editing.index
    const to = Math.min(editing.priority, next.length - 1)
    next.splice(to, 0, ...next.splice(from, 1))
    update(next)
    setEditing(undefined)
  }
  return <section className="fields rule-draft-panel" aria-labelledby={titleId}>
    <div className="inline-heading rule-draft-heading">
      <h3 id={titleId}>{label}<HelpTip label={label + '说明'} text="列表越靠前，优先级越高；点击一行查看全文并修改，拖动行可调整优先级。" /></h3>
      {!readOnly && <div className="actions">
        <AddButton onClick={() => setEditing({ index: -1, rule: newRule(), priority: rules.length })}>添加{label}</AddButton>
      </div>}
    </div>
    {!rules.length ? <Empty>还没有{label}。</Empty> : <ol ref={list} className="rule-draft-rows" aria-label={label + '列表'}>
      {rules.map((rule, index) => {
        const rid = textValue(rule.ruleId) || String(index)
        const rowLabel = label + ' ' + (index + 1)
        const instruction = textValue(rule.instruction)
        return <li key={rid} className="rule-draft-row" data-disabled={rule.enabled !== true || undefined}
          data-drop-target={dropTarget === index && dragging.current !== index || undefined}
          draggable={!readOnly && rules.length > 1}
          onDragStart={event => {
            dragging.current = index
            event.dataTransfer.effectAllowed = 'move'
            event.dataTransfer.setData('text/plain', rowLabel)
          }}
          onDragEnd={() => { dragging.current = null; setDropTarget(null) }}
          onDragOver={event => {
            if (dragging.current === null || readOnly) return
            event.preventDefault()
            event.dataTransfer.dropEffect = 'move'
            setDropTarget(index)
          }}
          onDragLeave={event => {
            if (event.relatedTarget instanceof Node && event.currentTarget.contains(event.relatedTarget)) return
            setDropTarget(current => current === index ? null : current)
          }}
          onDrop={event => {
            if (dragging.current === null || readOnly) return
            event.preventDefault()
            moveRule(dragging.current, index)
            dragging.current = null
            setDropTarget(null)
          }}>
          <button type="button" className="rule-draft-open" aria-label={(readOnly ? '查看' : '编辑') + rowLabel}
            title={instruction || undefined} onClick={() => setEditing({ index, rule: structuredClone(rule), priority: index })}>
            <DatasetChips scope={rule as RuleDatasetScope} names={datasetNames} />
            <span className="rule-draft-text">{instruction || '（尚未填写内容）'}</span>
            {rule.enabled !== true && <Badge>已停用</Badge>}
          </button>
          {!readOnly && <RemoveButton name={'移除' + rowLabel} onClick={() => update(rules.filter((_, position) => position !== index))} />}
        </li>
      })}
    </ol>}
    {editing && <RuleDraftDialog key={editing.index + ':' + textValue(editing.rule.ruleId)}
      title={editing.index < 0 ? '添加' + label : label + ' ' + (editing.index + 1)}
      fieldLabel={label + ' ' + (editing.index < 0 ? rules.length + 1 : editing.index + 1)}
      isNew={editing.index < 0} original={editing.original} readOnly={readOnly} rule={editing.rule} priority={editing.priority}
      positions={editing.index < 0 ? rules.length + 1 : rules.length} names={datasetNames} openDataScope={openDataScope}
      onChange={(rule, priority) => setEditing(current => current && {
        ...current, priority,
        // 页面不再单独编辑规则名称，名称始终取自规则内容（过长截断），避免旧名称与内容不一致。
        rule: { ...rule, name: defaultRuleName(textValue(rule.instruction), name) },
      })}
      onCopy={editing.index < 0 ? undefined : () => {
        const copy = { ...structuredClone(editing.rule), ruleId: newRule().ruleId }
        update([...rules.slice(0, editing.index + 1), copy, ...rules.slice(editing.index + 1)])
        setEditing(undefined)
      }}
      onApply={applyEditing} onClose={() => setEditing(undefined)} />}
  </section>
}

/** 规则草稿对话框：显示规则全文，支持修改内容、启用、作用的数据集和优先级；新建与修改共用。 */
function RuleDraftDialog({ title, fieldLabel, isNew, original, readOnly, rule, priority, positions, names, openDataScope, onChange, onCopy, onApply, onClose }: {
  title: string
  fieldLabel: string
  isNew: boolean
  /** 填入参考写法时的原文；有值时显示在输入框下方供对照。 */
  original?: string
  readOnly: boolean
  rule: JsonObject
  priority: number
  positions: number
  names: Map<string, string>
  openDataScope?: () => void
  onChange: (rule: JsonObject, priority: number) => void
  onCopy?: () => void
  onApply: () => void
  onClose: () => void
}) {
  const dialog = useRef<HTMLDialogElement>(null)
  const titleId = useId()
  useEffect(() => {
    const node = dialog.current
    if (!node || node.open) return
    node.showModal()
    // showModal 会把焦点放到第一个控件（关闭按钮），这里移到输入框，打开即可填写。
    node.querySelector('textarea')?.focus()
  }, [])
  const instruction = textValue(rule.instruction)
  // React 会把内层「数据集」对话框的 close 事件沿组件树传上来，只处理本对话框自己的关闭。
  return <dialog className="dialog rule-draft-dialog" ref={dialog} aria-labelledby={titleId}
    onClose={event => { if (event.target === event.currentTarget) onClose() }}>
    <DialogHeading id={titleId}>{title}</DialogHeading>
    <TextArea label={fieldLabel} value={instruction} rows={8} required readOnly={readOnly}
      onChange={event => onChange({ ...rule, instruction: event.target.value }, priority)} />
    {original && <Guidance><strong>已填入参考写法，点击「确定」后替换原文。</strong><p className="rule-draft-original">原文：{original}</p></Guidance>}
    {!readOnly && <div className="control-row rule-draft-options">
      <label className="check"><input type="checkbox" checked={rule.enabled === true}
        onChange={event => onChange({ ...rule, enabled: event.target.checked }, priority)} />启用</label>
      {positions > 1 && <select aria-label={fieldLabel + '优先级序号'} value={priority} onChange={event => onChange(rule, Number(event.target.value))}>
        {Array.from({ length: positions }, (_, pos) => <option key={pos} value={pos}>优先级 #{pos + 1}</option>)}
      </select>}
    </div>}
    <RuleDatasetPicker rule={rule} label={fieldLabel} names={names} readOnly={readOnly}
      openDataScope={openDataScope && (() => { dialog.current?.close(); openDataScope() })} change={next => onChange(next, priority)} />
    <div className="dialog-actions">
      {onCopy && !readOnly && <Button onClick={onCopy}>复制为新规则</Button>}
      <Button onClick={() => dialog.current?.close()}>{readOnly ? '关闭' : '取消'}</Button>
      {!readOnly && <Button primary disabled={!instruction.trim()} onClick={() => { onApply(); dialog.current?.close() }}>{isNew ? '添加' : '确定'}</Button>}
    </div>
  </dialog>
}
