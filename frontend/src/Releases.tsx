import { BookOpen, GitCompare, PackageCheck, Rocket } from 'lucide-react'
import { useId, useRef, useState } from 'react'
import { admin, collect, formatTime, permitted, recordPath, type ChainState, type Resource } from './api'
import type { CenterProps } from './Centers'
import { outputTypeNames, outputTypes } from './outputTypes'
import { TopicAPIDocumentPanel } from './TopicAPIDocument'
import { Badge, Button, Card, ConfirmAction, DialogHeading, Empty, ErrorNotice, Guidance, Loading, PageHead, SearchInput, Success, TableScroll, TextArea, useLoad } from './ui'

type ReleaseUnit = { sectionCode: string; title: string; code: string; name: string; version: number; chainVersion?: number; latestVersion?: number; chainState?: ChainState['state'] }
type Release = {
  version: number; topicVersion: number; units: ReleaseUnit[]; outputTypes: string[]; current: boolean
  changeNote?: string; publishedAt: string; publishedBy?: string; publishedByName?: string
}
type ReleaseList = {
  items: Release[]; currentVersion: number | null; canPublish: boolean
  candidate: { topicVersion: number; units: ReleaseUnit[]; problems?: string[]; changed: boolean; digest: string }
}

function unitText(unit: ReleaseUnit) {
  return `单元 v${unit.version}${unit.chainVersion ? ` · 链路 v${unit.chainVersion}` : ''}`
}

/** 将要锁定的版本与当前 Release 的对照；变化的项目标出，便于发布前核对。 */
function LockedVersions({ candidate, current }: { candidate: ReleaseList['candidate']; current?: Release }) {
  const rows = [
    { key: 'topic', name: '分析主题', before: current && `主题 v${current.topicVersion}`, after: candidate.topicVersion ? `主题 v${candidate.topicVersion}` : '尚未发布' },
    ...candidate.units.map(unit => {
      const before = current?.units.find(item => item.sectionCode === unit.sectionCode)
      return { key: unit.sectionCode, name: unit.title || unit.name, before: before && unitText(before), after: unit.version ? unitText(unit) : '不可用' }
    }),
    ...(current?.units ?? []).filter(unit => !candidate.units.some(item => item.sectionCode === unit.sectionCode))
      .map(unit => ({ key: 'removed-' + unit.sectionCode, name: unit.title || unit.name, before: unitText(unit), after: '已移除' })),
  ]
  return <TableScroll label="锁定的版本"><table>
    <thead><tr><th scope="col">对象</th><th scope="col">当前 Release{current && ` R${current.version}`}</th><th scope="col">本次锁定</th></tr></thead>
    <tbody>{rows.map(row => <tr key={row.key}><th scope="row">{row.name}</th><td>{row.before ?? '—'}</td>
      <td>{row.after}{current && row.before !== row.after && <> <Badge tone="warning">{row.before ? '有变化' : '新增'}</Badge></>}</td></tr>)}</tbody>
  </table></TableScroll>
}

/** 一个主题的 Release：当前生效版本、待发布内容、历史与接口文档。 */
function TopicReleases({ path, csrf, name }: { path: string; csrf: string; name: string }) {
  const titleId = useId()
  const dialog = useRef<HTMLDialogElement>(null)
  const result = useLoad(signal => admin<ReleaseList>(path + '/releases', { signal }), path + '/releases', { keepDataOnReload: true })
  const [types, setTypes] = useState<string[]>()
  const [note, setNote] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>()
  const [feedback, setFeedback] = useState('')
  const attempt = useRef<{ key: string; body: string } | undefined>(undefined)
  const data = result.data
  if (!data) return <>{result.loading && <Loading shape="detail" label="正在读取 Release" />}<ErrorNotice error={result.error} retry={result.reload} /></>
  const current = data.items.find(item => item.current)
  const { candidate } = data
  const blocked = !!candidate.problems?.length
  // 首次发布默认开放全部类型，之后沿用当前 Release 的选择。
  const chosen = types ?? current?.outputTypes ?? outputTypes.map(type => type.id)

  async function act(target: string, body: object) {
    await admin(path + '/releases' + target, { method: 'POST', csrf, body: { expectedCurrentVersion: data!.currentVersion, ...body } })
    result.reload()
  }

  /** 发布 Release；同一内容重试时沿用幂等键，避免重复产生版本。 */
  async function publish() {
    setBusy(true)
    setError(undefined)
    const body = { expectedCurrentVersion: data!.currentVersion, digest: candidate.digest, outputTypes: chosen, changeNote: note.trim() }
    const encoded = JSON.stringify(body)
    if (attempt.current?.body !== encoded) attempt.current = { key: crypto.randomUUID(), body: encoded }
    try {
      const created = await admin<{ version: number }>(path + '/releases', { method: 'POST', csrf, key: attempt.current.key, body })
      attempt.current = undefined
      setNote('')
      setTypes(undefined)
      setFeedback(`已发布 R${created.version}，对外接口已切换到该版本。`)
      dialog.current?.close()
    } catch (problem) {
      setError(problem)
    } finally {
      setBusy(false)
      result.reload()
    }
  }

  return <>
    <Card icon={PackageCheck} title="对外版本" status={current ? <Badge tone="success">对外生效 R{current.version}</Badge> : <Badge>未对外开放</Badge>} actions={data.canPublish && <>
      {current && <ConfirmAction danger title="停止对外服务" description={`停止后，「${name}」的对外接口将不可用，历史 Release 保留，可随时重新启用。`} confirmLabel="确认停止" pendingLabel="正在停止…"
        action={() => act('/deactivate', {}).then(() => setFeedback('已停止对外服务。'))}>停止对外</ConfirmAction>}
      <Button primary aria-haspopup="dialog" disabled={blocked} onClick={() => { setError(undefined); setFeedback(''); dialog.current?.showModal() }}><Rocket size={16} aria-hidden="true" />发布 Release</Button>
    </>}>
      <div className="fields">
        <ErrorNotice error={result.error} retry={result.reload} />
        {feedback && <Success>{feedback}</Success>}
        {blocked ? <Guidance tone="warning"><p>现在还不能发布 Release：</p><ul>{candidate.problems?.map((problem, index) => <li key={index}>{problem}</li>)}</ul></Guidance>
          : !candidate.changed ? <Guidance>主题、单元与链路自 R{current?.version} 发布后没有新版本。</Guidance>
          : current ? <Guidance>有新版本尚未对外提供，发布 Release 后生效。</Guidance>
          : <Guidance>发布 Release 后才会对外提供服务。</Guidance>}
        <LockedVersions candidate={candidate} current={current} />
      </div>
    </Card>
    <Card icon={GitCompare} title="Release 历史" help="每个 Release 锁定发布时的主题、单元与链路版本，上游再发布不受影响。切换后，未指定版本的调用立即使用所选 Release。">
      {data.items.length ? <TableScroll label="Release 历史"><table>
        <thead><tr><th scope="col">Release</th><th scope="col">锁定版本</th><th scope="col">输出类型</th><th scope="col">发版人</th><th scope="col">发布时间</th><th scope="col">变更说明</th>{data.canPublish && <th scope="col">操作</th>}</tr></thead>
        <tbody>{data.items.map(item => <tr key={item.version}>
          <th scope="row">R{item.version}{item.current && <> <Badge tone="success">生效中</Badge></>}</th>
          <td>主题 v{item.topicVersion}{item.units.map(unit => <small className="subline" key={unit.sectionCode}>{unit.title || unit.name} · {unitText(unit)}</small>)}</td>
          <td>{outputTypeNames(item.outputTypes)}</td><td>{item.publishedByName || item.publishedBy || '—'}</td><td>{formatTime(item.publishedAt)}</td><td>{item.changeNote || '—'}</td>
          {data.canPublish && <td>{!item.current && <ConfirmAction title={`切换到 R${item.version}`} description={`未指定版本的对外调用将立即改用 R${item.version} 锁定的版本。`} confirmLabel="确认切换" pendingLabel="正在切换…"
            action={() => act(`/${item.version}/activate`, {}).then(() => setFeedback(`已切换到 R${item.version}。`))}>切换到此版本</ConfirmAction>}</td>}
        </tr>)}</tbody>
      </table></TableScroll> : <Empty>还没有 Release。</Empty>}
    </Card>
    {current && <TopicAPIDocumentPanel path={path} csrf={csrf} version={current.version} />}
    <dialog className="dialog management-form-dialog" ref={dialog} aria-labelledby={titleId}>
      <DialogHeading id={titleId} icon={Rocket} pending={busy}>发布 Release · {name}</DialogHeading>
      <div className="fields">
        <p className="muted">发布后锁定以下版本并立即对外生效；单元、链路或主题之后的更新，须再次发布 Release 才会对外提供。</p>
        <LockedVersions candidate={candidate} current={current} />
        <fieldset className="fields"><legend>可返回的类型</legend>{outputTypes.map(type => <label className="check" key={type.id}>
          <input type="checkbox" checked={chosen.includes(type.id)} disabled={busy || type.id === 'conclusion'}
            onChange={event => setTypes(outputTypes.map(item => item.id).filter(id => id === type.id ? event.target.checked : chosen.includes(id)))} />
          <span><strong>{type.name}</strong> <code>{type.id}</code> <span className="muted">{type.note}</span></span></label>)}</fieldset>
        {chosen.includes('data') && <Guidance>开放「数据」后，已授权此主题的 API Key 都能读取加工后的明细行，请确认没有不宜对外的字段。</Guidance>}
        <TextArea label="变更说明" rows={2} value={note} onChange={event => setNote(event.target.value)} />
        <ErrorNotice error={error} />
      </div>
      <div className="dialog-actions"><Button disabled={busy} onClick={() => dialog.current?.close()}>取消</Button>
        <Button primary busy={busy} disabled={busy || blocked} onClick={() => void publish()}>确认发布</Button></div>
    </dialog>
  </>
}

/** 数据服务的 Release 管理：选择主题后发布、切换对外版本并查看接口文档。 */
export function ReleaseCenter({ base, csrf, query, link, navigate, capabilities }: CenterProps) {
  const result = useLoad(signal => collect<Resource>('/catalog/topics', signal), base)
  const [search, setSearch] = useState('')
  const topicPath = (item: Resource) => (item.scope ? recordPath(item.scope) : base) + '/topics/' + encodeURIComponent(item.code)
  const selected = result.data?.find(item => item.code === query.get('topic') && (!query.get('scope') || item.scope === query.get('scope')))
  const rows = result.data?.filter(item => [item.code, item.name, item.description].join(' ').toLowerCase().includes(search.trim().toLowerCase()))
  // 选中主题后进入它的 Release 详情，列表不再占用上方空间。
  if (query.get('topic')) return <>
    <PageHead title={selected?.name || query.get('topic') || ''} description="Release、对外版本与接口文档" breadcrumb={link('/service-versions', 'Release 管理')}
      actions={<>{selected && link(topicPath(selected), '查看主题')}{permitted(capabilities, 'apiKey.manage') && link('/api-keys', '服务授权')}</>} />
    {result.loading && <Loading shape="detail" />}<ErrorNotice error={result.error} retry={result.reload} />
    {result.data && !selected && <Card><Empty>没有找到该主题，或当前账号无权查看。</Empty></Card>}
    {selected && <TopicReleases key={topicPath(selected)} path={topicPath(selected)} csrf={csrf} name={selected.name || selected.code} />}
  </>
  return <>
    <PageHead title="Release 管理" help="对外服务以 Release 为准：发布时锁定分析主题、分析单元与算子链路的当前版本，之后的更新须再次发布才会对外提供。"
      actions={permitted(capabilities, 'apiKey.manage') && link('/api-keys', '服务授权')} />
    <Card icon={BookOpen} title="分析主题" actions={<SearchInput label="搜索主题" placeholder="名称、编码或说明" value={search} onChange={event => setSearch(event.target.value)} />}>
      {result.loading && <Loading />}<ErrorNotice error={result.error} retry={result.reload} />
      {rows && (rows.length ? <TableScroll label="分析主题"><table>
        <thead><tr><th scope="col">主题</th><th scope="col">最新版本</th><th scope="col">对外状态</th><th scope="col">操作</th></tr></thead>
        <tbody>{rows.map(item => <tr key={topicPath(item)}>
          <td>{link(topicPath(item), item.name || item.code)}<small className="subline"><code>{item.code}</code></small></td>
          <td>{item.currentVersion ? `v${item.currentVersion}` : '尚未发布'}</td><td>{item.apiCallable ? <Badge tone="success">已开放</Badge> : <Badge>未开放</Badge>}</td>
          <td><Button className="compact-button" onClick={() => navigate('/service-versions?topic=' + encodeURIComponent(item.code) + (item.scope ? '&scope=' + encodeURIComponent(item.scope) : ''))}>查看 Release</Button></td>
        </tr>)}</tbody>
      </table></TableScroll> : <Empty>没有符合条件的分析主题。</Empty>)}
    </Card>
  </>
}
