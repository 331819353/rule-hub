import { FilePenLine, Sparkles, ChartNoAxesCombined, ChevronDown, Pencil } from 'lucide-react'
import { useCallback, useEffect, useId, useMemo, useRef, useState, type Dispatch, type MutableRefObject, type ReactNode, type SetStateAction } from 'react'
import { admin, adminPreviewStream, arrayValue, textValue, type JsonObject, type Resource, type SourceTable } from './api'
import { published } from './ConfigFields'
import { RuleEffectResults, type PreviewHistoryMeta, type PreviewHistoryResponse, type RulePreviewRunRequest, type UnitConclusionResponse } from './EffectResult'
import { ParameterInputs, makeParams } from './Preview'
import { parameterAssetDefault, parameterDeclaration, unitParameterBindings, type ParameterAsset } from './parameterAssetConfig'
import { PreviewProcessingNotice, withPreviewConnectionRecovery } from './previewProcessing'
import { chainSteps } from './Studio'
import { RuleSummary } from './RuleSummary'
import { appendPiActivity, PiAgentActivity, type PiActivity } from './PiAgentActivity'
import { datasetAPIParameterIds, SceneAgentRules, sceneDatasetNames, sceneDatasets, type SceneDataset, type SceneEditProps } from './SceneFields'
import { ruleDraftValues } from './Resources'
import { appliesToDataset, boundDatasetIds, describeDatasetScope, type RuleDatasetScope } from './ruleDatasetScope'
import { rulesInPriorityOrder, withListPriority } from './rulePriority'
import { DialogHeading, Badge, Button, Card, Empty, ErrorNotice, Guidance, Loading, Select, TextArea, useLoad } from './ui'

/** A check the polisher derived from a logic rule; the platform runs it on the processed data. */
type RuleAssertion = { id?: string; kind: string; datasetId?: string; description: string; disabled?: boolean }
/** A check of the conclusion's wording per object; the platform runs it on the submitted conclusion. */
type RuleStatement = { id?: string; kind: string; datasetId?: string; description: string; objects?: { name: string }[]; when?: string; expect?: string; group?: string; priority?: number; disabled?: boolean }
type RuleCard = RuleDatasetScope & { fieldBindings?: {datasetId:string;term:string;fieldId?:string;aggregation?:string}[]; title: string; instruction: string; sourceRuleIds: string[]; assertions?: RuleAssertion[]; statements?: RuleStatement[] }
type PolishedMetric = {rules:string[]; label:string; unit?:string; precision:number; chain:string}
type Optimization = {
  operatorChains?: PolishedMetric[]
  chainNote?: string
  draftFingerprint: string
  /** 生成这份润色时的草稿；润色据此持续生效，直到再次润色。 */
  sourceLogicRules?: JsonObject[]
  sourceStyleRules?: JsonObject[]
  summary?: string
  logicCards: RuleCard[]
  styleCards: RuleCard[]
  changes: string[]
  validationNotes?: string[]
  conflicts: { sourceRuleIds: string[]; message: string; ignored?: boolean }[]
  /** Advisory findings from checking rule wording against registered fields. Never blocking. */
  fieldNotes?: { sourceRuleIds: string[]; datasetIds?: string[]; message: string }[]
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

/** 算子元数据：方法名到中文名称与业务用途类别，来自算子库检索接口。 */
type OperatorMeta = { method: string; name: string; category: string }
/** 润色产物中的一个解析步骤：所属指标、算子名称与参数。 */
type ParsedStep = { metric: PolishedMetric; method: string; name: string; category: string; args: string; scope?: string }

// 接口不可用时的兜底归类，覆盖润色链最常见的算子，保证三类规则仍能拆开。
const fallbackCategory: Record<string, string> = {
  datasource: 'read', input: 'read', filter: 'filter', where: 'filter', having: 'filter', threshold: 'annotate',
  group: 'aggregate', sum: 'aggregate', count: 'aggregate', avg: 'aggregate', max: 'aggregate', min: 'aggregate',
  sort: 'order', limit: 'order', rank: 'order', select: 'reshape', rename: 'reshape',
}

// 常见的比较符与排序方向译成中文，其余参数原样展示。
const argWords: Record<string, string> = { desc: '降序', asc: '升序', eq: '等于', ne: '不等于', gt: '大于', gte: '大于等于', lt: '小于', lte: '小于等于' }

/**
 * 把调用参数还原为易读文字：去掉引号，字段编号换成当前数据集的业务名称，
 * 比较符与排序方向译为中文，参数之间用中文逗号分隔。
 */
function readableArgs(text: string, fields?: Map<string, string>) {
  return text.replace(/"((?:[^"\\]|\\.)*)"/g, (_, word: string) => fields?.get(word) ?? argWords[word] ?? word).replace(/,\s*/g, '，')
}

/**
 * 按算子用途把润色后的算子链拆成三类规则：
 * 计算规则：读取、聚合、时间、数值计算、关联、结构整理、窗口；
 * 过滤规则：明细筛选、汇总后筛选，以及阈值判断（标注）；
 * 展示规则：排序与取前几项，外加指标单位、小数位与条件表述、样式规则。
 */
function parseMetricSteps(metrics: PolishedMetric[], operators: Map<string, OperatorMeta>, fieldNames: Map<string, Map<string, string>>): ParsedStep[] {
  /**
   * 解析一条链；参数里嵌套的 datasource(...) 子链（如比值的分母、关联的另一侧）递归拆开，并标注来自哪个数据集。
   * 每条链按其 datasource 找到数据集，后续步骤里的字段编号换成该数据集的业务名称。
   */
  const parse = (metric: PolishedMetric, chain: string, scope?: string): ParsedStep[] => {
    let fields: Map<string, string> | undefined
    return chainSteps(chain).flatMap(step => {
    const match = /^\.?(\w+)\(([\s\S]*)\)$/.exec(step.trim())
    if (!match) return []
    const [, method, raw] = match
    if (method === 'datasource') fields = fieldNames.get(/^"((?:[^"\\]|\\.)*)"/.exec(raw.trim())?.[1] ?? '')
    const meta = operators.get(method)
    const nestedAt = method === 'datasource' ? -1 : raw.indexOf('datasource(')
    const nested = nestedAt >= 0 ? nestedChain(raw, nestedAt) : ''
    const nestedSource = nested && /^datasource\("((?:[^"\\]|\\.)*)"/.exec(nested)?.[1]
    const own: ParsedStep = { metric, method, name: meta?.name || method, category: meta?.category || fallbackCategory[method] || 'calculate',
      args: nested ? readableArgs((raw.slice(0, nestedAt) + '「' + (nestedSource || '子查询') + '」的结果' + raw.slice(nestedAt + nested.length)).trim(), fields) : readableArgs(raw, fields), scope }
    return [own, ...(nested ? parse(metric, nested, (scope ? scope + ' · ' : '') + own.name + '：' + (nestedSource || '子查询')) : [])]
    })
  }
  return metrics.flatMap(metric => parse(metric, metric.chain))
}

/** 从 start 处的 datasource( 开始，截取到括号配平且后续链式调用结束的位置，得到完整的嵌套子链。 */
function nestedChain(text: string, start: number) {
  let depth = 0, quoted = false, escaped = false
  for (let i = start; i < text.length; i++) {
    const c = text[i]
    if (quoted) { if (escaped) escaped = false; else if (c === '\\') escaped = true; else if (c === '"') quoted = false; continue }
    if (c === '"') quoted = true
    else if (c === '(') depth++
    else if (c === ')') { depth--; if (depth < 0) return text.slice(start, i) }
    else if (c === ',' && depth === 0) return text.slice(start, i)
  }
  return text.slice(start)
}

/** 四个视图来自同一份润色结果：按算子用途拆分计算、过滤、展示规则，保留规则编号、数据集和真实调用。 */
function RuleProducts({value,names,labels,onEdit,base,fieldNames}: {
  value:Optimization; names:Map<string,string>; labels:Map<string,string>; onEdit?:(metrics:PolishedMetric[])=>void; base:string
  /** 数据集引用（名称或编号）到“字段编号 → 业务名称”的对照。 */
  fieldNames:Map<string,Map<string,string>>
}) {
  const [tab,setTab]=useState('计算规则')
  const catalog=useLoad(signal=>admin<{operators:OperatorMeta[]}>(base+'/studio/operators',{signal}).catch(()=>({operators:[]})),base+'/studio/operators')
  const operators=useMemo(()=>new Map((catalog.data?.operators??[]).map(o=>[o.method,o])),[catalog.data])
  const metrics=value.operatorChains??[]
  const steps=parseMetricSteps(metrics,operators,fieldNames)
  const logic=value.logicCards
  const statements=logic.flatMap(c=>(c.statements||[]).map(s=>({c,s})))
  const sources=(ids:string[])=>ids.map(id=>(labels.get(id)||'原规则')+' · '+id).join(' / ')
  const pick=(categories:string[])=>(m:PolishedMetric)=>steps.filter(s=>s.metric===m&&categories.includes(s.category))
  const calcSteps=pick(['read','aggregate','time','calculate','combine','reshape','window'])
  const filterSteps=pick(['filter','annotate'])
  const orderSteps=pick(['order'])
  /** 一条指标在某类规则下的步骤清单；没有步骤时不渲染。 */
  const stepList=(m:PolishedMetric,list:ParsedStep[])=>list.length>0&&<article key={m.label+list[0].method}>
    <b>{m.label}</b>
    <ol className="rule-product-steps">{list.map((s,i)=><li key={i}>{s.scope&&<small className="rule-product-scope">{s.scope}</small>}<span className="rule-product-op">{s.name}</span>{s.args&&<span>{s.args}</span>}</li>)}</ol>
    <small>{sources(m.rules)}</small>
  </article>
  const filters=metrics.map(m=>stepList(m,filterSteps(m))).filter(Boolean)
  const orders=metrics.map(m=>stepList(m,orderSteps(m))).filter(Boolean)
  return <div className="hub-stack hub-products">
    <div className="actions" role="group" aria-label="润色成果">{['计算规则','过滤规则','展示规则','算子链'].map(t=><Button key={t} aria-pressed={tab===t} primary={tab===t} onClick={()=>setTab(t)}>{t}</Button>)}</div>
    {/* 拆分依据是算子链；旧版润色或编制失败时没有链，只能展示规则原文。 */}
    {!metrics.length&&tab!=='算子链'&&<Guidance tone="warning">本次润色没有生成算子链，无法拆分为计算、过滤、展示规则，下方为规则原文。{value.chainNote?value.chainNote+' ':''}请点击「重新润色」生成。</Guidance>}
    {tab==='计算规则' && <>
      {metrics.map(m=>stepList(m,calcSteps(m)))}
      {!metrics.length&&logic.map((c,i)=><article key={i}><b>{c.title}</b><p>{c.instruction}</p>
        {c.fieldBindings?.map((b,j)=><div key={j}>{b.term} → {names.get(b.datasetId)||b.datasetId} · {b.fieldId||'待确认'} {b.aggregation}</div>)}
        <small>{sources(c.sourceRuleIds)} · {describeDatasetScope(c,names)}</small>
      </article>)}
      {!!metrics.length&&!!logic.length&&<details className="rule-flow-disclosure"><summary>润色后的规则原文（{logic.length}）</summary>
        {logic.map((c,i)=><article key={i}><b>{c.title}</b><p>{c.instruction}</p><small>{sources(c.sourceRuleIds)} · {describeDatasetScope(c,names)}</small></article>)}
      </details>}
      {!logic.length&&!metrics.length&&<Guidance>当前规则没有独立计算步骤。</Guidance>}
    </>}
    {tab==='过滤规则'&&<>
      {filters}
      {!filters.length&&<Guidance>没有过滤条件或阈值判断。若业务需要只看部分数据，请在逻辑规则中写明条件后重新润色。</Guidance>}
    </>}
    {tab==='展示规则'&&<>
      {orders}
      {metrics.map((m,i)=><article key={'fmt'+i}><b>{m.label} · 数值格式</b><p>{m.unit||'无单位'} · 保留 {m.precision} 位小数</p><small>{sources(m.rules)}</small></article>)}
      {statements.map(({c,s},i)=><article key={'st'+i}><b>{s.group||c.title} · 优先级 {s.priority??0}</b>{s.disabled&&<Badge>停用</Badge>}
        <p>{s.when?'当 '+s.when+' 时':'始终'}{s.expect==='absent'?'不出现':'表述'}：{s.description}</p>
        <small>{sources(c.sourceRuleIds)} · {s.datasetId?names.get(s.datasetId):describeDatasetScope(c,names)}</small></article>)}
      {value.styleCards.map((c,i)=><article key={'sc'+i}><b>{c.title}</b><p>{c.instruction}</p><small>{sources(c.sourceRuleIds)} · {describeDatasetScope(c,names)}</small></article>)}
      {!orders.length&&!metrics.length&&!statements.length&&!value.styleCards.length&&<Guidance>尚未指定展示规则。</Guidance>}
    </>}
    {tab==='算子链'&&<>
      {metrics.length?<Guidance>保存后按当前链编制。发布前会重新检查字段、算子版本并与独立方案试算比对。</Guidance>:<Guidance tone="warning">{value.chainNote||'该版本没有可用的算子链，请重新润色或在发布核验时编制。'}</Guidance>}
      {metrics.map((m,i)=><article key={i}>
        <TextArea label={m.label+' · 算子链'} value={m.chain} rows={4} spellCheck={false} readOnly={!onEdit}
          onChange={e=>onEdit?.(metrics.map((item,n)=>n===i?{...item,chain:e.target.value}:item))}/>
        <small>{sources(m.rules)} · {chainSteps(m.chain).length} 步</small>
      </article>)}
    </>}
  </div>
}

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
  return <details className="rule-flow-disclosure">
    <summary>表述断言入库复核（{qualified}/{items.length} 合格）</summary>
    <div className="rule-disclosure-content">
      <p className="muted">独立阅读者仅依据规则原文梳理分支判定逻辑，平台在围绕各阈值抽样生成的数据上与表述断言逐行比较，检查分组是否覆盖全部情况、写错分支能否被发现；有问题时自动修订，修订版问题更少且保留全部对象时才采用。</p>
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
  return <details className="rule-flow-disclosure">
    <summary>断言入库复核（{qualified}/{items.length} 合格）</summary>
    <div className="rule-disclosure-content">
      <p className="muted">断言由独立编写者仅依据规则原文重写，并在自动生成的边界数据上运行：既要通过按规则实现的结果，也要识别出故意写错的实现（变异）；与润色时的理解不一致或识别不全时自动退回重写。</p>
      <ol className="rule-assertion-list">{items.map((item, i) => {
        const label = qualificationLabels[item.status] ?? { text: item.status, tone: 'info' }
        return <li key={i}>
          <strong>{item.card} · {item.cardTitle}</strong>{datasetNames.size > 1 ? `（${datasetNames.get(item.datasetId) ?? item.datasetId}）` : ''}
          {' '}<span className={`badge verify-${label.tone}`}>{label.text}</span>
          <small className="muted"> 边界数据 {item.boundaryRows} 行 · 识别错误实现 {item.killed}/{item.mutants}{item.rounds > 1 ? ` · 重写 ${item.rounds - 1} 次` : ''}{item.source === 'polisher' ? ' · 沿用润色断言' : ''}</small>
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
type OptimizationResponse = Optimization | { fallback: { mode: 'original-drafts' } }
type OptimizationState = PolishScope & { pages: PiActivity[] } &
  ({ status: 'running' | 'complete' | 'fallback' } | { status: 'error'; error: unknown })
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

// Show the exact scope validated by the platform beside each instruction, with optional inline editing.
function RuleSteps({ logicCards, styleCards, datasetNames, onEditCard }: {
  logicCards: RuleCard[]
  styleCards: RuleCard[]
  datasetNames: Map<string, string>
  onEditCard?: (group: 'logic' | 'style', index: number, instruction: string) => void
}) {
  const [editingKey, setEditingKey] = useState<string>()
  const [draftText, setDraftText] = useState('')
  const entries = [
    ...logicCards.map((card, index) => ({ group: 'logic' as const, index, card, key: `L:${index}` })),
    ...styleCards.map((card, index) => ({ group: 'style' as const, index, card, key: `S:${index}` })),
  ]
  return <ol className="rule-flow-steps">{entries.map(({ group, index, card, key }) => <li key={key}>
    {editingKey === key ? <div className="fields" style={{ gap: 'var(--space-2)' }}>
      <TextArea label={`编辑${group === 'logic' ? '逻辑' : '样式'}润色指令`} rows={3} value={draftText}
        onChange={event => setDraftText(event.target.value)} />
      <div className="actions">
        <Button primary className="compact-button" disabled={!draftText.trim()} onClick={() => {
          onEditCard?.(group, index, draftText.trim())
          setEditingKey(undefined)
        }}>确认修改</Button>
        <Button className="compact-button" onClick={() => setEditingKey(undefined)}>取消</Button>
      </div>
    </div> : <>
      <div className="rule-flow-text">{card.instruction}</div>
      <div className="actions" style={{ justifyContent: 'space-between' }}>
        <small>{describeDatasetScope(card, datasetNames)}</small>
        {onEditCard && <button type="button" className="text-button" onClick={() => {
          setEditingKey(key)
          setDraftText(card.instruction)
        }}><Pencil size={13} aria-hidden="true" />微调指令</button>}
      </div>
    </>}
  </li>)}</ol>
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
  return <details className="rule-flow-disclosure">
    <summary>加工核验断言（{enabledCount === total ? total : `启用 ${enabledCount}/${total}`}）</summary>
    <div className="rule-disclosure-content">
      <p className="muted">效果预览时，平台按已启用的断言独立核对 Agent 的数据加工是否符合规则；若某条自动生成的断言与业务意图不符，可取消勾选停用该断言。
        {missing > 0 && ` ${missing} 条规则未生成断言，分析时由 Agent 在加工前自行声明（核验等级较低），重新润色可生成。`}</p>
      <ol className="rule-assertion-list">{cards.map((card, index) => <li key={index}>
        <strong>L{index + 1} · {card.title}</strong>
        {card.assertions?.length
          ? <ul className="rule-flow-notes">{card.assertions.map((item, i) => <li key={i} style={item.disabled ? { opacity: 0.65 } : undefined}>
            {onToggle ? <label className="check" style={{ display: 'inline-flex', verticalAlign: 'middle', marginInlineEnd: 6 }}>
              <input type="checkbox" checked={!item.disabled} aria-label={`启用断言 ${item.description}`} onChange={() => onToggle(index, i)} />
            </label> : null}
            <span style={item.disabled ? { textDecoration: 'line-through' } : undefined}>
              {item.description}{item.datasetId && datasetNames.size > 1 ? `（${datasetNames.get(item.datasetId) ?? item.datasetId}）` : ''}
            </span>
            {item.disabled && <> {' '}<Badge>已停用</Badge></>}
          </li>)}</ul>
          : <p className="muted">未生成断言</p>}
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
  return <details className="rule-flow-disclosure">
    <summary>结论表述断言（{enabledCount === total ? total : `启用 ${enabledCount}/${total}`}）</summary>
    <div className="rule-disclosure-content">
      <p className="muted">效果预览提交结论时，平台按数据为每个对象判定应命中的规则分支，并核对结论中该对象的文案、数值、正负号、红色标注、顺序与对象范围；如某条断言过于严苛，可取消勾选停用。</p>
      {!!context?.length && <p className="muted">需由 Agent 从数据中判断并提供：{context.map(item => `${item.name}（${item.description}）`).join('；')}</p>}
      <ol className="rule-assertion-list">{cards.map((card, index) => !!card.statements?.length && <li key={index}>
        <strong>L{index + 1} · {card.title}</strong>
        <ul className="rule-flow-notes">{card.statements.map((item, i) => <li key={i} style={item.disabled ? { opacity: 0.65 } : undefined}>
          {onToggle ? <label className="check" style={{ display: 'inline-flex', verticalAlign: 'middle', marginInlineEnd: 6 }}>
            <input type="checkbox" checked={!item.disabled} aria-label={`启用表述断言 ${item.description}`} onChange={() => onToggle(index, i)} />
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

// Explain which rules drive each dataset's processing and the combined conclusion.
function ConclusionRuleScopes({ optimization, datasets, datasetNames }: {
  optimization: Optimization; datasets: SceneDataset[]; datasetNames: Map<string, string>
}) {
  const perDataset = datasets.map(({ datasetId }) => ({
    datasetId,
    name: datasetNames.get(datasetId) ?? datasetId,
    logic: optimization.logicCards.filter(card => appliesToDataset(card, datasetId)),
    style: optimization.styleCards.filter(card => appliesToDataset(card, datasetId)),
  }))
  const firstSignature = perDataset.length > 0
    ? JSON.stringify([perDataset[0].logic.map(c => c.instruction), perDataset[0].style.map(c => c.instruction)])
    : ''
  const allIdentical = perDataset.length > 1 && perDataset.every(item =>
    JSON.stringify([item.logic.map(c => c.instruction), item.style.map(c => c.instruction)]) === firstSignature,
  )

  return <details className="rule-flow-disclosure spaced">
    <summary>各数据集的加工规则与结论样式</summary>
    {allIdentical ? <section className="spaced">
      <h4>全部数据集通用规则（适用 {perDataset.map(d => d.name).join('、')}）</h4>
      {([['逻辑规则', perDataset[0].logic], ['样式规则', perDataset[0].style]] as const).map(([label, cards]) => cards.length > 0 &&
        <div key={label}><strong>{label}</strong>
          <ol>{cards.map((rule, index) => <li key={index}>{rule.instruction}</li>)}</ol>
        </div>)}
      {!perDataset[0].logic.length && !perDataset[0].style.length && <p className="muted">当前没有适用的草稿规则。</p>}
    </section> : perDataset.map(({ datasetId, name, logic, style }) => <section key={datasetId} className="spaced">
      <h4>{name}</h4>
      {([['逻辑规则', logic], ['样式规则', style]] as const).map(([label, cards]) => cards.length > 0 &&
        <div key={label}><strong>{label}</strong>
          <ol>{cards.map((rule, index) => <li key={index}>{rule.instruction}</li>)}</ol>
        </div>)}
      {!logic.length && !style.length && <p className="muted">此数据集没有适用的草稿规则。</p>}
    </section>)}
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
  const versions = useLoad(signal => open ? published(base, 'rule-configurations', signal) : Promise.resolve([]),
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

export function RuleConfigurationFlow({ base, config, change, readOnly, savedConfig, path, csrf, draftRevision, canPreview, previewUnavailable, tables, assets, boundUnitVersion, useUnitDraft, openDataScope, actions, saveBridge, persistPolish, canPolish, saveForPolish, autoPolish }: Omit<SceneEditProps, 'change'> & {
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
  boundUnitVersion?: number
  useUnitDraft?: boolean
  openDataScope?: () => void
  actions?: ReactNode
  persistPolish?: (config: JsonObject) => Promise<Resource>
  /** 可以润色（不要求已保存）：有编辑权限且已选择分析单元。 */
  canPolish?: boolean
  /** 润色前保存当前表单；新建时会跳转到正式地址，返回 undefined，由 autoPolish 在跳转后继续。 */
  saveForPolish?: (config: JsonObject) => Promise<Resource | undefined>
  /** 跳转后自动继续一次润色。 */
  autoPolish?: boolean
}) {
  const [optimizationResult, setOptimizationResult] = useState<OptimizationState>()
  const activePolish = useRef<AbortController | undefined>(undefined)
  const [previewOpen, setPreviewOpen] = useState(false)
  const [previewHistory, setPreviewHistory] = useState<{ data: UnitConclusionResponse; generatedAt?: string; meta?: PreviewHistoryMeta }>()
  const [previewHistoryLoading, setPreviewHistoryLoading] = useState(false)
  const [previewRunning, setPreviewRunning] = useState(false)
  const [previewRun, setPreviewRun] = useState<RulePreviewRunRequest>()
  const [previewParamValues, setPreviewParamValues] = useState<Record<string, string>>({})
  const [previewBasis, setPreviewBasis] = useState<'bound' | 'draft'>('draft')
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
    admin<PreviewHistoryResponse<UnitConclusionResponse>>(path + '/rule-conclusion-preview', { signal: controller.signal })
      .then(response => {
        if (controller.signal.aborted) return
        if (response.exists && response.result) {
          setPreviewHistory({ data: response.result, generatedAt: response.generatedAt, meta: response.meta })
          setPreviewOpen(true)
        } else {
          setPreviewHistory(undefined)
          setPreviewOpen(false)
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
  const draftsEdited = savedDraftKey !== undefined && savedDraftKey !== draftKey
  const active = [...drafts.logic, ...drafts.style].filter(rule => rule.enabled === true)
  const complete = active.length > 0 && active.every(rule => textValue(rule.instruction).trim())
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
  const hasSource = !!storedPolish?.sourceLogicRules || !!storedPolish?.sourceStyleRules
  // 有来源草稿时直接与之比较（保存后仍能判断）；旧结果沿用原来的会话内比较。
  const draftsChangedSincePolish = !!storedPolish && (hasSource
    ? polishSignature(storedPolish.sourceLogicRules, storedPolish.sourceStyleRules) !== polishSignature(arrayValue<JsonObject>(config.agentLogicRules), arrayValue<JsonObject>(config.agentStyleRules))
    : settledScope?.rules !== draftKey)
  const stalePolish = draftsChangedSincePolish && !hasSource
  const optimization = (stalePolish ? undefined : storedPolish) as Optimization | undefined
  const steps = optimization ? [...optimization.logicCards, ...optimization.styleCards] : []
  const datasets = sceneDatasets(config, tables)
  // 润色链按数据集名称或编号引用数据集、按字段编号引用字段；建立对照，展示时换成业务名称。
  const fieldNames = useMemo(() => {
    const names = sceneDatasetNames(datasets, tables)
    const out = new Map<string, Map<string, string>>()
    for (const dataset of datasets) {
      const table = tables?.find(item => item.tableId === dataset.tableId)
      const fields = new Map((table?.fields ?? []).flatMap(f => {
        const label = f.alias || f.label
        return label && label !== f.fieldId ? [[f.fieldId, label] as const] : []
      }))
      for (const key of [dataset.datasetId, names.get(dataset.datasetId), table?.name]) if (key) out.set(key, fields)
    }
    return out
  }, [datasets, tables])
  const datasetNames = sceneDatasetNames(datasets, tables)
  const missingScope = [...drafts.logic, ...drafts.style].some(rule => {
    const scope = rule as RuleDatasetScope
    return [...boundDatasetIds(scope), ...scope.excludedDatasetIds ?? []].some(id => !datasetNames.has(id))
  })
  const draftLabels = new Map([
    ...rulesInPriorityOrder(drafts.logic).map((rule, i) => [textValue(rule.ruleId), '逻辑草稿 ' + (i + 1)] as const),
    ...rulesInPriorityOrder(drafts.style).map((rule, i) => [textValue(rule.ruleId), '样式草稿 ' + (i + 1)] as const),
  ])
  const activeConflicts = optimization?.conflicts.filter(item => !item.ignored) ?? []
  const conflicted = activeConflicts.length > 0
  const allConflictsIgnored = Boolean(optimization?.conflicts.length) && !conflicted
  const settled = canPreview && optimizationResult &&
    optimizationResult.revision === draftRevision && optimizationResult.rules === draftKey ? optimizationResult : undefined
  const polishing = settled?.status === 'running'
  const usingDrafts = !optimization && settled?.status === 'fallback'
  // 点“生成润色”时未保存的草稿会先自动保存，再按保存后的修订润色，不需要另点保存。
  const needsSave = draftRevision === 0 || draftsEdited || !canPreview
  const polishable = (canPreview || !!canPolish && !!saveForPolish) && !readOnly && complete && !missingScope
  // A polish result, when there is one, is what the preview runs. Without one
  // the stored drafts are previewed as written. A running polish is awaited.
  const storedDrafts = canPreview && complete && !missingScope && !draftsEdited && draftRevision > 0
  const previewDeclarations = useMemo(() => collectUnitPreviewDeclarations(config, assets?.data), [config, assets?.data])
  const parsedPreviewParams = useMemo(() => makeParams(previewDeclarations, previewParamValues, arrayValue<JsonObject>(config.parameterConstraints)), [previewDeclarations, previewParamValues, config.parameterConstraints])
  const canChooseBoundBasis = !useUnitDraft && (boundUnitVersion ?? 0) > 0
  const useBoundUnitInPreview = canChooseBoundBasis && previewBasis === 'bound'
  const extraPreviewFields = {
    ...(parsedPreviewParams.params && Object.keys(parsedPreviewParams.params).length > 0 ? { params: parsedPreviewParams.params } : {}),
    ...(useBoundUnitInPreview ? { useBoundUnit: true } : {}),
  }
  const previewInput = !storedDrafts || polishing || Boolean(parsedPreviewParams.error) ? undefined
    : optimization ? JSON.stringify({ draftRevision, drafts, optimization, ...extraPreviewFields })
    : JSON.stringify({ draftRevision, drafts, useDrafts: true, ...extraPreviewFields })
  const ruleProps = { config, change, readOnly, savedConfig, draft: true, tables, openDataScope }
  const ruleSnapshot = useRef(config)
  ruleSnapshot.current = config
  // 润色可能持续数分钟，期间先保存过草稿，修订号已变；保存润色结果时必须用最新的保存函数，
  // 不能用润色开始时闭包里那份（它带着旧修订号，会报“草稿修订已更新”）。
  const persistPolishRef = useRef(persistPolish)
  persistPolishRef.current = persistPolish

  function updateOptimization(updater: (current: Optimization) => Optimization) {
    if (readOnly || !optimization) return
    const next = updater(optimization)
    // 调整计算或样式指令后不继续采用原链。断言开关不改变计算口径。
    if (next.operatorChains && [...next.logicCards,...next.styleCards].some((c,i)=>c.instruction!==steps[i]?.instruction)) {
      next.operatorChains=undefined
      next.chainNote='指令已调整，请重新润色或在发布核验时重新编制。'
    }
    if (settledScope) polishedRules.set(next, settledScope)
    change(current => ({ ...current, ruleOptimization: next }))
  }

  // Polish the stored snapshot for this revision when the author asks for it.
  // A late response cannot replace newer edits.
  const polish = useCallback(async (revision: number, refresh: boolean) => {
    const before = ruleSnapshot.current
    activePolish.current?.abort()
    const controller = activePolish.current = new AbortController()
    const { signal } = controller
    const body = { draftRevision: revision, drafts: ruleDrafts(before), refresh: refresh || undefined }
    const sent = polishScope(revision, JSON.stringify(body.drafts))
    // Keep history local to this request. Aborted runs cannot append to a newer
    // revision, and a connection that already delivered progress is not replayed.
    const pages: PiActivity[] = []
    setOptimizationResult({ ...sent, status: 'running', pages: [] })
    try {
      const data = await withPreviewConnectionRecovery(() => adminPreviewStream<OptimizationResponse, PiActivity>(path + '/rule-optimization', {
        method: 'POST', csrf, signal, body,
      }, event => {
        if (signal.aborted) return
        appendPiActivity(pages, event)
        setOptimizationResult({ ...sent, status: 'running', pages: [...pages] })
      }), signal, () => pages.length === 0)
      if (activePolish.current === controller) activePolish.current = undefined
      if (signal.aborted) return
      if ('fallback' in data) {
        setOptimizationResult({ ...sent, status: 'fallback', pages })
        return
      }
      setOptimizationResult({ ...sent, status: 'complete', pages })
      polishedRules.set(data, sent)
      const unchanged = unsignedDraftKey(ruleSnapshot.current) === unsignedDraftKey(before)
      change(current => unsignedDraftKey(current) === unsignedDraftKey(before) &&
        (!current.ruleOptimization || current.ruleOptimization === before.ruleOptimization)
        ? { ...current, ruleOptimization: data } : current)
      // Persist the fresh result immediately so reopening the editor keeps it.
      const persistLatest = persistPolishRef.current
      if (unchanged && persistLatest) {
        try {
          const saved = await persistLatest({ ...ruleSnapshot.current, ruleOptimization: data })
          setOptimizationResult(current => current && current.status === 'complete' && current.rules === sent.rules
            ? { ...current, revision: saved.draftRevision } : current)
        } catch {
          // The polish result stays visible; the editor reports the save failure.
        }
      }
    } catch (error) {
      if (!signal.aborted) setOptimizationResult({ ...sent, status: 'error', error, pages })
    } finally {
      if (activePolish.current === controller) activePolish.current = undefined
    }
  }, [path, csrf, change])

  useEffect(() => () => activePolish.current?.abort(), [path])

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

  // 新建后跳转过来的页面：自动继续刚才点下的润色，只执行一次。
  const autoPolished = useRef(false)
  useEffect(() => {
    if (!autoPolish || autoPolished.current || !canPreview || draftRevision === 0) return
    autoPolished.current = true
    void polish(draftRevision, false)
  }, [autoPolish, canPreview, draftRevision, polish])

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

  return <div className="rule-flow">
    <Card icon={FilePenLine} title="规则草稿" actions={<>
      {!readOnly && <RuleDraftReuse base={base} path={path} config={config} change={change} empty={!drafts.logic.length && !drafts.style.length} />}
      {actions}
    </>}>
      {!readOnly && <details><summary>排序、分组与公式写法</summary><ul>
        <li>直接写想看的指标，例如「按品类统计成交额和购买人数」。效果预览会根据可用数据确定字段和统计口径。</li>
        <li>多字段排序可写「按金额降序，再按区域升序，只取前 10 条」。自定义顺序可写「按状态自定义顺序 [高、中、低] 排序」。</li>
        <li>「按区域、种类分组，统计金额合计与平均值，含各级小计和总计」会输出明细和汇总。仅需总计可写「统计全表的金额合计」。</li>
        <li>可写「按品类分组，统计客户去重计数、金额中位数、单价按销量加权平均」。跨源合计时，在分组规则前加「跨数据集」，并选择参与的数据集。</li>
        <li>命名公式可写「销售额 = 单价 * 数量」。按组计算占比用 SHARE(销售额, 区域)，移动平均用 MOVING_AVG(销售额, 3, 日期, 区域)。将函数赋给一个列名即可预览。</li>
        <li>分组后可写「只保留金额合计超过 10 万的组」或「按金额平均值降序，只取前 5 组」。</li>
      </ul></details>}
      <div className="adaptive-grid rule-configuration-groups" data-stacked={Math.abs(drafts.logic.length - drafts.style.length) > 1 || undefined}>
        <SceneAgentRules {...ruleProps} style={false} />
        <SceneAgentRules {...ruleProps} style />
      </div>
      {missingScope ? <Guidance tone="warning" className="spaced">请在对应草稿的作用范围中清除已移除的数据集。</Guidance>
        : active.length > 0 && !complete ? <Guidance className="spaced">填写所有启用的草稿后可润色规则。</Guidance>
        : stalePolish ? <Guidance tone="warning" className="spaced">草稿已修改，点击「重新润色」按新草稿生成规则。</Guidance>
        : optimization && draftsChangedSincePolish ? <Guidance className="spaced">草稿已修改，当前仍按上次润色结果执行；点击「重新润色」后按新草稿生成。</Guidance> : null}
    </Card>
    <div className="rule-flow-results" data-has-results={Boolean(optimization)} data-preview-collapsed={!previewOpen}>
      <Card icon={Sparkles} title="规则润色" className="rule-flow-optimized" actions={<>
        {optimization ? conflicted ? <Badge tone="warning">已润色 · 存在冲突</Badge>
          : allConflictsIgnored ? <Badge tone="success">已润色 · 冲突已放行</Badge>
          : <Badge tone="success">已润色</Badge>
          : usingDrafts ? <Badge tone="warning">按原草稿执行</Badge> : null}
        {!readOnly && <Button className="compact-button" busy={polishing} disabled={!polishable || polishing}
          tooltip={!complete ? '填写所有启用的草稿后可润色' : needsSave ? '将先保存草稿再润色' : undefined}
          onClick={() => void startPolish()}>{polishing ? '正在润色…' : optimization ? '重新润色' : '生成润色'}</Button>}
      </>}>
        {polishing && <PiAgentActivity key={settled.revision} pages={settled.pages} running task="润色" />}
        {usingDrafts && <Guidance><p role="status">润色未生成，效果预览与发布按原草稿执行，可稍后重新润色。</p></Guidance>}
        {settled?.status === 'fallback' && optimization && <Guidance><p role="status">本次重新润色未生成结果，已保留原有润色。</p></Guidance>}
        {settled?.status === 'error' && <PreviewProcessingNotice error={settled.error}
          fallback={optimization ? '本次重新润色未生成结果，已保留原有润色。' : '本次润色暂未生成，效果预览与发布按原草稿执行，可稍后重新润色。'} />}
        {optimization ? <>
          <RuleProducts base={base} fieldNames={fieldNames} value={optimization} names={datasetNames} labels={draftLabels}
            onEdit={readOnly || polishing ? undefined : operatorChains=>updateOptimization(curr=>({...curr,operatorChains}))}/>
          {optimization.summary?.trim() ? <>
            <RuleSummary text={optimization.summary} />
            {!!steps.length && <details className="rule-flow-disclosure">
              <summary>查看规则适用范围与指令微调</summary>
              <RuleSteps logicCards={optimization.logicCards} styleCards={optimization.styleCards} datasetNames={datasetNames}
                onEditCard={!readOnly ? (group, cardIdx, instruction) => updateOptimization(curr => ({
                  ...curr,
                  logicCards: group === 'logic' ? curr.logicCards.map((c, idx) => idx === cardIdx ? { ...c, instruction } : c) : curr.logicCards,
                  styleCards: group === 'style' ? curr.styleCards.map((c, idx) => idx === cardIdx ? { ...c, instruction } : c) : curr.styleCards,
                })) : undefined} />
            </details>}
          </> : steps.length > 0 && <RuleSteps logicCards={optimization.logicCards} styleCards={optimization.styleCards} datasetNames={datasetNames}
            onEditCard={!readOnly ? (group, cardIdx, instruction) => updateOptimization(curr => ({
              ...curr,
              logicCards: group === 'logic' ? curr.logicCards.map((c, idx) => idx === cardIdx ? { ...c, instruction } : c) : curr.logicCards,
              styleCards: group === 'style' ? curr.styleCards.map((c, idx) => idx === cardIdx ? { ...c, instruction } : c) : curr.styleCards,
            })) : undefined} />}
          {!!optimization.conflicts.length && <div className="rule-flow-conflicts spaced" role="status">
            <h3>规则冲突（{conflicted ? `${activeConflicts.length} 项待处理` : '已人工确认放行'}）</h3>
            <p>{conflicted
              ? '存在阻断发布的规则冲突。可修改草稿重新润色，或核实业务口径无冲突后点击「确认无冲突（放行发布）」。'
              : '全部冲突提示已由人工确认无冲突，现可直接发布版本（保存或发布时将持久化此确认状态）。'}</p>
            <ul className="rule-flow-notes">{optimization.conflicts.map((item, i) => <li key={i} style={item.ignored ? { opacity: 0.7 } : undefined}>
              <span style={item.ignored ? { textDecoration: 'line-through' } : undefined}>
                <strong>{item.sourceRuleIds.map(id => draftLabels.get(id) ?? id).join('、')}</strong> · {item.message}
              </span>
              {item.ignored && <> {' '}<Badge>已放行</Badge></>}
              {!readOnly && <> {' '}<Button className="compact-button" onClick={() => updateOptimization(curr => ({
                ...curr,
                conflicts: curr.conflicts.map((c, idx) => idx === i ? { ...c, ignored: !c.ignored } : c),
              }))}>{item.ignored ? '恢复冲突提示' : '确认无冲突（放行发布）'}</Button></>}
            </li>)}</ul>
          </div>}
          {(!!optimization.fieldNotes?.length || !!optimization.validationNotes?.length) &&
            <p className="muted spaced">以下为字段核对与校验参考意见，不阻断发布；如需采纳，请修改草稿、保存后重新润色。</p>}
          {!!optimization.fieldNotes?.length && <details className="rule-flow-disclosure">
            <summary>字段核对意见（{optimization.fieldNotes.length}）</summary>
            <ul className="rule-flow-notes">{optimization.fieldNotes.map((item, i) => <li key={i}>
              <strong>{item.sourceRuleIds.map(id => draftLabels.get(id) ?? id).join('、')}</strong>
              {!!item.datasetIds?.length && <> · {item.datasetIds.map(id => datasetNames.get(id) ?? id).join('、')}</>} · {item.message}
            </li>)}</ul>
          </details>}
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
          {!!optimization.validationNotes?.length && <details className="rule-flow-disclosure">
            <summary>校验意见（{optimization.validationNotes.length}）</summary>
            <ul className="rule-flow-notes">{optimization.validationNotes.map((note, index) => {
              let readable = note
              for (const [id, label] of draftLabels) {
                if (id) readable = readable.replaceAll(id, `「${label}」`)
              }
              for (const [id, name] of datasetNames) {
                if (id) readable = readable.replaceAll(id, `「${name}」`)
              }
              return <li key={index}>{readable}</li>
            })}</ul>
          </details>}
          {!optimization.summary?.trim() && !steps.length && !optimization.conflicts.length && <Empty>暂无已润色的规则。</Empty>}
        </> : !settled && <Empty>{!canPreview ? previewUnavailable ?? '当前账号无法润色此规则配置。'
          : missingScope ? '修正草稿的数据集范围后可润色规则。'
          : !active.length ? '填写规则草稿后，可点击「生成润色」。'
          : draftsEdited || stalePolish ? '草稿已修改，点击「生成润色」会先保存再润色。'
          : '尚未润色，效果预览与发布按原草稿执行。点击「生成润色」整理规则。'}</Empty>}
        {settled && settled.status !== 'running' && settled.pages.length > 0 &&
          <details className="rule-flow-disclosure"><summary>查看本次润色进度</summary>
            <div className="rule-disclosure-content"><PiAgentActivity key={settled.revision} pages={settled.pages} running={false} task="润色" /></div>
          </details>}
      </Card>
      <Card icon={ChartNoAxesCombined} title="效果预览" className="rule-flow-preview" actions={<>
        {!readOnly && canPreview && <Button primary={!previewHistory} className="compact-button" busy={previewRunning}
          disabled={!previewInput || previewRunning || !datasets.some(dataset => dataset.tableId)}
          tooltip={draftsEdited || stalePolish || draftRevision === 0 ? '保存草稿后可生成预览' : !complete ? '请先补全已启用的规则草稿' : undefined}
          onClick={() => {
            if (!previewInput) return
            setPreviewOpen(true)
            setPreviewRun({ id: nextPreviewRunId.current++, input: previewInput, refresh: Boolean(previewHistory) })
          }}>
          {previewRunning ? '正在生成…' : previewHistory ? '重新生成预览' : '生成预览'}
        </Button>}
        {(previewOpen || previewHistory) && <Button className="compact-button"
          aria-expanded={previewOpen} aria-controls={previewId} disabled={!canPreview}
          onClick={() => setPreviewOpen(open => !open)}>
          {previewOpen ? '收起预览' : '查看历史预览'}<ChevronDown size={16} aria-hidden="true" />
        </Button>}
      </>}>
        {(canPreview && (previewDeclarations.length > 0 || canChooseBoundBasis)) && <div className="fields spaced">
          <ParameterInputs declarations={previewDeclarations} values={previewParamValues} setValues={setPreviewParamValues}>
            {canChooseBoundBasis && <Select label="预览数据基准" value={previewBasis}
              onChange={event => setPreviewBasis(event.target.value as 'bound' | 'draft')}>
              <option value="draft">分析单元最新保存草稿</option>
              <option value="bound">所绑发布版本（v{boundUnitVersion}，与发布一致）</option>
            </Select>}
          </ParameterInputs>
          {parsedPreviewParams.error && <Guidance tone="warning">{parsedPreviewParams.error}</Guidance>}
        </div>}
        {!canPreview && <Empty>{previewUnavailable ?? '当前账号没有此分析单元的预览权限。'}</Empty>}
        {canPreview && !previewOpen && !previewHistoryLoading && !previewHistory && <Empty>尚未生成效果预览，点击「生成预览」开始生成。</Empty>}
        {canPreview && previewHistoryLoading && !previewOpen && <Loading label="正在读取历史预览" />}
        <div id={previewId} hidden={!previewOpen}>
          {(previewOpen || previewHistory || previewRun) && <>
            <small>{useBoundUnitInPreview
              ? `预览基于所绑分析单元发布版本 v${boundUnitVersion} 的全量数据（与发布后运行基准一致）。`
              : '预览基于分析单元最新保存草稿的全量数据，无需先发布分析单元；也可在上方切换为所绑发布版本。'}</small>
            {previewHistory && (draftsEdited || stalePolish || (previewHistory.meta?.draftRevision && previewHistory.meta.draftRevision !== draftRevision)) && !previewRunning &&
              <Guidance className="spaced">当前展示的是上次生成的历史预览；规则草稿已有变更，保存后可点击「重新生成预览」更新。</Guidance>}
            {optimization && datasets.length > 0 &&
              <ConclusionRuleScopes optimization={optimization} datasets={datasets} datasetNames={datasetNames} />}
            {!datasets.length && !previewHistory ? <Empty>当前分析单元还没有数据集。</Empty>
              : missingScope && !previewHistory ? <Empty>请先修正规则草稿引用的数据集。</Empty>
              : !previewInput && !previewHistory && settled?.status === 'error' ? <PreviewProcessingNotice error={settled.error} fallback="当前无法预览规则。" />
              : !previewInput && !previewHistory && polishing ? <Loading label="正在润色规则，完成后可生成预览" />
              : !previewInput && !previewHistory ? <Empty>{!active.length ? '添加规则后可预览结论。'
                : !complete ? '请先补全已启用的规则草稿。'
                : draftsEdited || stalePolish || draftRevision === 0 ? '保存草稿后可预览结论。'
                : '正在准备规则预览。'}</Empty>
              : <RuleEffectResults path={path} csrf={csrf}
                history={previewHistory}
                historyLoading={previewHistoryLoading}
                runRequest={previewRun}
                onRunningChange={setPreviewRunning}
                onComplete={(data, generatedAt) => setPreviewHistory({ data, generatedAt, meta: { draftRevision } })}
                datasets={datasets.map(dataset => ({
                  id: dataset.datasetId, name: datasetNames.get(dataset.datasetId) ?? dataset.datasetId,
                  status: !dataset.tableId ? 'unconfigured' : 'ready',
                }))} />}
          </>}
        </div>
      </Card>
    </div>
  </div>
}
