import { Download, GitBranch } from 'lucide-react'
import { useEffect, useId, useRef, useState, type ReactNode } from 'react'
import { APIError, admin, collect, formatTime, resources, type JsonObject, type Resource, type ResourceType, type Version } from './api'
import { DialogHeading, Button, Empty, ErrorNotice, Guidance, InfoPairs, Loading, Status, useLoad } from './ui'

type ReleaseImpact = { kind: ResourceType; code: string; name: string; version: number; warning?: string }
type SwitchPlan = {
  version: number
  currentVersion: number
  draftRevision: number
  draftChanged: boolean
  affected: ReleaseImpact[]
  blocked: boolean
  targetProblem?: string
}
type DraftBackup = { id: string; draftRevision: number; baseVersion: number; createdAt: string }
type SwitchResponse = { resource: Resource; affected: number; draftBackedUp: boolean; notices?: ReleaseImpact[] }

function downloadDraft(code: string, draftRevision: number, data: unknown) {
  const url = URL.createObjectURL(new Blob([JSON.stringify(data, null, 2)], { type: 'application/json' }))
  const link = document.createElement('a')
  link.href = url
  link.download = `${code}-draft-${draftRevision}.json`
  document.body.append(link)
  link.click()
  link.remove()
  window.setTimeout(() => URL.revokeObjectURL(url), 1000)
}

function unitVersionLabel(version: Version) {
  const config = version.config
  if (typeof config?.analysisUnitVersion !== 'number') return undefined
  return (config.analysisUnitFollowCurrent ? '跟随当前发布版本 · ' : '') + 'v' + config.analysisUnitVersion
}

export function VersionSwitch({ label, path, csrf, saved, localConfig, dirty, canEdit, canSwitch, disabled, versions, openFromLink, renderDetails, onRefresh, onSwitched }: {
  label: string
  path: string
  csrf: string
  saved: Resource
  localConfig: JsonObject
  dirty: boolean
  canEdit: boolean
  canSwitch: boolean
  disabled: boolean
  versions: { data?: Version[]; loading: boolean; error?: unknown; reload: () => void }
  openFromLink?: boolean
  renderDetails?: (version: number, onError: (error: unknown) => void) => ReactNode
  onRefresh: (resource: Resource) => void
  onSwitched: (result: SwitchResponse) => void
}) {
  const titleId = useId()
  const dialog = useRef<HTMLDialogElement>(null)
  const listHeading = useRef<HTMLHeadingElement>(null)
  const reviewHeading = useRef<HTMLHeadingElement>(null)
  const [open, setOpen] = useState(false)
  const [selected, setSelected] = useState<number | null>(null)
  const [detail, setDetail] = useState<number>()
  const [editingAcknowledged, setEditingAcknowledged] = useState(false)
  const [pending, setPending] = useState(false)
  const [error, setError] = useState<unknown>()
  const releases = versions.data ?? []
  const current = releases.find(item => item.status === 'current')?.version ?? saved.currentVersion
  const chosen = canSwitch ? releases.find(item => item.version === selected && item.status === 'historical' && item.version !== current) : undefined
  const target = chosen?.version
  const switchPath = target !== undefined ? `${path}/versions/${target}/switch` : ''
  const plan = useLoad(signal => open && switchPath ? admin<SwitchPlan>(switchPath, { signal }) : Promise.resolve(undefined),
    JSON.stringify([open, switchPath, current]))
  const hasDraft = saved.draftRevision > 0
  const backups = useLoad(signal => open && canEdit && hasDraft ? collect<DraftBackup>(path + '/draft-backups', signal) : Promise.resolve([]),
    JSON.stringify([path, open, canEdit, hasDraft]))
  const matchingPlan = switchPath && !plan.loading && plan.data?.version === target ? plan.data : undefined
  const stale = matchingPlan && (matchingPlan.currentVersion !== current || matchingPlan.draftRevision !== saved.draftRevision)
  const ready = stale ? undefined : matchingPlan
  const showList = !chosen && detail === undefined

  useEffect(() => {
    if (openFromLink && dialog.current && !dialog.current.open) {
      setOpen(true)
      dialog.current.showModal()
    }
  }, [openFromLink])

  useEffect(() => {
    if (open) (target === undefined ? listHeading : reviewHeading).current?.focus()
  }, [open, target, detail])

  function selectVersion(version: number | null) {
    setSelected(version)
    setDetail(undefined)
    setEditingAcknowledged(false)
    setError(undefined)
  }

  async function refreshVersions() {
    setSelected(null)
    setEditingAcknowledged(false)
    versions.reload()
    const refreshed = await admin<Resource>(path).catch(() => undefined)
    if (refreshed) onRefresh(refreshed)
  }

  async function submit() {
    if (!ready || ready.blocked || pending || (dirty && !editingAcknowledged)) return
    setPending(true)
    setError(undefined)
    try {
      const result = await admin<SwitchResponse>(switchPath, {
        method: 'POST', csrf, body: { expectedCurrentVersion: ready.currentVersion, expectedDraftRevision: ready.draftRevision },
      })
      onSwitched(result)
      dialog.current?.close()
    } catch (problem) {
      setError(problem)
      if (problem instanceof APIError && [404, 409].includes(problem.status)) await refreshVersions()
    } finally {
      setPending(false)
    }
  }

  async function downloadSavedBackup(backup: DraftBackup) {
    setError(undefined)
    try {
      const result = await admin<DraftBackup & { config: JsonObject }>(path + '/draft-backups/' + encodeURIComponent(backup.id))
      downloadDraft(saved.code, backup.draftRevision, { resource: saved.code, ...result })
    } catch (problem) {
      setError(problem)
    }
  }

  return <>
    <Button aria-haspopup="dialog" disabled={disabled} onClick={() => {
      selectVersion(null)
      setOpen(true)
      versions.reload()
      dialog.current?.showModal()
    }}><GitBranch size={16} aria-hidden="true" />版本</Button>
    <dialog className="dialog dialog-panes version-switch-dialog" ref={dialog} aria-labelledby={titleId}
      onClose={() => setOpen(false)} onCancel={event => {
        // 只读详情的关闭按钮与底部「关闭」一致。切换审核仍退回列表，提交中禁止关闭。
        if (pending || chosen) event.preventDefault()
        if (!pending && chosen) selectVersion(null)
      }}>
      <DialogHeading id={titleId} headingRef={listHeading} icon={GitBranch} pending={pending}>{label}版本</DialogHeading>
      <div className="fields dialog-body">
        {versions.loading && <Loading label="正在加载发布版本" />}
        <ErrorNotice error={versions.error} retry={versions.reload} />
        {showList && !versions.loading && !versions.error && (releases.length ?
          <ul className="version-switch-releases" aria-label="已发布版本">
            {releases.map(item => {
              const active = item.version === current
              const retired = item.status === 'retired'
              const unit = unitVersionLabel(item)
              return <li key={item.version} data-current={active || undefined}>
                <div className="version-switch-release-details">
                  <div className="version-switch-release-label">
                    <strong>v{item.version}</strong>
                    {active ? <Status status="current" /> : retired && <Status status="retired" />}
                  </div>
                  {item.publishedAt && <span className="muted">发布于 {formatTime(item.publishedAt)}</span>}
                  {unit && <span className="muted">分析单元版本 {unit}</span>}
                  {item.changeNote && <p className="version-switch-release-note">{item.changeNote}</p>}
                </div>
                <div className="actions">
                  {renderDetails && <Button className="compact-button" aria-label={`查看 v${item.version} 详情`} onClick={() => {
                    setError(undefined)
                    setDetail(item.version)
                  }}>详情</Button>}
                  {!active && <Button className="compact-button" aria-label={`切换到 v${item.version}`}
                      disabled={!canSwitch || item.status !== 'historical' || pending}
                      tooltip={!canSwitch ? '当前账号没有版本切换权限。' : retired ? '已下线的版本不可切换。' : undefined}
                      onClick={() => selectVersion(item.version)}>切换</Button>}
                </div>
              </li>
            })}
          </ul> : <Empty>暂无已发布版本。</Empty>)}
        {detail !== undefined && renderDetails?.(detail, setError)}
        {showList && !!backups.data?.length && <details>
          <summary>草稿备份（{backups.data.length}）</summary>
          <ul className="version-switch-releases">
            {backups.data.map(item => <li key={item.id}>
              <div className="version-switch-release-details">
                <strong>草稿修订 {item.draftRevision} · 基于 v{item.baseVersion}</strong>
                <span className="muted">{formatTime(item.createdAt)}</span>
              </div>
              <Button className="compact-button" onClick={() => void downloadSavedBackup(item)}><Download size={16} aria-hidden />下载备份</Button>
            </li>)}
          </ul>
        </details>}
        {showList && <ErrorNotice error={backups.error} retry={backups.reload} />}
        {chosen && <section className="version-switch-review fields">
          <h3 ref={reviewHeading} tabIndex={-1}>切换到 v{chosen.version}</h3>
          <InfoPairs rows={[
            ['发布时间', formatTime(chosen.publishedAt)],
            ...(unitVersionLabel(chosen) ? [['分析单元版本', unitVersionLabel(chosen)] as [string, string]] : []),
            ...(chosen.changeNote ? [['变更说明', chosen.changeNote] as [string, string]] : []),
          ]} />
          <p>确认后，当前草稿将以 v{chosen.version} 为起点。</p>
        </section>}
        {chosen && (stale ? <ErrorNotice error={new Error('发布版本或草稿已变化，请核对最新草稿后重新选择。')} retry={() => void refreshVersions()} />
          : plan.error ? <ErrorNotice error={plan.error} retry={plan.reload} />
          : !ready && <Loading label="正在检查下游引用和草稿" />)}
        {ready && <>
          {ready.targetProblem && <ErrorNotice error={new Error(ready.targetProblem)} />}
          {(ready.draftChanged || dirty) && <fieldset className="version-switch-downstream fields">
            <legend>草稿备份</legend>
            {ready.draftChanged && <p>已保存的改动将在切换前自动备份，可在版本弹窗中下载。</p>}
            {dirty && <>
              <div className="control-row">
                <p>当前还有未保存的编辑，可先下载备份。</p>
                <Button disabled={pending} onClick={() => downloadDraft(saved.code, saved.draftRevision, {
                  resource: saved.code, draftRevision: saved.draftRevision, baseVersion: ready.currentVersion, config: localConfig,
                })}>下载当前编辑备份</Button>
              </div>
              <label className="check"><input type="checkbox" checked={editingAcknowledged} disabled={pending}
                onChange={event => setEditingAcknowledged(event.target.checked)} />我已处理未保存的编辑，确认重置草稿</label>
            </>}
          </fieldset>}
          <fieldset className="version-switch-downstream">
            <legend>自动跟随的下游版本</legend>
            {!ready.affected.length ? <p className="muted">此次切换没有自动跟随的下游版本。</p> :
              <ul className="version-switch-options">
                {ready.affected.map(item => <li key={item.kind + '/' + item.code + '/' + item.version}>
                  <strong>{resources[item.kind].label} · {item.name || item.code} · v{item.version}</strong>
                  {item.warning && <p className="muted">{item.warning}</p>}
                </li>)}
              </ul>}
            {ready.affected.some(item => item.warning) &&
              <Guidance tone="warning">切换后这些下游版本需要修复或重新发布才能继续使用。</Guidance>}
          </fieldset>
        </>}
        <ErrorNotice error={error} />
      </div>
      <div className="dialog-actions">
        {!showList && <Button disabled={pending} onClick={() => selectVersion(null)}>返回版本列表</Button>}
        {chosen ? <Button primary busy={pending} disabled={pending || !ready || ready.blocked || (dirty && !editingAcknowledged)}
          onClick={() => void submit()}>{pending ? '正在切换…' : '确认切换并重置草稿'}</Button>
          : <Button disabled={pending} onClick={() => dialog.current?.close()}>关闭</Button>}
      </div>
    </dialog>
  </>
}
