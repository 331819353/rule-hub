import { BookOpen, GitCompare, PackageCheck, Rocket } from 'lucide-react'
import { useEffect, useId, useRef, useState } from 'react'
import { admin, collect, formatTime, permitted, recordPath, type ChainState, type Resource } from './api'
import type { CenterProps } from './Centers'
import { outputTypeNames, outputTypes } from './outputTypes'
import { TopicAPIDocumentPanel } from './TopicAPIDocument'
import { Badge, Button, Card, ConfirmAction, DialogHeading, Empty, ErrorNotice, Guidance, Loading, PageHead, SearchInput, Select, Success, TableScroll, TextArea, useLoad } from './ui'

type ReleaseUnit = { sectionCode: string; title: string; code: string; name: string; version: number; chainVersion?: number; latestVersion?: number; chainState?: ChainState['state'] }
/** 发行版用到的数据集修订或算子版本；没有版本号的是平台内置算子。 */
type ReleaseAsset = { kind: 'dataset' | 'operator'; id: string; code?: string; name: string; version?: number; upstream?: boolean; composite?: boolean; latestVersion?: number }
type Release = {
  version: number; topicVersion: number; units: ReleaseUnit[]; assets?: ReleaseAsset[]; outputTypes: string[]; current: boolean
  changeNote?: string; publishedAt: string; publishedBy?: string; publishedByName?: string
}
type ReleaseList = {
  items: Release[]; currentVersion: number | null; canPublish: boolean
  candidate: { topicVersion: number; units: ReleaseUnit[]; assets?: ReleaseAsset[]; problems?: string[]; changed: boolean; digest: string }
}

function unitText(unit: ReleaseUnit) {
  return `单元 v${unit.version}${unit.chainVersion ? ` · 链路 v${unit.chainVersion}` : ''}`
}

/** 数据集或算子的类别说明，显示在名称之后。 */
function assetNote(asset: ReleaseAsset) {
  if (asset.kind === 'dataset') return asset.upstream ? '上游数据集' : ''
  return !asset.version ? '内置算子' : asset.composite ? '组合算子' : '自订算子'
}

/** 对照表中的一行；同类对象按 group 归在一起。 */
type LockedRow = { key: string; group: string; name: string; note?: string; before?: string; after: string; hint?: string }

/**
 * 将要锁定的版本与当前发行版的对照，按依赖顺序列出：数据集、算子、分析单元、分析主题。变化的项目标出，便于发布前核对。
 * 数据集按编码、算子按编码对照，同一对象换了版本时显示在同一行。
 */
function LockedVersions({ candidate, current }: { candidate: ReleaseList['candidate']; current?: Release }) {
  const groups = { dataset: '数据集', operator: '算子' }
  const identity = (asset: ReleaseAsset) => asset.kind + '/' + (asset.version ? asset.code || asset.id : 'builtin')
  const text = (asset: ReleaseAsset) => asset.version ? 'v' + asset.version : '平台内置'
  const next = candidate.assets ?? []
  const previous = current?.assets ?? []
  const assetRows = (kind: ReleaseAsset['kind']): LockedRow[] => [
    ...next.filter(asset => asset.kind === kind).map(asset => {
      const before = previous.find(item => item.id === asset.id) ?? previous.find(item => identity(item) === identity(asset))
      return { key: asset.kind + asset.id, group: groups[kind], name: asset.name, note: assetNote(asset), before: before && text(before), after: text(asset),
        hint: asset.latestVersion ? `数据集最新为 v${asset.latestVersion}，单元仍使用 v${asset.version}` : undefined }
    }),
    ...previous.filter(asset => asset.kind === kind && !next.some(item => identity(item) === identity(asset)))
      .map(asset => ({ key: 'removed-' + asset.kind + asset.id, group: groups[kind], name: asset.name, note: assetNote(asset), before: text(asset), after: '已移除' })),
  ]
  const rows: LockedRow[] = [
    ...assetRows('dataset'), ...assetRows('operator'),
    ...candidate.units.map(unit => {
      const before = current?.units.find(item => item.sectionCode === unit.sectionCode)
      return { key: unit.sectionCode, group: '分析单元', name: unit.title || unit.name, before: before && unitText(before), after: unit.version ? unitText(unit) : '不可用' }
    }),
    ...(current?.units ?? []).filter(unit => !candidate.units.some(item => item.sectionCode === unit.sectionCode))
      .map(unit => ({ key: 'removed-' + unit.sectionCode, group: '分析单元', name: unit.title || unit.name, before: unitText(unit), after: '已移除' })),
    { key: 'topic', group: '分析主题', name: '分析主题', before: current && `v${current.topicVersion}`, after: candidate.topicVersion ? `v${candidate.topicVersion}` : '尚未发布' },
  ]
  return <TableScroll label="锁定的版本"><table className="centered-table">
    <thead><tr><th scope="col">类型</th><th scope="col">对象</th><th scope="col">当前发行版{current && ` R${current.version}`}</th><th scope="col">本次锁定</th></tr></thead>
    <tbody>{rows.map((row, index) => <tr key={row.key}>
      <th scope="row">{row.group === rows[index - 1]?.group ? <span className="sr-only">{row.group}</span> : row.group}</th>
      <td>{row.name}{row.note && <small className="subline">{row.note}</small>}</td><td>{row.before ?? '—'}</td>
      <td>{row.after}{current && row.before !== row.after && <> <Badge tone="warning">{row.before ? '有变化' : '新增'}</Badge></>}{row.hint && <small className="subline">{row.hint}</small>}</td></tr>)}</tbody>
  </table></TableScroll>
}

/** 发行历史中的锁定版本，顺序与发布前的对照表一致。 */
function LockedSummary({ release }: { release: Release }) {
  const assets = (kind: ReleaseAsset['kind']) => (release.assets ?? []).filter(asset => asset.kind === kind)
    .map(asset => asset.version ? `${asset.name} v${asset.version}` : `内置（${asset.name}）`).join('；')
  const rows = [
    ['数据集', assets('dataset')], ['算子', assets('operator')],
    ['分析单元', release.units.map(unit => `${unit.title || unit.name} ${unitText(unit)}`).join('；')],
    ['分析主题', `v${release.topicVersion}`],
  ].filter(([, value]) => value)
  return <dl className="release-locked">{rows.map(([label, value]) => <div key={label}><dt>{label}</dt><dd>{value}</dd></div>)}</dl>
}

/** 不能发布的原因，与发布前核对的版本一起展示。 */
function ReleaseProblems({ problems }: { problems: string[] }) {
  return <Guidance tone="warning"><p>现在还不能发布发行版：</p><ul>{problems.map((problem, index) => <li key={index}>{problem}</li>)}</ul></Guidance>
}

/** 新建发行版的内容：核对将要锁定的版本，选择可返回的类型后发布。切换主题时随 path 重新挂载，不沿用上一个主题的填写。 */
function ReleaseForm({ path, csrf, busy, setBusy, onCancel, onPublished }: {
  path: string; csrf: string; busy: boolean; setBusy: (busy: boolean) => void; onCancel: () => void; onPublished: (version: number) => void
}) {
  const result = useLoad(signal => admin<ReleaseList>(path + '/releases', { signal }), path + '/releases', { keepDataOnReload: true })
  const [types, setTypes] = useState<string[]>()
  const [note, setNote] = useState('')
  const [error, setError] = useState<unknown>()
  const attempt = useRef<{ key: string; body: string } | undefined>(undefined)
  const data = result.data
  const current = data?.items.find(item => item.current)
  const problems = data?.candidate.problems ?? []
  // 首次发布默认开放全部类型，之后沿用当前发行版的选择。
  const chosen = types ?? current?.outputTypes ?? outputTypes.map(type => type.id)
  const ready = !!data && data.canPublish && !problems.length

  /** 发布发行版；同一内容重试时沿用幂等键，避免重复产生版本。 */
  async function publish() {
    if (!data) return
    setBusy(true)
    setError(undefined)
    const body = { expectedCurrentVersion: data.currentVersion, digest: data.candidate.digest, outputTypes: chosen, changeNote: note.trim() }
    const encoded = JSON.stringify(body)
    if (attempt.current?.body !== encoded) attempt.current = { key: crypto.randomUUID(), body: encoded }
    try {
      const created = await admin<{ version: number }>(path + '/releases', { method: 'POST', csrf, key: attempt.current.key, body })
      setBusy(false)
      onPublished(created.version)
    } catch (problem) {
      setError(problem)
      setBusy(false)
      result.reload()
    }
  }

  return <>
    <div className="fields">
      {result.loading && !data && <Loading />}
      <ErrorNotice error={result.error} retry={result.reload} />
      {data && <>
        {!data.canPublish ? <Guidance tone="warning">当前账号没有发布此主题的权限。</Guidance>
          : problems.length > 0 ? <ReleaseProblems problems={problems} />
          : !data.candidate.changed && <Guidance>数据集、算子、单元与主题自 R{current?.version} 发布后没有新版本，仅在需要调整可返回的类型时再次发布。</Guidance>}
        <LockedVersions candidate={data.candidate} current={current} />
        {ready && <>
          <fieldset className="fields"><legend>开放的接口</legend>{outputTypes.map(type => <label className="check" key={type.id}>
            <input type="checkbox" checked={chosen.includes(type.id)} disabled={busy || type.id === 'conclusion'}
              onChange={event => setTypes(outputTypes.map(item => item.id).filter(id => id === type.id ? event.target.checked : chosen.includes(id)))} />
            <span><strong>{type.name}</strong> <span className="muted">{type.note}</span></span></label>)}</fieldset>
          {chosen.includes('data') && <Guidance>开放「数据」后，已授权此主题的 API Key 都能读取加工后的明细行，请确认没有不宜对外的字段。</Guidance>}
          <TextArea label="变更说明" rows={2} value={note} onChange={event => setNote(event.target.value)} />
        </>}
      </>}
      <ErrorNotice error={error} />
    </div>
    <div className="dialog-actions"><Button disabled={busy} onClick={onCancel}>取消</Button>
      <Button primary busy={busy} disabled={busy || !ready} onClick={() => void publish()}>确认发布</Button></div>
  </>
}

/** 可供选择的主题；列表页新建时先选主题，详情页只有当前主题。 */
type ReleaseTopic = { path: string; name: string; note?: string }

/** 「新建发行版」弹窗。挂载即打开，关闭后由调用方卸载。 */
function ReleaseDialog({ topics, csrf, onClose, onPublished }: {
  topics: ReleaseTopic[]; csrf: string; onClose: () => void; onPublished: (path: string, version: number) => void
}) {
  const titleId = useId()
  const dialog = useRef<HTMLDialogElement>(null)
  const [path, setPath] = useState(topics.length === 1 ? topics[0].path : '')
  const [busy, setBusy] = useState(false)
  const close = () => dialog.current?.close()
  useEffect(() => {
    const node = dialog.current
    if (node && !node.open) node.showModal()
  }, [])
  return <dialog className="dialog management-form-dialog" ref={dialog} aria-labelledby={titleId} onClose={onClose}>
    <DialogHeading id={titleId} icon={Rocket} pending={busy}>新建发行版{topics.length === 1 && ` · ${topics[0].name}`}</DialogHeading>
    <div className="fields">
      <p className="muted">发布后锁定以下版本并立即对外生效；数据集、算子、单元或主题之后的更新，须再次发布发行版才会对外提供。已有的 API Key 不会自动获得新发行版，需要在「服务授权」中勾选。</p>
      {topics.length > 1 && <Select label="分析主题" value={path} disabled={busy} onChange={event => setPath(event.target.value)}>
        <option value="">请选择要对外提供的主题</option>
        {topics.map(topic => <option key={topic.path} value={topic.path}>{topic.name}{topic.note && `（${topic.note}）`}</option>)}</Select>}
    </div>
    {path ? <ReleaseForm key={path} path={path} csrf={csrf} busy={busy} setBusy={setBusy} onCancel={close} onPublished={version => { close(); onPublished(path, version) }} />
      : <div className="dialog-actions"><Button onClick={close}>取消</Button><Button primary disabled>确认发布</Button></div>}
  </dialog>
}

/** 一个主题的发行版：当前生效版本、待发布内容、历史与接口文档。 */
function TopicReleases({ path, csrf, name }: { path: string; csrf: string; name: string }) {
  const result = useLoad(signal => admin<ReleaseList>(path + '/releases', { signal }), path + '/releases', { keepDataOnReload: true })
  const [creating, setCreating] = useState(false)
  const [feedback, setFeedback] = useState('')
  const data = result.data
  if (!data) return <>{result.loading && <Loading shape="detail" label="正在读取发行版" />}<ErrorNotice error={result.error} retry={result.reload} /></>
  const current = data.items.find(item => item.current)
  const { candidate } = data
  const blocked = !!candidate.problems?.length

  async function act(target: string, body: object) {
    await admin(path + '/releases' + target, { method: 'POST', csrf, body: { expectedCurrentVersion: data!.currentVersion, ...body } })
    result.reload()
  }

  return <>
    <Card icon={PackageCheck} title="对外版本" status={current ? <Badge tone="success">对外生效 R{current.version}</Badge> : <Badge>未对外开放</Badge>} actions={data.canPublish && <>
      {current && <ConfirmAction danger title="停止对外服务" description={`停止后，「${name}」的对外接口将不可用，历史发行版保留，可随时重新启用。`} confirmLabel="确认停止" pendingLabel="正在停止…"
        action={() => act('/deactivate', {}).then(() => setFeedback('已停止对外服务。'))}>停止对外</ConfirmAction>}
      <Button primary aria-haspopup="dialog" disabled={blocked} onClick={() => { setFeedback(''); setCreating(true) }}><Rocket size={16} aria-hidden="true" />新建发行版</Button>
    </>}>
      <div className="fields">
        <ErrorNotice error={result.error} retry={result.reload} />
        {feedback && <Success>{feedback}</Success>}
        {blocked ? <ReleaseProblems problems={candidate.problems!} />
          : !candidate.changed ? <Guidance>数据集、算子、单元与主题自 R{current?.version} 发布后没有新版本。</Guidance>
          : current ? <Guidance>有新版本尚未对外提供，发布发行版后生效。</Guidance>
          : <Guidance>发布发行版后才会对外提供服务。</Guidance>}
        <LockedVersions candidate={candidate} current={current} />
      </div>
    </Card>
    <Card icon={GitCompare} title="发行历史" help="每个发行版锁定发布时的数据集、算子、单元、链路与主题版本，上游再发布不受影响。切换后，未指定版本的调用改用所选发行版，前提是 API Key 已授权该发行版。">
      {data.items.length ? <TableScroll label="发行历史"><table className="centered-table">
        <thead><tr><th scope="col">发行版</th><th scope="col">锁定版本</th><th scope="col">输出类型</th><th scope="col">发版人</th><th scope="col">发布时间</th><th scope="col">变更说明</th>{data.canPublish && <th scope="col">操作</th>}</tr></thead>
        <tbody>{data.items.map(item => <tr key={item.version}>
          <th scope="row">R{item.version}{item.current && <> <Badge tone="success">生效中</Badge></>}</th>
          <td><LockedSummary release={item} /></td>
          <td>{outputTypeNames(item.outputTypes)}</td><td>{item.publishedByName || item.publishedBy || '—'}</td><td>{formatTime(item.publishedAt)}</td><td className="release-note">{item.changeNote || '—'}</td>
          {data.canPublish && <td>{!item.current && <ConfirmAction title={`切换到 R${item.version}`} description={`已授权 R${item.version} 的 API Key，未指定版本的调用将立即改用它；未授权的 API Key 不受影响。`} confirmLabel="确认切换" pendingLabel="正在切换…"
            action={() => act(`/${item.version}/activate`, {}).then(() => setFeedback(`已切换到 R${item.version}。`))}>切换到此版本</ConfirmAction>}</td>}
        </tr>)}</tbody>
      </table></TableScroll> : <Empty>还没有发行版。</Empty>}
    </Card>
    {current && <TopicAPIDocumentPanel path={path} csrf={csrf} version={current.version} />}
    {creating && <ReleaseDialog topics={[{ path, name }]} csrf={csrf} onClose={() => setCreating(false)}
      onPublished={(_, version) => { setFeedback(`已发布 R${version}，对外接口已切换到该版本。`); result.reload() }} />}
  </>
}

/** 数据服务的发行管理：选择主题后发布、切换对外版本并查看接口文档。 */
export function ReleaseCenter({ base, csrf, query, link, navigate, capabilities }: CenterProps) {
  const [creating, setCreating] = useState(false)
  const result = useLoad(signal => collect<Resource>('/catalog/topics', signal), base)
  const [search, setSearch] = useState('')
  const topicPath = (item: Resource) => (item.scope ? recordPath(item.scope) : base) + '/topics/' + encodeURIComponent(item.code)
  const selected = result.data?.find(item => item.code === query.get('topic') && (!query.get('scope') || item.scope === query.get('scope')))
  const rows = result.data?.filter(item => [item.code, item.name, item.description].join(' ').toLowerCase().includes(search.trim().toLowerCase()))
  const detailPath = (item: Resource) => '/service-versions?topic=' + encodeURIComponent(item.code) + (item.scope ? '&scope=' + encodeURIComponent(item.scope) : '')
  // 只列出当前账号可以发布的主题；同名主题以编码区分。
  const publishable = (result.data ?? []).filter(item => permitted(item.capabilities ?? capabilities, 'topic.publish'))
  // 选中主题后进入它的发行版详情，列表不再占用上方空间。
  if (query.get('topic')) return <>
    <PageHead title={selected?.name || query.get('topic') || ''} description="发行版、对外版本与接口文档" breadcrumb={link('/service-versions', '发行管理')}
      actions={selected && link(topicPath(selected), '查看主题')} />
    {result.loading && <Loading shape="detail" />}<ErrorNotice error={result.error} retry={result.reload} />
    {result.data && !selected && <Card><Empty>没有找到该主题，或当前账号无权查看。</Empty></Card>}
    {selected && <TopicReleases key={topicPath(selected)} path={topicPath(selected)} csrf={csrf} name={selected.name || selected.code} />}
  </>
  return <>
    <PageHead title="发行管理" help="对外服务以发行版为准：发布时锁定数据集、算子、分析单元（含链路）与分析主题的版本，之后的更新须再次发布才会对外提供。"
      actions={publishable.length > 0 && <Button primary aria-haspopup="dialog" onClick={() => setCreating(true)}><Rocket size={16} aria-hidden="true" />新建发行版</Button>} />
    <Card icon={BookOpen} title="分析主题" actions={<SearchInput label="搜索主题" placeholder="名称、编码或说明" value={search} onChange={event => setSearch(event.target.value)} />}>
      {result.loading && <Loading />}<ErrorNotice error={result.error} retry={result.reload} />
      {rows && (rows.length ? <TableScroll label="分析主题"><table className="centered-table">
        <thead><tr><th scope="col">主题</th><th scope="col">最新版本</th><th scope="col">对外状态</th><th scope="col">操作</th></tr></thead>
        <tbody>{rows.map(item => <tr key={topicPath(item)}>
          <td>{link(topicPath(item), item.name || item.code)}<small className="subline"><code>{item.code}</code></small></td>
          <td>{item.currentVersion ? `v${item.currentVersion}` : '尚未发布'}</td><td>{item.apiCallable ? <Badge tone="success">已开放</Badge> : <Badge>未开放</Badge>}</td>
          <td><Button className="compact-button" onClick={() => navigate(detailPath(item))}>查看发行版</Button></td>
        </tr>)}</tbody>
      </table></TableScroll> : <Empty>没有符合条件的分析主题。</Empty>)}
    </Card>
    {creating && <ReleaseDialog csrf={csrf} onClose={() => setCreating(false)}
      topics={publishable.map(item => ({ path: topicPath(item), name: `${item.name || item.code} · ${item.code}`, note: item.currentVersion ? undefined : '主题尚未发布' }))}
      onPublished={path => { const topic = publishable.find(item => topicPath(item) === path); if (topic) navigate(detailPath(topic)) }} />}
  </>
}
