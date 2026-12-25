import { Check, FileBarChart2, PauseCircle, PencilRuler, RotateCcw, Sparkles, Square, type LucideIcon } from 'lucide-react'
import { useEffect, useLayoutEffect, useRef, useState } from 'react'
import { Button, ProgressSpinner } from './ui'

// Older servers report just the stage. Current events carry the public message,
// observation time and, for a streaming model response, its attempt number.
export type PiActivity = {
  stage: string
  /** 业务步骤标识；没有时沿用上一条的步骤。 */
  step?: string
  message?: string
  timestamp?: string
  /** 同一条流式日志首次出现的时间；timestamp 随更新变化，计算阶段耗时须用它。 */
  startedAt?: string
  modelAttempt?: number
}
const logTime = new Intl.DateTimeFormat('zh-CN', { hour: '2-digit', minute: '2-digit', second: '2-digit', hourCycle: 'h23' })

/** 流式更新以同一请求的条目号合并，并按最新事件排序，保持多路交错时与服务器重放顺序一致。 */
export function appendPiActivity(pages: PiActivity[], event: PiActivity, sameRequest = true) {
  if (sameRequest && event.modelAttempt) {
    for (let i = pages.length - 1; i >= 0; i--) {
      if (pages[i].modelAttempt === event.modelAttempt) {
        // 流式更新可能改变步骤（如从查数转为撰写），但不因缺少标识而丢掉已知步骤。
        const [previous] = pages.splice(i, 1)
        pages.push({ ...event, step: event.step ?? previous.step })
        return
      }
    }
  }
  // 同一阶段的连续相同说明只显示一次，不让重复日志重置等待时间。
  const previous = pages.at(-1)
  if (sameRequest && !event.modelAttempt && previous && !previous.modelAttempt && previous.stage === event.stage &&
    previous.step === event.step && previous.message === event.message && event.step !== 'revise') return
  pages.push(event)
}

export type PiTask = '润色' | '效果预览' | '主题预览' | '算子编写' | '算子组合'
type Phase = { label: string; steps: string[] }

/** 各类任务展示给业务人员的阶段，按实际执行顺序排列；steps 是归入该阶段的业务步骤。 */
const phases: Record<PiTask, Phase[]> = {
  润色: [
    { label: '读取规则与字段', steps: ['read'] },
    { label: '整理规则', steps: ['write', 'submit', 'revise'] },
    { label: '复核并整理步骤', steps: ['review', 'reviewCalc', 'reviewWording', 'arrange'] },
  ],
  效果预览: [
    { label: '读取数据', steps: ['read'] },
    { label: '按规则计算', steps: ['process'] },
    { label: '核对计算', steps: ['check', 'analyze'] },
    { label: '撰写结论', steps: ['write'] },
    { label: '核对结论', steps: ['submit', 'revise', 'verifyText', 'recompute'] },
  ],
  主题预览: [
    { label: '汇总单元数据', steps: ['read'] },
    { label: '综合分析', steps: ['analyze'] },
    { label: '撰写结论', steps: ['write'] },
    { label: '核对结论', steps: ['submit', 'revise', 'verifyText', 'recompute'] },
  ],
  算子编写: [
    { label: '读取要求', steps: ['read'] },
    { label: '编写算子', steps: ['write'] },
    { label: '试算', steps: ['test'] },
    { label: '核对交付', steps: ['submit', 'revise'] },
  ],
  算子组合: [
    { label: '读取要求', steps: ['read'] },
    { label: '组合步骤', steps: ['write'] },
    { label: '试算', steps: ['test'] },
    { label: '核对交付', steps: ['submit', 'revise'] },
  ],
}

/** 当前步骤的说明，用业务语言描述正在做的事。 */
const stepText: Record<string, string> = {
  read: '正在读取所需的数据与要求', process: '正在按规则筛选、计算和排序', check: '正在核对计算结果是否符合规则',
  analyze: '正在查询和计算需要的数字', write: '正在撰写内容', submit: '正在逐项核对后交付',
  revise: '核对发现需要更正的内容，正在自动修正', review: '正在独立复核规则', reviewCalc: '正在复核计算条件', reviewWording: '正在复核表述条件', arrange: '正在按数据集整理加工步骤',
  verifyText: '正在核对结论中的比较与名次', recompute: '主结论已生成，正在等待独立重算并比对结果', test: '正在试算，确认结果正确',
}

/** 明细中每个业务步骤的名称。 */
const stepNames: Record<string, string> = {
  read: '读取数据与要求', process: '筛选、计算和排序', check: '核对计算结果', analyze: '查询和计算数字', write: '撰写内容',
  submit: '逐项核对', revise: '修正核对发现的问题', review: '独立复核规则', reviewCalc: '复核计算条件', reviewWording: '复核表述条件', arrange: '按数据集整理加工步骤',
  verifyText: '核对比较与名次', recompute: '独立重算并比对', test: '试算',
}

/** 明细的一组：某阶段做过的一个步骤及其逐条日志，note 为日志中的真实计数。 */
type ProgressLine = { step: string; name: string; note: string; entries: PiActivity[] }

/**
 * 由执行日志得出页面进度：已到达的最远阶段、各阶段开始时间与明细、在做的事与自动修正次数。
 * 修正时会回头重新计算，阶段不倒退，由当前说明与明细如实反映正在做什么。
 * 每条日志归入它到达时所处的阶段，再按步骤分组；没有步骤标识的沿用上一条的步骤，因此所有日志都能在节点中查到。
 */
export function activityProgress(pages: PiActivity[], task: PiTask) {
  const plan = phases[task]
  const starts: (number | undefined)[] = plan.map(() => undefined)
  const groups: Map<string, PiActivity[]>[] = plan.map(() => new Map())
  // 把日志放进当前阶段的当前步骤；当前步骤须排在最后，再次进入时移到末尾。
  const file = (page: PiActivity) => {
    const group = groups[reached], entries = group.get(step) ?? []
    group.delete(step)
    group.set(step, [...entries, page])
  }
  let reached = 0, step = '', detail = '', written = 0, revisions = 0
  for (const page of pages) {
    // 只读平台给出的业务说明。复核子任务的通用日志不会覆盖具体的复核轮次。
    if (!page.step || page.step === 'review' && (step === 'reviewCalc' || step === 'reviewWording')) {
      file(page)
      continue
    }
    step = page.step
    // 逐个整理数据集时，只有平台给出的「正在整理…」写明进行到哪一个，子任务的通用日志不覆盖它。
    if (step === 'arrange') detail = page.message?.startsWith('正在整理「') ? page.message.replace(/。$/, '') : detail.startsWith('正在整理「') ? detail : ''
    else detail = ['reviewCalc', 'reviewWording', 'verifyText'].includes(step) ? page.message?.replace(/。$/, '') ?? '' : ''
    if (step === 'revise') revisions++
    if (step === 'write') written = Number(/已写 (\d+) 字/.exec(page.message ?? '')?.[1] ?? written)
    const index = plan.findIndex(phase => phase.steps.includes(step))
    reached = Math.max(reached, index)
    file(page)
    const at = Date.parse(page.startedAt ?? page.timestamp ?? '')
    if (index >= 0 && !Number.isNaN(at)) starts[index] = Math.min(starts[index] ?? at, at)
  }
  const text = (pages.at(-1)?.stage === 'retrying' ? '本次请求未完成，正在自动重试' : detail || stepText[step] || '已收到请求，正在准备') + (step === 'write' && written ? `，已写约 ${written.toLocaleString('zh-CN')} 字` : '')
  // 还没有收到日志时，当前阶段显示正在准备。
  if (!pages.length) groups[reached].set(step, [])
  const lines: ProgressLine[][] = groups.map(group => [...group].map(([item, entries]) => ({
    step: item, name: item ? stepNames[item] ?? '处理中' : '准备任务', entries,
    note: item === 'write' && written ? `${written.toLocaleString('zh-CN')} 字` : item === 'revise' ? `${entries.filter(entry => entry.step === 'revise').length} 次` : '',
  })))
  return { plan, reached, text, revisions, written, starts, lines, step }
}

/** 某阶段的耗时（毫秒）：到后面第一个有记录的阶段开始为止。没有记录的阶段不显示，不作推算。 */
export function phaseMillis(starts: (number | undefined)[], index: number, end?: number) {
  const start = starts[index]
  const until = starts.slice(index + 1).find(value => value !== undefined) ?? end
  return start === undefined || until === undefined || until < start ? undefined : until - start
}

/** 耗时的展示文字，不足 1 秒按 1 秒计。 */
function spent(ms: number) {
  const seconds = Math.max(1, Math.round(ms / 1000))
  return seconds < 60 ? `${seconds} 秒` : `${Math.floor(seconds / 60)} 分 ${seconds % 60} 秒`
}

/** 完成状态停留的时长，须与 editor.css 中 agent-leave 的延迟加时长一致。 */
const finishedMillis = 2600

/**
 * 任务由进行中变为成功后，短暂保留进度卡展示完成状态，再让位给结果。
 * 在渲染期间比较前后状态，避免先卸载再出现造成闪烁；没有进度的缓存结果不展示。
 */
export function useFinished(running: boolean, succeeded: boolean) {
  const [previous, setPrevious] = useState(running)
  const [finished, setFinished] = useState(false)
  if (previous !== running) {
    setPrevious(running)
    setFinished(previous && succeeded)
  }
  useEffect(() => {
    if (!finished) return
    const timer = window.setTimeout(() => setFinished(false), finishedMillis)
    return () => window.clearTimeout(timer)
  }, [finished])
  return finished
}

/** 距上次进展超过这一时长时，如实说明正在等待，避免看起来像是卡住。 */
const quietAfterSeconds = 10

/** 每秒刷新一次当前时间，任务停止后不再计时。 */
function useNow(running: boolean) {
  const [now, setNow] = useState(() => Date.now())
  useEffect(() => {
    if (!running) return
    setNow(Date.now())
    const timer = window.setInterval(() => setNow(Date.now()), 1000)
    return () => window.clearInterval(timer)
  }, [running])
  return now
}

/** 各任务的图标，以及进行中、完成与停止时的标题。 */
const headings: Record<PiTask, { icon: LucideIcon; running: string; done: string; stopped: string }> = {
  润色: { icon: Sparkles, running: '正在润色规则', done: '规则润色完成', stopped: '规则润色已停止' },
  效果预览: { icon: FileBarChart2, running: '正在生成效果预览', done: '效果预览已生成', stopped: '效果预览已停止' },
  主题预览: { icon: FileBarChart2, running: '正在生成主题预览', done: '主题预览已生成', stopped: '主题预览已停止' },
  算子编写: { icon: PencilRuler, running: '正在编写算子', done: '算子编写完成', stopped: '算子编写已停止' },
  算子组合: { icon: PencilRuler, running: '正在组合算子', done: '算子组合完成', stopped: '算子组合已停止' },
}

/**
 * 智能体任务的进度卡：上方是标题与步骤数，中间是带耗时的阶段步骤条，下方是所选阶段的明细。
 * 阶段、计数与耗时全部来自执行日志。明细按步骤列出逐条日志与时间，默认跟随当前阶段；
 * 点击已到达的节点可回看该阶段，再点当前节点或「回到当前阶段」恢复跟随。
 * 当前阶段的明细默认滚动到最新一行，向上滚动时暂停，回到底部后恢复。
 */
export function PiAgentActivity({ pages, running, task, finished = false, onStop }: {
  pages: PiActivity[]; running: boolean; task: PiTask
  /** 任务刚刚成功（见 useFinished）：全部阶段打勾并显示总耗时，随后收起。 */
  finished?: boolean
  /** 在服务端独立执行、可离开后接回的任务才提供；停止后保留原有结果。 */
  onStop?: () => Promise<unknown>
}) {
  const list = useRef<HTMLUListElement>(null)
  const following = useRef(true)
  // 用户选中回看的阶段；未选时跟随当前阶段。重新开始任务时清除，避免停在上一次的选择。
  const [selected, setSelected] = useState<number>()
  const [wasRunning, setWasRunning] = useState(running)
  if (wasRunning !== running) {
    setWasRunning(running)
    if (running) setSelected(undefined)
  }
  const [stopping, setStopping] = useState(false)
  const [mounted] = useState(() => Date.now())
  const now = useNow(running)
  const latest = pages.at(-1)
  const { plan, reached, text, revisions, written, starts, lines, step } = activityProgress(pages, task)
  const shown = selected !== undefined && selected < reached && lines[selected].length ? selected : reached
  const reviewing = shown !== reached
  /** 切换查看的阶段；选中当前阶段等于恢复跟随。 */
  const show = (index: number) => {
    following.current = true
    setSelected(index === reached ? undefined : index)
  }
  useLayoutEffect(() => {
    const element = list.current
    // 回看已完成的阶段时从头读起，只有当前阶段跟随最新日志。
    if (element && !reviewing && following.current) element.scrollTop = element.scrollHeight
  }, [pages.length, latest?.message, shown, reviewing])
  // 模型思考期间可能较长时间没有新日志，此时如实显示距上次进展的时长。
  const [progressed, setProgressed] = useState(() => Date.now())
  useEffect(() => { setProgressed(Date.now()) }, [text])
  const quiet = Math.round((now - progressed) / 1000)
  const { icon: TaskIcon, ...heading } = headings[task]
  const state = finished ? 'done' : running ? 'active' : 'stopped'
  // 以第一条日志为起点，刷新页面后接着计时；结束后以最后一条日志为准，不再增长。
  const first = Date.parse(pages[0]?.startedAt ?? pages[0]?.timestamp ?? '') || mounted
  const last = Date.parse(latest?.timestamp ?? '') || now
  const end = running ? now : Math.max(last, first)
  const phaseStart = starts[reached] ?? first
  return <section className="agent-progress" data-state={state} aria-label={task + '进度'}>
    <header className="agent-head">
      <span className="agent-mark" aria-hidden="true"><TaskIcon size={18} /></span>
      <div>
        <strong>{finished ? heading.done : running ? heading.running : heading.stopped}</strong>
        <span className="agent-elapsed" aria-hidden="true">{finished ? '共用时 ' : '已用时 '}{spent(end - first)}
          {running && quiet >= quietAfterSeconds && ` · 最近进展 ${quiet} 秒前`}</span>
      </div>
      <span className="agent-pill">{finished ? <><Check size={13} aria-hidden />已完成</> : running ? <><i aria-hidden="true" />步骤 {reached + 1}/{plan.length}</> : '已停止'}</span>
    </header>
    <ol className="agent-phases">{plan.map((phase, index) => {
      const phaseState = finished || index < reached ? 'done' : index === reached ? state : 'todo'
      const ms = phaseState === 'done' ? phaseMillis(starts, index, finished ? end : undefined) : undefined
      // 没有日志的阶段（尚未开始或被跳过）没有明细可看，不能点击。
      const viewable = !finished && lines[index].length > 0
      return <li key={phase.label} data-state={phaseState} data-shown={viewable && shown === index || undefined} aria-current={phaseState === 'active' ? 'step' : undefined}>
        {/* 连线画在前一个节点之后，前一阶段完成时填充并有光点流向下一阶段。 */}
        {index < plan.length - 1 && <i className="agent-link" aria-hidden="true" />}
        <button type="button" className="agent-phase" disabled={!viewable} aria-pressed={viewable ? shown === index : undefined} onClick={() => show(index)}>
          <span className="agent-node" aria-hidden="true">{phaseState === 'done' && <Check size={13} strokeWidth={3} />}</span>
          <span className="agent-phase-name">{phase.label}</span>
          {phaseState === 'done' && <span className="sr-only">（已完成）</span>}
          <span className="agent-phase-time">{ms !== undefined && spent(ms)}</span>
        </button>
      </li>
    })}</ol>
    <div className="agent-detail">
      <i className="agent-track" aria-hidden="true" style={{ scale: `${finished ? 1 : (reached + .5) / plan.length} 1` }} />
      <div className="agent-status">
        <p role="status">{finished ? '全部步骤已完成。' : running ? text + '。' : `停在「${plan[reached].label}」，没有生成新的结果。`}</p>
        {running && <span className="agent-elapsed" aria-hidden="true">{spent(now - phaseStart)}</span>}
      </div>
      {reviewing && !finished && <div className="agent-review">
        <span>正在查看「{plan[shown].label}」的明细</span>
        <button type="button" className="text-button" onClick={() => show(reached)}>回到当前阶段</button>
      </div>}
      {/* 阶段变化时重建列表，让新阶段的明细重新逐行浮现。明细较长时在限定高度内滚动，须能用键盘聚焦。 */}
      <ul key={finished ? 'done' : shown} ref={list} className="agent-lines" tabIndex={finished ? undefined : 0} aria-label={finished ? undefined : `${plan[shown].label}明细`}
        onScroll={event => {
          const element = event.currentTarget
          following.current = element.scrollHeight - element.scrollTop - element.clientHeight < 24
        }}>{finished
        // 各阶段耗时已在步骤条中，这里只汇总整次任务。
        ? [['总用时', spent(end - first)], ['完成阶段', `${plan.length} 个`], ...written ? [['撰写字数', `约 ${written.toLocaleString('zh-CN')} 字`]] : [],
          ['自动修正', revisions ? `${revisions} 次` : '无需修正']].map(([name, value]) =>
          <li key={name} data-state="done"><Check size={14} aria-hidden /><span><span className="muted">{name}</span> {value}</span></li>)
        : lines[shown].map(line => {
          const current = !reviewing && line.step === step
          return <li key={line.step} data-state={!current ? 'done' : state}>
            {!current ? <Check size={14} aria-hidden /> : !running ? <PauseCircle size={14} aria-hidden />
              : line.step === 'revise' ? <RotateCcw size={14} aria-hidden /> : <ProgressSpinner />}
            <span>{line.name}</span><small>{line.note}</small>
            {line.entries.length > 0 && <ol className="agent-log">{line.entries.map((entry, index) => <li key={index} data-stage={entry.stage}>
              {entry.timestamp && <time dateTime={entry.timestamp}>{logTime.format(new Date(entry.timestamp))}</time>}
              <span>{entry.message || entry.stage}</span>
            </li>)}</ol>}
          </li>
        })}</ul>
    </div>
    {running && (onStop || revisions > 0) && <footer className="agent-foot">
      <p className="muted">{[
        onStop && '可以离开此页面，任务会继续进行，回来后接着显示进度', revisions > 0 && `已发起 ${revisions} 次自动修正`,
      ].filter(Boolean).join('。')}。</p>
      {onStop && <Button className="compact-button" busy={stopping} onClick={() => {
        setStopping(true)
        void onStop().catch(() => undefined).finally(() => setStopping(false))
      }}>{!stopping && <Square size={14} aria-hidden />}停止</Button>}
    </footer>}
  </section>
}
