import { useEffect, useId, useRef, useState } from 'react'
import { Workflow } from 'lucide-react'
import { textValue } from './api'
import { Button, DialogHeading, numericColumn, TableScroll } from './ui'
import type { ProcessedDataset, ProcessedStep, ProcessingVerification } from './ProcessedDatasets'

/** 流程图使用的步骤。已发布的链路没有行数；旧版算子链直接给出标题与说明。 */
type FlowStep = Omit<ProcessedStep, 'inputRows' | 'outputRows'> & { inputRows?: number; outputRows?: number; title?: string; summary?: string
  /** 组合算子展开后的步骤，由服务端给出。 */
  steps?: FlowStep[] }
/** 流程图使用的一组步骤及其结果，编排结果与已发布的链路共用。 */
type FlowDataset = Pick<ProcessedDataset, 'id' | 'name' | 'input' | 'source' | 'sourceName' | 'supersededBy' | 'joinedNames' | 'columns'> &
  { rowCount?: number; output?: string; steps: FlowStep[] }
/** 一个链路版本的流程，由服务端从已发布的步骤还原。 */
export type ChainFlow = { datasets: FlowDataset[]; names: Record<string, string>; rules?: { ruleRef: string; title: string }[]; note?: string }

/** 流程图中的一个节点：数据源、一步加工或输出数据集。 */
type ChainNode = {
  id: string
  kind: 'source' | 'step' | 'output'
  title: string
  detail?: string
  /** 行数变化，例如「18 → 15 行」。 */
  rows?: string
  /** 这一步实现的规则编号，例如 L1；辅助步骤没有编号。 */
  refs: string[]
  /** 智能体对这一步的说明，悬停查看。 */
  note?: string
  lane: number
  row: number
}
type ChainEdge = { from: string; to: string }
type ChainGraph = { nodes: ChainNode[]; edges: ChainEdge[] }
/** 一组数据集的加工链路；被关联的数据集并入使用它的那一组。rules 是这组链路实现的规则。 */
type DatasetChain = { id: string; name: string; graph: ChainGraph; rules: { ref: string; title: string }[]; composites: FlowStep[] }

// 节点与间距的固定尺寸（像素）。连线按这些尺寸计算，样式表中的节点尺寸由行内样式写入，保持一致。
const nodeWidth = 232
const nodeHeight = 92
const laneGap = 32
const rowGap = 40
const cornerRadius = 8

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

/** 一个条件的业务表述：字段 + 比较方式 + 取值；表达式条件去掉字段占位的花括号。 */
function conditionText(condition: Record<string, unknown>, label: (field: string) => string): string {
  if (typeof condition.expr === 'string') return plainExpression(condition.expr, label)
  const op = textValue(condition.op)
  const value = Array.isArray(condition.value) ? condition.value.map(textValue).join('、') : textValue(condition.value)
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

/**
 * 把一步加工写成一个或两个节点的标题与说明。分组汇总拆成「按…分组」和「…加总」两个节点，
 * 让业务用户看到先分组、再汇总的顺序；其余步骤各为一个节点。
 */
function describeNodes(step: FlowStep, label: (field: string) => string, datasetName: (id: string) => string): { title: string; detail?: string }[] {
  if (step.title) return [{ title: step.title, detail: step.summary || undefined }]
  const d = step.detail ?? {}
  const sorted = (value: unknown) => records(value).map(item => label(textValue(item.field)) + (item.direction === 'desc' ? ' 从大到小' : ' 从小到大')).join('，')
  switch (step.op) {
    case 'filter': {
      const conditions = records(d.conditions).map(item => conditionText(item, label))
      return [{ title: '筛选数据', detail: conditions.join(d.match === 'any' ? ' 或 ' : ' 且 ') }]
    }
    case 'derive': {
      const field = label(textValue(d.field))
      return typeof d.expr === 'string' ? [{ title: '计算' + field, detail: plainExpression(d.expr, label) }]
        : [{ title: '划分' + field, detail: [...new Set([...records(d.cases).map(item => textValue(item.value)), textValue(d.default)])].filter(Boolean).join('、') }]
    }
    case 'aggregate': {
      const groups = texts(d.groupBy).map(label)
      const metrics = records(d.metrics).map(item => {
        const op = textValue(item.op)
        const field = item.field ? label(textValue(item.field)) : '记录'
        return op === 'ratio_of_sums' ? textValue(item.alias) : field + (metricLabels[op] ?? op)
      })
      const summary = { title: metrics.length === 1 ? metrics[0] : `汇总 ${metrics.length} 项指标`, detail: metrics.length === 1 ? undefined : metrics.join('、') }
      return groups.length ? [{ title: `按${groups.join('与')}分组` }, summary] : [summary]
    }
    case 'join':
      return [{
        title: '关联' + datasetName(textValue(d.with)),
        detail: '按 ' + records(d.on).map(key => {
          const [left, right] = [label(textValue(key.left)), label(textValue(key.right))]
          return left === right ? left : `${left} = ${right}`
        }).join('、') + ' 匹配',
      }]
    case 'sort': return [{ title: '排序', detail: sorted(d.orderBy) }]
    case 'select': return [{ title: '选取字段', detail: texts(d.fields).map(label).join('、') }]
    case 'limit': return [{ title: `取前 ${textValue(d.count)} 行`, detail: d.tied ? `另有 ${textValue(d.tied)} 行与最后一名并列` : undefined }]
    case 'window': return [{
      title: '计算' + records(d.windows).map(item => textValue(item.alias)).join('、'),
      detail: [texts(d.partitionBy).length && `按${texts(d.partitionBy).map(label).join('与')}分别计算`, sorted(d.orderBy)].filter(Boolean).join('，') || undefined,
    }]
    case 'compare_period': return [{ title: d.mode === 'yoy' ? '计算同比' : '计算环比', detail: texts(d.fields).map(label).join('、') }]
    case 'pivot': return [{ title: `按${label(textValue(d.pivot))}展开为列`, detail: `按${texts(d.groupBy).map(label).join('与')}分组` }]
    case 'custom': return [{ title: textValue(d.name) || textValue(d.operator), detail: Object.entries((d.args ?? {}) as Record<string, unknown>).map(([key, value]) => key + ' ' + textValue(value)).join('、') || undefined }]
    case 'sql': return [{ title: '自定义查询' }]
    default: return [{ title: step.op }]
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

/** 组合算子的展开内容，列在流程图下方；图中仍是一个节点。 */
function CompositeDetails({ steps }: { steps: FlowStep[] }) {
  return <>{steps.map((step, index) => {
    const inner = innerSteps(step)
    return <details className="chain-composite" key={index}><summary>组合算子「{describeNodes(step, field => field, id => id)[0].title}」的 {inner.length} 个步骤</summary>
      <ol>{inner.map(item => <li key={item.index}>{describeNodes(item, field => field, id => id).map(part => part.title + (part.detail ? '：' + part.detail : '')).join('，')}
        {item.outputRows !== undefined && <small>{item.inputRows} → {item.outputRows} 行</small>}</li>)}</ol></details>
  })}</>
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

/**
 * 画出指定加工结果的完整来路：从原始数据开始，经过它引用的其他加工结果，直到输出。
 * 每条数据占一列，自上而下为加工顺序；关联的数据在自己的列中加工后汇入。
 */
function buildGraph(targets: FlowDataset[], all: Map<string, FlowDataset>, datasetName: (id: string) => string): ChainGraph {
  const nodes = new Map<string, ChainNode>()
  const edges: ChainEdge[] = []
  const tails = new Map<string, ChainNode>()
  // 记录每列目前接在末尾的节点：只有接在末尾时才能沿用该列，否则另起一列，避免节点重叠。
  const laneTails: string[] = []
  // 每列从哪一列分出；独立的数据源没有来源列。画完后据此重排列的左右顺序。
  const laneOrigins: (number | undefined)[] = []
  const add = (node: Omit<ChainNode, 'lane' | 'row'>, parents: ChainNode[]) => {
    const lane = parents.length && laneTails[parents[0].lane] === parents[0].id ? parents[0].lane : laneTails.length
    const placed = { ...node, lane, row: parents.length ? Math.max(...parents.map(parent => parent.row)) + 1 : 0 }
    if (lane === laneTails.length) laneOrigins[lane] = parents[0]?.lane
    nodes.set(placed.id, placed)
    laneTails[lane] = placed.id
    for (const from of new Set(parents.map(parent => parent.id))) edges.push({ from, to: placed.id })
    return placed
  }
  const building = new Set<string>()
  /** 返回一个数据集（原始或加工结果）的末端节点，尚未画出时先画出它的来路。 */
  const tail = (id: string, rows?: number): ChainNode => {
    const known = tails.get(id)
    if (known) return known
    const dataset = all.get(id)
    let current: ChainNode
    if (!dataset || building.has(id)) {
      current = add({ id: 'source:' + id, kind: 'source', title: datasetName(id), detail: '原始数据', rows: rows === undefined ? undefined : rows + ' 行', refs: [] }, [])
    } else {
      building.add(id)
      const fields = new Map(dataset.columns.map(column => [column.field, column.label || column.field]))
      const label = (field: string) => fields.get(field) ?? field
      current = tail(dataset.input, dataset.steps[0]?.inputRows)
      for (const step of dataset.steps) {
        const joined = step.op === 'join' ? textValue(step.detail?.with) : ''
        const parts = describeNodes(step, label, datasetName)
        // 先画出被关联的数据，再回到主数据这一列画关联节点。
        const parents = joined ? [current, tail(joined)] : [current]
        parts.forEach((part, index) => {
          current = add({
            id: `${id}:${step.index}:${index}`, kind: 'step', ...part, refs: stepRefs(step), note: step.note,
            rows: index < parts.length - 1 || step.outputRows === undefined ? undefined : step.inputRows === step.outputRows ? step.outputRows + ' 行' : `${step.inputRows} → ${step.outputRows} 行`,
          }, index ? [current] : parents)
        })
      }
      building.delete(id)
    }
    tails.set(id, current)
    return current
  }
  // 被其他目标直接使用的加工结果只是中间步骤，随使用它的链路一起画出，不单独作为输出。
  const consumed = consumedIds(targets)
  const finals = targets.filter(item => !consumed.has(item.id))
  // 先画完全部加工步骤再接输出节点，避免输出占住后续加工要沿用的列。
  const ends = (finals.length ? finals : targets).map(dataset => [dataset, tail(dataset.id)] as const)
  for (const [dataset, end] of ends) {
    add({ id: 'output:' + dataset.id, kind: 'output', title: dataset.name || '输出数据集', detail: dataset.output || '输出数据集', rows: dataset.rowCount === undefined ? undefined : dataset.rowCount + ' 行', refs: [] }, [end])
  }
  // 同一数据分出的支线排在主列左侧，关联进来的数据在右侧：两类横线各走一边，不会互相穿过而被误读为相连。
  const order: number[] = []
  const place = (lane: number) => {
    laneOrigins.forEach((origin, fork) => { if (origin === lane) place(fork) })
    order.push(lane)
  }
  laneOrigins.forEach((origin, lane) => { if (origin === undefined) place(lane) })
  return { nodes: [...nodes.values()].map(node => ({ ...node, lane: order.indexOf(node.lane) })), edges }
}

/** 一个结果的全部来路上的步骤，包括它引用的其他加工结果。 */
function lineage(item: FlowDataset, all: Map<string, FlowDataset>, visited = new Set<string>()): FlowStep[] {
  if (visited.has(item.id)) return []
  visited.add(item.id)
  return [item.input, ...item.steps.map(step => step.op === 'join' ? textValue(step.detail?.with) : '')].flatMap(id => {
    const upstream = all.get(id)
    return upstream ? lineage(upstream, all, visited) : []
  }).concat(item.steps)
}

/**
 * 按数据集整理加工链路：最终输出按其主数据集归组，同一数据集的全部加工画在一张图里，每条链路只出现一次。
 * 只为关联而加工的数据集没有自己的输出，随使用它的链路一起画出，并列在组名中。
 * 已被替换的加工结果不参与结论，不展示。未进入链路的规则另附原因。
 */
function datasetChains(items: FlowDataset[], verification: Pick<ProcessingVerification, 'rules'> | undefined, names: Map<string, string>) {
  const all = new Map(items.map(item => [item.id, item]))
  const named = new Map(names)
  for (const item of items) {
    if (item.sourceName) named.set(item.source, item.sourceName)
    for (const [id, name] of Object.entries(item.joinedNames ?? {})) if (name) named.set(id, name)
    named.set(item.id, item.name || item.id)
  }
  const used = items.filter(item => !item.supersededBy)
  const consumed = consumedIds(used)
  const finals = used.filter(item => !consumed.has(item.id))
  const rules = verification?.rules ?? []
  const titles = new Map(rules.map(rule => [rule.ruleRef, rule.title]))
  const groups = new Map<string, FlowDataset[]>()
  for (const item of finals.length ? finals : used) groups.set(item.source, [...groups.get(item.source) ?? [], item])
  const chains = [...groups].map(([id, targets]): DatasetChain => {
    const graph = buildGraph(targets, all, key => named.get(key) ?? key)
    const own = named.get(id) ?? id
    const sources = graph.nodes.filter(node => node.kind === 'source').map(node => node.title)
    return {
      id, graph, composites: targets.flatMap(target => lineage(target, all)).filter((step, index, list) => innerSteps(step).length > 0 && list.indexOf(step) === index), name: [...new Set([own, ...sources])].join('、'),
      rules: [...new Set(graph.nodes.flatMap(node => node.refs))].map(ref => ({ ref, title: titles.get(ref) ?? '' })),
    }
  })
  const drawn = new Set(chains.flatMap(chain => chain.rules.map(rule => rule.ref)))
  const skipped = rules.filter(rule => !drawn.has(rule.ruleRef)).map(rule => ({
    ref: rule.ruleRef, title: rule.title,
    reason: [...new Set((rule.waivers ?? []).map(waiver => waiver.reason))].join('；') || '本次没有记录这条规则的加工步骤。',
  }))
  return { chains, skipped }
}

/** 节点左上角的横坐标。 */
const left = (node: ChainNode) => node.lane * (nodeWidth + laneGap)
/** 节点上边的纵坐标。 */
const top = (node: ChainNode) => node.row * (nodeHeight + rowGap)

/**
 * 两个节点之间的圆角折线。同列直接向下；跨列时在上游所在列空着的情况下先向下、到目标上方再横移，
 * 否则先横移再沿目标列向下，避免连线穿过其他节点。从侧列汇入的箭头错开落点，不与主线重叠。
 */
function edgePath(from: ChainNode, to: ChainNode, nodes: ChainNode[], merging: boolean): string {
  const x1 = left(from) + nodeWidth / 2
  const y1 = top(from) + nodeHeight
  const side = Math.sign(from.lane - to.lane)
  const x2 = left(to) + nodeWidth / 2 + (merging ? side * nodeWidth / 4 : 0)
  const y2 = top(to) - 2
  if (x1 === x2) return `M${x1} ${y1}V${y2}`
  const blocked = nodes.some(node => node.lane === from.lane && node.row > from.row && node.row < to.row)
  const turn = blocked ? y1 + rowGap / 2 : top(to) - rowGap / 2
  const direction = Math.sign(x2 - x1)
  const r = Math.min(cornerRadius, Math.abs(x2 - x1) / 2)
  return `M${x1} ${y1}V${turn - r}Q${x1} ${turn} ${x1 + direction * r} ${turn}H${x2 - direction * r}Q${x2} ${turn} ${x2} ${turn + r}V${y2}`
}

/** 一组数据集的流程图。节点是可读文本，连线仅作示意；实现规则的步骤用强调色标出，并注明规则编号。 */
function ChainDiagram({ graph, label }: { graph: ChainGraph; label: string }) {
  const arrow = useId()
  const { nodes, edges } = graph
  const byId = new Map(nodes.map(node => [node.id, node]))
  const width = Math.max(...nodes.map(left)) + nodeWidth
  const height = Math.max(...nodes.map(top)) + nodeHeight
  // 按从上到下、从左到右的阅读顺序输出节点，读屏与视觉顺序一致。
  const ordered = [...nodes].sort((a, b) => a.row - b.row || a.lane - b.lane)
  return <div className="chain-diagram" role="region" aria-label={label} tabIndex={0}>
    <div className="chain-canvas" style={{ inlineSize: width, blockSize: height }}>
      <svg width={width} height={height} aria-hidden="true">
        <defs><marker id={arrow} viewBox="0 0 10 10" refX="8" refY="5" markerWidth="7" markerHeight="7" orient="auto">
          <path d="M2 1 8 5 2 9" /></marker></defs>
        {edges.map(edge => {
          const from = byId.get(edge.from)!
          const to = byId.get(edge.to)!
          const merging = edges.filter(item => item.to === edge.to).length > 1
          return <path key={edge.from + '>' + edge.to} d={edgePath(from, to, nodes, merging)} markerEnd={`url(#${arrow})`} />
        })}
      </svg>
      <ol>{ordered.map(node => <li key={node.id} className="chain-node" data-kind={node.kind} data-rule={node.refs.length > 0 || undefined}
        title={[node.title, node.detail, node.note].filter(Boolean).join('\n')}
        style={{ insetInlineStart: left(node), insetBlockStart: top(node), inlineSize: nodeWidth, blockSize: nodeHeight }}>
        <strong>{node.title}</strong>
        {node.detail && <span>{node.detail}</span>}
        {(node.rows || node.refs.length > 0) && <small>{node.refs.map(ref => <span key={ref} className="chain-ref">{ref}</span>)}{node.rows}</small>}
      </li>)}</ol>
    </div>
  </div>
}

/** 按数据集分段画出流程图，图下列出各编号对应的规则。 */
function ChainSections({ chains }: { chains: DatasetChain[] }) {
  return <>
    {chains.map(chain => <section key={chain.id} aria-label={chain.name}>
      <h3>{chain.name}</h3>
      <ChainDiagram graph={chain.graph} label={chain.name + '的加工流程图'} />
      <CompositeDetails steps={chain.composites} />
      {chain.rules.length > 0 && <ul className="chain-rules">{chain.rules.map(rule =>
        <li key={rule.ref}><span className="chain-ref">{rule.ref}</span>{rule.title}</li>)}</ul>}
    </section>)}
  </>
}

/** 已发布链路的完整流程图；没有可展示的步骤时说明原因。 */
export function ChainFlowDiagram({ flow }: { flow: ChainFlow }) {
  const { chains } = datasetChains(flow.datasets, flow.rules && { rules: flow.rules.map(rule => ({ ...rule, level: '', datasets: [] })) }, new Map(Object.entries(flow.names)))
  return <>{flow.note && <p className="muted">{flow.note}</p>}<ChainSections chains={chains} /></>
}

/** 链路的文字概览：每个最终输出一条，先列出用到的全部数据集，再依次列出主线上的步骤名称。 */
export function chainOutline(flow: ChainFlow): { sources: string[]; steps: string[] }[] {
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
      steps: [...input.steps, ...item.steps.flatMap(step => describeNodes(step, field => labels.get(field) ?? field, name).map(part => part.title))],
    }
  }
  return flow.datasets.filter(item => !consumed.has(item.id)).map(item => {
    const line = trace(item.id, new Set())
    return { ...line, sources: [...new Set(line.sources)] }
  })
}

/**
 * 「算子链路」对话框：按数据集分组展示本次加工的完整链路，图下列出各编号对应的规则。
 * 数据来自本次结论记录的实际加工步骤，不是规则原文的推测。
 */
function ChainDialog({ items, verification, datasetNames, onClose }: ChainProps & { onClose: () => void }) {
  const dialog = useRef<HTMLDialogElement>(null)
  const titleId = useId()
  useEffect(() => {
    const node = dialog.current
    if (node && !node.open) node.showModal()
  }, [])
  const { chains, skipped } = datasetChains(items, verification, datasetNames)
  return <dialog className="dialog chain-dialog" ref={dialog} aria-labelledby={titleId} onClose={onClose}>
    <DialogHeading id={titleId} icon={Workflow}>算子链路</DialogHeading>
    <ChainSections chains={chains} />
    {skipped.length > 0 && <section aria-label="未进入链路的规则">
      <h3>未进入链路的规则</h3>
      <ul className="chain-rules">{skipped.map(rule =>
        <li key={rule.ref}><span className="chain-ref">{rule.ref}</span><span>{rule.title}<small>{rule.reason}</small></span></li>)}</ul>
    </section>}
  </dialog>
}

type ChainProps = { items: ProcessedDataset[]; verification?: ProcessingVerification; datasetNames: Map<string, string> }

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
  const consumed = consumedIds(used)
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
    {ordered.length > 1 && <div className="preview-view-switch" role="group" aria-label="加工结果">{ordered.map(item =>
      <Button key={item.id} className="compact-button" aria-pressed={item.id === dataset.id} onClick={() => { setSelected(item.id); setPage(0) }}>
        {item.name || item.id}{consumed.has(item.id) ? '（中间结果）' : ''}
      </Button>)}</div>}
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
