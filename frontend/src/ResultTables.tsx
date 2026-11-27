import { useEffect, useState } from 'react'
import { Database, Plus } from 'lucide-react'
import { admin, collect, formatTime, type Source, type SourceTable } from './api'
import { Button, Card, ConfirmAction, Empty, ErrorNotice, InfoPairs, Loading, PageHead, Select, Status, Success, TableScroll, TextInput, useLoad } from './ui'
import { FieldChoices } from './WorkspaceAdmin'

type Relation = { schema: string; table: string }
type Column = { columnName: string; type: string; nullable: boolean }
type Description = Relation & { columns: Column[]; sortKeyColumnNames: string[] }
type Registration = SourceTable & Relation & { organizationIds: string[]; registeredAt: string }
type Grant = { subjectType: string; subjectId: string; organizationIds: string[]; usableFieldIds: string[]; readableFieldIds: string[] }
type Member = { userId: string; status: string }
type Caller = { callerId: string; name: string }
type Props = {
  base: string; root: string; csrf: string; userId: string; tableId?: string
  sourceId?: string
  link: (href: string, label: string) => React.ReactNode
  navigate: (href: string, options?: { replace?: boolean }) => void
}

const collection = '/result-table-registrations'

function registrationUrl(root: string, id?: string) {
  return root + '/result-tables' + (id ? '/' + encodeURIComponent(id) : '')
}
function relationLabel(relation: Relation) {
  return relation.schema + '.' + relation.table
}

export function ResultTables(props: Props) {
  if (props.tableId === 'new') return <RegisterTable {...props} />
  if (props.tableId) return <ResultDetail {...props} tableId={props.tableId} />
  return <ResultList {...props} />
}

function ResultList({ base, root, link, navigate }: Props) {
  const result = useLoad(signal => collect<Registration>(base + collection, signal), base + collection)
  const [filter, setFilter] = useState('')
  const matches = result.data?.filter(row => [row.name, row.table, row.sourceName, row.schema].some(value => value?.toLowerCase().includes(filter.trim().toLowerCase())))
  return <>
    <PageHead title="结果表" description="从已保存的连接登记结果表，并为场景和调用方配置访问范围。"
      actions={<Button primary onClick={() => navigate(registrationUrl(root, 'new'))}><Plus size={16} />登记结果表</Button>} />
    <Card title="已登记结果表" actions={<TextInput label="筛选结果表" type="search" value={filter} onChange={e => setFilter(e.target.value)} />}>
      {result.loading && <Loading />}
      <ErrorNotice error={result.error} retry={result.reload} />
      {matches?.length ? <TableScroll label="结果表列表"><table>
        <thead><tr><th>结果表</th><th>连接</th><th>行范围</th><th>字段数</th><th>连接状态</th></tr></thead>
        <tbody>{matches.map(row => <tr key={row.tableId}>
          <td>{link(registrationUrl(root, row.tableId), row.name || row.table)}<code className="subline">{relationLabel(row)}</code></td>
          <td>{row.sourceName}</td><td>{row.organizationFieldId ? row.organizationIds.join('、') : '租户独占'}</td>
          <td>{row.fields?.length ?? 0}</td><td><Status status={row.status} /></td>
        </tr>)}</tbody>
      </table></TableScroll> : result.data && <Empty>{filter ? '没有匹配的结果表。' : '还没有通过数据库连接登记的结果表。'}</Empty>}
    </Card>
  </>
}

function RegisterTable({ base, root, csrf, sourceId: preferredSource, link, navigate }: Props) {
  const path = base + collection
  const sources = useLoad(signal => collect<Source>(base + '/sources', signal), base + '/result-table-sources')
  const eligible = sources.data?.filter(item => item.capabilities?.includes('source.registerResults')) ?? []
  const [sourceId, setSourceId] = useState(preferredSource || '')
  const [search, setSearch] = useState('')
  const [query, setQuery] = useState('')
  const catalogPath = path + '/catalog?' + new URLSearchParams({ sourceId, name: query })
  const catalog = useLoad(signal => sourceId ? collect<Relation>(catalogPath, signal) : Promise.resolve([]), catalogPath)
  const [targetKey, setTargetKey] = useState('')
  const [target, setTarget] = useState<Relation>()
  const detailsPath = catalogPath + '&' + new URLSearchParams({ schema: target?.schema || '', table: target?.table || '' })
  const details = useLoad(signal => target ? admin<Description>(detailsPath, { signal }) : Promise.resolve(undefined), detailsPath)
  const detail = details.data
  const [name, setName] = useState('')
  const [range, setRange] = useState('organization')
  const [organizationColumn, setOrgColumn] = useState('')
  const [organizations, setOrganizations] = useState('')
  const [selected, setSelected] = useState<string[]>()
  const [aliases, setAliases] = useState<Record<string,string>>({})
  const [error, setError] = useState<unknown>()
  const [pending, setPending] = useState(false)
  const requiredColumns = [...(detail?.sortKeyColumnNames ?? []), ...(range === 'organization' && organizationColumn ? [organizationColumn] : [])]
  const allowedColumns = new Set([...(selected ?? detail?.columns.map(column => column.columnName) ?? []), ...requiredColumns])
  const orgs = organizations.split(/[,，]/).map(org => org.trim()).filter(Boolean)
  const canSave = !!sourceId && !!target && !!detail && !!name.trim() && allowedColumns.size > 0 && (range === 'isolated' || (!!organizationColumn && orgs.length > 0))
  function choose(relation: Relation | undefined) {
    setTarget(relation)
    setTargetKey(relation ? JSON.stringify(relation) : '')
    setName(relation?.table ?? '')
    setOrgColumn('')
    setSelected(undefined)
    setAliases({})
    setError(undefined)
  }
  async function save() {
    if (!canSave || !target || !detail || pending) return
    setPending(true); setError(undefined)
    try {
      const entry = await admin<Registration>(path, { method: 'POST', csrf, body: {
        ...target, sourceId, name: name.trim(), fields: detail.columns.filter(column => allowedColumns.has(column.columnName)).map(column => ({
          columnName: column.columnName, alias: aliases[column.columnName]?.trim() || '',
        })), isolated: range === 'isolated', organizationColumn: range === 'organization' ? organizationColumn : undefined,
        organizationIds: range === 'organization' ? orgs : [],
      } })
      navigate(registrationUrl(root, entry.tableId), { replace: true })
    } catch (failure) { setError(failure) } finally { setPending(false) }
  }
  return <>
    <PageHead title="登记结果表" breadcrumb={link(registrationUrl(root), '结果表')} />
    <div className="bento">
      <Card className="primary-span" title="选择数据库表">
        <div className="fields">
          <Select label="已保存的连接" value={sourceId} disabled={pending} onChange={e => { setSourceId(e.target.value); choose(undefined); setSearch(''); setQuery('') }}>
            <option value="">选择本地 PostgreSQL 连接</option>
            {eligible.map(item => <option key={item.sourceId} value={item.sourceId}>{item.name} · {item.database}</option>)}
          </Select>
          {sources.loading && <Loading />}
          <ErrorNotice error={sources.error ?? catalog.error ?? details.error} />
          {sources.data && !eligible.length && <Empty action={link(root + '/sources/new', '新增数据库连接')}>没有可登记的本地 PostgreSQL 连接。</Empty>}
          {sourceId && <form className="actions" onSubmit={e => { e.preventDefault(); setQuery(search.trim()) }}>
            <TextInput label="查找表" value={search} onChange={e => setSearch(e.target.value)} />
            <Button type="submit" disabled={pending}>搜索数据库表</Button>
          </form>}
          {catalog.loading && sourceId && <Loading label="正在读取表目录" />}
          {!!sourceId && !!catalog.data?.length && <Select label="数据库表" value={targetKey} disabled={pending}
            onChange={e => choose(catalog.data?.find(relation => JSON.stringify(relation) === e.target.value))}>
            <option value="">选择结果表</option>
            {target && !catalog.data.some(relation => JSON.stringify(relation) === targetKey) && <option value={targetKey}>{relationLabel(target)}</option>}
            {catalog.data.map(relation => <option key={JSON.stringify(relation)} value={JSON.stringify(relation)}>{relationLabel(relation)}</option>)}
          </Select>}
          {catalog.data?.length === 0 && sourceId && !catalog.error && <Empty>此连接的表目录没有匹配记录。</Empty>}
          {target && details.loading && <Loading label="正在检查字段和排序键" />}
        </div>
        {detail && <form className="fields spaced" onSubmit={e => { e.preventDefault(); void save() }}>
          <TextInput label="结果表名称" value={name} readOnly={pending} onChange={e => setName(e.target.value)} required />
          <Select label="行范围" value={range} disabled={pending} onChange={e => setRange(e.target.value)}>
            <option value="organization">按组织范围授权</option><option value="isolated">登记为租户独占结果表</option>
          </Select>
          {range === 'organization' && <div className="field-grid">
            <Select label="组织字段" value={organizationColumn} disabled={pending} onChange={e => setOrgColumn(e.target.value)}>
              <option value="">请选择非空文本字段</option>
              {detail.columns.filter(column => column.type === 'string' && !column.nullable).map(column => <option key={column.columnName}>{column.columnName}</option>)}
            </Select>
            <TextInput label="可授权组织" hint="多个组织标识用逗号分隔" value={organizations} readOnly={pending} onChange={e => setOrganizations(e.target.value)} />
          </div>}
          {range === 'isolated' && <p role="status">此模式允许获授权主体读取整张表的行。请确认结果表专属于本租户。</p>}
          <TableScroll label="登记字段选择"><table>
            <thead><tr><th>登记</th><th>数据库字段</th><th>类型</th><th>字段别名</th></tr></thead>
            <tbody>{detail.columns.map(column => {
              const key = column.columnName
              const required = requiredColumns.includes(key)
              return <tr key={key}>
                <td><input aria-label={'登记字段 ' + key} type="checkbox" checked={allowedColumns.has(key)} disabled={required || pending}
                  onChange={e => setSelected(e.target.checked ? [...allowedColumns, key] : [...allowedColumns].filter(name => name !== key))} /></td>
                <td><code>{key}</code>{detail.sortKeyColumnNames.includes(key) && <small className="subline">排序键</small>}</td>
                <td>{column.type}</td><td><input aria-label={'字段别名 ' + key} placeholder="自动生成" value={aliases[key] || ''} readOnly={pending}
                  onChange={e => setAliases({ ...aliases, [key]: e.target.value })} /></td>
              </tr>
            })}</tbody>
          </table></TableScroll>
          <ErrorNotice error={error} />
          <div className="actions"><Button primary type="submit" disabled={!canSave || pending}>{pending ? '正在登记…' : '登记结果表'}</Button>
            <Button disabled={pending} onClick={() => navigate(registrationUrl(root))}>取消</Button></div>
        </form>}
      </Card>
      <Card className="secondary-span" title="结果表要求">
        <InfoPairs rows={[
          ['连接范围', '本地 PostgreSQL 已保存连接'],
          ['排序键', detail?.sortKeyColumnNames.join('、') || '主键或非空唯一键'],
          ['场景查数', '登记后，为预览人员授予字段和行范围'],
        ]} />
      </Card>
    </div>
  </>
}

function ResultDetail({ base, root, csrf, userId, tableId, link, navigate }: Props & { tableId: string }) {
  const path = base + collection + '/' + encodeURIComponent(tableId)
  const result = useLoad(signal => admin<Registration>(path, { signal }), path)
  const entry = result.data
  return <>
    <PageHead title={entry?.name || '结果表详情'} description={entry ? relationLabel(entry) : undefined}
      breadcrumb={link(registrationUrl(root), '结果表')} actions={entry && <ConfirmAction title="移除结果表登记"
        description="移除登记会收回关联授权。有场景仍引用此结果表时，平台会拦截。"
        confirmLabel="确认移除" pendingLabel="正在移除…" danger action={async () => {
          await admin(path, { method: 'DELETE', csrf }); navigate(registrationUrl(root), { replace: true })
        }}>移除登记</ConfirmAction>} />
    {result.loading && <Loading />}
    <ErrorNotice error={result.error} retry={result.reload} />
    {entry && <div className="bento">
      <Card title="登记信息" className="primary-span">
        <InfoPairs rows={[
          ['连接', entry.sourceName],
          ['排序键', entry.sortKeyFieldIds?.map(id => entry.fields?.find(field => field.fieldId === id)?.columnName || id).join('、')],
          ['行范围', entry.organizationFieldId ? entry.organizationIds.join('、') : '租户独占'],
          ['登记时间', formatTime(entry.registeredAt)],
        ]} />
      </Card>
      <Card title="场景使用" className="secondary-span">
        <p>授权后，可在场景的「数据范围」选择此结果表。</p>
        <div className="actions">{link(root + '/scenes/new', '新建场景')}</div>
      </Card>
      <RegistrationGrants base={base} path={path} csrf={csrf} userId={userId} entry={entry} />
    </div>}
  </>
}

function RegistrationGrants({ base, path, csrf, userId, entry }: { base: string; path: string; csrf: string; userId: string; entry: Registration }) {
  const grants = useLoad(signal => collect<Grant>(path + '/grants', signal), path + '/grants')
  const members = useLoad(signal => collect<Member>(base + '/members', signal), base + '/members')
  const callers = useLoad(signal => collect<Caller>(base + '/callers', signal), base + '/callers')
  const [kind, setKind] = useState('member')
  const [subject, setSubject] = useState(userId)
  const [organizations, setOrganizations] = useState(entry.organizationIds)
  const [usable, setUsable] = useState(entry.fields?.map(field => field.fieldId) ?? [])
  const [readable, setReadable] = useState(entry.fields?.map(field => field.fieldId) ?? [])
  const [pending, setPending] = useState(false)
  const [error, setError] = useState<unknown>()
  const [feedback, setFeedback] = useState('')
  useEffect(() => {
    if (!grants.data) return
    const existing = grants.data.find(item => item.subjectType === kind && item.subjectId === subject)
    setOrganizations(existing?.organizationIds ?? entry.organizationIds)
    setUsable(existing?.usableFieldIds ?? entry.fields?.map(field => field.fieldId) ?? [])
    setReadable(existing?.readableFieldIds ?? entry.fields?.map(field => field.fieldId) ?? [])
  }, [grants.data, kind, subject, entry])
  function choose(type: string, id: string) {
    setKind(type); setSubject(id); setError(undefined)
  }
  const grantPath = (type: string, id: string) => path + '/grants/' + type + '/' + encodeURIComponent(id)
  const canSave = !!subject && !grants.loading && !grants.error && (!entry.organizationFieldId || organizations.length > 0)
  async function save() {
    if (!canSave || pending) return
    setPending(true); setError(undefined); setFeedback('')
    try {
      await admin(grantPath(kind, subject), { method: 'PUT', csrf, body: { organizationIds: organizations, usableFieldIds: usable, readableFieldIds: readable } })
      grants.reload()
      setFeedback('结果表授权已保存。')
    } catch (failure) { setError(failure) } finally { setPending(false) }
  }
  return <Card title="结果表授权" className="full-span">
    {feedback && <Success>{feedback}</Success>}
    <ErrorNotice error={error ?? grants.error ?? members.error ?? callers.error} />
    {grants.data?.length ? <TableScroll label="现有授权"><table>
      <thead><tr><th>主体</th><th>组织范围</th><th>可计算字段</th><th>可返回字段</th><th>操作</th></tr></thead>
      <tbody>{grants.data.map(grant => <tr key={grant.subjectType + '/' + grant.subjectId}>
        <td>{grant.subjectId}</td><td>{grant.organizationIds.join('、') || '租户独占'}</td>
        <td>{grant.usableFieldIds.length}</td><td>{grant.readableFieldIds.length}</td>
        <td><div className="actions">
          <Button onClick={() => choose(grant.subjectType, grant.subjectId)}>编辑授权</Button>
          <ConfirmAction title="撤回结果表授权" description={'将收回 ' + grant.subjectId + ' 对此表的访问授权。'}
            confirmLabel="确认撤回" pendingLabel="正在撤回…" danger action={async () => {
              await admin(grantPath(grant.subjectType, grant.subjectId), { method: 'DELETE', csrf })
              grants.reload()
              setFeedback('结果表授权已撤回。')
            }}>撤回</ConfirmAction>
        </div></td>
      </tr>)}</tbody>
    </table></TableScroll> : grants.data && <Empty>此结果表尚未授权。</Empty>}
    <form className="fields spaced" onSubmit={e => { e.preventDefault(); void save() }}>
      <div className="field-grid">
        <Select label="主体类型" value={kind} disabled={pending} onChange={e => choose(e.target.value, e.target.value === 'member' ? userId : '')}>
          <option value="member">成员</option><option value="caller">外部调用方</option>
        </Select>
        <Select label="授权对象" value={subject} disabled={pending} onChange={e => choose(kind, e.target.value)}>
          <option value="">请选择</option>
          {kind === 'member' ? members.data?.filter(item => item.status === 'active').map(item => <option key={item.userId}>{item.userId}</option>)
            : callers.data?.map(item => <option value={item.callerId} key={item.callerId}>{item.name}</option>)}
        </Select>
      </div>
      {!!entry.organizationIds.length && <fieldset className="rule-section"><legend>获准组织</legend><div className="actions">
        {entry.organizationIds.map(org => <label className="check" key={org}>
          <input type="checkbox" checked={organizations.includes(org)} onChange={e => setOrganizations(e.target.checked ? [...organizations, org] : organizations.filter(value => value !== org))} />{org}
        </label>)}
      </div></fieldset>}
      <div className="field-grid">
        <FieldChoices title="可用于计算" table={entry} ids={usable} change={setUsable} />
        <FieldChoices title="可返回结果" table={entry} ids={readable} change={setReadable} />
      </div>
      <div><Button primary type="submit" disabled={!canSave || pending}><Database size={16} />{pending ? '正在保存…' : '保存授权'}</Button></div>
    </form>
  </Card>
}
