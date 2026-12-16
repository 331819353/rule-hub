import { ClipboardList, UsersRound, Activity, Check, Copy, Eye, FolderOpen, RefreshCw } from 'lucide-react'
import { useId, useMemo, useRef, useState } from 'react'
import { APIKeyCalls } from './APIKeys'
import { admin, collect, formatTime, type Collection, type JsonObject, type Resource, type Source, type SourceTable } from './api'
import type { ParameterAsset } from './parameterAssetConfig'
import { DialogHeading, Badge, Button, Card, ConfirmAction, Empty, ErrorNotice, Guidance, InfoPairs, JsonView, Loading, PageHead, SearchInput, Select, Status, Tabs, TableScroll, useLoad } from './ui'

type OwnedAssetsSummary = {
  sources: number
  datasets?: number
  parameters: number
  scenes: number
  rules?: number
  ruleConfigurations?: number
  topics: number
  total?: number
}

type User = {
  userId: string
  subject?: string
  displayName?: string
  role: 'admin' | 'user'
  status: string
  ownedAssets?: OwnedAssetsSummary
}

function roleName(role: User['role']) {
  return role === 'admin' ? '管理员' : '普通用户'
}

export function Users({ csrf, userId }: { csrf: string; userId: string }) {
  const users = useLoad(signal => collect<User>('/users', signal), '/users')
  const [search, setSearch] = useState('')
  const [roleFilter, setRoleFilter] = useState<'all' | 'admin' | 'user'>('all')
  const [viewingUser, setViewingUser] = useState<User>()
  const assetsDialog = useRef<HTMLDialogElement>(null)
  const assetsTitleId = useId()

  const userAssets = useLoad(async signal => {
    if (!viewingUser) return undefined
    const targetId = viewingUser.userId
    const [sources, params, scenes, rules, topics, datasets] = await Promise.all([
      collect<Source>('/catalog/sources', signal).catch(() => [] as Source[]),
      collect<ParameterAsset>('/catalog/parameter-assets', signal).catch(() => [] as ParameterAsset[]),
      collect<Resource>('/catalog/scenes', signal).catch(() => [] as Resource[]),
      collect<Resource>('/catalog/rule-configurations', signal).catch(() => [] as Resource[]),
      collect<Resource>('/catalog/topics', signal).catch(() => [] as Resource[]),
      collect<{asset:{name:string;code:string;revision:number;owner:string}}>('/catalog/datasets',signal),
    ])
    return {
      datasets: datasets.filter(e=>e.asset.owner===targetId).map(({asset})=>({name:asset.name+' · v'+asset.revision,code:asset.code})),
      sources: sources.filter(s => s.ownerId === targetId),
      params: params.filter(p => p.ownerId === targetId),
      scenes: scenes.filter(s => s.ownerId === targetId),
      rules: rules.filter(r => r.ownerId === targetId),
      topics: topics.filter(t => t.ownerId === targetId),
    }
  }, `member-assets:${viewingUser?.userId ?? ''}`)

  const visibleUsers = useMemo(() => {
    const q = search.trim().toLowerCase()
    return (users.data ?? []).filter(user => {
      if (roleFilter !== 'all' && user.role !== roleFilter) return false
      if (!q) return true
      return [user.displayName, user.subject, user.userId].some(v => v?.toLowerCase().includes(q))
    })
  }, [users.data, search, roleFilter])

  return <>
    <PageHead title="成员管理" description="查看已接入工作空间的成员账号、角色权限与名下持有的业务资产。" />
    <div className="card-stack">
      <Guidance>
        <p>成员账号在首次通过海尔 IAM 登录平台时自动同步入库。管理员可在此调整成员角色、启停访问权限，或查看成员名下持有的数据源、数据集、参数、分析单元、规则配置与分析主题（可在各资产详情页通过「移交所属人」完成交接）。</p>
      </Guidance>
      <Card icon={UsersRound} title={`平台成员（${visibleUsers.length}）`} actions={<>
        <SearchInput label="搜索成员" placeholder="按姓名、账号或 ID 搜索" value={search} onChange={event => setSearch(event.target.value)} />
        <Select label="角色筛选" value={roleFilter} onChange={event => setRoleFilter(event.target.value as 'all' | 'admin' | 'user')}>
          <option value="all">全部角色</option>
          <option value="admin">管理员</option>
          <option value="user">普通用户</option>
        </Select>
      </>}>
        {users.loading && <Loading shape="table" />}
        <ErrorNotice error={users.error} retry={users.reload} />
        {visibleUsers.length ? <TableScroll label="平台成员"><table className="management-list-table">
          <thead><tr><th scope="col">成员</th><th scope="col">角色</th><th scope="col">名下持有资产</th><th scope="col">状态</th><th scope="col">操作</th></tr></thead>
          <tbody>{visibleUsers.map(user => {
            const changeRole = user.role === 'admin' ? 'user' : 'admin'
            const changeStatus = user.status === 'active' ? '停用' : '启用'
            const path = '/users/' + encodeURIComponent(user.userId)
            const isSelf = user.userId === userId
            const owned = user.ownedAssets
            const ownedRules = owned ? (owned.rules ?? owned.ruleConfigurations ?? 0) : 0
            const ownedTotal = owned ? (owned.total ?? (owned.sources + (owned.datasets ?? 0) + owned.parameters + owned.scenes + ownedRules + owned.topics)) : 0
            return <tr key={user.userId}>
              <th scope="row" className="management-description">
                <div>
                  <strong>{user.displayName || user.subject || user.userId}</strong>
                  {isSelf && <> {' '}<Badge tone="primary">当前登录账号</Badge></>}
                </div>
                <small className="subline"><code>{user.userId}</code>{user.subject && user.subject !== user.userId ? ` · ${user.subject}` : ''}</small>
              </th>
              <td data-label="角色"><Badge tone={user.role === 'admin' ? 'processing' : 'neutral'}>{roleName(user.role)}</Badge></td>
              <td data-label="名下持有资产" className="management-description">
                {owned && ownedTotal > 0 ? <>
                  <span>共 <strong>{ownedTotal}</strong> 项</span>
                  <small className="subline">
                    {[
                      owned.sources > 0 && `数据源 ${owned.sources}`,
                      !!owned.datasets && `数据集修订 ${owned.datasets}`,
                      owned.parameters > 0 && `参数 ${owned.parameters}`,
                      owned.scenes > 0 && `分析单元 ${owned.scenes}`,
                      ownedRules > 0 && `规则 ${ownedRules}`,
                      owned.topics > 0 && `分析主题 ${owned.topics}`,
                    ].filter(Boolean).join(' · ')}
                  </small>
                </> : <span className="muted">暂无资产</span>}
              </td>
              <td data-label="状态"><Status status={user.status} /></td>
              <td className="row-actions"><div className="actions management-table-actions">
                <Button className="compact-button" aria-haspopup="dialog" onClick={() => { setViewingUser(user); assetsDialog.current?.showModal() }}>
                  <FolderOpen size={16} aria-hidden="true" />查看资产
                </Button>
                {!isSelf && <>
                  <ConfirmAction compact title={'设为' + roleName(changeRole)} description={user.userId} confirmLabel="确认" pendingLabel="正在提交…"
                    action={async () => {
                      await admin(path + '/role', { method: 'POST', csrf, body: { role: changeRole } })
                      users.reload()
                    }}>设为{roleName(changeRole)}</ConfirmAction>
                  <ConfirmAction compact danger={user.status === 'active'} title={changeStatus + '账号'} description={user.userId} confirmLabel={'确认' + changeStatus} pendingLabel="正在提交…"
                    action={async () => {
                      await admin(path + (user.status === 'active' ? '/disable' : '/enable'), { method: 'POST', csrf })
                      users.reload()
                    }}>{changeStatus}</ConfirmAction>
                </>}
              </div></td>
            </tr>
          })}</tbody>
        </table></TableScroll> : users.data && <Empty>{search.trim() || roleFilter !== 'all' ? '没有符合筛选条件的成员。' : '还没有成员。'}</Empty>}
      </Card>
    </div>

    <dialog ref={assetsDialog} className="dialog dialog-panes" aria-labelledby={assetsTitleId} onClose={() => setViewingUser(undefined)}>
      <DialogHeading id={assetsTitleId} icon={FolderOpen}>{viewingUser ? `${viewingUser.displayName || viewingUser.userId} · 名下资产清单` : '名下资产清单'}</DialogHeading>
      <div className="fields dialog-body">
        {userAssets.loading && <Loading label="正在盘点该成员持有的资产" />}
        <ErrorNotice error={userAssets.error} retry={userAssets.reload} />
        {userAssets.data && (() => {
          const groups: [string, { name: string; code: string }[]][] = [
            ['数据源与接口', userAssets.data.sources.map(s => ({ name: s.name || s.sourceId, code: s.sourceId }))],
            ['数据集修订', userAssets.data.datasets],
            ['统一参数', userAssets.data.params.map(p => ({ name: p.name, code: p.code }))],
            ['分析单元', userAssets.data.scenes.map(s => ({ name: s.name || s.code, code: s.code }))],
            ['规则配置', userAssets.data.rules.map(r => ({ name: r.name || r.code, code: r.code }))],
            ['分析主题', userAssets.data.topics.map(t => ({ name: t.name || t.code, code: t.code }))],
          ]
          const nonEmpty = groups.filter(([, list]) => list.length > 0)
          if (!nonEmpty.length) return <Empty>该成员当前名下没有持有任何资产。</Empty>
          return nonEmpty.map(([label, list]) => <section key={label} className="fields" style={{ gap: 'var(--space-1)' }}>
            <h3>{label}（{list.length}）</h3>
            <ul className="rule-flow-notes">{list.map(entry => <li key={entry.code}>
              <strong>{entry.name}</strong> {entry.name !== entry.code && <code>{entry.code}</code>}
            </li>)}</ul>
          </section>)
        })()}
      </div>
      <div className="dialog-actions">
        <Button onClick={() => assetsDialog.current?.close()}>关闭</Button>
      </div>
    </dialog>
  </>
}

export function OwnerTransfer({ base, kind, code, ownerId, csrf, disabled, compact, onTransfer }: {
  base: string; kind: 'scenes' | 'rule-configurations' | 'topics' | 'sources' | 'datasets' | 'parameter-assets'; code: string; ownerId?: string
  csrf: string; disabled?: boolean; compact?: boolean; onTransfer: (ownerId: string) => void
}) {
  const dialog = useRef<HTMLDialogElement>(null)
  const title = useId()
  const [open, setOpen] = useState(false)
  const [target, setTarget] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>()
  const [done, setDone] = useState(false)
  const users = useLoad(signal => open ? collect<User>('/users', signal) : Promise.resolve([]), String(open))
  return <>
    <Button disabled={disabled} className={compact ? 'compact-button' : undefined} aria-haspopup="dialog" onClick={() => {
      setTarget(''); setError(undefined); setDone(false); setOpen(true)
      dialog.current?.showModal()
    }}>移交所属人</Button>
    {done && <span role="status"><Badge tone="success">已移交给 {ownerId}</Badge></span>}
    <dialog className="dialog dialog-panes" ref={dialog} aria-labelledby={title} onClose={() => setOpen(false)}
      onCancel={event => { if (busy) event.preventDefault() }}>
      <form className="dialog-form" aria-busy={busy} onSubmit={async event => {
        event.preventDefault()
        if (!target || busy) return
        setBusy(true); setError(undefined)
        try {
          const result = await admin<{ ownerId: string }>(base + '/owners/' + kind + '/' + encodeURIComponent(code), {
            method: 'PUT', csrf, body: { ownerId: target },
          })
          onTransfer(result.ownerId)
          setDone(true)
          dialog.current?.close()
        } catch (problem) {
          setError(problem)
        } finally {
          setBusy(false)
        }
      }}>
        <DialogHeading id={title} pending={busy}>移交所属人</DialogHeading>
        <div className="fields dialog-body">
          <Guidance>当前所属人 <code>{ownerId || '—'}</code></Guidance>
          {users.loading && <Loading shape="table" />}
          <ErrorNotice error={error ?? users.error} retry={users.error ? users.reload : undefined} />
          <Select label="新所属人" required value={target} disabled={busy} onChange={event => setTarget(event.target.value)}>
            <option value="">选择账号</option>
            {users.data?.filter(user => user.status === 'active' && user.userId !== ownerId).map(user =>
              <option key={user.userId} value={user.userId}>{user.displayName || user.subject || user.userId}（{user.userId}）· {roleName(user.role)}</option>)}
          </Select>
        </div>
        <div className="dialog-actions">
          <Button disabled={busy} onClick={() => dialog.current?.close()}>取消</Button>
          <Button primary type="submit" busy={busy} disabled={!target}>{busy ? '正在移交…' : '确认移交'}</Button>
        </div>
      </form>
    </dialog>
  </>
}

export function FieldChoices({ title, table, ids, change }: { title: string; table: SourceTable; ids: string[]; change: (ids: string[]) => void }) {
  return <fieldset className="management-options"><legend>{title}</legend><div className="choice-grid">{table.fields?.map(field =>
    <label className="check" key={field.fieldId}><input type="checkbox" checked={ids.includes(field.fieldId)}
      onChange={e => change(e.target.checked ? [...ids, field.fieldId] : ids.filter(id => id !== field.fieldId))} />
      {field.alias || field.columnName || field.fieldId}
    </label>)}</div></fieldset>
}

type AuditLog = JsonObject & { requestId: string; actor: string; action: string; object?: string; at: string }

const auditActionMap: Record<string, string> = {
  'source.create': '新增数据源',
  'source.update': '更新数据源配置',
  'source.delete': '删除数据源',
  'source.test': '测试数据源连接',
  'parameter_asset.create': '新增统一参数',
  'parameter_asset.update': '更新统一参数',
  'parameter_asset.delete': '删除统一参数',
  'scene.create': '新建分析单元',
  'scene.save': '保存分析单元草稿',
  'scene.publish': '发布分析单元版本',
  'scene.switch': '切换分析单元版本',
  'scene.restore': '恢复分析单元历史版本',
  'scene.retire': '下线分析单元历史版本',
  'scene.enable': '启用分析单元',
  'scene.disable': '停用分析单元',
  'scene.delete': '删除分析单元',
  'ruleConfiguration.create': '新建规则配置',
  'ruleConfiguration.save': '保存规则配置草稿',
  'ruleConfiguration.publish': '发布规则配置版本',
  'ruleConfiguration.switch': '切换规则配置版本',
  'ruleConfiguration.restore': '恢复规则配置历史版本',
  'ruleConfiguration.retire': '下线规则配置历史版本',
  'ruleConfiguration.enable': '启用规则配置',
  'ruleConfiguration.disable': '停用规则配置',
  'ruleConfiguration.delete': '删除规则配置',
  'topic.create': '新建分析主题',
  'topic.save': '保存分析主题草稿',
  'topic.publish': '发布分析主题版本',
  'topic.switch': '切换分析主题版本',
  'topic.restore': '恢复分析主题历史版本',
  'topic.retire': '下线分析主题历史版本',
  'topic.enable': '启用分析主题',
  'topic.disable': '停用分析主题',
  'topic.delete': '删除分析主题',
  'apiKey.create': '签发 API Key',
  'apiKey.update': '编辑 API Key 授权',
  'apiKey.resetPassword': '重置 API Key 换票密码',
  'apiKey.revoke': '撤销 API Key',
  'owner.transfer': '移交资产所属人',
  'user.role': '变更成员角色',
  'user.enable': '启用成员账号',
  'user.disable': '停用成员账号',
  'conclusion.unverified': '结论核验未完全通过（降级记录）',
}

function formatAuditAction(action: string): string {
  if (auditActionMap[action]) return auditActionMap[action]
  const [domain, verb] = action.split('.')
  const domainNames: Record<string, string> = {
    dataset: '数据集', datasets:'数据集', operator:'算子', flow:'加工流程', source: '数据源', parameter_asset: '统一参数', result_table: '数据集',
    scene: '分析单元', ruleConfiguration: '规则配置', topic: '分析主题',
    conclusionService: '结论接口', apiKey: 'API Key', user: '成员账号', owner: '资产归属',
  }
  const verbNames: Record<string, string> = {
    transfer:'移交', test:'试算', deleteDraft:'删除草稿', create: '创建', save: '保存草稿', update: '更新', delete: '删除',
    publish: '发布版本', switch: '切换版本', restore: '恢复草稿', retire: '下线版本',
    enable: '启用', disable: '停用', revoke: '撤销', share: '管理分享链接',
  }
  if (domain && verb && (domainNames[domain] || verbNames[verb])) {
    return `${verbNames[verb] ?? verb}${domainNames[domain] ?? domain}`
  }
  return action
}

export function ActivityLogs() {
  const [mode, setMode] = useState<'call' | 'audit'>('call')
  return <>
    <PageHead title="操作日志" description="查看外部 API Key 调用统计与平台全量配置变更审计记录。" />
    <Tabs active={mode} buttons label="日志类型">
      <button type="button" aria-pressed={mode === 'call'} onClick={() => setMode('call')}>调用日志</button>
      <button type="button" aria-pressed={mode === 'audit'} onClick={() => setMode('audit')}>审计日志</button>
    </Tabs>
    {mode === 'call' ? <Card icon={Activity} title="调用记录"><APIKeyCalls basePath="/api-keys" showKey /></Card> : <AuditLogs />}
  </>
}

const AUDIT_PAGE_SIZE = 50

function AuditLogs() {
  const [input, setInput] = useState('')
  const [category, setCategory] = useState('')
  const [applied, setApplied] = useState({ q: '', category: '' })
  const [refreshing, setRefreshing] = useState(false)
  const [visibleLimit, setVisibleLimit] = useState(AUDIT_PAGE_SIZE)
  const [selectedRow, setSelectedRow] = useState<AuditLog>()
  const [copiedId, setCopiedId] = useState('')
  const detailDialog = useRef<HTMLDialogElement>(null)
  const detailTitleId = useId()

  const queryParams = new URLSearchParams()
  if (applied.q) queryParams.set('q', applied.q)
  if (applied.category) queryParams.set('action', applied.category)
  const path = '/catalog/audit-logs' + (queryParams.size ? '?' + queryParams.toString() : '')
  const result = useLoad(signal => admin<Collection<AuditLog> & { total?: number }>(path, { signal }), path)

  const allItems = result.data?.items ?? []
  const totalCount = result.data?.total ?? allItems.length
  const shownItems = allItems.slice(0, visibleLimit)
  const hasMore = shownItems.length < allItems.length

  function applyFilter(next = { q: input.trim(), category }, refresh = false) {
    setRefreshing(refresh)
    setVisibleLimit(AUDIT_PAGE_SIZE)
    if (JSON.stringify(next) === JSON.stringify(applied)) result.reload()
    else setApplied(next)
  }

  return <Card icon={ClipboardList} title={`审计记录${result.data ? `（已显示 ${shownItems.length} / 共 ${totalCount} 条）` : ''}`}>
    <form className="control-row management-toolbar management-log-filter" onSubmit={event => { event.preventDefault(); applyFilter() }}>
      <SearchInput label="关键字 / 请求 ID" placeholder="搜索请求 ID、操作者、操作或对象编码" value={input} onChange={event => setInput(event.target.value)} />
      <Select label="操作分类" value={category} onChange={event => {
        const val = event.target.value
        setCategory(val)
        applyFilter({ q: input.trim(), category: val })
      }}>
        <option value="">全部操作类型</option>
        <option value="source.">数据源</option>
        <option value="parameter_asset.">统一参数</option>
        <option value="scene.">分析单元</option>
        <option value="ruleConfiguration.">规则配置</option>
        <option value="topic.">分析主题</option>
        <option value="apiKey.">API Key</option>
        <option value="user.">成员管理</option>
        <option value="owner.">资产移交</option>
      </Select>
      <div className="actions">
        <Button primary type="submit" disabled={result.loading} busy={result.loading && !refreshing}>筛选</Button>
        <Button disabled={result.loading} busy={result.loading && refreshing} onClick={() => applyFilter(applied, true)}><RefreshCw size={16} aria-hidden="true" />刷新</Button>
      </div>
    </form>
    <ErrorNotice error={result.error} retry={result.reload} />
    {result.loading && <Loading shape="table" />}
    {shownItems.length > 0 ? <>
      <TableScroll label="日志记录"><table>
        <thead><tr><th scope="col">时间</th><th scope="col">操作</th><th scope="col">操作者</th><th scope="col">对象</th><th scope="col">请求 ID</th><th scope="col">详情</th></tr></thead>
        <tbody>{shownItems.map((row, index) => <tr key={row.requestId + '-' + index}>
          <td className="management-date">{formatTime(row.at)}</td>
          <td>
            <strong>{formatAuditAction(row.action)}</strong>
            <small className="subline"><code>{row.action}</code></small>
          </td>
          <td className="management-description">{row.actor === 'primary' ? '本地管理员 (primary)' : row.actor === 'secondary' ? '本地协作成员 (secondary)' : row.actor}</td>
          <td className="management-description">{row.object ? <code>{row.object}</code> : '—'}</td>
          <td className="management-description"><code className="request-id">{row.requestId}</code></td>
          <td><Button className="compact-button" onClick={() => { setSelectedRow(row); setCopiedId(''); detailDialog.current?.showModal() }}>
            <Eye size={16} aria-hidden="true" />查看
          </Button></td>
        </tr>)}</tbody>
      </table></TableScroll>
      {hasMore && <div className="actions spaced">
        <Button onClick={() => setVisibleLimit(curr => curr + AUDIT_PAGE_SIZE)}>
          加载更多（剩余 {allItems.length - shownItems.length} 条）
        </Button>
      </div>}
    </> : result.data && <Empty>没有匹配的审计记录。</Empty>}

    <dialog ref={detailDialog} className="dialog dialog-panes" aria-labelledby={detailTitleId} onClose={() => setSelectedRow(undefined)}>
      <DialogHeading id={detailTitleId} icon={Eye}>审计日志详情</DialogHeading>
      {selectedRow && <div className="fields dialog-body">
        <InfoPairs rows={[
          ['请求 ID', <span className="actions"><code className="request-id">{selectedRow.requestId}</code>
            <Button className="compact-button" onClick={async () => {
              try { await navigator.clipboard.writeText(selectedRow.requestId); setCopiedId(selectedRow.requestId) } catch { /* ignore */ }
            }}>{copiedId === selectedRow.requestId ? <Check size={16} aria-hidden /> : <Copy size={16} aria-hidden />}{copiedId === selectedRow.requestId ? '已复制' : '复制'}</Button></span>],
          ['记录时间', formatTime(selectedRow.at)],
          ['操作类型', <>{formatAuditAction(selectedRow.action)}（<code>{selectedRow.action}</code>）</>],
          ['操作者', <code>{selectedRow.actor}</code>],
          ['目标对象', selectedRow.object ? <code>{selectedRow.object}</code> : '—'],
        ]} />
        <details className="rule-flow-disclosure">
          <summary>查看完整日志载荷（JSON）</summary>
          <JsonView value={selectedRow} label="审计日志载荷" />
        </details>
      </div>}
      <div className="dialog-actions">
        <Button onClick={() => detailDialog.current?.close()}>关闭</Button>
      </div>
    </dialog>
  </Card>
}
