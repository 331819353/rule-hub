import { ChevronRight, Waypoints, Workflow } from 'lucide-react'
import { useEffect, useId, useRef, useState } from 'react'
import { admin, collect, formatTime, recordPath } from './api'
import type { CenterProps } from './Centers'
import { ChainFlowDiagram, chainOutline, type ChainFlow } from './ProcessingChains'
import { Badge, Button, Card, DialogHeading, Empty, ErrorNotice, Loading, PageHead, SearchInput, Select, TableScroll, useLoad } from './ui'

/** 一个链路版本：依据的单元版本、发布信息与步骤。 */
type ChainVersion = { version: number; unitVersion: number; publishedAt: string; publishedBy?: string; publishedByName?: string; changeNote?: string }
/** 清单中的一条链路：所属分析单元及其使用中的版本。 */
type ChainEntry = ChainVersion & { code: string; name: string; scope: string; currentVersion: number; state: string; flow: ChainFlow }

/** 概览中每条输出最多列出的步骤数，其余在流程图中查看。 */
const outlineLimit = 8

/** 算子链路概览：数据集与各步骤依次相连，多个输出各占一行。 */
function ChainOutline({ flow }: { flow: ChainFlow }) {
  const lines = chainOutline(flow)
  if (!lines.length) return <span className="muted">固定计算模板，没有逐步的算子</span>
  return <div className="chain-outline">{lines.map((line, index) => <ol key={index}>
    <li data-source><span>{line.sources.join('、')}</span></li>
    {line.steps.slice(0, outlineLimit).map((title, step) => <li key={step}><ChevronRight size={14} aria-hidden="true" /><span>{title}</span></li>)}
    {line.steps.length > outlineLimit && <li>等 {line.steps.length} 步</li>}
  </ol>)}</div>
}

/** 一条链路的流程图。默认展示使用中的版本，可切换查看历史版本。 */
function ChainViewer({ entry, link, onClose }: { entry: ChainEntry; link: CenterProps['link']; onClose: () => void }) {
  const titleId = useId()
  const dialog = useRef<HTMLDialogElement>(null)
  const path = recordPath(entry.scope) + '/scenes/' + encodeURIComponent(entry.code)
  const [version, setVersion] = useState(entry.version)
  const history = useLoad(signal => admin<{ items: ChainVersion[] }>(path + '/chains', { signal }), path + '/chains')
  const detail = useLoad(signal => admin<ChainVersion & { flow: ChainFlow }>(path + '/chains/' + version, { signal }), path + '/chains/' + version)
  useEffect(() => {
    const node = dialog.current
    if (node && !node.open) node.showModal()
  }, [])
  const shown = detail.data
  const versions = history.data?.items ?? [entry]
  return <dialog className="dialog chain-dialog" ref={dialog} aria-labelledby={titleId} onClose={onClose}>
    <DialogHeading id={titleId} icon={Workflow}>{entry.name || entry.code}的算子链路</DialogHeading>
    <div className="chain-facts">
      <Select label="链路版本" value={String(version)} onChange={event => setVersion(Number(event.target.value))}>{versions.map(item =>
        <option key={item.version} value={item.version}>v{item.version}{item.version === entry.version ? '（使用中）' : ''}</option>)}</Select>
      <dl>
        <div><dt>所属分析单元</dt><dd>{link(path, entry.name || entry.code)}{shown && ` v${shown.unitVersion}`}</dd></div>
        <div><dt>修改时间</dt><dd>{shown ? formatTime(shown.publishedAt) : '—'}</dd></div>
        <div><dt>修改人</dt><dd>{shown?.publishedByName || shown?.publishedBy || '—'}</dd></div>
        {shown?.changeNote && <div><dt>变更说明</dt><dd>{shown.changeNote}</dd></div>}
      </dl>
    </div>
    <ErrorNotice error={history.error} retry={history.reload} />
    <ErrorNotice error={detail.error} retry={detail.reload} />
    {detail.loading && !shown && <Loading />}
    {shown && <ChainFlowDiagram flow={shown.flow} title={entry.name || entry.code} />}
  </dialog>
}

/**
 * 链路清单：每个分析单元使用中的算子链路是怎样的、属于哪个单元、版本与修改时间。
 * 链路在分析单元中编排与发布，这里只供查看。
 */
export function ChainCatalog({ link, title }: CenterProps & { title: string }) {
  const result = useLoad(signal => collect<ChainEntry>('/catalog/chains', signal), '/catalog/chains', { keepDataOnReload: true })
  const [search, setSearch] = useState('')
  const [opened, setOpened] = useState<ChainEntry>()
  const words = search.trim().toLowerCase()
  const rows = result.data?.filter(item => [item.code, item.name, ...chainOutline(item.flow).flatMap(line => [...line.sources, ...line.steps])].join(' ').toLowerCase().includes(words))
  return <>
    <PageHead title={title} help="各分析单元正在使用的算子链路。链路在分析单元中编排，发布后在此查看流程图与历史版本；还没有链路的单元不在清单中。" />
    <Card icon={Waypoints} title="算子链路" actions={<SearchInput label="筛选链路" placeholder="分析单元、数据集或算子" value={search} onChange={event => setSearch(event.target.value)} />}>
      {result.loading && !result.data && <Loading />}<ErrorNotice error={result.error} retry={result.reload} />
      {rows && (rows.length ? <TableScroll label="链路清单"><table className="centered-table">
        <thead><tr><th scope="col">算子链路</th><th scope="col">所属分析单元</th><th scope="col">版本</th><th scope="col">修改时间</th><th scope="col">操作</th></tr></thead>
        <tbody>{rows.map(item => <tr key={item.scope + '/' + item.code}>
          <td><ChainOutline flow={item.flow} /></td>
          <td>{link(recordPath(item.scope) + '/scenes/' + encodeURIComponent(item.code), item.name || item.code)}<small className="subline"><code>{item.code}</code></small></td>
          <td>v{item.version}<small className="subline">依据单元 v{item.unitVersion}</small>{item.state === 'stale' && <Badge tone="warning">单元已更新到 v{item.currentVersion}</Badge>}</td>
          <td>{formatTime(item.publishedAt)}<small className="subline">{item.publishedByName || item.publishedBy}</small></td>
          <td><Button className="compact-button" aria-haspopup="dialog" onClick={() => setOpened(item)}><Workflow size={16} aria-hidden="true" />查看链路</Button></td>
        </tr>)}</tbody>
      </table></TableScroll> : <Empty kind={search ? 'filter' : 'empty'}>{search ? '没有符合条件的链路。' : '还没有已发布的算子链路。'}</Empty>)}
    </Card>
    {opened && <ChainViewer entry={opened} link={link} onClose={() => setOpened(undefined)} />}
  </>
}
