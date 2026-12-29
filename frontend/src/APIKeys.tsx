import { Activity, AlarmClock, Ban, Gauge, Check, Copy, Eye, KeyRound, Pencil, Plug, Plus, RefreshCw, RotateCcw } from 'lucide-react'
import { useId, useMemo, useRef, useState, type ReactNode } from 'react'
import { admin, collect, formatTime, withBase, type Collection } from './api'
import { ActionLabel, DialogHeading, Badge, Button, Card, ConfirmAction, Empty, ErrorNotice, Guidance, InfoPairs, Loading, PageHead, SearchInput, Select, Status, Success, TableScroll, TextInput, useLoad } from './ui'

import { outputTypeNames } from './outputTypes'
import { loadAllSubjects, splitSubject, subjectKinds, subjectName, subjectText, type Subject } from './subjects'
import { ManagementMetrics } from './ManagementMetrics'
import { ComparisonChart } from './Visualization'

/** 可供授权的发行版，从新到旧。 */
type TopicRelease = { version: number; topicVersion: number; current: boolean; publishedAt: string; outputTypes: string[] }
type Item = Subject<TopicRelease>
/** 一个对象的授权选择，key 为对象标识，主题即编码，单元与数据集带前缀。versions 为 undefined 表示旧授权跟随当前发行版，保存时保持不变。 */
type Grant = { key: string; scope: string; name: string; versions?: number[] }

function formatServiceOutputs(services: Record<string, object>) {
  const labels = Object.keys(services).map(value => value === 'conclusions' ? '结论'
    : value === 'rules' ? '规则（已下线）' : value === 'data' ? '数据（已下线）' : value)
  return labels.length ? labels.join('、') : '结论'
}

type APIKey = {
  keyId: string
  name: string
  username?: string
  password?: string
  prefix?: string
  tokenEndpoint?: string
  topics: Record<string, string>
  createdAt: string
  bindings?: Record<string, { callerId?: string; services: Record<string, { versions?: number[] }> }>
  revokedAt?: string
  /** 对外 MCP 使用这份授权。 */
  mcpShared?: boolean
}

type IssuedCredential = {
  keyId: string
  name: string
  username: string
  password: string
  tokenEndpoint: string
  reset?: boolean
}

/** 调用失败时所处阶段的中文名称，与服务端 stage* 常量对应。 */
const callStages: Record<string, string> = {
  prepare: '校验请求', load: '读取与加工数据', compose: '撰写与核对结论', deliver: '复核权限与保存结果',
}

type KeyCall = {
  requestId: string
  keyId: string
  topicCode: string
  operation: string
  method: string
  serviceVersion?: number
  topicVersion?: number
  status: number
  errorCode?: string
  errorStage?: string
  errorMessage?: string
  errorDetail?: string
  /** 调用成功但改用了备用结论时的说明与原因。 */
  degraded?: string
  /** 通过 MCP 调用时的 Haier 账号。 */
  callerAccount?: string
  durationMs: number
  calledAt: string
}

/** 凭据在一个对象上授权的发行版；旧授权没有版本列表。 */
function grantedVersions(key: APIKey, code: string) {
  return key.bindings?.[code]?.services.conclusions?.versions
}

/** 提交给接口的授权，类别与编码分开传递。旧授权未改动时不带版本，由服务端保留。 */
function grantBody(grants: Grant[]) {
  return grants.map(grant => ({ ...splitSubject(grant.key), scope: grant.scope, outputTypes: ['conclusions'], ...(grant.versions ? { versions: grant.versions } : {}) }))
}

/**
 * 按类型与对象分组勾选发行版，可为同一对象授权多个。同一凭据中同类对象的编码须唯一，因此不同空间的同名编码只能选一个。
 * 原授权中已不可选的发行版仍然列出，避免保存时被悄悄移除。
 */
function ReleasePicker({ subjects, grants, disabled, onChange }: { subjects: Item[]; grants: Grant[]; disabled: boolean; onChange: (grants: Grant[]) => void }) {
  const listed: Array<Pick<Item, 'kind' | 'key' | 'code' | 'name' | 'scope' | 'releases'>> = [...subjects,
    ...grants.filter(grant => !subjects.some(item => item.key === grant.key && item.scope === grant.scope)).map(grant => ({ ...grant, ...splitSubject(grant.key), releases: [] }))]
  return <fieldset className="management-options"><legend>授权发行版</legend><div className="release-groups">
    {subjectKinds.map(({ id, name }) => ({ id, name, items: listed.filter(item => item.kind === id) })).filter(group => group.items.length > 0).map(group =>
      <section className="release-kind" key={group.id} aria-label={group.name}><h3>{group.name}</h3>{group.items.map(topic => {
      const scope = topic.scope
      const grant = grants.find(item => item.key === topic.key && item.scope === scope)
      const taken = !grant && grants.some(item => item.key === topic.key)
      const releases = topic.releases
      const missing = (grant?.versions ?? []).filter(version => !releases.some(release => release.version === version))
      const toggle = (version: number, checked: boolean) => {
        const versions = [...(grant?.versions ?? []).filter(item => item !== version), ...(checked ? [version] : [])].sort((a, b) => a - b)
        const others = grants.filter(item => item !== grant)
        onChange(versions.length ? [...others, { key: topic.key, scope, name: topic.name, versions }] : others)
      }
      return <div role="group" aria-label={topic.name} key={scope + '/' + topic.code}>
        <p><strong>{topic.name}</strong>{topic.name !== topic.code && <> <code>{topic.code}</code></>}</p>
        <div className="choice-grid">
          {grant && !grant.versions && <label className="check"><input type="checkbox" checked disabled={disabled} onChange={() => onChange(grants.filter(item => item !== grant))} />
            <span>随当前发行版<small className="subline">原有授权，勾选具体发行版后改为固定版本</small></span></label>}
          {releases.map(release => <label className="check" key={release.version}>
            <input type="checkbox" checked={!!grant?.versions?.includes(release.version)} disabled={disabled || taken} onChange={event => toggle(release.version, event.target.checked)} />
            <span>R{release.version}{release.current && <> <Badge tone="success">生效中</Badge></>}
              <small className="subline">{group.name} v{release.topicVersion} · {outputTypeNames(release.outputTypes)}</small><small className="subline">{formatTime(release.publishedAt)}</small></span></label>)}
          {missing.map(version => <label className="check" key={version}><input type="checkbox" checked disabled={disabled} onChange={() => toggle(version, false)} />
            <span>R{version}<small className="subline">当前不可用</small></span></label>)}
        </div>
      </div>
    })}</section>)}
  </div></fieldset>
}

/** 调用记录中的对象：编码在上，类别与版本在下。 */
function SubjectCell({ subject, version }: { subject?: string; version?: number }) {
  if (!subject) return <>—</>
  const { kind, code } = splitSubject(subject)
  return <><code>{code}</code><small className="subline">{subjectName(kind)}{version ? ` v${version}` : ''}</small></>
}

function callStatusTone(status: number) {
  if (status >= 500) return 'danger'
  if (status >= 400) return 'warning'
  if (status >= 200 && status < 300) return 'success'
  return 'neutral'
}

type MCPKind = 'dataset' | 'unit' | 'topic'
type MCPAccess = { endpoint: string; shared: boolean; iamConfigured: boolean; objects: Array<{ kind: MCPKind; code: string; name: string }>; tools: Array<{ name: string; title: string }> }

/** 写进 MCP 客户端的配置。Haier token 由调用人自行填写，平台不保存也不显示。 */
function mcpConfig(endpoint: string) {
  return JSON.stringify({ mcpServers: { 'rule-hub': { type: 'http', url: new URL(withBase(endpoint), window.location.origin).href, headers: { Authorization: 'Bearer <Haier token>' } } } }, null, 2)
}

const mcpKinds: Array<[MCPKind, string]> = [['dataset', '数据集'], ['unit', '分析单元'], ['topic', '分析主题']]

/** 逐个对象查看使用说明书。每个数据集、单元与主题的参数和用法不同，各有一份。 */
function MCPManuals({ path, objects, copied, copy }: { path: string; objects: MCPAccess['objects']; copied: boolean; copy: (value: string) => void }) {
  const [selected, setSelected] = useState(objects[0].kind + '/' + objects[0].code)
  const url = path + '/' + selected.split('/').map(encodeURIComponent).join('/')
  const loaded = useLoad(signal => admin<{ manual: string }>(url, { signal }), url)
  return <>
    <div className="control-row mcp-manual-bar">
      <Select label="对象" value={selected} onChange={event => setSelected(event.target.value)}>
        {mcpKinds.map(([kind, label]) => {
          const items = objects.filter(object => object.kind === kind)
          return items.length > 0 && <optgroup label={label} key={kind}>{items.map(object =>
            <option value={kind + '/' + object.code} key={object.code}>{object.name}</option>)}</optgroup>
        })}
      </Select>
      <Button disabled={!loaded.data} onClick={() => loaded.data && copy(loaded.data.manual)}>
        {copied ? <Check size={16} aria-hidden="true" /> : <Copy size={16} aria-hidden="true" />}{copied ? '已复制' : '复制说明书'}</Button>
    </div>
    {loaded.error ? <ErrorNotice error={loaded.error} retry={loaded.reload} />
      : loaded.data ? <pre className="hub-code mcp-manual" tabIndex={0} aria-label="对象使用说明书">{loaded.data.manual}</pre>
        : <Loading label="正在读取说明书" />}
  </>
}

/** MCP 接入信息：是否为共用授权、客户端配置、可用工具，以及各对象自己的使用说明书。 */
function MCPAccessPanel({ keyId, name, csrf, onChange }: { keyId: string; name: string; csrf: string; onChange: () => void }) {
  const path = '/api-keys/' + encodeURIComponent(keyId) + '/mcp'
  const access = useLoad(signal => admin<MCPAccess>(path, { signal }), path)
  const [copied, setCopied] = useState<'config' | 'manual' | ''>('')
  const [error, setError] = useState<unknown>()
  if (access.error) return <ErrorNotice error={access.error} retry={access.reload} />
  if (!access.data) return <Loading label="正在生成接入信息" />
  const { endpoint, shared, iamConfigured, objects, tools } = access.data
  const config = mcpConfig(endpoint)
  const share = async (method: 'POST' | 'DELETE') => {
    await admin(path, { method, csrf })
    access.reload()
    onChange()
  }
  const copy = async (field: 'config' | 'manual', value: string) => {
    setError(undefined)
    try {
      await navigator.clipboard.writeText(value)
      setCopied(field)
    } catch {
      setCopied('')
      setError(new Error('无法写入剪贴板，请选中内容手动复制。'))
    }
  }
  return <>
    <Guidance>调用人使用自己的 Haier token 连接。所有 Haier 账号共用一份授权，一次可选择多个对象，并为每个对象分别填写参数。</Guidance>
    {!iamConfigured && <Guidance tone="warning">当前环境没有配置海尔 IAM，MCP 暂时不能调用。请在部署配置中填写 IAM 主机与应用凭据。</Guidance>}
    <section className="mcp-access"><div className="control-row"><h3>共用授权 <Badge tone={shared ? 'success' : 'neutral'}>{shared ? '使用中' : '未使用'}</Badge></h3>
      {shared ? <ConfirmAction compact danger title="停止 MCP 使用这份授权" description={`停止后，所有 Haier 账号都不能再通过 MCP 调用「${name}」授权的对象，直到重新指定。`}
        confirmLabel="确认停止" pendingLabel="正在停止…" action={() => share('DELETE')}>停止使用</ConfirmAction>
        : <ConfirmAction compact title="设为 MCP 共用授权" description={`任何持有有效 Haier token 的员工，都能通过 MCP 读取「${name}」授权的全部对象。已指定其他授权时，会改为使用这一份。`}
          confirmLabel="确认使用" pendingLabel="正在设置…" action={() => share('POST')}>设为 MCP 共用授权</ConfirmAction>}</div>
      <p className="muted">对象范围以这份 API Key 勾选的发行版为准，编辑后立即生效。</p></section>
    <section className="mcp-access"><div className="control-row"><h3>客户端配置</h3><Button className="compact-button" onClick={() => void copy('config', config)}>
      {copied === 'config' ? <Check size={16} aria-hidden="true" /> : <Copy size={16} aria-hidden="true" />}{copied === 'config' ? '已复制' : '复制配置'}</Button></div>
      <pre className="hub-code">{config}</pre>
      <p className="muted">把尖括号部分换成自己的 Haier token。token 过期后需要更新。</p></section>
    <section className="mcp-access"><h3>可用工具</h3>
      <ul>{tools.map(tool => <li key={tool.name}><code>{tool.name}</code> {tool.title}</li>)}</ul></section>
    <section className="mcp-access"><h3>使用说明书</h3>
      <p className="muted">每个对象各有一份，写明自己的参数、调用示例与返回内容。智能体可以通过 MCP 直接读取。</p>
      {objects.length > 0 ? <MCPManuals path={path} objects={objects} copied={copied === 'manual'} copy={value => void copy('manual', value)} />
        : <p className="muted">这份授权没有可用的对象，请检查发行版是否仍对外开放。</p>}</section>
    <span className="sr-only" role="status">{copied ? '内容已复制。' : ''}</span>
    <ErrorNotice error={error} />
  </>
}

type KeyMetric = {
  callerId: string
  keyId: string
  topicCode: string
  scope: string
  calls: number
  successPercent: number
  p95Ms: number
  timeouts: number
  rateLimited: number
}

/** 仅按同一工作空间与对象合计接口的互斥计数。成功率及 P95 保留逐调用方原值。 */
function CallOverview({ items }: { items: KeyMetric[] }) {
  const topics = new Map<string, { id: string; label: string; note: string; calls: number; timeouts: number; rateLimited: number }>()
  for (const row of items) {
    const id = JSON.stringify([row.scope, row.topicCode])
    const topic = topics.get(id) ?? { id, label: row.topicCode ? subjectText(row.topicCode) : '未指定对象', note: row.scope, calls: 0, timeouts: 0, rateLimited: 0 }
    topic.calls += row.calls
    topic.timeouts += row.timeouts
    topic.rateLimited += row.rateLimited
    topics.set(id, topic)
  }
  const rows = [...topics.values()]
  const total = (key: 'calls' | 'timeouts' | 'rateLimited') => rows.reduce((n, item) => n + item[key], 0)
  return <>
    <ManagementMetrics label="近 24 小时调用概况" metrics={[
      {label: '调用量', value: total('calls'), icon: Activity, tint: 'blue'},
      {label: '超时', value: total('timeouts'), icon: AlarmClock, tint: 'orange'},
      {label: '限流', value: total('rateLimited'), icon: Gauge, tint: 'violet'},
    ]}/>
    <div className="call-insights">
    <ComparisonChart title="按对象比较" unit="次" series={[
      {label: '调用量', color: 'blue', rows: rows.map(row => ({...row, value: row.calls}))},
      {label: '超时', color: 'orange', rows: rows.map(row => ({...row, value: row.timeouts}))},
      {label: '限流', color: 'violet', rows: rows.map(row => ({...row, value: row.rateLimited}))},
    ]} />
    <div className="call-breakdown">
    <h3>调用方明细</h3>
    <TableScroll label="近 24 小时调用统计"><table>
      <thead><tr><th scope="col">调用方</th><th scope="col">对象</th><th scope="col" className="numeric">调用量</th>
        <th scope="col" className="numeric">成功率</th><th scope="col" className="numeric">P95 耗时</th>
        <th scope="col" className="numeric">超时</th><th scope="col" className="numeric">限流</th></tr></thead>
      <tbody>{items.map(metric => <tr key={JSON.stringify([metric.scope, metric.callerId, metric.keyId, metric.topicCode])}>
        <th scope="row" className="management-description"><code>{metric.keyId || metric.callerId}</code>
          <small className="subline">{metric.keyId ? 'API Key' : '服务账号'}</small></th>
        <td className="management-description"><SubjectCell subject={metric.topicCode} />
          {metric.scope && <small className="subline">{metric.scope}</small>}</td>
        <td className="numeric">{metric.calls}</td><td className="numeric">{metric.successPercent}%</td>
        <td className="numeric">{metric.p95Ms} ms</td><td className="numeric">{metric.timeouts}</td>
        <td className="numeric">{metric.rateLimited}</td>
      </tr>)}</tbody>
    </table></TableScroll>
    </div>
    </div>
  </>
}

export function APIKeyCalls({ basePath, showKey = false }: { basePath: string; showKey?: boolean }) {
  const metrics = useLoad(signal => admin<{ items: KeyMetric[] }>(basePath + '/metrics', { signal }), basePath)
  const [input, setInput] = useState('')
  const [topicInput, setTopicInput] = useState('')
  const [statusGroup, setStatusGroup] = useState('')
  const [appliedFilters, setAppliedFilters] = useState({ q: '', topicCode: '', statusGroup: '' })
  const [extra, setExtra] = useState<KeyCall[]>([])
  const [cursor, setCursor] = useState<string | null>()
  const [loadingMore, setLoadingMore] = useState(false)
  const [error, setError] = useState<unknown>()
  const [detailCall, setDetailCall] = useState<KeyCall>()
  const [copiedId, setCopiedId] = useState('')
  const detailDialog = useRef<HTMLDialogElement>(null)
  const detailTitleId = useId()

  const search = new URLSearchParams()
  if (appliedFilters.q) search.set('q', appliedFilters.q)
  if (appliedFilters.topicCode) search.set('topicCode', appliedFilters.topicCode)
  if (appliedFilters.statusGroup) search.set('statusGroup', appliedFilters.statusGroup)
  const url = basePath + '/logs?' + search.toString()
  const result = useLoad(signal => admin<Collection<KeyCall>>(url, { signal }), url)
  const items = (result.data?.items ?? []).concat(extra)
  const next = cursor === undefined ? result.data?.nextCursor : cursor

  async function more() {
    if (!next || loadingMore) return
    setLoadingMore(true)
    setError(undefined)
    try {
      const sep = url.endsWith('?') ? '' : '&'
      const page = await admin<Collection<KeyCall>>(url + sep + 'cursor=' + encodeURIComponent(next))
      setExtra(prev => [...prev, ...page.items])
      setCursor(page.nextCursor)
    } catch (problem) {
      setError(problem)
    } finally {
      setLoadingMore(false)
    }
  }

  function applySearch(nextFilters = { q: input.trim(), topicCode: topicInput.trim(), statusGroup }) {
    setExtra([])
    setCursor(undefined)
    setError(undefined)
    if (JSON.stringify(nextFilters) === JSON.stringify(appliedFilters)) result.reload()
    else setAppliedFilters(nextFilters)
  }

  return <>
    <section className="call-overview"><h3>近 24 小时调用统计</h3>
    <ErrorNotice error={metrics.error} retry={metrics.reload} />
    {metrics.loading && <Loading shape="chart" />}
    {!!metrics.data?.items.length && <CallOverview items={metrics.data.items} />}
    {metrics.data && !metrics.data.items.length && <Empty>近 24 小时没有调用。</Empty>}</section>
    <form className="control-row management-toolbar management-log-filter" onSubmit={event => { event.preventDefault(); applySearch() }}>
      <SearchInput label="关键字 / 请求 ID" placeholder="搜索请求 ID、接口、错误码或 Haier 账号" value={input} onChange={event => setInput(event.target.value)} />
      <TextInput label="对象编码" placeholder="按数据集、单元或主题编码过滤" value={topicInput} onChange={event => setTopicInput(event.target.value)} />
      <Select label="状态码" value={statusGroup} onChange={event => {
        const val = event.target.value
        setStatusGroup(val)
        applySearch({ q: input.trim(), topicCode: topicInput.trim(), statusGroup: val })
      }}>
        <option value="">全部状态</option>
        <option value="2xx">2xx 成功</option>
        <option value="4xx">4xx 客户端错误</option>
        <option value="5xx">5xx 服务端错误</option>
      </Select>
      <div className="actions">
        <Button primary type="submit" busy={result.loading} disabled={loadingMore}>筛选</Button>
        <Button busy={metrics.loading} disabled={loadingMore} onClick={() => { applySearch(appliedFilters); metrics.reload() }}><RefreshCw size={16} aria-hidden="true" />刷新</Button>
      </div>
    </form>
    <ErrorNotice error={result.error} retry={result.reload} />
    <ErrorNotice error={error} />
    {result.loading && <Loading shape="table" />}
    {!!items.length && <TableScroll label="接口调用记录"><table>
      <thead><tr>
        <th scope="col">时间</th><th scope="col">对象</th><th scope="col">接口</th>
        {showKey && <th scope="col">Key ID</th>}
        <th scope="col" className="numeric">状态码</th><th scope="col" className="numeric">耗时</th><th scope="col">请求 ID</th><th scope="col">详情</th>
      </tr></thead>
      <tbody>{items.map(call => <tr key={call.requestId}>
        <td className="management-date">{formatTime(call.calledAt)}</td><td className="management-description"><SubjectCell subject={call.topicCode} version={call.topicVersion} /></td>
        <td className="management-description"><code>{call.method} {call.operation}</code>
          {call.serviceVersion && <small className="subline">接口 v{call.serviceVersion}</small>}</td>
        {showKey && <td className="management-description"><code className="request-id">{call.keyId}</code></td>}
        <td className="numeric"><Badge tone={callStatusTone(call.status)}>{call.status}</Badge>
          {call.errorCode && <small className="subline management-error-code">{call.errorCode}</small>}
          {call.degraded && <small className="subline">备用结论</small>}</td>
        <td className="numeric">{call.durationMs} ms</td>
        <td className="management-description"><code className="request-id">{call.requestId}</code></td>
        <td><Button className="compact-button" onClick={() => { setDetailCall(call); setCopiedId(''); detailDialog.current?.showModal() }}>
          <Eye size={16} aria-hidden="true" />查看
        </Button></td>
      </tr>)}</tbody>
    </table></TableScroll>}
    {result.data && !items.length && <Empty kind="filter">没有匹配的调用记录。</Empty>}
    {next && <div className="actions spaced"><Button busy={loadingMore} onClick={() => void more()}>
      {loadingMore ? '正在加载…' : '加载更多'}</Button></div>}
    <dialog ref={detailDialog} className="dialog dialog-panes" aria-labelledby={detailTitleId} onClose={() => setDetailCall(undefined)}>
      <DialogHeading id={detailTitleId} icon={Eye}>调用详情</DialogHeading>
      {detailCall && <div className="fields dialog-body">
        <InfoPairs rows={[
          ['请求 ID', <span className="actions"><code className="request-id">{detailCall.requestId}</code>
            <Button className="compact-button" onClick={async () => {
              try { await navigator.clipboard.writeText(detailCall.requestId); setCopiedId(detailCall.requestId) } catch { /* ignore */ }
            }}>{copiedId === detailCall.requestId ? <Check size={16} aria-hidden /> : <Copy size={16} aria-hidden />}{copiedId === detailCall.requestId ? '已复制' : '复制'}</Button></span>],
          ['调用时间', formatTime(detailCall.calledAt)],
          ['API Key ID', <code>{detailCall.keyId || '—'}</code>],
          ...(detailCall.callerAccount ? [['Haier 账号', <code>{detailCall.callerAccount}</code>] as [string, ReactNode]] : []),
          ['调用对象', <code>{detailCall.topicCode ? subjectText(detailCall.topicCode) : '—'}{detailCall.topicVersion ? ` (v${detailCall.topicVersion})` : ''}</code>],
          ['请求接口', <code>{detailCall.method} {detailCall.operation}</code>],
          ['HTTP 状态码', <Badge tone={callStatusTone(detailCall.status)}>{detailCall.status}</Badge>],
          ['错误码', detailCall.errorCode ? <code>{detailCall.errorCode}</code> : '无（调用正常）'],
          ...(detailCall.errorStage ? [['失败阶段', callStages[detailCall.errorStage] ?? detailCall.errorStage] as [string, string]] : []),
          ...(detailCall.errorMessage ? [['失败说明', detailCall.errorMessage] as [string, string]] : []),
          ...(detailCall.errorDetail ? [['内部原因', detailCall.errorDetail] as [string, string]] : []),
          ...(detailCall.degraded ? [['备用结论', detailCall.degraded] as [string, string]] : []),
          ['总耗时', `${detailCall.durationMs} ms`],
        ]} />
      </div>}
      <div className="dialog-actions">
        <Button onClick={() => detailDialog.current?.close()}>关闭</Button>
      </div>
    </dialog>
  </>
}

export function APIKeys({ csrf }: { csrf: string }) {
  const result = useLoad(signal => collect<APIKey>('/api-keys', signal), '/api-keys')
  const catalog = useLoad(signal => loadAllSubjects<TopicRelease>('', signal), '/catalog/subjects')
  const metrics = useLoad(signal => admin<{ items: KeyMetric[] }>('/api-keys/metrics', { signal }).catch(() => ({ items: [] as KeyMetric[] })), '/api-keys/metrics')
  const [filterText, setFilterText] = useState('')
  const [statusFilter, setStatusFilter] = useState<'all' | 'active' | 'revoked'>('all')
  const [name, setName] = useState('')
  const [username, setUsername] = useState('')
  const [selected, setSelected] = useState<Grant[]>([])
  const [editingKey, setEditingKey] = useState<APIKey>()
  const [editName, setEditName] = useState('')
  const [editSelected, setEditSelected] = useState<Grant[]>([])
  const [issued, setIssued] = useState<IssuedCredential>()
  const [feedback, setFeedback] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>()
  const [copiedField, setCopiedField] = useState<'username' | 'password' | 'curl' | ''>('')
  const [copyError, setCopyError] = useState<unknown>()
  const [active, setActive] = useState<APIKey>()
  const dialog = useRef<HTMLDialogElement>(null)
  const editDialog = useRef<HTMLDialogElement>(null)
  const callsDialog = useRef<HTMLDialogElement>(null)
  const mcpDialog = useRef<HTMLDialogElement>(null)
  const [mcpKey, setMcpKey] = useState<APIKey>()
  const dialogTitle = useId()
  const editDialogTitle = useId()
  const callsDialogTitle = useId()
  const mcpDialogTitle = useId()

  const available = catalog.data?.filter(item => !!item.scope && item.apiCallable && item.releases.length > 0) ?? []
  const subjectByKey = useMemo(() => {
    const map = new Map<string, Item>()
    for (const item of catalog.data ?? []) map.set(item.key, item)
    return map
  }, [catalog.data])

  const metricsByKey = useMemo(() => {
    const map = new Map<string, { calls: number; weightedSuccess: number }>()
    for (const item of metrics.data?.items ?? []) {
      if (!item.keyId) continue
      const prev = map.get(item.keyId) ?? { calls: 0, weightedSuccess: 0 }
      prev.calls += item.calls
      prev.weightedSuccess += item.calls * item.successPercent
      map.set(item.keyId, prev)
    }
    return map
  }, [metrics.data])

  const counts = useMemo(() => {
    const all = result.data ?? []
    const activeCount = all.filter(k => !k.revokedAt).length
    return { all: all.length, active: activeCount, revoked: all.length - activeCount }
  }, [result.data])

  const visibleKeys = useMemo(() => {
    const q = filterText.trim().toLowerCase()
    return [...(result.data ?? [])]
      .sort((a, b) => {
        if (Boolean(a.revokedAt) !== Boolean(b.revokedAt)) return a.revokedAt ? 1 : -1
        return b.createdAt.localeCompare(a.createdAt)
      })
      .filter(key => {
        if (statusFilter === 'active' && key.revokedAt) return false
        if (statusFilter === 'revoked' && !key.revokedAt) return false
        if (!q) return true
        const topicTexts = Object.keys(key.topics).map(code => `${subjectText(code)} ${subjectByKey.get(code)?.name ?? ''}`).join(' ')
        return [key.name, key.username, key.keyId, topicTexts].some(v => v?.toLowerCase().includes(q))
      })
  }, [result.data, statusFilter, filterText, subjectByKey])

  function openEditDialog(key: APIKey) {
    setEditingKey(key)
    setEditName(key.name)
    setEditSelected(Object.entries(key.topics).map(([subject, scope]) => ({ key: subject, scope, name: subjectByKey.get(subject)?.name || splitSubject(subject).code, versions: grantedVersions(key, subject) })))
    setError(undefined)
    editDialog.current?.showModal()
  }

  function openCallsDialog(key: APIKey) {
    setActive(key)
    callsDialog.current?.showModal()
  }

  async function copyText(field: 'username' | 'password' | 'curl', value: string, fallback: string) {
    setCopyError(undefined)
    setCopiedField('')
    try {
      await navigator.clipboard.writeText(value)
      setCopiedField(field)
    } catch {
      setCopyError(new Error(fallback))
    }
  }

  const tokenEndpointPath = issued?.tokenEndpoint || '/api/v1/auth/token'
  const tokenEndpointUrl = new URL(withBase(tokenEndpointPath), window.location.origin).href
  const tokenCurl = issued ? [
    `curl -sS -X POST '${tokenEndpointUrl}' \\`,
    `  -H 'Content-Type: application/json' \\`,
    `  -d '${JSON.stringify({ username: issued.username, password: issued.password }).replaceAll("'", "'\\''")}'`,
  ].join('\n') : ''

  return <>
    <PageHead title="API Key 管理" help="签发长期换票凭据，并勾选可调用的发行版；所选发行版引用的底层数据集自动放行。新发布的发行版不会自动授权，需要在这里勾选。"
      actions={<Button primary aria-haspopup="dialog" onClick={() => {
        setName(''); setUsername(''); setSelected([]); setError(undefined); setFeedback(''); dialog.current?.showModal()
      }}><Plus size={16} />新建 API Key</Button>} />
    <div className="card-stack">
      {issued && <Card title={issued.reset ? `已重置换票密码 · ${issued.name}` : `新签发的换票凭据 · ${issued.name}`}
        subtitle="换票密码仅显示一次，请妥善保存。凭据长期有效，直至手动撤销。" tone="highlight"
        actions={<Button onClick={() => { setIssued(undefined); setCopyError(undefined); setCopiedField('') }}>关闭</Button>}>
        <div className="fields">
          <div className="actions topic-api-toolbar">
            <TextInput label="换票账号" className="monospace" value={issued.username} readOnly onFocus={event => event.currentTarget.select()} />
            <Button onClick={() => void copyText('username', issued.username, '请选中换票账号并手动复制。')}>
              {copiedField === 'username' ? <Check size={16} aria-hidden="true" /> : <Copy size={16} aria-hidden="true" />}
              {copiedField === 'username' ? '已复制账号' : '复制账号'}
            </Button>
          </div>
          <div className="actions topic-api-toolbar">
            <TextInput label="换票密码" className="monospace" value={issued.password} readOnly onFocus={event => event.currentTarget.select()} />
            <Button onClick={() => void copyText('password', issued.password, '请选中换票密码并手动复制。')}>
              {copiedField === 'password' ? <Check size={16} aria-hidden="true" /> : <Copy size={16} aria-hidden="true" />}
              {copiedField === 'password' ? '已复制密码' : '复制密码'}
            </Button>
          </div>
          <div className="control-row management-toolbar">
            <p className="topic-api-path">换票接口 <code>POST {tokenEndpointPath}</code></p>
            <Button className="compact-button" onClick={() => void copyText('curl', tokenCurl, '请手动复制换票命令。')}>
              {copiedField === 'curl' ? <Check size={16} aria-hidden="true" /> : <Copy size={16} aria-hidden="true" />}
              {copiedField === 'curl' ? '已复制换票 cURL' : '复制换票 cURL'}
            </Button>
          </div>
        </div>
        <span className="sr-only" role="status">{copiedField ? '内容已复制。' : ''}</span>
        <ErrorNotice error={copyError} />
      </Card>}
      <Card icon={KeyRound} title={`凭据列表（可用 ${counts.active} / 共 ${counts.all}）`} actions={<>
        <SearchInput label="搜索凭据" placeholder="按名称、账号或对外对象搜索" value={filterText}
          onChange={event => setFilterText(event.target.value)} />
        <Select label="状态筛选" value={statusFilter} onChange={event => setStatusFilter(event.target.value as 'all' | 'active' | 'revoked')}>
          <option value="all">全部状态（{counts.all}）</option>
          <option value="active">仅看可用（{counts.active}）</option>
          <option value="revoked">已撤销（{counts.revoked}）</option>
        </Select>
      </>}>
        {feedback && <Success>{feedback}</Success>}
        {result.loading && <Loading shape="table" />}
        <ErrorNotice error={result.error} retry={result.reload} />
        {visibleKeys.length ? <TableScroll label="API Key 列表"><table className="management-list-table">
          <thead><tr>
            <th scope="col">名称</th><th scope="col">换票账号</th><th scope="col">授权发行版</th>
            <th scope="col" className="numeric">近 24h 调用</th><th scope="col">有效期</th><th scope="col">状态</th><th scope="col">操作</th>
          </tr></thead>
          <tbody>{visibleKeys.map(key => {
            const stat = metricsByKey.get(key.keyId)
            const successRate = stat && stat.calls > 0 ? Math.round(stat.weightedSuccess / stat.calls) : undefined
            return <tr key={key.keyId}>
              <th scope="row" className="management-description">{key.name}{key.mcpShared && !key.revokedAt && <> <Badge tone="primary">MCP 共用</Badge></>}</th>
              <td data-label="换票账号" className="management-description"><code>{key.username || (key.prefix ? key.prefix + '…' : '—')}</code></td>
              <td data-label="授权发行版" className="management-description row-description">{Object.keys(key.topics).map(subject => {
                const { kind, code } = splitSubject(subject)
                const topicMeta = subjectByKey.get(subject)
                const binding = key.bindings?.[subject]
                const versions = grantedVersions(key, subject)
                const live = topicMeta?.releases.find(release => release.current)?.version
                return <div key={subject}>
                  <strong>{topicMeta?.name || code}</strong>
                  {topicMeta?.name && topicMeta.name !== code && <> {' '}<code>{code}</code></>}
                  <div className="release-badges">{versions ? versions.map(version => <Badge key={version} tone={version === live ? 'success' : 'neutral'}>R{version}</Badge>) : <Badge>随当前发行版</Badge>}
                    {!key.revokedAt && versions && live && !versions.includes(live) && <Badge tone="warning">生效中的 R{live} 未授权</Badge>}</div>
                  <small className="subline">{subjectName(kind)} · {kind === 'dataset' ? '只返回公开字段' : (binding ? formatServiceOutputs(binding.services) : '结论') + '接口 · 自动放行关联数据集'}</small>
                </div>
              })}</td>
              <td data-label="近 24h 调用" className="numeric">
                {stat ? <><strong>{stat.calls}</strong> 次<small className="subline">成功率 {successRate}%</small></> : <span className="muted">0 次</span>}
              </td>
              <td data-label="有效期" className="management-date">{key.revokedAt ? '已撤销' : '长期有效（账号密码换票）'}</td>
              <td data-label="状态"><Status status={key.revokedAt ? 'revoked' : 'active'} /></td>
              {/* 可用凭据有五个操作。宽表格中除「调用记录」外只显示图标（悬停显示提示），
                  否则操作列占去近半宽度，名称、账号等列被挤成竖排，末尾两个按钮还要横向滚动才看得到；
                  窄屏卡片空间充足时由 ActionLabel 显示文字。 */}
              <td className="row-actions"><div className="actions management-table-actions">
                <Button className="compact-button" aria-haspopup="dialog" onClick={() => openCallsDialog(key)}>调用记录</Button>
                {!key.revokedAt && <Button className="compact-button" aria-haspopup="dialog" aria-label={`${key.name} 的 MCP 接入`} tooltip="MCP 接入"
                  onClick={() => { setMcpKey(key); mcpDialog.current?.showModal() }}><Plug size={16} aria-hidden="true" /><ActionLabel>MCP 接入</ActionLabel></Button>}
                {!key.revokedAt && <Button className="compact-button" aria-haspopup="dialog" aria-label={`编辑 ${key.name}`} tooltip="编辑"
                  onClick={() => openEditDialog(key)}><Pencil size={16} aria-hidden="true" /><ActionLabel>编辑</ActionLabel></Button>}
                {!key.revokedAt && <ConfirmAction compact tooltip="重置密码" title="重置换票密码"
                  description={`重置「${key.name}」的换票密码后，旧密码和此前已换取的所有访问票据都将立即失效。`}
                  confirmLabel="确认重置" pendingLabel="正在重置…" action={async () => {
                    const rotated = await admin<{ keyId: string; username: string; password: string; tokenEndpoint?: string }>(
                      '/api-keys/' + encodeURIComponent(key.keyId) + '/reset-password', { method: 'POST', csrf, body: {} })
                    setIssued({
                      keyId: rotated.keyId,
                      name: key.name,
                      username: rotated.username,
                      password: rotated.password,
                      tokenEndpoint: rotated.tokenEndpoint || '/api/v1/auth/token',
                      reset: true,
                    })
                    setCopiedField('')
                    setCopyError(undefined)
                    result.reload()
                  }}><RotateCcw size={16} aria-hidden="true" /><ActionLabel>重置密码</ActionLabel></ConfirmAction>}
                {!key.revokedAt && <ConfirmAction compact danger tooltip="撤销" title="撤销 API Key"
                  description={`撤销「${key.name}」后，该换票账号及此前已换取的所有访问票据将立即失效。`}
                  confirmLabel="确认撤销" pendingLabel="正在撤销…" action={async () => {
                    await admin('/api-keys/' + encodeURIComponent(key.keyId), { method: 'DELETE', csrf })
                    if (issued?.keyId === key.keyId) setIssued(undefined)
                    result.reload()
                  }}><Ban size={16} aria-hidden="true" /><ActionLabel>撤销</ActionLabel></ConfirmAction>}
              </div></td>
            </tr>
          })}</tbody>
        </table></TableScroll> : result.data && <Empty kind={filterText.trim() || statusFilter !== 'all' ? 'filter' : 'empty'}>{filterText.trim() || statusFilter !== 'all' ? '没有符合筛选条件的 API Key。' : '还没有 API Key。'}</Empty>}
      </Card>
    </div>

    <dialog ref={callsDialog} className="dialog dialog-panes" data-panel="calls"
      aria-labelledby={callsDialogTitle} onClose={() => setActive(undefined)}>
      <DialogHeading id={callsDialogTitle} icon={KeyRound}>{active ? `${active.name} · 接口调用记录` : '接口调用记录'}</DialogHeading>
      <div className="fields dialog-body">
        {active && <APIKeyCalls basePath={'/api-keys/' + encodeURIComponent(active.keyId)} key={active.keyId} />}
      </div>
      <div className="dialog-actions">
        <Button onClick={() => callsDialog.current?.close()}>关闭</Button>
      </div>
    </dialog>

    <dialog ref={mcpDialog} className="dialog dialog-panes" data-panel="calls"
      aria-labelledby={mcpDialogTitle} onClose={() => setMcpKey(undefined)}>
      <DialogHeading id={mcpDialogTitle} icon={Plug}>{mcpKey ? `${mcpKey.name} · MCP 接入` : 'MCP 接入'}</DialogHeading>
      <div className="fields dialog-body">
        {mcpKey && <MCPAccessPanel keyId={mcpKey.keyId} name={mcpKey.name} csrf={csrf} onChange={result.reload} key={mcpKey.keyId} />}
      </div>
      <div className="dialog-actions">
        <Button onClick={() => mcpDialog.current?.close()}>关闭</Button>
      </div>
    </dialog>

    <dialog ref={dialog} className="dialog dialog-panes" aria-labelledby={dialogTitle} onCancel={event => { if (busy) event.preventDefault() }}>
      <form className="dialog-form" aria-busy={busy} onSubmit={async event => {
        event.preventDefault()
        if (busy || !name.trim() || !selected.length) return
        setBusy(true); setError(undefined)
        try {
          const created = await admin<APIKey>('/api-keys', { method: 'POST', csrf, body: {
            name: name.trim(),
            ...(username.trim() ? { username: username.trim() } : {}),
            topics: grantBody(selected),
          } })
          setIssued({
            keyId: created.keyId,
            name: created.name,
            username: created.username || '',
            password: created.password || '',
            tokenEndpoint: created.tokenEndpoint || '/api/v1/auth/token',
          })
          setCopiedField('')
          setCopyError(undefined)
          result.reload()
          dialog.current?.close()
        } catch (problem) {
          setError(problem)
        } finally {
          setBusy(false)
        }
      }}>
        <DialogHeading id={dialogTitle} icon={KeyRound} pending={busy}>新建 API Key</DialogHeading>
        <div className="fields dialog-body">
          <Guidance>凭据长期有效（直至手动撤销）。调用方使用换票账号与密码调用 <code>POST /api/v1/auth/token</code> 获取临时访问票据（Bearer Token），只能调用勾选的发行版。未指定版本时，使用生效中的发行版；它未授权时，使用已授权中最新的一个。</Guidance>
          <div className="field-grid key-identity">
            <TextInput label="名称" value={name} required maxLength={100} readOnly={busy} onChange={event => setName(event.target.value)} />
            <TextInput label="换票账号" value={username} placeholder="留空自动生成" maxLength={64} pattern="[A-Za-z0-9._\-]{3,64}"
              hint="3–64 位字母、数字、点、下划线或连字符。" readOnly={busy} onChange={event => setUsername(event.target.value)} />
          </div>
          {catalog.loading && <Loading label="正在读取发行版" />}
          <ErrorNotice error={error ?? catalog.error} retry={catalog.error ? catalog.reload : undefined} />
          {available.length ? <ReleasePicker subjects={available} grants={selected} disabled={busy} onChange={setSelected} />
            : catalog.data && <Empty>还没有对外生效的发行版，请先在「发行管理」新建。</Empty>}
        </div>
        <div className="dialog-actions">
          <Button disabled={busy} onClick={() => dialog.current?.close()}>取消</Button>
          <Button primary type="submit" busy={busy} disabled={!name.trim() || !selected.length}>
            {!busy && <KeyRound size={16} aria-hidden="true" />}{busy ? '正在创建…' : '创建'}</Button>
        </div>
      </form>
    </dialog>

    <dialog ref={editDialog} className="dialog dialog-panes" aria-labelledby={editDialogTitle} onCancel={event => { if (busy) event.preventDefault() }}>
      <form className="dialog-form" aria-busy={busy} onSubmit={async event => {
        event.preventDefault()
        if (!editingKey || busy || !editName.trim() || !editSelected.length) return
        setBusy(true); setError(undefined)
        try {
          const updated = await admin<APIKey>('/api-keys/' + encodeURIComponent(editingKey.keyId), {
            method: 'PATCH',
            csrf,
            body: {
              name: editName.trim(),
              topics: grantBody(editSelected),
            },
          })
          setFeedback(`已更新「${updated.name}」的名称与授权发行版（原换票账号与密码保持不变）。`)
          result.reload()
          editDialog.current?.close()
        } catch (problem) {
          setError(problem)
        } finally {
          setBusy(false)
        }
      }}>
        <DialogHeading id={editDialogTitle} icon={Pencil} pending={busy}>编辑 API Key 授权</DialogHeading>
        <div className="fields dialog-body">
          <Guidance>修改名称或增删授权发行版立即生效，<strong>不会重置换票密码</strong>，也不会使当前有效票据中断。</Guidance>
          <ErrorNotice error={error} />
          <div className="field-grid key-identity">
            <TextInput label="名称" value={editName} required maxLength={100} readOnly={busy}
              onChange={event => setEditName(event.target.value)} />
            <TextInput label="换票账号（只读）" className="monospace" value={editingKey?.username || editingKey?.keyId || ''} readOnly />
          </div>
          <ReleasePicker subjects={available} grants={editSelected} disabled={busy} onChange={setEditSelected} />
        </div>
        <div className="dialog-actions">
          <Button disabled={busy} onClick={() => editDialog.current?.close()}>取消</Button>
          <Button primary type="submit" busy={busy} disabled={!editName.trim() || !editSelected.length}>
            {busy ? '正在保存…' : '保存修改'}
          </Button>
        </div>
      </form>
    </dialog>
  </>
}
