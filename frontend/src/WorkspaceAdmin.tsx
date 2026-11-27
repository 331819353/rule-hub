import { useState } from 'react'
import { admin, collect, formatTime, getTables, permitted, type SourceTable } from './api'
import { Button, Card, ConfirmAction, Empty, ErrorNotice, Loading, PageHead, Select, Status, Success, TableScroll, TextInput, useLoad } from './ui'

type Member = { userId: string; role: string; status: string }
type Invitation = { invitationId: string; subject: string; role: string; status: string; expiresAt: string; invitationPath: string }
type ObjectGrant = { userId: string; access: string }
type DataGrant = { tableId: string; organizationIds: string[]; usableFieldIds: string[]; readableFieldIds: string[] }
type Props = { base: string; csrf: string; capabilities: string[] }

const roleName = (role: string) => role === 'tenant_admin' ? '租户管理员' : '成员'

export function Members({ base, csrf, capabilities }: Props) {
  const members = useLoad(signal => collect<Member>(base + '/members', signal), base + '/members')
  const [selected, setSelected] = useState('')
  const [filter, setFilter] = useState('')
  const member = members.data?.find(item => item.userId === selected)
  return <>
    <PageHead title="成员管理" description="维护工作区成员角色、访问状态和结果表授权。" />
    <div className="bento">
      <Card title="成员列表" className="full-span" actions={<TextInput label="筛选成员" type="search" value={filter} onChange={e => setFilter(e.target.value)} />}>
        {members.loading && <Loading />}
        <ErrorNotice error={members.error} retry={members.reload} />
        {members.data && <TableScroll label="成员列表"><table>
          <thead><tr><th>成员标识</th><th>角色</th><th>状态</th><th>操作</th></tr></thead>
          <tbody>{members.data.filter(item => item.userId.toLowerCase().includes(filter.trim().toLowerCase())).map(item => <tr key={item.userId}>
            <td><code>{item.userId}</code></td><td>{roleName(item.role)}</td><td><Status status={item.status} /></td>
            <td><Button onClick={() => setSelected(item.userId)}>管理成员</Button></td>
          </tr>)}</tbody>
        </table></TableScroll>}
      </Card>
      {member && <MemberDetail key={member.userId} member={member} base={base} csrf={csrf} capabilities={capabilities}
        onChange={members.reload} onRemove={() => { setSelected(''); members.reload() }} />}
      {permitted(capabilities, 'member.invite') && <Invitations base={base} csrf={csrf} />}
    </div>
  </>
}

function MemberDetail({ member, base, csrf, capabilities, onChange, onRemove }: Props & { member: Member; onChange: () => void; onRemove: () => void }) {
  const path = base + '/members/' + encodeURIComponent(member.userId)
  const [role, setRole] = useState(member.role)
  const [error, setError] = useState<unknown>()
  const [saving, setSaving] = useState(false)
  const [message, setMessage] = useState('')
  async function saveRole() {
    setSaving(true); setError(undefined); setMessage('')
    try {
      await admin(path, { method: 'PATCH', csrf, body: { role } })
      setMessage('成员角色已保存。')
      onChange()
    } catch (error) { setError(error) } finally { setSaving(false) }
  }
  return <>
    <Card title={'成员 ' + member.userId} className="secondary-span">
      <div className="fields">
        <Select label="成员角色" value={role} disabled={!permitted(capabilities, 'member.edit')} onChange={e => setRole(e.target.value)}>
          <option value="user">成员</option><option value="tenant_admin">租户管理员</option>
        </Select>
        <ErrorNotice error={error} />
        {message && <Success>{message}</Success>}
        <div className="actions">
          {permitted(capabilities, 'member.edit') && <>
            <Button primary disabled={saving || role === member.role} onClick={() => void saveRole()}>保存角色</Button>
            <ConfirmAction title={member.status === 'active' ? '停用成员' : '恢复成员'} description={'目标成员 ' + member.userId}
              confirmLabel="确认" pendingLabel="正在提交…" disabled={saving}
              action={async () => { await admin(path, { method: 'PATCH', csrf, body: { status: member.status === 'active' ? 'disabled' : 'active' } }); onChange() }}>
              {member.status === 'active' ? '停用成员' : '恢复成员'}
            </ConfirmAction>
          </>}
          {permitted(capabilities, 'member.remove') && <ConfirmAction title="移除成员" description={'移除 ' + member.userId + ' 将一并收回该成员的对象和数据授权。'}
            confirmLabel="确认移除" pendingLabel="正在移除…" danger disabled={saving}
            action={async () => { await admin(path, { method: 'DELETE', csrf }); onRemove() }}>移除成员</ConfirmAction>}
        </div>
      </div>
    </Card>
    {permitted(capabilities, 'member.grant') && <MemberDataGrants path={path} base={base} csrf={csrf} />}
  </>
}

function MemberDataGrants({ path, base, csrf }: { path: string; base: string; csrf: string }) {
  const grants = useLoad(signal => collect<DataGrant>(path + '/data-grants', signal), path + '/data-grants')
  const tables = useLoad(signal => getTables(base, signal), base + '/result-tables')
  const [tableId, setTableId] = useState('')
  const [organizations, setOrganizations] = useState('')
  const [usable, setUsable] = useState<string[]>([])
  const [readable, setReadable] = useState<string[]>([])
  const [error, setError] = useState<unknown>()
  const [pending, setPending] = useState(false)
  const table = tables.data?.find(entry => entry.tableId === tableId)
  function loadGrant(id: string) {
    const grant = grants.data?.find(item => item.tableId === id)
    setTableId(id); setOrganizations(grant?.organizationIds.join(', ') ?? '')
    setUsable(grant?.usableFieldIds ?? []); setReadable(grant?.readableFieldIds ?? [])
  }
  async function save() {
    setPending(true); setError(undefined)
    try {
      await admin(path + '/data-grants/' + encodeURIComponent(tableId), { method: 'PUT', csrf, body: {
        organizationIds: organizations.split(',').map(value => value.trim()).filter(Boolean),
        usableFieldIds: usable, readableFieldIds: readable,
      } })
      grants.reload()
    } catch (error) { setError(error) } finally { setPending(false) }
  }
  return <Card title="结果表授权" className="primary-span">
    <ErrorNotice error={error ?? grants.error ?? tables.error} />
    {grants.data?.length ? <TableScroll label="成员结果表授权"><table>
      <thead><tr><th>结果表</th><th>组织</th><th>可计算字段</th><th>可返回字段</th><th>操作</th></tr></thead>
      <tbody>{grants.data.map(grant => <tr key={grant.tableId}>
        <td>{tables.data?.find(item => item.tableId === grant.tableId)?.name || grant.tableId}</td><td>{grant.organizationIds.join('、')}</td>
        <td>{grant.usableFieldIds.length}</td><td>{grant.readableFieldIds.length}</td>
        <td><div className="actions"><Button onClick={() => loadGrant(grant.tableId)}>编辑</Button>
          <ConfirmAction title="撤回结果表授权" description="该成员之后无法使用此结果表。"
            confirmLabel="确认撤回" pendingLabel="正在撤回…" danger action={async () => {
              await admin(path + '/data-grants/' + encodeURIComponent(grant.tableId), { method: 'DELETE', csrf })
              grants.reload()
              if (tableId === grant.tableId) loadGrant('')
            }}>撤回</ConfirmAction></div></td>
      </tr>)}</tbody></table></TableScroll> : <Empty>该成员还没有结果表授权。</Empty>}
    <form className="fields" onSubmit={e => { e.preventDefault(); if (table && organizations.trim() && !pending) void save() }}>
      <div className="field-grid">
        <Select label="选择结果表" value={tableId} onChange={e => loadGrant(e.target.value)}>
          <option value="">请选择</option>{tables.data?.map(item => <option key={item.tableId} value={item.tableId}>{item.sourceName} · {item.name || item.tableId}</option>)}
        </Select>
        <TextInput label="组织标识" hint="多个组织用逗号分隔" value={organizations} onChange={e => setOrganizations(e.target.value)} />
      </div>
      {table && <div className="field-grid"><FieldChoices title="可用于计算" table={table} ids={usable} change={setUsable} />
        <FieldChoices title="可返回结果" table={table} ids={readable} change={setReadable} /></div>}
      <div><Button primary type="submit" disabled={!table || !organizations.trim() || pending}>保存授权</Button></div>
    </form>
  </Card>
}

export function FieldChoices({ title, table, ids, change }: { title: string; table: SourceTable; ids: string[]; change: (ids: string[]) => void }) {
  return <fieldset className="fields"><legend>{title}</legend>{table.fields?.map(field =>
    <label className="check" key={field.fieldId}><input type="checkbox" checked={ids.includes(field.fieldId)}
      onChange={e => change(e.target.checked ? [...ids, field.fieldId] : ids.filter(id => id !== field.fieldId))} />
      {field.alias || field.columnName || field.fieldId}
    </label>)}</fieldset>
}

function Invitations({ base, csrf }: { base: string; csrf: string }) {
  const path = base + '/invitations'
  const result = useLoad(signal => collect<Invitation>(path, signal), path)
  const [subject, setSubject] = useState('secondary')
  const [role, setRole] = useState('user')
  const [days, setDays] = useState('7')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>()
  async function invite() {
    setBusy(true); setError(undefined)
    try {
      await admin(path, { method: 'POST', csrf, body: {
        invitee: { issuer: 'rulehub-local', subject }, role, expiresAt: new Date(Date.now() + Number(days) * 86400000).toISOString(),
      } })
      result.reload()
    } catch (error) { setError(error) } finally { setBusy(false) }
  }
  return <Card title="邀请成员" className="full-span">
    <form className="fields" onSubmit={e => { e.preventDefault(); if (!busy) void invite() }}>
      <div className="field-grid">
        <Select label="本地测试身份" value={subject} onChange={e => setSubject(e.target.value)}>
          <option value="secondary">本地隔离样例用户</option><option value="primary">本地工单管理员</option>
        </Select>
        <Select label="邀请角色" value={role} onChange={e => setRole(e.target.value)}>
          <option value="user">成员</option><option value="tenant_admin">租户管理员</option>
        </Select>
        <TextInput type="number" label="有效天数" value={days} min={1} max={90} step={1} required onChange={e => setDays(e.target.value)} />
      </div>
      <div><Button primary type="submit" disabled={busy}>生成邀请链接</Button></div>
    </form>
    <ErrorNotice error={error ?? result.error} />
    {result.data?.length ? <TableScroll label="邀请列表"><table>
      <thead><tr><th>账号</th><th>角色</th><th>状态</th><th>到期时间</th><th>邀请链接</th><th>操作</th></tr></thead>
      <tbody>{result.data.map(item => <tr key={item.invitationId}>
        <td>{item.subject}</td><td>{roleName(item.role)}</td><td>{item.status === 'accepted' ? '已接受' : <Status status={item.status} />}</td>
        <td>{formatTime(item.expiresAt)}</td><td>{item.status === 'active' && <a href={item.invitationPath}>打开邀请</a>}</td>
        <td>{item.status === 'active' && <ConfirmAction title="撤销邀请" description="撤销后，这个邀请链接将失效。"
          confirmLabel="确认撤销" pendingLabel="正在撤销…" danger
          action={async () => { await admin(path + '/' + encodeURIComponent(item.invitationId) + '/revoke', { method: 'POST', csrf }); result.reload() }}>撤销</ConfirmAction>}</td>
      </tr>)}</tbody></table></TableScroll> : <Empty>还没有邀请。</Empty>}
  </Card>
}

export function ObjectGrants({ label, path, base, csrf }: { label: string; path: string; base: string; csrf: string }) {
  const grants = useLoad(signal => collect<ObjectGrant>(path + '/grants', signal), path + '/grants')
  const members = useLoad(signal => collect<Member>(base + '/members', signal), base + '/members')
  const [userId, setUserId] = useState('')
  const [access, setAccess] = useState('read')
  const [pending, setPending] = useState(false)
  const [error, setError] = useState<unknown>()
  async function save() {
    setPending(true); setError(undefined)
    try { await admin(path + '/grants/' + encodeURIComponent(userId), { method: 'PUT', csrf, body: { access } }); grants.reload() }
    catch (error) { setError(error) } finally { setPending(false) }
  }
  return <Card title={label + '授权'} className="full-span" subtitle="管理该对象及其版本的读取和编辑权限。">
    <ErrorNotice error={error ?? grants.error ?? members.error} />
    <form className="fields" onSubmit={e => { e.preventDefault(); if (userId && !pending) void save() }}>
      <div className="field-grid">
        <Select label="成员" value={userId} onChange={e => setUserId(e.target.value)}>
          <option value="">请选择</option>{members.data?.filter(member => member.status === 'active' && member.role === 'user').map(member =>
            <option key={member.userId} value={member.userId}>{member.userId}</option>)}
        </Select>
        <Select label="权限" value={access} onChange={e => setAccess(e.target.value)}><option value="read">读取</option><option value="edit">编辑</option></Select>
      </div>
      <div><Button primary type="submit" disabled={!userId || pending}>保存授权</Button></div>
    </form>
    {grants.data?.length ? <TableScroll label={label + '授权记录'}><table>
      <thead><tr><th>成员</th><th>权限</th><th>操作</th></tr></thead>
      <tbody>{grants.data.map(row => <tr key={row.userId}>
        <td>{row.userId}</td><td>{row.access === 'edit' ? '编辑' : '读取'}</td>
        <td><div className="actions"><Button onClick={() => { setUserId(row.userId); setAccess(row.access) }}>编辑</Button>
          <ConfirmAction title="撤销对象授权" description={'将收回 ' + row.userId + ' 对此' + label + '的授权。'}
            confirmLabel="确认撤销" pendingLabel="正在撤销…" danger action={async () => {
              await admin(path + '/grants/' + encodeURIComponent(row.userId), { method: 'DELETE', csrf })
              grants.reload()
            }}>撤销</ConfirmAction></div></td>
      </tr>)}</tbody></table></TableScroll> : <Empty>还没有单独授予的成员权限。</Empty>}
  </Card>
}

type PlatformTenant = { tenantId: string; name: string; status: string; administratorUserIds: string[] }
type PlatformUser = { userId: string; subject: string; status: string; issuer: string }
export function PlatformAdmin({ csrf, refreshSession }: { csrf: string; refreshSession: () => Promise<void> }) {
  const tenants = useLoad(signal => collect<PlatformTenant>('/tenants', signal), '/platform/tenants')
  const users = useLoad(signal => collect<PlatformUser>('/users', signal), '/platform/users')
  const [code, setCode] = useState('')
  const [name, setName] = useState('')
  const [administratorUserId, setAdmin] = useState('')
  const [targetTenant, setTargetTenant] = useState('')
  const [targetUser, setTargetUser] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>()
  async function change(path: string, body: object) {
    setBusy(true); setError(undefined)
    try { await admin(path, { method: 'POST', csrf, body }); tenants.reload(); users.reload(); await refreshSession(); return true }
    catch (error) { setError(error); return false } finally { setBusy(false) }
  }
  return <>
    <PageHead title="平台管理" description="管理本地平台账号和租户生命周期。" />
    <ErrorNotice error={error ?? tenants.error ?? users.error} />
    <div className="bento">
      <Card title="租户" className="full-span">
        {tenants.loading && <Loading />}
        {tenants.data && <TableScroll label="平台租户"><table>
          <thead><tr><th>名称</th><th>状态</th><th>管理员</th><th>操作</th></tr></thead>
          <tbody>{tenants.data.map(tenant => <tr key={tenant.tenantId}>
            <td>{tenant.name}<code className="subline">{tenant.tenantId}</code></td>
            <td>{({ temporary: '临时', formal: '正式', frozen: '冻结' } as Record<string,string>)[tenant.status] || tenant.status}</td>
            <td>{tenant.administratorUserIds.join('、')}</td><td><div className="actions">
              {(tenant.status === 'temporary' ? [['convert', '转正'], ['freeze', '冻结']] : tenant.status === 'frozen' ? [['resume', '恢复']] : [['freeze', '冻结']]).map(([operation, label]) =>
                <ConfirmAction key={operation} compact title={label + '租户'} description={'目标租户「' + tenant.name + '」。'}
                  confirmLabel={'确认' + label} pendingLabel="正在提交…" action={async () => {
                    await admin('/tenants/' + encodeURIComponent(tenant.tenantId) + '/' + operation, { method: 'POST', csrf })
                    tenants.reload()
                    await refreshSession()
                  }}>{label}</ConfirmAction>)}
            </div></td>
          </tr>)}</tbody></table></TableScroll>}
      </Card>
      <Card title="创建正式租户" className="primary-span">
        <form className="fields" onSubmit={e => { e.preventDefault(); void change('/tenants', { code: code.trim(), name: name.trim(), administratorUserId }).then(ok => {
          if (ok) { setCode(''); setName('') }
        }) }}>
          <TextInput label="租户编码" value={code} required onChange={e => setCode(e.target.value)} />
          <TextInput label="租户名称" value={name} required onChange={e => setName(e.target.value)} />
          <Select label="租户管理员" value={administratorUserId} required onChange={e => setAdmin(e.target.value)}>
            <option value="">请选择账号</option>{users.data?.filter(user => user.status === 'active').map(user => <option key={user.userId}>{user.userId}</option>)}
          </Select>
          <div><Button primary type="submit" disabled={busy}>创建租户</Button></div>
        </form>
      </Card>
      <Card title="补设管理员" className="secondary-span">
        <form className="fields" onSubmit={e => { e.preventDefault(); void change('/tenants/' + encodeURIComponent(targetTenant) + '/administrators', { userId: targetUser }) }}>
          <Select label="目标租户" value={targetTenant} required onChange={e => setTargetTenant(e.target.value)}>
            <option value="">请选择租户</option>{tenants.data?.map(tenant => <option key={tenant.tenantId} value={tenant.tenantId}>{tenant.name}</option>)}
          </Select>
          <Select label="管理员账号" value={targetUser} required onChange={e => setTargetUser(e.target.value)}>
            <option value="">请选择账号</option>{users.data?.filter(user => user.status === 'active').map(user => <option key={user.userId}>{user.userId}</option>)}
          </Select>
          <div><Button primary type="submit" disabled={busy}>补设管理员</Button></div>
        </form>
      </Card>
      <Card title="平台账号" className="full-span">
        {users.data && <TableScroll label="平台账号"><table><thead><tr><th>账号</th><th>签发方</th><th>状态</th><th>操作</th></tr></thead>
          <tbody>{users.data.map(user => <tr key={user.userId}><td>{user.userId}</td><td>{user.issuer}</td><td><Status status={user.status} /></td>
            <td>{user.subject !== 'primary' && <ConfirmAction title={user.status === 'active' ? '停用账号' : '恢复账号'}
              description={'此操作适用于平台账号 ' + user.userId + '。'} confirmLabel="确认" pendingLabel="正在提交…" action={async () => {
                await admin('/users/' + encodeURIComponent(user.userId) + (user.status === 'active' ? '/disable' : '/enable'), { method: 'POST', csrf })
                users.reload()
              }}>{user.status === 'active' ? '停用账号' : '恢复账号'}</ConfirmAction>}</td>
          </tr>)}</tbody></table></TableScroll>}
      </Card>
    </div>
  </>
}

export function AcceptInvitation({ id, csrf }: { id: string; csrf: string }) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>()
  async function accept() {
    setBusy(true); setError(undefined)
    try {
      const membership = await admin<{ tenantId: string }>('/invitations/' + encodeURIComponent(id) + '/accept', { method: 'POST', csrf })
      await admin('/session/tenant', { method: 'POST', csrf, body: { tenantId: membership.tenantId } })
      window.location.assign('/workspaces/' + encodeURIComponent(membership.tenantId) + '/sources')
    } catch (error) { setError(error) } finally { setBusy(false) }
  }
  return <Card title="加入工作区" subtitle="以当前登录身份接受此邀请。">
    <ErrorNotice error={error} />
    <Button primary disabled={busy} onClick={() => void accept()}>{busy ? '正在接受…' : '接受邀请'}</Button>
  </Card>
}

type Log = { requestId: string; actor?: string; action?: string; object?: string; at?: string; callerId?: string; serviceCode?: string; serviceVersion?: number; status?: number; errorCode?: string; durationMs?: number; rowCount?: number; calledAt?: string }
export function ActivityLogs({ base, capabilities }: Props) {
  const [mode, setMode] = useState(permitted(capabilities, 'callLog.read') ? 'call' : 'audit')
  const [input, setInput] = useState('')
  const [query, setQuery] = useState('')
  const modePath = mode === 'call' ? '/call-logs' : '/audit-logs'
  const path = base + modePath + (query ? '?requestId=' + encodeURIComponent(query) : '')
  const result = useLoad(signal => collect<Log>(path, signal), path)
  return <>
    <PageHead title="操作日志" />
    <div className="actions">
      {permitted(capabilities, 'callLog.read') && <Button primary={mode === 'call'} onClick={() => { setMode('call'); setQuery(''); setInput('') }}>调用日志</Button>}
      <Button primary={mode === 'audit'} onClick={() => { setMode('audit'); setQuery(''); setInput('') }}>审计日志</Button>
    </div>
    <Card title={mode === 'call' ? '调用记录' : '审计记录'}>
      <form className="actions" onSubmit={e => { e.preventDefault(); setQuery(input.trim()) }}>
        <TextInput label="请求 ID" type="search" value={input} onChange={e => setInput(e.target.value)} />
        <Button type="submit">筛选</Button>
      </form>
      <ErrorNotice error={result.error} retry={result.reload} />
      {result.loading && <Loading />}
      {result.data?.length ? <TableScroll label="日志记录"><table>
        {mode === 'call' ? <>
          <thead><tr><th>时间</th><th>请求 ID</th><th>服务版本</th><th>调用方</th><th>状态</th><th>耗时</th><th>行数</th></tr></thead>
          <tbody>{result.data.map(row => <tr key={row.requestId}><td>{formatTime(row.calledAt)}</td><td><code>{row.requestId}</code></td>
            <td>{row.serviceCode}{row.serviceVersion ? ' · v' + row.serviceVersion : ''}</td><td>{row.callerId}</td>
            <td>{row.status}{row.errorCode ? ' · ' + row.errorCode : ''}</td><td>{row.durationMs} ms</td><td>{row.rowCount}</td></tr>)}</tbody>
        </> : <>
          <thead><tr><th>时间</th><th>请求 ID</th><th>操作者</th><th>操作</th><th>对象</th></tr></thead>
          <tbody>{result.data.map((row, index) => <tr key={row.requestId + index}><td>{formatTime(row.at)}</td><td><code>{row.requestId}</code></td>
            <td>{row.actor}</td><td>{row.action}</td><td>{row.object}</td></tr>)}</tbody>
        </>}
      </table></TableScroll> : result.data && <Empty>没有匹配的记录。</Empty>}
    </Card>
  </>
}
