import { Rocket, Waypoints } from 'lucide-react'
import { useId, useRef, useState } from 'react'
import { admin, formatTime, type ChainState } from './api'
import { Badge, Button, DialogHeading, Empty, ErrorNotice, Guidance, Loading, Success, TableScroll, TextInput, useLoad } from './ui'

type ChainVersion = { version: number; unitVersion: number; steps?: number; changeNote?: string; publishedAt: string; publishedBy?: string; publishedByName?: string }
type ChainList = { items: ChainVersion[]; chain: ChainState; publishable?: { ready: boolean; reason?: string; generatedAt?: string }; /** 草稿在发布后又有修改，再次编排不能用于已发布版本。 */ draftAhead?: boolean }

/** 单元与链路版本的组合，以及链路是否跟上单元最新版本。主题页、发行版页与单元页共用。 */
export function ChainBadges({ chain, latest }: { chain?: ChainState; latest?: number | null }) {
  if (!chain || !latest) return null
  return <>
    <Badge>单元 v{chain.unitVersion || latest}</Badge>
    {!!chain.version && <Badge>链路 v{chain.version}</Badge>}
    {chain.state === 'stale' && <Badge tone="warning">链路待更新</Badge>}
    {chain.state === 'missing' && <Badge tone="warning">尚无链路</Badge>}
  </>
}

/**
 * 分析单元的算子链路版本：列出历史，并可在单元不变时把最近一次编排单独发布为新版本。
 * 发布单元时若链路有变化会自动产生新版本；单元先发布、后编排时，编排完成后自动补发。这里用于更换已就绪的链路，
 * 或结论有未通过的核验、需要人工确认的情况。
 */
export function OperatorChains({ path, csrf, canPublish, revision, onPublished }: {
  path: string; csrf: string; canPublish: boolean
  /** 单元版本变化时重新读取。 */
  revision: string
  onPublished: () => void
}) {
  const titleId = useId()
  const dialog = useRef<HTMLDialogElement>(null)
  const [open, setOpen] = useState(false)
  const result = useLoad(signal => admin<ChainList>(path + '/chains', { signal }), path + '/chains/' + revision + '/' + open, {})
  const [note, setNote] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>()
  const [feedback, setFeedback] = useState('')
  const data = result.data
  const latest = data?.items[0]?.version ?? 0
  // 下一步取决于现状：已有可用的编排就直接发布；草稿已改动时原因在下方说明；其余情况重新编排，完成后会自动发布链路。
  const nextStep = data?.publishable?.ready ? '最近一次编排可用于最新版本，请在下方发布链路。'
    : data?.draftAhead ? '' : '请重新编排，结论通过核验后会自动发布对应的链路。'

  async function publish() {
    setBusy(true)
    setError(undefined)
    setFeedback('')
    try {
      const created = await admin<ChainVersion>(path + '/chains', { method: 'POST', csrf, body: { expectedChainVersion: latest, changeNote: note.trim() } })
      setNote('')
      setFeedback(`已发布链路 v${created.version}。`)
      result.reload()
      onPublished()
    } catch (problem) {
      setError(problem)
    } finally {
      setBusy(false)
    }
  }

  return <>
    <Button aria-haspopup="dialog" onClick={() => { setOpen(true); setFeedback(''); setError(undefined); dialog.current?.showModal() }}>
      <Waypoints size={16} aria-hidden="true" />链路版本{data && (data.chain.state === 'stale' || data.chain.state === 'missing') && <Badge tone="warning">{data.chain.state === 'stale' ? '待更新' : '尚无'}</Badge>}
    </Button>
    <dialog className="dialog management-form-dialog" ref={dialog} aria-labelledby={titleId} onClose={() => setOpen(false)}>
      <DialogHeading id={titleId} icon={Waypoints} pending={busy}>算子链路版本</DialogHeading>
      {open && <div className="fields">
        {result.loading && !data && <Loading />}
        <ErrorNotice error={result.error} retry={result.reload} />
        {data?.chain.state === 'stale' && <Guidance tone="warning">最新单元版本还没有对应的链路，主题会继续使用单元 v{data.chain.unitVersion} 与链路 v{data.chain.version}，且不能发布发行版。{nextStep}</Guidance>}
        {data?.chain.state === 'missing' && <Guidance tone="warning">该单元还没有可用的算子链路，引用它的主题暂不能计算。{nextStep}</Guidance>}
        {data?.chain.state === 'none' && <Guidance>该单元没有规则或需要计算的指标，不需要算子链路。</Guidance>}
        {canPublish && data?.publishable && data.chain.state !== 'none' && (data.publishable.ready ? <>
          <p className="muted">最近一次编排生成于 {formatTime(data.publishable.generatedAt ?? '')}，可发布为链路 v{latest + 1}。</p>
          <TextInput label="变更说明" value={note} maxLength={200} onChange={event => setNote(event.target.value)} />
          <div className="actions"><Button primary busy={busy} disabled={busy} onClick={() => void publish()}>{!busy && <Rocket size={16} aria-hidden="true" />}发布链路</Button></div>
        </> : <p className="muted">{data.publishable.reason}</p>)}
        <ErrorNotice error={error} />
        {feedback && <Success>{feedback}</Success>}
        {data && (data.items.length ? <TableScroll label="链路版本"><table>
          <thead><tr><th scope="col">链路</th><th scope="col">依据单元</th><th scope="col">步骤</th><th scope="col">发版人</th><th scope="col">发布时间</th><th scope="col">变更说明</th></tr></thead>
          <tbody>{data.items.map(item => <tr key={item.version}>
            <th scope="row">v{item.version}{item.version === data.chain.version && <> <Badge tone="success">使用中</Badge></>}</th>
            <td>v{item.unitVersion}</td><td>{item.steps ?? '—'}</td><td>{item.publishedByName || item.publishedBy || '—'}</td><td>{formatTime(item.publishedAt)}</td><td>{item.changeNote || '—'}</td>
          </tr>)}</tbody>
        </table></TableScroll> : data.chain.state !== 'none' && <Empty>还没有链路版本。</Empty>)}
      </div>}
    </dialog>
  </>
}
