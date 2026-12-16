import { Activity, AlarmClock, Gauge, Check, Copy, Eye, KeyRound, Pencil, Plus, RefreshCw, RotateCcw } from 'lucide-react'
import { useId, useMemo, useRef, useState } from 'react'
import { admin, collect, formatTime, withBase, type Collection, type Resource } from './api'
import { DialogHeading, Badge, Button, Card, ConfirmAction, Empty, ErrorNotice, Guidance, InfoPairs, Loading, PageHead, SearchInput, Select, Status, Success, TableScroll, TextInput, useLoad } from './ui'

import { ManagementMetrics } from './ManagementMetrics'
import { ComparisonChart } from './Visualization'

type Output = 'conclusions'
type Topic = Resource & { apiOutputs?: Partial<Record<Output, { code: string; fromVersion: number }>> }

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
  bindings?: Record<string, { callerId?: string; services: Record<string, object> }>
  revokedAt?: string
}

type IssuedCredential = {
  keyId: string
  name: string
  username: string
  password: string
  tokenEndpoint: string
  reset?: boolean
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
  durationMs: number
  calledAt: string
}

function callStatusTone(status: number) {
  if (status >= 500) return 'danger'
  if (status >= 400) return 'warning'
  if (status >= 200 && status < 300) return 'success'
  return 'neutral'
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

/** 仅按同一工作空间与主题合计接口的互斥计数。成功率及 P95 保留逐调用方原值。 */
function CallOverview({ items }: { items: KeyMetric[] }) {
  const topics = new Map<string, { id: string; label: string; note: string; calls: number; timeouts: number; rateLimited: number }>()
  for (const row of items) {
    const id = JSON.stringify([row.scope, row.topicCode])
    const topic = topics.get(id) ?? { id, label: row.topicCode || '未指定主题', note: row.scope, calls: 0, timeouts: 0, rateLimited: 0 }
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
    <ComparisonChart title="按主题比较" unit="次" series={[
      {label: '调用量', color: 'blue', rows: rows.map(row => ({...row, value: row.calls}))},
      {label: '超时', color: 'orange', rows: rows.map(row => ({...row, value: row.timeouts}))},
      {label: '限流', color: 'violet', rows: rows.map(row => ({...row, value: row.rateLimited}))},
    ]} />
    <div className="call-breakdown">
    <h3>调用方明细</h3>
    <TableScroll label="近 24 小时调用统计"><table>
      <thead><tr><th scope="col">调用方</th><th scope="col">主题</th><th scope="col" className="numeric">调用量</th>
        <th scope="col" className="numeric">成功率</th><th scope="col" className="numeric">P95 耗时</th>
        <th scope="col" className="numeric">超时</th><th scope="col" className="numeric">限流</th></tr></thead>
      <tbody>{items.map(metric => <tr key={JSON.stringify([metric.scope, metric.callerId, metric.keyId, metric.topicCode])}>
        <th scope="row" className="management-description"><code>{metric.keyId || metric.callerId}</code>
          <small className="subline">{metric.keyId ? 'API Key' : '服务账号'}</small></th>
        <td className="management-description"><code>{metric.topicCode || '未指定主题'}</code>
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
      <SearchInput label="关键字 / 请求 ID" placeholder="搜索请求 ID、接口或错误码" value={input} onChange={event => setInput(event.target.value)} />
      <TextInput label="主题编码" placeholder="按主题编码过滤" value={topicInput} onChange={event => setTopicInput(event.target.value)} />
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
        <th scope="col">时间</th><th scope="col">主题编码</th><th scope="col">接口</th>
        {showKey && <th scope="col">Key ID</th>}
        <th scope="col" className="numeric">状态码</th><th scope="col" className="numeric">耗时</th><th scope="col">请求 ID</th><th scope="col">详情</th>
      </tr></thead>
      <tbody>{items.map(call => <tr key={call.requestId}>
        <td className="management-date">{formatTime(call.calledAt)}</td><td className="management-description"><code>{call.topicCode || '—'}</code>
          {call.topicVersion && <small className="subline">主题 v{call.topicVersion}</small>}</td>
        <td className="management-description"><code>{call.method} {call.operation}</code>
          {call.serviceVersion && <small className="subline">接口 v{call.serviceVersion}</small>}</td>
        {showKey && <td className="management-description"><code className="request-id">{call.keyId}</code></td>}
        <td className="numeric"><Badge tone={callStatusTone(call.status)}>{call.status}</Badge>
          {call.errorCode && <small className="subline management-error-code">{call.errorCode}</small>}</td>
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
          ['分析主题', <code>{detailCall.topicCode || '—'}{detailCall.topicVersion ? ` (v${detailCall.topicVersion})` : ''}</code>],
          ['请求接口', <code>{detailCall.method} {detailCall.operation}</code>],
          ['HTTP 状态码', <Badge tone={callStatusTone(detailCall.status)}>{detailCall.status}</Badge>],
          ['错误码', detailCall.errorCode ? <code>{detailCall.errorCode}</code> : '无（调用正常）'],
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
  const catalog = useLoad(signal => collect<Topic>('/catalog/topics', signal), '/catalog/topics')
  const metrics = useLoad(signal => admin<{ items: KeyMetric[] }>('/api-keys/metrics', { signal }).catch(() => ({ items: [] as KeyMetric[] })), '/api-keys/metrics')
  const [filterText, setFilterText] = useState('')
  const [statusFilter, setStatusFilter] = useState<'all' | 'active' | 'revoked'>('all')
  const [name, setName] = useState('')
  const [username, setUsername] = useState('')
  const [selected, setSelected] = useState<Topic[]>([])
  const [editingKey, setEditingKey] = useState<APIKey>()
  const [editName, setEditName] = useState('')
  const [editSelected, setEditSelected] = useState<Topic[]>([])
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
  const dialogTitle = useId()
  const editDialogTitle = useId()
  const callsDialogTitle = useId()

  const available = catalog.data?.filter(topic => !!topic.scope && topic.apiCallable === true) ?? []
  const topicByCode = useMemo(() => {
    const map = new Map<string, Topic>()
    for (const topic of catalog.data ?? []) map.set(topic.code, topic)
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
        const topicTexts = Object.keys(key.topics).map(code => `${code} ${topicByCode.get(code)?.name ?? ''}`).join(' ')
        return [key.name, key.username, key.keyId, topicTexts].some(v => v?.toLowerCase().includes(q))
      })
  }, [result.data, statusFilter, filterText, topicByCode])

  function openEditDialog(key: APIKey) {
    setEditingKey(key)
    setEditName(key.name)
    const preselected: Topic[] = Object.entries(key.topics).flatMap(([code, scope]) => {
      const found = available.find(t => t.code === code && (!scope || t.scope === scope))
        ?? catalog.data?.find(t => t.code === code)
      return found ? [found] : [{ code, scope, name: code, draftRevision: 0, currentVersion: 1 } as Topic]
    })
    setEditSelected(preselected)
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

  const editChoices = useMemo(() => {
    const map = new Map<string, Topic>()
    for (const t of available) map.set(`${t.scope ?? ''}:${t.code}`, t)
    for (const t of editSelected) {
      const k = `${t.scope ?? ''}:${t.code}`
      if (!map.has(k)) map.set(k, t)
    }
    return [...map.values()]
  }, [available, editSelected])

  return <>
    <PageHead title="API Key 管理" description="签发长期换票凭据并按分析主题授权；获授主题后自动放行其引用的全部底层数据集。"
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
        <SearchInput label="搜索凭据" placeholder="按名称、换票账号或主题搜索" value={filterText}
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
            <th scope="col">名称</th><th scope="col">换票账号</th><th scope="col">授权主题</th>
            <th scope="col" className="numeric">近 24h 调用</th><th scope="col">有效期</th><th scope="col">状态</th><th scope="col">操作</th>
          </tr></thead>
          <tbody>{visibleKeys.map(key => {
            const stat = metricsByKey.get(key.keyId)
            const successRate = stat && stat.calls > 0 ? Math.round(stat.weightedSuccess / stat.calls) : undefined
            return <tr key={key.keyId}>
              <th scope="row" className="management-description">{key.name}</th>
              <td data-label="换票账号" className="management-description"><code>{key.username || (key.prefix ? key.prefix + '…' : '—')}</code></td>
              <td data-label="授权主题" className="management-description row-description">{Object.keys(key.topics).map(code => {
                const topicMeta = topicByCode.get(code)
                const binding = key.bindings?.[code]
                return <div key={code}>
                  <strong>{topicMeta?.name || code}</strong>
                  {topicMeta?.name && topicMeta.name !== code && <> {' '}<code>{code}</code></>}
                  <small className="subline">{binding ? formatServiceOutputs(binding.services) + '接口 · 自动放行关联数据集' : '结论接口 · 自动放行关联数据集'}</small>
                </div>
              })}</td>
              <td data-label="近 24h 调用" className="numeric">
                {stat ? <><strong>{stat.calls}</strong> 次<small className="subline">成功率 {successRate}%</small></> : <span className="muted">0 次</span>}
              </td>
              <td data-label="有效期" className="management-date">{key.revokedAt ? '已撤销' : '长期有效（账号密码换票）'}</td>
              <td data-label="状态"><Status status={key.revokedAt ? 'revoked' : 'active'} /></td>
              <td className="row-actions"><div className="actions management-table-actions">
                <Button className="compact-button" aria-haspopup="dialog" onClick={() => openCallsDialog(key)}>调用记录</Button>
                {!key.revokedAt && <Button className="compact-button" aria-haspopup="dialog" aria-label={`编辑 ${key.name}`}
                  onClick={() => openEditDialog(key)}><Pencil size={16} aria-hidden="true" />编辑</Button>}
                {!key.revokedAt && <ConfirmAction compact title="重置换票密码"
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
                  }}><RotateCcw size={16} aria-hidden="true" />重置密码</ConfirmAction>}
                {!key.revokedAt && <ConfirmAction compact danger title="撤销 API Key"
                  description={`撤销「${key.name}」后，该换票账号及此前已换取的所有访问票据将立即失效。`}
                  confirmLabel="确认撤销" pendingLabel="正在撤销…" action={async () => {
                    await admin('/api-keys/' + encodeURIComponent(key.keyId), { method: 'DELETE', csrf })
                    if (issued?.keyId === key.keyId) setIssued(undefined)
                    result.reload()
                  }}>撤销</ConfirmAction>}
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

    <dialog ref={dialog} className="dialog dialog-panes" aria-labelledby={dialogTitle} onCancel={event => { if (busy) event.preventDefault() }}>
      <form className="dialog-form" aria-busy={busy} onSubmit={async event => {
        event.preventDefault()
        if (busy || !name.trim() || !selected.length) return
        setBusy(true); setError(undefined)
        try {
          const created = await admin<APIKey>('/api-keys', { method: 'POST', csrf, body: {
            name: name.trim(),
            ...(username.trim() ? { username: username.trim() } : {}),
            topics: selected.map(topic => ({ code: topic.code, scope: topic.scope, outputTypes: ['conclusions'] })),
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
          <Guidance>凭据长期有效（直至手动撤销）。调用方使用换票账号与密码调用 <code>POST /api/v1/auth/token</code> 获取临时访问票据（Bearer Token），获授主题后自动放行其关联的全部底层数据集。</Guidance>
          <div className="field-grid key-identity">
            <TextInput label="名称" value={name} required maxLength={100} readOnly={busy} onChange={event => setName(event.target.value)} />
            <TextInput label="换票账号" value={username} placeholder="留空自动生成" maxLength={64} pattern="[A-Za-z0-9._\-]{3,64}"
              hint="选填，3–64 位字母、数字、点、下划线或连字符。" readOnly={busy} onChange={event => setUsername(event.target.value)} />
          </div>
          {catalog.loading && <Loading label="正在读取主题" />}
          <ErrorNotice error={error ?? catalog.error} retry={catalog.error ? catalog.reload : undefined} />
          {available.length ? <fieldset className="management-options"><legend>授权分析主题</legend><div className="choice-grid">
            {available.map(topic => {
              const checked = selected.some(item => item.code === topic.code && item.scope === topic.scope)
              return <label className="check" key={topic.scope + '/' + topic.code}>
                <input type="checkbox" checked={checked} disabled={busy || !checked && selected.some(item => item.code === topic.code)}
                  onChange={event => setSelected(items => event.target.checked ? [...items, topic] : items.filter(item => item !== topic))} />
                <span>{topic.name || topic.code}{topic.name && topic.name !== topic.code && <code className="subline">{topic.code}</code>}</span>
              </label>
            })}
          </div></fieldset> : catalog.data && <Empty>请先发布开启结论输出的分析主题。</Empty>}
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
              topics: editSelected.map(topic => ({
                code: topic.code,
                scope: topic.scope || editingKey.topics[topic.code],
                outputTypes: ['conclusions'],
              })),
            },
          })
          setFeedback(`已更新「${updated.name}」的名称与授权主题范围（原换票账号与密码保持不变）。`)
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
          <Guidance>修改名称或增删授权分析主题立即生效，<strong>不会重置换票密码</strong>，也不会使当前有效票据中断。</Guidance>
          <ErrorNotice error={error} />
          <div className="field-grid key-identity">
            <TextInput label="名称" value={editName} required maxLength={100} readOnly={busy}
              onChange={event => setEditName(event.target.value)} />
            <TextInput label="换票账号（只读）" className="monospace" value={editingKey?.username || editingKey?.keyId || ''} readOnly />
          </div>
          {editChoices.length ? <fieldset className="management-options"><legend>授权分析主题</legend><div className="choice-grid">
            {editChoices.map(topic => {
              const checked = editSelected.some(item => item.code === topic.code)
              return <label className="check" key={(topic.scope ?? '') + '/' + topic.code}>
                <input type="checkbox" checked={checked} disabled={busy}
                  onChange={event => setEditSelected(items => event.target.checked ? [...items, topic] : items.filter(item => item.code !== topic.code))} />
                <span>{topic.name || topic.code}{topic.name && topic.name !== topic.code && <code className="subline">{topic.code}</code>}</span>
              </label>
            })}
          </div></fieldset> : <Empty>当前暂无可授权的已发布分析主题。</Empty>}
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
