import { FilePenLine, Sparkles, ChartNoAxesCombined, ChevronDown, Play, RefreshCw, Workflow } from 'lucide-react'
import { createPortal } from 'react-dom'
import { useCallback, useEffect, useEffectEvent, useId, useMemo, useRef, useState, type Dispatch, type MutableRefObject, type ReactNode, type SetStateAction } from 'react'
import { admin, arrayValue, textValue, type JsonObject, type Resource, type SourceTable } from './api'
import { published } from './ConfigFields'
import { ChartView, RuleEffectResults, type PreviewHistoryMeta, type PreviewHistoryResponse, type RulePreviewRunRequest, type UnitConclusionResponse } from './EffectResult'
import { ParameterInputs, makeParams } from './Preview'
import { parameterAssetDefault, parameterDeclaration, unitParameterBindings, type ParameterAsset } from './parameterAssetConfig'
import { PreviewProcessingNotice, runAgentTask, stopAgentTask } from './previewProcessing'
import { RuleSummary } from './RuleSummary'
import { ChainButton, ProcessedData, type ChainRule } from './ProcessingChains'
import { appendPiActivity, PiAgentActivity, useFinished, type PiActivity } from './PiAgentActivity'
import { datasetAPIParameterIds, SceneAgentRules, sceneDatasetNames, sceneDatasets, type SceneDataset, type SceneEditProps } from './SceneFields'
import { ruleDraftValues } from './Resources'
import { DatasetChips } from './DatasetChips'
import { RenderLine, RuleFlows, type DatasetFlow, type FlowProgress, type FlowRule, type FlowSkip, type RenderRule } from './RuleFlows'
import { legacyAdvice, RuleAdviceCards, type AdviceTab, type DraftRequest, type RuleAdvice } from './RuleAdvice'
import { boundDatasetIds, type RuleDatasetScope } from './ruleDatasetScope'
import { rulesInPriorityOrder, withListPriority } from './rulePriority'
import { isStructured, RuleBuilder, RuleMappingView, structuredRules, useRuleMapping } from './RuleBuilder'
import { ConfirmAction, DialogHeading, Badge, Button, Card, Empty, ErrorNotice, Guidance, HelpTip, Loading, Select, useLoad } from './ui'

/** A check the polisher derived from a logic rule; the platform runs it on the processed data. */
type RuleAssertion = { id?: string; kind: string; datasetId?: string; description: string; disabled?: boolean }
/** A check of the conclusion's wording per object; the platform runs it on the submitted conclusion. */
type RuleStatement = { id?: string; kind: string; datasetId?: string; description: string; objects?: { name: string }[]; when?: string; expect?: string; group?: string; priority?: number; disabled?: boolean }
type RuleCard = RuleDatasetScope & { fieldBindings?: {datasetId:string;term:string;fieldId?:string;aggregation?:string}[]; title: string; instruction: string; category?: CardCategory; renders?: RenderRule[]; sourceRuleIds: string[]; assertions?: RuleAssertion[]; statements?: RuleStatement[] }
type MetricDemand = { id: string; name: string; instruction: string; basis: 'rule' | 'field' | 'missing'; datasetIds?: string[]; ruleIds?: string[]; note?: string }
/** 设计思路或草稿中与实际名称不一致的数据集写法。待确认时 datasetIds 是候选。 */
type DatasetMention = { text: string; datasetIds?: string[]; status: 'mapped' | 'unclear' | 'confirmed'; note?: string; inDesign?: boolean; ruleIds?: string[] }
type Optimization = {
  draftFingerprint: string
  /** 生成这份润色时的草稿；润色据此持续生效，直到再次润色。 */
  sourceLogicRules?: JsonObject[]
  sourceStyleRules?: JsonObject[]
  summary?: string
  /** 从设计思路整理出的指标需求，与规则一起驱动算子链路。 */
  metrics?: MetricDemand[]
  /** 整理指标需求时的设计思路，之后修改时提示重新润色。 */
  sourceDesign?: string
  /** 用户对这份润色规则的修改建议；重新润色时与已生成规则、原始草稿一起交给润色技能，完成后清空。 */
  suggestion?: string
  /** 润色时核对过的数据集写法，编排时据此定位数据集。 */
  datasetMentions?: DatasetMention[]
  /** 按数据集整理的加工步骤；旧润色与整理失败时没有，改按规则类别展示。 */
  flows?: DatasetFlow[]
  flowSkips?: FlowSkip[]
  logicCards: RuleCard[]
  styleCards: RuleCard[]
  changes: string[]
  /** 写明改哪里、怎么改的修改建议。 */
  advice?: RuleAdvice[]
  /** 旧版润色的纯文字意见。 */
  validationNotes?: string[]
  conflicts: { sourceRuleIds: string[]; message: string; ignored?: boolean }[]
  /** Advisory findings from checking rule wording against registered fields. Never blocking. */
  fieldNotes?: { sourceRuleIds: string[]; datasetIds?: string[]; message: string; action?: string; example?: string }[]
  /** Values the analysing agent works out from the data for statement checks. */
  statementContext?: { name: string; description: string }[]
  /** How each card's row assertions were admitted (independent author, boundary data, mutation testing). */
  assertionQualification?: AssertionQualification[]
  /** How each card's statement assertions were admitted (independent branch reading, sampled data, wrong-branch mutants). */
  statementQualification?: StatementQualification[]
}
type AssertionQualification = {
  card: string; cardTitle?: string; datasetId: string; source: string; status: string
  rounds: number; boundaryRows: number; mutants: number; killed: number; equivalent?: number
  survivors?: string[]; disagreements?: string[]; note?: string
}
type StatementQualification = {
  card: string; cardTitle?: string; status: string; rounds: number; revised?: boolean
  sampleRows: number; branches: number; mutants: number; killed: number
  gaps?: string[]; survivors?: string[]; disagreements?: string[]; note?: string
}

/** 润色卡片的四种类别；旧版润色未标类别时按所在分组归入计算或展示规则。 */
type CardCategory = 'calculation' | 'filter' | 'display' | 'render'
const categoryTabs: { key: CardCategory; label: string; stage: string; empty: string }[] = [
  { key: 'calculation', label: '计算规则', stage: '数据加工', empty: '没有需要计算的指标。规则只要求筛选或展示时，这里为空。' },
  { key: 'filter', label: '过滤规则', stage: '数据加工', empty: '没有过滤条件。若业务只需要部分数据，请在逻辑规则中写明条件后重新润色。' },
  { key: 'display', label: '展示规则', stage: '数据加工', empty: '尚未指定排序、取前几项、字段或精度要求。' },
  { key: 'render', label: '样式渲染规则', stage: '结论输出', empty: '尚未指定按条件标色、加粗或标签的要求。' },
]

/**
 * 没有按数据集整理的步骤时（旧润色或整理失败），润色成果按规则类别分区展示，两列网格：第一行为计算规则、过滤规则，第二行为展示规则、样式渲染规则。
 * 前三类属于数据加工阶段，样式渲染规则属于结论输出阶段（附条件样式与表述核对）。类别由润色技能标注在每张卡片上。
 * 每条规则直接展示完整内容：先逐个列出数据集胶囊，后接规则全文；不再拆分标题与来源说明。
 */
function RuleProducts({value,names}: { value:Optimization; names:Map<string,string>; labels:Map<string,string> }) {
  const legacy=[...value.logicCards,...value.styleCards].some(c=>!c.category)
  const cards=(category:CardCategory)=>[
    ...value.logicCards.filter(c=>(c.category||'calculation')===category),
    ...value.styleCards.filter(c=>(c.category||'display')===category),
  ]
  const statements=value.logicCards.flatMap(c=>(c.statements||[]).map(s=>({c,s})))
  return <div className="hub-stack hub-products">
    {legacy&&<Guidance tone="warning">这份润色来自旧版本，卡片未区分计算与过滤规则，暂按逻辑规则归入计算规则。请点击「重新润色」按四类规则整理。</Guidance>}
    <div className="rule-products-grid">{categoryTabs.map(t=>{
      const shown=cards(t.key)
      const extra=t.key==='render'?statements:[]
      return <section key={t.key} className="rule-product-panel" aria-labelledby={'rule-product-'+t.key}>
        <h3 id={'rule-product-'+t.key}>{t.label}<span className="rule-product-count">{shown.length}</span><Badge>{t.stage}</Badge></h3>
        {(shown.length>0||extra.length>0)&&<ul className="rule-product-items">
          {shown.map((c,i)=><li key={i} className="rule-product-item">
            <DatasetChips scope={c} names={names}/>
            <div className="rule-product-text"><p>{c.instruction}</p>
              {!!c.renders?.length&&<ol className="rule-render-lines" aria-label="条件样式">{c.renders.map((r,j)=><RenderLine key={j} rule={r}/>)}</ol>}
            </div></li>)}
          {extra.map(({c,s},i)=><li key={'st'+i} className="rule-product-item" data-disabled={s.disabled||undefined}>
            <DatasetChips scope={s.datasetId?{datasetId:s.datasetId}:c} names={names}/>
            <div className="rule-product-text"><p>{s.when?'当 '+s.when+' 时':'始终'}{s.expect==='absent'?'不出现':'表述'}：{s.description}{s.disabled&&<> <Badge>已停用</Badge></>}</p></div></li>)}
        </ul>}
        {!shown.length&&!extra.length&&<p className="muted">{t.empty}</p>}
      </section>
    })}</div>
  </div>
}

/**
 * 汇总一份润色结果中需要作者处理的事项：字段对不上、指标缺口径、润色与复核给出的建议，以及旧版的文字意见。
 * 都整理成同一种写明位置与改法的建议；withMetrics 为 false 时设计思路已改动，缺口径的指标不再适用。
 */
function collectAdvice(value: Optimization, labels: Map<string, string>, withMetrics: boolean): RuleAdvice[] {
  const fields = (value.fieldNotes ?? []).map((note): RuleAdvice => ({
    level: 'required', target: labels.get(note.sourceRuleIds[0])?.startsWith('样式') ? 'style' : 'logic', title: '修正与数据对不上的字段',
    issue: note.message, example: note.example, sourceRuleIds: note.sourceRuleIds, datasetIds: note.datasetIds,
    action: note.action || '把草稿中对不上的字段或取值，改成所列数据集中已有的名称；数据集中确实没有时，先在「数据范围」关联含有该字段的数据集。',
  }))
  const metrics = withMetrics ? (value.metrics ?? []).filter(item => item.basis === 'missing').map((item): RuleAdvice => ({
    level: 'required', target: 'logic', title: `补充「${item.name}」的计算口径`, datasetIds: item.datasetIds,
    issue: (item.note ? item.note.replace(/[。；]?$/, '。') : '') + '补充之前不会计算这项指标。',
    action: `添加一条逻辑规则草稿，写明「${item.name}」由哪些字段怎样算出、按什么分组、保留几位小数；是比率时写明分子和分母。`,
  })) : []
  return [...fields, ...metrics, ...value.advice ?? [], ...(value.validationNotes ?? []).map(note => {
    // 旧意见中可能夹带内部编号，换成页面上的名称。
    let readable = note
    for (const [id, label] of labels) if (id) readable = readable.replaceAll(id, `「${label}」`)
    return legacyAdvice(readable)
  })]
}

/** 步骤可以依据的规则，编号与后端一致：逻辑卡片 L、样式卡片 S，以及由字段直接统计的指标 M。 */
function flowRules(value: Pick<Optimization, 'logicCards' | 'styleCards' | 'metrics'>): FlowRule[] {
  const card = (prefix: string) => (item: RuleCard, index: number): FlowRule => ({ ref: prefix + (index + 1), title: item.title, scope: item, renders: item.renders })
  return [...value.logicCards.map(card('L')), ...value.styleCards.map(card('S')),
    ...(value.metrics ?? []).flatMap((item, index): FlowRule[] => item.basis === 'field' ? [{ ref: 'M' + (index + 1), title: item.name, scope: { datasetIds: item.datasetIds } }] : [])]
}

/**
 * 算子链路的设计依据：规则卡片（L、S）与设计思路中的指标（M），编号与编排时一致。
 * 口径由规则规定的指标没有自己的步骤，按来源草稿对应到实现它的规则。
 */
function chainRules(value: Optimization): ChainRule[] {
  const metrics = value.metrics ?? []
  const card = (prefix: string, fallback: CardCategory) => (item: RuleCard, index: number): ChainRule => ({
    ruleRef: prefix + (index + 1), title: item.title, kind: item.category || fallback, instruction: item.instruction,
    metrics: metrics.filter(metric => metric.ruleIds?.some(id => item.sourceRuleIds.includes(id))).map(metric => metric.name),
  })
  return [...value.logicCards.map(card('L', 'calculation')), ...value.styleCards.map(card('S', 'display')),
    ...metrics.map((metric, index): ChainRule => ({ ruleRef: 'M' + (index + 1), title: metric.name, kind: 'metric', instruction: metric.instruction, metrics: [metric.name] }))]
}

const metricBasis = { rule: ['primary', '按规则计算'], field: ['success', '由字段统计'], missing: ['warning', '口径待补充'] } as const

/**
 * 指标需求：设计思路要求的指标及其口径来源。按规则计算和由字段统计的会进入算子链路；
 * 口径待补充的不计算，说明缺什么，由作者在规则草稿中补充后重新润色。
 */
function MetricDemands({ items, names, labels }: { items: MetricDemand[]; names: Map<string, string>; labels: Map<string, string> }) {
  const titleId = useId()
  return <div className="hub-products"><section className="rule-product-panel" aria-labelledby={titleId}>
    <h3><span id={titleId}>指标需求</span><span className="rule-product-count">{items.length}</span><HelpTip label="指标需求说明" text={'设计思路决定要哪些指标，规则决定怎么算。\n· 按规则计算：规则已规定口径，沿用规则。\n· 由字段统计：规则没有规定，但可由字段直接统计，会进入算子链路。\n· 口径待补充：不会计算，请在规则草稿中写明口径后重新润色。'} /><Badge>设计思路</Badge></h3>
    {items.length ? <ul className="rule-product-items">{items.map(item => {
      const [tone, label] = metricBasis[item.basis]
      return <li key={item.id} className="rule-product-item">
        {!!item.datasetIds?.length && <DatasetChips scope={{ datasetIds: item.datasetIds }} names={names} />}
        <div className="rule-product-text"><p>{item.name}：{item.instruction}</p>
          {item.basis === 'missing' ? <small>{item.note}</small>
            : item.basis === 'rule' && <small>依据 {(item.ruleIds ?? []).map(id => labels.get(id) ?? id).join('、')}</small>}</div>
        <Badge tone={tone}>{label}</Badge>
      </li>
    })}</ul> : <p className="muted">设计思路没有点名具体指标，结论直接依据规则加工的结果撰写。</p>}
  </section></div>
}

const mentionStatus = { mapped: ['success', '自动对应'], confirmed: ['success', '已确认'], unclear: ['warning', '待确认'] } as const

/**
 * 数据集写法：设计思路与草稿中同实际名称不一致的写法，以及它对应的数据集。
 * 无法确定的由作者勾选确认；自动对应有误时也可以在这里修改。确认结果随草稿保存，重新润色后保留。
 */
function DatasetMentions({ items, names, labels, onConfirm }: {
  items: DatasetMention[]; names: Map<string, string>; labels: Map<string, string>
  onConfirm?: (index: number, datasetIds: string[]) => void
}) {
  const titleId = useId()
  const [editing, setEditing] = useState<{ text: string; ids: string[] }>()
  const waiting = items.filter(item => item.status === 'unclear').length
  // 只列出仍关联的数据集；数据集被移除后，对应关系随之减少。
  const linked = (item: DatasetMention) => (item.datasetIds ?? []).filter(id => names.has(id))
  const describe = (ids: string[]) => ids.length > 1 && ids.length === names.size ? `全部 ${ids.length} 个数据集` : ids.map(id => names.get(id)).join('、')
  return <div className="hub-products"><section className="rule-product-panel" aria-labelledby={titleId}>
    <h3><span id={titleId}>数据集写法</span><span className="rule-product-count">{items.length}</span>
      <HelpTip label="数据集写法说明" text={'设计思路或草稿中的数据集名称、数量与实际关联的数据集不一致时，在这里列出对应关系，编排时据此取数。\n· 自动对应：已按名称与字段确定，有误时可修改。\n· 待确认：无法确定指哪些数据集，确认前编排不会采用。\n· 确认后编排即按此取数，规则文字在重新润色后同步；原文改用实际名称后不再列出。'} />
      {waiting > 0 && <Badge tone="warning">{waiting} 项待确认</Badge>}</h3>
    <ul className="rule-product-items">{items.map((item, index) => {
      const ids = linked(item)
      const [tone, label] = mentionStatus[item.status]
      const open = editing?.text === item.text
      const origin = [item.inDesign ? '设计思路' : '', ...(item.ruleIds ?? []).map(id => labels.get(id) ?? '')].filter(Boolean).join('、')
      return <li key={item.text} className="rule-product-item dataset-mention">
        <div className="rule-product-text">
          <p>「{item.text}」{item.status === 'unclear' ? ids.length ? `可能指：${describe(ids)}` : '没有找到对应的数据集' : `指：${ids.length ? describe(ids) : '原数据集已移除，请重新选择'}`}</p>
          {item.status === 'unclear' && item.note && <small>{item.note}</small>}
          {origin && <small>{item.status === 'unclear' && item.note ? ' · ' : ''}出自{origin}</small>}
        </div>
        <div className="dataset-mention-state">
          {onConfirm && !open && <Button className="compact-button" aria-label={`${item.status === 'unclear' ? '选择' : '修改'}「${item.text}」对应的数据集`}
            onClick={() => setEditing({ text: item.text, ids })}>{item.status === 'unclear' ? '选择数据集' : '修改'}</Button>}
          <Badge tone={tone}>{label}</Badge>
        </div>
        {open && editing && <fieldset className="dataset-mention-choices">
          <legend>「{item.text}」对应的数据集</legend>
          <div className="choice-grid">{[...names].map(([id, name]) => <label className="check" key={id}>
            <input type="checkbox" checked={editing.ids.includes(id)}
              onChange={event => setEditing({ text: item.text, ids: event.target.checked ? [...editing.ids, id] : editing.ids.filter(other => other !== id) })} />
            <span>{name}</span></label>)}</div>
          <div className="actions">
            <Button className="compact-button" onClick={() => setEditing(undefined)}>取消</Button>
            <Button className="compact-button" disabled={!editing.ids.length} onClick={() => {
              // 按数据集顺序保存，勾选先后不影响结果。
              onConfirm?.(index, [...names.keys()].filter(id => editing.ids.includes(id)))
              setEditing(undefined)
            }}>确认对应</Button>
          </div>
        </fieldset>}
      </li>
    })}</ul>
  </section></div>
}

/** 规则草稿的写法说明（排序、分组与公式），收在「规则草稿」标题旁的问号提示中，每条一行。 */
const draftWritingHelp = [
  '规则决定指标怎样算：筛选、统计口径、计算、排序与取舍。需要哪些指标、结论怎样写，请写在「基本信息」的设计思路中。',
  '排序、分组与公式写法：',
  '· 直接写想看的指标，例如「按品类统计成交额和购买人数」。效果预览会根据可用数据确定字段和统计口径。',
  '· 多字段排序可写「按金额降序，再按区域升序，只取前 10 条」；自定义顺序可写「按状态自定义顺序 [高、中、低] 排序」。',
  '· 「按区域、种类分组，统计金额合计与平均值，含各级小计和总计」会输出明细和汇总；仅需总计可写「统计全表的金额合计」。',
  '· 可写「按品类分组，统计客户去重计数、金额中位数、单价按销量加权平均」。跨源合计时，在分组规则前加「跨数据集」，并选择参与的数据集。',
  '· 命名公式可写「销售额 = 单价 * 数量」。按组计算占比用 SHARE(销售额, 区域)，移动平均用 MOVING_AVG(销售额, 3, 日期, 区域)。',
  '· 分组后可写「只保留金额合计超过 10 万的组」或「按金额平均值降序，只取前 5 组」。',
].join('\n')

/** 分析单元效果预览的内容：结论、经算子链路处理后的数据、图形卡片。 */
export type UnitPreviewView = 'conclusion' | 'data' | 'chart'

/** 效果预览的说明，收在标题旁的问号提示中，每条一行。 */
export const previewHelp = [
  '· 预览基于分析单元最新保存草稿的全量数据，无需先发布。',
  '· 打开页面时显示上次生成的预览。标题旁出现「待更新」时，表示规则在那之后有变更，点击「重新编排」更新。',
  '· 「重新编排」按计算、过滤、展示三类规则与设计思路要求的指标重新生成算子链路，加工数据并生成结论与数据；样式渲染规则用于结论的标色。',
  '· 「图形卡片」由加工后的数据自动生成：已分组的结果按分组绘制，两个维度的结果分组对比，逐条明细先汇总；数据相同的卡片合并。',
  '· 卡片类型按数据选择：三期以上的时间用折线图，数值与比率并存用组合图，构成用饼图，变动分解用瀑布图，其余用柱状图或条形图；也可在设计思路中指定，修改后重新编排生效。',
].join('\n')

const qualificationLabels: Record<string, { text: string; tone: string }> = {
  qualified: { text: '合格', tone: 'met' },
  weak: { text: '覆盖不足', tone: 'warning' },
  disputed: { text: '理解分歧', tone: 'critical' },
  invalid: { text: '自相矛盾', tone: 'critical' },
  unavailable: { text: '未独立复核', tone: 'warning' },
}

/**
 * Lists how each rule's statement assertions were admitted: the branch logic
 * read independently from the rule text and compared on sampled data, groups
 * that leave cases undecided, and wrong-branch wordings the checks would miss.
 */
function StatementQualifications({ items }: { items?: StatementQualification[] }) {
  if (!items?.length) return null
  const qualified = items.filter(item => item.status === 'qualified').length
  return <details className="rule-flow-disclosure rule-check" data-tone={qualified === items.length ? 'success' : 'warning'}>
    <summary>文案核对项的独立复核<span className="disclosure-count">{qualified}/{items.length} 合格</span>
      <small>{qualified === items.length ? '全部合格，不需要处理' : '未合格的核对力度较低；按上方建议写清规则后重新润色'}</small></summary>
    <div className="rule-disclosure-content">
      <p className="muted">独立阅读者仅依据规则原文梳理分支判定逻辑，平台在围绕各阈值抽样生成的数据上与文案核对项逐行比较，检查分组是否覆盖全部情况、写错分支能否被发现；有问题时自动修订，修订版问题更少且保留全部对象时才采用。</p>
      <ol className="rule-assertion-list">{items.map((item, i) => {
        const label = qualificationLabels[item.status] ?? { text: item.status, tone: 'info' }
        return <li key={i}>
          <strong>{item.card} · {item.cardTitle}</strong>
          {' '}<span className={`badge verify-${label.tone}`}>{label.text}</span>
          <small className="muted"> 抽样 {item.sampleRows} 行 · {item.branches} 个分支 · 识别错分支 {item.killed}/{item.mutants}{item.rounds ? ` · 修订 ${item.rounds} 次${item.revised ? '（已采用）' : '（未采用）'}` : ''}</small>
          {(!!item.gaps?.length || !!item.survivors?.length || !!item.disagreements?.length || item.note) && <ul className="rule-flow-notes">
            {item.disagreements?.map((s, j) => <li key={`d${j}`}>{s}</li>)}
            {item.gaps?.map((s, j) => <li key={`g${j}`}>{s}</li>)}
            {item.survivors?.map((s, j) => <li key={`s${j}`}>未识别：{s}</li>)}
            {item.note && <li>{item.note}</li>}
          </ul>}
        </li>
      })}</ol>
    </div>
  </details>
}

/**
 * Lists how each rule's assertions were admitted: written from the rule text
 * alone, tested on generated boundary rows against deliberately broken
 * implementations (mutants), and compared with the polisher's reading.
 */
function AssertionQualifications({ items, datasetNames }: { items?: AssertionQualification[]; datasetNames: Map<string, string> }) {
  if (!items?.length) return null
  const qualified = items.filter(item => item.status === 'qualified').length
  return <details className="rule-flow-disclosure rule-check" data-tone={qualified === items.length ? 'success' : 'warning'}>
    <summary>核对项的独立复核<span className="disclosure-count">{qualified}/{items.length} 合格</span>
      <small>{qualified === items.length ? '全部合格，不需要处理' : '未合格的核对力度较低；按上方建议写清规则后重新润色'}</small></summary>
    <div className="rule-disclosure-content">
      <p className="muted">核对项由独立编写者仅依据规则原文重写，并用自动生成的边界数据检验：既要放行正确的计算，也要能发现故意写错的计算；与润色时的理解不一致或识别不全时自动退回重写。</p>
      <ol className="rule-assertion-list">{items.map((item, i) => {
        const label = qualificationLabels[item.status] ?? { text: item.status, tone: 'info' }
        return <li key={i}>
          <strong>{item.card} · {item.cardTitle}</strong>{datasetNames.size > 1 ? `（${datasetNames.get(item.datasetId) ?? item.datasetId}）` : ''}
          {' '}<span className={`badge verify-${label.tone}`}>{label.text}</span>
          <small className="muted"> 边界数据 {item.boundaryRows} 行 · 发现错误计算 {item.killed}/{item.mutants}{item.rounds > 1 ? ` · 重写 ${item.rounds - 1} 次` : ''}{item.source === 'polisher' ? ' · 沿用润色时的核对项' : ''}</small>
          {(!!item.survivors?.length || !!item.disagreements?.length || item.note) && <ul className="rule-flow-notes">
            {item.survivors?.map((s, j) => <li key={`s${j}`}>未识别：{s}</li>)}
            {item.disagreements?.map((s, j) => <li key={`d${j}`}>{s}</li>)}
            {item.note && <li>{item.note}</li>}
          </ul>}
        </li>
      })}</ol>
    </div>
  </details>
}
/** 润色进行中已整理好的部分：四类规则、已完成数据集的步骤与进度。 */
type PartialPolish = Pick<Optimization, 'logicCards' | 'styleCards' | 'metrics' | 'flows' | 'flowSkips'> & { progress: FlowProgress }
type OptimizationResponse = Optimization | { fallback: { mode: 'original-drafts' } }
type OptimizationState = PolishScope & { pages: PiActivity[] } &
  ({ status: 'running' | 'complete' | 'fallback'; partial?: PartialPolish } | { status: 'error'; error: unknown })
// The rules a stored polish was generated from. A polish answer that no longer
// matches the form means the rules changed after it was produced.
const polishedRules = new WeakMap<object, { revision: number; rules: string }>()
// The save button stores the draft through the flow. The request receives the
// config to persist: a polish answer that no longer matches its rules is
// dropped, because the server would discard a stale one anyway. Saving never
// starts polishing; the polish card's button does.
export type RuleSave = (request: (config: JsonObject) => Promise<JsonObject>, signal: AbortSignal) => Promise<void>

export function ruleDrafts(config: JsonObject) {
  return { logic: arrayValue<JsonObject>(config.agentLogicRules), style: arrayValue<JsonObject>(config.agentStyleRules) }
}

function unsignedDraftKey(config: JsonObject) {
  // Clearing a rejected optimization does not change the rules or unit binding.
  return JSON.stringify(ruleDraftValues(config, false))
}

// A polish answer belongs to the stored revision and the rules it was generated
// from, so a later edit is recognised as an answer that still has to be polished.
type PolishScope = { revision: number; rules: string }

/** 草稿的业务签名：只看启用的规则编号与指令文本，忽略服务端重新序列化带来的字段顺序差异。 */
function polishSignature(logic?: JsonObject[], style?: JsonObject[]) {
  const sign = (group?: JsonObject[]) => (group ?? []).filter(rule => rule.enabled === true)
    .map(rule => [textValue(rule.ruleId), textValue(rule.instruction).trim()])
  return JSON.stringify([sign(logic), sign(style)])
}

function polishScope(revision: number, rules: string): PolishScope {
  return { revision, rules }
}

/**
 * 修改建议：用户对已生成润色规则的意见，不直接改动规则。点击「重新润色」时，平台把已生成的规则、
 * 这份建议与原始草稿一起交给润色技能，在原有规则上增强；润色完成后建议随新结果清空。
 */
function RuleSuggestion({ value, readOnly, onChange }: { value: string; readOnly?: boolean; onChange: (value: string) => void }) {
  const titleId = useId()
  if (readOnly && !value.trim()) return null
  return <section className="rule-suggestion spaced" aria-labelledby={titleId}>
    <h3><span id={titleId}>修改建议</span><HelpTip label="修改建议说明" text={'写下对上方润色规则的修改意见，例如「生成代次阈值改为 8」「过滤规则再排除 export」「渲染规则中其余记录改为灰色」。\n点击「重新润色」后，润色技能会结合已生成的规则、本建议与原始草稿增强规则；润色完成后建议自动清空。'} /></h3>
    {readOnly ? <p className="rule-suggestion-text">{value}</p>
      : <textarea className="rule-suggestion-input" aria-labelledby={titleId} rows={3} maxLength={4000} value={value}
        placeholder="例如：生成代次阈值改为 8；其余记录改为灰色。写好后点击「重新润色」。"
        onChange={event => onChange(event.target.value)} />}
  </section>
}

/**
 * Lists the checks the polisher derived from each logic rule (L1, L2…). The
 * platform runs them on the processed data at preview time; rules without
 * checks get agent-declared ones, which count as a lower verification level.
 */
function RuleAssertions({ cards, datasetNames, onToggle }: {
  cards: RuleCard[]; datasetNames: Map<string, string>; onToggle?: (cardIndex: number, assertionIndex: number) => void
}) {
  if (!cards.length) return null
  const total = cards.reduce((sum, card) => sum + (card.assertions?.length ?? 0), 0)
  const enabledCount = cards.reduce((sum, card) => sum + (card.assertions?.filter(item => !item.disabled).length ?? 0), 0)
  const missing = cards.filter(card => !card.assertions?.length).length
  return <details className="rule-flow-disclosure rule-check">
    <summary>自动核对项<span className="disclosure-count">{enabledCount === total ? total : `启用 ${enabledCount}/${total}`}</span>
      <small>编排时由平台自动检查，不需要修改</small></summary>
    <div className="rule-disclosure-content">
      <p className="muted">效果预览时，平台按已启用的核对项独立检查计算结果是否符合规则；某一项与业务意图不符时，可取消勾选停用。
        {missing > 0 && ` ${missing} 条规则没有核对项，分析时由智能体自行补充（核对力度较低），重新润色可生成。`}</p>
      <ol className="rule-assertion-list">{cards.map((card, index) => <li key={index}>
        <strong>L{index + 1} · {card.title}</strong>
        {card.assertions?.length
          ? <ul className="rule-flow-notes">{card.assertions.map((item, i) => <li key={i} style={item.disabled ? { opacity: 0.65 } : undefined}>
            {onToggle ? <label className="check" style={{ display: 'inline-flex', verticalAlign: 'middle', marginInlineEnd: 6 }}>
              <input type="checkbox" checked={!item.disabled} aria-label={`启用核对项 ${item.description}`} onChange={() => onToggle(index, i)} />
            </label> : null}
            <span style={item.disabled ? { textDecoration: 'line-through' } : undefined}>
              {item.description}{item.datasetId && datasetNames.size > 1 ? `（${datasetNames.get(item.datasetId) ?? item.datasetId}）` : ''}
            </span>
            {item.disabled && <> {' '}<Badge>已停用</Badge></>}
          </li>)}</ul>
          : <p className="muted">没有核对项</p>}
      </li>)}</ol>
    </div>
  </details>
}

const statementKindLabels: Record<string, string> = { statement: '表述', order: '顺序', presence: '对象' }

/**
 * Lists the statement checks of each logic card: what the conclusion must
 * say per object (branch wording, figures, red, order, presence), plus the
 * values the agent must work out from the data for them.
 */
function RuleStatements({ cards, context, datasetNames, onToggle }: {
  cards: RuleCard[]; context?: Optimization['statementContext']; datasetNames: Map<string, string>
  onToggle?: (cardIndex: number, statementIndex: number) => void
}) {
  const total = cards.reduce((sum, card) => sum + (card.statements?.length ?? 0), 0)
  const enabledCount = cards.reduce((sum, card) => sum + (card.statements?.filter(item => !item.disabled).length ?? 0), 0)
  if (!total) return null
  return <details className="rule-flow-disclosure rule-check">
    <summary>结论文案核对项<span className="disclosure-count">{enabledCount === total ? total : `启用 ${enabledCount}/${total}`}</span>
      <small>编排时由平台自动检查，不需要修改</small></summary>
    <div className="rule-disclosure-content">
      <p className="muted">效果预览提交结论时，平台按数据为每个对象判定应命中的规则分支，并核对结论中该对象的文案、数值、正负号、红色标注、顺序与对象范围；如某条断言过于严苛，可取消勾选停用。</p>
      {!!context?.length && <p className="muted">由智能体从数据中判断并提供：{context.map(item => `${item.name}（${item.description}）`).join('；')}</p>}
      <ol className="rule-assertion-list">{cards.map((card, index) => !!card.statements?.length && <li key={index}>
        <strong>L{index + 1} · {card.title}</strong>
        <ul className="rule-flow-notes">{card.statements.map((item, i) => <li key={i} style={item.disabled ? { opacity: 0.65 } : undefined}>
          {onToggle ? <label className="check" style={{ display: 'inline-flex', verticalAlign: 'middle', marginInlineEnd: 6 }}>
            <input type="checkbox" checked={!item.disabled} aria-label={`启用文案核对项 ${item.description}`} onChange={() => onToggle(index, i)} />
          </label> : null}
          <Badge tone="primary">{statementKindLabels[item.kind] ?? item.kind}</Badge>{' '}
          <span style={item.disabled ? { textDecoration: 'line-through' } : undefined}>
            {item.description}
            {item.objects?.length ? `（${item.objects.map(o => o.name).join('、')}）` : ''}
            {item.group ? ` · 互斥组「${item.group}」优先级 ${item.priority ?? 0}` : ''}
            {item.datasetId && datasetNames.size > 1 ? ` · ${datasetNames.get(item.datasetId) ?? item.datasetId}` : ''}
          </span>
          {item.disabled && <> {' '}<Badge>已停用</Badge></>}
        </li>)}</ul>
      </li>)}</ol>
    </div>
  </details>
}

function copyRuleDrafts(source: JsonObject, target: JsonObject) {
  const sourceDatasets = sceneDatasets(source)
  const targetDatasets = sceneDatasets(target)
  function mappedId(id: string) {
    const from = sourceDatasets.find(dataset => dataset.datasetId === id)
    if (!from) throw new Error('源规则引用了已移除的数据集，请先核对作用范围。')
    const compatible = targetDatasets.filter(dataset => dataset.sourceId === from.sourceId && dataset.tableId === from.tableId)
    const match: SceneDataset | undefined = compatible.find(dataset => dataset.datasetId === id) ??
      (compatible.length === 1 ? compatible[0] : undefined)
    if (!match) throw new Error('当前单元无法唯一匹配源规则的数据集，请检查作用范围。')
    return match.datasetId
  }
  function copy(group: JsonObject[], prefix: string) {
    return withListPriority(rulesInPriorityOrder(group).map(rule => {
      const scope = rule as RuleDatasetScope
      const included = boundDatasetIds(scope).map(mappedId)
      const excluded = (scope.excludedDatasetIds ?? []).map(mappedId)
      return {
        ...rule, ruleId: prefix + crypto.randomUUID().slice(0, 12), datasetId: undefined,
        datasetIds: included.length ? included : undefined, excludedDatasetIds: excluded.length ? excluded : undefined,
      }
    }))
  }
  const drafts = ruleDrafts(source)
  return { agentLogicRules: copy(drafts.logic, 'logic_'), agentStyleRules: copy(drafts.style, 'style_') }
}

function RuleDraftReuse({ base, path, config, change, empty }: {
  base: string; path: string; config: JsonObject; change: Dispatch<SetStateAction<JsonObject>>; empty: boolean
}) {
  const dialog = useRef<HTMLDialogElement>(null)
  const title = useId()
  const [open, setOpen] = useState(false)
  const [source, setSource] = useState('')
  const [error, setError] = useState<unknown>()
  const versions = useLoad(signal => open ? published(base, 'scenes', signal) : Promise.resolve([]),
    open ? base + '/rule-reuse/' + path : '')
  const options = versions.data?.filter(version => {
    if (version.status !== 'current' || path.endsWith('/' + encodeURIComponent(version.code)) || !version.config) return false
    const { logic, style } = ruleDrafts(version.config)
    return logic.length + style.length > 0
  }) ?? []
  const selected = options.find(item => item.code === source)
  return <>
    {empty && <Button aria-haspopup="dialog" onClick={() => { setSource(''); setError(undefined); setOpen(true); dialog.current?.showModal() }}>复用已发布规则</Button>}
    <dialog className="dialog" aria-labelledby={title} ref={dialog} onClose={() => setOpen(false)}>
      <DialogHeading id={title}>复用已发布规则</DialogHeading>
      {versions.loading && <Loading label="正在读取已发布规则" />}
      <ErrorNotice error={error ?? versions.error} />
      {options.length > 0 && <Select label="来源规则配置" value={source} onChange={event => { setSource(event.target.value); setError(undefined) }}>
        <option value="">请选择来源</option>
        {options.map(option => <option key={option.code} value={option.code}>{textValue(option.config?.name)} · v{option.version}</option>)}
      </Select>}
      {!versions.loading && !versions.error && options.length === 0 && <Empty>暂无可复用的已发布规则。</Empty>}
      <div className="dialog-actions">
        <Button onClick={() => dialog.current?.close()}>取消</Button>
        <Button primary disabled={!selected?.config} onClick={() => {
          if (!selected?.config) return
          try {
            const copied = copyRuleDrafts(selected.config, config)
            change(current => ({ ...current, ...copied, ruleOptimization: undefined }))
            dialog.current?.close()
          } catch (problem) {
            setError(problem)
          }
        }}>导入规则草稿</Button>
      </div>
    </dialog>
  </>
}

function collectUnitPreviewDeclarations(config: JsonObject, catalogAssets?: ParameterAsset[]): JsonObject[] {
  const datasets = sceneDatasets(config)
  const selections = [...unitParameterBindings(config)]
  const boundIds = new Set(selections.map(item => item.parameterId))
  for (const ds of datasets) {
    for (const id of datasetAPIParameterIds(ds)) {
      if (!boundIds.has(id)) {
        boundIds.add(id)
        selections.push({ parameterId: id, bindings: [] })
      }
    }
  }
  const unified = selections.flatMap(item => {
    const asset = catalogAssets?.find(parameter => parameter.parameterId === item.parameterId)
    if (!asset) return []
    const declaration = parameterDeclaration(asset, undefined, item.bindings)
    const fieldDefault = (item.bindings ?? []).find(binding => binding.default != null)?.default
    const apiDefault = datasets.flatMap(ds => ds.apiInputParams ?? [])
      .find(param => param.defaults && Object.hasOwn(param.defaults, item.parameterId))?.defaults?.[item.parameterId]
    const datasetDefault = fieldDefault ?? apiDefault
    if (datasetDefault != null) {
      Object.assign(declaration, parameterAssetDefault(
        { ...asset, default: datasetDefault },
        declaration.shape as ParameterAsset['shape'],
        textValue(declaration.inputFormat) || undefined,
      ))
    }
    return [declaration]
  })
  const legacy = arrayValue<JsonObject>(config.parameterBindings)
  return [
    ...legacy.map(parameter => {
      const shared = unified.find(item => item.name === parameter.name)
      const asset = catalogAssets?.find(item => item.parameterId === shared?.parameterId)
      return shared ? {
        ...parameter,
        label: parameter.label || shared.label,
        description: parameter.description || shared.description,
        ...parameterAssetDefault(asset, undefined, textValue(parameter.inputFormat)),
      } : parameter
    }),
    ...unified.filter(item => !legacy.some(parameter => parameter.name === item.name)),
  ].filter(item => textValue(item.name))
}

export function RuleConfigurationFlow({ base, config, change, readOnly, savedConfig, path, csrf, draftRevision, canPreview, previewUnavailable, tables, assets, openTab, actions, saveBridge, persistPolish, canPolish, saveForPolish, autoPolish, sharedPreview, previewTarget, previewActionsTarget, previewView = 'conclusion', onPreviewStale, onChainPublished, openPreview, loadFieldValues }: Omit<SceneEditProps, 'change'> & {
  base: string
  change: Dispatch<SetStateAction<JsonObject>>
  savedConfig?: JsonObject
  path: string
  csrf: string
  draftRevision: number
  saveBridge?: MutableRefObject<RuleSave | undefined>
  canPreview: boolean
  previewUnavailable?: string
  tables?: SourceTable[]
  assets?: ReturnType<typeof useLoad<ParameterAsset[]>>
  /** 前往其他页签；没有编辑权限时不提供。 */
  openTab?: (tab: AdviceTab) => void
  actions?: ReactNode
  persistPolish?: (config: JsonObject) => Promise<Resource>
  /** 可以润色（不要求已保存）：有编辑权限且已选择分析单元。 */
  canPolish?: boolean
  /** 润色前保存当前表单；新建时会跳转到正式地址，返回 undefined，由 autoPolish 在跳转后继续。 */
  saveForPolish?: (config: JsonObject) => Promise<Resource | undefined>
  /** 跳转后自动继续一次润色。 */
  autoPolish?: boolean
  /** 规则结论预览改由外层共用的效果预览面板展示，不在规则配置页内另起一张卡片。 */
  sharedPreview?: boolean
  /** 共用面板中预留的挂载点；尚未挂载时暂不渲染预览内容。 */
  previewTarget?: HTMLElement | null
  /** 共用面板标题栏中放置「重新编排」按钮的挂载点。 */
  previewActionsTarget?: HTMLElement | null
  /** 共用面板当前展示的内容：结论、加工后的数据或图形卡片。 */
  previewView?: UnitPreviewView
  /** 当前展示的预览是否早于最新规则；共用面板据此在标题旁提示。 */
  onPreviewStale?: (stale: boolean) => void
  /** 编排完成并自动补发链路后通知外层刷新版本与链路状态。 */
  onChainPublished?: (chain: { version: number; unitVersion: number }) => void
  /** 切换到效果预览视图。 */
  openPreview?: () => void
  /** 读取结果表某个字段的实际取值，供规则的比较值点选。 */
  loadFieldValues?: (tableId: string, fieldId: string, signal: AbortSignal) => Promise<unknown[]>
}) {
  const [optimizationResult, setOptimizationResult] = useState<OptimizationState>()
  const activePolish = useRef<AbortController | undefined>(undefined)
  const [previewOpen, setPreviewOpen] = useState(false)
  const [previewHistory, setPreviewHistory] = useState<{ data: UnitConclusionResponse; generatedAt?: string; meta?: PreviewHistoryMeta }>()
  const [previewHistoryLoading, setPreviewHistoryLoading] = useState(false)
  const [previewRunning, setPreviewRunning] = useState(false)
  const [previewRun, setPreviewRun] = useState<RulePreviewRunRequest>()
  const [previewParamValues, setPreviewParamValues] = useState<Record<string, string>>({})
  const nextPreviewRunId = useRef(1)
  const previewId = useId()
  const drafts = ruleDrafts(config)
  const draftKey = JSON.stringify(drafts)

  // Load persisted historical preview once per rule configuration so reopening
  // shows the previous result immediately without generating a new one.
  useEffect(() => {
    setPreviewRun(undefined)
    setPreviewRunning(false)
    if (!canPreview) {
      setPreviewHistory(undefined)
      setPreviewHistoryLoading(false)
      return
    }
    const controller = new AbortController()
    setPreviewHistoryLoading(true)
    // 在读取前收起。读取期间可能已点击编排，返回「没有历史」时不能再收起，否则会藏住进度与结果。
    setPreviewOpen(false)
    // 打开页面时接回仍在进行或尚未取回结果的编排。
    setPreviewRun({ id: nextPreviewRunId.current++, input: '', refresh: false, attach: true })
    admin<PreviewHistoryResponse<UnitConclusionResponse>>(path + '/rule-conclusion-preview', { signal: controller.signal })
      .then(response => {
        if (controller.signal.aborted) return
        if (response.exists && response.result) {
          setPreviewHistory({ data: response.result, generatedAt: response.generatedAt, meta: response.meta })
          setPreviewOpen(true)
        } else {
          setPreviewHistory(undefined)
        }
      })
      .catch(() => {
        if (!controller.signal.aborted) setPreviewHistory(undefined)
      })
      .finally(() => {
        if (!controller.signal.aborted) setPreviewHistoryLoading(false)
      })
    return () => controller.abort()
  }, [path, canPreview])
  const savedDraftKey = savedConfig && JSON.stringify(ruleDrafts(savedConfig))
  // 点选式配置：规则逐项点选，由平台映射为算子链路，不润色。仍有旧版自然语言草稿、且尚未改用点选式的单元沿用原流程。
  const structured = isStructured(config) || drafts.logic.length + drafts.style.length === 0 && !config.ruleOptimization
  const pickedRules = structuredRules(config)
  const pickedKey = JSON.stringify([config.ruleMode, pickedRules])
  const { mapping, error: mappingError, loading: mappingLoading } = useRuleMapping(base, csrf, config, structured && pickedRules.length > 0)
  // 映射结果属于当前这份规则时才用来判断能否编排，避免沿用改动之前的结果。
  const mappedRules = mapping && !mappingLoading ? mapping.rules.filter(item => item.ref).length : 0
  const draftsEdited = structured ? savedConfig !== undefined && JSON.stringify([savedConfig.ruleMode, structuredRules(savedConfig)]) !== pickedKey
    : savedDraftKey !== undefined && savedDraftKey !== draftKey
  const active = structured ? pickedRules.filter(rule => rule.enabled) as unknown as JsonObject[] : [...drafts.logic, ...drafts.style].filter(rule => rule.enabled === true)
  // 设计思路决定要哪些指标：没有规则时，也可以只凭设计思路润色与编排。
  const designText = textValue(config.analysisMarkdown).trim()
  const complete = structured ? mappedRules > 0 && !mapping?.issues.length
    : (active.length > 0 || !!designText) && active.every(rule => textValue(rule.instruction).trim())
  // A stored polish only describes the rules it was generated from. Once the form
  // changes, the old answer is stale and the rules wait for the next save.
  const settledScope = (() => {
    const polished = config.ruleOptimization
    if (!polished || typeof polished !== 'object') return
    const origin = polishedRules.get(polished)
    if (origin?.revision === draftRevision) return origin
    // A reopened editor receives its stored cards and drafts together. Keep that
    // association so a valid saved result can be previewed immediately.
    if (savedConfig?.ruleOptimization === polished && savedDraftKey !== undefined) return polishScope(draftRevision, savedDraftKey)
  })()
  // 润色一经生成即持续生效，直到再次润色：草稿改过后仍展示并执行这份润色，只提示可重新润色。
  // 记录了来源草稿的结果由服务端按来源草稿校验；没有来源草稿的旧结果仍按原规则在草稿变化后失效。
  const storedPolish = config.ruleOptimization as Optimization | undefined
  const hasSource = !!storedPolish?.sourceLogicRules || !!storedPolish?.sourceStyleRules || !!storedPolish?.sourceDesign
  // 有来源草稿时直接与之比较（保存后仍能判断）；旧结果沿用原来的会话内比较。
  const draftsChangedSincePolish = !!storedPolish && (hasSource
    ? polishSignature(storedPolish.sourceLogicRules, storedPolish.sourceStyleRules) !== polishSignature(arrayValue<JsonObject>(config.agentLogicRules), arrayValue<JsonObject>(config.agentStyleRules))
    : settledScope?.rules !== draftKey)
  const stalePolish = draftsChangedSincePolish && !hasSource
  const optimization = (stalePolish ? undefined : storedPolish) as Optimization | undefined
  const steps = optimization ? [...optimization.logicCards, ...optimization.styleCards] : []
  const datasets = sceneDatasets(config, tables)
  const datasetNames = sceneDatasetNames(datasets, tables)
  const missingScope = !structured && [...drafts.logic, ...drafts.style].some(rule => {
    const scope = rule as RuleDatasetScope
    return [...boundDatasetIds(scope), ...scope.excludedDatasetIds ?? []].some(id => !datasetNames.has(id))
  })
  const draftLabels = new Map([
    ...rulesInPriorityOrder(drafts.logic).map((rule, i) => [textValue(rule.ruleId), '逻辑草稿 ' + (i + 1)] as const),
    ...rulesInPriorityOrder(drafts.style).map((rule, i) => [textValue(rule.ruleId), '样式草稿 ' + (i + 1)] as const),
  ])
  // 润色之后改过设计思路，指标需求就要重新整理。
  const designChanged = !!optimization && designText !== (optimization.sourceDesign ?? '').trim()
  const activeConflicts = optimization?.conflicts.filter(item => !item.ignored) ?? []
  const conflicted = activeConflicts.length > 0
  const allConflictsIgnored = Boolean(optimization?.conflicts.length) && !conflicted
  // 润色进行中始终显示进度。结束后只要规则草稿没有再改就保留结果说明：期间自动保存会增加修订号，
  // 不能因此把失败原因藏起来，让页面看起来像没有润色过。
  const settled = canPreview && optimizationResult && (optimizationResult.status === 'running' ||
    optimizationResult.rules === draftKey) ? optimizationResult : undefined
  const polishing = settled?.status === 'running'
  // 成功后短暂显示完成状态，再由四类规则接替。
  const polishFinished = useFinished(polishing, settled?.status === 'complete' && settled.pages.length > 0)
  const usingDrafts = !optimization && settled?.status === 'fallback'
  // 点“生成润色”时未保存的草稿会先自动保存，再按保存后的修订润色，不需要另点保存。
  const needsSave = draftRevision === 0 || draftsEdited || !canPreview || designText !== textValue(savedConfig?.analysisMarkdown).trim()
  const polishable = (canPreview || !!canPolish && !!saveForPolish) && !readOnly && complete && !missingScope
  // A polish result, when there is one, is what the preview runs. Without one
  // the stored drafts are previewed as written. A running polish is awaited.
  // 没有规则的单元须先润色整理出指标需求，否则没有可编排的内容。
  const needsPolish = !structured && !active.length && !optimization
  const storedDrafts = canPreview && complete && !needsPolish && !missingScope && !draftsEdited && draftRevision > 0
  const previewDeclarations = useMemo(() => collectUnitPreviewDeclarations(config, assets?.data), [config, assets?.data])
  const parsedPreviewParams = useMemo(() => makeParams(previewDeclarations, previewParamValues, arrayValue<JsonObject>(config.parameterConstraints)), [previewDeclarations, previewParamValues, config.parameterConstraints])
  const extraPreviewFields = {
    ...(parsedPreviewParams.params && Object.keys(parsedPreviewParams.params).length > 0 ? { params: parsedPreviewParams.params } : {}),
  }
  const previewInput = !storedDrafts || polishing || Boolean(parsedPreviewParams.error) ? undefined
    // 点选式规则以保存的配置为准，服务端按规则映射链路，请求中不带草稿与润色。
    : structured ? JSON.stringify({ draftRevision, drafts: { logic: [], style: [] }, useDrafts: true, ...extraPreviewFields })
    : optimization ? JSON.stringify({ draftRevision, drafts, optimization, ...extraPreviewFields })
    : JSON.stringify({ draftRevision, drafts, useDrafts: true, ...extraPreviewFields })
  const [draftRequest, setDraftRequest] = useState<DraftRequest>()
  const ruleProps = { config, change, readOnly, savedConfig, draft: true, tables, openDataScope: openTab && (() => openTab('scope')), request: draftRequest }
  const draftTexts = new Set([...drafts.logic, ...drafts.style].map(rule => textValue(rule.instruction).trim()))
  const ruleSnapshot = useRef(config)
  ruleSnapshot.current = config
  // 润色可能持续数分钟，期间先保存过草稿，修订号已变；保存润色结果时必须用最新的保存函数，
  // 不能用润色开始时闭包里那份（它带着旧修订号，会报“草稿修订已更新”）。
  const persistPolishRef = useRef(persistPolish)
  persistPolishRef.current = persistPolish

  function updateOptimization(updater: (current: Optimization) => Optimization) {
    if (readOnly || !optimization) return
    const next = updater(optimization)
    if (settledScope) polishedRules.set(next, settledScope)
    change(current => ({ ...current, ruleOptimization: next }))
  }

  // Polish the stored snapshot for this revision when the author asks for it.
  // A late response cannot replace newer edits.
  // attach 只接回进行中或尚未取回结果的润色，不发起新的任务。
  const polish = useCallback(async (revision: number, refresh: boolean, attach = false) => {
    const before = ruleSnapshot.current
    activePolish.current?.abort()
    const controller = activePolish.current = new AbortController()
    const { signal } = controller
    // 重新润色时带上修改建议（可能尚未保存），由润色技能在已生成规则的基础上增强。
    const suggestion = refresh ? (before.ruleOptimization as Optimization | undefined)?.suggestion?.trim() : undefined
    const body = { draftRevision: revision, drafts: ruleDrafts(before), refresh: refresh || undefined, suggestion: suggestion || undefined }
    const sent = polishScope(revision, JSON.stringify(body.drafts))
    // Keep history local to this request. Aborted runs cannot append to a newer
    // revision, and a connection that already delivered progress is not replayed.
    const pages: PiActivity[] = []
    let partial: PartialPolish | undefined
    // 没有得到结果时，以结束那一刻的草稿为准，润色期间改过草稿也能看到原因；之后再改草稿才收起。
    const ended = () => ({ ...sent, rules: JSON.stringify(ruleDrafts(ruleSnapshot.current)) })
    if (!attach) setOptimizationResult({ ...sent, status: 'running', pages: [] })
    try {
      const data = await runAgentTask<OptimizationResponse, PiActivity | { polish: PartialPolish }>(path + '/rule-optimization', { csrf, signal, body: attach ? undefined : body }, event => {
        if (signal.aborted) return
        // 每完成一个数据集收到一次已整理好的规则，先行展示；其余是处理日志。
        if ('polish' in event) partial = event.polish
        else appendPiActivity(pages, event)
        setOptimizationResult({ ...sent, status: 'running', pages: [...pages], partial })
      }, () => { pages.length = 0; partial = undefined })
      if (activePolish.current === controller) activePolish.current = undefined
      if (signal.aborted || !data) return
      if ('fallback' in data) {
        setOptimizationResult({ ...ended(), status: 'fallback', pages })
        return
      }
      setOptimizationResult({ ...sent, status: 'complete', pages })
      polishedRules.set(data, sent)
      const unchanged = unsignedDraftKey(ruleSnapshot.current) === unsignedDraftKey(before)
      // 润色期间改过草稿时结果仍有效：它记录了来源草稿，页面会提示草稿已修改、可重新润色。
      change(current => !current.ruleOptimization || current.ruleOptimization === before.ruleOptimization
        ? { ...current, ruleOptimization: data } : current)
      // Persist the fresh result immediately so reopening the editor keeps it.
      const persistLatest = persistPolishRef.current
      if (unchanged && persistLatest) {
        try {
          const saved = await persistLatest({ ...ruleSnapshot.current, ruleOptimization: data })
          // 服务端保存时会去掉与当前草稿或数据集不符的润色，须说明原因，不能只是悄悄消失。
          if (!saved.config?.ruleOptimization) setOptimizationResult({ ...ended(), status: 'error', pages,
            error: new Error('润色结果与当前的规则或数据集不一致，没有保存。请核对数据范围后重新润色。') })
        } catch {
          // The polish result stays visible; the editor reports the save failure.
        }
      }
    } catch (error) {
      if (!signal.aborted && (!attach || pages.length)) setOptimizationResult({ ...ended(), status: 'error', error, pages })
    } finally {
      if (activePolish.current === controller) activePolish.current = undefined
    }
  }, [path, csrf, change])

  useEffect(() => () => activePolish.current?.abort(), [path])

  // 打开页面时接回仍在进行的润色；刚创建并准备自动润色的单元除外。
  const attachPolish = useEffectEvent(() => { if (!autoPolish && !readOnly && !structured) void polish(draftRevision, false, true) })
  useEffect(() => { if (canPreview) attachPolish() }, [path, canPreview])

  /** “生成润色”：有未保存的改动时先保存，再按保存后的修订润色。 */
  async function startPolish() {
    let revision = draftRevision
    if (needsSave) {
      if (!saveForPolish) return
      const saved = await saveForPolish(ruleSnapshot.current).catch(() => undefined)
      // 新建时已跳转到正式地址，由 autoPolish 在新页面继续；保存失败时页面已展示原因。
      if (!saved?.draftRevision) return
      revision = saved.draftRevision
    }
    await polish(revision, !!optimization)
  }

  /** 按指定修订运行点选式规则：切到效果预览并开始编排。规则以保存的配置为准，请求中不带草稿。 */
  const startRun = useEffectEvent((revision: number) => {
    openPreview?.()
    setPreviewOpen(true)
    setPreviewRun({ id: nextPreviewRunId.current++, refresh: Boolean(previewHistory),
      input: JSON.stringify({ draftRevision: revision, drafts: { logic: [], style: [] }, useDrafts: true, ...extraPreviewFields }) })
  })

  /**
   * 「运行规则」：一步看到结果。有未保存的改动先保存；尚未创建的单元先创建（没有填写名称时按数据集取一个），
   * 创建后页面跳转到正式地址，由 autoPolish 在新页面继续运行。
   */
  async function runRules() {
    let revision = draftRevision
    if (needsSave) {
      if (!saveForPolish) return
      const current = ruleSnapshot.current
      const named = textValue(current.name).trim() ? current
        : { ...current, name: (datasetNames.get(pickedRules.find(rule => rule.enabled)?.datasetId ?? '') ?? '').replace(/^数据集 \d+ · /, '').slice(0, 30) + ' 规则分析' }
      const saved = await saveForPolish({ ...named, ruleMode: 'structured' }).catch(() => undefined)
      if (!saved?.draftRevision) return
      revision = saved.draftRevision
    }
    startRun(revision)
  }

  // 新建后跳转过来的页面：自动继续刚才点下的润色或运行，只执行一次。
  const autoPolished = useRef(false)
  useEffect(() => {
    if (!autoPolish || autoPolished.current || !canPreview || draftRevision === 0) return
    autoPolished.current = true
    if (structured) startRun(draftRevision)
    else void polish(draftRevision, false)
  }, [autoPolish, canPreview, draftRevision, polish, structured])

  // Saving goes through the flow so a polish result that still matches the
  // stored rules is kept with them, and one that no longer does is dropped.
  useEffect(() => {
    if (!saveBridge) return
    saveBridge.current = async request => {
      const current = ruleSnapshot.current
      // 润色持续有效：保存草稿时一并保留，只有无法按来源草稿校验的旧结果在草稿变化后丢弃。
      await request(stalePolish ? { ...current, ruleOptimization: undefined } : current)
    }
    return () => { saveBridge.current = undefined }
  }, [saveBridge, stalePolish])

  // 展示的是历史预览且规则或修订已变化：在标题旁标出「待更新」，不占用正文空间。
  const previewStale = !!previewHistory && !previewRunning &&
    (draftsEdited || stalePolish || !!previewHistory.meta?.draftRevision && previewHistory.meta.draftRevision !== draftRevision)
  useEffect(() => { onPreviewStale?.(previewStale) }, [onPreviewStale, previewStale])
  const report = previewHistory?.data.unitConclusion
  // 预览操作与内容：独立使用时放进「效果预览」卡片，共用时挂到外层效果预览面板。
  const previewActions = <>
        {canPreview && <ChainButton items={report?.processedDatasets ?? []} verification={report?.verification} rules={optimization ? chainRules(optimization) : undefined} datasetNames={datasetNames} design={previewHistory?.data.processingDesign} title={report?.title?.replace(/<[^>]+>/g, '') || '分析单元'} running={previewRunning} />}
        {!readOnly && canPreview && <Button primary={!previewHistory} className="compact-button" busy={previewRunning}
          disabled={!previewInput || previewRunning || !datasets.some(dataset => dataset.tableId)}
          tooltip={draftsEdited || stalePolish || draftRevision === 0 ? draftRevision === 0 ? '创建分析单元后可编排' : '草稿正在自动保存，保存后可编排'
            : !complete ? structured ? active.length ? '请先修正无法映射的规则' : '请先添加并启用规则'
              : active.length ? '请先补全已启用的规则草稿' : '请先填写规则草稿，或在设计思路中写明需要的指标' : needsPolish ? '请先生成润色，整理设计思路要求的指标' : undefined}
          onClick={() => {
            if (!previewInput) return
            setPreviewOpen(true)
            setPreviewRun({ id: nextPreviewRunId.current++, input: previewInput, refresh: Boolean(previewHistory) })
          }}>
          {!previewRunning && <RefreshCw size={16} aria-hidden="true" />}{previewRunning ? '正在编排…' : previewHistory ? '重新编排' : '开始编排'}
        </Button>}
        {/* 共用面板自带关闭与放大，不再另放收起按钮。 */}
        {!sharedPreview && (previewOpen || previewHistory) && <Button className="compact-button"
          aria-expanded={previewOpen} aria-controls={previewId} disabled={!canPreview}
          onClick={() => setPreviewOpen(open => !open)}>
          {previewOpen ? '收起预览' : '查看历史预览'}<ChevronDown size={16} aria-hidden="true" />
        </Button>}
  </>
  // 有历史预览或正在编排时始终保留结果区：期间润色或修改草稿不能中断进行中的编排。
  const keepResults = !!previewHistory || previewRunning
  const previewBody = <>
        {(canPreview && previewDeclarations.length > 0) && <div className="preview-parameters" role="group" aria-label="预览参数">
          <ParameterInputs declarations={previewDeclarations} values={previewParamValues} setValues={setPreviewParamValues} />
          {parsedPreviewParams.error && <Guidance tone="warning">{parsedPreviewParams.error}</Guidance>}
        </div>}
        {!canPreview && <Empty>{previewUnavailable ?? '当前账号没有此分析单元的预览权限。'}</Empty>}
        {canPreview && !previewOpen && !previewHistoryLoading && !previewHistory && <Empty>尚未生成效果预览，点击「开始编排」生成。</Empty>}
        {canPreview && previewHistoryLoading && !previewOpen && <Loading label="正在读取历史预览" />}
        {/* 数据页列出经算子链路处理后的数据；来自同一次编排，与结论一致。 */}
        {canPreview && previewOpen && previewView === 'data' && (previewRunning ? <Loading label="正在编排算子链路，完成后显示加工后的数据" />
          : !report ? <Empty>尚未生成效果预览，生成后可查看加工后的数据。</Empty>
          : !report.processedDatasets?.length ? <Empty>本次预览没有经过算子链路加工，没有加工后的数据。</Empty>
          : <ProcessedData items={report.processedDatasets} />)}
        {/* 图形卡片由同一次编排的加工结果生成，没有保存加工结果时取自结论中的表格，与对外接口的图形卡片规则一致。 */}
        {canPreview && previewOpen && previewView === 'chart' && (previewRunning ? <Loading label="正在编排算子链路，完成后显示图形卡片" />
          : !report ? <Empty>尚未生成效果预览，生成后可查看图形卡片。</Empty>
          : <ChartView charts={previewHistory?.data.charts} notes={previewHistory?.data.chartNotes} />)}
        {/* 结论区始终挂载，切换内容不会中断正在生成的预览。 */}
        <div id={previewId} hidden={!previewOpen || previewView !== 'conclusion'}>
          {(previewOpen || previewHistory || previewRun) && <>
            {!datasets.length && !keepResults ? <Empty>当前分析单元还没有数据集。</Empty>
              : missingScope && !keepResults ? <Empty>请先修正规则草稿引用的数据集。</Empty>
              : !previewInput && !keepResults && settled?.status === 'error' ? <PreviewProcessingNotice error={settled.error} fallback="当前无法预览规则。" />
              : !previewInput && !keepResults && polishing ? <Loading label="正在润色规则，完成后可编排" />
              : !previewInput && !keepResults ? <Empty>{structured && !active.length ? '添加并启用规则后可预览结论。'
                : structured && !complete ? '请先修正无法映射的规则。'
                : !active.length && !designText ? '添加规则，或在设计思路中写明需要的指标后可预览结论。'
                : !complete ? '请先补全已启用的规则草稿。'
                : needsPolish ? '请先点击「生成润色」，整理设计思路要求的指标。'
                : draftsEdited || stalePolish || draftRevision === 0 ? draftRevision === 0 ? '创建分析单元后可预览结论。' : '草稿正在自动保存，保存后可预览结论。'
                : '正在准备规则预览。'}</Empty>
              : <RuleEffectResults path={path} csrf={csrf}
                history={previewHistory}
                historyLoading={previewHistoryLoading}
                runRequest={previewRun}
                onRunningChange={running => { setPreviewRunning(running); if (running) setPreviewOpen(true) }}
                onComplete={(data, generatedAt) => {
                  setPreviewHistory({ data, generatedAt, meta: { draftRevision: data.draftRevision ?? draftRevision } })
                  if (data.publishedChain) onChainPublished?.(data.publishedChain)
                }}
                onSettled={id => setPreviewRun(current => current?.id === id ? undefined : current)}
                datasets={datasets.map(dataset => ({
                  id: dataset.datasetId, name: datasetNames.get(dataset.datasetId) ?? dataset.datasetId,
                  status: !dataset.tableId ? 'unconfigured' : 'ready',
                }))} />}
          </>}
        </div>
  </>

  // 点选式配置：规则卡片与链路映射卡片取代草稿与润色；效果预览沿用同一套面板。
  if (structured) return <div className="rule-flow">
    <Card icon={FilePenLine} title="规则配置" actions={<>
      {actions}
      {/* 一步看到结果：保存（或创建）后切到效果预览并运行，不需要另外找预览与编排的入口。 */}
      {!readOnly && (canPreview || !!canPolish && !!saveForPolish) && <Button primary className="compact-button" busy={previewRunning}
        disabled={!complete || previewRunning || Boolean(parsedPreviewParams.error)}
        tooltip={!active.length ? '请先添加并启用规则' : mappingLoading ? '正在检查规则' : !complete ? '请先补全标出问题的规则' : needsSave ? '将先保存再运行' : undefined}
        onClick={() => void runRules()}>{!previewRunning && <Play size={16} aria-hidden="true" />}{previewRunning ? '正在运行…' : '运行规则'}</Button>}
    </>}>
      <RuleBuilder config={config} readOnly={!!readOnly} tables={tables} mapping={mapping} openDataScope={openTab && (() => openTab('scope'))} loadFieldValues={loadFieldValues}
        change={next => change({ ...next, ruleMode: 'structured' })} />
    </Card>
    <div className="rule-flow-results" data-has-results="false" data-preview-collapsed={sharedPreview || !previewOpen}>
      <Card icon={Workflow} title="算子链路映射" className="rule-flow-optimized"
        help={'规则保存后由平台自动映射为算子链路，不需要润色。\n这里实时显示当前规则映射出的加工步骤；点击「开始编排」后，平台按这些步骤在全量数据上计算并生成结论。'}
        status={mappingLoading && pickedRules.length > 0 ? <Badge tone="processing">映射中</Badge> : undefined}>
        <RuleMappingView mapping={mapping} loading={mappingLoading} error={mappingError} count={pickedRules.filter(rule => rule.enabled).length}
          title={textValue(config.name) || '分析单元'} />
      </Card>
      {!sharedPreview && <Card icon={ChartNoAxesCombined} title="效果预览" help={previewHelp} status={previewStale && <Badge tone="warning">待更新</Badge>} className="rule-flow-preview" actions={previewActions}>
        {previewBody}
      </Card>}
    </div>
    {sharedPreview && previewActionsTarget && createPortal(previewActions, previewActionsTarget)}
    {sharedPreview && previewTarget && createPortal(<div className="rule-flow-preview rule-shared-preview">
      {previewBody}
    </div>, previewTarget)}
  </div>

  return <div className="rule-flow">
    <Card icon={FilePenLine} title="规则草稿" help={readOnly ? undefined : draftWritingHelp} actions={<>
      {!readOnly && <RuleDraftReuse base={base} path={path} config={config} change={change} empty={!drafts.logic.length && !drafts.style.length} />}
      {actions}
    </>}>
      <div className="adaptive-grid rule-configuration-groups">
        <SceneAgentRules {...ruleProps} style={false} />
        <SceneAgentRules {...ruleProps} style />
      </div>
      {!readOnly && <Guidance className="spaced"><p>此分析单元使用旧版的自然语言规则，可继续使用。新的规则配置改为逐项点选指标、维度与条件，由平台直接映射为算子链路，不需要润色。</p>
        <ConfirmAction compact title="改用点选式配置" confirmLabel="改用点选式配置" pendingLabel="正在切换…"
          description="现有的规则草稿与润色结果将被清除，改为逐项点选配置规则；保存后生效，已发布的版本不受影响。"
          action={async () => change(current => ({ ...current, ruleMode: 'structured', structuredRules: [], agentLogicRules: [], agentStyleRules: [], ruleOptimization: undefined }))}>
          改用点选式配置</ConfirmAction></Guidance>}
      {missingScope ? <Guidance tone="warning" className="spaced">请在对应草稿的作用范围中清除已移除的数据集。</Guidance>
        : active.length > 0 && !complete ? <Guidance className="spaced">填写所有启用的草稿后可润色规则。</Guidance>
        : stalePolish ? <Guidance tone="warning" className="spaced">草稿已修改，点击「重新润色」按新草稿生成规则。</Guidance>
        : optimization && draftsChangedSincePolish ? <Guidance className="spaced">草稿已修改，当前仍按上次润色结果执行；点击「重新润色」后按新草稿生成。</Guidance> : null}
    </Card>
    <div className="rule-flow-results" data-has-results={Boolean(optimization)} data-preview-collapsed={sharedPreview || !previewOpen}>
      <Card icon={Sparkles} title="规则润色" className="rule-flow-optimized" actions={<>
        {optimization ? conflicted ? <Badge tone="warning">已润色 · 存在冲突</Badge>
          : allConflictsIgnored ? <Badge tone="success">已润色 · 冲突已确认</Badge>
          : <Badge tone="success">已润色</Badge>
          : usingDrafts ? <Badge tone="warning">按原草稿执行</Badge> : null}
        {!readOnly && <Button className="compact-button" busy={polishing} disabled={!polishable || polishing}
          tooltip={!complete ? active.length ? '填写所有启用的草稿后可润色' : '填写规则草稿，或在设计思路中写明需要的指标后可润色' : needsSave ? '将先保存草稿再润色' : undefined}
          onClick={() => void startPolish()}>{polishing ? '正在润色…' : optimization ? '重新润色' : '生成润色'}</Button>}
      </>}>
        {designChanged && !polishing && <Guidance tone="warning"><p role="status">设计思路已修改，点击「重新润色」更新需要计算的指标。</p></Guidance>}
        {!optimization && designText && !polishing && !usingDrafts && <Guidance><p role="status">设计思路要求的指标在润色后才会进入算子链路。</p></Guidance>}
        {usingDrafts && <Guidance><p role="status">润色未生成，效果预览与发布按原草稿执行，可稍后重新润色。</p></Guidance>}
        {settled?.status === 'fallback' && optimization && <Guidance><p role="status">本次重新润色未生成结果，已保留原有润色。</p></Guidance>}
        {settled?.status === 'error' && <PreviewProcessingNotice error={settled.error}
          fallback={optimization ? '本次重新润色未生成结果，已保留原有润色。' : '本次润色暂未生成，效果预览与发布按原草稿执行，可稍后重新润色。'} />}
        {/* 处理日志是润色 Agent 的运行过程，位于四类规则之前：润色进行中实时滚动；
            未产出规则（失败或保留旧结果）时保留本次记录便于排查；四类规则产出后不再显示。 */}
        {settled && (polishing || polishFinished || (settled.status !== 'complete' && settled.pages.length > 0)) &&
          <PiAgentActivity pages={settled.pages} running={polishing} finished={polishFinished} task="润色"
            onStop={() => stopAgentTask(path + '/rule-optimization', csrf)} />}
        {/* 逐个数据集整理时，已完成的先显示；全部完成后由完整结果接替，期间不与旧结果并列，避免混淆。 */}
        {polishing && settled.partial ? <RuleFlows flows={settled.partial.flows ?? []} skips={settled.partial.flowSkips ?? []}
          rules={flowRules({ ...settled.partial, metrics: settled.partial.metrics ?? [] })} names={datasetNames} progress={settled.partial.progress} />
        : optimization ? <>
          {/* 润色摘要概括本次规则的整体口径，放在四类规则之前作为总览。 */}
          {optimization.summary?.trim() && <RuleSummary text={optimization.summary} />}
          {!!optimization.datasetMentions?.length && <DatasetMentions items={optimization.datasetMentions} names={datasetNames} labels={draftLabels}
            onConfirm={readOnly ? undefined : (index, datasetIds) => updateOptimization(curr => ({
              ...curr,
              datasetMentions: curr.datasetMentions?.map((item, i) => i === index ? { ...item, datasetIds, status: 'confirmed', note: undefined } : item),
            }))} />}
          {designText && !designChanged && <MetricDemands items={optimization.metrics ?? []} names={datasetNames} labels={draftLabels} />}
          {optimization.flows?.length
            ? <RuleFlows flows={optimization.flows} skips={optimization.flowSkips ?? []} rules={flowRules(optimization)} names={datasetNames} />
            : <>
              {!readOnly && steps.length > 0 && <Guidance><p role="status">这份润色还没有按数据集整理加工步骤，点击「重新润色」后可逐个数据集查看。</p></Guidance>}
              <RuleProducts value={optimization} names={datasetNames} labels={draftLabels}/>
            </>}
          <RuleSuggestion value={optimization.suggestion ?? ''} readOnly={readOnly}
            onChange={suggestion => updateOptimization(curr => ({ ...curr, suggestion: suggestion || undefined }))} />
          {!!optimization.conflicts.length && <div className="rule-flow-conflicts spaced" role="status">
            <h3>规则冲突（{conflicted ? `${activeConflicts.length} 项待处理` : '已人工确认'}）</h3>
            <p>{conflicted
              ? '规则之间可能有冲突，不影响发布。建议修改草稿后重新润色；核实口径无冲突时点击「确认无冲突」。'
              : '全部冲突提示已由人工确认无冲突。'}</p>
            <ul className="rule-flow-notes">{optimization.conflicts.map((item, i) => <li key={i} style={item.ignored ? { opacity: 0.7 } : undefined}>
              <span style={item.ignored ? { textDecoration: 'line-through' } : undefined}>
                <strong>{item.sourceRuleIds.map(id => draftLabels.get(id) ?? id).join('、')}</strong> · {item.message}
              </span>
              {item.ignored && <> {' '}<Badge>已确认</Badge></>}
              {!readOnly && <> {' '}<Button className="compact-button" onClick={() => updateOptimization(curr => ({
                ...curr,
                conflicts: curr.conflicts.map((c, idx) => idx === i ? { ...c, ignored: !c.ignored } : c),
              }))}>{item.ignored ? '恢复冲突提示' : '确认无冲突'}</Button></>}
            </li>)}</ul>
          </div>}
          <RuleAdviceCards items={collectAdvice(optimization, draftLabels, !!designText && !designChanged)} names={datasetNames} labels={draftLabels}
            draftTexts={draftTexts} readOnly={readOnly} openTab={openTab}
            onDraft={request => setDraftRequest(current => ({ ...request, id: (current?.id ?? 0) + 1 }))} />
          <RuleAssertions cards={optimization.logicCards} datasetNames={datasetNames}
            onToggle={!readOnly ? (cardIdx, assertIdx) => updateOptimization(curr => ({
              ...curr,
              logicCards: curr.logicCards.map((card, ci) => ci === cardIdx ? {
                ...card,
                assertions: card.assertions?.map((a, ai) => ai === assertIdx ? { ...a, disabled: !a.disabled } : a),
              } : card),
            })) : undefined} />
          <AssertionQualifications items={optimization.assertionQualification} datasetNames={datasetNames} />
          <StatementQualifications items={optimization.statementQualification} />
          <RuleStatements cards={optimization.logicCards} context={optimization.statementContext} datasetNames={datasetNames}
            onToggle={!readOnly ? (cardIdx, stmtIdx) => updateOptimization(curr => ({
              ...curr,
              logicCards: curr.logicCards.map((card, ci) => ci === cardIdx ? {
                ...card,
                statements: card.statements?.map((st, si) => si === stmtIdx ? { ...st, disabled: !st.disabled } : st),
              } : card),
            })) : undefined} />
          {!steps.length && !optimization.conflicts.length && !optimization.metrics?.length && <Empty>暂无已润色的规则。</Empty>}
        </> : !settled && <Empty>{!canPreview ? previewUnavailable ?? '当前账号无法润色此规则配置。'
          : missingScope ? '修正草稿的数据集范围后可润色规则。'
          : !active.length && !designText ? '填写规则草稿，或在设计思路中写明需要的指标后，可点击「生成润色」。'
          : !active.length ? '点击「生成润色」，整理设计思路要求的指标。'
          : draftsEdited || stalePolish ? '草稿已修改，点击「生成润色」会先保存再润色。'
          : '尚未润色，效果预览与发布按原草稿执行。点击「生成润色」整理规则。'}</Empty>}
      </Card>
      {!sharedPreview && <Card icon={ChartNoAxesCombined} title="效果预览" help={previewHelp} status={previewStale && <Badge tone="warning">待更新</Badge>} className="rule-flow-preview" actions={previewActions}>
        {previewBody}
      </Card>}
    </div>
    {sharedPreview && previewActionsTarget && createPortal(previewActions, previewActionsTarget)}
    {sharedPreview && previewTarget && createPortal(<div className="rule-flow-preview rule-shared-preview">
      {previewBody}
    </div>, previewTarget)}
  </div>
}
