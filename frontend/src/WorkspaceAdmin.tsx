import { useId, useRef, useState } from 'react'
import { APIKeyCalls } from './APIKeys'
import { admin, collect, formatTime, type SourceTable } from './api'
import { Badge, Button, Card, ConfirmAction, Empty, ErrorNotice, Guidance, Loading, PageHead, SearchInput, Select, Status, TableScroll, useLoad } from './ui'

type User = { userId: string; subject?: string; displayName?: string; role: 'admin' | 'user'; status: string }

function roleName(role: User['role']) {
  return role === 'admin' ? '管理员' : '普通用户'
}

export function Users({ csrf, userId }: { csrf: string; userId: string }) {
  const users = useLoad(signal => collect<User>('/users', signal), '/users')
  return <>
    <PageHead title="成员管理" />
    <Card>
      {users.loading && <Loading />}
      <ErrorNotice error={users.error} retry={users.reload} />
      {users.data?.length ? <TableScroll label="平台成员"><table className="management-list-table">
        <thead><tr><th scope="col">账号</th><th scope="col">角色</th><th scope="col">状态</th><th scope="col">操作</th></tr></thead>
        <tbody>{users.data.map(user => {
          const changeRole = user.role === 'admin' ? 'user' : 'admin'
          const changeStatus = user.status === 'active' ? '停用' : '启用'
          const path = '/users/' + encodeURIComponent(user.userId)
          return <tr key={user.userId}>
            <th scope="row" className="management-description">{user.displayName || user.subject || user.userId}{user.displayName && user.subject && <small className="subline">{user.subject}</small>}</th><td data-label="角色">{roleName(user.role)}</td><td data-label="状态"><Status status={user.status} /></td>
            <td className="row-actions">{user.userId !== userId && <div className="actions management-table-actions">
              <ConfirmAction compact title={'设为' + roleName(changeRole)} description={user.userId} confirmLabel="确认" pendingLabel="正在提交…"
                action={async () => {
                  await admin(path + '/role', { method: 'POST', csrf, body: { role: changeRole } })
                  users.reload()
                }}>设为{roleName(changeRole)}</ConfirmAction>
              <ConfirmAction compact title={changeStatus + '账号'} description={user.userId} confirmLabel={'确认' + changeStatus} pendingLabel="正在提交…"
                action={async () => {
                  await admin(path + (user.status === 'active' ? '/disable' : '/enable'), { method: 'POST', csrf })
                  users.reload()
                }}>{changeStatus}</ConfirmAction>
            </div>}</td>
          </tr>
        })}</tbody>
      </table></TableScroll> : users.data && <Empty>还没有成员。</Empty>}
    </Card>
  </>
}

export function OwnerTransfer({ base, kind, code, ownerId, csrf, disabled, compact, onTransfer }: {
  base: string; kind: 'scenes' | 'topics' | 'sources' | 'parameter-assets'; code: string; ownerId?: string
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
        <h2 id={title}>移交所属人</h2>
        <div className="fields dialog-body">
          <Guidance>当前所属人 {ownerId || '—'}</Guidance>
          {users.loading && <Loading />}
          <ErrorNotice error={error ?? users.error} retry={users.error ? users.reload : undefined} />
          <Select label="新所属人" required value={target} disabled={busy} onChange={event => setTarget(event.target.value)}>
            <option value="">选择账号</option>
            {users.data?.filter(user => user.status === 'active' && user.userId !== ownerId).map(user =>
              <option key={user.userId} value={user.userId}>{user.displayName || user.subject || user.userId} · {roleName(user.role)}</option>)}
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


type AuditLog = { requestId: string; actor: string; action: string; object?: string; at: string }

export function ActivityLogs() {
  const [mode, setMode] = useState<'call' | 'audit'>('call')
  return <>
    <PageHead title="操作日志" />
    <div className="route-tabs" role="group" aria-label="日志类型">
      <button type="button" aria-pressed={mode === 'call'} onClick={() => setMode('call')}>调用日志</button>
      <button type="button" aria-pressed={mode === 'audit'} onClick={() => setMode('audit')}>审计日志</button>
    </div>
    {mode === 'call' ? <Card title="调用记录"><APIKeyCalls basePath="/api-keys" showKey /></Card> : <AuditLogs />}
  </>
}

function AuditLogs() {
  const [input, setInput] = useState('')
  const [query, setQuery] = useState('')
  const path = '/catalog/audit-logs' + (query ? '?requestId=' + encodeURIComponent(query) : '')
  const result = useLoad(signal => collect<AuditLog>(path, signal), path)
  return <Card title="审计记录">
    <form className="control-row management-toolbar management-log-filter" onSubmit={event => { event.preventDefault(); setQuery(input.trim()) }}>
      <SearchInput label="请求 ID" placeholder="按请求 ID 筛选" value={input} onChange={event => setInput(event.target.value)} />
      <Button type="submit">筛选</Button>
    </form>
    <ErrorNotice error={result.error} retry={result.reload} />
    {result.loading && <Loading />}
    {result.data?.length ? <TableScroll label="日志记录"><table>
      <thead><tr><th scope="col">时间</th><th scope="col">请求 ID</th><th scope="col">操作者</th><th scope="col">操作</th><th scope="col">对象</th></tr></thead>
      <tbody>{result.data.map((row, index) => <tr key={row.requestId + index}>
        <td className="management-date">{formatTime(row.at)}</td><td className="management-description"><code>{row.requestId}</code></td><td className="management-description">{row.actor}</td><td>{row.action}</td><td className="management-description">{row.object}</td>
      </tr>)}</tbody>
    </table></TableScroll> : result.data && <Empty>没有匹配的记录。</Empty>}
  </Card>
}
