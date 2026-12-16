import { useRef, useState } from 'react'
import { ArrowRight, Plus, X } from 'lucide-react'
import type { JsonObject } from './api'
import { Button } from './ui'
import { OperatorChainEditor, type OperatorEntry } from './OperatorChainEditor'

/** 只展示本次有权使用的业务字段与执行路径，修改请求只携带选中的逻辑引用。 */
type Definition = { name: string; code: string; version: number; unit?: string }
export type OperatorPlan = import('./ChainParameters').ChainDictionary & {
  format: string; nodes: number; shared: number; changes?: string[] | null
  catalog: Definition[]; library: OperatorEntry[]; draft?: Definition | null
  metrics: {
    name: string; expression: string; steps: string[]; chain?: string[] | null; monthly: boolean; relational?:boolean; unit: string
    inputs: { id: string; name: string; route: string; steps: string[]; fields: { id: string; name: string; type: string }[] }[]
  }[]
}

const operations = {
  threshold: '分级提示', filter: '汇总前过滤明细', having: '汇总后筛选', sort: '按原值排序',
  rank: '并列排名', denseRank:'连续并列排名',offset:'每期跳过行', rowNumber: '连续编号', limit: '每期取前几项', distinct: '结果去重', lag: '取前期值', lead: '取后期值',
  latest: '只看最新月', compute: '数值公式', agent: '由 Agent 设计新算子', use: '使用已发布算子',
}
const comparisons = { gt: '大于', gte: '不低于', lt: '小于', lte: '不高于', eq: '等于', ne: '不等于' }

/** 同一候选内选择要改动的指标。换候选后父组件重建表单，避免沿用上个分支的字段。 */
export function OperatorReview({ plan, disabled, onApply, onUndo, onRetire, active, editing, onEditing, error }: {
  plan: OperatorPlan; disabled: boolean; onApply: (edit: JsonObject) => void; onUndo?: () => void
  onRetire: (ref: JsonObject) => void; active: number
  editing?: number; onEditing: (index?: number) => void; error: unknown
}) {
  const [metric, setMetric] = useState(Math.min(active, plan.metrics.length - 1))
  const editor = useRef<HTMLDetailsElement>(null)
  const [position, setPosition] = useState('')
  const [expression, setExpression] = useState('')
  const [name, setName] = useState('')
  const [code, setCode] = useState('')
  const [instruction, setInstruction] = useState('')
  const [reference, setReference] = useState('')
  const [op, setOp] = useState('threshold')
  const [scope, setScope] = useState('one')
  const [label, setLabel] = useState('')
  const [side, setSide] = useState(0)
  const [field, setField] = useState('')
  const [order, setOrder] = useState('asc')
  const [n, setN] = useState('5')
  const [ties, setTies] = useState(false)
  const [compare, setCompare] = useState('gt')
  const [value, setValue] = useState('')
  const [notice, setNotice] = useState('')
  const [tone, setTone] = useState('warning')
  const locked = disabled || editing !== undefined
  const selected = plan.metrics[metric]
  const available = plan.catalog.filter(item => (item.unit ?? '') === selected.unit)
  const published = available.find(item => item.code + '@' + item.version === reference)
  const input = selected.inputs[side]
  const filter = op === 'filter'
  const condition = filter || op === 'threshold' || op === 'having'
  const sorted = ['rank','denseRank', 'sort', 'rowNumber'].includes(op)
  const offset = op === 'offset'|| op === 'lag' || op === 'lead'
  const limit = op === 'limit'
  const countOK = Number.isInteger(Number(n)) && Number(n) >= 1 && Number(n) <= (limit || op==='offset' ? 500 : 120)
  const valid = (op !== 'agent' || name.trim() && /^[a-z][a-z0-9_]{2,47}$/.test(code) && instruction.trim()) &&
    (op !== 'use' || published) && (op !== 'compute' || expression.trim()) &&
    (scope !== 'fork' || label.trim()) && (!filter || field) && (!condition || value.trim()) &&
    (op !== 'threshold' || notice.trim()) && (!(limit || offset) || countOK)

  /** 在选定的输出后插入一步，切换分支时清空专属参数。 */
  function selectBranch(index: number, at = '') {
    setMetric(index); setSide(0); setField(''); setScope('one'); setOp('threshold'); setPosition(at)
    setReference(''); setValue('')
    if (editor.current) {
      editor.current.open = true
      editor.current.scrollIntoView({ block: 'nearest' })
    }
  }

  /** 仅发送当前步骤允许的参数，隐藏的控件不参与提交。 */
  function apply() {
    if (!valid || locked) return
    const edit = { metric, ...(scope === 'fork' ? { fork: label.trim() } : {}),
      ...(!filter && position !== '' ? { at: Number(position) } : {}) }
    if (op === 'agent') {
      onApply({ ...edit, agent: { code, name: name.trim(), instruction: instruction.trim() } })
      return
    }
    if (op === 'use' && published) {
      onApply({ ...edit, use: { code: published.code, version: published.version } })
      return
    }
    if (filter) {
      onApply({ ...edit, side, shared: scope === 'shared', filter: { field, op: compare, value } })
      return
    }
    const step = { op, ...(op === 'compute' ? { expression: expression.trim() } : {}), ...(condition ? { compare, value: value.trim() } : {}),
      ...(op === 'threshold' ? { notice: notice.trim(), tone } : {}), ...(sorted ? { order } : {}),
      ...(offset || limit ? { n: Number(n) } : {}), ...(limit ? { ties } : {}) }
    onApply({ ...edit, step })
  }

  return <section className="operator-plan" aria-label="计算步骤">
    <header><h4>计算步骤</h4><span>{plan.nodes} 个步骤 · {plan.shared} 处共用</span></header>
    {plan.metrics.map((item, index) => <div className="operator-branch" key={index}>
      <div className="chain-heading">
        <strong>{item.name}</strong>
        {editing !== index && <Button type="button" disabled={locked || !!plan.draft} onClick={() => onEditing(index)}>编辑算子链</Button>}
      </div>
      {editing === index ? <OperatorChainEditor dictionary={plan} metric={item} library={plan.library} error={error} disabled={disabled}
        onCancel={() => onEditing()} onApply={edit => onApply({ metric: index, ...edit })} /> :
        <code className="chain-expression">{item.expression}</code>}
      {item.inputs.map((src, i) => <small key={i}>{src.name} · {src.route} · {src.steps.join(' → ')}</small>)}
      <ol aria-label={item.name + '算子链'}>
        {item.steps.map((step, i) => <li key={i}>{i > 0 && <ArrowRight aria-hidden size={14} />}<span>{step}</span></li>)}
        {item.chain?.map((step, i) => <li key={'step' + i}>
          <ArrowRight aria-hidden size={14} /><span className="operator-link">{step}
            <button type="button" disabled={locked} title="移除步骤" aria-label={'移除第 ' + (i + 1) + ' 步'} onClick={() => onApply({ metric: index, remove: i })}><X size={16} aria-hidden /></button>
          </span>
        </li>)}
        <li><button type="button" disabled={locked} className="operator-add" aria-label={'在' + item.name + '后串接算子'}
          onClick={() => selectBranch(index)}><Plus size={16} aria-hidden />串接算子</button></li>
      </ol>
    </div>)}
    {!!plan.changes?.length && <details open>
      <summary>已调整 {plan.changes.length} 次</summary>
      <ol>{plan.changes.map((change, i) => <li key={i}>{change}</li>)}</ol>
    </details>}
    {plan.draft && <p className="operator-draft">「{plan.draft.name}」是 Agent 设计的草稿。请先核对步骤和试算结果，再注册发布。</p>}
    <details ref={editor}>
      <summary>调整计算步骤</summary>
      <fieldset disabled={locked} className="operator-controls">
        <label>目标指标<select value={metric} onChange={e => selectBranch(Number(e.target.value))}>
          {plan.metrics.map((item, i) => <option key={i} value={i}>{item.name}</option>)}</select></label>
        <label>新增步骤<select value={op} onChange={e => {
          setOp(e.target.value); setValue(''); if (scope === 'shared') setScope('one')
        }}>{Object.entries(operations).map(([key, name]) =>
          <option key={key} value={key} disabled={key==='filter'&&selected.relational||!selected.monthly && ['lag', 'lead', 'latest'].includes(key) ||
            (key === 'agent' && !!plan.draft) || (key === 'use' && !available.length)}>{name}</option>)}
        </select></label>
        {!filter && !!selected.chain?.length && <label>串接位置<select value={position} onChange={e => setPosition(e.target.value)}>
          <option value="">接在末尾</option>
          {selected.chain.map((step, i) => <option key={i} value={i}>在第 {i + 1} 步前 · {step}</option>)}
        </select></label>}
        <label>影响范围<select value={scope} onChange={e => setScope(e.target.value)}>
          <option value="one">仅修改目标指标</option><option value="fork">保留原指标，新增分支</option>
          {filter && <option value="shared">使用该数据集的所有指标</option>}
        </select></label>
        {scope === 'fork' && <label>新分支名称<input value={label} maxLength={60} onChange={e => setLabel(e.target.value)} /></label>}
        {op === 'compute' && <label className="operator-wide">数值公式<input value={expression} maxLength={240}
          placeholder="max(0, value - 10)" onChange={e => setExpression(e.target.value)} /><small>value 表示上一步的原值。可用四则运算、括号、abs、min、max。</small></label>}
        {op === 'agent' && <>
          <label>算子名称<input value={name} maxLength={60} onChange={e => setName(e.target.value)} /></label>
          <label>算子编号<input value={code} maxLength={48} placeholder="sales_adjustment" onChange={e => setCode(e.target.value)} /></label>
          <small>编号用小写字母开头，可包含数字和下划线，长度 3 至 48。已有编号将发布新版本。</small>
          <label className="operator-wide">设计要求<textarea value={instruction} rows={3} maxLength={1200}
            placeholder="例如，先将上一步的数值乘以 1.1，再对超过 100 的结果标记预警。"
            onChange={e => setInstruction(e.target.value)} /></label>
          <small>Agent 可组合 1 至 8 步，保留输入单位。仅发送设计要求、名称、单位、月份能力和内置结果算子清单，请勿填写密钥或业务明细。</small>
        </>}
        {op === 'use' && <label className="operator-wide">已发布版本<select value={reference} onChange={e => setReference(e.target.value)}>
          <option value="">选择当前单位可用的算子</option>
          {available.map(d => <option key={d.code + d.version} value={d.code + '@' + d.version}>{d.name} · {d.code} v{d.version}</option>)}
        </select></label>}
        {filter && <>
          <label>输入数据集<select value={side} onChange={e => { setSide(Number(e.target.value)); setField('') }}>
            {selected.inputs.map((item, i) => <option key={i} value={i}>{i + 1} · {item.name}</option>)}
          </select></label>
          <label>过滤字段<select value={field} onChange={e => setField(e.target.value)}>
            <option value="">请选择字段</option>
            {input.fields.map(f => <option key={f.id} value={f.id}>{f.name || f.id} · {f.type}</option>)}
          </select></label>
        </>}
        {condition && <>
          <label>比较方式<select value={compare} onChange={e => setCompare(e.target.value)}>
            {Object.entries(comparisons).map(([key, name]) => <option key={key} value={key}>{name}</option>)}
          </select></label>
          <label>{filter ? '筛选值' : '比较值（未舍入）'}<input value={value} maxLength={200} onChange={e => setValue(e.target.value)} /></label>
        </>}
        {op === 'threshold' && <>
          <label>提示内容<input value={notice} maxLength={100} onChange={e => setNotice(e.target.value)} /></label>
          <label>提示样式<select value={tone} onChange={e => setTone(e.target.value)}>
            <option value="warning">预警</option><option value="positive">达标</option><option value="muted">一般</option>
          </select></label>
        </>}
        {sorted && <label>排列顺序<select value={order} onChange={e => setOrder(e.target.value)}>
          <option value="asc">升序</option><option value="desc">降序</option>
        </select></label>}
        {(limit || offset) && <label>{limit ? '每期项数' : op==='offset'?'跳过行数':'偏移月数'}<input type="number" min={1} max={limit || op==='offset' ? 500 : 120}
          value={n} onChange={e => setN(e.target.value)} /></label>}
        {limit && <label>末位并列时<select value={String(ties)} onChange={e => setTies(e.target.value === 'true')}>
          <option value="false">按对象键截取</option><option value="true">保留全部并列项</option>
        </select></label>}
        <small>{limit ? '请先排序或排名。' : ''}调整后，使用此版本的章节都将采用新口径，需要重新试算和确认。</small>
        <Button type="button" disabled={locked || !valid} onClick={apply}>{op === 'agent' ? '让 Agent 设计算子' : '应用调整'}</Button>
      </fieldset>
    </details>
    {!!plan.catalog.length && <details><summary>我的已发布算子 · {plan.catalog.length} 个版本</summary>
      <small>停用后不能用于新规则。已发布规则继续使用原版本。</small>
      {plan.catalog.map(d => <div className="operator-catalog" key={d.code + '@' + d.version}>
        <span>{d.name} · {d.code} v{d.version} · {d.unit || '无单位'}</span>
        <Button type="button" disabled={locked} onClick={() => {
          if (window.confirm('停用「' + d.name + '」v' + d.version + '？')) onRetire({ code: d.code, version: d.version })
        }}>停用此版本</Button>
      </div>)}
    </details>}
    {onUndo && <Button type="button" disabled={locked} onClick={onUndo}>撤销上次调整</Button>}
  </section>
}
