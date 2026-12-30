import { useEffect, useState } from 'react'
import { Database, Plus } from 'lucide-react'
import { admin, collect, formatTime, objectValue, recordPath, type Source, type SourceTable } from './api'
import { Button, Card, ConfirmAction, Empty, ErrorNotice, Guidance, InfoPairs, Loading, PageHead, SearchInput, Select, Status, Success, TableScroll, TextArea, TextInput, useLoad } from './ui'
import { PagingFields, type PagingDraft } from './PagingFields'
import { inspectAPIRequest } from './apiSourceDraft'
import { FieldChoices } from './WorkspaceAdmin'

type Relation = { schema: string; table: string }
type Column = { columnName: string; type: string; nullable?: boolean }
type Description = Relation & { columns: Column[]; sortKeyColumnNames: string[] }
type Registration = SourceTable & Relation & { organizationIds: string[]; registeredAt: string; api?: unknown; sampleValues?: Record<string, string[]> }
type FieldUpdate = Registration & { affectedSceneCodes?: string[] }
type ReinferChange = { kind: 'type' | 'added' | 'nullable'; columnName: string; fieldId?: string; alias: string; from?: string; to: string; nullable?: boolean }
type ReinferRevert = { columnName: string; reason: string }
type ReinferPlan = { metadataRevision: number; changes: ReinferChange[]; missingColumns?: string[]; skippedColumns?: ReinferRevert[]; notes?: string[] }
type ReinferResult = FieldUpdate & { appliedChanges: ReinferChange[]; revertedChanges?: ReinferRevert[] }
type Grant = { subjectType: string; subjectId: string; organizationIds: string[]; usableFieldIds: string[]; readableFieldIds: string[] }
type Member = { userId: string; status: string }
type Props = {
  base: string; root: string; csrf: string; userId: string; canGrant: boolean; tableId?: string
  sourceId?: string
  link: (href: string, label: string) => React.ReactNode
  navigate: (href: string, options?: { replace?: boolean }) => void
}

const collection = '/result-table-registrations'
const exampleAPIFields = '[\n  { "columnName": "id", "type": "integer" }\n]'
const apiTypes = ['string', 'integer', 'decimal', 'boolean', 'date', 'timestamp']
const typeLabels: Record<string, string> = { string: '文本', integer: '整数', decimal: '小数', boolean: '布尔', date: '日期', timestamp: '时间戳' }

function registrationUrl(root: string, id?: string) {
  return root + '/result-tables' + (id ? '/' + encodeURIComponent(id) : '')
}
function relationLabel(relation: Relation) {
  return relation.schema === 'api' ? 'API · ' + relation.table : relation.schema + '.' + relation.table
}

function parseAPIFields(text: string): Column[] | undefined {
  try {
    const input: unknown = JSON.parse(text)
    if (!Array.isArray(input) || input.length < 1 || input.length > 128) return undefined
    const columns: Column[] = []
    for (const item of input) {
      // Nullability is accepted for compatibility but never restricts a read:
      // registered fields are never required.
      const { columnName, type, nullable } = objectValue(item)
      if (typeof columnName !== 'string' || !columnName.trim() || columns.some(column => column.columnName === columnName) ||
        typeof type !== 'string' || !apiTypes.includes(type) || (nullable !== undefined && typeof nullable !== 'boolean')) return undefined
      columns.push({ columnName, type })
    }
    return columns
  } catch {
    return undefined
  }
}

export function ResultTables(props: Props) {
  if (props.tableId === 'new') return <RegisterTable {...props} />
  if (props.tableId) return <ResultDetail {...props} tableId={props.tableId} />
  return <ResultList {...props} />
}

function ResultList({ base, root, link, navigate }: Props) {
  const result = useLoad(signal => collect<Registration>('/catalog' + collection, signal), '/catalog' + collection)
  const [filter, setFilter] = useState('')
  const matches = result.data?.filter(row => [row.name, row.table, row.sourceName, row.schema].some(value => value?.toLowerCase().includes(filter.trim().toLowerCase())))
  return <>
    <PageHead title="结果表" help="从已保存的连接登记结果表，并为分析单元和调用方配置访问范围。"
      actions={<Button primary onClick={() => navigate(registrationUrl(root, 'new'))}><Plus size={16} />登记结果表</Button>} />
    <Card title="已登记结果表" actions={<SearchInput label="筛选结果表" placeholder="按表名、连接或模式筛选" value={filter} onChange={e => setFilter(e.target.value)} />}>
      {result.loading && <Loading />}
      <ErrorNotice error={result.error} retry={result.reload} />
      {matches?.length ? <TableScroll label="结果表列表"><table className="management-list-table">
        <thead><tr><th scope="col">结果表</th><th scope="col">连接</th><th scope="col">行范围</th><th scope="col" className="numeric">字段数</th><th scope="col">连接状态</th></tr></thead>
        <tbody>{matches.map(row => <tr key={(row.scope ?? base) + '/' + row.tableId}>
          <th scope="row" className="management-description">{link(registrationUrl(row.scope ? recordPath(row.scope) : root, row.tableId), row.name || row.table)}<code className="subline">{relationLabel(row)}</code></th>
          <td data-label="连接">{row.sourceName}</td><td data-label="行范围" className="management-description">{row.organizationFieldId ? (row.organizationIds ?? []).join('、') : '整表范围'}</td>
          <td data-label="字段数" className="numeric">{row.fields?.length ?? 0}</td><td data-label="连接状态"><Status status={row.status} /></td>
        </tr>)}</tbody>
      </table></TableScroll> : result.data && <Empty>{filter ? '没有匹配的结果表。' : '还没有登记结果表。'}</Empty>}
    </Card>
  </>
}

function RegisterTable({ base, root, csrf, sourceId: preferredSource, link, navigate }: Props) {
  const path = base + collection
  const sources = useLoad(signal => collect<Source>(base + '/sources', signal), base + '/result-table-sources')
  const eligible = sources.data?.filter(item => item.capabilities?.includes('source.registerResults')) ?? []
  const [sourceId, setSourceId] = useState(preferredSource || '')
  const selectedSource = eligible.find(item => item.sourceId === sourceId)
  const api = selectedSource?.connectorType === 'api'
  const [search, setSearch] = useState('')
  const [query, setQuery] = useState('')
  const catalogPath = path + '/catalog?' + new URLSearchParams({ sourceId, name: query })
  const catalog = useLoad(signal => selectedSource && !api ? collect<Relation>(catalogPath, signal) : Promise.resolve([]), catalogPath + '/' + selectedSource?.connectorType)
  const [targetKey, setTargetKey] = useState('')
  const [target, setTarget] = useState<Relation>()
  const detailsPath = catalogPath + '&' + new URLSearchParams({ schema: target?.schema || '', table: target?.table || '' })
  const details = useLoad(signal => target ? admin<Description>(detailsPath, { signal }) : Promise.resolve(undefined), detailsPath)
  const [endpoint, setEndpoint] = useState<PagingDraft & {path:string;recordsPath:string}>({ path: '', recordsPath: '', nextCursorPath: '', cursorParameter: '' })
  const [apiFields, setAPIFields] = useState(exampleAPIFields)
  const [apiSort, setAPISort] = useState('id')
  const apiColumns = api ? parseAPIFields(apiFields) : undefined
  const apiSortKey = apiSort.split(',').map(key => key.trim()).filter(Boolean)
  const detail = api ? apiColumns && { columns: apiColumns, sortKeyColumnNames: apiSortKey } : details.data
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
  const paging = inspectAPIRequest(selectedSource?.baseUrl ?? '', {...endpoint, resultPath:endpoint.path, testPath:''})
  const apiValid = !!apiColumns && apiSortKey.length > 0 && new Set(apiSortKey).size === apiSortKey.length &&
    apiSortKey.every(key => apiColumns.some(column => column.columnName === key)) &&
    !Object.keys(paging.issues).some(key=>key!=='baseUrl')
  const canSave = !!selectedSource && (api ? apiValid : !!target) && !!detail && !!name.trim() && allowedColumns.size > 0 &&
    (range === 'isolated' || (orgs.length > 0 && detail.columns.some(column => column.columnName === organizationColumn && column.type === 'string')))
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
    if (!canSave || !detail || pending) return
    setPending(true); setError(undefined)
    try {
      const entry = await admin<Registration>(path, { method: 'POST', csrf, body: {
        ...(api ? { api: { ...endpoint, columns: apiColumns, sortKeyColumnNames: apiSortKey } } : target),
        sourceId, name: name.trim(), fields: detail.columns.filter(column => allowedColumns.has(column.columnName)).map(column => ({
          columnName: column.columnName, alias: aliases[column.columnName]?.trim() || '',
        })), isolated: range === 'isolated', organizationColumn: range === 'organization' ? organizationColumn : undefined,
        organizationIds: range === 'organization' ? orgs : [],
      } })
      navigate(registrationUrl(root, entry.tableId), { replace: true })
    } catch (failure) { setError(failure) } finally { setPending(false) }
  }
  return <>
    <PageHead title="登记结果表" breadcrumb={link(registrationUrl(root), '结果表')} />
    <div className="card-stack">
      <Card title="选择结果来源">
        <div className="fields">
          <Select label="已保存的连接" value={sourceId} disabled={pending} onChange={e => {
            setSourceId(e.target.value); choose(undefined); setSearch(''); setQuery('')
            const source=eligible.find(item=>item.sourceId===e.target.value)
            const options=source?.options
            setEndpoint({ path: options?.resultPath ?? '', recordsPath: source?.recordsPath ?? '', nextCursorPath: options?.nextCursorPath ?? '', cursorParameter: options?.cursorParameter ?? '',pagination:options?.pagination }); setAPIFields(exampleAPIFields); setAPISort('id')
          }}>
            <option value="">选择数据源连接</option>
            {eligible.map(item => <option key={item.sourceId} value={item.sourceId}>{item.name} · {item.database || 'HTTP API'}</option>)}
          </Select>
          {sources.loading && <Loading />}
          <ErrorNotice error={sources.error ?? (!api ? catalog.error ?? details.error : undefined)} />
          {sources.data && !eligible.length && <Empty action={link(root + '/sources/new', '新增连接')}>没有可登记结果的连接。</Empty>}
          {selectedSource && !api && <form className="control-row management-toolbar" onSubmit={e => { e.preventDefault(); setQuery(search.trim()) }}>
            <SearchInput label="查找表" placeholder="按表名查找" value={search} onChange={e => setSearch(e.target.value)} />
            <Button type="submit" disabled={pending}>搜索数据库表</Button>
          </form>}
          {!api && catalog.loading && selectedSource && <Loading label="正在读取表目录" />}
          {!api && !!selectedSource && !!catalog.data?.length && <Select label="数据库表" value={targetKey} disabled={pending}
            onChange={e => choose(catalog.data?.find(relation => JSON.stringify(relation) === e.target.value))}>
            <option value="">选择结果表</option>
            {target && !catalog.data.some(relation => JSON.stringify(relation) === targetKey) && <option value={targetKey}>{relationLabel(target)}</option>}
            {catalog.data.map(relation => <option key={JSON.stringify(relation)} value={JSON.stringify(relation)}>{relationLabel(relation)}</option>)}
          </Select>}
          {!api && catalog.data?.length === 0 && selectedSource && !catalog.error && <Empty>此连接的表目录没有匹配记录。</Empty>}
          {!api && target && details.loading && <Loading label="正在检查字段和排序键" />}
          {api && <>
            <div className="field-grid management-pair">
              <TextInput label="结果接口路径" value={endpoint.path} placeholder="/events" hint="相对于 Base URL，留空读取 Base URL。" readOnly={pending}
                onChange={event => setEndpoint({ ...endpoint, path: event.target.value })} />
              <TextInput label="记录路径" value={endpoint.recordsPath} placeholder={selectedSource?.recordsPath || '$'} readOnly={pending}
                onChange={event => setEndpoint({ ...endpoint, recordsPath: event.target.value })} />
            </div>
            <PagingFields fields={endpoint} change={patch=>setEndpoint({...endpoint,...patch})} readOnly={pending} issues={paging.issues}/>
            {(paging.issues.recordsPath||paging.issues.resultPath)&&<p role="alert">{paging.issues.recordsPath||paging.issues.resultPath}</p>}
            <TextArea label="接口字段定义" rows={5} value={apiFields} readOnly={pending} aria-invalid={!apiColumns} className="monospace"
              hint={'JSON 数组。每项包含 columnName 和 type，nullable 可省略；字段值允许为空。支持 ' + apiTypes.join('、') + '。'}
              onChange={event => { setAPIFields(event.target.value); setSelected(undefined) }} />
            <TextInput label="稳定排序键" value={apiSort} hint="填写能唯一标识记录的字段名，多个字段用逗号分隔。" readOnly={pending}
              onChange={event => setAPISort(event.target.value)} />
          </>}
          <aside aria-label="结果表要求">
            <Guidance className="management-field-guidance">
              <dl className="management-metadata">
                <div><dt>支持的数据源</dt><dd>MySQL、StarRocks、PostgreSQL、Oracle 和 HTTP API</dd></div>
                <div><dt>排序键</dt><dd>{detail?.sortKeyColumnNames.join('、') || '主键或唯一键'}</dd></div>
                <div><dt>分析单元查数</dt><dd>登记后，为预览人员授予字段和行范围。</dd></div>
              </dl>
            </Guidance>
          </aside>
        </div>
      </Card>
      {detail && <Card title="配置行范围和字段">
        <form className="fields" aria-busy={pending} onSubmit={e => { e.preventDefault(); void save() }}>
          <div className="field-grid management-pair">
            <TextInput label="结果表名称" value={name} readOnly={pending} onChange={e => setName(e.target.value)} required />
            <Select label="行范围" value={range} disabled={pending} onChange={e => setRange(e.target.value)}>
              <option value="organization">按组织范围授权</option><option value="isolated">整表范围</option>
            </Select>
          </div>
          {range === 'organization' && <div className="field-grid management-pair">
            <Select label="组织字段" value={organizationColumn} disabled={pending} onChange={e => setOrgColumn(e.target.value)}>
              <option value="">请选择文本字段</option>
              {detail.columns.filter(column => column.type === 'string').map(column => <option key={column.columnName}>{column.columnName}</option>)}
            </Select>
            <TextInput label="可授权组织" hint="多个组织标识用逗号分隔" value={organizations} readOnly={pending} onChange={e => setOrganizations(e.target.value)} />
          </div>}
          {range === 'isolated' && <Guidance tone="warning"><p role="status">获授权主体可读取整张表。请确认已获准开放整表范围。</p></Guidance>}
          <TableScroll label="登记字段选择"><table>
            <thead><tr><th scope="col">登记</th><th scope="col">来源字段</th><th scope="col">类型</th><th scope="col">字段别名</th></tr></thead>
            <tbody>{detail.columns.map(column => {
              const key = column.columnName
              const required = requiredColumns.includes(key)
              return <tr key={key}>
                <td><input aria-label={'登记字段 ' + key} type="checkbox" checked={allowedColumns.has(key)} disabled={required || pending}
                  onChange={e => setSelected(e.target.checked ? [...allowedColumns, key] : [...allowedColumns].filter(name => name !== key))} /></td>
                <th scope="row" className="management-description"><code>{key}</code>{detail.sortKeyColumnNames.includes(key) && <small className="subline">排序键</small>}</th>
                <td>{column.type}</td><td><input aria-label={'字段别名 ' + key} placeholder="自动生成" value={aliases[key] || ''} readOnly={pending}
                  onChange={e => setAliases({ ...aliases, [key]: e.target.value })} /></td>
              </tr>
            })}</tbody>
          </table></TableScroll>
          <ErrorNotice error={error} />
          <div className="actions management-form-actions"><Button disabled={pending} onClick={() => navigate(registrationUrl(root))}>取消</Button>
            <Button primary type="submit" busy={pending} disabled={!canSave}>{pending ? '正在登记…' : '登记结果表'}</Button></div>
        </form>
      </Card>}
    </div>
  </>
}

function ResultDetail({ base, root, csrf, userId, canGrant, tableId, link, navigate }: Props & { tableId: string }) {
  const path = base + collection + '/' + encodeURIComponent(tableId)
  const result = useLoad(signal => admin<Registration>(path, { signal }), path)
  const entry = result.data
  return <>
    <PageHead title={entry?.name || '结果表详情'} description={entry ? relationLabel(entry) : undefined}
      breadcrumb={link(registrationUrl(root), '结果表')} actions={entry && <ConfirmAction title="移除结果表登记"
        description="移除登记会收回关联授权。有分析单元仍引用此结果表时，平台会拦截。"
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
          ['行范围', entry.organizationFieldId ? (entry.organizationIds ?? []).join('、') : '整表范围'],
          ['登记时间', formatTime(entry.registeredAt)],
        ]} />
      </Card>
      <Card title="分析单元使用" className="secondary-span">
        <div className="fields">
          <Guidance>授权后，可在分析单元的「规则配置」中选用此结果表。</Guidance>
          <div className="actions management-link-actions">
            {link(root + '/scenes/new', '新建分析单元')}
            {link(registrationUrl(root, 'new') + '?' + new URLSearchParams({ sourceId: entry.sourceId }), '登记此连接的其他结果表')}
          </div>
        </div>
      </Card>
      <RegistrationFields path={path} csrf={csrf} entry={entry} onSaved={result.reload} />
      {canGrant && <RegistrationGrants base={base} path={path} csrf={csrf} userId={userId} entry={entry} />}
    </div>}
  </>
}

/**
 * RegistrationFields lists the registered fields with their original name,
 * alias, type and the sample values discovery recorded. Registered fields are
 * never required, so nullability is not shown or enforced. For an interface
 * result the administrator can correct an inferred type: changed types are
 * saved together, after the platform has read the whole interface result under
 * them, and the confirmation warns that published rules using a changed field
 * must be republished. Database tables show their types read-only.
 */
function RegistrationFields({ path, csrf, entry, onSaved }: { path: string; csrf: string; entry: Registration; onSaved: () => void }) {
  const editable = !!entry.api
  const fields = entry.fields ?? []
  const [types, setTypes] = useState<Record<string, string>>({})
  const [saved, setSaved] = useState<FieldUpdate>()
  const [plan, setPlan] = useState<ReinferPlan>()
  const [planning, setPlanning] = useState(false)
  const [planError, setPlanError] = useState<unknown>()
  const [reinferred, setReinferred] = useState<ReinferResult>()
  const changes = fields.filter(field => types[field.fieldId] && types[field.fieldId] !== field.type)
    .map(field => ({ fieldId: field.fieldId, type: types[field.fieldId] }))
  async function save() {
    const result = await admin<FieldUpdate>(path, { method: 'PATCH', csrf, body: { metadataRevision: entry.metadataRevision, fields: changes } })
    setTypes({})
    setSaved(result)
    setReinferred(undefined)
    onSaved()
  }
  // Ask the platform to rerun automatic inference on the live interface. This
  // only reads: the proposal is shown for review and nothing is saved yet.
  async function reinfer() {
    setPlanning(true)
    setPlanError(undefined)
    setSaved(undefined)
    setReinferred(undefined)
    try {
      setPlan(await admin<ReinferPlan>(path + '/reinfer', { method: 'POST', csrf, body: { metadataRevision: entry.metadataRevision } }))
    } catch (error) {
      setPlanError(error)
    } finally {
      setPlanning(false)
    }
  }
  return <Card title="字段" className="full-span" help={editable ? '类型由接口响应自动推断，推断不准时可在此修正。' : '字段类型由数据库定义。'}
    actions={editable && <>
      <Button className="compact-button" busy={planning} disabled={planning} onClick={() => void reinfer()}
        tooltip="按当前接口响应重新推断字段类型、嵌套字段和样本取值，确认后才会保存">{planning ? '正在推断…' : '重新推断'}</Button>
      <ConfirmAction title="保存字段类型" disabled={!changes.length}
      description={'平台会按新类型读取一次完整的接口结果，全部记录都能读取才会保存。使用这些字段的已发布规则需要重新发布，否则相关数据集会被跳过。'}
      confirmLabel="确认保存" pendingLabel="正在校验接口数据…" action={save}>保存类型{changes.length ? `（${changes.length}）` : ''}</ConfirmAction>
    </>}>
    {saved && <Success>字段类型已更新。{saved.affectedSceneCodes?.length
      ? '引用此结果表的分析单元：' + saved.affectedSceneCodes.join('、') + '，请检查并重新发布其规则。' : ''}</Success>}
    <ErrorNotice error={planError} retry={() => void reinfer()} />
    {reinferred && <Success>已按重新推断更新 {reinferred.appliedChanges.length} 项字段。
      {reinferred.revertedChanges?.length ? '以下字段与完整接口数据不符，已保留原类型或改为文本：' +
        reinferred.revertedChanges.map(item => item.columnName + '（' + item.reason + '）').join('；') + '。' : ''}
      {reinferred.affectedSceneCodes?.length ? '引用此结果表的分析单元：' + reinferred.affectedSceneCodes.join('、') + '，请检查并重新发布其规则。' : ''}</Success>}
    {plan && <ReinferProposal path={path} csrf={csrf} plan={plan} onClose={() => setPlan(undefined)} onApplied={result => {
      setPlan(undefined)
      setTypes({})
      setReinferred(result)
      onSaved()
    }} />}
    <TableScroll label="登记字段"><table className="management-list-table registration-fields">
      <thead><tr><th scope="col">原名</th><th scope="col">别名</th><th scope="col">类型</th><th scope="col">样本取值</th></tr></thead>
      <tbody>{fields.map(field => {
        const role = field.fieldId === entry.organizationFieldId ? '组织字段' : entry.sortKeyFieldIds?.includes(field.fieldId) ? '排序键' : ''
        const value = types[field.fieldId] ?? field.type
        return <tr key={field.fieldId}>
          <th scope="row"><code>{field.columnName}</code>{role && <small className="subline">{role}</small>}</th>
          <td data-label="别名">{field.alias}</td>
          <td data-label="类型">{editable && field.fieldId !== entry.organizationFieldId
            ? <select aria-label={(field.columnName ?? '') + '的类型'} value={value} data-changed={value !== field.type || undefined}
                onChange={event => setTypes(current => ({ ...current, [field.fieldId]: event.target.value }))}>
                {apiTypes.map(type => <option key={type} value={type}>{typeLabels[type]}</option>)}
              </select>
            : typeLabels[field.type] ?? field.type}</td>
          <td data-label="样本取值" className="management-description">{entry.sampleValues?.[field.fieldId]?.join('、') ?? '—'}</td>
        </tr>
      })}</tbody>
    </table></TableScroll>
  </Card>
}

/**
 * ReinferProposal shows what a fresh automatic inference would change: type
 * corrections on registered fields, non-null fields the interface may omit,
 * and interface columns (such as flattened
 * nested fields) the registration lacks. Every change is selected by default
 * and can be left out. Applying reads the whole interface result once; a type
 * the full data refuses is withdrawn by the platform and reported. Field IDs
 * and aliases never change, so bound analysis units keep their fields.
 */
function ReinferProposal({ path, csrf, plan, onClose, onApplied }: {
  path: string; csrf: string; plan: ReinferPlan; onClose: () => void; onApplied: (result: ReinferResult) => void
}) {
  const [excluded, setExcluded] = useState<Set<string>>(new Set())
  const selected = plan.changes.filter(change => !excluded.has(change.columnName)).map(change => change.columnName)
  function toggle(column: string) {
    setExcluded(current => {
      const next = new Set(current)
      if (!next.delete(column)) next.add(column)
      return next
    })
  }
  async function apply() {
    onApplied(await admin<ReinferResult>(path + '/reinfer', { method: 'POST', csrf,
      body: { metadataRevision: plan.metadataRevision, apply: true, columns: selected } }))
  }
  return <section className="reinfer-proposal" aria-label="重新推断结果">
    <div className="inline-heading">
      <h3>重新推断结果</h3>
      <div className="actions" data-control-size="small">
        <Button className="compact-button" onClick={onClose}>不应用</Button>
        <ConfirmAction title="应用重新推断" disabled={!plan.changes.length && !plan.missingColumns?.length && !plan.notes?.length}
          description={'平台会按新类型读取一次完整的接口结果，与完整数据不符的类型会自动保留原值。文本字段的样本取值同时刷新。字段标识和别名不变；使用类型变更字段的已发布规则需要重新发布。'}
          confirmLabel="确认应用" pendingLabel="正在校验接口数据…" action={apply}>
          {selected.length ? `应用所选（${selected.length}）` : '仅刷新样本取值'}</ConfirmAction>
      </div>
    </div>
    {plan.changes.length ? <TableScroll label="推断变更"><table className="management-list-table">
      <thead><tr><th scope="col">应用</th><th scope="col">原名</th><th scope="col">变更</th><th scope="col">别名</th></tr></thead>
      <tbody>{plan.changes.map(change => <tr key={change.columnName}>
        <td data-label="应用"><input type="checkbox" aria-label={'应用 ' + change.columnName} checked={!excluded.has(change.columnName)}
          onChange={() => toggle(change.columnName)} /></td>
        <th scope="row"><code>{change.columnName}</code></th>
        <td data-label="变更">{change.kind === 'added' ? '新增字段 · ' + (typeLabels[change.to] ?? change.to)
          : change.kind === 'nullable' ? '非空 → 可空'
          : (typeLabels[change.from ?? ''] ?? change.from) + ' → ' + (typeLabels[change.to] ?? change.to) + (change.nullable ? ' · 可空' : '')}</td>
        <td data-label="别名">{change.alias}</td>
      </tr>)}</tbody>
    </table></TableScroll> : <Empty>字段类型与可空性和当前推断一致，没有新增字段。</Empty>}
    {!!plan.missingColumns?.length && <Guidance tone="warning">接口当前未返回以下已登记字段，登记保持不变：{plan.missingColumns.join('、')}。</Guidance>}
    {!!plan.skippedColumns?.length && <Guidance>{plan.skippedColumns.map(item => item.columnName + '：' + item.reason).join('；')}。</Guidance>}
    {!!plan.notes?.length && <ul className="rule-flow-notes">{plan.notes.map((note, i) => <li key={i}>{note}</li>)}</ul>}
  </section>
}

function RegistrationGrants({ base, path, csrf, userId, entry }: { base: string; path: string; csrf: string; userId: string; entry: Registration }) {
  const grants = useLoad(signal => collect<Grant>(path + '/grants', signal), path + '/grants')
  const members = useLoad(signal => collect<Member>('/users', signal), '/users')
  const callers = useLoad(signal => collect<{ callerId: string; name: string; status: string }>(base + '/callers', signal), base + '/callers')
  const [kind, setKind] = useState<'member' | 'caller'>('member')
  const [subject, setSubject] = useState(userId)
  const [organizations, setOrganizations] = useState(entry.organizationIds ?? [])
  const [usable, setUsable] = useState(entry.fields?.map(field => field.fieldId) ?? [])
  const [readable, setReadable] = useState(entry.fields?.map(field => field.fieldId) ?? [])
  const [pending, setPending] = useState(false)
  const [error, setError] = useState<unknown>()
  const [feedback, setFeedback] = useState('')
  useEffect(() => {
    if (!grants.data) return
    const existing = grants.data.find(item => item.subjectType === kind && item.subjectId === subject)
    setOrganizations(existing?.organizationIds ?? entry.organizationIds ?? [])
    setUsable(existing?.usableFieldIds ?? entry.fields?.map(field => field.fieldId) ?? [])
    setReadable(existing?.readableFieldIds ?? entry.fields?.map(field => field.fieldId) ?? [])
  }, [grants.data, kind, subject, entry])
  function choose(id: string) {
    setSubject(id); setError(undefined)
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
  return <Card title="数据授权" className="full-span">
    {feedback && <Success>{feedback}</Success>}
    <ErrorNotice error={error ?? grants.error ?? members.error ?? callers.error} />
    {grants.data?.some(item => item.subjectType === kind) ? <TableScroll label="现有授权"><table className="management-list-table resource-list-table">
      <thead><tr><th scope="col">主体</th><th scope="col">组织范围</th><th scope="col" className="numeric">可计算字段</th><th scope="col" className="numeric">可返回字段</th><th scope="col">操作</th></tr></thead>
      <tbody>{grants.data.filter(grant => grant.subjectType === kind).map(grant => <tr key={grant.subjectType + '/' + grant.subjectId}>
        <th scope="row" className="management-description">{grant.subjectId}</th><td data-label="组织范围" className="management-description">{(grant.organizationIds ?? []).join('、') || '整表范围'}</td>
        <td data-label="可计算字段" className="numeric">{grant.usableFieldIds.length}</td><td data-label="可返回字段" className="numeric">{grant.readableFieldIds.length}</td>
        <td className="row-actions"><div className="actions management-table-actions">
          <Button className="compact-button" onClick={() => choose(grant.subjectId)}>编辑授权</Button>
          <ConfirmAction compact title="撤回结果表授权" description={'将收回 ' + grant.subjectId + ' 对此表的访问授权。'}
            confirmLabel="确认撤回" pendingLabel="正在撤回…" danger action={async () => {
              await admin(grantPath(grant.subjectType, grant.subjectId), { method: 'DELETE', csrf })
              grants.reload()
              setFeedback('结果表授权已撤回。')
            }}>撤回</ConfirmAction>
        </div></td>
      </tr>)}</tbody>
    </table></TableScroll> : grants.data && <Empty>此结果表尚未授权。</Empty>}
    <form className="fields spaced" aria-busy={pending} onSubmit={e => { e.preventDefault(); void save() }}>
      <Select label="授权主体" value={kind} disabled={pending} onChange={e => {
        const next = e.target.value as 'member' | 'caller'
        setKind(next)
        choose(next === 'member' ? userId : '')
      }}>
        <option value="member">用户</option><option value="caller">服务账号</option>
      </Select>
      <Select label={kind === 'member' ? '用户' : '服务账号'} value={subject} disabled={pending} onChange={e => choose(e.target.value)}>
        <option value="">请选择</option>
        {kind === 'member'
          ? members.data?.filter(item => item.status === 'active').map(item => <option key={item.userId}>{item.userId}</option>)
          : callers.data?.filter(item => item.status === 'active').map(item => <option key={item.callerId} value={item.callerId}>{item.name}</option>)}
      </Select>
      {!!(entry.organizationIds ?? []).length && <fieldset className="management-options"><legend>获准组织</legend><div className="choice-grid">
        {entry.organizationIds.map(org => <label className="check" key={org}>
          <input type="checkbox" checked={organizations.includes(org)} onChange={e => setOrganizations(e.target.checked ? [...organizations, org] : organizations.filter(value => value !== org))} />{org}
        </label>)}
      </div></fieldset>}
      <div className="field-grid management-pair">
        <FieldChoices title="可用于计算" table={entry} ids={usable} change={setUsable} />
        <FieldChoices title="可返回结果" table={entry} ids={readable} change={setReadable} />
      </div>
      <div className="actions management-form-actions"><Button primary type="submit" busy={pending} disabled={!canSave}>
        {!pending && <Database size={16} aria-hidden="true" />}{pending ? '正在保存…' : '保存授权'}</Button></div>
    </form>
  </Card>
}
