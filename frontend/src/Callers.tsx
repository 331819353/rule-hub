import { Copy, KeyRound, LockKeyhole, Play, Plus, ShieldCheck } from 'lucide-react'
import { useState } from 'react'
import { admin, arrayValue, collect, external, formatTime, getTables, permitted, textValue, type JsonObject, type ResourceType } from './api'
import { published, type PublishedResource } from './ConfigFields'
import { makeParams, ParameterInputs, ResultsTable, type PreviewSection } from './Preview'
import { Badge, Button, Card, ConfirmAction, Empty, ErrorNotice, InfoPairs, JsonView, Loading, PageHead, Select, Status, Success, TableScroll, TextInput, useLoad } from './ui'

type Caller = { callerId: string; name: string; status: string }
type Token = { tokenId: string; token?: string; expiresAt: string; createdAt?: string; status?: string }
type ServiceGrant = { serviceType: string; serviceCode: string; allowedVersions?: number[] }
type DataGrant = {
  tableId: string
  organizationIds: string[]
  usableFieldIds: string[]
  readableFieldIds: string[]
}

type Props = {
  base: string
  root: string
  callerId?: string
  csrf: string
  capabilities: string[]
  link: (href: string, label: string) => React.ReactNode
  navigate: (href: string) => void
}

export function Callers(props: Props) {
  return props.callerId ? <CallerDetail key={props.callerId} {...props} callerId={props.callerId} /> : <CallerList {...props} />
}

function CallerList({ base, root, csrf, capabilities, link, navigate }: Props) {
  const result = useLoad(signal => collect<Caller>(base + '/callers', signal), base + '/callers')
  const [name, setName] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>()

  async function create() {
    setBusy(true)
    setError(undefined)
    try {
      const caller = await admin<Caller>(base + '/callers', { method: 'POST', csrf, body: { name: name.trim() } })
      navigate(root + '/callers/' + encodeURIComponent(caller.callerId))
    } catch (problem) {
      setError(problem)
    } finally {
      setBusy(false)
    }
  }

  return <>
    <PageHead title="调用方" description="为外部系统管理服务授权、数据范围和访问令牌。" />
    <div className="bento">
      <Card title="调用方列表" className="primary-span">
        {result.loading && <Loading />}
        <ErrorNotice error={result.error} retry={result.reload} />
        {result.data && (result.data.length ? <TableScroll label="调用方列表"><table>
          <thead><tr><th scope="col">调用方</th><th scope="col">状态</th></tr></thead>
          <tbody>{result.data.map(caller => <tr key={caller.callerId}>
            <td><div className="item-name"><span className="item-icon"><LockKeyhole size={17} /></span><div>
              {link(root + '/callers/' + encodeURIComponent(caller.callerId), caller.name)}<code className="subline">{caller.callerId}</code>
            </div></div></td>
            <td><Status status={caller.status} /></td>
          </tr>)}</tbody>
        </table></TableScroll> : <Empty>还没有调用方。</Empty>)}
      </Card>
      {permitted(capabilities, 'caller.create') && <Card title="新建调用方" subtitle="为每个外部系统及部署环境创建独立身份。" className="secondary-span">
        <form className="fields" onSubmit={event => { event.preventDefault(); if (name.trim() && !busy) void create() }}>
          <TextInput label="调用方名称" placeholder="例如：工单验收客户端" value={name} required onChange={event => setName(event.target.value)} />
          <ErrorNotice error={error} />
          <div className="actions"><Button primary type="submit" disabled={!name.trim() || busy}><Plus size={16} />创建调用方</Button></div>
        </form>
      </Card>}
    </div>
  </>
}

function localTimeInput(date: Date) {
  return new Date(date.getTime() - date.getTimezoneOffset() * 60000).toISOString().slice(0, 16)
}

const day = 24 * 60 * 60 * 1000

function CallerDetail({ base, root, callerId, csrf, capabilities, link, navigate }: Props & { callerId: string }) {
  const path = base + '/callers/' + encodeURIComponent(callerId)
  const caller = useLoad(signal => admin<Caller>(path, { signal }), path)
  const tokens = useLoad(signal => collect<Token>(path + '/tokens', signal), path + '/tokens')
  const grants = useLoad(signal => collect<ServiceGrant>(path + '/grants', signal), path + '/grants')
  const dataGrants = useLoad(signal => collect<DataGrant>(path + '/data-grants', signal), path + '/data-grants')
  const ruleServices = useLoad(signal => published(base, 'rule-services', signal), base + '/caller-rule-services')
  const dataServices = useLoad(signal => published(base, 'data-services', signal), base + '/caller-data-services')
  const tables = useLoad(signal => getTables(base, signal), base + '/caller-tables')
  const [expiry, setExpiry] = useState(() => localTimeInput(new Date(Date.now() + 30 * day)))
  const [issued, setIssued] = useState<Token>()
  const [copied, setCopied] = useState(false)
  const [action, setAction] = useState('')
  const [error, setError] = useState<unknown>()
  const [success, setSuccess] = useState('')
  const [name, setName] = useState<string>()
  const [serviceType, setServiceType] = useState('ruleService')
  const [serviceCode, setServiceCode] = useState('')
  const [version, setVersion] = useState('')
  const [tableId, setTableId] = useState('')
  const [organizations, setOrganizations] = useState('')
  const [usable, setUsable] = useState<string[]>([])
  const [readable, setReadable] = useState<string[]>([])
  const canGrant = permitted(capabilities, 'caller.grant')
  const serviceOptions = (serviceType === 'ruleService' ? ruleServices.data : dataServices.data) ?? []
  const selectedTable = tables.data?.find(table => table.tableId === tableId)
  const scopedVersions = serviceOptions.filter(option => option.code === serviceCode)
  const expiryDate = new Date(expiry)
  const remaining = expiryDate.getTime() - Date.now()

  async function run(operation: string, task: () => Promise<void>, message: string) {
    setAction(operation)
    setError(undefined)
    setSuccess('')
    try {
      await task()
      setSuccess(message)
    } catch (problem) {
      setError(problem)
    } finally {
      setAction('')
    }
  }

  if (!caller.data) return <>
    <PageHead title="调用方详情" breadcrumb={link(root + '/callers', '调用方')} />
    {caller.loading && <Loading />}
    <ErrorNotice error={caller.error} retry={caller.reload} />
  </>

  return <>
    <PageHead title={caller.data.name} description={callerId} breadcrumb={link(root + '/callers', '调用方')} status={<Status status={caller.data.status} />}
      actions={<>
        {permitted(capabilities, 'caller.edit') && <ConfirmAction title={caller.data.status === 'active' ? '停用调用方' : '启用调用方'}
          description={caller.data.status === 'active' ? '停用后，该调用方的令牌将无法发起新的调用。' : '已有的有效令牌恢复调用权限。'}
          confirmLabel={caller.data.status === 'active' ? '确认停用' : '确认启用'} pendingLabel="正在提交…" disabled={!!action}
          action={async () => {
            await admin(path, { method: 'PATCH', csrf, body: { status: caller.data?.status === 'active' ? 'disabled' : 'active' } })
            caller.reload()
          }}>{caller.data.status === 'active' ? '停用调用方' : '启用调用方'}</ConfirmAction>}
        {permitted(capabilities, 'caller.delete') && <ConfirmAction title="删除调用方" description="删除将收回该调用方的令牌及授权。"
          confirmLabel="确认删除" pendingLabel="正在删除…" disabled={!!action} danger
          action={async () => { await admin(path, { method: 'DELETE', csrf }); navigate(root + '/callers') }}>删除调用方</ConfirmAction>}
      </>} />
    <ErrorNotice error={error} />
    {success && <Success>{success}</Success>}
    <div className="bento">
      {permitted(capabilities, 'caller.edit') && <Card title="调用方信息" className="full-span">
        <form className="fields" onSubmit={event => {
          event.preventDefault()
          if (!name?.trim() || name.trim() === caller.data?.name || action) return
          void run('rename', async () => {
            await admin(path, { method: 'PATCH', csrf, body: { name: name?.trim() } })
            setName(undefined)
            caller.reload()
          }, '调用方名称已更新。')
        }}>
          <TextInput label="调用方名称" value={name ?? caller.data.name} onChange={event => setName(event.target.value)} />
          <div className="actions"><Button type="submit" disabled={!!action || !name?.trim() || name.trim() === caller.data.name}>保存名称</Button></div>
        </form>
      </Card>}
      <Card title="访问令牌" className="primary-span">
        <ErrorNotice error={tokens.error} retry={tokens.reload} />
        {tokens.loading && <Loading />}
        {tokens.data && (tokens.data.length ? <TableScroll label="访问令牌列表"><table>
          <thead><tr><th scope="col">令牌标识</th><th scope="col">状态</th><th scope="col">签发时间</th><th scope="col">过期时间</th><th scope="col">操作</th></tr></thead>
          <tbody>{tokens.data.map(token => <tr key={token.tokenId}>
            <td><code>{token.tokenId}</code></td>
            <td><Status status={token.status} />{token.status === 'active' && new Date(token.expiresAt).getTime() - Date.now() <= 7 * day && <Badge tone="warning">请安排轮换</Badge>}</td>
            <td>{formatTime(token.createdAt)}</td>
            <td>{formatTime(token.expiresAt)}</td>
            <td>{token.status === 'active' && permitted(capabilities, 'caller.revokeToken') && <Button disabled={!!action} onClick={() => {
              if (!window.confirm('撤销令牌 ' + token.tokenId + '？使用该令牌的新请求与续页将被拒绝。')) return
              void run('revoke', async () => {
                await admin(path + '/tokens/' + encodeURIComponent(token.tokenId), { method: 'DELETE', csrf })
                if (issued?.tokenId === token.tokenId) setIssued(undefined)
                tokens.reload()
              }, '令牌已撤销。')
            }}>撤销</Button>}</td>
          </tr>)}</tbody>
        </table></TableScroll> : <Empty>该调用方还没有签发令牌。</Empty>)}
        {issued?.token && <div className="token-result" role="region" aria-label="一次性令牌">
          <div><strong>复制本次签发的令牌</strong><p>令牌仅在本次签发结果中显示。请保存在调用系统的凭据存储中。</p></div>
          <TextInput label="访问令牌明文" value={issued.token} readOnly autoComplete="off" />
          <div className="actions">
            <Button onClick={async () => {
              try { await navigator.clipboard.writeText(issued.token || ''); setCopied(true) }
              catch { setError(new Error('无法访问剪贴板，请在令牌字段中手动复制。')) }
            }}><Copy size={15} />{copied ? '已复制' : '复制令牌'}</Button>
            <Button onClick={() => setIssued(undefined)}>隐藏令牌</Button>
          </div>
        </div>}
      </Card>
      {permitted(capabilities, 'caller.issueToken') && <Card title="签发令牌" subtitle="默认有效期为 30 天，最长 90 天。" className="secondary-span">
        <form className="fields" onSubmit={event => {
          event.preventDefault()
          if (!remaining || remaining <= 0 || remaining > 90 * day || action) return
          void run('issue', async () => {
            const result = await admin<Token>(path + '/tokens', { method: 'POST', csrf, body: { expiresAt: expiryDate.toISOString() } })
            setIssued(result)
            setCopied(false)
            tokens.reload()
          }, '令牌已签发。')
        }}>
          <TextInput label="过期时间" type="datetime-local" required value={expiry} onChange={event => setExpiry(event.target.value)} />
          <div className="actions"><Button primary type="submit" disabled={!!action || !remaining || remaining <= 0 || remaining > 90 * day}><KeyRound size={16} />签发令牌</Button></div>
        </form>
      </Card>}
      {canGrant && <Card title="服务版本授权" className="primary-span">
        <ErrorNotice error={grants.error || ruleServices.error || dataServices.error} retry={() => { grants.reload(); ruleServices.reload(); dataServices.reload() }} />
        {grants.loading ? <Loading /> : grants.data?.length ? <TableScroll label="服务授权列表"><table>
          <thead><tr><th scope="col">服务</th><th scope="col">授权版本</th><th scope="col">操作</th></tr></thead>
          <tbody>{grants.data.map(grant => <tr key={grant.serviceType + '/' + grant.serviceCode}>
            <td>{grant.serviceType === 'ruleService' ? '规则服务' : '数据服务'} · <code>{grant.serviceCode}</code></td>
            <td>{grant.allowedVersions?.map(item => 'v' + item).join('、') || '所有可用版本'}</td>
            <td><Button disabled={!!action} onClick={() => {
              if (!window.confirm('撤销调用方对 ' + grant.serviceCode + ' 的服务授权？')) return
              void run('grant', async () => {
                await admin(path + '/grants/' + grant.serviceType + '/' + encodeURIComponent(grant.serviceCode), { method: 'DELETE', csrf })
                grants.reload()
              }, '服务授权已撤销。')
            }}>撤销</Button></td>
          </tr>)}</tbody>
        </table></TableScroll> : <p className="muted">还没有服务版本授权。</p>}
        <form className="fields spaced" onSubmit={event => {
          event.preventDefault()
          if (!serviceCode || action) return
          void run('grant', async () => {
            await admin(path + '/grants/' + serviceType + '/' + encodeURIComponent(serviceCode), {
              method: 'PUT', csrf, body: version ? { allowedVersions: [Number(version)] } : {},
            })
            grants.reload()
          }, '服务授权已保存。')
        }}>
          <div className="field-grid">
            <Select label="服务类型" value={serviceType} onChange={event => {
              setServiceType(event.target.value); setServiceCode(''); setVersion('')
            }}><option value="ruleService">规则服务</option><option value="dataService">数据服务</option></Select>
            <Select label="服务" required value={serviceCode} onChange={event => {
              setServiceCode(event.target.value); setVersion('')
            }}>
              <option value="">选择已发布服务</option>{[...new Set(serviceOptions.map(item => item.code))].map(code => <option key={code}>{code}</option>)}
            </Select>
            <Select label="授权版本" value={version} onChange={event => setVersion(event.target.value)} disabled={!serviceCode}>
              <option value="">所有可用版本</option>{scopedVersions.map(item => <option key={item.version} value={item.version}>v{item.version}</option>)}
            </Select>
          </div>
          <div className="actions"><Button type="submit" disabled={!serviceCode || !!action}><ShieldCheck size={16} />保存服务授权</Button></div>
        </form>
      </Card>}
      {canGrant && <Card title="表级数据授权" className="secondary-span">
        <ErrorNotice error={dataGrants.error || tables.error} retry={() => { dataGrants.reload(); tables.reload() }} />
        <InfoPairs rows={(dataGrants.data ?? []).map(grant => [
          tables.data?.find(table => table.tableId === grant.tableId)?.name ?? grant.tableId,
          <div className="actions"><Badge>{grant.organizationIds?.join('、') || '独立数据集'}</Badge><Button disabled={!!action} onClick={() => {
            if (!window.confirm('撤销调用方对 ' + grant.tableId + ' 的数据授权？')) return
            void run('data-grant', async () => {
              await admin(path + '/data-grants/' + encodeURIComponent(grant.tableId), { method: 'DELETE', csrf })
              dataGrants.reload()
            }, '表级授权已撤销。')
          }}>撤销</Button></div>,
        ])} />
        <form className="fields spaced" onSubmit={event => {
          event.preventDefault()
          if (!tableId || action) return
          void run('data-grant', async () => {
            await admin(path + '/data-grants/' + encodeURIComponent(tableId), {
              method: 'PUT', csrf, body: {
                organizationIds: organizations.split(/[,，]/).map(item => item.trim()).filter(Boolean),
                usableFieldIds: usable,
                readableFieldIds: readable,
              },
            })
            dataGrants.reload()
          }, '表级授权已保存。')
        }}>
          <Select label="结果表" required value={tableId} onChange={event => {
            const id = event.target.value
            const previous = dataGrants.data?.find(item => item.tableId === id)
            setTableId(id); setOrganizations(previous?.organizationIds?.join(', ') || '')
            setUsable(previous?.usableFieldIds ?? []); setReadable(previous?.readableFieldIds ?? [])
          }}><option value="">选择结果表</option>{tables.data?.map(table => <option key={table.tableId} value={table.tableId}>{table.name || table.tableId}</option>)}</Select>
          {selectedTable && <>
            <TextInput label="组织范围" placeholder="org_a" required={!!selectedTable.organizationFieldId} hint="使用逗号分隔已获准的组织编码"
              value={organizations} onChange={event => setOrganizations(event.target.value)} />
            <TableScroll label="列授权"><table className="grant-table">
              <thead><tr><th scope="col">字段</th><th scope="col">计算</th><th scope="col">读取</th></tr></thead>
              <tbody>{selectedTable.fields?.map(field => {
                const name = field.columnName || field.alias || field.fieldId
                return <tr key={field.fieldId}><td><code>{name}</code></td>
                  <td><input type="checkbox" aria-label={name + ' 可计算'} checked={usable.includes(field.fieldId)} onChange={event =>
                    setUsable(event.target.checked ? [...usable, field.fieldId] : usable.filter(item => item !== field.fieldId))} /></td>
                  <td><input type="checkbox" aria-label={name + ' 可读取'} checked={readable.includes(field.fieldId)} onChange={event =>
                    setReadable(event.target.checked ? [...readable, field.fieldId] : readable.filter(item => item !== field.fieldId))} /></td>
                </tr>
              })}</tbody>
            </table></TableScroll>
            <div className="actions"><Button type="submit" disabled={!!action}><ShieldCheck size={16} />保存数据授权</Button></div>
          </>}
        </form>
      </Card>}
      <ExternalCheck rules={ruleServices.data ?? []} data={dataServices.data ?? []} issued={issued?.token} />
    </div>
  </>
}

type CheckResponse = {
  requestId: string
  serviceVersion: number
  sections?: PreviewSection[]
}

function ExternalCheck({ rules, data, issued }: { rules: PublishedResource[]; data: PublishedResource[]; issued?: string }) {
  const [type, setType] = useState<ResourceType>('data-services')
  const [target, setTarget] = useState('')
  const [scene, setScene] = useState('')
  const [token, setToken] = useState('')
  const [sampleToken, setSampleToken] = useState(false)
  const [values, setValues] = useState<Record<string, string>>({})
  const [limit, setLimit] = useState(2)
  const [state, setState] = useState<{ result: CheckResponse; params: JsonObject; endpoint: string; limit: number; version: number }>()
  const [action, setAction] = useState('')
  const [error, setError] = useState<unknown>()
  const isRule = type === 'rule-services'
  const available = isRule ? rules : data
  const selected = available.find(item => item.code + ':' + item.version === target)
  const declarations = arrayValue<JsonObject>(selected?.config?.parameters)
  const sceneOptions = arrayValue<JsonObject>(selected?.config?.scenes)
  const params = makeParams(declarations, values, arrayValue<JsonObject>(selected?.config?.parameterConstraints))
  const actualToken = sampleToken ? issued : token.trim()

  async function run(operation: 'list' | 'rules' | 'query', previous?: PreviewSection) {
    if (!selected || !actualToken || action) return
    const topicCode = textValue(selected.config?.topicCode)
    const rulesPath = '/' + type + '/' + encodeURIComponent(selected.code) + '/scenes'
    const endpoint = operation === 'query' ? '/' + type + '/' + encodeURIComponent(selected.code) + '/topics/' + encodeURIComponent(topicCode) + '/query'
      : operation === 'rules' ? rulesPath + '/' + encodeURIComponent(scene) + '/rules' : rulesPath
    const queryParams = previous ? state?.params : params.params
    if (operation === 'query' && !queryParams) return
    setAction(operation)
    setError(undefined)
    if (!previous) setState(undefined)
    try {
      const result = await external<CheckResponse>(endpoint + '?serviceVersion=' + selected.version, {
        method: operation === 'list' ? 'GET' : 'POST',
        token: actualToken,
        body: operation === 'query'
          ? { params: queryParams, page: previous ? { sectionCode: previous.sectionCode, cursor: previous.nextCursor } : { limit } }
          : operation === 'rules' ? (queryParams ? { params: queryParams } : {}) : undefined,
      })
      setState(current => {
        if (previous && current?.result.sections) return {
          ...current,
          result: { ...result, sections: current.result.sections.map(item => result.sections?.find(section => section.sectionCode === item.sectionCode) ?? item) },
        }
        return { result, params: queryParams || {}, endpoint, limit, version: selected.version }
      })
    } catch (problem) {
      setError(problem)
    } finally {
      setAction('')
    }
  }

  return <Card title="验证对外调用" subtitle="使用调用方令牌请求已发布版本，检查实际返回的数据或公开规则。" className="full-span">
    <div className="fields">
      <div className="field-grid">
        <Select label="调用类型" disabled={!!action} value={type} onChange={event => {
          setType(event.target.value as ResourceType); setTarget(''); setScene(''); setState(undefined); setError(undefined)
        }}><option value="data-services">数据查询</option><option value="rule-services">规则读取</option></Select>
        <Select label="待验证服务版本" disabled={!!action} value={target} onChange={event => {
          setTarget(event.target.value); setScene(''); setState(undefined); setError(undefined)
        }}><option value="">选择已发布版本</option>{available.map(item => <option key={item.code + ':' + item.version} value={item.code + ':' + item.version}>{item.code} · v{item.version}</option>)}</Select>
      </div>
      {issued && <label className="check"><input type="checkbox" checked={sampleToken} onChange={event => setSampleToken(event.target.checked)} />使用本次签发的令牌</label>}
      {(!sampleToken || !issued) && <TextInput label="调用方令牌" type="password" value={token} autoComplete="off" onChange={event => { setToken(event.target.value); setSampleToken(false) }} />}
      {isRule && selected && <Select label="场景编码" value={scene} onChange={event => { setScene(event.target.value); setState(undefined) }} disabled={!!action}>
        <option value="">选择场景</option>{sceneOptions.map(binding => <option key={textValue(binding.sceneCode)}>{textValue(binding.sceneCode)}</option>)}
      </Select>}
      {selected && <ParameterInputs declarations={declarations} values={values} setValues={setValues} />}
      {!isRule && selected && <TextInput label="每章每页条数" type="number" min={1} max={200} value={Number.isNaN(limit) ? '' : limit} onChange={event => setLimit(event.target.valueAsNumber)} />}
      <div className="actions">
        {isRule && <Button disabled={!selected || !actualToken || !!action} onClick={() => void run('list')}>检索场景</Button>}
        <Button primary disabled={!selected || !actualToken || !!action || (isRule ? !scene : params.error !== undefined || !Number.isInteger(limit) || limit < 1 || limit > 200)}
          onClick={() => void run(isRule ? 'rules' : 'query')}><Play size={16} />{isRule ? '读取公开规则' : '查询数据'}</Button>
      </div>
    </div>
    {action && <Loading label="正在请求对外服务" />}
    <ErrorNotice error={error} />
    {state && <div className="preview-results">
      <div className="preview-summary"><Badge tone="success">服务 v{state.result.serviceVersion}</Badge><code>请求 ID {state.result.requestId}</code></div>
      {state.result.sections ? state.result.sections.map(section => <div className="preview-section" key={section.sectionCode}>
        <div className="inline-heading"><h3>{section.title || section.sectionCode}</h3><Badge>{section.sceneCode} · v{section.sceneVersion}</Badge></div>
        <ResultsTable section={section} label={section.title || '对外查询结果'} />
        {section.nextCursor && <Button disabled={!!action || !actualToken} onClick={() => void run('query', section)}>读取下一页</Button>}
      </div>) : <JsonView value={state.result as unknown as JsonObject} label="外部接口响应" />}
    </div>}
  </Card>
}
