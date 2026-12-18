import { Plus, Trash2 } from 'lucide-react'
import { useId, useState, type ReactNode } from 'react'
import { Badge, Button, Card, Empty, Guidance, OrderButtons, Select, TableScroll, numericColumn } from './ui'

/** 统一入参，与自订算子的参数声明相同。 */
export type InputParameter = { name: string; type: 'field' | 'text' | 'number' | 'boolean' | 'date'; required?: boolean; default?: unknown; description?: string }
/** 可以放进组合算子的已发布自订算子版本。 */
export type ComposableOperator = { code: string; name: string; version?: number; description?: string; output?: string; parameters?: InputParameter[] }
/** 一个步骤，结构与分析单元的加工步骤相同；取值中以 {input:名称} 引用统一入参。 */
export type FlowStep = Record<string, unknown>
/** 测试时一步的结果。 */
export type StepTrace = { index: number; name: string; inputRows: number; outputRows: number; columns: { name: string; type: string }[]; rows: unknown[][]; changes: { added: string[]; removed: string[] } }

type Item = Record<string, unknown>
type Slot = 'field' | 'name' | 'number' | 'boolean' | 'date' | 'value' | 'copy' | 'expr'

const stepNames: Record<string, string> = {
  filter: '筛选', derive: '派生字段', aggregate: '分组汇总', sort: '排序', select: '选取字段', limit: '取前几行', window: '窗口计算', compare_period: '同比环比', pivot: '行转列',
}
const compareNames: Record<string, string> = {
  eq: '等于', ne: '不等于', gt: '大于', gte: '大于等于', lt: '小于', lte: '小于等于', contains: '包含', not_contains: '不包含',
  starts_with: '开头是', ends_with: '结尾是', is_null: '为空', is_not_null: '不为空',
}
const metricNames: Record<string, string> = { sum: '加总', count: '计数', avg: '平均值', min: '最小值', max: '最大值', median: '中位数', count_distinct: '去重计数', ratio_of_sums: '整体比率' }
const windowNames: Record<string, string> = {
  row_number: '编号', rank: '名次（并列后跳过）', dense_rank: '名次（并列不跳过）', cumsum: '累计', share: '占比', lag: '前面第几行', lead: '后面第几行',
  partition_sum: '组内合计', partition_avg: '组内平均', partition_min: '组内最小', partition_max: '组内最大', partition_count: '组内行数', run_id: '连续段编号', run_length: '连续段行数',
}
/** 不需要选择字段的窗口函数。 */
const windowWithoutField = ['row_number', 'rank', 'dense_rank', 'partition_count']
/** 新增步骤时的初始内容。 */
const blankSteps: Record<string, () => FlowStep> = {
  filter: () => ({ op: 'filter', conditions: [{ field: '', op: 'eq', value: '' }] }),
  derive: () => ({ op: 'derive', field: '', expr: '' }),
  aggregate: () => ({ op: 'aggregate', groupBy: [''], metrics: [{ op: 'sum', field: '', alias: '' }] }),
  sort: () => ({ op: 'sort', orderBy: [{ field: '', direction: 'desc' }] }),
  select: () => ({ op: 'select', fields: [''] }),
  limit: () => ({ op: 'limit', count: 10 }),
  window: () => ({ op: 'window', partitionBy: [], orderBy: [{ field: '', direction: 'desc' }], windows: [{ fn: 'row_number', alias: '' }] }),
  compare_period: () => ({ op: 'compare_period', period: '', mode: 'mom', partitionBy: [], fields: [''] }),
  pivot: () => ({ op: 'pivot', groupBy: [''], field: '', metrics: [{ op: 'sum', field: '' }] }),
}

const reference = (name: string) => `{input:${name}}`
const referenced = (value: unknown) => typeof value === 'string' ? /^\{input:([^{}]+)\}$/.exec(value.trim())?.[1] : undefined
const text = (value: unknown) => value === undefined || value === null ? '' : String(value)
const list = (value: unknown): unknown[] => Array.isArray(value) ? value : []
const items = (value: unknown) => list(value) as Item[]

/** 在整个步骤中改名：入参改名后，各步骤的引用一并更新。 */
export function renameInput(flow: FlowStep[], from: string, to: string): FlowStep[] {
  return JSON.parse(JSON.stringify(flow).replaceAll(JSON.stringify(reference(from)).slice(1, -1), JSON.stringify(reference(to)).slice(1, -1))) as FlowStep[]
}

/** 一个入参用在哪些步骤，返回从 1 开始的步骤序号。 */
export function inputUses(flow: FlowStep[], name: string): number[] {
  const mark = JSON.stringify(reference(name)).slice(1, -1)
  return flow.flatMap((step, index) => JSON.stringify(step).includes(mark) ? [index + 1] : [])
}

/** 去掉没有填写的可选内容，空白的条目不提交给服务端。 */
export function cleanFlow(flow: FlowStep[]): FlowStep[] {
  const blank = (value: unknown) => value === undefined || value === null || value === '' || Array.isArray(value) && !value.length
  const clean = (value: unknown): unknown => Array.isArray(value) ? value.map(clean).filter(item => !blank(item))
    : value && typeof value === 'object' ? Object.fromEntries(Object.entries(value).map(([key, item]) => [key, clean(item)]).filter(([, item]) => !blank(item))) : value
  return flow.map(step => clean(step) as FlowStep)
}

/** 前面步骤产生的字段。自订算子新增的字段无法从定义推出，取自最近一次测试。 */
function producedFields(flow: FlowStep[], until: number, traces: StepTrace[]): string[] {
  const out: string[] = []
  flow.slice(0, until).forEach((step, index) => {
    if (step.op === 'derive') out.push(text(step.field))
    if (step.op === 'aggregate') out.push(...items(step.metrics).map(item => text(item.alias)))
    if (step.op === 'window') out.push(...items(step.windows).map(item => text(item.alias)))
    if (step.op === 'compare_period') for (const field of list(step.fields)) out.push(...(step.mode === 'yoy' ? ['_同期', '_同比'] : ['_上期', '_环比']).map(suffix => text(field) + suffix))
    if (step.op === 'custom' || step.op === 'pivot') out.push(...traces.find(trace => trace.index === index + 1)?.changes.added ?? [])
  })
  return [...new Set(out.filter(Boolean))]
}

/** 取值的显示文字：入参引用显示为「入参名」。 */
function shown(value: string) {
  return value.replace(/\{input:([^{}]+)\}/g, '「$1」')
}

/** 编辑一个步骤时可以选用的内容。 */
type Scope = { inputs: InputParameter[]; produced: string[] }

/** 入参类型能否用在某个位置，与服务端 inputFits 一致。 */
function fits(slot: Slot, type: InputParameter['type']) {
  if (slot === 'field') return type === 'field'
  if (slot === 'number' || slot === 'boolean' || slot === 'date') return type === slot
  if (slot === 'name') return type !== 'boolean'
  return slot !== 'value' || type !== 'field'
}

/** 选择字段：来自字段类型的入参，或前面步骤产生的字段。 */
function FieldPick({ label, value, scope, change, optional }: { label: string; value: unknown; scope: Scope; change: (value: string) => void; optional?: boolean }) {
  const current = text(value)
  const inputs = scope.inputs.filter(item => item.name && item.type === 'field')
  const known = !current || inputs.some(item => reference(item.name) === current) || scope.produced.includes(current)
  return <Select label={label} value={current} onChange={event => change(event.target.value)}>
    <option value="">{optional ? '不选' : '选择字段'}</option>
    {inputs.length > 0 && <optgroup label="统一入参">{inputs.map(item => <option key={item.name} value={reference(item.name)}>{item.name}</option>)}</optgroup>}
    {scope.produced.length > 0 && <optgroup label="前面步骤产生的字段">{scope.produced.map(name => <option key={name} value={name}>{shown(name)}</option>)}</optgroup>}
    {!known && <option value={current}>{shown(current)}（未找到）</option>}
  </Select>
}

/** 选择或填写一个取值：可以是类型相符的入参，也可以是固定值。 */
function ValuePick({ label, value, slot, scope, change, placeholder }: { label: string; value: unknown; slot: Slot; scope: Scope; change: (value: unknown) => void; placeholder?: string }) {
  const id = useId()
  const inputs = scope.inputs.filter(item => item.name && fits(slot, item.type))
  const name = referenced(value)
  const fixed = (next: string) => change(slot === 'number' && next.trim() && Number.isFinite(Number(next)) ? Number(next) : slot === 'boolean' ? next === 'true' : next)
  return <div className="field composite-value" role="group" aria-labelledby={id}><span className="field-label" id={id}>{label}</span>
    <div><select aria-label={label + '的来源'} value={name ?? ''} onChange={event => change(event.target.value ? reference(event.target.value) : '')}>
      <option value="">固定值</option>{inputs.map(item => <option key={item.name} value={item.name}>入参 · {item.name}</option>)}
      {name && !inputs.some(item => item.name === name) && <option value={name}>入参 · {name}（未找到）</option>}</select>
    {name === undefined && (slot === 'boolean'
      ? <select aria-label={label} value={text(value)} onChange={event => fixed(event.target.value)}><option value="">未填写</option><option value="true">是</option><option value="false">否</option></select>
      : <input aria-label={label} type={slot === 'date' ? 'date' : 'text'} inputMode={slot === 'number' ? 'decimal' : undefined} placeholder={placeholder} value={text(value)} onChange={event => fixed(event.target.value)} />)}</div></div>
}

/** 可增减的一组条目，每项一行。 */
function Rows({ label, value, add, change, children, min = 1 }: { label: string; value: unknown[]; add: () => unknown; change: (value: unknown[]) => void; children: (item: unknown, update: (item: unknown) => void, index: number) => ReactNode; min?: number }) {
  return <div className="composite-rows" role="group" aria-label={label}>
    {value.map((item, index) => <div className="hub-line" key={index}>
      {children(item, next => change(value.map((old, position) => position === index ? next : old)), index)}
      {value.length > min && <Button className="icon-button" aria-label={`移除${label} ${index + 1}`} onClick={() => change(value.filter((_, position) => position !== index))}><Trash2 size={16} aria-hidden="true" /></Button>}
    </div>)}
    <div><Button className="compact-button" onClick={() => change([...value, add()])}><Plus size={14} aria-hidden="true" />添加{label}</Button></div>
  </div>
}

/** 一组筛选条件；表达式条件以文字编辑。 */
function Conditions({ value, scope, change }: { value: Item[]; scope: Scope; change: (value: Item[]) => void }) {
  return <Rows label="条件" value={value} add={() => ({ field: '', op: 'eq', value: '' })} change={next => change(next as Item[])}>{(raw, update) => {
    const item = raw as Item
    if (typeof item.expr === 'string') return <Expression label="条件表达式" value={item.expr} scope={scope} change={expr => update({ expr })} />
    return <>
      <FieldPick label="字段" value={item.field} scope={scope} change={field => update({ ...item, field })} />
      <Select label="比较" value={text(item.op)} onChange={event => update({ ...item, op: event.target.value })}>{Object.entries(compareNames).map(([key, name]) => <option key={key} value={key}>{name}</option>)}
        {!(text(item.op) in compareNames) && <option value={text(item.op)}>{text(item.op)}</option>}</Select>
      {!['is_null', 'is_not_null'].includes(text(item.op)) && <ValuePick label="比较值" slot="value" value={Array.isArray(item.value) ? item.value.join('、') : item.value} scope={scope} change={next => update({ ...item, value: next })} />}
    </>
  }}</Rows>
}

/** 表达式输入，可把入参与前面步骤的字段插入到末尾。 */
function Expression({ label, value, scope, change }: { label: string; value: string; scope: Scope; change: (value: string) => void }) {
  return <div className="composite-expression"><label className="field"><span className="field-label">{label}</span>
    <input value={value} spellCheck={false} placeholder="例如 {input:应收金额} - {input:优惠金额}" onChange={event => change(event.target.value)} /></label>
    <div className="actions" role="group" aria-label="插入">{scope.inputs.filter(item => item.name).map(item => <Button key={item.name} className="compact-button" onClick={() => change(value + reference(item.name))}>{item.name}</Button>)}
      {scope.produced.map(name => <Button key={name} className="compact-button" onClick={() => change(value + `{${name}}`)}>{shown(name)}</Button>)}</div></div>
}

/** 排序依据，排序与窗口计算共用。 */
function Orders({ value, scope, change, min }: { value: Item[]; scope: Scope; change: (value: Item[]) => void; min?: number }) {
  return <Rows label="排序依据" min={min} value={value} add={() => ({ field: '', direction: 'desc' })} change={next => change(next as Item[])}>{(raw, update) => {
    const item = raw as Item
    return <><FieldPick label="字段" value={item.field} scope={scope} change={field => update({ ...item, field })} />
      <Select label="方向" value={text(item.direction) || 'asc'} onChange={event => update({ ...item, direction: event.target.value })}><option value="desc">从大到小</option><option value="asc">从小到大</option></Select></>
  }}</Rows>
}

/** 一组字段。 */
function Fields({ label, value, scope, change, min }: { label: string; value: unknown; scope: Scope; change: (value: unknown[]) => void; min?: number }) {
  return <Rows label={label} min={min} value={list(value)} add={() => ''} change={change}>{(item, update, index) => <FieldPick label={`${label} ${index + 1}`} value={item} scope={scope} change={update} />}</Rows>
}

/** 汇总指标。 */
function Metrics({ value, scope, change, single }: { value: Item[]; scope: Scope; change: (value: Item[]) => void; single?: boolean }) {
  const row = (raw: unknown, update: (item: unknown) => void) => {
    const item = raw as Item
    return <><Select label="汇总方式" value={text(item.op)} onChange={event => update({ ...item, op: event.target.value })}>{Object.entries(metricNames).filter(([key]) => !single || key !== 'ratio_of_sums').map(([key, name]) => <option key={key} value={key}>{name}</option>)}</Select>
      <FieldPick label={item.op === 'ratio_of_sums' ? '分子字段' : '字段'} optional={item.op === 'count'} value={item.field} scope={scope} change={field => update({ ...item, field })} />
      {item.op === 'ratio_of_sums' && <><FieldPick label="分母字段" value={item.denominator} scope={scope} change={denominator => update({ ...item, denominator })} />
        <ValuePick label="倍数" slot="number" value={item.scale} scope={scope} placeholder="百分比填 100" change={scale => update({ ...item, scale })} /></>}
      {!single && <ValuePick label="结果字段名称" slot="name" value={item.alias} scope={scope} change={alias => update({ ...item, alias })} />}</>
  }
  if (single) return <div className="hub-line">{row(value[0] ?? { op: 'sum' }, item => change([item as Item]))}</div>
  return <Rows label="指标" value={value} add={() => ({ op: 'sum', field: '', alias: '' })} change={next => change(next as Item[])}>{row}</Rows>
}

/** 按步骤类型显示对应的设置项。 */
function StepForm({ step, operator, scope, change }: { step: FlowStep; operator?: ComposableOperator; scope: Scope; change: (step: FlowStep) => void }) {
  const patch = (next: FlowStep) => change({ ...step, ...next })
  switch (step.op) {
    case 'filter': return <>
      {items(step.conditions).length > 1 && <div className="hub-line"><Select label="多个条件" value={text(step.match) || 'all'} onChange={event => patch({ match: event.target.value })}><option value="all">全部满足</option><option value="any">满足任一</option></Select></div>}
      <Conditions value={items(step.conditions)} scope={scope} change={conditions => patch({ conditions })} /></>
    case 'derive': return <>
      <div className="hub-line"><ValuePick label="新字段名称" slot="name" value={step.field} scope={scope} change={field => patch({ field })} />
        <Select label="计算方式" value={step.cases ? 'cases' : 'expr'} onChange={event => change(event.target.value === 'cases'
          ? { op: 'derive', field: step.field, cases: [{ when: [{ field: '', op: 'gte', value: '' }], value: '' }], default: '' } : { op: 'derive', field: step.field, expr: '' })}>
          <option value="expr">公式</option><option value="cases">按条件分类</option></Select></div>
      {step.cases ? <><Rows label="分类" value={items(step.cases)} add={() => ({ when: [{ field: '', op: 'gte', value: '' }], value: '' })} change={cases => patch({ cases })}>{(raw, update) => {
        const item = raw as Item
        return <div className="composite-case"><Conditions value={items(item.when)} scope={scope} change={when => update({ ...item, when })} />
          <div className="hub-line"><ValuePick label="满足时的取值" slot="copy" value={item.value} scope={scope} change={value => update({ ...item, value })} /></div></div>
      }}</Rows><div className="hub-line"><ValuePick label="都不满足时的取值" slot="copy" value={step.default} scope={scope} change={value => patch({ default: value })} /></div></>
        : <Expression label="公式" value={text(step.expr)} scope={scope} change={expr => patch({ expr })} />}</>
    case 'aggregate': return <><Fields label="分组字段" min={0} value={step.groupBy} scope={scope} change={groupBy => patch({ groupBy })} />
      <Metrics value={items(step.metrics)} scope={scope} change={metrics => patch({ metrics })} /></>
    case 'sort': return <Orders value={items(step.orderBy)} scope={scope} change={orderBy => patch({ orderBy })} />
    case 'select': return <Fields label="保留字段" value={step.fields} scope={scope} change={fields => patch({ fields })} />
    case 'limit': return <div className="hub-line"><ValuePick label="保留前几行" slot="number" value={step.count} scope={scope} change={count => patch({ count })} /></div>
    case 'window': return <><Fields label="分组字段" min={0} value={step.partitionBy} scope={scope} change={partitionBy => patch({ partitionBy })} />
      <Orders min={0} value={items(step.orderBy)} scope={scope} change={orderBy => patch({ orderBy })} />
      <Rows label="窗口结果" value={items(step.windows)} add={() => ({ fn: 'row_number', alias: '' })} change={windows => patch({ windows })}>{(raw, update) => {
        const item = raw as Item, fn = text(item.fn)
        return <><Select label="计算" value={fn} onChange={event => update({ fn: event.target.value, alias: item.alias, ...(windowWithoutField.includes(event.target.value) ? {} : { field: item.field ?? '' }) })}>{Object.entries(windowNames).map(([key, name]) => <option key={key} value={key}>{name}</option>)}</Select>
          {!windowWithoutField.includes(fn) && <FieldPick label="字段" value={item.field} scope={scope} change={field => update({ ...item, field })} />}
          {(fn === 'lag' || fn === 'lead') && <ValuePick label="行数" slot="number" value={item.offset} scope={scope} placeholder="1" change={offset => update({ ...item, offset })} />}
          <ValuePick label="结果字段名称" slot="name" value={item.alias} scope={scope} change={alias => update({ ...item, alias })} /></>
      }}</Rows></>
    case 'compare_period': return <><div className="hub-line"><FieldPick label="期间字段" value={step.period} scope={scope} change={period => patch({ period })} />
      <Select label="比较方式" value={text(step.mode) || 'mom'} onChange={event => patch({ mode: event.target.value })}><option value="mom">环比（上一期）</option><option value="yoy">同比（上年同期）</option></Select></div>
      <Fields label="对象字段" min={0} value={step.partitionBy} scope={scope} change={partitionBy => patch({ partitionBy })} />
      <Fields label="比较字段" value={step.fields} scope={scope} change={fields => patch({ fields })} /></>
    case 'pivot': return <><Fields label="分组字段" value={step.groupBy} scope={scope} change={groupBy => patch({ groupBy })} />
      <div className="hub-line"><FieldPick label="展开为列的字段" value={step.field} scope={scope} change={field => patch({ field })} /></div>
      <Metrics single value={items(step.metrics)} scope={scope} change={metrics => patch({ metrics })} /></>
    case 'custom': {
      const args = (step.args ?? {}) as Item
      const set = (name: string, value: unknown) => patch({ args: { ...args, [name]: value } })
      if (!operator) return <Guidance tone="warning">所选的算子版本不存在或已停用，请删除此步骤或重新选择。</Guidance>
      if (!operator.parameters?.length) return <p className="muted">这个算子不需要参数。</p>
      return <div className="hub-line">{operator.parameters.map(item => item.type === 'field'
        ? <FieldPick key={item.name} label={item.name} optional={!item.required} value={args[item.name]} scope={scope} change={value => set(item.name, value)} />
        : <ValuePick key={item.name} label={item.name} slot={item.type === 'text' ? 'name' : item.type} value={args[item.name]} scope={scope}
          placeholder={item.default === undefined || item.default === null ? item.description : '默认 ' + String(item.default)} change={value => set(item.name, value)} />)}</div>
    }
  }
  return <Guidance tone="warning">无法编辑这种步骤，请删除后重新添加。</Guidance>
}

/** 步骤编辑：按顺序列出各步骤，可增删与调整顺序；测试后显示每一步的行数。 */
export function CompositeSteps({ flow, inputs, operators, sealed, traces, failed, change }: {
  flow: FlowStep[]; inputs: InputParameter[]; operators: ComposableOperator[]
  /** 当前定义已封存的算子，用于显示已不是最新的版本。 */
  sealed: ComposableOperator[]
  traces: StepTrace[]
  /** 测试未通过时出错的步骤序号。 */
  failed?: number
  change: (flow: FlowStep[]) => void
}) {
  const [adding, setAdding] = useState('filter')
  const latest = operators.filter(item => !operators.some(other => other.code === item.code && (other.version ?? 0) > (item.version ?? 0)))
  const find = (step: FlowStep) => [...operators, ...sealed].find(item => item.code === step.operator && item.version === step.version)
  const replace = (index: number, step: FlowStep) => change(flow.map((old, position) => position === index ? step : old))
  function add() {
    const operator = latest.find(item => 'custom:' + item.code === adding)
    change([...flow, operator ? { op: 'custom', operator: operator.code, version: operator.version, args: {} } : blankSteps[adding]()])
  }
  return <Card title="步骤" help="按顺序执行 2 至 8 步，每步处理上一步的全部行。取值可以来自统一入参、前面步骤产生的字段或固定值；输入数据的字段必须通过「字段」类型的入参传入。组合算子只处理传入的这份数据，不能关联其他数据集。">
    <div className="hub-stack">
      {flow.length ? <ol className="composite-steps">{flow.map((step, index) => {
        const operator = step.op === 'custom' ? find(step) : undefined
        const newer = operator && latest.find(item => item.code === operator.code && item.version !== operator.version)
        const trace = traces.find(item => item.index === index + 1)
        return <li key={index} data-failed={failed === index + 1 || undefined} aria-label={`步骤 ${index + 1}`}>
          <header><b aria-hidden="true">{index + 1}</b><h3>{step.op === 'custom' ? operator?.name ?? text(step.operator) : stepNames[text(step.op)] ?? text(step.op)}</h3>
            <Badge>{step.op === 'custom' ? `自订算子 v${text(step.version)}` : '内置'}</Badge>
            {trace && <small>{trace.inputRows} → {trace.outputRows} 行</small>}
            {newer && <Button className="compact-button" onClick={() => replace(index, { ...step, version: newer.version })}>改用 v{newer.version}</Button>}
            <span className="composite-tools"><OrderButtons name={`步骤 ${index + 1}`} index={index} length={flow.length} move={(from, to) => { const next = [...flow]; next.splice(to, 0, ...next.splice(from, 1)); change(next) }} />
              <Button className="icon-button" aria-label={`移除步骤 ${index + 1}`} onClick={() => change(flow.filter((_, position) => position !== index))}><Trash2 size={16} aria-hidden="true" /></Button></span></header>
          {operator?.description && <p className="muted">{operator.description}</p>}
          <StepForm step={step} operator={operator} scope={{ inputs, produced: producedFields(flow, index, traces) }} change={next => replace(index, next)} />
        </li>
      })}</ol> : <Empty>还没有步骤。先添加统一入参，再从下方选择算子；也可以向右侧的 Agent 说明要做什么。</Empty>}
      <div className="hub-line composite-add"><Select label="添加算子" value={adding} onChange={event => setAdding(event.target.value)}>
        <optgroup label="内置算子">{Object.entries(stepNames).map(([key, name]) => <option key={key} value={key}>{name}</option>)}</optgroup>
        {latest.length > 0 && <optgroup label="自订算子">{latest.map(item => <option key={item.code} value={'custom:' + item.code}>{item.name} v{item.version}</option>)}</optgroup>}</Select>
        <Button disabled={flow.length >= 8} onClick={add}><Plus size={16} aria-hidden="true" />添加到末尾</Button></div>
    </div>
  </Card>
}

/** 测试时每一步的输出，便于找出从哪一步开始不符合预期。 */
export function StepResults({ steps }: { steps: StepTrace[] }) {
  if (!steps.length) return null
  return <div className="composite-results" role="region" aria-label="逐步结果">{steps.map(step => <details key={step.index}>
    <summary>第 {step.index} 步 · {step.name}：{step.inputRows} → {step.outputRows} 行{step.changes.added.length ? '，新增 ' + step.changes.added.join('、') : ''}</summary>
    <TableScroll label={`第 ${step.index} 步的输出`}><table><thead><tr>{step.columns.map(column => <th scope="col" key={column.name} className={numericColumn(column.type)}>{column.name}</th>)}</tr></thead>
      <tbody>{step.rows.map((row, index) => <tr key={index}>{row.map((cell, position) => <td key={position} className={numericColumn(step.columns[position]?.type)}>{cell === null || cell === undefined ? '—' : String(cell)}</td>)}</tr>)}</tbody></table></TableScroll>
    {step.outputRows > step.rows.length && <small>只显示前 {step.rows.length} 行。</small>}
  </details>)}</div>
}
