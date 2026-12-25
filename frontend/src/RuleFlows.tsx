import { useId, useState } from 'react'
import { appliesToDataset, boundDatasetIds, type RuleDatasetScope } from './ruleDatasetScope'
import { Badge, HelpTip } from './ui'

/** 样式渲染规则的结构化写法：满足条件的行，整行或某个字段套用颜色、加粗与标签。 */
export type RenderRule = { datasetId?: string; description?: string; conditions?: { field: string; op: string; value?: unknown }[]; match?: string; target: string; field?: string; color?: string; bold?: boolean; badge?: string }
/** 窗口计算在什么范围内算、按什么顺序、得到什么。 */
type FlowWindow = { kind: string; within: string; order?: string; result: string }
export type FlowStep = { category: string; text: string; window?: FlowWindow; operator?: string; rules: string[] }
/** 数据集的一种用途。有合并步骤时，datasets 共同得到一份结果；没有时各自按相同步骤加工。 */
export type DatasetFlow = { name: string; kind: 'detail' | 'summary'; grain: string; datasets: { datasetId: string; role?: string }[]; steps: FlowStep[] }
/** 某条规则在一些数据集上用不到的原因。 */
export type FlowSkip = { rule: string; datasetIds: string[]; reason: string }
/** 逐个数据集整理时的进度。 */
export type FlowProgress = { done: string[]; failed: string[]; current?: string; total: number }
/** 步骤所依据的规则；ref 为平台编号（L、S、M 加序号），只用于对应，不显示给作者。 */
export type FlowRule = { ref: string; title: string; scope: RuleDatasetScope; renders?: RenderRule[] }

const renderOps: Record<string, string> = { eq: '等于', ne: '不等于', gt: '大于', gte: '大于等于', lt: '小于', lte: '小于等于', in: '属于', not_in: '不属于', contains: '包含', not_contains: '不包含', starts_with: '开头是', ends_with: '结尾是', is_null: '为空', is_not_null: '不为空' }
const renderColors: Record<string, [string, string]> = { red: ['红色', '#d93025'], orange: ['橙色', '#e8710a'], yellow: ['黄色', '#b58105'], green: ['绿色', '#067647'], blue: ['蓝色', '#1a73e8'], gray: ['灰色', '#596579'] }

/** 步骤类别的业务名称，与后端 engine.FlowCategories 一致。 */
const stepLabels: Record<string, string> = {
  filter: '数据筛选', merge: '跨数据集合并', calculate: '字段计算', group: '分组', aggregate: '汇总', window: '窗口计算', compare: '同比环比',
  post_calculate: '汇总后计算', result_filter: '结果筛选', pivot: '行转列', sort: '排序', limit: '取前几名', select: '选取字段',
  format: '展示格式', render: '条件标色', operator: '自定义算子',
}
const windowLabels: Record<string, string> = { rank: '排名', running: '累计', offset: '前后期取值', share: '占比', group: '组内合计或极值', streak: '连续段' }

/** 一条渲染规则的业务表述：条件 → 作用对象 → 样式，颜色以对应色块示意。 */
export function RenderLine({ rule }: { rule: RenderRule }) {
  const conditions = (rule.conditions ?? []).map(c => c.field + ' ' + (renderOps[c.op] ?? c.op) + (c.value === undefined || c.value === null ? '' : ' ' + (Array.isArray(c.value) ? c.value.join('、') : String(c.value))))
  const when = conditions.length ? conditions.join(rule.match === 'any' ? ' 或 ' : ' 且 ') : '其余记录'
  const color = rule.color ? renderColors[rule.color] : undefined
  return <li><span>{when}</span><span aria-hidden="true">→</span><span>{rule.target === 'field' ? '「' + rule.field + '」' : '整行'}</span>
    {color && <b style={{ color: color[1] }}>{color[0]}</b>}{rule.bold && <b>加粗</b>}{rule.badge && <Badge>{rule.badge}</Badge>}</li>
}

/** 规则按适用范围的叫法，与规则草稿的配置方式对应。 */
function scopeLabel(scope: RuleDatasetScope) {
  const bound = boundDatasetIds(scope)
  if (bound.length > 1) return '多个数据集规则'
  if (bound.length === 1) return '单个数据集规则'
  return scope.excludedDatasetIds?.length ? '排除数据集规则' : '全部数据集规则'
}

/** 一个加工步骤：类别、具体内容；窗口计算另写明范围、顺序与结果；条件标色附样式示意；末尾注明来自哪条规则。 */
function StepItem({ step, rules, datasetId }: { step: FlowStep; rules: Map<string, FlowRule>; datasetId: string }) {
  const sources = step.rules.map(ref => rules.get(ref)).filter(rule => rule !== undefined)
  const renders = step.category === 'render' ? sources.flatMap(rule => rule.renders ?? []).filter(r => !r.datasetId || r.datasetId === datasetId) : []
  const w = step.window
  return <li className="dataset-flow-step">
    <div className="dataset-flow-step-title"><strong>{stepLabels[step.category] ?? step.category}</strong>
      {w && <Badge>{windowLabels[w.kind] ?? w.kind}</Badge>}{step.operator && <Badge>{step.operator}</Badge>}</div>
    <p>{step.text}</p>
    {w && <dl className="dataset-flow-window">
      <div><dt>计算范围</dt><dd>{w.within}</dd></div>
      {w.order && <div><dt>排列顺序</dt><dd>{w.order}</dd></div>}
      <div><dt>得到</dt><dd>{w.result}</dd></div>
    </dl>}
    {renders.length > 0 && <ul className="rule-render-lines" aria-label="条件样式">{renders.map((r, i) => <RenderLine key={i} rule={r} />)}</ul>}
    {sources.length > 0 && <small>来自：{sources.map(rule => scopeLabel(rule.scope) + '「' + rule.title + '」').join('、')}</small>}
  </li>
}

/**
 * 润色规则按数据集展示：左侧选择数据集，右侧每种用途一张卡片，按实际应用的先后列出步骤，没有的类别不出现。
 * 润色进行中传入 progress：已完成的数据集随时可以查看，其余标明正在整理或等待。
 * 用不到的规则与还没有整理出步骤的规则列在卡片之后，保证每条适用规则都有交代。
 */
export function RuleFlows({ flows, skips, rules, names, progress }: { flows: DatasetFlow[]; skips: FlowSkip[]; rules: FlowRule[]; names: Map<string, string>; progress?: FlowProgress }) {
  const titleId = useId()
  const [picked, setPicked] = useState<string>()
  const ids = [...names.keys()]
  const selected = picked && names.has(picked) ? picked : ids[0]
  const byRef = new Map(rules.map(rule => [rule.ref, rule]))
  const usesOf = (id: string) => flows.filter(flow => flow.datasets.some(d => d.datasetId === id))
  if (!selected) return null
  const shown = usesOf(selected)
  /** 数据集在左侧清单中的状态：进行中的显示整理进度，其余显示用途数量。 */
  const state = (id: string) => {
    if (progress?.current === id) return '正在整理'
    if (progress && !progress.done.includes(id)) return '等待整理'
    if (progress?.failed.includes(id)) return '没有整理出来'
    const count = usesOf(id).length
    return count ? count + ' 种用途' : '没有用途'
  }
  // 还没整理到的数据集也可能已出现在先前的合并用途中，照常显示，并说明其余内容尚未完成。
  const waiting = !!progress && !progress.done.includes(selected)
  const used = new Set(shown.flatMap(flow => flow.steps.flatMap(step => step.rules)))
  const rest = rules.filter(rule => !used.has(rule.ref) && appliesToDataset(rule.scope, selected))
    .map(rule => ({ rule, reason: skips.find(skip => skip.rule === rule.ref && skip.datasetIds.includes(selected))?.reason }))
  return <div className="hub-products"><section className="rule-product-panel" aria-labelledby={titleId}>
    <h3><span id={titleId}>数据集加工步骤</span>
      <HelpTip label="数据集加工步骤说明" text={'选择一个数据集，查看它被用在哪些地方，以及每一处依次怎样加工。\n· 明细：保留逐条记录。汇总：多条记录合成一行。\n· 同一数据集有几种用途就有几张卡片。\n· 步骤按实际应用的先后排列，规则没有要求的步骤不列出。'} />
      {progress && <Badge tone="processing">已完成 {progress.done.length}/{progress.total}</Badge>}</h3>
    <div className="dataset-flow-layout">
      <ul className="dataset-flow-datasets" aria-label="选择数据集">{ids.map(id => {
        return <li key={id}><button type="button" data-waiting={progress && !progress.done.includes(id) || undefined} aria-pressed={id === selected} onClick={() => setPicked(id)}>
          <span>{names.get(id)}</span><small>{state(id)}</small></button></li>
      })}</ul>
      <div className="dataset-flow-detail" role="group" aria-label={names.get(selected) + '的用途'}>
        {shown.length > 0 && <div className="dataset-flow-uses">{shown.map(flow => {
          const merged = flow.steps.some(step => step.category === 'merge')
          const own = flow.datasets.find(d => d.datasetId === selected)
          const others = flow.datasets.filter(d => d.datasetId !== selected && names.has(d.datasetId))
          return <article key={flow.name} className="dataset-flow-use" aria-label={flow.name}>
            <header><h4>{flow.name}</h4>
              <Badge tone={flow.kind === 'summary' ? 'primary' : undefined}>{flow.kind === 'summary' ? '汇总' : '明细'}</Badge>
              {merged && others.length > 0 && <Badge tone="warning">与 {others.length} 个数据集合并</Badge>}
              <span className="muted">{flow.grain}</span></header>
            {merged && <div className="dataset-flow-roles">
              {own?.role && <p><strong>本数据集：</strong>{own.role}</p>}
              {others.map(d => <p key={d.datasetId}><strong>{names.get(d.datasetId)}：</strong>{d.role}</p>)}</div>}
            <ol>{flow.steps.map((step, i) => <StepItem key={i} step={step} rules={byRef} datasetId={selected} />)}</ol>
          </article>
        })}</div>}
        {waiting && <p className="muted" role="status">{progress.current === selected ? '正在整理这个数据集的加工步骤，完成后显示在这里。' : '数据集逐个整理，轮到后显示在这里。可以先查看已完成的数据集。'}</p>}
        {!waiting && rest.length > 0 && <div className="dataset-flow-rest"><h4>没有列入步骤的规则</h4>
          <ul>{rest.map(({ rule, reason }) => <li key={rule.ref}><strong>{rule.title}</strong>：{reason ?? '还没有整理出对应步骤，编排时仍会执行。重新润色可补齐。'}</li>)}</ul></div>}
        {!waiting && !shown.length && !rest.length && <p className="muted">没有适用于这个数据集的规则。</p>}
      </div>
    </div>
  </section></div>
}
