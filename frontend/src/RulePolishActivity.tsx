import { ChevronLeft, ChevronRight, LoaderCircle } from 'lucide-react'
import { useState } from 'react'
import { Button } from './ui'

// These labels correspond to events from the Pi tools. Only the initial wait
// comes from the browser, immediately after it starts the request.
const activityLabels = {
  requested: '已提交润色请求，正在等待 Pi Agent 响应。',
  planning: '正在制定本次规则的润色计划。',
  executing: '正在按计划整理逻辑规则和样式规则。',
  validating: '正在校验规则来源、分组和数据集范围。',
  repairing: '正在根据校验反馈修正候选规则。',
  reviewing: '正在复核润色结果和待确认事项。',
  retrying: '正在重试润色请求。',
}
export type PolishActivity = keyof typeof activityLabels

// Follow new events until the reader pages back. Reaching the newest page
// resumes following, and a finished run can still be browsed without a spinner.
export function RulePolishActivity({ pages, running }: { pages: PolishActivity[]; running: boolean }) {
  const [pinned, setPinned] = useState<number>()
  const last = pages.length - 1
  const index = Math.min(pinned ?? last, last)
  const latest = index === last
  return <section className="rule-polish-activity" aria-label="Pi Agent 润色进度">
    <div className="inline-heading">
      <strong>Pi Agent</strong>
      <nav className="control-row" aria-label="润色进度翻页">
        <Button className="icon-button" aria-label="上一页" disabled={index === 0} onClick={() => setPinned(index - 1)}>
          <ChevronLeft size={16} aria-hidden="true" /></Button>
        <span className="muted" aria-label={'第 ' + (index + 1) + ' 页，共 ' + pages.length + ' 页'}>{index + 1} / {pages.length}</span>
        <Button className="icon-button" aria-label="下一页" disabled={latest}
          onClick={() => setPinned(index + 1 === last ? undefined : index + 1)}>
          <ChevronRight size={16} aria-hidden="true" /></Button>
      </nav>
    </div>
    <p className={running && latest ? 'loading' : undefined} role="status" aria-atomic="true">
      {running && latest && <LoaderCircle size={16} aria-hidden="true" />}{activityLabels[pages[index]]}
    </p>
    {running && !latest && <Button className="compact-button" onClick={() => setPinned(undefined)}>回到最新进度</Button>}
  </section>
}
