import { ArrowUpRight, CircleAlert, CircleCheck, Lightbulb, PencilLine, type LucideIcon } from 'lucide-react'
import { useId } from 'react'
import { DatasetChips } from './DatasetChips'
import { Button, HelpTip } from './ui'

/** 修改的位置：逻辑或样式规则草稿、设计思路、关联的数据集、参数。 */
export type AdviceTarget = 'logic' | 'style' | 'design' | 'datasets' | 'parameters'
/** 一条修改建议：有什么问题、到哪里、怎样改；example 是可以直接放进草稿的完整文字。 */
export type RuleAdvice = {
  level: 'required' | 'recommended' | 'confirm'
  target: AdviceTarget
  title: string
  issue: string
  action: string
  example?: string
  /** 要改写的草稿；为空表示新增草稿，或修改位置不在草稿中。 */
  sourceRuleIds?: string[]
  datasetIds?: string[]
}
/** 打开草稿对话框的请求：ruleId 为空时新增；instruction 是预先填入的建议文字。 */
export type DraftRequest = { id: number; style: boolean; ruleId?: string; instruction?: string; datasetIds?: string[] }
/** 建议所指的其他页签。 */
export type AdviceTab = 'overview' | 'scope'

const levels: Record<RuleAdvice['level'], { label: string; icon: LucideIcon }> = {
  required: { label: '需要修改', icon: CircleAlert },
  recommended: { label: '建议补充', icon: Lightbulb },
  confirm: { label: '认可则不用改', icon: CircleCheck },
}
const levelOrder = Object.keys(levels)
const targets: Record<AdviceTarget, { place: string; tab?: AdviceTab }> = {
  logic: { place: '规则配置 › 逻辑规则草稿' },
  style: { place: '规则配置 › 样式规则草稿' },
  design: { place: '基本信息 › 设计思路', tab: 'overview' },
  datasets: { place: '数据范围 › 数据集', tab: 'scope' },
  parameters: { place: '数据集设置 › 筛选条件', tab: 'scope' },
}

/**
 * 旧版润色只留下一句文字意见，没有写明位置与改法。按文字判断应到哪里修改，并给出该处通用的改法；
 * 重新润色后由新的建议替代。
 */
export function legacyAdvice(note: string): RuleAdvice {
  const target: AdviceTarget = /规则草稿未|补充规则|规则「/.test(note) ? 'logic'
    : /数据源未登记|不在当前关联|关联该数据集|移除/.test(note) ? 'datasets'
    : /参数/.test(note) ? 'parameters'
    : /排序|排列|精度|小数|展示|标色|颜色|加粗/.test(note) ? 'style'
    : /设计思路/.test(note) ? 'design' : 'logic'
  const guide: Record<AdviceTarget, [string, string]> = {
    logic: ['补充计算或筛选口径', '添加或修改一条逻辑规则草稿，写明统计对象、算法、分组和筛选条件，例如「按门店统计销售额合计，只计入已完成的订单」。'],
    style: ['补充展示要求', '添加一条样式规则草稿，写明排序字段与方向、展示哪些字段或保留几位小数，例如「按销售额从高到低排列，占比保留两位小数」。'],
    design: ['核对设计思路的文字', '修改设计思路中对应的文字，使它与实际关联的数据集和规则一致。'],
    datasets: ['检查关联的数据集', '在数据范围中关联缺少的数据集，或移除已停用、不再需要的数据集。'],
    parameters: ['绑定所需的参数', '在数据集设置的筛选条件中，把对应条件的值来源选为「参数」；不需要随参数变化时，把草稿改写为固定取值。'],
  }
  const [title, action] = guide[target]
  return { level: /已按/.test(note) ? 'confirm' : 'recommended', target, title, issue: note, action }
}

/**
 * 校验后的修改建议，以彩色卡片逐条列出：颜色表示紧要程度，每张卡片依次写明问题、怎么改、可直接使用的写法，
 * 并提供直达修改位置的按钮。没有需要处理的事项时明确告诉用户不用修改。
 */
export function RuleAdviceCards({ items, names, labels, draftTexts, readOnly, onDraft, openTab }: {
  items: RuleAdvice[]
  names: Map<string, string>
  /** 草稿编号到页面名称（如「逻辑草稿 1」）。 */
  labels: Map<string, string>
  /** 当前草稿的全部文字，用于判断建议是否已经采用。 */
  draftTexts: Set<string>
  readOnly?: boolean
  onDraft: (request: Omit<DraftRequest, 'id'>) => void
  openTab?: (tab: AdviceTab) => void
}) {
  const titleId = useId()
  const sorted = [...items].sort((a, b) => levelOrder.indexOf(a.level) - levelOrder.indexOf(b.level))
  return <section className="rule-advice spaced" aria-labelledby={titleId}>
    <h3><span id={titleId}>如何修改规则</span>{items.length > 0 && <span className="rule-product-count">{items.length}</span>}
      <HelpTip label="如何修改规则说明" text={'按卡片中的「怎么改」修改后，点击「重新润色」即可生效；不修改也可以发布。\n· 需要修改：不改会影响计算或结论。\n· 建议补充：补充后规则更完整。\n· 认可则不用改：已按默认口径处理，与预期不同时再修改。'} /></h3>
    {!items.length ? <p className="rule-advice-clear"><CircleCheck size={18} aria-hidden="true" />规则已核对，没有需要修改的地方。</p>
      : <ul>{sorted.map((item, index) => {
        const { label, icon: Icon } = levels[item.level]
        const { place, tab } = targets[item.target]
        const style = item.target === 'style'
        const rules = (item.sourceRuleIds ?? []).filter(id => labels.has(id))
        const datasets = (item.datasetIds ?? []).filter(id => names.has(id))
        const adopted = !!item.example && draftTexts.has(item.example.trim())
        const known = rules.map(id => labels.get(id)).join('、')
        return <li key={index} className="rule-advice-card" data-level={item.level}>
          <header><Icon size={18} aria-hidden="true" /><h4>{item.title}</h4><span className="rule-advice-level">{adopted ? '已采用' : label}</span></header>
          <dl>
            <div><dt>问题</dt><dd>{item.issue}</dd></div>
            <div><dt>改哪里</dt><dd>{place}{known && `（${known}）`}
              {datasets.length > 0 && <DatasetChips scope={{ datasetIds: datasets }} names={names} />}</dd></div>
            <div><dt>怎么改</dt><dd>{item.action}</dd></div>
            {item.example && <div><dt>参考写法</dt><dd><q>{item.example}</q></dd></div>}
          </dl>
          {!readOnly && !adopted && <div className="actions">
            {tab ? openTab && <Button className="compact-button" onClick={() => openTab(tab)}><ArrowUpRight size={16} aria-hidden="true" />前往修改</Button>
              : rules.length ? rules.map(id => <Button key={id} className="compact-button"
                onClick={() => onDraft({ style: labels.get(id)!.startsWith('样式'), ruleId: id, instruction: rules.length === 1 ? item.example : undefined })}>
                <PencilLine size={16} aria-hidden="true" />修改{labels.get(id)}</Button>)
              : <Button className="compact-button" onClick={() => onDraft({ style, instruction: item.example, datasetIds: datasets })}>
                <PencilLine size={16} aria-hidden="true" />{item.example ? '用参考写法添加草稿' : `添加${style ? '样式' : '逻辑'}规则草稿`}</Button>}
          </div>}
        </li>
      })}</ul>}
  </section>
}
