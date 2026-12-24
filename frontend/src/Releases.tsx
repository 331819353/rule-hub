import { BookOpen, GitCompare, PackageCheck, Rocket } from 'lucide-react'
import { useEffect, useId, useRef, useState } from 'react'
import { admin, formatTime, type ChainState } from './api'
import type { CenterProps } from './Centers'
import { outputTypeNames, outputTypes } from './outputTypes'
import { loadAllSubjects, loadSubjects, subjectKinds, subjectName, type Subject, type SubjectKind } from './subjects'
import { TopicAPIDocumentPanel } from './TopicAPIDocument'
import { Badge, Button, Card, ConfirmAction, DialogHeading, Empty, ErrorNotice, Guidance, Loading, PageHead, SearchInput, Segmented, Select, Success, TableScroll, TextArea, useLoad } from './ui'

type ReleaseUnit = { sectionCode: string; title: string; code: string; name: string; version: number; chainVersion?: number; latestVersion?: number; chainState?: ChainState['state'] }
/** 发行版用到的数据集修订或算子版本；没有版本号的是平台内置算子。 */
type ReleaseAsset = { kind: 'dataset' | 'operator'; id: string; code?: string; name: string; version?: number; upstream?: boolean; composite?: boolean; latestVersion?: number }
/** 数据集发行版公开哪些字段，哪些字段可用来筛选。 */
type DatasetSelection = { publicFieldIds: string[]; filterFieldIds: string[] }
type DatasetField = { id: string; field: string; name: string; type: string; public: boolean; filterable: boolean; canFilter: boolean }
type DatasetParameter = { name: string; label?: string; type: string; shape?: string; required: boolean; description?: string }
type Release = {
  version: number; topicVersion: number; units: ReleaseUnit[]; assets?: ReleaseAsset[]; outputTypes: string[]; current: boolean
  /** 仅数据集发行版返回：公开与可筛选的字段。 */
  dataset?: DatasetSelection
  changeNote?: string; publishedAt: string; publishedBy?: string; publishedByName?: string
}
type ReleaseList = {
  items: Release[]; currentVersion: number | null; canPublish: boolean
  candidate: { topicVersion: number; units: ReleaseUnit[]; assets?: ReleaseAsset[]; problems?: string[]; changed: boolean; digest: string
    dataset?: { fields: DatasetField[]; parameters: DatasetParameter[] } }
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
function LockedVersions({ kind, candidate, current }: { kind: SubjectKind; candidate: ReleaseList['candidate']; current?: Release }) {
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
    ...(kind === 'topic' ? [{ key: 'topic', group: '分析主题', name: '分析主题', before: current && `v${current.topicVersion}`, after: candidate.topicVersion ? `v${candidate.topicVersion}` : '尚未发布' }] : []),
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
function LockedSummary({ kind, release }: { kind: SubjectKind; release: Release }) {
  const assets = (kind: ReleaseAsset['kind']) => (release.assets ?? []).filter(asset => asset.kind === kind)
    .map(asset => asset.version ? `${asset.name} v${asset.version}` : `内置（${asset.name}）`).join('；')
  const rows = [
    ['数据集', assets('dataset')], ['算子', assets('operator')],
    ['分析单元', release.units.map(unit => `${unit.title || unit.name} ${unitText(unit)}`).join('；')],
    ['分析主题', kind === 'topic' ? `v${release.topicVersion}` : ''],
    ['公开字段', release.dataset ? `${release.dataset.publicFieldIds.length} 个，其中 ${release.dataset.filterFieldIds.length} 个可筛选` : ''],
  ].filter(([, value]) => value)
  return <dl className="release-locked">{rows.map(([label, value]) => <div key={label}><dt>{label}</dt><dd>{value}</dd></div>)}</dl>
}

/** 不能发布的原因，与发布前核对的版本一起展示。 */
function ReleaseProblems({ problems }: { problems: string[] }) {
  return <Guidance tone="warning"><p>现在还不能发布发行版：</p><ul>{problems.map((problem, index) => <li key={index}>{problem}</li>)}</ul></Guidance>
}

/** 数据集的公开字段与筛选字段。取消公开时一并取消筛选，未公开的字段不会出现在返回数据与接口文档中。 */
function DatasetFields({ contract, value, disabled, onChange }: {
  contract: NonNullable<ReleaseList['candidate']['dataset']>; value: DatasetSelection; disabled: boolean; onChange: (value: DatasetSelection) => void
}) {
  const { fields, parameters } = contract
  const toggle = (ids: string[], id: string, checked: boolean) => checked ? [...ids, id] : ids.filter(item => item !== id)
  const all = fields.every(field => value.publicFieldIds.includes(field.id))
  return <>
    <fieldset className="fields management-options"><legend>对外字段（公开 {value.publicFieldIds.length} / 共 {fields.length}）</legend>
      <div className="actions"><Button className="compact-button" disabled={disabled}
        onClick={() => onChange(all ? { publicFieldIds: [], filterFieldIds: [] } : { ...value, publicFieldIds: fields.map(field => field.id) })}>{all ? '全部取消' : '全部公开'}</Button></div>
      <TableScroll label="对外字段"><table className="centered-table">
        <thead><tr><th scope="col">字段</th><th scope="col">接口名称</th><th scope="col">类型</th><th scope="col">公开</th><th scope="col">可筛选</th></tr></thead>
        <tbody>{fields.map(field => {
          const shown = value.publicFieldIds.includes(field.id)
          return <tr key={field.id}><th scope="row">{field.name}</th><td><code>{field.field}</code></td><td>{field.type}</td>
            <td><input type="checkbox" aria-label={`公开 ${field.name}`} checked={shown} disabled={disabled} onChange={event => onChange({
              publicFieldIds: toggle(value.publicFieldIds, field.id, event.target.checked),
              filterFieldIds: event.target.checked ? value.filterFieldIds : value.filterFieldIds.filter(id => id !== field.id),
            })} /></td>
            <td>{field.canFilter ? <input type="checkbox" aria-label={`按 ${field.name} 筛选`} checked={value.filterFieldIds.includes(field.id)} disabled={disabled || !shown}
              onChange={event => onChange({ ...value, filterFieldIds: toggle(value.filterFieldIds, field.id, event.target.checked) })} /> : '—'}</td></tr>
        })}</tbody>
      </table></TableScroll></fieldset>
    {parameters.length > 0 && <div className="fields"><h3>数据集参数</h3>
      <TableScroll label="数据集参数"><table className="centered-table">
        <thead><tr><th scope="col">参数</th><th scope="col">名称</th><th scope="col">类型</th><th scope="col">必填</th></tr></thead>
        <tbody>{parameters.map(item => <tr key={item.name}><th scope="row"><code>{item.name}</code></th><td>{item.label || '—'}</td>
          <td>{item.type}{item.shape === 'list' && '（可多选）'}</td><td>{item.required ? '是' : '否'}</td></tr>)}</tbody>
      </table></TableScroll></div>}
  </>
}

/** 新建发行版的内容：核对将要锁定的版本，选择可返回的类型或字段后发布。切换对象时随 path 重新挂载，不沿用上一个对象的填写。 */
function ReleaseForm({ kind, path, csrf, busy, setBusy, onCancel, onPublished }: {
  kind: SubjectKind; path: string; csrf: string; busy: boolean; setBusy: (busy: boolean) => void; onCancel: () => void; onPublished: (version: number) => void
}) {
  const result = useLoad(signal => admin<ReleaseList>(path + '/releases', { signal }), path + '/releases', { keepDataOnReload: true })
  const [types, setTypes] = useState<string[]>()
  const [fields, setFields] = useState<DatasetSelection>()
  const [note, setNote] = useState('')
  const [error, setError] = useState<unknown>()
  const attempt = useRef<{ key: string; body: string } | undefined>(undefined)
  const data = result.data
  const current = data?.items.find(item => item.current)
  const problems = data?.candidate.problems ?? []
  // 首次发布默认开放全部类型，之后沿用当前发行版的选择。
  const chosen = types ?? current?.outputTypes ?? outputTypes.map(type => type.id)
  const ready = !!data && data.canPublish && !problems.length
  const contract = data?.candidate.dataset
  // 默认选择由服务端给出：首次发布为全部可公开字段，之后沿用当前发行版。
  const selection = fields ?? {
    publicFieldIds: contract?.fields.filter(field => field.public).map(field => field.id) ?? [],
    filterFieldIds: contract?.fields.filter(field => field.filterable).map(field => field.id) ?? [],
  }
  const complete = ready && (kind !== 'dataset' || selection.publicFieldIds.length > 0)

  /** 发布发行版；同一内容重试时沿用幂等键，避免重复产生版本。 */
  async function publish() {
    if (!data) return
    setBusy(true)
    setError(undefined)
    const body = { expectedCurrentVersion: data.currentVersion, digest: data.candidate.digest, ...(kind === 'dataset' ? { dataset: selection } : { outputTypes: chosen }), changeNote: note.trim() }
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
        {!data.canPublish ? <Guidance tone="warning">当前账号没有发布此{subjectName(kind)}的权限。</Guidance>
          : problems.length > 0 ? <ReleaseProblems problems={problems} />
          : !data.candidate.changed && <Guidance>自 R{current?.version} 发布后没有新版本，仅在需要调整{kind === 'dataset' ? '公开字段' : '可返回的类型'}时再次发布。</Guidance>}
        <LockedVersions kind={kind} candidate={data.candidate} current={current} />
        {ready && <>
          {contract && <DatasetFields contract={contract} value={selection} disabled={busy} onChange={setFields} />}
          {kind !== 'dataset' && <fieldset className="fields management-options"><legend>开放的接口</legend>{outputTypes.map(type => <label className="check" key={type.id}>
            <input type="checkbox" checked={chosen.includes(type.id)} disabled={busy || type.id === 'conclusion'}
              onChange={event => setTypes(outputTypes.map(item => item.id).filter(id => id === type.id ? event.target.checked : chosen.includes(id)))} />
            <span><strong>{type.name}</strong> <span className="muted">{type.note}</span></span></label>)}</fieldset>}
          {kind !== 'dataset' && chosen.includes('data') && <Guidance>开放「数据」后，已授权此发行版的 API Key 都能读取加工后的明细行，请确认没有不宜对外的字段。</Guidance>}
          <TextArea label="变更说明" rows={2} value={note} onChange={event => setNote(event.target.value)} />
        </>}
      </>}
      <ErrorNotice error={error} />
    </div>
    <div className="dialog-actions"><Button disabled={busy} onClick={onCancel}>取消</Button>
      <Button primary busy={busy} disabled={busy || !complete} onClick={() => void publish()}>确认发布</Button></div>
  </>
}

/** 可供选择的对象；列表页新建时先选类型与对象，详情页只有当前对象。 */
type ReleaseTarget = { kind: SubjectKind; path: string; name: string; note?: string }

/** 「新建发行版」弹窗。挂载即打开，关闭后由调用方卸载。 */
function ReleaseDialog({ targets, initialKind, csrf, onClose, onPublished }: {
  targets: ReleaseTarget[]; initialKind: SubjectKind; csrf: string; onClose: () => void; onPublished: (path: string, version: number) => void
}) {
  const titleId = useId()
  const dialog = useRef<HTMLDialogElement>(null)
  const [kind, setKind] = useState(initialKind)
  const single = targets.length === 1
  const [path, setPath] = useState(single ? targets[0].path : '')
  const listed = targets.filter(item => item.kind === kind)
  const [busy, setBusy] = useState(false)
  const close = () => dialog.current?.close()
  useEffect(() => {
    const node = dialog.current
    if (node && !node.open) node.showModal()
  }, [])
  return <dialog className="dialog management-form-dialog" ref={dialog} aria-labelledby={titleId} onClose={onClose}>
    <DialogHeading id={titleId} icon={Rocket} pending={busy}>新建发行版{single && ` · ${targets[0].name}`}</DialogHeading>
    <div className="fields">
      <p className="muted">发布后锁定所用版本并立即对外生效，之后的更新须再次发布发行版才会对外提供。已有的 API Key 不会自动获得新发行版，需要在「服务授权」中勾选。</p>
      {!single && <>
        <fieldset className="fields management-options"><legend>对外提供什么</legend><div className="choice-grid">{subjectKinds.map(item => <label className="check" key={item.id}>
          <input type="radio" name={titleId + '-kind'} checked={kind === item.id} disabled={busy} onChange={() => { setKind(item.id); setPath('') }} />
          <span><strong>{item.name}</strong><small className="subline">{item.note}</small></span></label>)}</div></fieldset>
        {listed.length ? <Select label={subjectName(kind)} value={path} disabled={busy} onChange={event => setPath(event.target.value)}>
          <option value="">请选择要对外提供的{subjectName(kind)}</option>
          {listed.map(item => <option key={item.path} value={item.path}>{item.name}{item.note && `（${item.note}）`}</option>)}</Select>
          : <Empty>没有可以发布的{subjectName(kind)}。</Empty>}
      </>}
    </div>
    {path ? <ReleaseForm key={path} kind={kind} path={path} csrf={csrf} busy={busy} setBusy={setBusy} onCancel={close} onPublished={version => { close(); onPublished(path, version) }} />
      : <div className="dialog-actions"><Button onClick={close}>取消</Button><Button primary disabled>确认发布</Button></div>}
  </dialog>
}

/** 一个对象的发行版：当前生效版本、待发布内容、历史与接口文档。 */
function SubjectReleases({ kind, path, csrf, name }: { kind: SubjectKind; path: string; csrf: string; name: string }) {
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
          : !candidate.changed ? <Guidance>自 R{current?.version} 发布后没有新版本。</Guidance>
          : current ? <Guidance>有新版本尚未对外提供，发布发行版后生效。</Guidance>
          : <Guidance>发布发行版后才会对外提供服务。</Guidance>}
        <LockedVersions kind={kind} candidate={candidate} current={current} />
      </div>
    </Card>
    <Card icon={GitCompare} title="发行历史" help="每个发行版锁定发布时所用的全部版本，上游再发布不受影响。切换后，未指定版本的调用改用所选发行版，前提是 API Key 已授权该发行版。">
      {data.items.length ? <TableScroll label="发行历史"><table className="centered-table">
        <thead><tr><th scope="col">发行版</th><th scope="col">锁定版本</th><th scope="col">输出类型</th><th scope="col">发版人</th><th scope="col">发布时间</th><th scope="col">变更说明</th>{data.canPublish && <th scope="col">操作</th>}</tr></thead>
        <tbody>{data.items.map(item => <tr key={item.version}>
          <th scope="row">R{item.version}{item.current && <> <Badge tone="success">生效中</Badge></>}</th>
          <td><LockedSummary kind={kind} release={item} /></td>
          <td>{outputTypeNames(item.outputTypes)}</td><td>{item.publishedByName || item.publishedBy || '—'}</td><td>{formatTime(item.publishedAt)}</td><td className="release-note">{item.changeNote || '—'}</td>
          {data.canPublish && <td>{!item.current && <ConfirmAction title={`切换到 R${item.version}`} description={`已授权 R${item.version} 的 API Key，未指定版本的调用将立即改用它；未授权的 API Key 不受影响。`} confirmLabel="确认切换" pendingLabel="正在切换…"
            action={() => act(`/${item.version}/activate`, {}).then(() => setFeedback(`已切换到 R${item.version}。`))}>切换到此版本</ConfirmAction>}</td>}
        </tr>)}</tbody>
      </table></TableScroll> : <Empty>还没有发行版。</Empty>}
    </Card>
    {current && <TopicAPIDocumentPanel path={path} csrf={csrf} version={current.version} />}
    {creating && <ReleaseDialog targets={[{ kind, path, name }]} initialKind={kind} csrf={csrf} onClose={() => setCreating(false)}
      onPublished={(_, version) => { setFeedback(`已发布 R${version}，对外接口已切换到该版本。`); result.reload() }} />}
  </>
}

/** 数据服务的发行管理：选择数据集、分析单元或分析主题后发布、切换对外版本并查看接口文档。 */
export function ReleaseCenter({ base, csrf, query, link, navigate, capabilities }: CenterProps) {
  const [creating, setCreating] = useState(false)
  const [search, setSearch] = useState('')
  // 旧链接只有 topic 参数，仍指向分析主题。
  const code = query.get('code') ?? query.get('topic')
  const kind = subjectKinds.find(item => item.id === query.get('kind'))?.id ?? 'topic'
  const load = useLoad(signal => code ? loadSubjects(kind, base, signal, capabilities) : loadAllSubjects(base, signal, capabilities), base + (code ? kind : ''))
  const listPath = (target: SubjectKind) => '/service-versions?kind=' + target
  const detailPath = (item: Subject) => listPath(item.kind) + '&code=' + encodeURIComponent(item.code) + (item.scope ? '&scope=' + encodeURIComponent(item.scope) : '')
  const of = load.data?.filter(item => item.kind === kind)
  const name = subjectName(kind)
  // 选中对象后进入它的发行版详情，列表不再占用上方空间。
  if (code) {
    const selected = of?.find(item => item.code === code && (!query.get('scope') || item.scope === query.get('scope')))
    return <>
      <PageHead title={selected?.name || code} description={`${name}的发行版、对外版本与接口文档`} breadcrumb={link(listPath(kind), '发行管理')}
        actions={selected && link(selected.page, '查看' + name)} />
      {load.loading && <Loading shape="detail" />}<ErrorNotice error={load.error} retry={load.reload} />
      {load.data && !selected && <Card><Empty>没有找到该{name}，或当前账号无权查看。</Empty></Card>}
      {selected && <SubjectReleases key={selected.path} kind={kind} path={selected.path} csrf={csrf} name={selected.name} />}
    </>
  }
  const rows = of?.filter(item => [item.code, item.name, item.description].join(' ').toLowerCase().includes(search.trim().toLowerCase()))
  const publishable = (load.data ?? []).filter(item => item.publishable)
  return <>
    <PageHead title="发行管理" help="数据集、分析单元与分析主题都可以单独对外。对外服务以发行版为准：发布时锁定所用的版本，之后的更新须再次发布才会对外提供。"
      actions={publishable.length > 0 && <Button primary aria-haspopup="dialog" onClick={() => setCreating(true)}><Rocket size={16} aria-hidden="true" />新建发行版</Button>} />
    <Card icon={BookOpen} title={name} actions={<>
      <Segmented label="对象类型" active={kind}>{subjectKinds.map(item => <Button key={item.id} className="compact-button" aria-pressed={kind === item.id}
        onClick={() => navigate(listPath(item.id), { replace: true })}>{item.name}</Button>)}</Segmented>
      <SearchInput label={'搜索' + name} placeholder="名称、编码或说明" value={search} onChange={event => setSearch(event.target.value)} /></>}>
      {load.loading && <Loading />}<ErrorNotice error={load.error} retry={load.reload} />
      {rows && (rows.length ? <TableScroll label={name}><table className="centered-table">
        <thead><tr><th scope="col">{name}</th><th scope="col">最新版本</th><th scope="col">对外状态</th><th scope="col">操作</th></tr></thead>
        <tbody>{rows.map(item => <tr key={item.path}>
          <td>{link(item.page, item.name)}<small className="subline"><code>{item.code}</code></small></td>
          <td>{item.version ? `v${item.version}` : '尚未发布'}</td><td>{item.apiCallable ? <Badge tone="success">已开放</Badge> : <Badge>未开放</Badge>}</td>
          <td><Button className="compact-button" onClick={() => navigate(detailPath(item))}>查看发行版</Button></td>
        </tr>)}</tbody>
      </table></TableScroll> : <Empty>没有符合条件的{name}。</Empty>)}
    </Card>
    {creating && <ReleaseDialog csrf={csrf} initialKind={kind} onClose={() => setCreating(false)}
      targets={publishable.map(item => ({ kind: item.kind, path: item.path, name: `${item.name} · ${item.code}`, note: item.version ? undefined : '尚未发布' }))}
      onPublished={path => { const target = publishable.find(item => item.path === path); if (target) navigate(detailPath(target)) }} />}
  </>
}
