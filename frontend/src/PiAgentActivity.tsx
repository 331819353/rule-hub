import { ChevronLeft, ChevronRight } from 'lucide-react'
import { useState } from 'react'
import { Button, ProgressSpinner } from './ui'

// Older servers report just the stage. Current events carry the public message,
// observation time and, for a streaming model response, its attempt number.
export type PiActivity = {
  stage: string
  message?: string
  timestamp?: string
  modelAttempt?: number
}
const logTime = new Intl.DateTimeFormat('zh-CN', { hour: '2-digit', minute: '2-digit', second: '2-digit', hourCycle: 'h23' })

// Consecutive updates to one streamed response share a page.
export function appendPiActivity(pages: PiActivity[], event: PiActivity, sameRequest = true) {
  if (sameRequest && event.modelAttempt && pages.at(-1)?.modelAttempt === event.modelAttempt) pages[pages.length - 1] = event
  else pages.push(event)
}

// Follow the latest entry until the reader pages back. The running indicator
// belongs to the request and stays visible while the reader browses older entries.
export function PiAgentActivity({ pages, running, task }: { pages: PiActivity[]; running: boolean; task: '润色' | '效果预览' }) {
  const [pinned, setPinned] = useState<number>()
  const last = pages.length - 1
  const index = Math.min(pinned ?? last, last)
  const latest = index === last
  const entry = pages[index]
  const message = entry ? entry.message || `Pi Agent · ${entry.stage}` : '等待' + task + '服务响应…'
  return <section className="rule-polish-activity" aria-label={'Pi Agent ' + task + '进度'}>
    <div className="inline-heading">
      <strong>{running && <ProgressSpinner />}Pi Agent</strong>
      {entry && <nav className="control-row" aria-label={task + '进度翻页'}>
        <Button className="icon-button" aria-label="上一页" disabled={index === 0} onClick={() => setPinned(index - 1)}>
          <ChevronLeft size={16} aria-hidden="true" /></Button>
        <span className="muted" aria-label={'第 ' + (index + 1) + ' 页，共 ' + pages.length + ' 页'}>{index + 1} / {pages.length}</span>
        <Button className="icon-button" aria-label="下一页" disabled={latest}
          onClick={() => setPinned(index + 1 === last ? undefined : index + 1)}>
          <ChevronRight size={16} aria-hidden="true" /></Button>
      </nav>}
    </div>
    <p className="rule-polish-log" role="status" aria-atomic="true">
      {entry?.timestamp && <time dateTime={entry.timestamp}>{logTime.format(new Date(entry.timestamp))}</time>}
      <span title={message}>{message}</span>
    </p>
    {running && !latest && <Button className="compact-button" onClick={() => setPinned(undefined)}>回到最新进度</Button>}
  </section>
}
