import { ArrowRight, Boxes, ClipboardCheck, Database, Gauge, ListFilter, Sigma, SquareFunction, Table2, type LucideIcon } from 'lucide-react'
import type { DragEvent, ReactNode } from 'react'
import { Badge } from './ui'

/** 算子的一个参数：名称、示例取值与说明。 */
export type TileArgument = { name: string; value?: string; note?: string; optional?: boolean }

/** 各处理阶段的图标与输入、输出。 */
const stages: Record<string, { icon: LucideIcon; name: string; from: string; to: string }> = {
  source: { icon: Database, name: '数据来源', from: '数据集', to: '明细' },
  input: { icon: ListFilter, name: '明细与分组', from: '明细', to: '明细' },
  relation: { icon: Table2, name: '明细运算', from: '明细', to: '明细' },
  aggregate: { icon: Sigma, name: '汇总', from: '明细', to: '分组指标' },
  formula: { icon: SquareFunction, name: '指标计算', from: '分组指标', to: '分组指标' },
  scale: { icon: Gauge, name: '单位换算', from: '分组指标', to: '分组指标' },
  result: { icon: ClipboardCheck, name: '结果处理', from: '分组指标', to: '分组指标' },
  custom: { icon: Boxes, name: '自订算子', from: '明细', to: '明细' },
}

/**
 * 把调用示例拆成各参数的取值，引号与括号内的逗号不拆分。取值去掉外层引号，便于与参数名称对照。
 */
export function callArguments(call: string): string[] {
  const text = call.slice(call.indexOf('(') + 1, call.lastIndexOf(')'))
  const out: string[] = []
  let depth = 0, quote = '', start = 0
  for (let i = 0; i < text.length; i++) {
    const char = text[i]
    if (quote) { if (char === '\\') i++; else if (char === quote) quote = ''; continue }
    if (char === '"') quote = char
    else if ('([{'.includes(char)) depth++
    else if (')]}'.includes(char)) depth--
    else if (char === ',' && !depth) { out.push(text.slice(start, i)); start = i + 1 }
  }
  if (text.trim()) out.push(text.slice(start))
  return out.map(item => /^"(?:[^"\\]|\\.)*"$/.test(item.trim()) ? JSON.parse(item.trim()) as string : item.trim())
}

/**
 * 把示例取值对应到声明的参数：取值不足时，从前往后省略可选参数（例如比较符）；可重复的参数合并余下的取值。
 */
export function matchArguments(declared: { name: string; note?: string; optional?: boolean; repeat?: boolean }[], values: string[]): TileArgument[] {
  let spare = values.length - declared.filter(item => !item.optional).length
  let next = 0
  return declared.map((item, index) => {
    const used = !item.optional || spare-- > 0
    if (!used) return { name: item.name, note: item.note, optional: true }
    const rest = declared.length - index - 1
    const taken = item.repeat ? values.slice(next, Math.max(next + 1, values.length - rest)) : values.slice(next, next + 1)
    next += taken.length
    return { name: item.name + (item.repeat ? '（可多个）' : ''), value: taken.map(value => value === '' ? '空串' : value).join('、') || undefined, note: item.note, optional: item.optional }
  })
}

/**
 * 算子卡片，内置算子与自订算子共用。自上而下回答四个问题：叫什么、做什么、要填什么、用起来得到什么；底部说明处理什么数据。
 */
export function OperatorTile({ stage, name, method, category, badges, description, parameters, parameterText, example, effect, source, action, drag }: {
  stage: string; name: string
  /** 调用名称或编码。 */
  method: string
  category?: string; badges?: ReactNode; description: string
  parameters?: TileArgument[]
  /** 没有逐项说明时使用的整段参数说明。 */
  parameterText?: string
  example?: string; effect?: string
  /** 底部补充信息，例如实现方式。 */
  source?: string
  action?: ReactNode; drag?: { start: (event: DragEvent) => void; end: () => void }
}) {
  const info = stages[stage] ?? stages.custom
  const Icon = info.icon
  return <article className="hub-tile operator-tile" data-stage={stage} draggable={!!drag} onDragStart={drag?.start} onDragEnd={drag?.end}>
    <header>
      <span className="stage-icon" aria-hidden><Icon size={18} /></span>
      <div><h3>{name}</h3><code>{method}</code></div>
      <span className="operator-badges">{badges}{category && <Badge>{category}</Badge>}</span>
    </header>
    <p className="operator-summary">{description}</p>
    <section aria-label="参数"><h4>参数</h4>
      {parameters?.length ? <dl className="operator-arguments">{parameters.map(item => <div key={item.name}>
        <dt>{item.name}{item.optional && <small>可选</small>}</dt><dd>{item.value !== undefined && <code>{item.value}</code>}{item.note && <span>{item.note}</span>}</dd></div>)}</dl>
        : <p className="muted">{parameterText || '不需要参数'}</p>}
    </section>
    {(example || effect) && <section aria-label="示例"><h4>示例</h4>
      {example && <code className="hub-code">{example}</code>}{effect && <p>{effect}</p>}</section>}
    <footer><span>{info.name}</span><span>{info.from}<ArrowRight size={14} aria-label="得到" />{info.to}</span>{source && <span>{source}</span>}</footer>
    {action && <div className="operator-action">{action}</div>}
  </article>
}
