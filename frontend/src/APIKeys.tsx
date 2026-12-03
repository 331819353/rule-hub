import { Check, Copy, KeyRound, Plus, RefreshCw } from 'lucide-react'
import { useId, useRef, useState } from 'react'
import { admin, collect, formatTime, type Collection, type Resource } from './api'
import { Badge, Button, Card, ConfirmAction, Empty, ErrorNotice, Loading, PageHead, SearchInput, Select, Status, TableScroll, TextInput, useLoad } from './ui'

type Output = 'rules' | 'data' | 'conclusions'
type Topic = Resource & { apiOutputs?: Partial<Record<Output, { code: string; fromVersion: number }>> }
type Caller = { scope: string; callerId: string; name: string; status: string }
const outputLabels: Record<Output, string> = { rules: '规则', data: '数据', conclusions: '结论' }
type APIKey = {
  keyId: string
  name: string
  prefix: string
  topics: Record<string, string>
  createdAt: string
  expiresAt?: string
  bindings?: Record<string, { callerId?: string; services: Partial<Record<Output, object>> }>
  revokedAt?: string
  apiKey?: string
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

export function APIKeyCalls({ basePath, showKey = false }: { basePath: string; showKey?: boolean }) {
  const metrics = useLoad(signal => admin<{ items: KeyMetric[] }>(basePath + '/metrics', { signal }), basePath)
  const [input, setInput] = useState('')
  const [query, setQuery] = useState('')
  const [extra, setExtra] = useState<KeyCall[]>([])
  const [cursor, setCursor] = useState<string | null>()
  const [loadingMore, setLoadingMore] = useState(false)
  const [error, setError] = useState<unknown>()
  const search = new URLSearchParams(query ? { requestId: query } : {})
  const url = basePath + '/logs?' + search
  const result = useLoad(signal => admin<Collection<KeyCall>>(url, { signal }), url)
  const items = (result.data?.items ?? []).concat(extra)
  const next = cursor === undefined ? result.data?.nextCursor : cursor
  async function more() {
    if (!next || loadingMore) return
    setLoadingMore(true)
    setError(undefined)
    try {
      const page = await admin<Collection<KeyCall>>(url + '&cursor=' + encodeURIComponent(next))
      setExtra(items => [...items, ...page.items])
      setCursor(page.nextCursor)
    } catch (problem) {
      setError(problem)
    } finally {
      setLoadingMore(false)
    }
  }
  function reset(requestId: string) {
    setExtra([])
    setCursor(undefined)
    setError(undefined)
    if (requestId === query) result.reload()
    else setQuery(requestId)
  }
  return <>
    <h3>近 24 小时调用统计</h3>
    <ErrorNotice error={metrics.error} retry={metrics.reload} />
    {metrics.loading && <Loading />}
    {!!metrics.data?.items.length && <TableScroll label="近 24 小时调用统计"><table>
      <thead><tr><th scope="col">调用方</th><th scope="col">主题</th><th scope="col" className="numeric">调用量</th>
        <th scope="col" className="numeric">成功率</th><th scope="col" className="numeric">P95 耗时</th>
        <th scope="col" className="numeric">超时</th><th scope="col" className="numeric">限流</th></tr></thead>
      <tbody>{metrics.data.items.map(metric => <tr key={JSON.stringify([metric.scope, metric.callerId, metric.keyId, metric.topicCode])}>
        <th scope="row" className="management-description"><code>{metric.callerId || metric.keyId}</code>
          <small className="subline">{metric.callerId ? '服务账号' : 'API Key'}</small></th>
        <td className="management-description"><code>{metric.topicCode || '未指定主题'}</code>
          {metric.scope && <small className="subline">{metric.scope}</small>}</td>
        <td className="numeric">{metric.calls}</td><td className="numeric">{metric.successPercent}%</td>
        <td className="numeric">{metric.p95Ms} ms</td><td className="numeric">{metric.timeouts}</td>
        <td className="numeric">{metric.rateLimited}</td>
      </tr>)}</tbody>
    </table></TableScroll>}
    {metrics.data && !metrics.data.items.length && <Empty>近 24 小时没有调用。</Empty>}
    <form className="control-row management-toolbar management-log-filter" onSubmit={event => { event.preventDefault(); reset(input.trim()) }}>
      <SearchInput label="请求 ID" placeholder="按请求 ID 筛选" value={input} onChange={event => setInput(event.target.value)} />
      <div className="actions">
        <Button type="submit" disabled={loadingMore}>筛选</Button>
        <Button disabled={loadingMore} onClick={() => { reset(query); metrics.reload() }}><RefreshCw size={16} aria-hidden="true" />刷新</Button>
      </div>
    </form>
    <ErrorNotice error={result.error} retry={result.reload} />
    <ErrorNotice error={error} />
    {result.loading && <Loading />}
    {!!items.length && <TableScroll label="接口调用记录"><table>
      <thead><tr>
        <th scope="col">时间</th><th scope="col">主题编码</th><th scope="col">接口</th>
        {showKey && <th scope="col">Key ID</th>}
        <th scope="col" className="numeric">状态码</th><th scope="col" className="numeric">耗时</th><th scope="col">请求 ID</th>
      </tr></thead>
      <tbody>{items.map(call => <tr key={call.requestId}>
        <td className="management-date">{formatTime(call.calledAt)}</td><td className="management-description"><code>{call.topicCode || '—'}</code>
          {call.topicVersion && <small className="subline">主题 v{call.topicVersion}</small>}</td>
        <td className="management-description"><code>{call.method} {call.operation}</code>
          {call.serviceVersion && <small className="subline">接口 v{call.serviceVersion}</small>}</td>
        {showKey && <td className="management-description"><code>{call.keyId}</code></td>}
        <td className="numeric"><Badge tone={callStatusTone(call.status)}>{call.status}</Badge>
          {call.errorCode && <small className="subline management-error-code">{call.errorCode}</small>}</td>
        <td className="numeric">{call.durationMs} ms</td><td className="management-description"><code>{call.requestId}</code></td>
      </tr>)}</tbody>
    </table></TableScroll>}
    {result.data && !items.length && <Empty>没有匹配的调用记录。</Empty>}
    {next && <div className="actions spaced"><Button busy={loadingMore} onClick={() => void more()}>
      {loadingMore ? '正在加载…' : '加载更多'}</Button></div>}
  </>
}

export function APIKeys({ csrf }: { csrf: string }) {
  const result = useLoad(signal => collect<APIKey>('/api-keys', signal), '/api-keys')
  const catalog = useLoad(signal => collect<Topic>('/catalog/topics', signal), '/catalog/topics')
  const [name, setName] = useState('')
  const callers = useLoad(signal => collect<Caller>('/catalog/callers', signal), '/catalog/callers')
  const [selected, setSelected] = useState<Topic[]>([])
  const [validDays, setValidDays] = useState('30')
  const [accounts, setAccounts] = useState<Record<string, string>>({})
  const [outputs, setOutputs] = useState<Record<string, Output[]>>({})
  const [issued, setIssued] = useState<APIKey>()
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>()
  const [copied, setCopied] = useState(false)
  const [copyError, setCopyError] = useState<unknown>()
  const [active, setActive] = useState<APIKey>()
  const dialog = useRef<HTMLDialogElement>(null)
  const dialogTitle = useId()
  const available = catalog.data?.filter(topic => !!topic.scope && topic.apiCallable === true) ?? []

  return <>
    <PageHead title="API Key 管理" actions={<Button primary aria-haspopup="dialog" onClick={() => {
      setName(''); setValidDays('30'); setSelected([]); setAccounts({}); setOutputs({}); setError(undefined); dialog.current?.showModal()
    }}><Plus size={16} />新建 API Key</Button>} />
    <div className="card-stack">
      {issued && <Card title="新签发的 API Key" subtitle="密钥只在创建后显示一次。" tone="highlight">
        <div className="control-row management-toolbar">
          <label className="search"><span className="sr-only">API Key</span>
            <input type="text" className="monospace" value={issued.apiKey} readOnly onFocus={event => event.currentTarget.select()} />
          </label>
          <div className="actions">
            <Button onClick={async () => {
              setCopyError(undefined)
              setCopied(false)
              try { await navigator.clipboard.writeText(issued.apiKey ?? ''); setCopied(true) } catch {
                setCopyError(new Error('请选中密钥并手动复制。'))
              }
            }}>{copied ? <Check size={16} aria-hidden="true" /> : <Copy size={16} aria-hidden="true" />}{copied ? '已复制' : '复制'}</Button>
            <Button onClick={() => { setIssued(undefined); setCopyError(undefined) }}>关闭</Button>
          </div>
        </div>
        <span className="sr-only" role="status">{copied ? '密钥已复制。' : ''}</span>
        <ErrorNotice error={copyError} />
      </Card>}
      <Card>
        {result.loading && <Loading />}
        <ErrorNotice error={result.error} retry={result.reload} />
        {result.data?.length ? <TableScroll label="API Key 列表"><table className="management-list-table">
          <thead><tr><th scope="col">名称</th><th scope="col">授权主题</th><th scope="col">到期时间</th><th scope="col">状态</th><th scope="col">操作</th></tr></thead>
          <tbody>{result.data.map(key => <tr key={key.keyId}>
            <th scope="row" className="management-description">{key.name}<code className="subline">{key.prefix}…</code></th>
            <td data-label="授权主题" className="management-description row-description">{Object.keys(key.topics).map(code => {
              const binding = key.bindings?.[code]
              return <div key={code}>{code}<small className="subline">{binding?.callerId
                ? Object.keys(binding.services).map(value => outputLabels[value as Output]).join('、') + ' · ' + binding.callerId
                : '历史凭据 · 使用主题所有者授权'}</small></div>
            })}</td><td data-label="到期时间" className="management-date">{key.expiresAt ? formatTime(key.expiresAt) : '长期有效'}</td>
            <td data-label="状态"><Status status={key.revokedAt ? 'revoked' : key.expiresAt && Date.parse(key.expiresAt) <= Date.now() ? 'expired' : 'active'} /></td>
            <td className="row-actions"><div className="actions management-table-actions">
              <Button className="compact-button" onClick={() => setActive(key)}>调用记录</Button>
              {!key.revokedAt && <ConfirmAction compact danger title="撤销 API Key" description={key.name}
                confirmLabel="确认撤销" pendingLabel="正在撤销…" action={async () => {
                  await admin('/api-keys/' + encodeURIComponent(key.keyId), { method: 'DELETE', csrf })
                  if (issued?.keyId === key.keyId) setIssued(undefined)
                  result.reload()
                }}>撤销</ConfirmAction>}
            </div></td>
          </tr>)}</tbody>
        </table></TableScroll> : result.data && <Empty>还没有 API Key。</Empty>}
      </Card>
      {active && <Card title={active.name + ' · 接口调用记录'} actions={<Button onClick={() => setActive(undefined)}>关闭记录</Button>}>
        <APIKeyCalls basePath={'/api-keys/' + encodeURIComponent(active.keyId)} key={active.keyId} />
      </Card>}
    </div>
    <dialog ref={dialog} className="dialog dialog-panes" aria-labelledby={dialogTitle} onCancel={event => { if (busy) event.preventDefault() }}>
      <form className="dialog-form" aria-busy={busy} onSubmit={async event => {
        event.preventDefault()
        if (busy || !name.trim() || !selected.length) return
        setBusy(true); setError(undefined)
        try {
          setIssued(await admin<APIKey>('/api-keys', { method: 'POST', csrf, body: {
            name, expiresAt: new Date(Date.now() + Number(validDays) * 86400000).toISOString(),
            topics: selected.map(topic => ({ code: topic.code, scope: topic.scope, callerId: accounts[topic.code],
              outputTypes: outputs[topic.code] ?? Object.keys(topic.apiOutputs ?? {}) })),
          } }))
          setCopied(false)
          setCopyError(undefined)
          result.reload()
          dialog.current?.close()
        } catch (problem) {
          setError(problem)
        } finally {
          setBusy(false)
        }
      }}>
        <h2 id={dialogTitle}>新建 API Key</h2>
        <div className="fields dialog-body">
          <div className="field-grid key-identity">
            <TextInput label="名称" value={name} required maxLength={100} readOnly={busy} onChange={event => setName(event.target.value)} />
            <TextInput label="有效天数" type="number" min={1} max={90} step={1} required value={validDays}
              onChange={event => setValidDays(event.target.value)} />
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
          </div></fieldset> : catalog.data && <Empty>请先发布带对外输出的分析主题。</Empty>}
          {selected.map(topic => {
            const choices = Object.keys(topic.apiOutputs ?? {}) as Output[]
            const checked = outputs[topic.code] ?? choices
            return <fieldset className="management-options" key={topic.code}><legend>{topic.name || topic.code} 的订阅</legend>
              <div className="choice-grid">{choices.map(output => <label key={output} className="check">
                <input type="checkbox" checked={checked.includes(output)} disabled={busy} onChange={event =>
                  setOutputs({ ...outputs, [topic.code]: event.target.checked ? [...checked, output] : checked.filter(value => value !== output) })} />
                {outputLabels[output]}</label>)}</div>
              <Select label="服务账号" value={accounts[topic.code] || ''} disabled={busy} onChange={e => setAccounts({ ...accounts, [topic.code]: e.target.value })}>
                <option value="">新建专用账号</option>
                {callers.data?.filter(caller => caller.scope === topic.scope && caller.status === 'active').map(caller =>
                  <option key={caller.callerId} value={caller.callerId}>{caller.name}</option>)}
              </Select>
              {!accounts[topic.code] && <small>专用账号继承签发时该主题所用结果表的所有者数据范围。可在结果表详情调整组织、计算字段和返回字段。</small>}
            </fieldset>
          })}
          <ErrorNotice error={callers.error} />
        </div>
        <div className="dialog-actions">
          <Button disabled={busy} onClick={() => dialog.current?.close()}>取消</Button>
          <Button primary type="submit" busy={busy} disabled={!name.trim() || !selected.length || selected.some(t => outputs[t.code]?.length === 0)}>
            {!busy && <KeyRound size={16} aria-hidden="true" />}{busy ? '正在创建…' : '创建'}</Button>
        </div>
      </form>
    </dialog>
  </>
}
