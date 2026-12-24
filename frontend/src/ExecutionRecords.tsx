import { Activity, CircleCheck, CircleX, History } from 'lucide-react'
import { useState } from 'react'
import { collect, formatTime, recordPath } from './api'
import type { CenterProps } from './Centers'
import { ManagementMetrics } from './ManagementMetrics'
import { Badge, Card, Empty, ErrorNotice, Loading, PageHead, SearchInput, Select, TableScroll, useLoad } from './ui'

/** 一次链路执行：单元编排，或对外调用中某个单元的执行。 */
type ChainRun = {
  id: string; scope: string; kind: 'orchestrate' | 'service'; sceneCode: string; sceneName: string; available?: boolean
  topicCode?: string; topicName?: string; actor: string; actorName?: string; requestId: string
  unitVersion?: number; chainVersion?: number; releaseVersion?: number
  steps: number; sourceRows: number; outputRows: number; error?: string; cancelled?: boolean; durationMs: number; at: string
}

const kinds: Record<ChainRun['kind'], string> = { orchestrate: '单元编排', service: '对外调用' }

/** 执行结果。主动停止或被新任务取代的执行不算失败。 */
function outcome(run: ChainRun) {
  return run.cancelled ? 'cancelled' as const : run.error ? 'fail' as const : 'ok' as const
}

/** 毫秒数按长短选用单位，编排通常以分钟计。 */
function duration(millis: number) {
  if (millis < 1000) return millis + ' ms'
  const seconds = Math.round(millis / 1000)
  return seconds < 60 ? (millis / 1000).toFixed(1) + ' 秒' : Math.floor(seconds / 60) + ' 分 ' + seconds % 60 + ' 秒'
}

/** 执行时使用的版本，未发布的草稿没有版本号。 */
function versionText(run: ChainRun) {
  return [run.unitVersion && '单元 v' + run.unitVersion, run.chainVersion && '链路 v' + run.chainVersion, run.releaseVersion && '发行版 R' + run.releaseVersion].filter(Boolean).join(' · ')
}

/** 执行记录：单元编排与对外调用中的链路执行，按时间倒序。只有统计与失败原因，不含业务数据。 */
export function ExecutionRecords({ link, title }: CenterProps & { title: string }) {
  const result = useLoad(signal => collect<ChainRun>('/catalog/chain-runs', signal), '/catalog/chain-runs', { keepDataOnReload: true })
  const [search, setSearch] = useState('')
  const [kind, setKind] = useState('')
  const [status, setStatus] = useState('')
  const words = search.trim().toLowerCase()
  const visible = result.data?.filter(run => (!kind || run.kind === kind) && (!status || status === outcome(run)) &&
    [run.sceneName, run.sceneCode, run.topicName, run.topicCode, run.requestId, run.actorName, run.actor, run.error].join(' ').toLowerCase().includes(words))
  const count = (wanted: ReturnType<typeof outcome>) => visible?.filter(run => outcome(run) === wanted).length
  const filtered = Boolean(search || kind || status)
  return <>
    <PageHead title={title} help="单元编排：在分析单元中开始编排或重新编排时的执行，沿用当日缓存的预览不计。对外调用：按发行版调用主题时各单元的链路执行，仅管理员可见。展示最近 200 条，只存统计与失败原因。" />
    <ManagementMetrics label="筛选范围内的执行统计" metrics={[
      { label: '筛选结果', value: visible?.length, icon: Activity, tint: 'blue' },
      { label: '通过', value: count('ok'), icon: CircleCheck, tint: 'mint' },
      { label: '失败', value: count('fail'), icon: CircleX, tint: 'orange' },
    ]} />
    <Card icon={History} title="最近执行" actions={<>
      <SearchInput label="筛选记录" value={search} onChange={event => setSearch(event.target.value)} placeholder="单元、主题、发起人或错误" />
      <Select label="执行类型" value={kind} onChange={event => setKind(event.target.value)}><option value="">全部类型</option>
        {Object.entries(kinds).map(([key, label]) => <option key={key} value={key}>{label}</option>)}</Select>
      <Select label="执行状态" value={status} onChange={event => setStatus(event.target.value)}><option value="">全部状态</option><option value="ok">通过</option><option value="fail">失败</option><option value="cancelled">已停止</option></Select>
    </>}>
      <ErrorNotice error={result.error} retry={result.reload} />
      {result.loading && !result.data && <Loading />}
      {visible && (visible.length ? <TableScroll label="执行记录"><table className="centered-table">
        <thead><tr><th scope="col">分析单元</th><th scope="col">类型</th><th scope="col">执行时间与发起人</th><th scope="col">状态</th><th scope="col">来源 → 输出</th><th scope="col">步骤与耗时</th></tr></thead>
        <tbody>{visible.map(run => <tr key={run.id}>
          <td>{run.available ? link(recordPath(run.scope) + '/scenes/' + encodeURIComponent(run.sceneCode), run.sceneName || run.sceneCode) : run.sceneName}
            <small className="subline">{run.kind === 'orchestrate' ? '依据当前草稿' : [run.topicName || run.topicCode, versionText(run)].filter(Boolean).join(' · ')}</small></td>
          <td>{kinds[run.kind]}</td>
          <td>{formatTime(run.at)}<small className="subline">{run.actorName || run.actor}</small></td>
          <td><Badge tone={({ ok: 'success', fail: 'danger', cancelled: 'neutral' } as const)[outcome(run)]}>{{ ok: '通过', fail: '失败', cancelled: '已停止' }[outcome(run)]}</Badge>{run.error && !run.cancelled && <><p className="run-error">{run.error}</p>{run.requestId && <small className="subline">请求 ID {run.requestId}</small>}</>}</td>
          <td>{run.sourceRows.toLocaleString()} → {run.outputRows.toLocaleString()} 行</td>
          <td>{run.steps > 0 && run.steps + ' 步 · '}{duration(run.durationMs)}</td>
        </tr>)}</tbody>
      </table></TableScroll> : <Empty kind={filtered ? 'filter' : 'empty'}>{filtered ? '没有符合条件的执行记录。' : '还没有执行记录。在分析单元中开始编排，或通过接口调用主题后，会记录在这里。'}</Empty>)}
    </Card>
  </>
}
