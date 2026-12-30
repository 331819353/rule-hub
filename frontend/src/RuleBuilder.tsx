import { duration, useListMotion } from './Motion'
import { Calculator, Check, ChevronDown, ChevronUp, Copy, Database, Gauge, Plus, Shapes, ShieldAlert, Tags, Workflow, X, type LucideIcon } from 'lucide-react'
import { useEffect, useId, useMemo, useRef, useState, type ReactNode } from 'react'
import { admin, arrayValue, objectValue, textValue, type Field, type Issue, type JsonObject, type SourceTable } from './api'
import { DatasetPicker, type DatasetChoice } from './DatasetPicker'
import { ChainFlowDiagram, type ChainFlow } from './ProcessingChains'
import { sceneDatasetNames, sceneDatasets, withSceneDatasets, type SceneDataset, type SceneEditProps } from './SceneFields'
import { unitParameterBindings } from './parameterAssetConfig'
import { AddButton, Badge, Button, Empty, ErrorNotice, Guidance, HelpTip, Loading, OrderButtons, RemoveButton, Segmented } from './ui'

/**
 * 业务规则配置：先选一类模板（分类、标签、风险、阈值、评分、条件表达式），再逐项点选，不写自然语言。一条规则产出一份结果。
 *
 * 各类模板共用同一个顺序：数据 → 过滤 → 对象 → 指标 → 判断；只有「判断」随模板变化。关联数据集、期间与排序收在「更多设置」中。
 * 列表中一次只展开一条规则，其余显示由平台生成的一句话说明。
 * 规则保存后由后台确定性地映射为算子链路（见服务端 structured_rules.go），页面在保存前即可看到映射结果。
 *
 * 规则是配置的入口：数据集在规则句式中直接从数据集目录选取，选中即加入分析单元，不需要事先到别处绑定；
 * 不再被任何规则使用、也没有单独设置过的数据集随之移出。筛选、唯一键与接口入参等属于数据集的进阶设置，按需再调整。
 */

/** 字段在规则中的角色：维度用于分组，指标用于聚合与数值比较，属性用于逐行判断。 */
export type FieldRole = 'dimension' | 'metric' | 'attribute'
/** 一条结构化规则，字段含义与服务端 engine.StructuredRule 一致。 */
type Subject = { aggregation?: string; fieldId: string; where?: TermGroup; operator?: string; rightFieldId?: string; rightWhere?: TermGroup
  /** 运算的第二项是固定数值时填写，与 rightFieldId 二选一，例如 成本 × 10000。 */
  rightValue?: unknown }
/** 动态基准：与另一个指标或字段比较（ref），或与全部结果的平均、最大、最小值比较；within 限定在同一维度取值内统计，factor 是倍数。 */
type Base = { type: string; ref?: string; within?: string; factor?: number }
/** 规则关联的另一个数据集，以及两边的对应字段。它的字段以「rel:数据集:字段」引用。 */
type Related = { datasetId: string; keys?: { left: string; right: string }[] }
/** 一个条件：ref 是字段标识，或「metric:指标标识」。 */
type Term = { ref: string; operator: string; value?: unknown; upper?: unknown; base?: Base; count?: number; format?: string
  /** 不为空时这一项是括号：括号内的条件先按自己的「且」「或」得出结果，再与外层组合。 */
  group?: TermGroup }
/** 一组条件：match 为 any 时满足任一即可。 */
type TermGroup = { match?: string; conditions: Term[] }
/** 括号最多嵌套的层数，与服务端一致。 */
const maxBrackets = 2

/** 条件组中的全部条件，括号展开为其中的条件。 */
function leaves(group?: TermGroup): Term[] {
  return (group?.conditions ?? []).flatMap(term => term.group ? leaves(term.group) : [term])
}

type Metric = Subject & { metricId: string; name?: string; transform?: string }
type ResultFilter = TermGroup & { action: string }
type TagCase = TermGroup & { value: string }
type Tag = { label: string; cases: TagCase[]; default?: string }
/** 评分项：满足条件时计入分值，负数为扣分。 */
type ScoreItem = TermGroup & { name?: string; points: number }
type Scoring = { label?: string; base?: number; items: ScoreItem[] }
type SortItem = { ref: string; direction?: string }
/** 数据集上的一条业务规则：按模板填写评分、取舍与标记，与同一数据集的其他规则写入同一份结果。 */
type Part = { partId: string; name?: string; disabled?: boolean; template?: Template; filters?: ResultFilter[]; tags?: Tag[]; hitsOnly?: boolean; scoring?: Scoring }
/** 一个数据集的规则配置，产出一份结果：对象、指标、排序与输出由各条业务规则（parts）共用，规则从上到下依次执行。 */
export type StructuredRule = {
  ruleId: string
  /** 结果字段的先后与取舍；为空时全部输出，没有列出的字段排在最后并照常输出。 */
  outputs?: { ref: string; hidden?: boolean }[]
  enabled: boolean
  datasetId: string
  related?: Related[]
  /** analysis：由子句组成的分析规则；trend：趋势判断。早期的单句规则没有类型，读取时归入这两类。 */
  kind?: 'analysis' | 'trend'
  /** 作者选择的业务规则模板；为空时按内容推断。 */
  template?: Template
  parts?: Part[]
  name?: string
  scope?: TermGroup
  dimensions?: string[]
  periodFieldId?: string
  metrics?: Metric[]
  filters?: ResultFilter[]
  tags?: Tag[]
  /** 只留下命中任一标记分支的结果。 */
  hitsOnly?: boolean
  scoring?: Scoring
  sort?: SortItem[]
  limit?: number
  // 以下三项只用于趋势判断。
  subject?: Subject
  condition?: { operator: string; value?: unknown; upper?: unknown; periodFieldId?: string; periods?: number }
  action?: { type: string; label?: string }
}
/** 服务端返回的映射结果：各规则的文字与链路编号、流程说明，以及无法映射的规则与原因。 */
/** 结果的一个字段：ref 是字段标识、「metric:指标标识」或「column:列名」；hidden 表示不输出。 */
type OutputColumn = { ref: string; name: string; hidden?: boolean }
type RuleMapping = { rules: { ruleId: string; ref?: string; sentence?: string; columns?: OutputColumn[] }[]; flow: ChainFlow; issues: Issue[] }

/** 规则可用的字段：本数据集的字段，以及关联数据集的字段（group 为其数据集名称，fieldId 为完整引用）。 */
type RuleField = Field & { group?: string; plainName?: string }
type LoadValues = (fieldId: string, signal: AbortSignal) => Promise<unknown[]>

const roleLabels: Record<FieldRole, string> = { dimension: '维度', metric: '指标', attribute: '属性' }
const roleOrder: FieldRole[] = ['dimension', 'metric', 'attribute']
const aggregations: [string, string][] = [['', '逐行（不汇总）'], ['sum', '合计'], ['avg', '平均值'], ['max', '最大值'], ['min', '最小值'], ['count', '计数'], ['count_distinct', '去重计数']]
const transforms: [string, string][] = [['', '原值'], ['share', '占全部的比例'], ['rank', '排名'], ['cumulative', '累计'], ['mom', '环比'], ['yoy', '同比']]
/** 各种变换在下拉中的说明。 */
const transformHints: Record<string, string> = { share: '每个对象占合计的百分比', rank: '从高到低的名次', cumulative: '从首期累加到当期', mom: '与上一期相比', yoy: '与去年同期相比' }
const periodTransforms = new Set(['cumulative', 'mom', 'yoy'])
const metricPrefix = 'metric:'
/** 运算第二项下拉框中代表「固定数值」的选项值，不写入配置。 */
const constantOption = 'constant:'
const arithmetic: [string, string][] = [['', '＋ 运算'], ['/', '÷ 除以'], ['-', '− 减去'], ['+', '＋ 加上'], ['*', '× 乘以']]
const actions: [string, string][] = [['keep', '保留'], ['drop', '过滤'], ['tag', '标记为']]
/** 条件分组：数值比较、文字与空值、排名、趋势。趋势只适用于聚合后的数值。 */
const conditionGroups: { label: string; items: [string, string][] }[] = [
  { label: '比较', items: [['gt', '超过'], ['gte', '不低于'], ['lt', '低于'], ['lte', '不超过'], ['eq', '等于'], ['ne', '不等于'], ['between', '介于']] },
  { label: '取值', items: [['in', '属于'], ['not_in', '不属于'], ['contains', '包含'], ['is_null', '为空'], ['is_not_null', '不为空']] },
  { label: '排名', items: [['top', '排名前'], ['bottom', '排名后']] },
  { label: '时间', items: [['within', '在时间范围']] },
  { label: '趋势', items: [['rising', '持续增长'], ['falling', '持续下降']] },
]
const numericTypes = new Set(['integer', 'decimal'])
const trendOperators = new Set(['rising', 'falling'])
const rankOperators = new Set(['top', 'bottom'])
const listOperators = new Set(['in', 'not_in'])
const valuelessOperators = new Set(['is_null', 'is_not_null', 'rising', 'falling'])
const magnitudeOperators = new Set(['gt', 'gte', 'lt', 'lte', 'between'])
/** 可以与平均值、另一个指标等动态基准比较的条件。 */
const baseOperators = new Set(['gt', 'gte', 'lt', 'lte', 'eq', 'ne'])
const baseLabels: Record<string, string> = { avg: '平均值', max: '最大值', min: '最小值' }
const relatedPrefix = 'rel:'
/** 相对时间范围，与服务端 engine.RelativeRanges 一致；unit 是边界的粒度，counted 表示需要填写数量。 */
const timeRanges: { value: string; label: string; unit: 'day' | 'month' | 'year'; counted?: boolean }[] = [
  { value: 'today', label: '今天', unit: 'day' }, { value: 'yesterday', label: '昨天', unit: 'day' },
  { value: 'this_week', label: '本周', unit: 'day' }, { value: 'last_week', label: '上周', unit: 'day' },
  { value: 'last_days', label: '最近几天', unit: 'day', counted: true },
  { value: 'this_month', label: '本月', unit: 'month' }, { value: 'last_month', label: '上月', unit: 'month' },
  { value: 'last_months', label: '最近几个月', unit: 'month', counted: true },
  { value: 'this_quarter', label: '本季度', unit: 'month' }, { value: 'last_quarter', label: '上季度', unit: 'month' },
  { value: 'this_year', label: '今年', unit: 'year' }, { value: 'last_year', label: '去年', unit: 'year' },
]
/** 文字或整数字段中日期的写法；按顺序匹配，unit 是能表示的最细粒度。 */
const dateFormats: { value: string; pattern: RegExp; unit: 'day' | 'month' | 'year' }[] = [
  { value: '', pattern: /^(19|20)\d{2}-\d{2}-\d{2}/, unit: 'day' }, { value: 'month', pattern: /^(19|20)\d{2}-\d{2}$/, unit: 'month' },
  { value: 'compact', pattern: /^(19|20)\d{2}(0[1-9]|1[0-2])([0-2]\d|3[01])$/, unit: 'day' }, { value: 'compact_month', pattern: /^(19|20)\d{2}(0[1-9]|1[0-2])$/, unit: 'month' },
  { value: 'slash', pattern: /^(19|20)\d{2}\/\d{2}\/\d{2}/, unit: 'day' }, { value: 'year', pattern: /^(19|20)\d{2}$/, unit: 'year' },
]
const unitRank = { day: 0, month: 1, year: 2 }

/** 从数据的实际取值识别日期写法；取值不全是同一种日期写法时不是日期字段，返回 undefined。 */
function detectDateFormat(values: string[]) {
  return values.length ? dateFormats.find(format => values.every(value => format.pattern.test(value))) : undefined
}

/** 字段所属的关联数据集标识，本数据集的字段为空。 */
function relatedId(ref?: string) {
  return ref?.startsWith(relatedPrefix) ? ref.slice(relatedPrefix.length).split(':')[0] : ''
}

/** 分析单元是否以点选方式配置规则。 */
export function isStructured(config?: JsonObject) {
  return config?.ruleMode === 'structured'
}

/** 表单中的结构化规则。 */
export function structuredRules(config?: JsonObject) {
  return arrayValue<StructuredRule>(config?.structuredRules)
}

/** 字段的显示名称，与服务端步骤中使用的名称一致。 */
function fieldName(field: Field) {
  return field.alias || field.fieldId
}

/**
 * 按字段类型推断角色：数值为指标，布尔与列表为属性，其余（文字、日期）为维度。
 * 结果表的文字列多为分类，可直接用于分组；编号、名称等不用于分组的字段可在「字段角色」中改为属性。
 */
function defaultRole(field: Field): FieldRole {
  if (numericTypes.has(field.type)) return 'metric'
  return field.type === 'boolean' || field.type === 'stringList' ? 'attribute' : 'dimension'
}

/** 规则映射请求只与规则、数据集和字段角色无关的内容有关：名称、设计思路等改动不重新请求。 */
function mappingKey(config: JsonObject) {
  return JSON.stringify([config.structuredRules, config.datasets, config.dataScope])
}

/** 请求当前表单映射出的算子链路；规则或数据集变化后延迟片刻再请求，避免逐次点选都发起请求。 */
function useRuleMapping(base: string, csrf: string, config: JsonObject, active: boolean) {
  const key = active ? mappingKey(config) : ''
  const [state, setState] = useState<{ key: string; data?: RuleMapping; error?: unknown }>()
  useEffect(() => {
    if (!key) return
    const controller = new AbortController()
    const timer = window.setTimeout(() => {
      // 映射只需要规则与数据集；其余内容不发送，避免未保存的无关改动影响结果。
      const body = { config: { name: textValue(config.name) || '分析单元', description: '', analysisNotes: [], tags: [], dataScope: config.dataScope ?? {},
        parameterBindings: [], derivedFields: [], columns: [], logicRules: [], styleRules: [],
        ...(config.datasets ? { datasets: config.datasets } : {}), localParameters: config.localParameters,
        ruleMode: 'structured', structuredRules: config.structuredRules } }
      admin<RuleMapping>(base + '/structured-rules/mapping', { method: 'POST', csrf, body, signal: controller.signal })
        .then(data => setState({ key, data }))
        .catch(error => { if (!controller.signal.aborted) setState({ key, error }) })
    }, 350)
    return () => { window.clearTimeout(timer); controller.abort() }
    // config 的其余内容不影响映射，只在 key 变化时重新请求。
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [base, csrf, key])
  return { mapping: state?.data, error: state?.key === key ? state.error : undefined, loading: !!key && state?.key !== key }
}

/** 句式中的一个点选项：外观是胶囊的下拉框，tone 决定颜色（维度、指标、属性、条件、动作）。 */
function Token({ label, value, onChange, tone, disabled, children, invalid }: {
  label: string; value: string; onChange: (value: string) => void; tone?: string; disabled?: boolean; children: ReactNode; invalid?: boolean
}) {
  return <span className="rule-token" data-tone={tone} data-empty={!value || undefined} data-invalid={invalid || undefined}>
    <select aria-label={label} value={value} disabled={disabled} onChange={event => onChange(event.target.value)}>{children}</select>
  </span>
}

/** 句式中的一个填写项：比较值、名次或标记名称。list 指向可选取值的清单，填写时可以直接点选。 */
function TokenInput({ label, value, onChange, disabled, placeholder, numeric, width = 7, list }: {
  label: string; value: string; onChange: (value: string) => void; disabled?: boolean; placeholder?: string; numeric?: boolean; width?: number; list?: string
}) {
  return <input className="rule-token-input" aria-label={label} value={value} disabled={disabled} placeholder={placeholder} list={list}
    // 宽度随内容增长：中文按两个字符宽计，并留出左右内边距，避免文字被裁切。
    inputMode={numeric ? 'decimal' : undefined} style={{ inlineSize: `calc(${Math.max(width, [...(value || placeholder || '')].reduce((sum, char) => sum + (char.charCodeAt(0) > 255 ? 2 : 1), 0) + 1)}ch + 26px)` }}
    onChange={event => onChange(event.target.value)} />
}

/** 读取字段在数据中的实际取值，供比较值点选；数值字段不读取。读取失败时没有可选值，仍可手动填写。 */
function useFieldValues(load: ((fieldId: string, signal: AbortSignal) => Promise<unknown[]>) | undefined, fieldId: string, enabled: boolean) {
  const [state, setState] = useState<{ fieldId: string; values: string[] }>()
  useEffect(() => {
    if (!load || !enabled || !fieldId) return
    const controller = new AbortController()
    load(fieldId, controller.signal)
      .then(values => setState({ fieldId, values: [...new Set(values.filter(value => value != null && value !== '').map(String))].slice(0, 50) }))
      .catch(() => { if (!controller.signal.aborted) setState({ fieldId, values: [] }) })
    return () => controller.abort()
  }, [load, fieldId, enabled])
  return enabled && state?.fieldId === fieldId ? state.values : []
}

/** 按角色分组列出字段选项；roles 给出可选的角色及先后，其余角色的字段不列出。 */
function FieldOptions({ fields, role, roles, placeholder, children }: { fields: RuleField[]; role: (field: Field) => FieldRole; roles: FieldRole[]; placeholder: string
  /** 字段之外的选项，排在字段之前，例如固定数值与已有的指标。 */
  children?: ReactNode }) {
  // 关联数据集的字段按数据集单独分组，排在本数据集之后。
  const groups = [...new Set(fields.map(field => field.group).filter(Boolean))] as string[]
  return <>
    <option value="">{placeholder}</option>
    {children}
    {roles.map(item => {
      const list = fields.filter(field => !field.group && role(field) === item)
      return list.length > 0 && <optgroup key={item} label={roleLabels[item]}>
        {list.map(field => <option key={field.fieldId} value={field.fieldId}>{fieldName(field)}</option>)}
      </optgroup>
    })}
    {groups.map(group => {
      const list = fields.filter(field => field.group === group && roles.includes(role(field)))
      return list.length > 0 && <optgroup key={group} label={'关联：' + group}>
        {list.map(field => <option key={field.fieldId} value={field.fieldId}>{fieldName(field)}</option>)}
      </optgroup>
    })}
  </>
}

/** 新的规则或指标标识。 */
const newId = (prefix: string) => prefix + crypto.randomUUID().slice(0, 12)

/** 新加入的数据集的初始内容：按第一个维度统计第一个指标的合计，立即可用；业务规则与其余子句由作者按需添加。 */
function newRule(datasetId: string, fields: Field[], role: (field: Field) => FieldRole): StructuredRule {
  const rule: StructuredRule = { ruleId: newId('rule_'), enabled: true, datasetId, kind: 'analysis' }
  const metric = fields.find(field => role(field) === 'metric')
  const dimension = fields.find(field => role(field) === 'dimension')
  if (!datasetId || !metric) return rule
  return { ...rule, dimensions: dimension ? [dimension.fieldId] : [], metrics: [{ metricId: newId('m_'), aggregation: 'sum', fieldId: metric.fieldId }] }
}

/**
 * 按类型整理规则：早期的单句规则中，趋势判断归为趋势规则，其余改写成等价的分析规则（对象成为一个指标，条件与动作成为一次取舍或一列标记）。
 * 与服务端 StructuredRule.Normalized 一致；整理只在编辑时发生，未改动的规则保持原样保存。
 */
function normalized(rule: StructuredRule): StructuredRule {
  return withParts(classified(rule))
}

/** 早期没有类型的单句规则改写成等价的分析规则或趋势规则。 */
function classified(rule: StructuredRule): StructuredRule {
  if (rule.kind) return rule
  const { subject, condition, action, ...rest } = rule
  if (!subject?.fieldId) return { ...rest, kind: 'analysis' }
  if (condition && trendOperators.has(condition.operator)) return { ...rule, kind: 'trend' }
  const computed = !!subject.aggregation || !!subject.operator
  const term: Term = { ref: computed ? metricPrefix + 'm1' : subject.fieldId, operator: condition?.operator ?? 'gt', value: condition?.value, upper: condition?.upper }
  return {
    ...rest, kind: 'analysis', metrics: computed ? [{ ...subject, metricId: 'm1' }] : [],
    ...(action?.type === 'tag' ? { tags: [{ label: action.label ?? '', cases: [{ conditions: [term], value: '是' }], default: '否' }] }
      : { filters: [{ conditions: [term], action: action?.type ?? 'keep' }] }),
  }
}

/** 直接写在数据集上的判断内容（一个数据集只能配一条规则时的写法）归为第一条业务规则，按总分排序的引用随之更新。 */
function withParts(rule: StructuredRule): StructuredRule {
  if (rule.kind === 'trend' || blank(rule)) return rule
  const { template, filters, tags, hitsOnly, scoring, ...rest } = rule
  const partId = 'r1'
  return { ...rest, parts: [{ partId, template, filters, tags, hitsOnly, scoring }, ...rule.parts ?? []],
    sort: rest.sort?.map(item => item.ref === scoreRef ? { ...item, ref: scorePrefix + partId } : item) }
}

/** 规则是否先分组汇总：选了维度，或有指标选择了聚合方式。 */
function grouped(rule: StructuredRule) {
  return !!rule.dimensions?.length || !!rule.metrics?.some(metric => metric.aggregation)
}

/** 指标运算引用的其他指标标识；引用的是字段时为空。 */
function metricRef(ref?: string) {
  return ref?.startsWith(metricPrefix) ? ref.slice(metricPrefix.length) : ''
}

/** 指标 id 是否直接或间接引用了 target；用来排除会造成循环引用的选项。 */
function dependsOn(metrics: Metric[], id: string, target: string, seen: string[] = []): boolean {
  if (id === target) return true
  if (seen.includes(id)) return false
  const metric = metrics.find(item => item.metricId === id)
  return !!metric && [metric.fieldId, metric.rightFieldId].map(metricRef).filter(Boolean).some(next => dependsOn(metrics, next, target, [...seen, id]))
}

/**
 * 指标在页面上的名称：作者起的名称，否则按内容拼出，如「amount合计 ÷ quantity合计 的占比」「cost合计 ÷ 10000」。
 * metrics 是同一条规则的全部指标，用来写出被引用指标的名称；depth 防止循环引用时无限展开。
 */
function metricLabel(metric: Metric, byId: Map<string, Field>, metrics: Metric[], depth = 0): string {
  if (metric.name) return metric.name
  const reference = (id: string) => {
    const target = metrics.find(item => item.metricId === id)
    return !target || depth > 3 ? '？' : target.name || !target.operator ? metricLabel(target, byId, metrics, depth + 1) : `（${metricLabel(target, byId, metrics, depth + 1)}）`
  }
  const part = (id?: string, where?: TermGroup) => metricRef(id) ? reference(metricRef(id)) : (byId.has(id ?? '') ? fieldName(byId.get(id!)!) : '？') + (aggregations.find(([value]) => value === (metric.aggregation ?? ''))?.[1].replace('逐行（不汇总）', '') ?? '')
    + (where ? `（${where.conditions.length === 1 && ['eq', 'in'].includes(where.conditions[0].operator) && valueText(where.conditions[0].value) || '按条件'}）` : '')
  const base = metric.operator ? `${part(metric.fieldId, metric.where)} ${({ '/': '÷', '-': '−', '+': '＋', '*': '×' } as Record<string, string>)[metric.operator]} ${metric.rightValue !== undefined ? valueText(metric.rightValue) || '？' : part(metric.rightFieldId, metric.rightWhere)}` : part(metric.fieldId, metric.where)
  return metric.transform ? base + (metric.transform === 'share' ? ' ' : ' 的') + transforms.find(([value]) => value === metric.transform)?.[1] : base
}

/** 比较值在表单中的文字：数组用顿号分隔。 */
function valueText(value: unknown) {
  return Array.isArray(value) ? value.map(textValue).join('、') : value == null ? '' : String(value)
}

/** 把填写的文字存成数值或文字：对象是数值时存为数值，否则存为文字；尚未填完的数值（如「-」「1.」「0.0」）先按文字保留，否则无法继续输入 0.05。 */
function storedValue(text: string, numeric: boolean): unknown {
  const trimmed = text.trim()
  return numeric && /^-?\d+(\.\d+)?$/.test(trimmed) && String(Number(trimmed)) === trimmed ? Number(trimmed) : text
}

/**
 * 一条规则的句式：当 [聚合][对象][运算][第二指标] 在 [维度…] 下 [条件][取值] 时 [动作]。
 * 各项只列出当前可选的内容：聚合为「逐行」时不能选维度；趋势条件需要期间字段；排名与比较值只接受数值。
 */
function TrendSentence({ rule, fields, role, readOnly, change, loadValues }: {
  rule: StructuredRule; fields: Field[]; role: (field: Field) => FieldRole; readOnly: boolean; change: (rule: StructuredRule) => void
  loadValues?: LoadValues
}) {
  const listId = useId()
  const subject = rule.subject ?? { fieldId: '' }
  const condition = rule.condition ?? { operator: 'rising' }
  const action = rule.action ?? { type: 'keep' }
  const dimensions = rule.dimensions ?? []
  const aggregated = !!subject.aggregation
  const byId = new Map(fields.map(field => [field.fieldId, field]))
  const counted = subject.aggregation === 'count' || subject.aggregation === 'count_distinct'
  // 对象经聚合与运算后是否为数值，决定可用的条件与比较值的类型。
  const numeric = !!subject.operator || counted || subject.aggregation === 'sum' || subject.aggregation === 'avg' || numericTypes.has(byId.get(subject.fieldId)?.type ?? '')
  const trend = trendOperators.has(condition.operator)
  const set = (patch: Partial<StructuredRule>) => change({ ...rule, ...patch })
  const fieldNumeric = (id?: string) => numericTypes.has(byId.get(id ?? '')?.type ?? '')
  /**
   * 修改对象，并让其余各项跟着保持有效，作者不必自己逐项调整：
   * 选了文字字段就不再求和或运算，改为逐行判断；逐行时不能分组；条件不适用于新的对象时换成最常用的一种。
   */
  const setSubject = (patch: Partial<StructuredRule['subject']>) => {
    const next = { ...subject, ...patch }
    if (!fieldNumeric(next.fieldId)) {
      if (next.aggregation === 'sum' || next.aggregation === 'avg') next.aggregation = ''
      next.operator = next.rightFieldId = undefined
    }
    const row = !next.aggregation
    const nextCounted = next.aggregation === 'count' || next.aggregation === 'count_distinct'
    const nextNumeric = !!next.operator || nextCounted || fieldNumeric(next.fieldId)
    const ordered = nextNumeric || ['date', 'timestamp'].includes(byId.get(next.fieldId)?.type ?? '')
    const op = condition.operator
    const unusable = !nextNumeric && (rankOperators.has(op) || trendOperators.has(op)) || !ordered && magnitudeOperators.has(op)
      || nextNumeric && op === 'contains' || row && trendOperators.has(op)
    set({ subject: next, dimensions: row ? [] : dimensions,
      condition: unusable ? { operator: nextNumeric ? 'gt' : 'eq', value: '' } : condition })
  }
  // 文字对象的比较值可以从数据中的实际取值点选。
  const suggestions = useFieldValues(loadValues, subject.fieldId, !numeric && !aggregated && !valuelessOperators.has(condition.operator))
  const ordered = numeric || ['date', 'timestamp'].includes(byId.get(subject.fieldId)?.type ?? '')
  const setCondition = (patch: Partial<StructuredRule['condition']>) => set({ condition: { ...condition, ...patch } })
  const free = fields.filter(field => !dimensions.includes(field.fieldId) && field.fieldId !== condition.periodFieldId)
  // 所有字段都可以选：选了文字字段时聚合方式与条件会自动调整（见 setSubject）。
  const subjectRoles: FieldRole[] = ['metric', 'attribute', 'dimension']
  return <div className="rule-sentence">
    <span className="rule-word">当</span>
    <Token label="聚合方式" tone="operator" value={subject.aggregation ?? ''} disabled={readOnly} onChange={aggregation => setSubject({ aggregation })}>
      {/* 趋势须先汇总，不提供「逐行」。 */}
      {aggregations.filter(([value]) => value).map(([value, label]) => <option key={value} value={value}>{label}</option>)}
    </Token>
    <Token label="指标或属性" tone={byId.has(subject.fieldId) ? role(byId.get(subject.fieldId)!) : undefined} value={subject.fieldId} disabled={readOnly}
      invalid={!!subject.fieldId && !byId.has(subject.fieldId)} onChange={fieldId => setSubject({ fieldId })}>
      <FieldOptions fields={fields} role={role} roles={subjectRoles} placeholder="选择指标或属性" />
      {subject.fieldId && !byId.has(subject.fieldId) && <option value={subject.fieldId}>已移除的字段</option>}
    </Token>
    {/* 只有数值才能运算；文字对象不显示这一项。 */}
    {(fieldNumeric(subject.fieldId) || subject.operator) && <Token label="两个指标的运算" tone="operator" value={subject.operator ?? ''} disabled={readOnly}
      onChange={operator => setSubject(operator ? { operator } : { operator: undefined, rightFieldId: undefined })}>
      {arithmetic.map(([value, label]) => <option key={value} value={value}>{label}</option>)}
    </Token>}
    {subject.operator && <Token label="第二个指标" tone="metric" value={subject.rightFieldId ?? ''} disabled={readOnly} onChange={rightFieldId => setSubject({ rightFieldId })}>
      <FieldOptions fields={fields} role={role} roles={['metric']} placeholder="选择指标" />
    </Token>}
    {aggregated && <>
      <span className="rule-word">在</span>
      {dimensions.map((id, index) => <span key={id} className="rule-token rule-token-chip" data-tone="dimension" data-invalid={!byId.has(id) || undefined}>
        {byId.has(id) ? fieldName(byId.get(id)!) : '已移除的字段'}
        {!readOnly && <button type="button" aria-label={'移除维度 ' + (byId.has(id) ? fieldName(byId.get(id)!) : id)}
          onClick={() => set({ dimensions: dimensions.filter((_, position) => position !== index) })}><X size={13} aria-hidden="true" /></button>}
      </span>)}
      {!readOnly && <Token label="添加维度" tone="dimension" value="" onChange={id => id && set({ dimensions: [...dimensions, id] })}>
        <FieldOptions fields={free.filter(field => field.fieldId !== subject.fieldId)} role={role} roles={['dimension', 'attribute']}
          placeholder={dimensions.length ? '＋ 维度' : '全部数据（可选维度）'} />
      </Token>}
      {dimensions.length > 0 && <span className="rule-word">下</span>}
    </>}
    {trend && <>
      <span className="rule-word">按</span>
      <Token label="期间字段" tone="dimension" value={condition.periodFieldId ?? ''} disabled={readOnly} onChange={periodFieldId => setCondition({ periodFieldId })}>
        <FieldOptions fields={fields.filter(field => !dimensions.includes(field.fieldId))} role={role} roles={['dimension', 'attribute']} placeholder="选择期间" />
      </Token>
      <Token label="比较的期数" tone="operator" value={condition.periods ? 'recent' : 'all'} disabled={readOnly}
        onChange={mode => setCondition({ periods: mode === 'recent' ? 3 : undefined })}>
        <option value="all">全部期间</option>
        <option value="recent">最近几期</option>
      </Token>
      {!!condition.periods && <><TokenInput label="最近期数" numeric width={4} value={String(condition.periods)} disabled={readOnly}
        onChange={text => setCondition({ periods: Math.max(2, Math.floor(Number(text)) || 2) })} /><span className="rule-word">期</span></>}
    </>}
    <Token label="条件" tone="condition" value={condition.operator} disabled={readOnly} onChange={operator => {
      const next: StructuredRule['condition'] = { operator }
      if (trendOperators.has(operator)) Object.assign(next, { periodFieldId: condition.periodFieldId, periods: condition.periods })
      else if (rankOperators.has(operator)) next.value = 10
      else if (!valuelessOperators.has(operator)) next.value = listOperators.has(operator) ? [] : rankOperators.has(condition.operator) || Array.isArray(condition.value) ? '' : condition.value ?? ''
      // 趋势须先汇总：仍是逐行时自动改为合计。
      if (trendOperators.has(operator) && !aggregated) set({ subject: { ...subject, aggregation: 'sum' }, condition: next })
      else set({ condition: next })
    }}>
      {conditionGroups.filter(group => group.label === '趋势').map(group => {
        const items = group.items
        return items.length > 0 && <optgroup key={group.label} label={group.label}>
          {items.map(([value, label]) => <option key={value} value={value}>{label}</option>)}
        </optgroup>
      })}
    </Token>
    {rankOperators.has(condition.operator) && <><TokenInput label="名次" numeric width={4} value={valueText(condition.value)} disabled={readOnly}
      onChange={text => setCondition({ value: /^\d+$/.test(text.trim()) ? Number(text) : text })} /><span className="rule-word">名</span></>}
    {listOperators.has(condition.operator) && <TokenInput label="取值（用顿号或逗号分隔）" width={14} placeholder="多个值用顿号分隔" value={valueText(condition.value)} disabled={readOnly}
      onChange={text => setCondition({ value: text.split(/[、,，]/).map(item => item.trim()).filter(Boolean).map(item => storedValue(item, numeric)) })} />}
    {/* 多选取值：列出数据中的实际取值，点一下加入或移出。 */}
    {listOperators.has(condition.operator) && suggestions.length > 0 && !readOnly && <span className="rule-value-choices" role="group" aria-label="可选取值">
      {suggestions.slice(0, 16).map(item => {
        const chosen = Array.isArray(condition.value) ? condition.value.map(String) : []
        const on = chosen.includes(item)
        return <button key={item} type="button" aria-pressed={on}
          onClick={() => setCondition({ value: on ? chosen.filter(value => value !== item) : [...chosen, item] })}>{item}</button>
      })}
    </span>}
    {!valuelessOperators.has(condition.operator) && !rankOperators.has(condition.operator) && !listOperators.has(condition.operator) && <>
      <TokenInput label={condition.operator === 'between' ? '下限' : '比较值'} numeric={numeric} placeholder={numeric ? '数值' : suggestions.length ? '点选或填写' : '取值'} value={valueText(condition.value)}
        list={suggestions.length ? listId : undefined} disabled={readOnly} onChange={text => setCondition({ value: storedValue(text, numeric) })} />
      {suggestions.length > 0 && <datalist id={listId}>{suggestions.map(item => <option key={item} value={item} />)}</datalist>}
      {condition.operator === 'between' && <><span className="rule-word">与</span>
        <TokenInput label="上限" numeric={numeric} placeholder={numeric ? '数值' : '取值'} value={valueText(condition.upper)} disabled={readOnly}
          onChange={text => setCondition({ upper: storedValue(text, numeric) })} /><span className="rule-word">之间</span></>}
    </>}
    <span className="rule-word">时</span>
    <Token label="动作" tone="action" value={action.type} disabled={readOnly} onChange={type => set({ action: type === 'tag' ? { type, label: action.label ?? '' } : { type } })}>
      {actions.map(([value, label]) => <option key={value} value={value}>{label}</option>)}
    </Token>
    {action.type === 'tag' && <TokenInput label="标记列的名称" width={8} placeholder="标记名称" value={action.label ?? ''} disabled={readOnly}
      onChange={label => set({ action: { type: 'tag', label } })} />}
  </div>
}

/** 条件与排序可以引用的对象：数据集的字段，或规则算出的指标。fieldId 只在引用字段时有，用来读取实际取值。 */
type RefOption = { ref: string; label: string; numeric: boolean; ordered: boolean; tone: string; fieldId?: string; metric?: boolean; type?: string; fixed?: boolean }

/**
 * 列出可引用的对象。范围条件在明细上判断，可以引用任何字段；
 * 结果上的条件与排序可以引用指标，分组统计后字段只剩维度，不分组时仍可引用任何字段。
 */
function refOptions(rule: StructuredRule, fields: Field[], role: (field: Field) => FieldRole, context: 'scope' | 'result'): RefOption[] {
  const byId = new Map(fields.map(field => [field.fieldId, field]))
  const fieldOption = (field: Field): RefOption => {
    const numeric = numericTypes.has(field.type)
    return { ref: field.fieldId, label: fieldName(field), numeric, ordered: numeric || field.type === 'date' || field.type === 'timestamp', tone: role(field), fieldId: field.fieldId, type: field.type }
  }
  if (context === 'scope') return fields.map(fieldOption)
  const metrics = (rule.metrics ?? []).map((metric): RefOption => {
    const numeric = !!metric.operator || !!metric.transform || ['sum', 'avg', 'count', 'count_distinct'].includes(metric.aggregation ?? '') || numericTypes.has(byId.get(metric.fieldId)?.type ?? '')
    return { ref: metricPrefix + metric.metricId, label: metricLabel(metric, byId, rule.metrics ?? []), numeric, ordered: true, tone: 'metric', metric: true }
  })
  const available = grouped(rule) ? fields.filter(field => rule.dimensions?.includes(field.fieldId)) : fields
  // 总分只能与固定数值比较，不提供平均值等基准。
  const score: RefOption[] = rule.scoring ? [{ ref: scoreRef, label: rule.scoring.label || '总分', numeric: true, ordered: true, tone: 'metric', metric: true, fixed: true }] : []
  return [...metrics, ...score, ...available.map(fieldOption)]
}

/** 引用对象的下拉选项：指标与字段分组列出；已失效的引用单独标出。 */
function RefOptions({ options, value, placeholder }: { options: RefOption[]; value: string; placeholder: string }) {
  const metrics = options.filter(option => option.metric)
  const fields = options.filter(option => !option.metric)
  return <>
    <option value="">{placeholder}</option>
    {value && !options.some(option => option.ref === value) && <option value={value}>已失效，请重新选择</option>}
    {metrics.length > 0 && <optgroup label="指标">{metrics.map(option => <option key={option.ref} value={option.ref}>{option.label}</option>)}</optgroup>}
    {fields.length > 0 && <optgroup label="字段">{fields.map(option => <option key={option.ref} value={option.ref}>{option.label}</option>)}</optgroup>}
  </>
}

/** 相对时间的选项：范围、数量，以及文字或整数字段中日期的写法（按数据识别，不需要作者填写）。 */
function TimeRange({ term, unit, readOnly, set }: { term: Term; unit: 'day' | 'month' | 'year'; readOnly: boolean; set: (patch: Partial<Term>) => void }) {
  const range = timeRanges.find(item => item.value === term.value)
  return <>
    <Token label="时间范围" tone="operator" value={textValue(term.value)} disabled={readOnly} onChange={value => set({ value, count: timeRanges.find(item => item.value === value)?.counted ? term.count ?? (value === 'last_days' ? 30 : 3) : undefined })}>
      <option value="">选择范围</option>
      {/* 只精确到月份的字段不能按天筛选，对应的范围不可选。 */}
      {timeRanges.map(item => <option key={item.value} value={item.value} disabled={unitRank[unit] > unitRank[item.unit]}>{item.label}</option>)}
    </Token>
    {range?.counted && <><TokenInput label="时间范围的数量" numeric width={4} value={term.count ? String(term.count) : ''} disabled={readOnly}
      onChange={text => set({ count: Math.max(0, Math.floor(Number(text)) || 0) || undefined })} /><span className="rule-word">{range.unit === 'day' ? '天（含今天）' : '个月（含本月）'}</span></>}
  </>
}

/**
 * 比较的基准：固定数值，全部结果的平均值、最大值或最小值，或另一个指标、字段。
 * 平均值等只能在结果上判断（rank 为真）；有多个维度时可以限定在同一维度取值内统计；数值基准可以带倍数。
 */
function BaseEditor({ term, option, options, readOnly, set, rank, within }: {
  term: Term; option?: RefOption; options: RefOption[]; readOnly: boolean; set: (patch: Partial<Term>) => void; rank: boolean; within: Within
}) {
  const others = options.filter(item => item.ref !== term.ref && !item.fixed && item.numeric === !!option?.numeric && (option?.numeric || item.type === option?.type))
  const stats = rank && !!option?.numeric
  // 文字字段几乎都与固定取值比较，不列出基准选项；数值与日期才提供。
  if (!term.base && (!option?.ordered || option.fixed || !stats && !others.length)) return null
  const base = term.base
  const value = !base ? 'fixed' : base.type === 'ref' ? 'ref:' + (base.ref ?? '') : base.type
  const known = !base || base.type !== 'ref' || others.some(item => item.ref === base.ref)
  return <>
    <Token label="比较的基准" tone="operator" value={value} disabled={readOnly} invalid={!known} onChange={next => {
      if (next === 'fixed') set({ base: undefined, value: '' })
      else set({ value: undefined, upper: undefined, base: next.startsWith('ref:') ? { type: 'ref', ref: next.slice(4), factor: base?.factor } : { type: next, within: base?.within, factor: base?.factor } })
    }}>
      <option value="fixed">{option?.numeric ? '固定数值' : '固定取值'}</option>
      {!known && <option value={value}>已失效，请重新选择</option>}
      {(stats || base && base.type !== 'ref') && <optgroup label={within.period ? '同期结果的' : '全部结果的'}>
        {Object.entries(baseLabels).map(([type, label]) => <option key={type} value={type}>{label}</option>)}
      </optgroup>}
      {others.length > 0 && <optgroup label="另一个指标或字段">{others.map(item => <option key={item.ref} value={'ref:' + item.ref}>{item.label}</option>)}</optgroup>}
    </Token>
    {base && base.type !== 'ref' && within.fields.length > 0 && <Token label="统计基准的范围" tone="operator" value={base.within ?? ''} disabled={readOnly}
      onChange={next => set({ base: { ...base, within: next || undefined } })}>
      <option value="">{within.period ? '同期全部' : '全部结果'}</option>
      {within.fields.map(field => <option key={field.fieldId} value={field.fieldId}>同一{fieldName(field)}内</option>)}
    </Token>}
    {base && option?.numeric && <><span className="rule-word">的</span><FactorInput value={base.factor} readOnly={readOnly} change={factor => set({ base: { ...base, factor } })} /><span className="rule-word">倍</span></>}
  </>
}

/** 倍数的填写框：保留正在输入的文字（如「1.」），只在写成有效数值时写回。 */
function FactorInput({ value, readOnly, change }: { value?: number; readOnly: boolean; change: (factor?: number) => void }) {
  const [text, setText] = useState(value ? String(value) : '')
  return <TokenInput label="基准的倍数" numeric width={4} placeholder="1" value={text} disabled={readOnly} onChange={next => {
    if (!/^\d*\.?\d*$/.test(next)) return
    setText(next)
    change(Number(next) > 0 ? Number(next) : undefined)
  }} />
}

/** 统计平均值等基准时可以限定的维度；period 表示规则指定了期间，基准在每个期间内统计。 */
type Within = { fields: Field[]; period: boolean }
const noWithin: Within = { fields: [], period: false }

/**
 * 一个条件：[对象][条件][取值]。可选的条件随对象变化：排名只用于结果中的数值，大小比较用于数值与日期，「包含」用于文字，
 * 「在时间范围」用于日期以及实际取值是日期写法的字段；换了对象后原条件不再适用时自动换成最常用的一种。
 * 取值可以是固定值，也可以是动态基准（见 BaseEditor）。文字字段的取值可以从数据中的实际取值点选。
 */
function TermEditor({ term, options, readOnly, change, remove, loadValues, rank, within = noWithin }: {
  term: Term; options: RefOption[]; readOnly: boolean; change: (term: Term) => void; remove?: () => void
  loadValues?: LoadValues; rank: boolean; within?: Within
}) {
  const listId = useId()
  const option = options.find(item => item.ref === term.ref)
  const numeric = option?.numeric ?? false
  const dated = option?.type === 'date' || option?.type === 'timestamp'
  const sampled = useFieldValues(loadValues, option?.fieldId ?? '', !!option?.fieldId && !dated && (option.type === 'integer' || !numeric && !valuelessOperators.has(term.operator)))
  const detected = detectDateFormat(sampled)
  const unit = dated ? 'day' : detected?.unit ?? dateFormats.find(format => format.value === (term.format ?? ''))?.unit ?? 'day'
  const usable = (operator: string, target = option) => !trendOperators.has(operator)
    && (!rankOperators.has(operator) || rank && !!target?.numeric)
    && (!magnitudeOperators.has(operator) || !!target?.ordered) && !(target?.numeric && operator === 'contains')
    // 换了对象时还没有读到新字段的取值，只有日期类型能确定可用。
    && (operator !== 'within' || target?.type === 'date' || target?.type === 'timestamp' || target === option && (!!detected || term.operator === 'within'))
  const suggestions = numeric || dated ? [] : sampled
  const set = (patch: Partial<Term>) => change({ ...term, ...patch })
  const plain = !valuelessOperators.has(term.operator) && !rankOperators.has(term.operator) && !listOperators.has(term.operator) && term.operator !== 'within'
  return <span className="rule-term">
    <Token label="条件判断的对象" tone={option?.tone} value={term.ref} disabled={readOnly} invalid={!!term.ref && !option} onChange={ref => {
      const target = options.find(item => item.ref === ref)
      // 换了对象：条件仍适用且类型相同时保留取值，否则换成这类对象最常用的条件并清空取值。
      const keep = usable(term.operator, target) && target?.numeric === numeric && term.base?.ref !== ref
      change(keep ? { ...term, ref, format: undefined } : { ref, operator: usable(term.operator, target) && term.operator !== 'within' ? term.operator : target?.numeric ? 'gt' : 'eq', value: '' })
    }}>
      <RefOptions options={options} value={term.ref} placeholder="选择字段或指标" />
    </Token>
    <Token label="条件" tone="condition" value={term.operator} disabled={readOnly} onChange={operator => {
      const next: Term = { ref: term.ref, operator }
      if (operator === 'within') Object.assign(next, { value: unit === 'year' ? 'this_year' : 'this_month', format: dated ? undefined : detected?.value || undefined })
      else if (rankOperators.has(operator)) next.value = 10
      else if (term.base && baseOperators.has(operator)) next.base = term.base
      else if (!valuelessOperators.has(operator)) next.value = listOperators.has(operator) ? [] : rankOperators.has(term.operator) || term.operator === 'within' || Array.isArray(term.value) ? '' : term.value ?? ''
      change(next)
    }}>
      {conditionGroups.map(group => {
        const items = group.items.filter(([value]) => usable(value))
        return items.length > 0 && <optgroup key={group.label} label={group.label}>
          {items.map(([value, label]) => <option key={value} value={value}>{label}</option>)}
        </optgroup>
      })}
    </Token>
    {term.operator === 'within' && <TimeRange term={term} unit={unit} readOnly={readOnly} set={set} />}
    {rankOperators.has(term.operator) && <><TokenInput label="名次" numeric width={4} value={valueText(term.value)} disabled={readOnly}
      onChange={text => set({ value: /^\d+$/.test(text.trim()) ? Number(text) : text })} /><span className="rule-word">名</span></>}
    {listOperators.has(term.operator) && <TokenInput label="取值（用顿号或逗号分隔）" width={14} placeholder="多个值用顿号分隔" value={valueText(term.value)} disabled={readOnly}
      onChange={text => set({ value: text.split(/[、,，]/).map(item => item.trim()).filter(Boolean).map(item => storedValue(item, numeric)) })} />}
    {/* 多选取值：列出数据中的实际取值，点一下加入或移出。 */}
    {listOperators.has(term.operator) && suggestions.length > 0 && !readOnly && <span className="rule-value-choices" role="group" aria-label="可选取值">
      {suggestions.slice(0, 16).map(item => {
        const chosen = Array.isArray(term.value) ? term.value.map(String) : []
        const on = chosen.includes(item)
        return <button key={item} type="button" aria-pressed={on} onClick={() => set({ value: on ? chosen.filter(value => value !== item) : [...chosen, item] })}>{item}</button>
      })}
    </span>}
    {plain && baseOperators.has(term.operator) && <BaseEditor term={term} option={option} options={options} readOnly={readOnly} set={set} rank={rank} within={within} />}
    {plain && !term.base && <>
      <TokenInput label={term.operator === 'between' ? '下限' : '比较值'} numeric={numeric} placeholder={numeric ? '数值' : suggestions.length ? '点选或填写' : '取值'} value={valueText(term.value)}
        list={suggestions.length ? listId : undefined} disabled={readOnly} onChange={text => set({ value: storedValue(text, numeric) })} />
      {suggestions.length > 0 && <datalist id={listId}>{suggestions.map(item => <option key={item} value={item} />)}</datalist>}
      {term.operator === 'between' && <><span className="rule-word">与</span>
        <TokenInput label="上限" numeric={numeric} placeholder={numeric ? '数值' : '取值'} value={valueText(term.upper)} disabled={readOnly}
          onChange={text => set({ upper: storedValue(text, numeric) })} /><span className="rule-word">之间</span></>}
    </>}
    {remove && !readOnly && <button type="button" className="rule-inline-remove" aria-label="移除这个条件" onClick={remove}><X size={13} aria-hidden="true" /></button>}
  </span>
}

/**
 * 一组条件：条件之间的「且」「或」点一下切换，对同一层生效；末尾可继续添加条件或括号。
 * 括号内是另一组条件，有自己的「且」「或」，用来写「A 且（B 或 C）」；depth 是当前所在的括号层数。
 */
function GroupEditor({ group, options, readOnly, change, loadValues, rank, within, depth = 0 }: {
  group: TermGroup; options: RefOption[]; readOnly: boolean; change: (group: TermGroup) => void
  loadValues?: LoadValues; rank: boolean; within?: Within; depth?: number
}) {
  const terms = group.conditions ?? []
  const any = group.match === 'any'
  return <>
    {terms.map((term, index) => <span key={index} className="rule-term-slot">
      {index > 0 && <button key={any ? 'any' : 'all'} type="button" className="rule-joiner" disabled={readOnly} title="点击切换：且（都满足）/ 或（满足任一）"
        aria-label={'条件之间的关系：' + (any ? '或' : '且') + '，点击切换'} onClick={() => change({ ...group, match: any ? undefined : 'any' })}>{any ? '或' : '且'}</button>}
      {term.group ? <div className="rule-bracket" role="group" aria-label="括号内的条件">
        <span className="rule-bracket-mark" aria-hidden="true">（</span>
        <div className="rule-bracket-body"><GroupEditor group={term.group} options={options} readOnly={readOnly} loadValues={loadValues} rank={rank} within={within} depth={depth + 1}
          change={next => change({ ...group, conditions: terms.map((item, position) => position === index ? { ...item, group: next } : item) })} /></div>
        <span className="rule-bracket-mark" aria-hidden="true">）</span>
        {!readOnly && terms.length > 1 && <button type="button" className="rule-inline-remove" aria-label="移除这个括号" title="移除括号及其中的条件"
          onClick={() => change({ ...group, conditions: terms.filter((_, position) => position !== index) })}><X size={13} aria-hidden="true" /></button>}
      </div> : <TermEditor term={term} options={options} readOnly={readOnly} loadValues={loadValues} rank={rank} within={within}
        change={next => change({ ...group, conditions: terms.map((item, position) => position === index ? next : item) })}
        remove={terms.length > 1 ? () => change({ ...group, conditions: terms.filter((_, position) => position !== index) }) : undefined} />}
    </span>)}
    {!readOnly && <button type="button" className="rule-add-inline" onClick={() => change({ ...group, conditions: [...terms, newTerm(options)] })}>＋ 条件</button>}
    {/* 括号内默认用与外层相反的关系：外层是「且」时括号内为「或」，这是需要括号的原因。 */}
    {!readOnly && depth < maxBrackets && <button type="button" className="rule-add-inline" title="加入一组单独判断的条件，如 A 且（B 或 C）"
      onClick={() => change({ ...group, conditions: [...terms, { ref: '', operator: '', group: { match: any ? undefined : 'any', conditions: [newTerm(options), newTerm(options)] } }] })}>＋ 括号</button>}
  </>
}

/**
 * 新条件：默认判断第一个可引用的对象，数值用「超过」，文字用「等于」。
 * 范围条件（preferText）多是按状态、类别等文字字段筛选，优先给出第一个文字字段。
 */
function newTerm(options: RefOption[], preferText = false): Term {
  const first = preferText && options.find(option => !option.numeric) || options[0]
  return { ref: first?.ref ?? '', operator: first?.numeric ? 'gt' : 'eq', value: '' }
}

/** 一个子句占一行：左侧是子句的名称，右侧是内容，最右可整行移除。 */
function Clause({ label, hint, children, remove }: { label: string; hint?: string; children: ReactNode; remove?: () => void }) {
  return <div className="rule-clause">
    <span className="rule-clause-label" title={hint}>{label}</span>
    <div className="rule-clause-body">{children}</div>
    {remove && <button type="button" className="rule-inline-remove" aria-label={'移除「' + label + '」'} onClick={remove}><X size={14} aria-hidden="true" /></button>}
  </div>
}

/**
 * 指标一侧的统计条件：只把满足条件的明细计入这一项，例如 退货率 = 金额合计（仅统计 状态 等于 退货）÷ 金额合计。
 * 关联数据集的指标在该数据集上汇总，只能按它自己的字段限定。
 */
function OperandWhere({ fieldId, where, fields, role, readOnly, change, loadValues, name }: {
  fieldId: string; where?: TermGroup; fields: RuleField[]; role: (field: Field) => FieldRole; readOnly: boolean
  change: (where?: TermGroup) => void; loadValues?: LoadValues; name: string
}) {
  const source = relatedId(fieldId)
  const options = refOptions({ ruleId: '', enabled: true, datasetId: '' }, source ? fields.filter(field => relatedId(field.fieldId) === source) : fields, role, 'scope')
  if (!where) return readOnly ? null : <button type="button" className="rule-add-inline" title="只统计满足条件的明细" aria-label={'给' + name + '添加统计条件'}
    onClick={() => change({ conditions: [newTerm(options, true)] })}>＋ 仅统计</button>
  return <span className="rule-where">
    <span className="rule-word">仅统计</span>
    <GroupEditor group={where} options={options} readOnly={readOnly} loadValues={loadValues} rank={false} change={change} />
    {!readOnly && <button type="button" className="rule-inline-remove" aria-label={'移除' + name + '的统计条件'} onClick={() => change(undefined)}><X size={13} aria-hidden="true" /></button>}
  </span>
}

/**
 * 关联子句：把另一个数据集接进规则。选定后它的字段出现在维度、条件与指标的选项中：
 * 用作维度或条件时逐行带入；用作指标时先在该数据集上按维度汇总再对齐，不会重复累加。
 */
function RelatedClause({ rule, fields, role, choices, readOnly, change, choose }: {
  rule: StructuredRule; fields: RuleField[]; role: (field: Field) => FieldRole; choices: DatasetChoice[]; readOnly: boolean
  change: (related: Related[]) => void; choose: (index: number, value: string) => void
}) {
  const related = rule.related ?? []
  return <>{related.map((item, index) => {
    const keys = item.keys ?? []
    const set = (next: { left: string; right: string }[]) => change(related.map((entry, position) => position === index ? { ...entry, keys: next } : entry))
    // 对应字段只能取自本数据集或排在前面的关联数据集，保证关联有先后。
    const before = new Set(['', ...related.slice(0, index).map(entry => entry.datasetId)])
    const left = fields.filter(field => before.has(relatedId(field.fieldId)))
    const right = fields.filter(field => relatedId(field.fieldId) === item.datasetId)
    const taken = new Set([rule.datasetId, ...related.filter((_, position) => position !== index).map(entry => entry.datasetId)])
    const usable = choices.filter(choice => !taken.has(choice.value))
    return <Clause key={index} label="关联" hint="关联另一个数据集：它的字段可用作维度、条件或指标" remove={readOnly ? undefined : () => change(related.filter((_, position) => position !== index))}>
      <DatasetPicker label="关联的数据集" value={item.datasetId} choices={usable} disabled={readOnly}
        invalid={!!item.datasetId && !usable.some(choice => choice.value === item.datasetId)} onChange={value => choose(index, value)} />
      {item.datasetId && right.length > 0 && <>
        <span className="rule-word">，对应关系</span>
        {keys.map((key, position) => <span key={position} className="rule-metric">
          <Token label="本数据集的对应字段" tone="dimension" value={key.left} disabled={readOnly} onChange={value => set(keys.map((entry, at) => at === position ? { ...entry, left: value } : entry))}>
            <FieldOptions fields={left} role={role} roles={['dimension', 'attribute', 'metric']} placeholder="本数据集字段" />
          </Token>
          <span className="rule-word">=</span>
          <Token label="关联数据集的对应字段" tone="dimension" value={key.right && relatedPrefix + item.datasetId + ':' + key.right} disabled={readOnly}
            onChange={value => set(keys.map((entry, at) => at === position ? { ...entry, right: value.slice((relatedPrefix + item.datasetId + ':').length) } : entry))}>
            <option value="">关联数据集字段</option>
            {right.map(field => <option key={field.fieldId} value={field.fieldId}>{field.plainName ?? fieldName(field)}</option>)}
          </Token>
          {!readOnly && keys.length > 1 && <button type="button" className="rule-inline-remove" aria-label="移除这组对应字段" onClick={() => set(keys.filter((_, at) => at !== position))}><X size={13} aria-hidden="true" /></button>}
        </span>)}
        {!readOnly && <button type="button" className="rule-add-inline" onClick={() => set([...keys, { left: '', right: '' }])}>＋ 对应字段</button>}
      </>}
    </Clause>
  })}</>
}

/** 去掉规则中对已移除的关联数据集的引用：维度与指标直接移除；条件与排序中的引用保留并标为失效，由作者重新选择。 */
function withRelated(rule: StructuredRule, related: Related[]): StructuredRule {
  const kept = new Set(['', ...related.map(item => item.datasetId)])
  const known = (ref?: string) => kept.has(relatedId(ref))
  return {
    ...rule, related: related.length ? related : undefined, dimensions: rule.dimensions?.filter(known),
    metrics: rule.metrics?.filter(metric => known(metric.fieldId) && known(metric.rightFieldId)),
  }
}

/** 选定关联数据集后推测对应字段：优先取与当前维度同名的字段，其次取第一个同名的非数值字段；没有同名字段时留空由作者选择。 */
function guessKeys(rule: StructuredRule, own: Field[], other: Field[]) {
  const match = (field: Field) => other.find(item => !numericTypes.has(item.type) && fieldName(item).toLowerCase() === fieldName(field).toLowerCase())
  const pair = (field: Field) => ({ left: field.fieldId, right: match(field)!.fieldId })
  const byDimension = own.filter(field => rule.dimensions?.includes(field.fieldId) && match(field)).map(pair)
  const first = own.find(field => !numericTypes.has(field.type) && match(field))
  return byDimension.length ? byDimension : first ? [pair(first)] : [{ left: '', right: '' }]
}

/** 业务规则的六类模板。每类只显示自己需要填写的内容，数据、指标与更多设置三部分各类共用。 */
type Template = 'classify' | 'tag' | 'risk' | 'threshold' | 'score' | 'expression'
const templates: { value: Template; label: string; icon: LucideIcon; summary: string; example: string }[] = [
  { value: 'classify', label: '分类规则', icon: Shapes, summary: '把每个对象归入一个类别', example: '销售额超过 10 万归为「A 类」，其余为「其他」' },
  { value: 'tag', label: '标签规则', icon: Tags, summary: '满足条件就打标签，可同时有多个', example: '退货率超过 10% 打上「高退货」' },
  { value: 'risk', label: '风险规则', icon: ShieldAlert, summary: '按条件判定高、中、低风险', example: '回款逾期超过 90 天为「高风险」' },
  { value: 'threshold', label: '阈值规则', icon: Gauge, summary: '指标达到界限时保留、过滤或预警', example: '只保留销售额超过平均值的门店' },
  { value: 'score', label: '评分规则', icon: Calculator, summary: '逐项加减分，得出总分与评级', example: '销售额超过 8 万加 40 分，80 分以上为「优秀」' },
  { value: 'expression', label: '条件表达式', icon: Workflow, summary: '自由组合多个条件，或判断连续增长', example: '金额大于 1000 且状态为已退货时过滤' },
]
const scoreRef = 'score:total'
/** 引用其他规则总分的前缀，后接业务规则的标识。 */
const scorePrefix = 'score:'

/** 规则是否没有任何判断内容（刚选了模板、还没有选数据集）。 */
function blank(rule: StructuredRule) {
  return !rule.filters?.length && !rule.tags?.length && !rule.scoring && rule.kind !== 'trend'
}

/** 把一条业务规则与所在数据集的配置合在一起，供按模板显示与改写判断内容的函数使用。 */
function partView(rule: StructuredRule, part: Part): StructuredRule {
  const { filters, tags, hitsOnly, scoring, template } = part
  return { ...rule, kind: 'analysis', parts: undefined, filters, tags, hitsOnly, scoring, template }
}

/** 从合并的内容中取回一条业务规则。 */
function partOf(part: Part, view: StructuredRule): Part {
  const { filters, tags, hitsOnly, scoring, template } = view
  return { ...part, filters, tags, hitsOnly, scoring, template }
}

/** 同一份结果中的列不能重名：新规则的默认列名与其他规则相同时加上序号，如「标签1」「风险等级2」。 */
function distinctColumns(part: Part, others: Part[]): Part {
  const used = new Set(others.flatMap(item => [...(item.tags ?? []).map(tag => tag.label), ...(item.scoring ? [item.scoring.label || '总分'] : [])]))
  const unique = (label: string) => {
    const base = label.replace(/\d+$/, '')
    let name = label
    for (let number = 2; used.has(name); number++) name = base + number
    used.add(name)
    return name
  }
  return { ...part, scoring: part.scoring && { ...part.scoring, label: unique(part.scoring.label || '总分') }, tags: part.tags?.map(tag => ({ ...tag, label: unique(tag.label) })) }
}

/** 已启用的评分规则的总分，供排在后面的规则与排序引用。 */
function scoreOptions(parts: Part[]): RefOption[] {
  return parts.filter(part => part.scoring && !part.disabled).map(part => ({ ref: scorePrefix + part.partId, label: part.scoring!.label || '总分', numeric: true, ordered: true, tone: 'metric', metric: true, fixed: true }))
}

/** 规则的内容能否由某个模板的表单完整呈现；不能时改用能呈现的模板，避免有内容生效却看不见。 */
function fits(rule: StructuredRule, template: Template) {
  if (blank(rule)) return true
  const { filters = [], tags = [], scoring } = rule
  if (rule.kind === 'trend') return template === 'expression'
  if (scoring || template === 'score') return !!scoring && template === 'score' && !filters.length && tags.length <= 1
  switch (template) {
    case 'classify': case 'risk': return tags.length === 1 && !filters.length
    case 'tag': return !filters.length && tags.length > 0 && tags.every(isLabel)
    case 'threshold': return filters.length === 1 && !tags.length || !filters.length && tags.length === 1 && tags[0].cases.length === 1
    default: return true
  }
}

/** 一列标记是否为「标签」：只有一个分支，满足为「是」、否则为「否」。 */
function isLabel(tag: Tag) {
  return tag.cases.length === 1 && tag.cases[0].value === '是' && tag.default === '否'
}

/** 规则的模板：作者选定的优先；没有选过的早期规则按内容推断。 */
function templateOf(rule: StructuredRule): Template {
  if (rule.template && fits(rule, rule.template)) return rule.template
  if (rule.scoring) return 'score'
  if (rule.kind === 'trend' || blank(rule)) return 'expression'
  const [tag] = rule.tags ?? []
  if (tag && /风险/.test(tag.label) && fits(rule, 'risk')) return 'risk'
  return (['tag', 'classify', 'threshold'] as const).find(item => fits(rule, item)) ?? 'expression'
}

/**
 * 按模板给出判断内容。原有的条件沿用到新模板中（如阈值规则改为风险规则时，原条件成为第一档），
 * 没有条件时给出一条待填写的；数据集、维度、指标与更多设置保持不变。
 */
function withTemplate(rule: StructuredRule, template: Template, fields: RuleField[], role: (field: Field) => FieldRole): StructuredRule {
  const { filters = [], tags = [], scoring, hitsOnly: _hits, subject, condition: _condition, action: _action, ...rest } = rule
  const base: StructuredRule = { ...rest, kind: 'analysis', template, sort: rest.sort?.filter(item => item.ref !== scoreRef),
    // 趋势判断的对象改为一个指标，继续可用。
    metrics: rest.metrics?.length ? rest.metrics : subject?.fieldId ? [{ ...subject, metricId: newId('m_') }] : rest.metrics }
  if (!rule.datasetId) return base
  const options = refOptions(base, fields, role, 'result')
  const fresh = (): TermGroup => ({ conditions: [newTerm(options)] })
  const groups: TermGroup[] = [...filters, ...tags.flatMap(tag => tag.cases), ...scoring?.items ?? []]
    .map(({ match, conditions }) => ({ match, conditions })).filter(group => !leaves(group).some(term => term.ref === scoreRef))
  if (!groups.length) groups.push(fresh())
  switch (template) {
    case 'classify': return { ...base, tags: [{ label: '分类', cases: groups.map((group, index) => ({ ...group, value: String.fromCharCode(65 + index % 26) + ' 类' })), default: '其他' }] }
    case 'tag': return { ...base, tags: groups.map((group, index) => ({ label: '标签' + (index + 1), cases: [{ ...group, value: '是' }], default: '否' })) }
    case 'risk': return { ...base, tags: [{ label: '风险等级', cases: ['高风险', '中风险'].map((value, index) => ({ ...groups[index] ?? fresh(), value })), default: '无风险' }] }
    case 'threshold': return { ...base, filters: [{ ...groups[0], action: 'keep' }] }
    case 'score': return { ...base, scoring: { label: '总分', items: groups.map(group => ({ ...group, points: 10 })) } }
    default: return { ...base, filters: groups.map(group => ({ ...group, action: 'keep' })) }
  }
}

/** 汇总方式改变后，原来引用的字段或指标可能已不在结果中：这些条件换成一条待填写的，失效的排序去掉。 */
function repaired(rule: StructuredRule, fields: RuleField[], role: (field: Field) => FieldRole): StructuredRule {
  const options = refOptions(rule, fields, role, 'result')
  const known = (ref?: string) => !ref || ref.startsWith(scorePrefix) || options.some(option => option.ref === ref)
  const fix = <T extends TermGroup>(group: T): T => ({ ...group, conditions: group.conditions.map(term => term.group ? { ...term, group: fix(term.group) } : known(term.ref) && known(term.base?.ref) ? term : newTerm(options)) })
  return {
    ...rule, sort: rule.sort?.filter(item => known(item.ref)),
    parts: rule.parts?.map(part => ({ ...part, filters: part.filters?.map(fix), tags: part.tags?.map(tag => ({ ...tag, cases: tag.cases.map(fix) })),
      scoring: part.scoring && { ...part.scoring, items: part.scoring.items.map(fix) } })),
  }
}

/** 把条件、排序与输出中的引用逐个换成 to 返回的引用；换成同一个引用的输出设置只保留第一个。 */
function rerouted(rule: StructuredRule, to: (ref: string) => string): StructuredRule {
  const fix = <T extends TermGroup>(group: T): T => ({ ...group, conditions: group.conditions.map(term => term.group ? { ...term, group: fix(term.group) }
    : { ...term, ref: to(term.ref), ...(term.base?.ref ? { base: { ...term.base, ref: to(term.base.ref) } } : {}) }) })
  return {
    ...rule, sort: rule.sort?.map(item => ({ ...item, ref: to(item.ref) })),
    outputs: rule.outputs?.map(item => ({ ...item, ref: to(item.ref) })).filter((item, index, list) => list.findIndex(other => other.ref === item.ref) === index),
    parts: rule.parts?.map(part => ({ ...part, filters: part.filters?.map(fix), tags: part.tags?.map(tag => ({ ...tag, cases: tag.cases.map(fix) })),
      scoring: part.scoring && { ...part.scoring, items: part.scoring.items.map(fix) } })),
  }
}

/**
 * 汇总改为逐行：已填写的条件、排序与输出都保留。只是把一个字段汇总的指标直接换成该字段；计算指标与起了名称的指标保留，改为逐行计算；
 * 计数在单行上没有意义，连同引用它的指标一起去掉，用到它们的条件由 repaired 换成待填写的。
 */
function toRows(rule: StructuredRule, fields: RuleField[], role: (field: Field) => FieldRole): StructuredRule {
  const all = rule.metrics ?? []
  const dropped = new Set(all.filter(metric => metric.aggregation?.startsWith('count')).map(metric => metric.metricId))
  const uses = (metric: Metric) => [metric.fieldId, metric.rightFieldId].map(metricRef)
  for (let size = -1; size !== dropped.size;) {
    size = dropped.size
    all.filter(metric => uses(metric).some(id => dropped.has(id))).forEach(metric => dropped.add(metric.metricId))
  }
  // 名称、运算与占比等变换都没有时，指标在单行上就是字段本身。
  const plain = new Map(all.filter(metric => !dropped.has(metric.metricId) && !metric.name && !metric.operator && !metric.transform && !metricRef(metric.fieldId)).map(metric => [metricPrefix + metric.metricId, metric.fieldId]))
  const to = (ref: string) => plain.get(ref) ?? ref
  const metrics = all.filter(metric => !dropped.has(metric.metricId) && !plain.has(metricPrefix + metric.metricId)).map(metric => ({
    ...metric, aggregation: '', where: undefined, rightWhere: undefined, fieldId: to(metric.fieldId), rightFieldId: metric.rightFieldId && to(metric.rightFieldId),
    transform: periodTransforms.has(metric.transform ?? '') ? undefined : metric.transform }))
  return repaired({ ...rerouted(rule, to), dimensions: [], metrics, periodFieldId: undefined }, fields, role)
}

/**
 * 逐行改为汇总：before 是切换到逐行之前的配置，有它时恢复原来的维度、期间与各指标的统计方式，没有时按新数据集的默认内容给出。
 * 条件、排序与输出中引用的数值字段换成该字段的指标，没有时补上合计；文字字段不在维度中时由 repaired 换成待填写的条件。
 */
function toGroups(rule: StructuredRule, before: StructuredRule | undefined, own: Field[], fields: RuleField[], role: (field: Field) => FieldRole): StructuredRule {
  const start = before ?? newRule(rule.datasetId, own, role)
  const byId = new Map(fields.map(field => [field.fieldId, field]))
  const numeric = (id: string) => numericTypes.has(byId.get(id)?.type ?? '')
  const dimensions = (start.dimensions ?? []).filter(id => byId.has(id))
  const rows = rule.metrics ?? []
  // 原来就有的指标恢复统计方式，切换到逐行时被省去的补回来；作者在逐行时移除的不再恢复，新加的按字段类型给出合计或计数。
  const carried = new Set(before ? toRows(before, fields, role).metrics?.map(metric => metric.metricId) : [])
  const kept = (start.metrics ?? []).filter(metric => rows.some(item => item.metricId === metric.metricId) || !carried.has(metric.metricId))
  const metrics: Metric[] = [...kept, ...rows.filter(metric => !kept.some(item => item.metricId === metric.metricId))
    .map(metric => ({ ...metric, aggregation: metric.aggregation || (metricRef(metric.fieldId) || numeric(metric.fieldId) ? 'sum' : 'count') }))]
  const known = new Map(metrics.map(metric => [metric.metricId, metric]))
  const usable = metrics.filter(metric => [metric.fieldId, metric.rightFieldId].map(metricRef).every(id => !id || known.has(id)))
  // 只为条件用到的字段补指标；输出与排序中的其他明细字段在汇总后不存在，不必补。
  const needed = new Set((rule.parts ?? []).flatMap(part => [...part.filters ?? [], ...(part.tags ?? []).flatMap(tag => tag.cases), ...part.scoring?.items ?? []])
    .flatMap(group => leaves(group)).flatMap(term => [term.ref, term.base?.ref ?? '']))
  const plain = (id: string) => usable.find(metric => metric.fieldId === id && !metric.name && !metric.operator && !metric.transform && !metric.where)
  needed.forEach(id => {
    if (numeric(id) && !dimensions.includes(id) && !plain(id)) usable.push({ metricId: newId('m_'), aggregation: 'sum', fieldId: id })
  })
  const to = (ref: string) => {
    const metric = byId.has(ref) && !dimensions.includes(ref) ? plain(ref) : undefined
    return metric ? metricPrefix + metric.metricId : ref
  }
  return repaired({ ...rerouted(rule, to), dimensions, metrics: usable, periodFieldId: start.periodFieldId && dimensions.includes(start.periodFieldId) ? start.periodFieldId : undefined }, fields, role)
}

/** 六类模板的选择：先看用途与例子，再点选。 */
function TemplateGallery({ choose, cancel }: { choose: (template: Template) => void; cancel?: () => void }) {
  return <div className="rule-gallery">
    <div className="rule-gallery-head"><strong>选择业务规则的类型</strong>{cancel && <Button onClick={cancel}>取消</Button>}</div>
    {/* 光斑跟随指针：把指针位置写到各卡片上，由样式绘制；相邻卡片的边缘也会微微亮起。 */}
    <ul aria-label="业务规则模板" onPointerMove={event => event.currentTarget.querySelectorAll<HTMLElement>('.rule-template').forEach(card => {
      const box = card.getBoundingClientRect()
      card.style.setProperty('--spot-x', event.clientX - box.left + 'px')
      card.style.setProperty('--spot-y', event.clientY - box.top + 'px')
    })}>{templates.map(item => <li key={item.value}>
      <button type="button" className="rule-template" onClick={() => choose(item.value)}>
        <span className="rule-template-icon"><item.icon size={18} aria-hidden="true" /></span>
        <strong>{item.label}</strong>
        <span>{item.summary}</span>
        <small>例：{item.example}</small>
      </button>
    </li>)}</ul>
  </div>
}

/** 分值的填写框：可填负数与小数，保留正在输入的文字（如「-」「1.」）；数值被外部改变时以数值为准。 */
function NumberInput({ label, value, readOnly, change, placeholder }: { label: string; value: number; readOnly: boolean; change: (value: number) => void; placeholder?: string }) {
  const [text, setText] = useState(value ? String(value) : '')
  return <TokenInput label={label} numeric width={4} placeholder={placeholder} value={(Number(text) || 0) === value ? text : String(value)} disabled={readOnly} onChange={next => {
    if (!/^-?\d*\.?\d*$/.test(next)) return
    setText(next)
    change(Number(next) || 0)
  }} />
}

/** 判断内容中的一行：左侧是结果（类别、标签、等级或评分项），右侧是条件。 */
function CaseRow({ lead, tone, children, remove, name }: { lead: ReactNode; tone?: string; children: ReactNode; remove?: () => void; name: string }) {
  return <div className="rule-case" data-tone={tone}>
    <div className="rule-case-lead">{lead}</div>
    <div className="rule-case-body">{children}</div>
    {remove && <button type="button" className="rule-inline-remove" aria-label={'移除' + name} onClick={remove}><X size={14} aria-hidden="true" /></button>}
  </div>
}

/** 风险等级对应的颜色，按从重到轻排列。 */
const riskTones: Record<string, string> = { 高风险: 'danger', 中风险: 'warning', 低风险: 'notice' }

/**
 * 模板的判断内容。各模板写入规则的位置：分类、风险为一列多分支的标记，标签为多列「是 / 否」，
 * 阈值为一次取舍或一列标记，评分为 scoring（可再按总分评级），条件表达式为任意多个取舍与赋值。
 */
function TemplateBody({ template, rule, options, readOnly, set, loadValues, within }: {
  template: Template; rule: StructuredRule; options: RefOption[]; readOnly: boolean; set: (patch: Partial<StructuredRule>) => void
  loadValues?: LoadValues; within: Within
}) {
  const filters = rule.filters ?? []
  const tags = rule.tags ?? []
  const conditions = (group: TermGroup, change: (group: TermGroup) => void, among = options) =>
    <GroupEditor group={group} options={among} readOnly={readOnly} loadValues={loadValues} rank within={within} change={change} />
  const setTag = (index: number, patch: Partial<Tag>) => set({ tags: tags.map((item, position) => position === index ? { ...item, ...patch } : item) })
  /** 一列标记的多个分支：分类、风险与评级共用。 */
  const branches = (index: number, noun: string, among = options, tones?: Record<string, string>) => {
    const tag = tags[index]
    return <>
      {tag.cases.map((branch, at) => {
        const setCase = (patch: Partial<TagCase>) => setTag(index, { cases: tag.cases.map((item, position) => position === at ? { ...item, ...patch } : item) })
        return <CaseRow key={at} name={noun + ' ' + branch.value} tone={tones?.[branch.value]} remove={readOnly || tag.cases.length < 2 ? undefined : () => setTag(index, { cases: tag.cases.filter((_, position) => position !== at) })}
          lead={<TokenInput label={noun + '名称'} width={6} placeholder={noun + '名称'} value={branch.value} disabled={readOnly} onChange={value => setCase({ value })} />}>
          <span className="rule-word">{at ? '否则，当' : '当'}</span>{conditions(branch, setCase, among)}
        </CaseRow>
      })}
      <CaseRow name={'其余' + noun} lead={<TokenInput label={'其余的' + noun} width={6} placeholder="可留空" value={tag.default ?? ''} disabled={readOnly} onChange={value => setTag(index, { default: value || undefined })} />}>
        <span className="rule-word">以上都不满足</span>
      </CaseRow>
    </>
  }
  const add = (text: string, click: () => void) => !readOnly && <button type="button" className="rule-add-inline" onClick={click}>＋ {text}</button>
  const fresh = (): TermGroup => ({ conditions: [newTerm(options)] })
  const hitsOnly = <label className="check"><input type="checkbox" checked={!!rule.hitsOnly} disabled={readOnly} onChange={event => set({ hitsOnly: event.target.checked || undefined })} />只列出命中的结果</label>
  const column = (index: number, label: string) => <><span className="rule-word">{label}</span>
    <TokenInput label={label} width={6} placeholder="列名" value={tags[index].label} disabled={readOnly} onChange={value => setTag(index, { label: value })} /></>
  if (template === 'classify' && tags[0]) return <>
    {branches(0, '类别')}
    <div className="rule-case-foot">{add('类别', () => setTag(0, { cases: [...tags[0].cases, { ...fresh(), value: String.fromCharCode(65 + tags[0].cases.length % 26) + ' 类' }] }))}{column(0, '结果列名')}{hitsOnly}</div>
  </>
  if (template === 'risk' && tags[0]) {
    const missing = Object.keys(riskTones).find(level => !tags[0].cases.some(item => item.value === level))
    return <>
      {branches(0, '等级', options, riskTones)}
      <div className="rule-case-foot">{add('风险等级', () => setTag(0, { cases: [...tags[0].cases, { ...fresh(), value: missing ?? '' }] }))}{column(0, '结果列名')}{hitsOnly}</div>
    </>
  }
  if (template === 'tag') return <>
    {tags.map((tag, index) => <CaseRow key={index} name={'标签 ' + tag.label} remove={readOnly || tags.length < 2 ? undefined : () => set({ tags: tags.filter((_, position) => position !== index) })}
      lead={<TokenInput label="标签名称" width={6} placeholder="标签名称" value={tag.label} disabled={readOnly} onChange={label => setTag(index, { label })} />}>
      <span className="rule-word">当</span>{conditions(tag.cases[0], group => setTag(index, { cases: [{ ...tag.cases[0], ...group }] }))}
    </CaseRow>)}
    <div className="rule-case-foot">{add('标签', () => {
      let number = tags.length + 1
      while (tags.some(tag => tag.label === '标签' + number)) number++
      set({ tags: [...tags, { label: '标签' + number, cases: [{ ...fresh(), value: '是' }], default: '否' }] })
    })}{hitsOnly}</div>
  </>
  if (template === 'threshold') {
    const marked = tags[0]
    const group: TermGroup = marked ? marked.cases[0] : filters[0] ?? fresh()
    const only = ({ match, conditions: terms }: TermGroup): TermGroup => ({ match, conditions: terms })
    const write = (next: TermGroup) => marked ? setTag(0, { cases: [{ ...marked.cases[0], ...next }] }) : set({ filters: [{ ...filters[0] ?? { action: 'keep' }, ...next }] })
    return <div className="rule-case">
      <div className="rule-case-body"><span className="rule-word">当</span>{conditions(group, write)}<span className="rule-word">时</span>
        <Token label="达到阈值后" tone="action" value={marked ? 'mark' : filters[0]?.action ?? 'keep'} disabled={readOnly} onChange={action => set(action === 'mark'
          ? { filters: undefined, tags: [{ label: '预警', cases: [{ ...only(group), value: '超出阈值' }], default: '正常' }] }
          : { tags: undefined, filters: [{ ...only(group), action }] })}>
          <option value="keep" data-hint="结果中只留下满足条件的">只保留</option><option value="drop" data-hint="满足条件的不出现在结果中">过滤掉</option><option value="mark" data-hint="全部保留，新增一列标出">预警标记</option>
        </Token>
        {marked && <><TokenInput label="预警内容" width={6} placeholder="预警内容" value={marked.cases[0].value} disabled={readOnly} onChange={value => setTag(0, { cases: [{ ...marked.cases[0], value }] })} />{column(0, '结果列名')}</>}
      </div>
    </div>
  }
  if (template === 'score' && rule.scoring) {
    const scoring = rule.scoring
    const setScoring = (patch: Partial<Scoring>) => set({ scoring: { ...scoring, ...patch } })
    const setItem = (index: number, patch: Partial<ScoreItem>) => setScoring({ items: scoring.items.map((item, position) => position === index ? { ...item, ...patch } : item) })
    // 评分项按字段与指标判断；评级只按总分判断。
    const total = options.filter(option => option.ref === scoreRef)
    const inputs = options.filter(option => option.ref !== scoreRef)
    return <>
      {scoring.items.map((item, index) => <CaseRow key={index} name={'评分项 ' + (index + 1)} remove={readOnly || scoring.items.length < 2 ? undefined : () => setScoring({ items: scoring.items.filter((_, position) => position !== index) })}
        lead={<TokenInput label="评分项名称" width={6} placeholder={'评分项' + (index + 1)} value={item.name ?? ''} disabled={readOnly} onChange={name => setItem(index, { name: name || undefined })} />}>
        <span className="rule-word">当</span>{conditions(item, group => setItem(index, group), inputs)}
        <span className="rule-word">时加</span><NumberInput label="分值" placeholder="分值" value={item.points} readOnly={readOnly} change={points => setItem(index, { points })} /><span className="rule-word">分</span>
      </CaseRow>)}
      <div className="rule-case-foot">{add('评分项', () => setScoring({ items: [...scoring.items, { conditions: [newTerm(inputs)], points: 10 }] }))}
        <span className="rule-word">起始分</span><NumberInput label="起始分" placeholder="0" value={scoring.base ?? 0} readOnly={readOnly} change={base => setScoring({ base: base || undefined })} />
        <span className="rule-word">总分列名</span><TokenInput label="总分列名" width={6} placeholder="总分" value={scoring.label ?? ''} disabled={readOnly} onChange={label => setScoring({ label: label || undefined })} />
        {!tags.length && add('按总分评级', () => set({ tags: [{ label: '评级', default: '待改进', cases: [['优秀', 80], ['合格', 60]].map(([value, bound]) => ({ value: String(value), conditions: [{ ref: scoreRef, operator: 'gte', value: bound }] })) }] }))}
      </div>
      {tags[0] && <div className="rule-subsection"><strong>按总分评级</strong>
        {branches(0, '等级', total)}
        <div className="rule-case-foot">{add('等级', () => setTag(0, { cases: [...tags[0].cases, { value: '', conditions: [{ ref: scoreRef, operator: 'gte', value: '' }] }] }))}{column(0, '评级列名')}
          {!readOnly && <button type="button" className="rule-add-inline" onClick={() => set({ tags: undefined, hitsOnly: undefined })}>取消评级</button>}</div>
      </div>}
    </>
  }
  return <>
    {filters.map((filter, index) => <CaseRow key={'filter' + index} name={'取舍 ' + (index + 1)} remove={readOnly ? undefined : () => set({ filters: filters.filter((_, position) => position !== index) })}
      lead={<Token label="取舍" tone="action" value={filter.action} disabled={readOnly} onChange={action => set({ filters: filters.map((item, position) => position === index ? { ...item, action } : item) })}>
        <option value="keep">只保留</option><option value="drop">过滤掉</option></Token>}>
      <span className="rule-word">当</span>{conditions(filter, group => set({ filters: filters.map((item, position) => position === index ? { ...item, ...group } : item) }))}
    </CaseRow>)}
    {tags.map((tag, index) => <div key={'tag' + index} className="rule-subsection">
      <div className="rule-case-foot">{column(index, '赋值到新列')}{!readOnly && <button type="button" className="rule-add-inline" onClick={() => set({ tags: tags.filter((_, position) => position !== index), ...(tags.length < 2 ? { hitsOnly: undefined } : {}) })}>移除这一列</button>}</div>
      {branches(index, '取值')}
      <div className="rule-case-foot">{add('分支', () => setTag(index, { cases: [...tag.cases, { ...fresh(), value: '' }] }))}</div>
    </div>)}
    <div className="rule-case-foot">{add('取舍条件', () => set({ filters: [...filters, { ...fresh(), action: 'keep' }] }))}
      {add('按条件赋值', () => set({ tags: [...tags, { label: '', cases: [{ ...fresh(), value: '' }] }] }))}{tags.length > 0 && hitsOnly}</div>
  </>
}

/**
 * 结果的输出字段：点选决定是否输出，拖动或按左右方向键调整先后。columns 是平台映射出的全部结果字段；
 * 刚改动而映射还没有更新时，先按规则中的设置显示，避免点选后状态来回跳动。
 */
function OutputFields({ rule, columns, role, readOnly, change }: {
  rule: StructuredRule; columns: OutputColumn[]; role: (ref: string) => FieldRole | undefined; readOnly: boolean; change: (outputs: StructuredRule['outputs']) => void
}) {
  const [dragged, setDragged] = useState<string>()
  const settings = rule.outputs ?? []
  const position = (ref: string) => { const at = settings.findIndex(item => item.ref === ref); return at < 0 ? settings.length : at }
  const list = columns.map(column => ({ ...column, hidden: !!settings.find(item => item.ref === column.ref)?.hidden })).sort((a, b) => position(a.ref) - position(b.ref))
  if (!list.length) return <span className="rule-word">补全上面的对象或指标后，在这里点选要输出的字段</span>
  const save = (next: OutputColumn[]) => change(next.map(({ ref, hidden }) => ({ ref, ...(hidden ? { hidden } : {}) })))
  /** 把一个字段移到另一个位置，其余依次顺移。 */
  const move = (ref: string, to: number) => {
    const from = list.findIndex(item => item.ref === ref)
    if (from < 0 || to < 0 || to >= list.length || from === to) return
    const next = [...list]
    next.splice(to, 0, ...next.splice(from, 1))
    save(next)
  }
  const shown = list.filter(item => !item.hidden).length
  return <div className="rule-outputs">
    <div className="rule-outputs-head">
      <span className="rule-word">已选 {shown} / {list.length} 个字段</span>
      {!readOnly && <>
        <button type="button" className="rule-add-inline" disabled={shown === list.length} onClick={() => save(list.map(item => ({ ...item, hidden: false })))}>全选</button>
        <button type="button" className="rule-add-inline" disabled={!shown} onClick={() => save(list.map(item => ({ ...item, hidden: true })))}>全不选</button>
        {settings.length > 0 && <button type="button" className="rule-add-inline" onClick={() => change(undefined)}>恢复默认</button>}
      </>}
    </div>
    <div className="rule-outputs-list" role="group" aria-label="输出字段">{list.map((item, index) => <button key={item.ref} type="button" className="rule-token rule-output"
      data-tone={item.hidden ? undefined : role(item.ref)} aria-pressed={!item.hidden} disabled={readOnly} draggable={!readOnly} data-dragged={dragged === item.ref || undefined}
      title={item.name + (readOnly ? '' : '：点击选择或取消，拖动调整先后')}
      onClick={() => save(list.map(entry => entry.ref === item.ref ? { ...entry, hidden: !entry.hidden } : entry))}
      onKeyDown={event => {
        const step = event.key === 'ArrowLeft' ? -1 : event.key === 'ArrowRight' ? 1 : 0
        if (step) { event.preventDefault(); move(item.ref, index + step) }
      }}
      onDragStart={event => { event.dataTransfer.effectAllowed = 'move'; event.dataTransfer.setData('text/plain', item.name); setDragged(item.ref) }}
      onDragEnd={() => setDragged(undefined)}
      onDragOver={event => dragged && event.preventDefault()}
      onDrop={event => { event.preventDefault(); if (dragged) move(dragged, index); setDragged(undefined) }}>
      {item.hidden ? <Plus size={13} aria-hidden="true" /> : <Check size={13} aria-hidden="true" />}<span>{item.name}</span>
    </button>)}</div>
  </div>
}

/** 表单的一段：编号与标题在左，内容在右。 */
function FormStep({ title, hint, children }: { title: string; hint?: string; children: ReactNode }) {
  return <section className="rule-step"><h4 title={hint}>{title}</h4><div className="rule-step-body">{children}</div></section>
}

/**
 * 一个数据集的表单，自上而下是业务人员的思考顺序：用哪些明细、判断谁、看哪些指标、有哪些规则、输出什么。
 * 对象、指标与输出只配置一次，由其中的各条业务规则共用。
 * 指标平时只显示名称，点开才编辑；关联、期间与排序不是每条规则都要，收在「更多设置」中并注明已设了哪些。
 */
function RuleForm({ rule, fields, role, readOnly, change, loadValues, choices, chooseRelated, columns, issues }: {
  rule: StructuredRule; fields: RuleField[]; role: (field: Field) => FieldRole; readOnly: boolean; change: (rule: StructuredRule) => void
  loadValues?: LoadValues; choices: DatasetChoice[]; chooseRelated: (index: number, value: string) => void
  /** 平台映射出的结果字段，供选择输出哪些。 */
  columns: OutputColumn[]
  /** 某条业务规则待修正的问题。 */
  issues: (index: number) => Issue[]
}) {
  const [editing, setEditing] = useState<string>()
  // 切换到逐行之前的汇总配置，切换回来时据此恢复维度与统计方式。
  const [summary, setSummary] = useState<StructuredRule>()
  // 正在为数据集挑选新规则的类型。
  const [picking, setPicking] = useState(false)
  const parts = rule.parts ?? []
  const byId = new Map(fields.map(field => [field.fieldId, field]))
  const dimensions = rule.dimensions ?? []
  const metrics = rule.metrics ?? []
  const sort = rule.sort ?? []
  // 引用的其他指标按数值处理；它不是数值时由服务端说明原因。
  const isNumeric = (id?: string) => !!metricRef(id) || numericTypes.has(byId.get(id ?? '')?.type ?? '')
  /**
   * 写回规则，并让各子句保持一致，作者不必逐项调整：分组统计时每个指标都要有聚合方式（数值默认合计，其余默认计数）；
   * 期间不再是维度时取消期间，以及依赖期间的累计、环比与同比。
   */
  const set = (patch: Partial<StructuredRule>) => {
    const next = { ...rule, ...patch }
    const period = next.periodFieldId && next.dimensions?.includes(next.periodFieldId) ? next.periodFieldId : undefined
    const isGrouped = grouped(next)
    change({
      ...next, periodFieldId: period,
      metrics: next.metrics?.map(metric => ({
        ...metric,
        aggregation: isGrouped && !metric.aggregation ? isNumeric(metric.fieldId) ? 'sum' : 'count' : metric.aggregation,
        // 统计条件只对汇总的指标有意义，改为逐行时一并去掉。
        ...(isGrouped ? {} : { where: undefined, rightWhere: undefined }),
        transform: !period && periodTransforms.has(metric.transform ?? '') ? undefined : metric.transform,
      })),
    })
  }
  const valueOptions = refOptions(rule, fields, role, 'result')
  // 排序可以使用各条评分规则的总分。
  const resultOptions = [...valueOptions, ...scoreOptions(parts)]
  const isGrouped = grouped(rule)
  const setMetric = (index: number, patch: Partial<Metric>) => set({ metrics: metrics.map((metric, position) => {
    if (position !== index) return metric
    const next = { ...metric, ...patch }
    // 换成另一个数据集的字段后，原来的统计条件不再适用。
    if (relatedId(next.fieldId) !== relatedId(metric.fieldId)) next.where = undefined
    if (!next.operator || relatedId(next.rightFieldId) !== relatedId(metric.rightFieldId)) next.rightWhere = undefined
    // 文字字段不能求和、平均或参与运算。
    if (!isNumeric(next.fieldId)) {
      if (next.aggregation === 'sum' || next.aggregation === 'avg') next.aggregation = isGrouped ? 'count' : ''
      // 计数的结果是数值，可以继续运算，例如 已完成订单数 ÷ 订单数。
      if (next.aggregation !== 'count' && next.aggregation !== 'count_distinct') next.operator = next.rightFieldId = next.rightWhere = next.rightValue = undefined
    }
    return next
  }) })
  const newMetric = (): Metric => {
    const field = fields.find(item => role(item) === 'metric' && !metrics.some(metric => metric.fieldId === item.fieldId && !metric.operator && !metric.transform))
      ?? fields.find(item => role(item) === 'metric') ?? fields[0]
    return { metricId: newId('m_'), aggregation: isGrouped ? isNumeric(field?.fieldId) ? 'sum' : 'count' : '', fieldId: field?.fieldId ?? '' }
  }
  const free = fields.filter(field => !dimensions.includes(field.fieldId))
  // 平均值等基准可以限定在某个维度取值内统计；期间已单独划分，只有一个维度时没有可限定的范围。
  const period = !!rule.periodFieldId
  const withinIds = dimensions.filter(id => id !== rule.periodFieldId)
  const within: Within = { period, fields: withinIds.length + (period ? 1 : 0) > 1 ? withinIds.filter(id => byId.has(id)).map(id => byId.get(id)!) : [] }
  /** 指标的名称：普通指标放在最后，计算指标放在等号左侧。 */
  const metricName = (metric: Metric, index: number) => <TokenInput label="指标名称（可选）" width={metric.operator ? 8 : 4} placeholder={metric.operator ? '名称，如 利润' : '命名'}
    value={metric.name ?? ''} disabled={readOnly} onChange={name => setMetric(index, { name: name || undefined })} />
  /** 一个指标的算法：聚合、字段、统计条件、运算与变换。运算时写成公式，如 利润 = 合计 收入 − 合计 成本，或 成本 = 合计 成本（万元） × 10000。
   *  两侧除字段外还可以选已有的指标，第二项还可以是固定数值。聚合方式只对字段有意义，写在第一个字段之前。 */
  const metricEditor = (metric: Metric, index: number) => {
    const counted = metric.aggregation === 'count' || metric.aggregation === 'count_distinct'
    // 只列出不会造成循环引用的指标。
    const reusable = metrics.filter(item => !dependsOn(metrics, item.metricId, metric.metricId))
    /** 可引用的指标选项；current 已失效时单独标出。 */
    const metricOptions = (current?: string) => <>
      {metricRef(current) && !reusable.some(item => item.metricId === metricRef(current)) && <option value={current}>已移除的指标</option>}
      {reusable.length > 0 && <optgroup label="已有的指标">
        {reusable.map(item => <option key={item.metricId} value={metricPrefix + item.metricId}>{metricLabel(item, byId, metrics)}</option>)}
      </optgroup>}
    </>
    const missing = (ref?: string) => !!ref && (metricRef(ref) ? !reusable.some(item => item.metricId === metricRef(ref)) : !byId.has(ref))
    const aggregationToken = <Token label="聚合方式" tone="operator" value={metric.aggregation ?? ''} disabled={readOnly} onChange={aggregation => setMetric(index, { aggregation })}>
      {/* 选了维度后必须汇总；文字字段只能计数或取最大最小。 */}
      {aggregations.filter(([value]) => (value || !dimensions.length) && (isNumeric(metric.fieldId) || value !== 'sum' && value !== 'avg'))
        .map(([value, label]) => <option key={value} value={value}>{label}</option>)}
    </Token>
    const constant = metric.rightValue !== undefined
    const rightField = !!metric.operator && !constant && !metricRef(metric.rightFieldId)
    return <>
        {metric.operator && <>{metricName(metric, index)}<span className="rule-word">=</span></>}
        {!metricRef(metric.fieldId) && aggregationToken}
        <Token label="指标的字段" tone={metricRef(metric.fieldId) ? 'metric' : byId.has(metric.fieldId) ? role(byId.get(metric.fieldId)!) : undefined} value={metric.fieldId} disabled={readOnly}
          invalid={missing(metric.fieldId)} onChange={fieldId => setMetric(index, { fieldId })}>
          <FieldOptions fields={fields} role={role} roles={['metric', 'attribute', 'dimension']} placeholder="选择字段">{metric.operator && metricOptions(metric.fieldId)}</FieldOptions>
          {!metricRef(metric.fieldId) && missing(metric.fieldId) && <option value={metric.fieldId}>已移除的字段</option>}
        </Token>
        {isGrouped && metric.fieldId && !metricRef(metric.fieldId) && <OperandWhere fieldId={metric.fieldId} where={metric.where} fields={fields} role={role} readOnly={readOnly} loadValues={loadValues}
          name="第一个字段" change={where => setMetric(index, { where })} />}
        {(isNumeric(metric.fieldId) || metric.operator || counted) && <Token label="运算" tone="operator" value={metric.operator ?? ''} disabled={readOnly}
          onChange={operator => setMetric(index, operator ? { operator, rightFieldId: constant ? undefined : metric.rightFieldId ?? (metric.where ? metric.fieldId : undefined) }
            : { operator: undefined, rightFieldId: undefined, rightValue: undefined })}>
          {/* 左侧带统计条件时多半是求占比，右侧先给出同一个字段。引用已有的指标时必须有运算，不能取消。 */}
          {arithmetic.filter(([value]) => value || !metricRef(metric.fieldId)).map(([value, label]) => <option key={value} value={value}>{value || !metric.operator ? label : '取消运算'}</option>)}
        </Token>}
        {/* 两侧字段使用同一种聚合方式，在第二个字段前写明；第一项是已有的指标时在这里选择。 */}
        {rightField && (metricRef(metric.fieldId) ? aggregationToken
          : metric.aggregation && <span className="rule-word">{aggregations.find(([value]) => value === metric.aggregation)?.[1]}</span>)}
        {metric.operator && <Token label="运算的第二项" tone={constant ? 'operator' : 'metric'} value={constant ? constantOption : metric.rightFieldId ?? ''} disabled={readOnly} invalid={missing(metric.rightFieldId)}
          onChange={value => setMetric(index, value === constantOption ? { rightFieldId: undefined, rightWhere: undefined, rightValue: '' } : { rightFieldId: value, rightValue: undefined })}>
          <FieldOptions fields={fields} role={role} roles={counted ? ['metric', 'attribute', 'dimension'] : ['metric']} placeholder="选择字段或数值">
            <option value={constantOption} data-hint="直接填写数字，如 10000">固定数值</option>
            {metricOptions(metric.rightFieldId)}
          </FieldOptions>
          {!metricRef(metric.rightFieldId) && missing(metric.rightFieldId) && <option value={metric.rightFieldId}>已移除的字段</option>}
        </Token>}
        {metric.operator && constant && <TokenInput label="固定数值" numeric width={6} placeholder="如 10000" value={valueText(metric.rightValue)} disabled={readOnly}
          onChange={text => setMetric(index, { rightValue: storedValue(text, true) })} />}
        {isGrouped && rightField && metric.rightFieldId && <OperandWhere fieldId={metric.rightFieldId} where={metric.rightWhere} fields={fields} role={role} readOnly={readOnly}
          loadValues={loadValues} name="第二个字段" change={rightWhere => setMetric(index, { rightWhere })} />}
        <Token label="再求" tone="operator" value={metric.transform ?? ''} disabled={readOnly} onChange={transform => setMetric(index, { transform: transform || undefined })}>
          {/* 累计、环比与同比要先在「更多设置」中指定期间，未指定时不可选。 */}
          {transforms.map(([value, label]) => <option key={value} value={value} disabled={periodTransforms.has(value) && !rule.periodFieldId}
            data-hint={periodTransforms.has(value) && !rule.periodFieldId ? '需先在「更多设置」中指定期间' : transformHints[value]}>{label}</option>)}
        </Token>
        {!metric.operator && metricName(metric, index)}
    </>
  }
  const own = fields.filter(field => !field.group)
  const trend = rule.kind === 'trend'
  /** 汇总后判断与逐行判断之间切换：已填写的内容尽量保留，见 toRows 与 toGroups。 */
  const setGrouped = (next: boolean) => {
    if (next === isGrouped) return
    if (next) return change(toGroups(rule, summary, own, fields, role))
    setSummary(rule)
    change(toRows(rule, fields, role))
  }
  const configured = [rule.related?.length ? `关联 ${rule.related.length} 个数据集` : '', rule.periodFieldId ? '期间' : '',
    sort.length ? '排序' : '', rule.limit ? `取前 ${rule.limit} 行` : ''].filter(Boolean)
  const metric = metrics.find(item => item.metricId === editing)
  const metricIndex = metric ? metrics.indexOf(metric) : -1
  const dimensionChips = <>
    {dimensions.map((id, index) => <span key={id} className="rule-token rule-token-chip" data-tone="dimension" data-invalid={!byId.has(id) || undefined}>
      {byId.has(id) ? fieldName(byId.get(id)!) : '已移除的字段'}
      {!readOnly && <button type="button" aria-label={'移除维度 ' + (byId.has(id) ? fieldName(byId.get(id)!) : id)}
        onClick={() => set({ dimensions: dimensions.filter((_, position) => position !== index) })}><X size={13} aria-hidden="true" /></button>}
    </span>)}
    {!readOnly && <Token label="添加维度" tone="dimension" value="" onChange={id => id && set({ dimensions: [...dimensions, id] })}>
      <FieldOptions fields={free} role={role} roles={['dimension', 'attribute', 'metric']} placeholder={dimensions.length ? '＋ 维度' : '全部数据（可选维度）'} />
    </Token>}
  </>
  const more = <details className="rule-more">
    <summary>更多设置<small>{configured.length ? '已设：' + configured.join('、') : '关联数据集、期间、排序'}</small></summary>
    <div className="rule-clauses">
      <RelatedClause rule={rule} fields={fields} role={role} choices={choices} readOnly={readOnly} change={related => set(withRelated(rule, related))} choose={chooseRelated} />
      {dimensions.length > 0 && <Clause label="期间" hint="把一个维度指定为期间后，指标可以求累计、环比与同比">
        <Token label="期间字段" tone="operator" value={rule.periodFieldId ?? ''} disabled={readOnly} onChange={periodFieldId => set({ periodFieldId: periodFieldId || undefined })}>
          <option value="">无</option>
          {dimensions.filter(id => byId.has(id)).map(id => <option key={id} value={id}>{fieldName(byId.get(id)!)}</option>)}
        </Token>
        <span className="rule-word">指定后，指标可以再求累计、环比与同比</span>
      </Clause>}
    {(sort.length > 0 || !!rule.limit) && <Clause label="排序" hint="结果的排列顺序，以及只取前几行" remove={readOnly ? undefined : () => set({ sort: undefined, limit: undefined })}>
      {sort.map((item, index) => <span key={index} className="rule-metric">
        <Token label="排序依据" tone={resultOptions.find(option => option.ref === item.ref)?.tone} value={item.ref} disabled={readOnly}
          invalid={!!item.ref && !resultOptions.some(option => option.ref === item.ref)}
          onChange={ref => set({ sort: sort.map((entry, position) => position === index ? { ...entry, ref } : entry) })}>
          <RefOptions options={resultOptions} value={item.ref} placeholder="选择字段或指标" />
        </Token>
        <Token label="排序方向" tone="operator" value={item.direction ?? 'desc'} disabled={readOnly}
          onChange={direction => set({ sort: sort.map((entry, position) => position === index ? { ...entry, direction } : entry) })}>
          <option value="desc">从高到低</option>
          <option value="asc">从低到高</option>
        </Token>
        {!readOnly && <button type="button" className="rule-inline-remove" aria-label="移除这项排序" onClick={() => set({ sort: sort.filter((_, position) => position !== index) })}><X size={13} aria-hidden="true" /></button>}
      </span>)}
      {!readOnly && <button type="button" className="rule-add-inline" onClick={() => set({ sort: [...sort, { ref: resultOptions[0]?.ref ?? '', direction: 'desc' }] })}>＋ 排序依据</button>}
      <span className="rule-word">取前</span>
      <TokenInput label="取前几行" numeric width={4} placeholder="全部" value={rule.limit ? String(rule.limit) : ''} disabled={readOnly}
        onChange={text => set({ limit: Math.max(0, Math.floor(Number(text)) || 0) || undefined })} />
      <span className="rule-word">行</span>
    </Clause>}
      {!readOnly && <div className="rule-clause-add" role="group" aria-label="添加设置">
        <button type="button" onClick={() => set({ related: [...rule.related ?? [], { datasetId: '' }] })}>关联数据集</button>
        {!sort.length && !rule.limit && <button type="button" onClick={() => set({ sort: [{ ref: resultOptions[0]?.ref ?? '', direction: 'desc' }] })}>排序与取前</button>}
      </div>}
    </div>
  </details>
  // 过滤在明细上进行，先于汇总与各条规则，因此放在对象之前。
  const scope = <FormStep title="过滤" hint="先筛选明细，再汇总或逐行判断；筛掉的明细不参与任何计算">
    {rule.scope ? <>
      <span className="rule-word">仅看</span>
      <div className="rule-scope"><GroupEditor group={rule.scope} options={refOptions(rule, trend ? own : fields, role, 'scope')} readOnly={readOnly} loadValues={loadValues} rank={false}
        change={next => change({ ...rule, scope: next })} /></div>
      <span className="rule-word rule-scope-end">的明细{isGrouped || trend ? '，再汇总' : ''}
        {!readOnly && <button type="button" className="rule-inline-remove" aria-label="移除过滤条件" onClick={() => change({ ...rule, scope: undefined })}><X size={14} aria-hidden="true" /></button>}</span>
    </> : <>
      {!readOnly && <button type="button" className="rule-add-inline" onClick={() => change({ ...rule, scope: { conditions: [newTerm(refOptions(rule, trend ? own : fields, role, 'scope'), true)] } })}>＋ 过滤条件</button>}
      <span className="rule-word">{isGrouped || trend ? '汇总前先筛选明细，未设置时全部参与汇总' : '先筛选明细，未设置时判断全部明细'}</span>
    </>}
  </FormStep>
  // 输出放在最后：前面各段决定结果有哪些字段，这里只决定交付哪些、按什么先后。
  const output = <FormStep title="输出" hint="结果包含哪些字段、按什么先后；不输出的字段仍可用于判断与排序">
    <OutputFields rule={rule} columns={columns} readOnly={readOnly} change={outputs => change({ ...rule, outputs })}
      role={ref => metricRef(ref) ? 'metric' : dimensions.includes(ref) ? 'dimension' : byId.has(ref) ? role(byId.get(ref)!) : undefined} />
  </FormStep>
  const setPart = (index: number, next: Part) => set({ parts: parts.map((item, position) => position === index ? next : item) })
  const addPart = (template: Template) => {
    const part: Part = { partId: newId('r_') }
    set({ parts: [...parts, distinctColumns(partOf(part, withTemplate(partView(rule, part), template, fields, role)), parts)] })
    setPicking(false)
  }
  /** 条件表达式的两种写法：条件组合，或按期间判断连续增长、下降。后者按期间另行汇总，结果的行与列都不同，因此单独使用一个数据集。 */
  const mode = <Segmented label="判断方式" active={trend ? 'trend' : 'combine'} className="rule-role-switch rule-mode">
    <button type="button" aria-pressed={!trend} disabled={readOnly} onClick={() => trend && change(normalized(withTemplate(rule, 'expression', fields, role)))}>条件组合</button>
    <button type="button" aria-pressed={trend} disabled={readOnly || parts.length > 1} title={parts.length > 1 ? '连续增长或下降的结果与其他规则不同，需要再添加一次数据集单独配置' : undefined} onClick={() => {
      if (trend) return
      // 趋势判断只用本数据集：关联数据集与引用它的范围条件不沿用。
      const period = own.find(field => (field.type === 'date' || field.type === 'timestamp') && field.fieldId !== rule.periodFieldId)
      const local = !leaves(rule.scope).some(term => relatedId(term.ref) || relatedId(term.base?.ref))
      change({ ruleId: rule.ruleId, enabled: rule.enabled, datasetId: rule.datasetId, template: 'expression', kind: 'trend', scope: local ? rule.scope : undefined,
        dimensions: dimensions.filter(id => !relatedId(id) && id !== period?.fieldId && id !== rule.periodFieldId),
        subject: { aggregation: 'sum', fieldId: own.find(field => role(field) === 'metric')?.fieldId ?? '' },
        condition: { operator: 'rising', periodFieldId: period?.fieldId ?? rule.periodFieldId }, action: { type: 'keep' } })
    }}>连续增长或下降</button>
  </Segmented>
  if (trend) return <>
    {scope}
    <FormStep title="规则">{mode}<TrendSentence rule={rule} fields={own} role={role} readOnly={readOnly} change={change} loadValues={loadValues} /></FormStep>
    {output}
  </>
  return <>
    {scope}
    <FormStep title="对象" hint="判断的是什么：汇总后的每个对象，或每一行明细">
      <Segmented label="判断方式" active={isGrouped ? 'group' : 'row'} className="rule-role-switch rule-mode">
        <button type="button" aria-pressed={isGrouped} disabled={readOnly} onClick={() => setGrouped(true)}>汇总后判断</button>
        <button type="button" aria-pressed={!isGrouped} disabled={readOnly} onClick={() => setGrouped(false)}>逐行判断</button>
      </Segmented>
      {isGrouped ? <>{dimensions.length > 0 && <span className="rule-word">每个</span>}{dimensionChips}</> : <span className="rule-word">每一行明细</span>}
    </FormStep>
    <FormStep title="指标" hint="判断要用到的数，点名称修改算法；逐行判断时可直接用字段，需要两个字段运算时再加指标">
      {metrics.map((item, index) => <span key={item.metricId} className="rule-token rule-token-chip rule-metric-chip" data-tone="metric" data-active={item.metricId === editing || undefined}>
        <button type="button" className="rule-metric-name" aria-expanded={item.metricId === editing} title="点击修改算法" aria-label={'修改指标 ' + metricLabel(item, byId, metrics)}
          onClick={() => setEditing(item.metricId === editing ? undefined : item.metricId)}>{metricLabel(item, byId, metrics)}</button>
        {!readOnly && <button type="button" aria-label={'移除指标 ' + metricLabel(item, byId, metrics)}
          onClick={() => set({ metrics: metrics.filter((_, position) => position !== index) })}><X size={13} aria-hidden="true" /></button>}
      </span>)}
      {!readOnly && <button type="button" className="rule-add-inline" onClick={() => { const added = newMetric(); set({ metrics: [...metrics, added] }); setEditing(added.metricId) }}>＋ 指标</button>}
      {/* 计算指标：直接给出「第一项、运算、第二项」，第二项由作者选择，避免默认凑出没有意义的公式。 */}
      {!readOnly && <button type="button" className="rule-add-inline" title="用字段、已有的指标或固定数值算出新指标，如 利润 = 收入 − 成本、成本（万元） = 成本 ÷ 10000" onClick={() => {
        const field = own.find(item => role(item) === 'metric')
        const added: Metric = { metricId: newId('m_'), aggregation: isGrouped ? 'sum' : '', fieldId: field?.fieldId ?? '', operator: '-', rightFieldId: '' }
        set({ metrics: [...metrics, added] })
        setEditing(added.metricId)
      }}>＋ 计算指标</button>}
      {metric && <div className="rule-metric-editor">{metricEditor(metric, metricIndex)}
        <button type="button" className="rule-add-inline" onClick={() => setEditing(undefined)}>完成</button></div>}
    </FormStep>
    <FormStep title="规则" hint="可以添加多条，从上到下依次执行，共同写入这个数据集的一份结果">
      {parts.length > 0 && <ol className="rule-parts" aria-label="业务规则">{parts.map((part, index) => {
        const view = partView(rule, part)
        const template = templateOf(view)
        const label = '规则 ' + (index + 1)
        const Icon = templates.find(item => item.value === template)!.icon
        // 本条规则自己的总分在前，其后是排在前面的评分规则的总分。
        const options = [...refOptions(view, fields, role, 'result'), ...scoreOptions(parts.slice(0, index))]
        const problems = part.disabled ? [] : issues(index)
        return <li key={part.partId} className="rule-part" data-disabled={part.disabled || undefined}>
          <div className="rule-sentence-head">
            <span className="rule-template-icon"><Icon size={16} aria-hidden="true" /></span>
            <Token label={label + ' 的类型'} tone="dataset" value={template} disabled={readOnly}
              onChange={value => setPart(index, distinctColumns(partOf(part, withTemplate(view, value as Template, fields, role)), parts.filter(item => item !== part)))}>
              {templates.map(item => <option key={item.value} value={item.value} data-hint={item.summary}>{item.label}</option>)}
            </Token>
            <TokenInput label={label + ' 的名称（可选）'} width={8} placeholder="规则名称" value={part.name ?? ''} disabled={readOnly} onChange={name => setPart(index, { ...part, name: name || undefined })} />
            {part.disabled && <Badge>已停用</Badge>}
            {!readOnly && <span className="rule-sentence-actions">
              <label className="check"><input type="checkbox" checked={!part.disabled} onChange={event => setPart(index, { ...part, disabled: event.target.checked ? undefined : true })} />启用</label>
              {parts.length > 1 && <OrderButtons name={label} index={index} length={parts.length} move={(from, to) => {
                const next = [...parts]
                next.splice(to, 0, ...next.splice(from, 1))
                set({ parts: next })
              }} />}
              <Button className="icon-button" title={'复制' + label} aria-label={'复制' + label} onClick={() => set({ parts: [...parts.slice(0, index + 1),
                distinctColumns({ ...structuredClone(part), partId: newId('r_') }, parts), ...parts.slice(index + 1)] })}><Copy size={16} aria-hidden="true" /></Button>
              <RemoveButton name={'删除' + label} onClick={() => set({ parts: parts.filter((_, position) => position !== index), sort: rule.sort?.filter(item => item.ref !== scorePrefix + part.partId) })} />
            </span>}
          </div>
          {template === 'expression' && parts.length === 1 && mode}
          <div className="rule-cases"><TemplateBody template={template} rule={view} options={options} readOnly={readOnly} set={patch => setPart(index, partOf(part, { ...view, ...patch }))} loadValues={loadValues} within={within} /></div>
          {problems.length > 0 && <ul className="rule-sentence-issues" role="status">{problems.map((issue, position) => <li key={position}>{issue.message}</li>)}</ul>}
        </li>
      })}</ol>}
      {!readOnly && (picking || !parts.length ? <TemplateGallery cancel={parts.length ? () => setPicking(false) : undefined} choose={addPart} />
        : <button type="button" className="rule-add-inline" onClick={() => setPicking(true)}>＋ 添加规则</button>)}
      {readOnly && !parts.length && <span className="rule-word">没有业务规则，直接输出上面的统计结果</span>}
    </FormStep>
    {more}
    {output}
  </>
}

/** 字段角色：逐个字段选择维度、指标或属性；与按类型推断的角色不同时才写入配置。 */
function FieldRoles({ datasetId, name, fields, role, readOnly, change }: {
  datasetId: string; name: string; fields: Field[]; role: (field: Field) => FieldRole; readOnly: boolean
  change: (fieldId: string, role: FieldRole) => void
}) {
  const counts = roleOrder.map(item => fields.filter(field => role(field) === item).length)
  return <details className="rule-flow-disclosure rule-field-roles">
    <summary>字段角色 · {name}<span className="disclosure-count">{roleOrder.map((item, index) => `${roleLabels[item]} ${counts[index]}`).join(' · ')}</span>
      <small>数值默认为指标，其余默认为维度；可逐个调整</small></summary>
    <ul className="rule-role-list" aria-label={name + ' 的字段角色'}>{fields.map(field => {
      const current = role(field)
      return <li key={datasetId + field.fieldId}>
        <span className="rule-role-name" title={field.fieldId}>{fieldName(field)}</span>
        <Segmented label={fieldName(field) + ' 的角色'} active={current} className="rule-role-switch">
          {roleOrder.map(item => <button key={item} type="button" aria-pressed={current === item} disabled={readOnly}
            // 文字不能当指标求和；数值可以当维度分组（如年份）。
            hidden={item === 'metric' && !numericTypes.has(field.type)}
            onClick={() => change(field.fieldId, item)}>{roleLabels[item]}</button>)}
        </Segmented>
      </li>
    })}</ul>
  </details>
}

/** 数据集没有单独设置过（筛选、唯一键、接口入参、参数绑定）：不再被规则使用时可以直接移出。 */
function pristine(dataset: SceneDataset, config: JsonObject) {
  const bound = unitParameterBindings(config).some(parameter => parameter.bindings?.some(target => target.datasetId === dataset.datasetId))
  return !dataset.filter && !dataset.uniqueKey?.length && !dataset.apiInputFilters?.length && !dataset.apiInputParams?.length && !bound
}

/**
 * 把按结果表读取取值的函数绑定到一条规则上；related 是关联数据集到结果表的对应，关联字段从它自己的结果表读取。
 * 函数保持稳定，避免每次渲染都重新读取。
 */
function RuleValues({ tableId, related, load, children }: {
  tableId?: string; related: Record<string, string>; load?: (tableId: string, fieldId: string, signal: AbortSignal) => Promise<unknown[]>
  children: (loadValues?: LoadValues) => ReactNode
}) {
  const key = JSON.stringify(related)
  const bound = useMemo(() => {
    if (!tableId || !load) return undefined
    const tables = JSON.parse(key) as Record<string, string>
    return (ref: string, signal: AbortSignal) => {
      const id = relatedId(ref)
      const table = id ? tables[id] : tableId
      return table ? load(table, id ? ref.slice((relatedPrefix + id + ':').length) : ref, signal) : Promise.resolve([])
    }
  }, [tableId, key, load])
  return <>{children(bound)}</>
}

const builderHelp = [
  '先添加数据集，再为它添加一条或多条规则，全部点选，不需要写文字。同一个数据集的规则共同决定一份输出，保存后由平台自动映射为算子链路。',
  '过滤：在汇总或逐行判断之前先筛选明细，筛掉的不参与计算；要筛选汇总后的结果，请添加阈值规则。',
  '执行先后：规则从上到下依次执行，前面过滤掉的不再参与后面的判断；后面的规则可以使用前面评分规则的总分。',
  '对象与指标：每个数据集只选一次，各条规则共用。同一数据集需要另一种汇总方式时，再添加一次该数据集，得到另一份输出。',
  '· 分类规则：每个对象归入一个类别，从上到下取第一个满足的。',
  '· 标签规则：满足条件就打上标签，一个对象可以有多个标签，每个标签一列。',
  '· 风险规则：按条件判定高、中、低风险，可只列出有风险的对象。',
  '· 阈值规则：指标达到界限时只保留、过滤掉或加上预警标记。界限可以是固定数值、平均值或另一个指标。',
  '· 评分规则：满足条件时加分或扣分（填负数），得出总分，可再按总分评级。',
  '· 条件表达式：自由组合多个条件，或判断指标是否连续增长、下降。条件之间点「且 / 或」切换。',
  '括号：每类规则的条件都可以点「＋ 括号」，括号内外各有自己的「且 / 或」，例如 金额超过 1000 且（状态为已退货 或 状态为待发货）。',
  '指标：点名称修改算法。可只统计满足条件的明细，或求占全部的比例、排名。',
  '计算指标：用加减乘除得出新指标，例如 利润 = 收入 − 成本。第二项可以是固定数值，用来换算单位：元换成万元 ÷ 10000，万元换成元 × 10000。',
  '算好的指标可以继续参与其他计算，例如先算 成本（元），再算 利润 = 收入 − 成本（元），先后顺序由平台安排。',
  '输出：每个数据集的最后点选结果包含哪些字段，各条规则新增的列也在其中，拖动可调整先后。默认全部输出；不输出的字段仍可用于判断与排序。',
  '更多设置：关联另一个数据集、只看部分数据（如本月）、指定期间以计算环比与同比、排序与取前几行。',
].join('\n')

/**
 * 规则配置卡片的内容：规则列表与字段角色。mapping 由外层请求，用来在每条规则旁显示链路编号与无法映射的原因。
 */
export function RuleBuilder({ config, change, readOnly, tables, openDataScope, mapping, loadFieldValues }: SceneEditProps & {
  tables?: SourceTable[]; openDataScope?: () => void; mapping?: RuleMapping
  /** 读取结果表某个字段的实际取值，供比较值点选。 */
  loadFieldValues?: (tableId: string, fieldId: string, signal: AbortSignal) => Promise<unknown[]>
}) {
  const titleId = useId()
  // 当前展开的数据集；没有点过时，只有一个就直接展开。
  const [opened, setOpened] = useState<string | null>()
  // 展开、收起、排序与删除时，其余规则平滑移到新位置。
  const list = useRef<HTMLOListElement>(null)
  useListMotion(list, ':scope > li')
  // 刚添加或复制的规则：列表较长时它可能在屏幕外，出现后滚动到可见处。
  const fresh = useRef<string>(undefined)
  const reveal = (ruleId: string) => { fresh.current = ruleId; setOpened(ruleId) }
  const linked = sceneDatasets(config, tables)
  const datasets = linked.filter(dataset => dataset.tableId)
  const names = sceneDatasetNames(linked, tables)
  const rules = structuredRules(config).map(normalized)
  // 数据集目录中可选的数据集（最新修订）；已加入本单元的表不重复列出。
  const catalog = (tables ?? []).filter(table => table.assetKind && table.current && !datasets.some(dataset => dataset.tableId === table.tableId))
  const overrides = objectValue(config.fieldRoles) as Record<string, Record<string, FieldRole> | undefined>
  const tableOf = (datasetId: string, among = datasets) => tables?.find(table => table.tableId === among.find(dataset => dataset.datasetId === datasetId)?.tableId)
  const fieldsOf = (datasetId: string) => tableOf(datasetId)?.fields ?? []
  const roleOf = (datasetId: string) => (field: Field) => overrides[datasetId]?.[field.fieldId] ?? defaultRole(field)
  /**
   * 写回规则，并让单元的数据集与规则保持一致：added 是本次从目录选入的数据集；
   * 不再被任何规则使用、也没有单独设置过的数据集移出，对应的字段角色一并清除。
   */
  const update = (next: StructuredRule[], added?: SceneDataset) => {
    const usedIds = new Set(next.flatMap(rule => [rule.datasetId, ...(rule.related ?? []).map(item => item.datasetId)]))
    const all = added ? [...linked, added] : linked
    const kept = all.filter(dataset => usedIds.has(dataset.datasetId) || !pristine(dataset, config))
    const base = kept.length !== linked.length || added ? withSceneDatasets(config, kept) : config
    const roles = Object.fromEntries(Object.entries(overrides).filter(([id]) => kept.some(dataset => dataset.datasetId === id)))
    change({ ...base, structuredRules: next, fieldRoles: Object.keys(roles).length ? roles : undefined })
  }
  const issuesOf = (index: number) => (mapping?.issues ?? []).filter(issue => issue.field?.startsWith(`/config/structuredRules/${index}/`))
  const setRole = (datasetId: string, fieldId: string, role: FieldRole) => {
    const field = fieldsOf(datasetId).find(item => item.fieldId === fieldId)
    const current = { ...overrides[datasetId] }
    // 与推断的角色相同时不保存，配置里只留作者改过的字段。
    if (field && defaultRole(field) === role) delete current[fieldId]
    else current[fieldId] = role
    const next = { ...overrides, [datasetId]: current }
    if (!Object.keys(current).length) delete next[datasetId]
    change({ ...config, fieldRoles: Object.keys(next).length ? next : undefined })
  }
  /** 规则改用另一个数据集：已在单元中的直接引用；从目录选取的先加入单元。规则内容按新数据集的字段重新给出。 */
  const chooseDataset = (index: number, value: string) => {
    const rule = rules[index]
    const replace = (datasetId: string, fields: Field[], added?: SceneDataset) => {
      const base = { ...newRule(datasetId, fields, roleOf(datasetId)), ruleId: rule.ruleId, enabled: rule.enabled, name: rule.name }
      // 规则的类型与名称保留，条件按新数据集的字段重新给出；趋势判断改为条件组合。
      const before: Part[] = rule.kind === 'trend' ? [{ partId: newId('r_'), template: 'expression' }] : rule.parts ?? []
      const parts = before.reduce<Part[]>((done, { partId, name, disabled, template }) => {
        const part: Part = { partId, name, disabled }
        return [...done, distinctColumns(partOf(part, withTemplate(partView(base, part), template ?? 'expression', fields, roleOf(datasetId))), done)]
      }, [])
      update(rules.map((item, position) => position === index ? { ...base, parts } : item), added)
    }
    if (value.startsWith('table:')) {
      const table = catalog.find(item => item.tableId === value.slice(6))
      if (!table) return
      const added: SceneDataset = { datasetId: 'ds_' + crypto.randomUUID().slice(0, 12), name: table.name, sourceId: table.sourceId, tableId: table.tableId }
      replace(added.datasetId, table.fields ?? [], added)
    } else replace(value, fieldsOf(value))
  }
  /** 规则可用的字段：本数据集的字段，加上各关联数据集的字段（以完整引用为标识，名称后注明数据集，窄处截断时仍看得到字段名）。 */
  const ruleFields = (rule: StructuredRule): RuleField[] => [...fieldsOf(rule.datasetId), ...(rule.related ?? []).flatMap(item => fieldsOf(item.datasetId).map(field => ({
    ...field, fieldId: relatedPrefix + item.datasetId + ':' + field.fieldId, alias: fieldName(field) + '（' + (names.get(item.datasetId) ?? '关联数据集') + '）', group: names.get(item.datasetId) ?? '关联数据集', plainName: fieldName(field) })))]
  /** 字段在规则中的角色：关联字段按它自己数据集中设置的角色。 */
  const ruleRole = (rule: StructuredRule) => (field: Field) => {
    const id = relatedId(field.fieldId)
    return id ? roleOf(id)({ ...field, fieldId: field.fieldId.slice((relatedPrefix + id + ':').length) }) : roleOf(rule.datasetId)(field)
  }
  /** 规则关联另一个数据集：从目录选取的先加入单元，并推测两边的对应字段。换掉原来的关联时，引用它的维度与指标随之移除。 */
  const chooseRelated = (index: number, at: number, value: string) => {
    const rule = rules[index]
    const replace = (datasetId: string, fields: Field[], added?: SceneDataset) => {
      const related = (rule.related ?? []).map((item, position) => position === at ? { datasetId, keys: guessKeys(rule, fieldsOf(rule.datasetId), fields) } : item)
      update(rules.map((item, position) => position === index ? withRelated(rule, related) : item), added)
    }
    if (!value.startsWith('table:')) return replace(value, fieldsOf(value))
    const table = catalog.find(item => item.tableId === value.slice(6))
    if (!table) return
    const added: SceneDataset = { datasetId: 'ds_' + crypto.randomUUID().slice(0, 12), name: table.name, sourceId: table.sourceId, tableId: table.tableId }
    replace(added.datasetId, table.fields ?? [], added)
  }
  /** 可选的数据集：分析单元内置的（值为数据集标识）在前，其后是数据集目录中的通用数据集（值为 table:结果表标识）。 */
  const choices: DatasetChoice[] = [
    ...datasets.map(dataset => {
      const table = tableOf(dataset.datasetId)
      return { value: dataset.datasetId, label: names.get(dataset.datasetId) ?? '', catalog: false, source: table?.sourceName, code: table?.assetCode, fields: table?.fields?.length }
    }),
    ...catalog.map(table => ({ value: 'table:' + table.tableId, label: table.name || table.tableId, catalog: true, source: table.sourceName, code: table.assetCode, fields: table.fields?.length })),
  ]
  const available = datasets.length + catalog.length > 0
  const used = datasets.filter(dataset => rules.some(rule => rule.datasetId === dataset.datasetId || rule.related?.some(item => item.datasetId === dataset.datasetId)) && fieldsOf(dataset.datasetId).length > 0)
  // 第一次配置且只有一个数据集时直接使用它，其余情况由作者选择。
  const initial = !rules.length && datasets.length === 1 ? datasets[0].datasetId : ''
  const addDataset = () => {
    const added = newRule(initial, fieldsOf(initial), roleOf(initial))
    update([...rules, added])
    reveal(added.ruleId)
  }
  return <section className="rule-builder" aria-labelledby={titleId}>
    <div className="inline-heading rule-draft-heading">
      <h3 id={titleId}>业务规则<HelpTip label="规则配置说明" text={builderHelp} /><span className="rule-product-count">{rules.reduce((sum, rule) => sum + (rule.kind === 'trend' ? 1 : rule.parts?.length ?? 0), 0)}</span></h3>
      {!readOnly && available && <div className="actions">
        {openDataScope && datasets.length > 0 && <Button onClick={openDataScope}>数据集设置</Button>}
        <AddButton onClick={addDataset}>添加数据集</AddButton>
      </div>}
    </div>
    {!available && <Guidance tone="warning">数据集目录中还没有可用的数据集。请先在「数据中心」登记数据源并建立数据集，再回到这里配置规则。</Guidance>}
    {available && !rules.length && <Empty>{readOnly ? '还没有业务规则。' : '点「添加数据集」开始：选好数据集后，为它添加一条或多条规则，再选择输出哪些字段。'}</Empty>}
    {rules.length > 0 && <ol ref={list} className="rule-sentence-rows" aria-label="数据集列表">{rules.map((rule, index) => {
      const fields = fieldsOf(rule.datasetId)
      const known = names.has(rule.datasetId)
      const problems = rule.enabled && rule.datasetId ? issuesOf(index) : []
      const partPath = (at: number) => `/config/structuredRules/${index}/parts/${at}/`
      const mapped = mapping?.rules.find(item => item.ruleId === rule.ruleId)
      const edit = (next: StructuredRule) => update(rules.map((item, position) => position === index ? next : item))
      const label = '数据集 ' + (index + 1)
      const parts = rule.parts ?? []
      // 展开时各条规则的问题显示在规则下方，这里只列出其余的。
      const own = rule.kind === 'trend' ? problems : problems.filter(issue => !parts.some((_, at) => issue.field?.startsWith(partPath(at))))
      const repeated = !!rule.datasetId && rules.some((item, position) => position !== index && item.datasetId === rule.datasetId)
      const open = opened === undefined ? rules.length === 1 : opened === rule.ruleId
      const role = ruleRole(rule)
      return <li key={rule.ruleId} ref={node => {
        if (!node || fresh.current !== rule.ruleId) return
        fresh.current = undefined
        node.scrollIntoView({ block: 'start', behavior: duration(node, '--motion-normal') ? 'smooth' : 'auto' })
      }} className="rule-sentence-row" data-disabled={!rule.enabled || undefined} data-invalid={problems.length > 0 || undefined}>
        <div className="rule-sentence-head">
          <span className="rule-template-icon"><Database size={18} aria-hidden="true" /></span>
          <span className="rule-title"><strong>{names.get(rule.datasetId) ?? '尚未选择数据集'}</strong>
            <small>{rule.kind === 'trend' ? '1 条规则' : parts.length ? parts.length + ' 条规则' : '没有规则'}{!open && rule.name ? ' · ' + rule.name : ''}</small></span>
          {open && !readOnly && rule.kind !== 'trend' && <TokenInput label={label + ' 的结果名称（可选）'} width={8} placeholder="结果名称" value={rule.name ?? ''} onChange={name => edit({ ...rule, name: name || undefined })} />}
          {mapped?.ref && rule.enabled && <Badge tone="primary">{mapped.ref}</Badge>}
          {!rule.enabled && <Badge>已停用</Badge>}
          <span className="rule-sentence-actions">
            {!readOnly && <>
              <label className="check"><input type="checkbox" checked={rule.enabled} onChange={event => edit({ ...rule, enabled: event.target.checked })} />启用</label>
              {rules.length > 1 && <OrderButtons name={label} index={index} length={rules.length} move={(from, to) => {
                const next = [...rules]
                next.splice(to, 0, ...next.splice(from, 1))
                update(next)
              }} />}
              <Button className="icon-button" title={'复制' + label} aria-label={'复制' + label} onClick={() => {
                const copy = { ...structuredClone(rule), ruleId: newId('rule_') }
                update([...rules.slice(0, index + 1), copy, ...rules.slice(index + 1)])
                reveal(copy.ruleId)
              }}><Copy size={16} aria-hidden="true" /></Button>
              <RemoveButton name={'删除' + label} onClick={() => update(rules.filter((_, position) => position !== index))} />
            </>}
            <Button className="icon-button" aria-expanded={open} title={(open ? '收起' : '展开') + label} aria-label={(open ? '收起' : '展开') + label} onClick={() => setOpened(open ? null : rule.ruleId)}>
              {open ? <ChevronUp size={17} aria-hidden="true" /> : <ChevronDown size={17} aria-hidden="true" />}</Button>
          </span>
        </div>
        {!open && mapped?.sentence && <p className="rule-summary">{mapped.sentence}</p>}
        {open && <div className="rule-form">
          <FormStep title="数据">
            <DatasetPicker label={label} value={rule.datasetId} choices={choices} disabled={readOnly} invalid={!!rule.datasetId && !known}
              onChange={value => chooseDataset(index, value)} />
            {!rule.datasetId && <span className="rule-word">选择后继续填写</span>}
            {repeated && <span className="rule-word">这个数据集在本单元中还有另一份输出；要写进同一份结果，请到那一组里添加规则</span>}
            {known && !fields.length && <span className="rule-word">正在读取该数据集的字段…</span>}
          </FormStep>
          {fields.length > 0 && <RuleValues tableId={tableOf(rule.datasetId)?.tableId} related={Object.fromEntries((rule.related ?? []).map(item => [item.datasetId, tableOf(item.datasetId)?.tableId ?? '']))} load={loadFieldValues}>{loadValues =>
            <RuleForm rule={rule} fields={ruleFields(rule)} role={role} readOnly={readOnly} change={edit} loadValues={loadValues}
              choices={choices} chooseRelated={(at, value) => chooseRelated(index, at, value)} columns={mapped?.columns ?? []}
              issues={at => problems.filter(issue => issue.field?.startsWith(partPath(at)))} />}</RuleValues>}
        </div>}
        {(open ? own : problems).length > 0 && <ul className="rule-sentence-issues" role="status">{(open ? own : problems).map((issue, position) => <li key={position}>{issue.message}</li>)}</ul>}
      </li>
    })}</ol>}
    {used.length > 0 && <details className="rule-more rule-roles">
      <summary>字段角色<small>哪些字段用于分组、哪些用于计算；已按类型自动识别，通常不需要调整</small></summary>
      {used.map(dataset => <FieldRoles key={dataset.datasetId} datasetId={dataset.datasetId} name={names.get(dataset.datasetId) ?? ''}
      fields={fieldsOf(dataset.datasetId)} role={roleOf(dataset.datasetId)} readOnly={readOnly} change={(fieldId, role) => setRole(dataset.datasetId, fieldId, role)} />)}
    </details>}
  </section>
}

/**
 * 算子链路映射：当前规则由平台映射出的加工步骤，与发布后的链路说明使用同一套流程图。
 * 保存前即可查看；有规则无法映射时在这里汇总，具体原因显示在对应规则下方。
 */
export function RuleMappingView({ mapping, loading, error, count, title }: {
  mapping?: RuleMapping; loading: boolean; error?: unknown; count: number; title: string
}) {
  const steps = useMemo(() => mapping?.flow.datasets.reduce((sum, item) => sum + item.steps.length, 0) ?? 0, [mapping])
  if (!count) return <Empty>添加并启用规则后，这里显示平台映射出的算子链路。</Empty>
  if (error) return <ErrorNotice error={error} />
  if (!mapping) return <Loading label="正在映射算子链路" />
  const mapped = mapping.rules.filter(item => item.ref).length
  return <div className="rule-mapping" aria-busy={loading || undefined}>
    <p className="rule-mapping-summary" role="status">
      <Badge tone={mapping.issues.length ? 'warning' : 'success'}>{mapping.issues.length ? `${mapping.issues.length} 处待修正` : '已全部映射'}</Badge>
      <span>{mapped} 个数据集的规则映射为 {mapping.flow.datasets.length} 套加工步骤、共 {steps} 步{mapping.issues.length ? '；待修正的数据集不会进入链路' : ''}。</span>
    </p>
    {/* 链路细节默认收起：配置规则时先看规则本身，需要核对步骤时再展开。 */}
    {mapping.flow.datasets.length > 0 && <details className="rule-flow-disclosure">
      <summary>查看映射出的算子链路<small>每一步做什么、依据哪条规则、输出哪些字段</small></summary>
      <div className="rule-disclosure-content"><ChainFlowDiagram flow={mapping.flow} title={title} /></div>
    </details>}
  </div>
}

export { useRuleMapping, type RuleMapping }
