import { useLayoutEffect, useRef } from 'react'
import { ProgressSpinner } from './ui'

// Older servers report just the stage. Current events carry the public message,
// observation time and, for a streaming model response, its attempt number.
export type PiActivity = {
  stage: string
  message?: string
  timestamp?: string
  modelAttempt?: number
}
const logTime = new Intl.DateTimeFormat('zh-CN', { hour: '2-digit', minute: '2-digit', second: '2-digit', hourCycle: 'h23' })

// A streamed entry (one with an entry number) is updated in place. A model
// response streams several blocks at once, so the matching entry is searched
// among the trailing run of numbered entries; an entry without a number (such
// as the start of the next model turn) ends that run, so numbers that restart
// in a later workflow never merge with earlier lines.
export function appendPiActivity(pages: PiActivity[], event: PiActivity, sameRequest = true) {
  if (sameRequest && event.modelAttempt) {
    for (let i = pages.length - 1; i >= 0 && pages[i].modelAttempt; i--) {
      if (pages[i].modelAttempt === event.modelAttempt) {
        pages[i] = event
        return
      }
    }
  }
  pages.push(event)
}

// PiAgentActivity shows the agent's work log as a scrolling list: each line is
// one thing it did or said (reasoning, a reply, a tool call, a validation
// result), with its time. A streaming line is updated in place. The list
// follows the newest line until the reader scrolls up, and resumes once the
// reader scrolls back to the bottom.
export function PiAgentActivity({ pages, running, task }: { pages: PiActivity[]; running: boolean; task: '润色' | '效果预览' }) {
  const list = useRef<HTMLOListElement>(null)
  const following = useRef(true)
  const latest = pages.at(-1)
  useLayoutEffect(() => {
    const element = list.current
    if (element && following.current) element.scrollTop = element.scrollHeight
  }, [pages.length, latest?.message])
  return <section className="rule-polish-activity" aria-label={'Pi Agent ' + task + '工作日志'}>
    <div className="inline-heading">
      <strong>{running && <ProgressSpinner />}Pi Agent 工作日志</strong>
      {pages.length > 0 && <span className="muted">{pages.length} 条</span>}
    </div>
    {pages.length ? <ol ref={list} className="rule-polish-log" aria-live="polite"
      onScroll={event => {
        const element = event.currentTarget
        following.current = element.scrollHeight - element.scrollTop - element.clientHeight < 24
      }}>
      {pages.map((entry, index) => <li key={index} data-stage={entry.stage}>
        {entry.timestamp && <time dateTime={entry.timestamp}>{logTime.format(new Date(entry.timestamp))}</time>}
        <span>{entry.message || `Pi Agent · ${entry.stage}`}</span>
      </li>)}
    </ol> : <p className="rule-polish-log muted" role="status">{'等待' + task + '服务响应…'}</p>}
  </section>
}
