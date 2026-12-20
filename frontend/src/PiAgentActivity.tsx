import { Check, Circle, Square } from 'lucide-react'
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
    { label: '独立复核', steps: ['review', 'reviewCalc', 'reviewWording'] },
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
  revise: '核对发现需要更正的内容，正在自动修正', review: '正在独立复核规则', reviewCalc: '正在复核计算条件', reviewWording: '正在复核表述条件',
  verifyText: '正在核对结论中的比较与名次', recompute: '主结论已生成，正在等待独立重算并比对结果', test: '正在试算，确认结果正确',
}

/**
 * 由执行日志得出页面进度：已到达的最远阶段、当前在做的事、撰写字数与自动修正次数。
 * 修正时会回头重新计算，阶段不倒退，由当前说明如实反映正在做什么。
 */
export function activityProgress(pages: PiActivity[], task: PiTask) {
  const plan = phases[task]
  let reached = 0, step = '', detail = '', written = 0, revisions = 0
  for (const page of pages) {
    if (!page.step) continue
    // 只读平台给出的业务说明。复核子任务的通用日志不会覆盖具体的复核轮次。
    if (page.step === 'review' && (step === 'reviewCalc' || step === 'reviewWording')) continue
    step = page.step
    detail = ['reviewCalc', 'reviewWording', 'verifyText'].includes(step) ? page.message?.replace(/。$/, '') ?? '' : ''
    if (step === 'revise') revisions++
    if (step === 'write') written = Number(/已写 (\d+) 字/.exec(page.message ?? '')?.[1] ?? written)
    const index = plan.findIndex(phase => phase.steps.includes(step))
    reached = Math.max(reached, index)
  }
  const text = (pages.at(-1)?.stage === 'retrying' ? '本次请求未完成，正在自动重试' : detail || stepText[step] || '已收到请求，正在准备') + (step === 'write' && written ? `，已写约 ${written.toLocaleString('zh-CN')} 字` : '')
  return { plan, reached, text, revisions }
}

/** 距上次进展超过这一时长时，如实说明正在等待，避免看起来像是卡住。 */
const quietAfterSeconds = 10

/**
 * 已用时间：以任务第一条日志为起点，刷新页面后接着计时。updates 变化表示有新进展；
 * 模型思考期间可能较长时间没有新日志，此时显示距上次进展的真实时长。
 */
function Elapsed({ since, updates }: { since?: string; updates: string }) {
  const [now, setNow] = useState(() => Date.now())
  const [mounted] = useState(() => Date.now())
  const [progressed, setProgressed] = useState(() => Date.now())
  useEffect(() => { setProgressed(Date.now()) }, [updates])
  useEffect(() => {
    const timer = window.setInterval(() => setNow(Date.now()), 1000)
    return () => window.clearInterval(timer)
  }, [])
  const seconds = Math.max(0, Math.round((now - (since ? Date.parse(since) : mounted)) / 1000))
  const quiet = Math.round((now - progressed) / 1000)
  return <span className="agent-elapsed" aria-hidden="true">{quiet >= quietAfterSeconds && `最近进展 ${quiet} 秒前 · `}已用时 {seconds < 60 ? `${seconds} 秒` : `${Math.floor(seconds / 60)} 分 ${seconds % 60} 秒`}</span>
}

// PiAgentActivity shows what the agent is doing in business terms: the phases
// of the task, the current action and the time spent. The detailed business
// steps remain available to review without including tool inputs or output rows.
// It follows the newest line until the reader scrolls up, and resumes once the
// reader scrolls back to the bottom.
export function PiAgentActivity({ pages, running, task, onStop }: {
  pages: PiActivity[]; running: boolean; task: PiTask
  /** 在服务端独立执行、可离开后接回的任务才提供；停止后保留原有结果。 */
  onStop?: () => Promise<unknown>
}) {
  const list = useRef<HTMLOListElement>(null)
  const following = useRef(true)
  const [detailed, setDetailed] = useState(false)
  const [stopping, setStopping] = useState(false)
  const latest = pages.at(-1)
  useLayoutEffect(() => {
    const element = list.current
    if (element && following.current) element.scrollTop = element.scrollHeight
  }, [pages.length, latest?.message, detailed])
  const { plan, reached, text, revisions } = activityProgress(pages, task)
  return <section className="agent-progress" aria-label={task + '进度'}>
    <ol className="agent-phases">{plan.map((phase, index) => {
      const state = index < reached ? 'done' : index === reached ? running ? 'active' : 'stopped' : 'todo'
      return <li key={phase.label} data-state={state} aria-current={state === 'active' ? 'step' : undefined}>
        {state === 'done' ? <Check size={14} aria-hidden /> : state === 'active' ? <ProgressSpinner /> : <Circle size={14} aria-hidden />}
        <span>{phase.label}</span>{state === 'done' && <span className="sr-only">（已完成）</span>}
      </li>
    })}</ol>
    <div className="agent-status">
      <p role="status">{running ? text + '。' : `停在「${plan[reached].label}」，没有生成新的结果。`}</p>
      {running && <Elapsed since={pages[0]?.timestamp} updates={text} />}
      {running && onStop && <Button className="compact-button" busy={stopping} onClick={() => {
        setStopping(true)
        void onStop().catch(() => undefined).finally(() => setStopping(false))
      }}>{!stopping && <Square size={14} aria-hidden />}停止</Button>}
    </div>
    {running && (onStop || revisions > 0) && <p className="muted">{[
      onStop && '可以离开此页面，任务会继续进行，回来后接着显示进度', revisions > 0 && `已发起 ${revisions} 次自动修正`,
    ].filter(Boolean).join('。')}。</p>}
    {pages.length > 0 && <details className="rule-flow-disclosure" onToggle={event => setDetailed(event.currentTarget.open)}>
      <summary>查看详细日志<span className="disclosure-count">{pages.length}</span></summary>
      {detailed && <ol ref={list} className="rule-polish-log"
        onScroll={event => {
          const element = event.currentTarget
          following.current = element.scrollHeight - element.scrollTop - element.clientHeight < 24
        }}>
        {pages.map((entry, index) => <li key={index} data-stage={entry.stage}>
          {entry.timestamp && <time dateTime={entry.timestamp}>{logTime.format(new Date(entry.timestamp))}</time>}
          <span>{entry.message || entry.stage}</span>
        </li>)}
      </ol>}
    </details>}
  </section>
}
