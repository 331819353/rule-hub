import { Boxes, Code2, FlaskConical, Play, Plus, Rocket, RotateCcw, Save, Send, Sparkles, Trash2 } from 'lucide-react'
import { useEffect, useRef, useState } from 'react'
import { admin, adminPreviewStream, APIError, formatTime } from './api'
import type { CenterProps } from './Centers'
import type { OperatorCategory } from './operatorTypes'
import { appendPiActivity, PiAgentActivity, type PiActivity } from './PiAgentActivity'
import { OperatorTile, type TileArgument } from './OperatorTile'
import { cleanFlow, CompositeSteps, inputUses, renameInput, StepResults, type ComposableOperator, type FlowStep, type StepTrace } from './CompositeSteps'
import { Badge, Button, Card, ConfirmAction, Empty, ErrorNotice, Guidance, Loading, PageHead, SearchInput, Select, Success, TableScroll, TextArea, TextInput, numericColumn, useLoad } from './ui'

type ParameterType = 'field' | 'text' | 'number' | 'boolean' | 'date'
type Parameter = { name: string; type: ParameterType; required?: boolean; default?: unknown; description?: string }
/** 脚本算子的定义：名称、功能描述、参数、使用示例与 Python 脚本。 */
type Definition = { code: string; name: string; description?: string; category?: string; parameters?: Parameter[]; example?: string; output?: string; script?: string; origin?: string; version?: number
  /** 编排时自动开发的算子注明所属的分析单元。 */
  source?: string
  /** 组合算子的步骤与其中封存的自订算子。 */
  flow?: FlowStep[]; operators?: ComposableOperator[] }
type TestInput = { rows?: Record<string, unknown>[]; params?: Record<string, unknown> }
/** 与 Agent 的一轮对话。before 与 after 只在本次打开页面期间保留，用于查看改动与还原。 */
type Turn = { requirement: string; reply: string; before?: Snapshot; after?: Snapshot; passed?: boolean; undone?: boolean }
type Snapshot = { definition: Definition; rowsText: string; rowsOrigin: RowsOrigin; params: Record<string, string> }
/** 测试数据的来源：页面示例、Agent 生成或用户提供。用户提供的数据不会被 Agent 替换。 */
type RowsOrigin = 'starter' | 'agent' | 'user'
type Draft = { definition: Definition; test?: TestInput; history?: { requirement: string; reply: string }[]; revision: number; updated: string; changed: boolean }
type Version = { definition: Definition; published: string; retired?: string; references?: string[] }
type ScriptItem = { code: string; draft?: Draft; versions?: Version[] }
/** template 为新建算子的起点；modules 为 sandbox/requirements.txt 声明的可用模块。 */
type ScriptIndex = { items: ScriptItem[]; categories: OperatorCategory[]; template?: string; modules?: { name: string; version: string; imports: string[] }[]; operators?: ComposableOperator[] }
type TestResult = {
  ok: boolean; message?: string; error?: { type: string; message: string; line?: number }; log?: string; millis: number; proof?: string
  inputRows?: number; outputRows?: number; traced?: boolean; columns?: { name: string; type: string }[]; rows?: unknown[][]
  /** 实际新增与移除的字段，以及编排 Agent 会读到的内容。 */
  changes?: { added: string[]; removed: string[] }; agentCard?: unknown
  /** 组合算子逐步的结果，以及未通过时出错的步骤。 */
  steps?: StepTrace[]; step?: number
}
/** composite 为真时是组合算子：内容为步骤而不是脚本，其余编辑、测试、发布与对话方式相同。 */
type Props = CenterProps & { title: string; composite?: boolean }

const parameterTypes: Record<ParameterType, string> = { field: '字段', text: '文本', number: '数字', boolean: '是或否', date: '日期' }
const starterRows = [{ 城市: '杭州', 金额: 120.5 }, { 城市: '上海', 金额: 86 }]

/** 参数的一行说明，与内置算子卡片中的「参数」写法一致。 */
function parameterText(parameters: Parameter[] = []) {
  if (!parameters.length) return '无参数。'
  return parameters.map(item => `${item.name}（${parameterTypes[item.type]}${item.required ? '，必填' : ''}${item.default !== undefined && item.default !== null ? `，默认 ${String(item.default)}` : ''}）${item.description ? '：' + item.description : ''}`).join('；') + '。'
}

/** 按编码与参数生成在算子链中的写法，与服务端的 scriptUsage 一致；没有默认值的参数以参数名占位。 */
function usage(code: string, parameters: Parameter[]) {
  const values = parameters.filter(item => item.name).map(item => {
    const value = item.default === undefined || item.default === null || item.default === '' ? item.name : item.default
    if (item.type === 'number' && value !== item.name && Number.isFinite(Number(value))) return String(Number(value))
    if (item.type === 'boolean' && value !== item.name) return String(value === true || value === 'true' || value === '是')
    return JSON.stringify(String(value))
  })
  return '.' + (code || '算子编码') + '(' + values.join(', ') + ')'
}

/** 参数声明转为卡片中的逐项说明，默认值作为示例取值。 */
function tileArguments(parameters: Parameter[] = []): TileArgument[] {
  return parameters.map(item => ({ name: item.name, optional: !item.required, note: [item.description, parameterTypes[item.type]].filter(Boolean).join(' · '),
    value: item.default === undefined || item.default === null ? undefined : '默认 ' + String(item.default) }))
}

/** 连接中断时说明原因。服务更新会等进行中的任务完成，仍被切断多半是网络问题或等待超时。 */
function interruption(problem: unknown) {
  const cut = problem instanceof TypeError || problem instanceof APIError && (problem.body.code === 'PREVIEW_STREAM_INTERRUPTED' || problem.body.code === 'RESPONSE_UNAVAILABLE')
  return cut ? new Error('连接中断，这一轮没有完成，可能是服务刚刚更新。你的要求和当前内容都已保留，请稍等片刻后重试。') : problem
}

/** 逐行比较两份脚本，返回保留、删除与新增的行；过长时只返回新增与删除的行数说明所需的内容。 */
function lineChanges(before: string, after: string) {
  const a = before.split('\n'), b = after.split('\n')
  const common = Array.from({ length: a.length + 1 }, () => new Uint16Array(b.length + 1))
  for (let i = a.length - 1; i >= 0; i--) for (let j = b.length - 1; j >= 0; j--) common[i][j] = a[i] === b[j] ? common[i + 1][j + 1] + 1 : Math.max(common[i + 1][j], common[i][j + 1])
  const out: { change?: 'add' | 'remove'; text: string }[] = []
  let i = 0, j = 0
  while (i < a.length || j < b.length) {
    if (i < a.length && j < b.length && a[i] === b[j]) { out.push({ text: a[i] }); i++; j++ }
    else if (j >= b.length || i < a.length && common[i + 1][j] >= common[i][j + 1]) out.push({ change: 'remove', text: a[i++] })
    else out.push({ change: 'add', text: b[j++] })
  }
  return out
}

/** 一轮修改前后参数声明的差异，例如「大单分界 默认值 1000 → 500」。 */
function parameterChanges(before: Parameter[] = [], after: Parameter[] = []) {
  const value = (item: Parameter) => item.default === undefined || item.default === null ? '无' : String(item.default)
  return [
    ...after.flatMap(item => {
      const old = before.find(other => other.name === item.name)
      if (!old) return [`新增参数「${item.name}」${value(item) === '无' ? '' : '，默认 ' + value(item)}`]
      return [value(old) !== value(item) && `「${item.name}」默认值 ${value(old)} → ${value(item)}`, old.type !== item.type && `「${item.name}」类型改为${parameterTypes[item.type]}`,
        !!old.required !== !!item.required && `「${item.name}」改为${item.required ? '必填' : '可选'}`].filter((text): text is string => !!text)
    }),
    ...before.filter(item => !after.some(other => other.name === item.name)).map(item => `移除参数「${item.name}」`),
  ]
}

/** 用于比较与查看的内容：脚本原文，或逐项列出的步骤。 */
function contentText(definition: Definition) {
  return definition.script ?? (definition.flow ?? []).map((step, index) => `第 ${index + 1} 步 ` + JSON.stringify(step, null, 2)).join('\n')
}

/** 一轮修改前后的脚本差异，只列出改动及其前后各两行。 */
function ScriptDiff({ before, after, noun = '脚本' }: { before: string; after: string; noun?: string }) {
  const lines = lineChanges(before, after)
  const added = lines.filter(line => line.change === 'add').length, removed = lines.filter(line => line.change === 'remove').length
  if (!added && !removed) return <small>{noun}没有变化</small>
  const near = lines.map((_, index) => lines.slice(Math.max(0, index - 2), index + 3).some(line => line.change))
  return <details><summary>{noun}改动：新增 {added} 行，删除 {removed} 行</summary><pre className="script-diff">{lines.map((line, index) => near[index]
    ? <span key={index} data-change={line.change}>{line.change === 'add' ? '+ ' : line.change === 'remove' ? '- ' : '  '}{line.text}</span>
    : near[index - 1] ? <span key={index}>  …</span> : null)}</pre></details>
}

/** 页面地址与称呼，自订算子与组合算子各一份。 */
const pageOf = (composite?: boolean) => composite ? { path: '/compositions', noun: '组合算子' } : { path: '/custom-operators', noun: '自订算子' }

/** 算子清单：卡片样式与内置算子一致，另外标明版本、创建方式与草稿状态。 */
function ScriptLibrary({ index, composite, base, root, csrf, link, navigate, reload }: Props & { index: ScriptIndex; reload: () => void }) {
  const page = pageOf(composite)
  const [search, setSearch] = useState('')
  const [category, setCategory] = useState('')
  const categoryName = (key?: string) => index.categories.find(item => item.key === key)?.name || ''
  const words = search.trim().toLowerCase()
  const entries = index.items.map(item => {
    const active = item.versions?.find(version => !version.retired)
    const shown = active?.definition ?? item.draft?.definition ?? item.versions?.[0]?.definition
    return { item, active, shown }
  }).filter(({ item, shown }) => shown && (!category || shown.category === category) &&
    [shown.name, item.code, shown.description, parameterText(shown.parameters), shown.output, categoryName(shown.category)].join(' ').toLowerCase().includes(words))
  return <Card icon={composite ? Boxes : Code2} title={'算子清单 · ' + entries.length} actions={<>
    <SearchInput label="查找算子" placeholder="名称、编码或参数" value={search} onChange={event => setSearch(event.target.value)} />
    <Select label="用途类别" value={category} onChange={event => setCategory(event.target.value)}><option value="">全部类别</option>
      {index.categories.filter(item => index.items.some(entry => [entry.draft?.definition.category, ...(entry.versions ?? []).map(version => version.definition.category)].includes(item.key)))
        .map(item => <option key={item.key} value={item.key} title={item.description}>{item.name}</option>)}</Select></>}>
    {entries.length ? <div className="hub-grid operator-grid">{entries.map(({ item, active, shown }) => <OperatorTile key={item.code} stage={composite ? 'composite' : 'custom'} name={shown!.name} method={item.code} category={categoryName(shown!.category)} badges={<>
        {active ? <Badge tone="primary">v{active.definition.version}</Badge> : <Badge tone="warning">{item.versions?.length ? '已停用' : '草稿'}</Badge>}
        {active && item.draft?.changed && <Badge tone="warning">有未发布修改</Badge>}</>}
      description={shown!.description ?? ''} parameters={tileArguments(shown!.parameters)} example={usage(item.code, shown!.parameters ?? [])} effect={shown!.output}
      source={(composite ? (shown!.flow?.length ?? 0) + ' 步 · ' : '') + (shown!.source || (shown!.origin === 'agent' ? 'Agent 创建' : '用户创建'))}
      action={<div className="actions">
        <Button onClick={() => navigate(root + page.path + '?code=' + encodeURIComponent(item.code))}><FlaskConical size={16} aria-hidden="true" />查看与测试</Button>
        {active ? <ConfirmAction compact danger title="停用该算子版本？" description={`「${shown!.name}」v${active.definition.version} 将不能用于新的编排。已发布的链路封存了原定义，不受影响。`} confirmLabel="停用" pendingLabel="正在停用…"
          action={async () => { await admin(base + '/studio/retire', { method: 'POST', csrf, body: { ref: { code: item.code, version: active.definition.version } } }); reload() }}>停用</ConfirmAction>
          : item.draft && !item.versions?.length && <ConfirmAction compact danger title="删除草稿？" description={`「${shown!.name}」还没有发布过，删除后无法恢复。`} confirmLabel="删除草稿" pendingLabel="正在删除…"
            action={async () => { await admin(base + '/studio/script-remove', { method: 'POST', csrf, body: { definition: item.draft!.definition, revision: item.draft!.revision } }); reload() }}>删除</ConfirmAction>}
      </div>} />)}</div>
      : <Empty kind={search || category ? 'filter' : 'empty'} action={!search && !category ? link(root + page.path + '?new=1', '新建' + page.noun) : undefined}>
        {search || category ? '没有匹配的算子。' : composite ? '还没有组合算子。把常用的几个算子串在一起，只留一组入参，就能在各分析单元中重复使用。' : '还没有自订算子。内置算子无法表达的处理逻辑，可以写成 Python 脚本或交给 Agent 编写。'}</Empty>}
  </Card>
}

/** 参数声明表，每行一个参数。组合算子传入 flow，另外列出各入参用在哪些步骤。 */
function ParameterEditor({ value, flow, onChange }: { value: Parameter[]; flow?: FlowStep[]; onChange: (value: Parameter[]) => void }) {
  const noun = flow ? '入参' : '参数'
  const patch = (index: number, change: Partial<Parameter>) => onChange(value.map((item, position) => position === index ? { ...item, ...change } : item))
  return <div className="hub-stack">
    {value.length > 0 && <TableScroll label={noun + '声明'}><table className="script-parameters">
      <thead><tr><th scope="col">{noun}名</th><th scope="col">类型</th><th scope="col">必填</th><th scope="col">默认值</th><th scope="col">说明</th>{flow && <th scope="col">用在步骤</th>}<th scope="col">操作</th></tr></thead>
      <tbody>{value.map((item, index) => <tr key={index}>
        <td><input className="hub-cell" aria-label={`参数 ${index + 1} 名称`} value={item.name} maxLength={40} onChange={event => patch(index, { name: event.target.value })} /></td>
        <td><select className="hub-cell" aria-label={`参数 ${index + 1} 类型`} value={item.type} onChange={event => patch(index, { type: event.target.value as ParameterType, default: undefined })}>
          {Object.entries(parameterTypes).map(([key, label]) => <option key={key} value={key}>{label}</option>)}</select></td>
        <td><input type="checkbox" aria-label={`参数 ${index + 1} 必填`} checked={!!item.required} onChange={event => patch(index, { required: event.target.checked })} /></td>
        <td><input className="hub-cell" aria-label={`参数 ${index + 1} 默认值`} value={item.default === undefined || item.default === null ? '' : String(item.default)} placeholder={item.type === 'date' ? 'YYYY-MM-DD' : item.type === 'boolean' ? '是 或 否' : ''}
          onChange={event => patch(index, { default: event.target.value || undefined })} /></td>
        <td><input className="hub-cell" aria-label={`参数 ${index + 1} 说明`} value={item.description ?? ''} maxLength={200} onChange={event => patch(index, { description: event.target.value })} /></td>
        {flow && <td>{inputUses(flow, item.name).join('、') || <Badge tone="warning">未使用</Badge>}</td>}
        <td><Button className="compact-button" aria-label={`移除参数 ${item.name || index + 1}`} onClick={() => onChange(value.filter((_, position) => position !== index))}><Trash2 size={16} aria-hidden="true" />移除</Button></td>
      </tr>)}</tbody>
    </table></TableScroll>}
    <div className="actions"><Button disabled={value.length >= 12} onClick={() => onChange([...value, { name: '', type: 'text' }])}><Plus size={16} aria-hidden="true" />添加{noun}</Button></div>
  </div>
}

/** 测试结果：输出表、脚本打印内容，或带行号的错误。 */
function TestOutput({ result }: { result: TestResult }) {
  return <div className="hub-stack" role="region" aria-label="测试结果">
    {result.ok ? <Success>测试通过：输入 {result.inputRows} 行，输出 {result.outputRows} 行，用时 {result.millis} 毫秒。</Success>
      : <div className="notice notice-error" role="alert"><div><strong>测试未通过</strong><div>{result.message}</div></div></div>}
    {result.ok && !result.traced && !result.steps && <Guidance>输出没有保留行号 <code>_row</code>。汇总类算子属于正常情况；逐行处理或筛选时，请原样带上 <code>_row</code>，编排时才能逐行核对。</Guidance>}
    {result.ok && result.changes && <p className="muted">实际效果：{result.changes.added.length ? '新增字段 ' + result.changes.added.join('、') : '没有新增字段'}；{result.changes.removed.length ? '移除字段 ' + result.changes.removed.join('、') : '没有移除字段'}；{result.inputRows} 行变为 {result.outputRows} 行。请确认与「输出结果」的说明一致。</p>}
    {result.ok && !!result.columns?.length && <TableScroll label="测试输出"><table>
      <thead><tr>{result.columns.map(column => <th scope="col" className={numericColumn(column.type)} key={column.name}>{column.name}<small className="subline">{column.type}</small></th>)}</tr></thead>
      <tbody>{result.rows?.map((row, index) => <tr key={index}>{row.map((cell, position) => <td className={numericColumn(result.columns![position]?.type)} key={position}>{cell === null || cell === undefined ? '—' : String(cell)}</td>)}</tr>)}</tbody>
    </table></TableScroll>}
    {!!result.steps?.length && <StepResults steps={result.steps} />}
    {!!result.agentCard && <details><summary>编排 Agent 会读到的说明</summary><pre className="hub-code">{JSON.stringify(result.agentCard, null, 2)}</pre></details>}
    {result.log && <details open><summary>脚本打印内容</summary><pre className="hub-code">{result.log}</pre></details>}
  </div>
}

/** 新建与编辑：基本信息、Python 脚本（组合算子为步骤）与测试。内容一旦修改，之前的测试凭证立即作废。 */
function ScriptEditor({ item, index, composite, base, root, csrf, navigate, setDirty, reload }: Props & { item?: ScriptItem; index: ScriptIndex; reload: () => void }) {
  const { categories, template = '', modules = [], operators = [] } = index
  const page = pageOf(composite)
  const latest = item?.versions?.[0]
  const source = item?.draft?.definition ?? latest?.definition
  const [definition, setDefinition] = useState<Definition>(() => source ? { ...source, version: undefined } : { code: '', name: '', category: 'calculate', description: '', example: '', parameters: [], ...(composite ? { flow: [] } : { script: template }) })
  const [revision, setRevision] = useState(item?.draft?.revision ?? 0)
  const [rowsText, setRowsText] = useState(() => JSON.stringify(item?.draft?.test?.rows?.length ? item.draft.test.rows : starterRows, null, 2))
  const [params, setParams] = useState<Record<string, string>>(() => Object.fromEntries(Object.entries(item?.draft?.test?.params ?? {}).map(([key, value]) => [key, String(value)])))
  const [rowsOrigin, setRowsOrigin] = useState<RowsOrigin>(item?.draft?.test?.rows?.length ? 'user' : 'starter')
  const [turns, setTurns] = useState<Turn[]>(() => item?.draft?.history ?? [])
  const [requirement, setRequirement] = useState('')
  const [activity, setActivity] = useState<PiActivity[]>([])
  const chat = useRef<HTMLOListElement>(null)
  useEffect(() => { chat.current?.scrollTo({ top: chat.current.scrollHeight }) }, [turns])
  const [busy, setBusy] = useState('')
  const [error, setError] = useState<unknown>()
  // 出错的操作，用来把错误显示在对应的区域。
  const [failed, setFailed] = useState('')
  const [message, setMessage] = useState('')
  const [result, setResult] = useState<TestResult>()
  const [dataset, setDataset] = useState('')
  const datasets = useLoad(signal => admin<{ datasets: Record<string, string>; names: Record<string, string> }>(base + '/studio', { signal }), base + '/studio')
  useEffect(() => () => setDirty(false), [setDirty])
  const alive = useRef(true)
  useEffect(() => { alive.current = true; return () => { alive.current = false } }, [])
  const parameters = definition.parameters ?? []
  const flow = definition.flow ?? []
  // 修改步骤后测试结果作废，但自订算子新增了哪些字段仍可供选择，直到下次测试。
  const [traces, setTraces] = useState<StepTrace[]>([])

  /** 修改定义后撤销测试结果，发布前必须重新测试。 */
  function patch(change: Partial<Definition>) {
    setDefinition(current => ({ ...current, ...change }))
    setResult(undefined)
    setMessage('')
    setDirty(true)
  }

  /** 修改入参声明。组合算子改名时，步骤中的引用一并更新。 */
  function patchParameters(next: Parameter[]) {
    let renamed = definition.flow
    if (renamed && next.length === parameters.length) next.forEach((item, index) => {
      const old = parameters[index].name
      if (old && item.name && old !== item.name) renamed = renameInput(renamed!, old, item.name)
    })
    patch({ parameters: next, ...(renamed ? { flow: renamed } : {}) })
  }
  /** 提交给服务端的定义：去掉步骤中没有填写的可选内容。 */
  const payload = (): Definition => composite ? { ...definition, flow: cleanFlow(flow) } : definition
  const showResult = (value?: TestResult) => {
    setResult(value)
    if (value?.steps) setTraces(value.steps)
  }

  /** 读取测试输入。数据不是对象数组时给出明确提示，不发送请求。 */
  function testInput(): TestInput {
    let rows: unknown
    try { rows = JSON.parse(rowsText) } catch { throw new Error('测试数据不是有效的 JSON。') }
    if (!Array.isArray(rows) || rows.some(row => !row || typeof row !== 'object' || Array.isArray(row))) throw new Error('测试数据应为对象数组，例如 [{"城市":"杭州","金额":120.5}]。')
    return { rows, params: Object.fromEntries(parameters.filter(item => params[item.name]?.trim()).map(item => [item.name, params[item.name].trim()])) }
  }

  /** 统一执行一次请求：显示进度与错误，离开页面后不再更新。 */
  async function act(name: string, work: () => Promise<void>) {
    setBusy(name)
    setError(undefined)
    setMessage('')
    try { await work() } catch (problem) { if (alive.current) { setError(problem); setFailed(name) } } finally { if (alive.current) setBusy('') }
  }
  const post = <T,>(action: string, extra: object = {}) => admin<T>(base + '/studio/' + action, { method: 'POST', csrf, body: { definition: payload(), test: testInput(), revision, history: turns.filter(turn => !turn.undone).map(({ requirement, reply }) => ({ requirement, reply })), ...extra } })

  const test = () => act('test', async () => {
    const value = await post<TestResult>('script-test')
    if (alive.current) showResult(value)
  })
  const save = () => act('save', async () => {
    const saved = await post<{ revision: number }>('script-save')
    if (!alive.current) return
    setRevision(saved.revision)
    setDirty(false)
    setMessage('已保存草稿。')
    if (!item) navigate(root + page.path + '?code=' + encodeURIComponent(definition.code), { replace: true, force: true })
    reload()
  })
  const publish = () => act('publish', async () => {
    const published = await post<{ version: number }>('script-publish', { proof: result?.proof })
    if (!alive.current) return
    setDirty(false)
    reload()
    navigate(root + page.path, { force: true })
    return void published
  })
  const snapshot = (): Snapshot => ({ definition, rowsText, rowsOrigin, params })
  /**
   * 还原到某一轮之前或之后的内容，再从这里继续修改。keep 为仍然有效的最后一轮；之后的各轮标为已撤回，
   * 不再交给 Agent，也不随草稿保存，否则 Agent 会依据旧要求把撤回的改动又做一遍。
   */
  function restore(value: Snapshot, keep: number) {
    setTurns(current => current.map((turn, index) => ({ ...turn, undone: index > keep || index < keep && turn.undone })))
    setDefinition(value.definition)
    setRowsText(value.rowsText)
    setRowsOrigin(value.rowsOrigin)
    setParams(value.params)
    setResult(undefined)
    setError(undefined)
    setMessage('已还原，请重新运行测试。')
    setDirty(true)
  }
  /**
   * 向 Agent 提一轮要求。每轮都以编辑器中的当前内容为起点，包含手工改动，并带上之前各轮的要求与答复，因此可以一直改同一个算子。
   */
  const design = (text: string) => act('design', async () => {
    // 先放进输入框：中断或出错时要求仍在，可以直接重试。
    setRequirement(text)
    setActivity([])
    const log: PiActivity[] = []
    const before = snapshot()
    const untouched = !definition.name && (composite ? !flow.length : definition.script === template)
    const own = rowsOrigin === 'user'
    type Reply = { definition?: Definition; test?: TestInput; result?: TestResult; questions?: string[]; summary?: string }
    const reply = await adminPreviewStream<Reply, PiActivity>(base + '/studio/script-design', { method: 'POST', csrf, body: {
      composite: !!composite, definition: untouched ? { ...definition, script: undefined, flow: undefined } : payload(), test: rowsOrigin === 'starter' ? { rows: [], params: {} } : testInput(), revision,
      history: turns.filter(turn => !turn.undone).map(({ requirement, reply }) => ({ requirement, reply })), requirement: text, keepRows: own,
    } }, event => {
      if (!alive.current) return
      appendPiActivity(log, event)
      setActivity([...log])
    }).catch(problem => { throw interruption(problem) })
    if (!alive.current) return
    setRequirement('')
    setDirty(true)
    if (!reply.definition) {
      setTurns(current => [...current, { requirement: text, reply: (reply.questions ?? []).join('\n') }])
      return
    }
    const after: Snapshot = { definition: { ...reply.definition, version: undefined }, rowsText: own ? rowsText : JSON.stringify(reply.test?.rows ?? [], null, 2), rowsOrigin: own ? 'user' : 'agent',
      params: Object.fromEntries(Object.entries(reply.test?.params ?? {}).map(([key, value]) => [key, String(value)])) }
    setDefinition(after.definition)
    setRowsText(after.rowsText)
    setRowsOrigin(after.rowsOrigin)
    setParams(after.params)
    showResult(reply.result)
    setTurns(current => [...current, { requirement: text, reply: reply.summary || '已按要求修改。', before, after, passed: !!reply.result?.ok }])
  })
  /** 从已授权的数据集取少量样例行，以字段的业务名称填入测试数据。 */
  const loadSample = () => act('sample', async () => {
    const sample = await admin<{ columns: { field: string; label: string }[]; rows: { data: Record<string, unknown> }[] | null }>(base + '/datasets/preview', { method: 'POST', csrf, body: { id: dataset, params: {} } })
    if (!alive.current) return
    const rows = (sample.rows ?? []).slice(0, 20).map(row => Object.fromEntries(sample.columns.map(column => [column.label || column.field, row.data[column.field] ?? null])))
    if (!rows.length) throw new Error('该数据集当前没有数据，无法带入样例。')
    setRowsText(JSON.stringify(rows, null, 2))
    setRowsOrigin('user')
    setResult(undefined)
    setDirty(true)
  })

  const options = Object.entries(datasets.data?.datasets ?? {}).sort((a, b) => a[1].localeCompare(b[1]))
  const started = turns.length > 0 || !!source || !!definition.name
  return <fieldset disabled={!!busy} className="script-workbench hub-fieldset">
    <div className="script-agent"><Card icon={Sparkles} title={composite ? '与 Agent 一起组合' : '与 Agent 一起编写'} help="先说明要处理什么数据、怎么处理、输出什么；写好后可以继续提要求，Agent 每次都在当前内容上修改，包括你手工改过的部分。对话随草稿保存，下次打开可以接着改。Agent 只会看到测试数据的字段名称，不会看到取值。">
      <div className="hub-stack">
        {turns.length > 0 && <ol className="script-chat" ref={chat} aria-label="修改记录" tabIndex={0}>{turns.flatMap((turn, index) => [
          <li key={index + 'u'} data-role="user" data-undone={turn.undone || undefined}>{turn.requirement}</li>,
          <li key={index + 'a'} data-role="agent" data-undone={turn.undone || undefined}>{turn.reply}
            {turn.undone && <small>已撤回，不再影响后续修改</small>}
            {turn.after && !turn.undone && <small>{turn.passed ? '已用测试数据通过' : '测试未通过，可查看测试结果或让 Agent 继续修正'}</small>}
            {turn.before && turn.after && index > 0 && parameterChanges(turn.before.definition.parameters, turn.after.definition.parameters).map(text => <small key={text}>{text}</small>)}
            {turn.before && turn.after && index > 0 && <ScriptDiff noun={composite ? '步骤' : '脚本'} before={contentText(turn.before.definition)} after={contentText(turn.after.definition)} />}
            {turn.before && turn.after && <div className="actions">
              {!turn.undone && <Button className="compact-button" onClick={() => restore(turn.before!, index - 1)}><RotateCcw size={14} aria-hidden="true" />撤回这次修改</Button>}
              {(turn.undone || index < turns.length - 1) && <Button className="compact-button" onClick={() => restore(turn.after!, index)}>还原到这一版</Button>}</div>}
          </li>])}</ol>}
        <TextArea label={started ? '继续提要求' : '算子要求'} rows={4} maxLength={2000} value={requirement} placeholder={composite ? started ? '例如：只保留净应收大于 0 的客户，前几名默认改为 5' : '例如：按客户汇总应收减优惠后的金额，从高到低取前 10 名；最低金额和前几名可调整' : started ? '例如：第二档改为包含边界值，并把结果列改名为「等级」' : '例如：按金额从高到低累计占比，前 70% 标为 A、70% 到 90% 标为 B，其余标为 C；两个分界可调整'}
          onChange={event => setRequirement(event.target.value)} onKeyDown={event => {
            // Ctrl 或 ⌘ 加回车发送；输入法选词时的回车不发送。
            if (event.key === 'Enter' && (event.ctrlKey || event.metaKey) && !event.nativeEvent.isComposing && requirement.trim()) { event.preventDefault(); void design(requirement.trim()) }
          }} />
        <div className="actions"><Button primary={!started} busy={busy === 'design'} disabled={!requirement.trim()} onClick={() => void design(requirement.trim())}><Send size={16} aria-hidden="true" />{started ? '继续修改' : '开始编写'}</Button>
          {result && !result.ok && turns.length > 0 && <Button onClick={() => void design('测试未通过，请修正。错误：' + (result.error?.line ? `第 ${result.error.line} 行 ` : '') + (result.error?.type || '参数错误'))}><Sparkles size={16} aria-hidden="true" />让 Agent 修正错误</Button>}</div>
        {(busy === 'design' || failed === 'design' && activity.length > 0) && <PiAgentActivity pages={activity} running={busy === 'design'} task={composite ? '算子组合' : '算子编写'} />}
        {!!error && failed === 'design' && <ErrorNotice error={error} />}
      </div>
    </Card></div>
    <div className="script-main hub-stack">
    <Card icon={composite ? Boxes : Code2} title="基本信息" help={composite ? '编排时 Agent 依据用途类别、功能描述、统一入参与输出结果决定用不用、怎么用，不需要知道里面有几步。使用时只填统一入参，链路中的写法按编码与入参自动生成。' : '编排时 Agent 看不到脚本，依据用途类别、功能描述、参数与输出结果决定用不用、怎么用。脚本读取的字段请用「字段」类型的参数声明，在脚本中用 params["名称"] 读取。链路中的写法按编码与参数自动生成。'} status={latest && <Badge>最新 v{latest.definition.version}</Badge>}>
      <div className="hub-stack">
        <div className="hub-grid studio-inputs">
          <TextInput label="名称" required maxLength={60} value={definition.name} onChange={event => patch({ name: event.target.value })} />
          <TextInput label="编码" required disabled={!!item} maxLength={48} placeholder="小写字母开头，如 abc_grade" value={definition.code} onChange={event => patch({ code: event.target.value })} />
          <Select label="用途类别" value={definition.category} onChange={event => patch({ category: event.target.value })}>{categories.filter(item => item.key !== 'read').map(item => <option key={item.key} value={item.key}>{item.name}</option>)}</Select>
        </div>
        <TextArea label="功能描述" required rows={2} maxLength={1000} placeholder="输入什么、做什么处理、输出什么" value={definition.description ?? ''} onChange={event => patch({ description: event.target.value })} />
        <section aria-label={composite ? '统一入参' : '参数'}><h3 className="script-section">{composite ? '统一入参' : '参数'}</h3><ParameterEditor value={parameters} flow={composite ? flow : undefined} onChange={patchParameters} /></section>
        <TextArea label="输出结果" required rows={2} maxLength={600} placeholder="行数怎样变化；新增或移除哪些字段，各取值代表什么" value={definition.output ?? ''} onChange={event => patch({ output: event.target.value })} />
        <section aria-label="在算子链中使用"><h3 className="script-section">在算子链中使用</h3><code className="hub-code">{usage(definition.code, parameters)}</code></section>
      </div>
    </Card>
    {composite ? <CompositeSteps flow={flow} inputs={parameters} operators={operators} sealed={definition.operators ?? []} traces={result?.steps ?? traces} failed={result?.ok === false ? result.step : undefined} change={next => patch({ flow: next })} />
    : <Card icon={Code2} title="Python 脚本" actions={definition.script !== template && <ConfirmAction title="恢复为模板？" description="当前脚本会被模板替换，其他内容不变。" confirmLabel="恢复模板" pendingLabel="正在恢复…" action={async () => patch({ script: template, origin: undefined })}>恢复模板</ConfirmAction>} help="在模板上修改：全文只有一个 run(rows, params) 方法，需要的模块在方法内导入，辅助函数也写在方法内。rows 的键是字段名称，小数为 Decimal，日期为文本，空值为 None；_row 是行号，逐行处理时请原样保留。没有网络与文件访问，单次最多运行 30 秒、50,000 行。">
      <TextArea label="脚本" required rows={18} spellCheck={false} className="monospace script-source" value={definition.script ?? ''}
        onKeyDown={event => {
          // Tab 在脚本中输入四个空格；按住 Shift 时保留原有的焦点切换，键盘用户仍可离开。
          if (event.key !== 'Tab' || event.shiftKey) return
          event.preventDefault()
          const field = event.currentTarget
          field.setRangeText('    ', field.selectionStart, field.selectionEnd, 'end')
          patch({ script: field.value, origin: undefined })
        }}
        onChange={event => patch({ script: event.target.value })} />
      <p className="muted script-modules">可用模块：Python 标准库{modules.map(item => <span key={item.name}>、<code>{item.imports.join(' / ')}</code> {item.version}</span>)}。其他模块写入 <code>sandbox/requirements.txt</code> 并重新构建脚本执行器后可用。</p>
    </Card>}
    <Card icon={FlaskConical} title="测试" help="用当前内容处理测试数据，不影响任何分析单元。发布前须用当前内容测试通过，结果 30 分钟内有效。测试数据随草稿保存，不进入发布的版本。">
      <div className="hub-stack">
        <div className="hub-line">
          <Select label="从数据集带入样例" value={dataset} onChange={event => setDataset(event.target.value)}><option value="">选择数据集</option>
            {options.map(([id, code]) => <option key={id} value={id}>{datasets.data?.names[id] ?? code}</option>)}</Select>
          <Button busy={busy === 'sample'} disabled={!dataset} onClick={() => void loadSample()}>带入 20 行</Button>
        </div>
        <TextArea label="测试数据（JSON）" rows={8} spellCheck={false} className="monospace" value={rowsText} onChange={event => { setRowsText(event.target.value); setRowsOrigin('user'); setDirty(true) }} />
        {parameters.some(item => item.name) && <div className="hub-grid studio-inputs">{parameters.filter(item => item.name).map(item => item.type === 'boolean'
          ? <Select key={item.name} label={item.name} value={params[item.name] ?? ''} onChange={event => setParams(current => ({ ...current, [item.name]: event.target.value }))}><option value="">{item.default === undefined || item.default === null ? '未填写' : '默认'}</option><option value="true">是</option><option value="false">否</option></Select>
          : <TextInput key={item.name} label={item.name} required={item.required && (item.default === undefined || item.default === null)} type={item.type === 'date' ? 'date' : 'text'} inputMode={item.type === 'number' ? 'decimal' : undefined} hint={item.description}
            placeholder={item.default === undefined || item.default === null ? '' : '默认 ' + String(item.default)} value={params[item.name] ?? ''} onChange={event => setParams(current => ({ ...current, [item.name]: event.target.value }))} />)}</div>}
        <div className="actions studio-submit">
          <Button primary={!result?.ok} busy={busy === 'test'} onClick={() => void test()}><Play size={16} aria-hidden="true" />运行测试</Button>
          <Button busy={busy === 'save'} onClick={() => void save()}><Save size={16} aria-hidden="true" />保存草稿</Button>
          <Button primary={!!result?.ok} busy={busy === 'publish'} disabled={!result?.ok} onClick={() => void publish()}><Rocket size={16} aria-hidden="true" />{latest ? `发布为 v${(latest.definition.version ?? 0) + 1}` : '发布'}</Button>
        </div>
        {failed !== 'design' && <ErrorNotice error={error} />}{message && <Success>{message}</Success>}
        {result && <TestOutput result={result} />}
      </div>
    </Card>
    {!!item?.versions?.length && <Card title="已发布版本"><TableScroll label="算子版本"><table>
      <thead><tr><th scope="col">版本</th><th scope="col">状态</th><th scope="col">发布时间</th><th scope="col">使用它的地方</th><th scope="col">{composite ? '步骤' : '脚本'}</th></tr></thead>
      <tbody>{item.versions.map(version => <tr key={version.definition.version}><th scope="row">v{version.definition.version}</th>
        <td><Badge tone={version.retired ? 'neutral' : 'success'}>{version.retired ? '已停用' : '可用'}</Badge></td><td>{formatTime(version.published)}</td><td>{version.references?.join('、') || '—'}</td>
        <td><details><summary>查看{composite ? '步骤' : '脚本'}</summary><pre className="hub-code">{contentText(version.definition)}</pre></details></td></tr>)}</tbody>
    </table></TableScroll></Card>}
    </div>
  </fieldset>
}

/** 自订算子与组合算子：清单与新建、编辑共用一次读取。 */
export function ScriptOperators(props: Props) {
  const { base, title, root, query, link, navigate, composite } = props
  const page = pageOf(composite)
  const endpoint = base + (composite ? '/studio/script-composites' : '/studio/scripts')
  const index = useLoad(signal => admin<ScriptIndex>(endpoint, { signal }), endpoint, { keepDataOnReload: true })
  const code = query.get('code')
  const editing = !!code || query.has('new')
  const item = index.data?.items.find(entry => entry.code === code)
  const name = item?.draft?.definition.name ?? item?.versions?.[0]?.definition.name
  return <>
    <PageHead title={editing ? name ?? '新建' + page.noun : title} breadcrumb={editing ? link(root + page.path, title) : undefined}
      help={composite ? '把几个内置算子或已发布的自订算子按顺序串成一个算子，对外只有一组统一入参。发布后可在分析单元编排时使用；发布时锁定所用算子的版本，之后它们更新或停用都不影响已发布的组合。' : '从模板出发，用一个 Python 方法实现算子的处理逻辑，由用户编写或交给 Agent 编写。发布后可在分析单元编排时使用，每个版本的内容固定不变。'}
      actions={!editing && <Button primary onClick={() => navigate(root + page.path + '?new=1')}><Plus size={16} aria-hidden="true" />新建{page.noun}</Button>} />
    {index.loading && !index.data && <Loading />}<ErrorNotice error={index.error} retry={index.reload} />
    {index.data && (!editing ? <ScriptLibrary {...props} index={index.data} reload={index.reload} />
      : code && !item ? <Card><Empty>没有找到该算子，可能已被删除。</Empty></Card>
      : <ScriptEditor {...props} key={code ?? 'new'} item={item} index={index.data} reload={index.reload} />)}
  </>
}
