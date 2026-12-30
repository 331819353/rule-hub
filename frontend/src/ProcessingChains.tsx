import { useEffect, useId, useRef, useState } from 'react'
import { ArrowDownWideNarrow, Box, ChartColumn, ClipboardList, Database, Download, Link2, ListFilter, Sigma, SquareFunction, Table2, Target, Waypoints, Workflow, type LucideIcon } from 'lucide-react'
import { textValue } from './api'
import { downloadText } from './download'
import { Badge, Button, DialogHeading, numericColumn, Segmented, TableScroll } from './ui'
import type { ProcessedDataset, ProcessedStep, ProcessingVerification } from './ProcessedDatasets'

/** 链路说明使用的步骤。已发布的链路没有行数；旧版算子链直接给出标题与说明。 */
type FlowStep = Omit<ProcessedStep, 'inputRows' | 'outputRows'> & { inputRows?: number; outputRows?: number; title?: string; summary?: string
  /** 组合算子展开后的步骤，由服务端给出。 */
  steps?: FlowStep[] }
/** 链路说明使用的一组步骤及其结果，编排结果与已发布的链路共用。 */
type FlowDataset = Pick<ProcessedDataset, 'id' | 'name' | 'input' | 'source' | 'sourceName' | 'supersededBy' | 'joinedNames' | 'columns'> &
  { rowCount?: number; output?: string; steps: FlowStep[] }
/** 一个链路版本的流程，由服务端从已发布的步骤还原。 */
export type ChainFlow = { datasets: FlowDataset[]; names: Record<string, string>; rules?: ChainRule[]; note?: string; design?: ProcessingDesign }

/** 加工设计中的一份输出，以及它用在哪些图形（charts）与结论问题（focuses）上。 */
type DesignOutput = { from: string; grain: string[]; fields: string[]; charts: { intent: string; card?: string }[]; focuses: string[] }
/** 加工设计：步骤执行前写明的输出与用途。yaml 是完整设计的文字形式，只供查看与导出。早于加工设计发布的链路没有。 */
export type ProcessingDesign = { outputs: DesignOutput[]; unmet?: { basis: string; reason: string }[]; yaml: string }

/** 结果名称由「步骤名 · 数据集名」组成，取出步骤名以对应设计中的输出，分隔符与服务端一致。 */
const recipeOf = (name: string) => name.split(' · ')[0]

/** 步骤的设计依据：规则（L、S）或设计思路中的指标（M），以及它服务的指标名称。 */
export type ChainRule = { ruleRef: string; title: string; kind?: string; instruction?: string; metrics?: string[] }

const compareLabels: Record<string, string> = {
  eq: '等于', ne: '不等于', gt: '大于', gte: '大于等于', lt: '小于', lte: '小于等于', in: '属于', not_in: '不属于',
  contains: '包含', not_contains: '不包含', starts_with: '开头是', ends_with: '结尾是', is_null: '为空', is_not_null: '不为空',
}
const metricLabels: Record<string, string> = {
  sum: '加总', avg: '平均值', count: '计数', count_distinct: '去重计数', min: '最小值', max: '最大值', median: '中位数', ratio_of_sums: '整体比率',
}

/** 把未知值安全地当作对象数组读取，缺失时为空数组。 */
function records(value: unknown): Record<string, unknown>[] {
  return Array.isArray(value) ? value.filter((item): item is Record<string, unknown> => !!item && typeof item === 'object') : []
}

/** 把未知值安全地当作文本数组读取，缺失时为空数组。 */
function texts(value: unknown): string[] {
  return Array.isArray(value) ? value.map(textValue) : []
}

/** 相对时间在步骤中的写法（执行时按当天换算）对应的名称，与规则配置中的选项一致。 */
const relativeTimes: Record<string, string> = {
  today: '今天', yesterday: '昨天', this_week: '本周', last_week: '上周', last_days: '最近 N 天', this_month: '本月', last_month: '上月',
  last_months: '最近 N 个月', this_quarter: '本季度', last_quarter: '上季度', this_year: '今年', last_year: '去年',
}

/** 比较值的文字：相对时间显示为「本月起点」这样的说法，引用另一列时显示该列的名称。 */
function comparedText(value: string, label: (field: string) => string) {
  const time = /^\{param:\$date:(\w+):(\d+):(start|end):\w*\}$/.exec(value)
  if (time) return (relativeTimes[time[1]] ?? time[1]).replace('N', time[2]) + (time[3] === 'start' ? '的开始' : '的结束')
  const field = /^\{([^{}:]+)\}$/.exec(value)
  return field ? label(field[1]) : value
}

/** 一个条件的业务表述：字段 + 比较方式 + 取值；表达式条件去掉字段占位的花括号。 */
function conditionText(condition: Record<string, unknown>, label: (field: string) => string): string {
  if (typeof condition.expr === 'string') return plainExpression(condition.expr, label)
  const op = textValue(condition.op)
  const value = Array.isArray(condition.value) ? condition.value.map(textValue).join('、') : comparedText(textValue(condition.value), label)
  return [label(textValue(condition.field)), compareLabels[op] ?? op, value].filter(Boolean).join(' ')
}

/**
 * 公式中的 {字段} 换成业务名称，便于阅读。最外层的除零保护「if({分母} == 0, null, 公式)」只影响空值，
 * 不是业务口径的一部分，显示为公式本身并注明分母为 0 时留空。
 */
function plainExpression(expression: string, label: (field: string) => string): string {
  const guarded = /^\s*if\(\s*\{([^{}]+)\}\s*==\s*0\s*,\s*null\s*,\s*(.+)\)\s*$/s.exec(expression)
  if (guarded && !guarded[2].includes('if(')) return `${plainExpression(guarded[2], label)}（${label(guarded[1])}为 0 时留空）`
  return expression.replace(/\{([^{}]+)\}/g, (_, field: string) => label(field))
}

/** 一步加工的业务说明：做了什么（title、detail）、为什么要做（purpose），以及新得到的字段。 */
type StepStory = { stage: Stage; title: string; detail?: string; purpose: string; adds: string[] }
/** 步骤的类别，决定图标与颜色。 */
type Stage = 'filter' | 'aggregate' | 'calculate' | 'join' | 'arrange' | 'custom'

const stageInfo: Record<Stage, { label: string; icon: LucideIcon }> = {
  filter: { label: '筛选', icon: ListFilter }, aggregate: { label: '汇总', icon: Sigma }, calculate: { label: '计算', icon: SquareFunction },
  join: { label: '关联', icon: Link2 }, arrange: { label: '整理', icon: ArrowDownWideNarrow }, custom: { label: '自订', icon: Box },
}

/** 窗口计算的业务说法；没有列出的函数直接显示名称。 */
const windowLabels: Record<string, (field: string, scope: string) => string> = {
  share: (field, scope) => `${field}占${scope}合计的比例`,
  row_number: (_, scope) => `在${scope}中的序号`, rank: (_, scope) => `在${scope}中的名次，并列时名次相同`, dense_rank: (_, scope) => `在${scope}中的名次，并列后名次连续`,
  cumsum: (field, scope) => `${field}在${scope}中的累计值`, lag: field => `往前一行的${field}`, lead: field => `往后一行的${field}`,
  partition_sum: (field, scope) => `${scope}的${field}合计`, partition_avg: (field, scope) => `${scope}的${field}平均值`,
  partition_min: (field, scope) => `${scope}的${field}最小值`, partition_max: (field, scope) => `${scope}的${field}最大值`,
  partition_count: (_, scope) => `${scope}的行数`, run_id: () => '连续满足条件的段号', run_length: () => '连续满足条件的行数',
}

type Label = (field: string) => string

/** 汇总指标的名称与算法，例如「销售额合计」「amount 加总」。 */
function metricStory(item: Record<string, unknown>, label: Label): { name: string; how: string } {
  const op = textValue(item.op)
  const field = item.field ? label(textValue(item.field)) : ''
  const how = op === 'ratio_of_sums' ? `${field}合计 ÷ ${label(textValue(item.denominator))}合计` : field ? `${field} ${metricLabels[op] ?? op}` : '记录数'
  return { name: textValue(item.alias) || how, how }
}

/** 窗口计算各列的名称与算法。 */
function windowStories(detail: Record<string, unknown>, label: Label): { name: string; how: string }[] {
  const groups = texts(detail.partitionBy).map(label)
  const scope = groups.length ? `同一${groups.join('、')}` : '全部'
  return records(detail.windows).map(item => {
    const fn = textValue(item.fn)
    return { name: textValue(item.alias), how: windowLabels[fn]?.(label(textValue(item.field)), scope) ?? fn }
  })
}

/** 取整公式「round(字段, 位数)」；其余公式返回 undefined。 */
function rounding(expression: unknown): { field: string; digits: string } | undefined {
  const match = /^\s*round\(\s*\{([^{}]+)\}\s*,\s*(\d+)\s*\)\s*$/.exec(textValue(expression))
  return match ? { field: match[1], digits: match[2] } : undefined
}

/** 同比、环比生成的字段后缀，与服务端 compare_period 一致。 */
const compareSuffixes = (mode: unknown) => mode === 'yoy' ? ['_同期', '_同比'] : ['_上期', '_环比']

/** 关联带入的字段：执行记录是「原名 → 新名」的对照，已发布的链路是字段清单。 */
function joinedFields(value: unknown): string[] {
  return Array.isArray(value) ? texts(value) : Object.values((value ?? {}) as Record<string, unknown>).map(textValue)
}

/** 把一步加工写成业务说明。文字只来自这一步记录的内容，不推测规则原意。 */
function describeStep(step: FlowStep, label: Label, datasetName: (id: string) => string): StepStory {
  const d = step.detail ?? {}
  const list = (value: unknown) => texts(value).map(label).join('、')
  const sorted = records(d.orderBy).map(item => label(textValue(item.field)) + (item.direction === 'desc' ? ' 从大到小' : ' 从小到大')).join('，')
  // 旧版算子链由服务端直接给出名称与参数。
  if (step.title && step.op !== 'custom' && step.op !== 'join') {
    const stage: Stage = /filter|having|where/i.test(step.op) ? 'filter' : /sum|avg|count|group|min|max|median/i.test(step.op) ? 'aggregate'
      : /sort|limit|rank|select|scale|round/i.test(step.op) ? 'arrange' : 'calculate'
    return { stage, title: step.title, detail: step.summary || undefined, purpose: stageInfo[stage].label + '后的结果交给下一步使用。', adds: [] }
  }
  switch (step.op) {
    case 'filter': {
      const conditions = records(d.conditions).map(item => conditionText(item, label))
      const dropped = Number(d.droppedRows)
      return { stage: 'filter', title: '筛选数据', detail: conditions.join(d.match === 'any' ? ' 或 ' : ' 且 '), adds: [],
        purpose: `只保留符合条件的记录${dropped > 0 ? `，剔除 ${dropped} 行` : ''}，后面的计算不受其他数据影响。` }
    }
    case 'derive': {
      const field = label(textValue(d.field))
      const round = rounding(d.expr)
      if (round) return { stage: 'arrange', title: `${field}保留 ${round.digits} 位小数`, purpose: '统一数值精度，便于阅读与核对。', adds: round.field === textValue(d.field) ? [] : [field] }
      if (typeof d.expr === 'string') return { stage: 'calculate', title: '计算' + field, detail: `${field} = ${plainExpression(d.expr, label)}`, purpose: `按公式逐行算出${field}。`, adds: [field] }
      const values = [...new Set([...records(d.cases).map(item => textValue(item.value)), textValue(d.default)])].filter(Boolean).join('、')
      return { stage: 'calculate', title: '划分' + field, detail: values && `分为 ${values}`, purpose: `按条件给每行标上${field}，供后面分组或标记使用。`, adds: [field] }
    }
    case 'aggregate': {
      const groups = list(d.groupBy)
      const metrics = records(d.metrics).map(item => metricStory(item, label))
      return { stage: 'aggregate', title: groups ? `按 ${groups} 汇总` : '汇总全部数据', detail: metrics.map(item => item.name === item.how ? item.name : `${item.name} = ${item.how}`).join('；'),
        purpose: groups ? `把明细合并成每个 ${groups} 一行，得到各组的指标。` : '把全部明细合并成一行总计。', adds: metrics.map(item => item.name) }
    }
    case 'join': {
      const other = datasetName(textValue(d.with))
      const adds = joinedFields(d.fields).map(label)
      const keys = records(d.on).map(key => {
        const [left, right] = [label(textValue(key.left)), label(textValue(key.right ?? key.left))]
        return left === right ? left : `${left} = ${right}`
      }).join('、')
      const unmatched = Number(d.unmatchedRows)
      return { stage: 'join', title: `关联「${other}」`, detail: [keys && `按 ${keys} 匹配`, unmatched > 0 && `${unmatched} 行没有匹配到`].filter(Boolean).join('，') || step.summary || undefined,
        purpose: `把「${other}」的数据合到同一行，才能一起计算或对照。`, adds }
    }
    case 'sort': return { stage: 'arrange', title: '排序', detail: sorted, purpose: '决定结果的先后顺序，不改变数值。', adds: [] }
    case 'select': return { stage: 'arrange', title: '选取字段', detail: list(d.fields), purpose: '只留下需要交付的字段，不改变数值。', adds: [] }
    case 'limit': return { stage: 'arrange', title: `取前 ${textValue(d.count)} 行`, detail: d.tied ? `另有 ${textValue(d.tied)} 行与最后一名并列，未保留` : undefined, purpose: '只保留排在前面的记录。', adds: [] }
    case 'window': {
      const items = windowStories(d, label)
      return { stage: 'calculate', title: '计算' + items.map(item => item.name).join('、'), detail: [...items.map(item => `${item.name} = ${item.how}`), sorted && `顺序：${sorted}`].filter(Boolean).join('；'),
        purpose: '在保留每一行的前提下，补充与其他行比较才能得到的数值。', adds: items.map(item => item.name) }
    }
    case 'compare_period': {
      const name = d.mode === 'yoy' ? '同比' : '环比'
      return { stage: 'calculate', title: `计算${name}`, detail: `${list(d.fields)}，按 ${label(textValue(d.period))} 与${d.mode === 'yoy' ? '上年同期' : '上一期'}比较`,
        purpose: `得到基期数值与变化率，说明是增长还是下降。`, adds: texts(d.fields).flatMap(field => compareSuffixes(d.mode).map(suffix => label(field) + suffix)) }
    }
    case 'pivot': return { stage: 'aggregate', title: `按 ${label(textValue(d.pivot ?? d.field))} 展开为列`, detail: `按 ${list(d.groupBy)} 分组`, purpose: '把不同取值并排成列，便于横向对比。', adds: [] }
    case 'custom': return { stage: 'custom', title: step.title || textValue(d.name) || textValue(d.operator), adds: [],
      detail: step.summary || Object.entries((d.args ?? {}) as Record<string, unknown>).map(([key, value]) => key + ' ' + textValue(value)).join('、') || undefined, purpose: '使用已发布的自订算子处理数据。' }
    case 'sql': return { stage: 'custom', title: '自定义查询', purpose: '用查询语句直接取得结果，无法逐行追溯来源。', adds: [] }
    default: return { stage: 'custom', title: step.title || step.op, detail: step.summary || undefined, purpose: '处理后的结果交给下一步使用。', adds: [] }
  }
}

/** 步骤标注的规则编号；一步可同时实现多条规则（如「L1、L2」）。 */
function stepRefs(step: FlowStep): string[] {
  return step.ruleRef?.match(/[A-Za-z]+\d+/g) ?? []
}

/** 组合算子内部的步骤：已发布链路由服务端展开，本次编排取自执行记录。 */
function innerSteps(step: FlowStep): FlowStep[] {
  return step.steps ?? records(step.detail?.steps).map((item, index) => ({
    index: index + 1, op: textValue(item.op), title: item.op === 'custom' ? textValue(item.name) : undefined,
    detail: item.detail as Record<string, unknown>, inputRows: Number(item.inputRows), outputRows: Number(item.outputRows),
  }))
}

/** 被其他加工结果直接使用（作为输入或关联对象）的结果集编号：它们是中间步骤，不是最终输出。 */
function consumedIds(items: FlowDataset[]): Set<string> {
  // 与服务端 final_datasets.go 一致：规则（L、S）要求的结果又被取去算辅助数字时，仍是最终输出。
  const implementing = (accept: (op: string) => boolean) => new Set(items.filter(item =>
    item.steps.some(step => accept(step.op) && /(^|[、,，;； ])[LS]\d/.test(step.ruleRef ?? ''))).map(item => item.id))
  const rules = implementing(() => true), outputs = implementing(op => op !== 'filter'), ranked = implementing(op => op === 'sort')
  // 按规则排好顺序的主表又被其他规则引用时仍是最终输出；只重新排列、筛选或取字段的使用者除外。
  const computes = (item: FlowDataset) => item.steps.some(step => !['sort', 'select', 'filter', 'limit'].includes(step.op))
  return new Set(items.flatMap(item => [item.input, ...item.steps.filter(step => step.op === 'join').map(step => textValue(step.detail?.with))]
    .filter(id => id !== item.id && ((rules.has(item.id) && !(ranked.has(id) && computes(item))) || !outputs.has(id)))))
}

/** 一个结果直接用到的数据：输入与各步关联的对象。 */
const inputsOf = (item: FlowDataset) => [item.input, ...item.steps.flatMap(step => step.op === 'join' ? [textValue(step.detail?.with)] : [])]

/** 一个结果的全部来路，按加工先后排列：先是它引用的加工结果，最后是它自己。visited 避免重复与循环。 */
function lineage(item: FlowDataset, all: Map<string, FlowDataset>, visited = new Set<string>()): FlowDataset[] {
  if (visited.has(item.id)) return []
  visited.add(item.id)
  return [...inputsOf(item).flatMap(id => { const upstream = all.get(id); return upstream ? lineage(upstream, all, visited) : [] }), item]
}

/** 输出字段的来历。dimension 是分组依据，metric 是算出来的指标，field 是原始字段。 */
type FieldStory = { role: 'dimension' | 'metric' | 'field'; how: string[] }
const roleLabels: Record<FieldStory['role'], string> = { dimension: '分组依据', metric: '指标', field: '原始字段' }

/** 沿加工步骤推出每个字段是怎样得到的；没有出现在步骤中的字段是原始字段，不在返回结果中。 */
function fieldStories(item: FlowDataset, all: Map<string, FlowDataset>, label: Label, name: (id: string) => string, visited = new Set<string>()): Map<string, FieldStory> {
  if (visited.has(item.id)) return new Map()
  const path = new Set(visited).add(item.id)
  const upstream = all.get(item.input)
  let fields = upstream ? fieldStories(upstream, all, label, name, path) : new Map<string, FieldStory>()
  const metric = (field: string, how: string) => fields.set(field, { role: 'metric', how: [how] })
  for (const step of item.steps) {
    const d = step.detail ?? {}
    if (step.op === 'aggregate' || step.op === 'pivot') {
      const next = new Map<string, FieldStory>(texts(d.groupBy).map(field => [field, { role: 'dimension', how: ['每个取值一行'] }]))
      for (const value of records(d.metrics)) {
        const { name: alias, how } = metricStory(value, label)
        // 对已算出的指标再次汇总时，保留它原来的算法。
        next.set(alias, { role: 'metric', how: [...fields.get(textValue(value.field))?.how ?? [], how] })
      }
      fields = next
    } else if (step.op === 'derive') {
      const field = textValue(d.field)
      const round = rounding(d.expr)
      const known = fields.get(round?.field ?? field)
      if (round) fields.set(field, { role: known?.role ?? 'metric', how: [...known?.how ?? [], `保留 ${round.digits} 位小数`] })
      else if (typeof d.expr === 'string') metric(field, plainExpression(d.expr, label))
      else fields.set(field, { role: 'dimension', how: ['按条件划分'] })
    } else if (step.op === 'window') for (const value of windowStories(d, label)) metric(value.name, value.how)
    else if (step.op === 'compare_period') for (const field of texts(d.fields)) {
      const [base, change] = compareSuffixes(d.mode)
      metric(field + base, `${d.mode === 'yoy' ? '上年同期' : '上一期'}的${label(field)}`)
      metric(field + change, `${label(field)}相对基期的变化率`)
    } else if (step.op === 'join') {
      const other = all.get(textValue(d.with))
      const theirs = other ? fieldStories(other, all, label, name, path) : undefined
      for (const field of joinedFields(d.fields)) {
        const known = theirs?.get(field)
        fields.set(field, { role: known?.role ?? 'field', how: [...known?.how ?? [], `取自「${name(textValue(d.with))}」`] })
      }
    } else if (step.op === 'select') {
      const kept = texts(d.fields)
      fields = new Map(kept.map(field => [field, fields.get(field) ?? { role: 'field', how: ['沿用原始数据'] }]))
    }
  }
  return fields
}

/** 一条链路：一个最终输出，以及得到它的全部步骤、依据与字段来历。 */
type Chain = {
  id: string; name: string; target: FlowDataset; segments: FlowDataset[]; sources: string[]
  outputs: { name: string; type?: string; story: FieldStory }[]
  /** 结果保留了原始明细，除列出的字段外还包含原始数据的其他字段。 */
  keepsDetail: boolean
  metrics: string[]; demands: string[]; rules: ChainRule[]; purpose: string
  /** 设计中写明的用途；没有加工设计的旧链路为空。 */
  use?: DesignOutput
}

/**
 * 整理出全部链路：每个最终输出一条，已被替换的加工结果不参与结论，不展示。未进入任何链路的规则另附原因。
 * rules 是编排时的规则与指标；编排后重新润色过（编号相同而标题不同）时编号可能已对不上，只采用编排记录中的标题。
 */
function buildChains(items: FlowDataset[], verification: Pick<ProcessingVerification, 'rules'> | undefined, rules: ChainRule[], names: Map<string, string>, design?: ProcessingDesign) {
  const all = new Map(items.map(item => [item.id, item]))
  const named = new Map(names)
  for (const item of items) {
    if (item.sourceName) named.set(item.source, item.sourceName)
    for (const [id, name] of Object.entries(item.joinedNames ?? {})) if (name) named.set(id, name)
    named.set(item.id, item.name || item.id)
  }
  const name = (id: string) => named.get(id) ?? id
  const recorded = verification?.rules ?? []
  const current = recorded.every(rule => rules.find(item => item.ruleRef === rule.ruleRef)?.title === rule.title)
  const known = new Map<string, ChainRule>([...recorded.map(rule => [rule.ruleRef, { ruleRef: rule.ruleRef, title: rule.title }] as const),
    ...(current ? rules : []).map(rule => [rule.ruleRef, rule] as const)])
  const used = items.filter(item => !item.supersededBy)
  const useOf = new Map(design?.outputs.map(item => [item.from, item]))
  const consumed = consumedIds(used)
  // 有加工设计时以它写明的输出为准，不再从步骤中推断。
  const finals = used.filter(item => design ? useOf.has(recipeOf(item.name)) : !consumed.has(item.id))
  const chains = (finals.length ? finals : used).map((target): Chain => {
    const segments = lineage(target, all)
    const labels = new Map(segments.flatMap(item => item.columns.map(column => [column.field, column.label || column.field])))
    const label = (field: string) => labels.get(field) ?? field
    const stories = fieldStories(target, all, label, name)
    const steps = segments.flatMap(item => item.steps)
    // 编排结果带有实际输出的字段；已发布的链路只有步骤，按步骤推出。
    const outputs = target.rowCount !== undefined && target.columns.length
      ? target.columns.map(column => ({ name: column.label || column.field, type: column.type, story: stories.get(column.field) ?? { role: 'field' as const, how: ['沿用原始数据'] } }))
      : [...stories].map(([field, story]) => ({ name: label(field), type: undefined, story }))
    const metrics = outputs.filter(item => item.story.role === 'metric').map(item => item.name)
    const refs = [...new Set(steps.flatMap(stepRefs))]
    const basis = refs.map(ref => known.get(ref) ?? { ruleRef: ref, title: '' })
    const sources = [...new Set(segments.flatMap(inputsOf).filter(id => !all.has(id)).map(name))]
    const grouping = steps.filter(step => step.op === 'aggregate' || step.op === 'pivot').at(-1)
    const groups = texts(grouping?.detail?.groupBy).map(label).join('、')
    const grain = !grouping ? '逐条列出明细' : groups ? `每个 ${groups} 一行` : '一行总计'
    const actions = [...new Set(steps.map(step => stageInfo[describeStep(step, label, name).stage].label))].join('、')
    const use = useOf.get(recipeOf(target.name))
    return {
      use, id: target.id, name: target.name || '输出数据集', target, segments, sources, outputs, metrics, rules: basis,
      keepsDetail: target.rowCount === undefined && !steps.some(step => ['aggregate', 'pivot', 'select'].includes(step.op) || step.title),
      demands: [...new Set(basis.flatMap(rule => rule.metrics ?? []))],
      purpose: `读取${sources.map(item => `「${item}」`).join('、')}，经过${actions || '读取'}，得到「${target.name || '输出数据集'}」：${grain}${metrics.length ? `，提供 ${metrics.join('、')}` : ''}${use ? '' : '，供结论与图表使用'}。`,
    }
  })
  const drawn = new Set(chains.flatMap(chain => chain.rules.map(rule => rule.ruleRef)))
  const skipped = recorded.filter(rule => !drawn.has(rule.ruleRef)).map(rule => ({
    ref: rule.ruleRef, title: rule.title,
    reason: [...new Set((rule.waivers ?? []).map(waiver => waiver.reason))].join('；') || '本次没有记录这条规则的加工步骤。',
  }))
  return { chains, skipped, all, name }
}

const ruleKinds: Record<string, string> = { calculation: '计算规则', filter: '过滤规则', display: '展示规则', render: '样式渲染规则', metric: '设计思路指标' }

/** 行数变化；已发布的链路没有行数。 */
const rowsText = (step: FlowStep) => step.outputRows === undefined ? undefined
  : step.inputRows === step.outputRows ? `${step.outputRows} 行（行数不变）` : `${step.inputRows} → ${step.outputRows} 行`

/** 时间轴中的一步：做什么、作用、设计原因与输出。组合算子可展开查看内部步骤。 */
function ChainStep({ step, number, label, name, rules }: { step: FlowStep; number: number; label: Label; name: (id: string) => string; rules: Map<string, ChainRule> }) {
  const story = describeStep(step, label, name)
  const { label: stage, icon: Icon } = stageInfo[story.stage]
  const refs = stepRefs(step)
  const rows = rowsText(step)
  const inner = innerSteps(step)
  return <li className="chain-node" data-stage={story.stage}>
    <span className="chain-icon" aria-hidden="true"><Icon size={18} /></span>
    <div className="chain-step">
      <header><h5>第 {number} 步 · {story.title}</h5><span className="chain-stage">{stage}</span></header>
      {story.detail && <p className="chain-detail">{story.detail}</p>}
      <dl>
        <div><dt>作用</dt><dd>{story.purpose}</dd></div>
        <div><dt>设计原因</dt><dd>{refs.length ? refs.map(ref => <span key={ref} className="chain-reason"><span className="chain-ref">{ref}</span>{rules.get(ref)?.title || '编排时的规则'}</span>)
          : '规则没有直接要求，是得到结果所需的辅助步骤。'}{step.note && <small>{step.note}</small>}</dd></div>
        {(rows || story.adds.length > 0) && <div><dt>输出</dt><dd>{rows}{story.adds.length > 0 && <span className="chain-adds">{rows && '新增 '}{story.adds.map(field => <span key={field} className="chain-field">{field}</span>)}</span>}</dd></div>}
      </dl>
      {inner.length > 0 && <details className="chain-composite"><summary>查看内部的 {inner.length} 个步骤</summary>
        <ol>{inner.map(item => { const part = describeStep(item, label, name)
          return <li key={item.index}>{part.title}{part.detail && '：' + part.detail}{item.outputRows !== undefined && <small>{rowsText(item)}</small>}</li> })}</ol></details>}
    </div>
  </li>
}

/** 一条链路的说明：服务的指标、作用、设计依据，自上而下的加工过程，以及输出字段。 */
function ChainStory({ chain, all, name }: { chain: Chain; all: Map<string, FlowDataset>; name: (id: string) => string }) {
  const { target } = chain
  const rules = new Map(chain.rules.map(rule => [rule.ruleRef, rule]))
  let number = 0
  return <article className="chain-story" aria-label={chain.name}>
    <header className="chain-title"><h3>{chain.name}</h3>
      <Badge tone="success">{[target.rowCount !== undefined && `${target.rowCount} 行`, chain.outputs.length > 0 && `${chain.outputs.length} 个字段`].filter(Boolean).join(' · ') || '最终输出'}</Badge></header>
    <div className="chain-facts-grid">
      <section data-fact="metrics"><h4><Target size={16} aria-hidden="true" />服务的指标</h4>
        {chain.metrics.length ? <p className="chain-adds">{chain.metrics.map(item => <span key={item} className="chain-field">{item}</span>)}</p>
          : <p>{target.output ? chain.name : '不计算指标，提供符合规则的明细数据。'}</p>}
        {chain.demands.length > 0 && <p>对应设计思路中的：{chain.demands.join('、')}</p>}</section>
      <section data-fact="purpose"><h4><Workflow size={16} aria-hidden="true" />作用</h4><p>{chain.purpose}</p></section>
    </div>
    {chain.use && <section className="chain-uses"><h4><ChartColumn size={16} aria-hidden="true" />用在哪里</h4><DesignUses output={chain.use} /></section>}
    <section className="chain-basis"><h4><ClipboardList size={16} aria-hidden="true" />为什么这样设计</h4>
      {chain.rules.length ? <ul>{chain.rules.map(rule => <li key={rule.ruleRef}><span className="chain-ref">{rule.ruleRef}</span>
        <div><strong>{rule.title || '编排时的规则'}</strong>{rule.kind && <Badge>{ruleKinds[rule.kind] ?? rule.kind}</Badge>}{rule.instruction && <p>{rule.instruction}</p>}</div></li>)}</ul>
        : <p>没有步骤标注对应的规则，由智能体根据设计思路安排。</p>}</section>
    <section className="chain-process"><h4><Waypoints size={16} aria-hidden="true" />加工过程</h4>
      {chain.segments.map(item => {
        const labels = new Map(item.columns.map(column => [column.field, column.label || column.field]))
        return <div key={item.id} className="chain-segment">
          {chain.segments.length > 1 && <p className="chain-segment-title">{item === target ? '最终结果' : '中间结果'}：{item.name || item.id}</p>}
          <ol>
            <li className="chain-node" data-stage="source"><span className="chain-icon" aria-hidden="true"><Database size={18} /></span>
              <div className="chain-step"><header><h5>读取「{name(item.input)}」</h5><span className="chain-stage">{all.has(item.input) ? '上游结果' : '数据来源'}</span></header>
                {item.steps[0]?.inputRows !== undefined && <p className="chain-detail">共 {item.steps[0].inputRows} 行</p>}</div></li>
            {item.steps.map(step => <ChainStep key={step.index} step={step} number={++number} label={field => labels.get(field) ?? field} name={name} rules={rules} />)}
            <li className="chain-node" data-stage="output"><span className="chain-icon" aria-hidden="true"><Table2 size={18} /></span>
              <div className="chain-step"><header><h5>得到「{item.name || '输出数据集'}」</h5><span className="chain-stage">{item === target ? '最终输出' : '供后续使用'}</span></header>
                {(item.rowCount !== undefined || item.output) && <p className="chain-detail">{[item.rowCount !== undefined && `共 ${item.rowCount} 行`, item.output].filter(Boolean).join('，')}</p>}</div></li>
          </ol>
        </div>
      })}</section>
    {chain.outputs.length > 0 && <section><h4><Table2 size={16} aria-hidden="true" />输出信息</h4>
      <TableScroll label={chain.name + '的输出字段'}><table className="chain-outputs">
        <thead><tr><th scope="col">字段</th><th scope="col">用途</th><th scope="col">怎么得到</th></tr></thead>
        <tbody>{chain.outputs.map(item => <tr key={item.name}><td>{item.name}</td><td><Badge tone={item.story.role === 'metric' ? 'primary' : 'neutral'}>{roleLabels[item.story.role]}</Badge></td>
          <td>{item.story.how.join('，再')}</td></tr>)}</tbody>
      </table></TableScroll>
      {chain.keepsDetail && <p className="muted">另外保留原始数据的其他字段。</p>}</section>}
  </article>
}

/** 一份输出的用途：逐张列出图形，再列出结论要用它回答的问题。 */
function DesignUses({ output }: { output: DesignOutput }) {
  return <ul className="design-uses">
    {output.charts.map((chart, index) => <li key={'chart' + index}><Badge tone="primary">{chart.card || '图形'}</Badge><span>{chart.intent}</span></li>)}
    {output.focuses.map((focus, index) => <li key={'focus' + index}><Badge>结论</Badge><span>{focus}</span></li>)}
  </ul>
}

/** 加工设计总览：每份输出从哪些数据得来、包含哪些字段、用在哪里，并可查看与导出完整设计。 */
function DesignOverview({ design, chains, title }: { design: ProcessingDesign; chains: Chain[]; title: string }) {
  const rows = design.outputs.map(output => ({ output, sources: [...new Set(chains.filter(chain => recipeOf(chain.name) === output.from).flatMap(chain => chain.sources))] }))
  return <section className="design-overview" aria-label="加工设计">
    <header><h4><ClipboardList size={16} aria-hidden="true" />加工设计</h4>
      <Button className="compact-button" onClick={() => downloadText(`${title}-加工设计.yaml`, design.yaml, 'application/yaml')}><Download size={16} aria-hidden="true" />导出 YAML</Button></header>
    <TableScroll label="加工设计的输出与用途"><table className="chain-outputs">
      <thead><tr><th scope="col">输出</th><th scope="col">输入数据</th><th scope="col">输出字段</th><th scope="col">用在哪里</th></tr></thead>
      <tbody>{rows.map(({ output, sources }) => <tr key={output.from}>
        <td>{output.from}<small className="subline">{output.grain.length ? `每个 ${output.grain.join('、')} 一行` : '一行总计'}</small></td>
        <td>{sources.length > 3 ? `${sources.slice(0, 3).join('、')} 等 ${sources.length} 个数据集` : sources.join('、') || '—'}</td>
        <td>{output.fields.join('、')}</td><td><DesignUses output={output} /></td></tr>)}</tbody>
    </table></TableScroll>
    {!!design.unmet?.length && <div className="design-unmet"><strong>现有数据无法满足的要求</strong>
      <ul>{design.unmet.map((gap, index) => <li key={index}>「{gap.basis}」：{gap.reason}</li>)}</ul></div>}
    <details className="rule-flow-disclosure"><summary>查看完整设计（YAML）</summary><pre className="design-yaml">{design.yaml}</pre></details>
  </section>
}

/** 全部链路：多个输出时左侧列出每条链路及其指标，右侧显示选中的一条。 */
function ChainStories({ chains, all, name }: Pick<ReturnType<typeof buildChains>, 'chains' | 'all' | 'name'>) {
  const [selected, setSelected] = useState('')
  const chain = chains.find(item => item.id === selected) ?? chains[0]
  if (!chain) return null
  return <div className="chain-layout" data-single={chains.length === 1 || undefined}>
    {chains.length > 1 && <nav aria-label="链路列表"><p>共 {chains.length} 条链路，每条产出一份结果</p>
      <ul>{chains.map(item => <li key={item.id}><button type="button" aria-current={item === chain || undefined} onClick={() => setSelected(item.id)}>
        <strong>{item.name}</strong><small>{item.metrics.length ? '指标：' + item.metrics.join('、') : '明细数据'}</small></button></li>)}</ul></nav>}
    <ChainStory key={chain.id} chain={chain} all={all} name={name} />
  </div>
}

/** 已发布链路的完整说明；没有可展示的步骤时说明原因。 */
export function ChainFlowDiagram({ flow, title }: { flow: ChainFlow; title: string }) {
  const built = buildChains(flow.datasets, undefined, flow.rules ?? [], new Map(Object.entries(flow.names)), flow.design)
  return <>{flow.note && <p className="muted">{flow.note}</p>}{flow.design && <DesignOverview design={flow.design} chains={built.chains} title={title} />}<ChainStories {...built} /></>
}

/** 链路的文字概览：每个最终输出一条，先列出用到的全部数据集，再依次列出主线上的步骤名称。 */
export function chainOutline(flow: ChainFlow): { sources: string[]; steps: string[] }[] {
  const outputs = flow.design && new Set(flow.design.outputs.map(item => item.from))
  const consumed = consumedIds(flow.datasets)
  const byId = new Map(flow.datasets.map(item => [item.id, item]))
  const name = (id: string) => flow.names[id] || byId.get(id)?.name || id
  /** 输入或关联对象本身是加工结果时，继续追到原始数据集。visited 避免异常数据造成循环。 */
  const trace = (id: string, visited: Set<string>): { sources: string[]; steps: string[] } => {
    const item = byId.get(id)
    if (!item || visited.has(id)) return { sources: [name(id)], steps: [] }
    visited.add(id)
    const input = trace(item.input, visited)
    const labels = new Map(item.columns.map(column => [column.field, column.label || column.field]))
    return {
      sources: [...input.sources, ...item.steps.flatMap(step => step.op === 'join' ? trace(textValue(step.detail?.with), visited).sources : [])],
      steps: [...input.steps, ...item.steps.map(step => describeStep(step, field => labels.get(field) ?? field, name).title)],
    }
  }
  return flow.datasets.filter(item => outputs ? outputs.has(recipeOf(item.name)) : !consumed.has(item.id)).map(item => {
    const line = trace(item.id, new Set())
    return { ...line, sources: [...new Set(line.sources)] }
  })
}

/**
 * 「算子链路」对话框：说明每条链路服务哪些指标、有什么作用、依据哪些规则、逐步怎样加工、输出什么。
 * 数据来自本次结论记录的实际加工步骤，不是规则原文的推测。
 */
function ChainDialog({ items, verification, rules, datasetNames, design, title, onClose }: ChainProps & { onClose: () => void }) {
  const dialog = useRef<HTMLDialogElement>(null)
  const titleId = useId()
  useEffect(() => {
    const node = dialog.current
    if (node && !node.open) node.showModal()
  }, [])
  const { skipped, ...built } = buildChains(items, verification, rules ?? [], datasetNames, design)
  return <dialog className="dialog chain-dialog" ref={dialog} aria-labelledby={titleId} onClose={onClose}>
    <DialogHeading id={titleId} icon={Workflow}>算子链路</DialogHeading>
    {design && <DesignOverview design={design} chains={built.chains} title={title} />}
    <ChainStories {...built} />
    {skipped.length > 0 && <section className="chain-basis chain-skipped" aria-label="未进入链路的规则">
      <h4>未进入链路的规则</h4>
      <ul>{skipped.map(rule => <li key={rule.ref}><span className="chain-ref">{rule.ref}</span><div><strong>{rule.title}</strong><p>{rule.reason}</p></div></li>)}</ul>
    </section>}
  </dialog>
}

type ChainProps = { items: ProcessedDataset[]; verification?: ProcessingVerification; rules?: ChainRule[]; datasetNames: Map<string, string>; design?: ProcessingDesign; title: string }

/** 打开算子链路的按钮；没有加工记录（尚未编排或正在编排）时不可点，并说明原因。 */
export function ChainButton({ running, ...props }: ChainProps & { running: boolean }) {
  const [open, setOpen] = useState(false)
  const empty = !props.items.length
  return <>
    <Button className="compact-button" aria-haspopup="dialog" disabled={running || empty} onClick={() => setOpen(true)}
      tooltip={running ? '编排完成后可查看' : empty ? '还没有加工记录，编排后可查看' : undefined}>
      <Workflow size={16} aria-hidden="true" />算子链路
    </Button>
    {open && <ChainDialog {...props} onClose={() => setOpen(false)} />}
  </>
}

/** 数据页每页展示的行数。 */
const dataPageSize = 50

/**
 * 经算子链路处理后的数据。多个加工结果时切换查看，最终输出排在前面，中间结果注明；
 * 数据分页展示。结果超过预览保存上限时说明只包含前多少行，不让用户误以为是全部。
 */
/**
 * 小数列统一显示的位数：取该列实际出现的最多小数位，至少两位，使同列数值对齐、金额写全（133569.2 显示为 133,569.20）。
 * 整数类型的列不处理，年份、编码等不会被加上千分位。
 */
function columnDecimals(column: { field: string; type?: string }, rows: Record<string, unknown>[]) {
  if (!numericColumn(column.type)) return undefined
  const digits = Math.max(0, ...rows.map(row => /^-?\d+\.(\d+)$/.exec(textValue(row[column.field]))?.[1].length ?? 0))
  // 金额等小数列恰好都是整数时只加千分位，与同表其他金额写法一致；整数类型可能是年份、编码，保持原样。
  return digits ? Math.max(2, digits) : /^(decimal|numeric|money)/i.test(column.type ?? '') ? 0 : undefined
}

/** 单元格文字。只补齐小数位与千分位，不改变数值；超出安全精度的数值原样显示。 */
function cellText(value: unknown, decimals?: number) {
  const text = textValue(value)
  const match = decimals !== undefined ? /^(-?)(\d+)(?:\.(\d+))?$/.exec(text) : null
  if (!match) return text
  return match[1] + match[2].replace(/\B(?=(\d{3})+$)/g, ',') + (decimals ? '.' + (match[3] ?? '').padEnd(decimals, '0') : '')
}

export function ProcessedData({ items }: { items: ProcessedDataset[] }) {
  const [selected, setSelected] = useState('')
  const [page, setPage] = useState(0)
  const used = items.filter(item => !item.supersededBy)
  const consumed = used.some(item => item.role) ? new Set(used.filter(item => item.role === 'intermediate').map(item => item.id)) : consumedIds(used)
  const ordered = [...used.filter(item => !consumed.has(item.id)), ...used.filter(item => consumed.has(item.id))]
  const dataset = ordered.find(item => item.id === selected) ?? ordered[0]
  if (!dataset) return null
  const pages = Math.max(1, Math.ceil(dataset.rows.length / dataPageSize))
  // 重新生成后行数可能变少，页码收回到有效范围。
  const current = Math.min(page, pages - 1)
  const start = current * dataPageSize
  const shown = dataset.rows.slice(start, start + dataPageSize)
  const name = dataset.name || dataset.id
  const decimals = new Map(dataset.columns.map(column => [column.field, columnDecimals(column, dataset.rows)]))
  return <section className="processed-data" aria-label="加工后数据">
    {ordered.length > 1 && <Segmented label="加工结果" active={dataset.id}>{ordered.map(item =>
      <Button key={item.id} className="compact-button" aria-pressed={item.id === dataset.id} onClick={() => { setSelected(item.id); setPage(0) }}>
        {item.name || item.id}{consumed.has(item.id) ? '（中间结果）' : ''}
      </Button>)}</Segmented>}
    <div className="processed-data-head"><h3>{name}</h3><small>共 {dataset.rowCount} 行 · {dataset.columns.length} 个字段{dataset.partial ? ' · 基于局部数据' : ''}</small></div>
    {dataset.rowCount > dataset.rows.length && <p className="muted">预览只保存了前 {dataset.rows.length} 行，其余未在此展示。</p>}
    {shown.length ? <TableScroll label={name + '的数据'}><table>
      <thead><tr>{dataset.columns.map(column => <th key={column.field} scope="col">{column.label || column.field}</th>)}</tr></thead>
      <tbody>{shown.map((row, index) => <tr key={start + index}>{dataset.columns.map(column =>
        <td key={column.field}>{cellText(row[column.field], decimals.get(column.field)) || '—'}</td>)}</tr>)}</tbody>
    </table></TableScroll> : <p className="muted">加工后没有符合规则的数据。</p>}
    {pages > 1 && <div className="actions processed-data-pages">
      <small>第 {start + 1}–{start + shown.length} 行</small>
      <Button className="compact-button" disabled={current === 0} onClick={() => setPage(current - 1)}>上一页</Button>
      <small>{current + 1} / {pages}</small>
      <Button className="compact-button" disabled={current >= pages - 1} onClick={() => setPage(current + 1)}>下一页</Button>
    </div>}
  </section>
}
