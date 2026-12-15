import { Cable, Database, Layers3, Pencil, Plus, RefreshCw, Trash2 } from 'lucide-react'
import { createContext, useContext, useId, useMemo, useRef, useState } from 'react'
import { FixedQueryInputs, parseFixedQuery, queryInputLabel } from './FixedQueryInputs'
import { APIError, admin, adminPath, collect, ensureSourceDatasets, formatTime, listSourceDatasets, permitted, recordPath, type OracleProtocol, type Source, type SourceAuthType, type SourceConnectionTest, type SourceTable } from './api'
import { OwnerTransfer } from './WorkspaceAdmin'
import { ManagementMetrics } from './ManagementMetrics'
import { Badge, Button, Card, ConfirmAction, Empty, ErrorNotice, Guidance, InfoPairs, Loading, PageHead, SearchInput, Select, Status, Success, TableScroll, TextArea, TextInput, useLoad } from './ui'

import { databases, type DatabaseConnector } from './sourceDraft'

const HttpApiEnabled = createContext(false)

type Props = {
  httpApiEnabled: boolean
  base: string
  root: string
  sourceId?: string
  csrf: string
  capabilities: string[]
  haierIAMConfigured: boolean
  navigation?: React.ReactNode
  link: (href: string, label: string) => React.ReactNode
  navigate: (href: string, options?: { replace?: boolean }) => void
}

const authLabels: Record<SourceAuthType, string> = {
  none: '无鉴权',
  standard: '令牌 / API Key',
  haier_iam: '海尔 IAM',
}

const oracleProtocolLabels: Record<OracleProtocol, string> = {
  '': '默认（远程 TCPS，回环 TCP）',
  tcp: 'TCP',
  tcps: 'TCPS（TLS）',
}

const authHelp: Record<SourceAuthType, string> = {
  none: '适用于上游允许直接访问的接口。',
  standard: '将上游已签发的令牌或 API Key 放在指定请求头中。',
  haier_iam: '以当前登录用户身份访问上游接口。连接测试需部署环境已接入海尔 IAM 用户授权。',
}

function connectorName(connector: string) {
  if (connector === 'api') return 'HTTP API'
  return databases[connector as DatabaseConnector]?.label ?? connector
}

function connectionAddress(source: Source) {
  if (source.connectorType === 'api') return source.baseUrl || '—'
  if (!source.host) return '—'
  if (!source.port) return source.host
  const host = source.host.includes(':') && !source.host.startsWith('[') ? '[' + source.host + ']' : source.host
  return host + ':' + source.port
}

function sourceHref(root: string, id: string) {
  return root + '/sources/' + encodeURIComponent(id)
}

function sourcePermissions(source: Source, capabilities: string[]) {
  return source.capabilities ?? capabilities
}

function statusAction(source: Source) {
  return source.status === 'disabled' ? 'enable' : 'disable'
}

function sourceStatus(source: Source) {
  return source.status === 'active' ? 'enabled' : source.status
}

function HaierAuthorizationLink() {
  return <a className="button compact-button" href={adminPath + '/auth/haier/start'} target="_blank" rel="noopener">
    授权海尔 IAM（新标签页）
  </a>
}

function SourceTestError({ error, haierIAMConfigured }: { error: unknown; haierIAMConfigured: boolean }) {
  return <>
    <ErrorNotice error={error} />
    {haierIAMConfigured && error instanceof APIError && error.body.code === 'IAM_USER_AUTHORIZATION_REQUIRED' && <HaierAuthorizationLink />}
  </>
}

/** 统一为列表弹窗、独立创建页与编辑页提供服务端授权状态，仅服务端决定能否访问目标。 */
export function Sources(props: Props) {
  return <HttpApiEnabled.Provider value={props.httpApiEnabled}><SourceRoute {...props} /></HttpApiEnabled.Provider>
}

/** 按当前资源路径选择数据源页面。 */
function SourceRoute(props: Props) {
  if (props.sourceId === 'new') {
    return permitted(props.capabilities, 'source.create') ? <SourceCreate {...props} /> : <>
      <PageHead title="新增数据源" breadcrumb={props.link(props.root + '/sources', '数据源')} />
      <Card><Empty>当前账号无法新增数据源。</Empty></Card>
    </>
  }
  return props.sourceId ? <SourceDetail {...props} sourceId={props.sourceId} /> : <SourceList {...props} />
}

function sourceKey(source: Source) {
  return (source.scope || '') + '/' + source.sourceId
}

function SourceList({ base, root, csrf, capabilities, haierIAMConfigured, navigation, link, navigate }: Props) {
  const path = '/catalog/sources'
  const result = useLoad(signal => collect<Source>(path, signal), path)
  const [filter, setFilter] = useState('')
  const [feedback, setFeedback] = useState('')
  const [changes, setChanges] = useState<Record<string, Source | null>>({})
  const filterInput = useRef<HTMLInputElement>(null)
  const items = result.data?.map(source => Object.hasOwn(changes, sourceKey(source)) ? changes[sourceKey(source)] : source)
    .filter((source): source is Source => source !== null)
  const hasActions = items?.some(source => {
    const allowed = sourcePermissions(source, capabilities)
    return ['source.test', 'source.edit', 'source.delete', 'source.' + statusAction(source)].some(action => permitted(allowed, action))
  }) ?? false
  const term = filter.trim().toLowerCase()
  const matchesFilter = (source: Source) =>
    [source.name, source.sourceId, connectorName(source.connectorType), source.host, source.database, source.baseUrl]
      .some(value => value?.toLowerCase().includes(term))
  const hasMatches = items?.some(matchesFilter)

  return <>
    <PageHead title={navigation ? '资产管理' : '数据源'}
      actions={permitted(capabilities, 'source.create') && <CreateSourceDialog base={base} root={root} csrf={csrf}
        canTest={permitted(capabilities, 'source.test')} haierIAMConfigured={haierIAMConfigured}
        onCreated={created => navigate(sourceHref(root, created.sourceId))} />} />
    {navigation}
    <div className="card-stack">
      {items && <ManagementMetrics label="数据源概况" metrics={[
        { label: '数据源总数', value: items.length, icon: Layers3, tint: 'violet' },
        { label: '数据库连接', value: items.filter(source => Object.hasOwn(databases, source.connectorType)).length, icon: Database, tint: 'blue' },
        { label: 'API 连接', value: items.filter(source => source.connectorType === 'api').length, icon: Cable, tint: 'mint' },
      ]} />}
      <Card title={navigation ? '数据源' : undefined} actions={<SearchInput label="筛选数据源" ref={filterInput}
        placeholder="按名称、类型或地址筛选" value={filter} onChange={event => {
          setFilter(event.target.value)
          setFeedback('')
        }} />}>
        {feedback && <Success>{feedback}</Success>}
        {result.loading && <Loading />}
        <ErrorNotice error={result.error} retry={result.reload} />
        {!!items?.length && <div hidden={!hasMatches}><TableScroll label="数据源列表"><table className="management-list-table source-list-table">
          <thead><tr>
            <th scope="col">数据源</th><th scope="col">类型</th><th scope="col">连接地址</th>
            <th scope="col">启用状态</th><th scope="col">最近测试</th>{hasActions && <th scope="col">操作</th>}
          </tr></thead>
          <tbody>{items.map(source => <SourceRow key={sourceKey(source)} source={source} base={source.scope ? recordPath(source.scope) : base} root={source.scope ? recordPath(source.scope) : root} csrf={csrf} haierIAMConfigured={haierIAMConfigured}
            link={link} hidden={!matchesFilter(source)} hasActions={hasActions} allowed={sourcePermissions(source, capabilities)}
            onTestStart={() => setFeedback('')}
            onUpdate={(updated, message) => {
              setChanges(current => ({ ...current, [sourceKey(source)]: { ...updated, scope: source.scope } }))
              if (message) {
                setFeedback(message)
                if (!matchesFilter(updated)) filterInput.current?.focus()
              }
            }}
            onDelete={() => {
              setChanges(current => ({ ...current, [sourceKey(source)]: null }))
              setFeedback('已删除「' + source.name + '」。')
              requestAnimationFrame(() => filterInput.current?.focus())
            }} />)}</tbody>
        </table></TableScroll></div>}
        {items && !hasMatches && <Empty>{term ? '没有符合当前筛选条件的数据源。' : '还没有数据源。'}</Empty>}
      </Card>
    </div>
  </>
}

function SourceRow({ source, base, root, csrf, haierIAMConfigured, link, hidden, hasActions, allowed, onTestStart, onUpdate, onDelete }: Pick<Props, 'base' | 'root' | 'csrf' | 'haierIAMConfigured' | 'link'> & {
  source: Source
  hidden: boolean
  hasActions: boolean
  allowed: string[]
  onTestStart: () => void
  onUpdate: (source: Source, message?: string) => void
  onDelete: () => void
}) {
  const path = sourceHref(base, source.sourceId)
  const canTest = permitted(allowed, 'source.test')
  const { testing, error, test, clearError } = useSourceTest(path, csrf, check => onUpdate({ ...source, lastTest: check }))
  const api = source.connectorType === 'api'

  return <tr hidden={hidden}>
    <th scope="row" className="management-description"><div className="item-name"><span className="item-icon" data-connector={api ? 'api' : 'database'} aria-hidden="true">{api ? <Cable size={17} /> : <Database size={17} />}</span><div>
      {link(sourceHref(root, source.sourceId), source.name)}<code className="subline">{source.sourceId}</code>
    </div></div></th>
    <td data-label="类型"><div className="field-legend"><Badge>{connectorName(source.connectorType)}</Badge></div></td>
    <td data-label="连接地址" className="source-address"><code>{connectionAddress(source)}</code>{source.database && <small className="subline">{source.database}</small>}</td>
    <td data-label="启用状态"><Status status={sourceStatus(source)} /></td>
    <td data-label="最近测试"><div aria-live="polite"><Status status={testing ? 'testing' : source.lastTest?.status} />
      {!testing && source.lastTest?.testedAt && <small className="subline management-date">{formatTime(source.lastTest.testedAt)}</small>}
      {!testing && !error && source.lastTest?.message && <small className="subline source-test-error">{source.lastTest.message}</small>}
    </div>
      {!!error && <div className="source-test-error"><SourceTestError error={error} haierIAMConfigured={haierIAMConfigured} /></div>}
    </td>
    {hasActions && <td className="row-actions"><div className="actions management-table-actions">
      <span className="management-link-actions" style={{ whiteSpace: 'nowrap' }}>{link(sourceHref(root, source.sourceId), '查看数据集')}</span>
      {permitted(allowed, 'source.edit') && <EditSource source={source} base={base} csrf={csrf} canTest={canTest} haierIAMConfigured={haierIAMConfigured} disabled={testing} compact
        onSavedTest={check => { clearError(); onUpdate({ ...source, lastTest: check }) }}
        onSave={updated => { clearError(); onUpdate(updated, '已保存「' + updated.name + '」的连接配置。') }} />}
      {canTest && <Button className="compact-button" busy={testing} aria-label={'测试连接 ' + source.name + '（' + source.sourceId + '）'}
        onClick={() => { onTestStart(); void test() }}>{!testing && <Cable size={16} aria-hidden="true" />}{testing ? '测试中…' : '测试'}</Button>}
      {permitted(allowed, 'source.' + statusAction(source)) && <ChangeSourceStatus source={source} path={path} csrf={csrf} disabled={testing} compact
        onUpdate={updated => onUpdate(updated, '「' + updated.name + '」已' + (updated.status === 'disabled' ? '停用。' : '启用。'))} />}
      {permitted(allowed, 'source.delete') && <DeleteSource source={source} path={path} csrf={csrf} disabled={testing} compact onDelete={onDelete} />}
    </div></td>}
  </tr>
}

type ConnectionFields = {
  code: string
  name: string
  connectorType: string
  host: string
  port: string
  database: string
  username: string
  password: string
  schema: string
  oracleProtocol: OracleProtocol
  baseUrl: string
  queryParams?: string
  authType: SourceAuthType
  authHeader: string
  authPrefix: string
  token: string
  recordsPath: string
  headers: string
  testPath: string
}

type ConnectionFieldProps = {
  fields: ConnectionFields
  change: (updates: Partial<ConnectionFields>) => void
  fieldPath?: string
  readOnly: boolean
}

function decodeQueryForDisplay(raw: string): string {
  if (!raw || !raw.includes('%')) return raw
  return raw.split('&').map(part => {
    const eq = part.indexOf('=')
    if (eq < 0) {
      try { return decodeURIComponent(part.replaceAll('+', ' ')) } catch { return part }
    }
    const k = part.slice(0, eq)
    const v = part.slice(eq + 1)
    try {
      return decodeURIComponent(k.replaceAll('+', ' ')) + '=' + decodeURIComponent(v.replaceAll('+', ' '))
    } catch {
      return part
    }
  }).join('&')
}

/** 新连接只提供本机已配置的业务实例。切换类型时清空凭据，避免带入上一实例的密码。 */
function sharedDatabaseFields(connectorType: DatabaseConnector) {
  const oracle = connectorType === 'oracle'
  return {
    connectorType, host: 'mock-' + connectorType, port: databases[connectorType].port,
    database: oracle ? 'FREEPDB1' : 'mock_data', username: oracle ? 'MOCK_APP' : 'mock_app',
    schema: oracle ? 'MOCK_APP' : '', oracleProtocol: (oracle ? 'tcp' : '') as OracleProtocol, password: '',
  }
}

/** 编辑保留已登记的连接信息，新增从共用 Oracle 开始。 */
function initialFields(source?: Source): ConnectionFields {
  const defaults = sharedDatabaseFields('oracle')
  return {
    code: source?.sourceId ?? '',
    name: source?.name ?? '',
    connectorType: source ? source.connectorType ?? '' : defaults.connectorType,
    host: source ? source.host ?? '' : defaults.host,
    port: source ? String(source.port || '') : defaults.port,
    database: source ? source.database ?? '' : defaults.database,
    username: source ? source.username ?? '' : defaults.username,
    password: '',
    schema: source ? source.schema ?? '' : defaults.schema,
    oracleProtocol: source ? source.oracleProtocol ?? '' : defaults.oracleProtocol,
    baseUrl: source?.baseUrl ?? '',
    authType: source?.authType ?? 'none',
    authHeader: source?.authType === 'standard' ? source.authHeader ?? '' : '',
    authPrefix: source?.authType === 'standard' ? source.authPrefix ?? '' : '',
    token: '',
    recordsPath: source?.recordsPath ?? '',
    headers: '',
    testPath: source?.options?.testPath ?? '',
  }
}

function validPort(input: string) {
  return /^\d+$/.test(input) && Number(input) >= 1 && Number(input) <= 65535
}

function validBaseURL(input: string) {
  try {
    const url = new URL(input)
    return /^https?:\/\//i.test(input) && !/[\s?#]/.test(input) && !url.username && !url.password
  } catch {
    return false
  }
}

function databasePayload(fields: ConnectionFields) {
  return {
    connectorType: fields.connectorType,
    host: fields.host.trim(),
    port: Number(fields.port),
    database: fields.database.trim(),
    username: fields.username.trim(),
    schema: fields.connectorType === 'oracle' ? fields.schema.trim() : '',
    ...(fields.connectorType === 'oracle' && { oracleProtocol: fields.oracleProtocol }),
  }
}

function apiAddress(fields: ConnectionFields) {
  const baseUrl = fields.baseUrl.trim()
  const separator = baseUrl.indexOf('?')
  if (fields.authType === 'haier_iam' || separator < 0 || baseUrl.includes('#')) return { baseUrl, queryParams: fields.queryParams }
  return { baseUrl: baseUrl.slice(0, separator), queryParams: baseUrl.slice(separator + 1) }
}

function apiPayload(fields: ConnectionFields) {
  return {
    connectorType: fields.connectorType,
    baseUrl: apiAddress(fields).baseUrl,
    authType: fields.authType,
    ...(fields.authType === 'standard' && { authHeader: fields.authHeader.trim(), authPrefix: fields.authPrefix.trim() }),
    recordsPath: fields.recordsPath.trim(),
    options: { testPath: fields.testPath.trim() },
  }
}

function parseHeaders(input: string): { valid: boolean; value?: Record<string, string> } {
  if (!input.trim()) return { valid: true }
  try {
    const value: unknown = JSON.parse(input)
    if (value && typeof value === 'object' && !Array.isArray(value) && Object.values(value).every(entry => typeof entry === 'string')) {
      return { valid: true, value: value as Record<string, string> }
    }
  } catch {
    // Invalid input is reported beside the field.
  }
  return { valid: false }
}

function ConnectionForm({ source, base, csrf, canTest, haierIAMConfigured, onSave, onCancel, onBusy, onSavedTest }: {
  source?: Source
  base: string
  csrf: string
  canTest: boolean
  haierIAMConfigured: boolean
  onSave: (source: Source) => void
  onCancel: () => void
  onBusy?: (busy: boolean) => void
  onSavedTest?: (check: SourceConnectionTest) => void
}) {
  const [fields, setFields] = useState(() => initialFields(source))
  const [action, setAction] = useState<'test' | 'save'>()
  const [error, setError] = useState<unknown>()
  const [check, setCheck] = useState<SourceConnectionTest>()
  const [testFailedOnSave, setTestFailedOnSave] = useState(false)
  const customCode = fields.code.trim()
  const codeInvalid = !source && !!customCode && !/^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$/.test(customCode)
  const name = fields.name.trim()
  const nameTooLong = Array.from(name).length > 100
  const api = fields.connectorType === 'api'
  const endpointsEnabled = useContext(HttpApiEnabled)
  const lockedApi = api && !endpointsEnabled
  const initial = initialFields(source)
  const address = apiAddress(fields)
  const savedPath = source ? sourceHref(base, source.sourceId) : undefined
  const baseChanged = !!source && address.baseUrl !== initial.baseUrl
  // Editing a source shows the fixed query parameters that were saved (URL-decoded for readability).
  const savedQuery = useLoad(signal => source?.connectorType === 'api' && source.queryParamsConfigured && savedPath
    ? admin<{ queryParams?: string }>(savedPath + '/query-parameters', { signal })
    : Promise.resolve({ queryParams: '' }), savedPath ?? '')
  const savedQueryText = useMemo(() => decodeQueryForDisplay(savedQuery.data?.queryParams ?? ''), [savedQuery.data?.queryParams])
  const retainQuery = !!source && !baseChanged && address.queryParams === undefined
  const queryText = address.queryParams ?? (retainQuery && !baseChanged ? savedQueryText : undefined)
  const draftQuery = useMemo(() => parseFixedQuery(queryText), [queryText])
  const settings = api ? apiPayload(fields) : databasePayload(fields)
  const connectionChanged = !!source && JSON.stringify(settings) !== JSON.stringify(api ? apiPayload(initial) : databasePayload(initial))
  const settingsChanged = connectionChanged
  const headers = parseHeaders(fields.headers)
  const needsToken = fields.authType === 'standard'
  const tokenConfigured = source?.authType === 'standard' && source.credentialConfigured === true
  const token = needsToken ? fields.token : ''
  const secret = api ? token : fields.password
  const secretTooLong = new TextEncoder().encode(secret).length > 4096
  const secretsChanged = !!secret || (api && (headers.value !== undefined || address.queryParams !== undefined))
  const secretRequired = api ? needsToken && (!tokenConfigured || baseChanged) : !source || settingsChanged
  const secretPayload = api ? { token: token || undefined, headers: headers.value, queryParams: address.queryParams } : { password: fields.password }
  const ready = api
    ? validBaseURL(address.baseUrl) && headers.valid && !draftQuery.error
    : !!fields.host.trim() && !!fields.database.trim() && !!fields.username.trim() && validPort(fields.port)
  const sourcesPath = base + '/sources'
  const savedTestPath = savedPath && !connectionChanged && !secretsChanged && headers.valid ? savedPath + '/test' : undefined
  const readyToTest = !lockedApi && (!!savedTestPath || (ready && !secretTooLong && (!secretRequired || !!secret)))
  const writeConnection = !source || settingsChanged || secretsChanged
  const canSave = !lockedApi && !!name && !nameTooLong && !codeInvalid && (writeConnection || name !== source?.name)
    && (!api || headers.valid) && (!writeConnection || ready && !secretTooLong && (!secretRequired || !!secret))
  const fieldPath = error instanceof APIError ? error.body.field : undefined

  function change(updates: Partial<ConnectionFields>) {
    setFields(current => ({ ...current, ...updates }))
    setError(undefined)
    setTestFailedOnSave(false)
    if (!('name' in updates) && !('code' in updates)) setCheck(undefined)
  }

  function begin(kind: 'test' | 'save') {
    setAction(kind)
    onBusy?.(true)
    setError(undefined)
  }

  function finish() {
    setAction(undefined)
    onBusy?.(false)
  }

  async function save(skipAutoTest = false) {
    if (action || !canSave) return
    begin('save')
    try {
      if (!skipAutoTest && writeConnection && canTest && check?.status !== 'passed' && (!api || fields.authType !== 'haier_iam')) {
        const testEndpoint = savedPath ? savedPath + '/test' : sourcesPath + '/test'
        const precheck = await admin<SourceConnectionTest>(testEndpoint, {
          method: 'POST', csrf, body: savedTestPath ? {} : { ...settings, ...secretPayload },
        })
        if (precheck.status === 'failed') {
          setTestFailedOnSave(true)
          throw new Error(testFailure(precheck))
        }
        setCheck(precheck)
      }
      const codeField = !source && customCode ? { code: customCode } : {}
      const body = writeConnection ? { ...codeField, name, ...settings, ...secretPayload } : { name }
      let saved = await admin<Source>(savedPath ?? sourcesPath, { method: source ? 'PATCH' : 'POST', csrf, body })
      if (!source && !skipAutoTest && canTest && (!api || fields.authType !== 'haier_iam')) {
        const persistedTest = await admin<SourceConnectionTest>(
          sourcesPath + '/' + encodeURIComponent(saved.sourceId) + '/test',
          { method: 'POST', csrf, body: {} },
        ).catch(() => undefined)
        if (persistedTest) saved = { ...saved, lastTest: persistedTest }
      }
      setFields(current => ({ ...current, password: '', token: '', headers: '', queryParams: undefined }))
      onSave(saved)
    } catch (problem) {
      setError(problem)
    } finally {
      finish()
    }
  }

  async function test() {
    if (action || !canTest || !readyToTest) return
    begin('test')
    setCheck(undefined)
    setTestFailedOnSave(false)
    try {
      const testEndpoint = savedPath ? savedPath + '/test' : sourcesPath + '/test'
      const result = await admin<SourceConnectionTest>(testEndpoint, {
        method: 'POST', csrf, body: savedTestPath ? {} : { ...settings, ...secretPayload },
      })
      if (savedTestPath) onSavedTest?.(result)
      if (result.status === 'failed') throw new Error(testFailure(result))
      setCheck(result)
    } catch (problem) {
      setError(problem)
    } finally {
      finish()
    }
  }

  const readOnly = !!action
  const fieldProps = { fields, change, fieldPath, readOnly }

  return <form className={source ? 'dialog-form' : 'fields'} autoComplete="off" aria-busy={!!action} onSubmit={event => { event.preventDefault(); void save(false) }}>
    <div className={source ? 'fields connection-fields dialog-body' : 'fields connection-fields'}>
      <div className="field-grid management-pair">
        <TextInput label="数据源名称" name="name" required value={fields.name} autoFocus={!!source} readOnly={!!action}
          aria-invalid={fieldPath === '/name' || nameTooLong} onChange={event => change({ name: event.target.value })}
          hint={nameTooLong ? '数据源名称最多 100 个字符。' : undefined} />
        <Select label="数据源类型" name="connectorType" value={fields.connectorType} disabled={readOnly || !!source} aria-invalid={fieldPath === '/connectorType'}
          onChange={event => {
            const connectorType = event.target.value
            // 切换协议时同时清除两侧的口令、令牌、请求头和查询参数，名称与编码保持不变。
            const reset = { ...initialFields(), code: fields.code, name: fields.name, queryParams: undefined }
            change(connectorType === 'api'
              ? { ...reset, connectorType, host: '', database: '', username: '', schema: '', port: '', oracleProtocol: '' }
              : { ...reset, ...sharedDatabaseFields(connectorType as DatabaseConnector) })
          }}>
          {fields.connectorType !== 'api' && !Object.hasOwn(databases, fields.connectorType) && <option value={fields.connectorType}>{connectorName(fields.connectorType)}</option>}
          {(!source || !api) && <optgroup label="数据库">{Object.entries(databases).filter(([value]) => !!source || value !== 'postgresql').map(([value, connector]) => <option value={value} key={value}>{connector.label}</option>)}</optgroup>}
          {(!source || api) && <option value="api">HTTP API</option>}
        </Select>
      </div>
      <TextInput label={source ? '数据源编码' : '数据源编码（选填）'} name="code" value={fields.code}
        readOnly={!!source || !!action} placeholder={source ? undefined : '留空自动生成，例如 erp_sales_db'}
        spellCheck={false} autoCapitalize="none" maxLength={64} aria-invalid={fieldPath === '/code' || codeInvalid}
        hint={codeInvalid ? '编码须以字母或数字开头，仅含字母、数字、下划线或连字符（最长 64 位）。'
          : source ? '数据源编码与类型在创建后固定不可修改。' : '选填语义化标识，创建后锁定不可修改；留空自动生成。'}
        onChange={event => change({ code: event.target.value })} />
      {lockedApi && <p role="status" className="guidance">HTTP API 暂未开通外部端点。可查看和填写配置，测试与保存需先授权接口基址。</p>}
      {api
        ? <APIConnectionFields {...fieldProps} source={source} baseChanged={baseChanged} validHeaders={headers.valid} haierIAMConfigured={haierIAMConfigured}
            queryInvalid={!!draftQuery.error} savedQueryText={queryText ?? ''}
            queryChoices={<FixedQueryInputs draft={draftQuery} disabled={readOnly}
              savedPath={retainQuery && source?.queryParamsConfigured ? savedPath : undefined} />}
            tokenConfigured={tokenConfigured} tokenRequired={secretRequired} tokenTooLong={secretTooLong} draftTest={false} />
        : <DatabaseConnectionFields {...fieldProps} source={source} passwordRequired={secretRequired}
            passwordTooLong={secretTooLong} settingsChanged={settingsChanged} />}
      <ErrorNotice error={error} />
      {testFailedOnSave && <Guidance tone="warning">
        <div className="control-row">
          <span>连接测试未通过，建议核对地址与凭据后再保存。如目标库暂未开放网络，也可强制保存配置。</span>
          <Button className="compact-button" disabled={!!action} onClick={() => void save(true)}>跳过测试直接保存</Button>
        </div>
      </Guidance>}
      {check && <Success>连接测试成功。{check.generatedTableId ? '已自动获取接口数据集，可在分析单元中直接选择。' : check.generateMessage ? '暂未自动识别接口数据集：' + check.generateMessage : api ? '' : '连接就绪，可在分析单元直接选用该库下所有表与视图。'}{testedRequest(check)}{check.testedAt && ' ' + formatTime(check.testedAt)}</Success>}
      {check && <GenerateNotes notes={check.generateNotes} />}
    </div>
    <div className={source ? 'dialog-actions connection-actions' : 'actions management-form-actions connection-actions'}>
      {canTest && <Button className="connection-test" busy={action === 'test'} disabled={!!action || !readyToTest} onClick={() => void test()}>
        {action !== 'test' && <Cable size={16} aria-hidden="true" />}{action === 'test' ? '正在测试…' : '测试连接'}</Button>}
      <Button disabled={!!action} onClick={onCancel}>取消</Button>
      <Button primary type="submit" busy={action === 'save'} disabled={!!action || !canSave}>{action === 'save' ? '正在测试并保存…' : source ? '保存' : '新增数据源'}</Button>
    </div>
  </form>
}

function DatabaseConnectionFields({ fields, change, fieldPath, readOnly, source, passwordRequired, passwordTooLong, settingsChanged }: ConnectionFieldProps & {
  source?: Source
  passwordRequired: boolean
  passwordTooLong: boolean
  settingsChanged: boolean
}) {
  const oracle = fields.connectorType === 'oracle'
  return <>
    <div className="field-grid management-connection-address">
      <TextInput label="主机" name="host" value={fields.host} readOnly={readOnly} required spellCheck={false} autoCapitalize="none"
        aria-invalid={fieldPath === '/host'} onChange={event => change({ host: event.target.value })} />
      <TextInput label="端口" name="port" type="number" value={fields.port} min={1} max={65535} readOnly={readOnly} required
        aria-invalid={fieldPath === '/port' || !!fields.port && !validPort(fields.port)} onChange={event => change({ port: event.target.value })} />
      <TextInput label={oracle ? '数据库（服务名）' : '数据库名称'} name="database" value={fields.database} readOnly={readOnly} required spellCheck={false} autoCapitalize="none"
        aria-invalid={fieldPath === '/database'} onChange={event => change({ database: event.target.value })} />
    </div>
    {oracle && <div className="field-grid management-pair">
      <Select label="连接协议" name="oracleProtocol" value={fields.oracleProtocol} disabled={readOnly} aria-invalid={fieldPath === '/oracleProtocol'}
        onChange={event => change({ oracleProtocol: event.target.value as OracleProtocol })}>
        {Object.entries(oracleProtocolLabels).map(([value, label]) => <option key={value} value={value}>{label}</option>)}
      </Select>
      <TextInput label="Schema（选填）" name="schema" value={fields.schema} readOnly={readOnly} spellCheck={false} autoCapitalize="none"
        aria-invalid={fieldPath === '/schema'} onChange={event => change({ schema: event.target.value })} />
    </div>}
    <div className="field-grid management-credentials">
      <TextInput label="用户名" name="username" value={fields.username} readOnly={readOnly} required spellCheck={false} autoCapitalize="none"
        aria-invalid={fieldPath === '/username'} onChange={event => change({ username: event.target.value })} />
      <TextInput label="密码" name="password" type="password" required={passwordRequired} autoComplete="new-password"
        value={fields.password} readOnly={readOnly} aria-invalid={fieldPath === '/password' || passwordTooLong} onChange={event => change({ password: event.target.value })}
        hint={passwordTooLong ? '密码最多 4096 字节。' : settingsChanged ? '连接参数已变更，请输入此连接的密码。'
          : source?.credentialConfigured ? '留空沿用已保存的密码。' : undefined} />
    </div>
  </>
}

function APIConnectionFields({ fields, change, fieldPath, readOnly, source, baseChanged, validHeaders, haierIAMConfigured, tokenConfigured, tokenRequired, tokenTooLong, draftTest, queryChoices, queryInvalid, savedQueryText }: ConnectionFieldProps & {
  source?: Source
  queryChoices: React.ReactNode
  queryInvalid: boolean
  savedQueryText: string
  baseChanged: boolean
  validHeaders: boolean
  haierIAMConfigured: boolean
  tokenConfigured: boolean
  tokenRequired: boolean
  tokenTooLong: boolean
  draftTest: boolean
}) {
  const authHelpId = useId()
  const canAuthorize = haierIAMConfigured && fields.authType === 'haier_iam'
  const address = apiAddress(fields)
  const savedQuery = source?.queryParamsConfigured && !baseChanged
  const tokenHint = tokenTooLong ? '令牌或 API Key 最多 4096 字节。'
    : tokenRequired && baseChanged ? 'Base URL 已变更，请输入新地址使用的凭据。'
    : tokenConfigured && draftTest && !fields.token ? '留空可沿用已保存的凭据。测试未保存的配置时，请重新输入。'
    : tokenConfigured ? '留空沿用已保存的凭据。' : '填写凭据值，前缀在上方单独填写。'
  const headersHint = !validHeaders ? '请输入 JSON 对象，所有请求头的值均须为字符串。'
    : source?.headersConfigured && baseChanged ? 'Base URL 已变更，留空保存将清除原请求头。'
    : source?.headersConfigured && draftTest && !fields.headers.trim() ? '留空保存会保留已配置的请求头。测试未保存配置时，请重新填写或输入 {}。'
    : source?.headersConfigured ? '留空沿用已配置的请求头。输入 {} 清除。'
    : '使用 JSON 对象填写公共请求头。'

  return <>
    <div className="field-grid management-pair">
      <TextInput label="Base URL" name="baseUrl" type="url" required value={fields.baseUrl} placeholder="https://api.example.com/v1"
        spellCheck={false} autoCapitalize="none" readOnly={readOnly} aria-invalid={fieldPath === '/baseUrl' || !!fields.baseUrl.trim() && !validBaseURL(address.baseUrl)}
        hint={fields.authType === 'haier_iam' ? '填写 IAM 账号信息接口地址。' : '远程接口使用 HTTPS。可粘贴带固定查询参数的完整 URL。'}
        onChange={event => change({ baseUrl: event.target.value })} onBlur={() => {
          if (address.baseUrl !== fields.baseUrl.trim()) change(address)
        }} />
      <Select label="鉴权方式" name="authType" value={fields.authType} disabled={readOnly} aria-invalid={fieldPath === '/authType'} aria-describedby={authHelpId}
        onChange={event => {
          const authType = event.target.value as SourceAuthType
          change({ authType, authHeader: authType === 'standard' ? 'Authorization' : '', authPrefix: authType === 'standard' ? 'Bearer' : '', token: '',
            queryParams: authType === 'haier_iam' ? undefined : fields.queryParams })
        }}>
        {Object.entries(authLabels).map(([value, label]) => <option value={value} key={value}>{label}</option>)}
      </Select>
    </div>
    <Guidance className="management-field-guidance">
      <div className="management-help-actions">
        <p id={authHelpId}>{canAuthorize
          ? '以当前登录用户身份访问上游接口。完成授权后，返回本页测试连接。'
          : authHelp[fields.authType]}</p>
        {canAuthorize && <HaierAuthorizationLink />}
      </div>
    </Guidance>
    {fields.authType === 'standard' && <>
      <div className="field-grid management-pair">
        <TextInput label="请求头名称" name="authHeader" value={fields.authHeader} readOnly={readOnly} spellCheck={false} placeholder="Authorization"
          aria-invalid={fieldPath === '/authHeader'} hint="默认使用 Authorization。API Key 请按接口文档填写，例如 X-API-Key。"
          onChange={event => change({ authHeader: event.target.value })} />
        <TextInput label="凭据前缀（选填）" name="authPrefix" value={fields.authPrefix} readOnly={readOnly} spellCheck={false}
          aria-invalid={fieldPath === '/authPrefix'} hint="Bearer 令牌填 Bearer。使用 X-API-Key 这类请求头时，通常留空。" onChange={event => change({ authPrefix: event.target.value })} />
      </div>
      <TextInput label="令牌 / API Key" name="token" type="password" value={fields.token} required={tokenRequired}
        autoComplete="new-password" readOnly={readOnly} aria-invalid={fieldPath === '/token' || tokenTooLong} hint={tokenHint}
        onChange={event => change({ token: event.target.value })} />
    </>}
    <div className="field-grid management-pair">
      <TextInput label="记录路径（选填）" name="recordsPath" value={fields.recordsPath} placeholder="data.records"
        readOnly={readOnly} spellCheck={false} aria-invalid={fieldPath === '/recordsPath'} hint="填写 JSON 中记录数组的路径，根数组使用 $。留空仅验证请求成功。"
        onChange={event => change({ recordsPath: event.target.value })} />
      <TextInput label="测试请求路径（选填）" name="testPath" value={fields.testPath} placeholder="health"
        readOnly={readOnly} spellCheck={false} aria-invalid={fieldPath === '/options/testPath'} hint="填 Base URL 下的相对路径。留空时直接向 Base URL 发起 GET 请求。"
        onChange={event => change({ testPath: event.target.value })} />
    </div>
    {fields.authType !== 'haier_iam' && <div className="fixed-query-parameters">
      <TextArea label="固定查询参数（选填）" name="queryParams" value={fields.queryParams ?? savedQueryText}
        placeholder="region=east&year=2026" rows={2}
        readOnly={readOnly} spellCheck={false} autoCapitalize="none" aria-invalid={fieldPath === '/queryParams' || queryInvalid}
        hint={savedQuery ? '已显示当前保存的参数（自动解码便于阅读），直接修改或清空后保存即可生效；测试连接会自动沿用未修改参数。'
          : '填写 URL 中 ? 后的内容。这些参数默认都可关联统一参数，未映射时使用这里的固定值。'}
        onChange={event => change({ queryParams: event.target.value })} />
      {queryChoices}
    </div>}
    <TextArea label="公共请求头（选填）" name="headers" value={fields.headers} placeholder={'{"Accept":"application/json"}'} rows={3}
      className="monospace" readOnly={readOnly} spellCheck={false} aria-invalid={fieldPath?.startsWith('/headers') || !validHeaders} hint={headersHint}
      onChange={event => change({ headers: event.target.value })} />
  </>
}

function CreateSourceDialog({ base, csrf, canTest, haierIAMConfigured, onCreated }: {
  base: string
  root: string
  csrf: string
  canTest: boolean
  haierIAMConfigured: boolean
  onCreated: (source: Source) => void
}) {
  const dialog = useRef<HTMLDialogElement>(null)
  const titleId = useId()
  const [open, setOpen] = useState(false)
  const [busy, setBusy] = useState(false)

  function close() {
    dialog.current?.close()
    setOpen(false)
  }

  return <>
    <Button primary aria-haspopup="dialog" onClick={() => {
      setOpen(true)
      dialog.current?.showModal()
    }}><Plus size={17} />新增数据源</Button>
    <dialog className="dialog dialog-panes management-form-dialog" ref={dialog} aria-labelledby={titleId}
      onClose={() => setOpen(false)} onCancel={event => { if (busy) event.preventDefault() }}>
      <h2 id={titleId}>新增数据源</h2>
      {open && <div className="dialog-body"><ConnectionForm base={base} csrf={csrf} canTest={canTest} haierIAMConfigured={haierIAMConfigured}
        onBusy={setBusy} onCancel={close} onSave={created => { close(); onCreated(created) }} /></div>}
    </dialog>
  </>
}

function SourceCreate({ base, root, csrf, capabilities, haierIAMConfigured, link, navigate }: Props) {
  return <>
    <PageHead title="新增数据源" breadcrumb={link('/sources', '数据源')} />
    <Card title="连接配置">
      <ConnectionForm base={base} csrf={csrf} canTest={permitted(capabilities, 'source.test')} haierIAMConfigured={haierIAMConfigured}
        onSave={source => navigate(sourceHref(root, source.sourceId), { replace: true })} onCancel={() => navigate(root + '/sources')} />
    </Card>
  </>
}

function EditSource({ source, base, csrf, canTest, haierIAMConfigured, disabled, compact, onSave, onSavedTest }: {
  source: Source
  base: string
  csrf: string
  canTest: boolean
  haierIAMConfigured: boolean
  disabled?: boolean
  compact?: boolean
  onSave: (source: Source) => void
  onSavedTest: (check: SourceConnectionTest) => void
}) {
  const dialog = useRef<HTMLDialogElement>(null)
  const savedCheck = useRef<SourceConnectionTest>(undefined)
  const titleId = useId()
  const [open, setOpen] = useState(false)
  const [busy, setBusy] = useState(false)

  function close() {
    dialog.current?.close()
    setOpen(false)
  }

  return <>
    <Button disabled={disabled} className={compact ? 'compact-button' : undefined} aria-haspopup="dialog"
      aria-label={compact ? '编辑数据源 ' + source.name + '（' + source.sourceId + '）' : undefined} onClick={() => {
        setOpen(true)
        dialog.current?.showModal()
      }}><Pencil size={16} />{compact ? '编辑' : '编辑数据源'}</Button>
    <dialog className="dialog dialog-panes management-form-dialog" ref={dialog} aria-labelledby={titleId} onClose={() => {
      setOpen(false)
      const check = savedCheck.current
      savedCheck.current = undefined
      if (check) onSavedTest(check)
    }}
      onCancel={event => { if (busy) event.preventDefault() }}>
      <h2 id={titleId}>编辑数据源</h2>
      {open && <ConnectionForm source={source} base={base} csrf={csrf} canTest={canTest} haierIAMConfigured={haierIAMConfigured} onBusy={setBusy} onCancel={close}
        onSavedTest={check => { savedCheck.current = check }}
        onSave={updated => { savedCheck.current = undefined; close(); onSave(updated) }} />}
    </dialog>
  </>
}

function DeleteSource({ source, path, csrf, disabled, compact, onDelete }: {
  source: Source
  path: string
  csrf: string
  disabled?: boolean
  compact?: boolean
  onDelete: () => void
}) {
  return <ConfirmAction title="删除数据源" confirmLabel="确认删除" pendingLabel="正在删除…" danger
    description={'将删除「' + source.name + '」在平台中的连接配置、已保存凭据，以及此连接登记且未被分析单元引用的结果表。删除后需重新录入连接配置。'}
    compact={compact} disabled={disabled}
    label={compact ? '删除数据源 ' + source.name + '（' + source.sourceId + '）' : undefined}
    action={async () => { await admin(path, { method: 'DELETE', csrf }); onDelete() }}>
    <Trash2 size={16} />{compact ? '删除' : '删除数据源'}
  </ConfirmAction>
}

function ChangeSourceStatus({ source, path, csrf, disabled, compact, onUpdate }: {
  source: Source
  path: string
  csrf: string
  disabled?: boolean
  compact?: boolean
  onUpdate: (source: Source) => void
}) {
  const action = statusAction(source)
  const enabled = action === 'enable'
  const label = enabled ? '启用' : '停用'
  return <ConfirmAction title={label + '数据源'}
    description={enabled ? '启用后，有权访问已登记结果表的分析单元可使用此数据源。' : '停用后，引用此数据源的分析单元和服务将暂停查数。'}
    confirmLabel={'确认' + label} pendingLabel="正在提交…" disabled={disabled} compact={compact}
    label={compact ? label + '数据源 ' + source.name + '（' + source.sourceId + '）' : undefined}
    action={async () => { onUpdate(await admin<Source>(path + '/' + action, { method: 'POST', csrf })) }}>
    {compact ? label : label + '数据源'}
  </ConfirmAction>
}

/**
 * 拼出连接测试实际发出的请求说明（端点及固定查询参数名称），附在测试结果文字后，
 * 让用户确认 Base URL、测试路径与固定查询参数是一起验证的。没有说明时返回空字符串。
 */
function testedRequest(check: SourceConnectionTest) {
  return check.request ? '本次请求：' + check.request + '。' : ''
}

/** 测试失败时的提示文字：后端失败原因加上本次实际请求，便于判断是哪部分配置出错。 */
function testFailure(check: SourceConnectionTest) {
  const message = check.message || '连接测试失败。'
  return message + (/[。.]$/.test(message) ? '' : '。') + testedRequest(check)
}

function useSourceTest(path: string, csrf: string, onResult: (check: SourceConnectionTest) => void) {
  const [testing, setTesting] = useState(false)
  const [error, setError] = useState<unknown>()

  async function test() {
    if (testing) return
    setTesting(true)
    setError(undefined)
    try {
      const check = await admin<SourceConnectionTest>(path + '/test', { method: 'POST', csrf, body: {} })
      onResult(check)
      if (check.status === 'failed') setError(new Error(testFailure(check)))
    } catch (problem) {
      setError(problem)
    } finally {
      setTesting(false)
    }
  }

  return { testing, error, test, clearError: () => setError(undefined) }
}

function connectionRows(source: Source): [string, React.ReactNode][] {
  const credential = source.credentialConfigured ? '已配置' : '未配置'
  const type: [string, string] = ['类型', connectorName(source.connectorType)]
  if (source.connectorType === 'api') {
    const apiRows: [string, string][] = []
    if (source.authType === 'standard') {
      apiRows.push(['请求头名称', source.authHeader || '—'], ['凭据前缀', source.authPrefix || '—'], ['令牌 / API Key', credential])
    }
    if (source.authType && source.authType !== 'haier_iam') {
      apiRows.push(['固定查询参数', source.queryParamsConfigured ? '已配置' : '未配置'])
      if (source.queryInputs?.length) apiRows.push(['可绑定入参', source.queryInputs.map(queryInputLabel).join('、')])
    }
    return [
      type,
      ['Base URL', source.baseUrl || '—'],
      ['鉴权方式', source.authType ? authLabels[source.authType] : '—'],
      ...apiRows,
      ['记录路径', source.recordsPath || '—'],
      ['公共请求头', source.headersConfigured ? '已配置' : '未配置'],
      ['测试请求路径', source.options?.testPath || '—'],
    ]
  }

  const rows: [string, React.ReactNode][] = [
    type,
    ['主机', source.host || '—'],
    ['端口', source.port || '—'],
    [source.connectorType === 'oracle' ? '数据库（服务名）' : '数据库名称', source.database || '—'],
    ['用户名', source.username || '—'],
  ]
  if (source.connectorType === 'oracle') {
    rows.push(['连接协议', source.host ? oracleProtocolLabels[source.oracleProtocol ?? ''] : '—'], ['Schema', source.schema || '—'])
  }
  rows.push(['凭据', credential])
  return rows
}

function SourceDetail({ base, root, sourceId, csrf, capabilities, haierIAMConfigured, link, navigate }: Props & { sourceId: string }) {
  const path = sourceHref(base, sourceId)
  const result = useLoad(signal => admin<Source>(path, { signal }), path)
  const [feedback, setFeedback] = useState('')
  const [notes, setNotes] = useState<string[]>()
  const [updated, setUpdated] = useState<Source>()
  const source = updated ?? result.data
  const allowed = source ? sourcePermissions(source, capabilities) : []
  const { testing, error, test, clearError } = useSourceTest(path, csrf, check => {
    if (source) setUpdated({ ...source, lastTest: check })
    setNotes(check.status !== 'failed' ? check.generateNotes : undefined)
    if (check.status !== 'failed') setFeedback((check.generatedTableId
      ? '连接测试成功，已自动获取接口数据集，可在分析单元的数据范围中直接选择。'
      : check.generateMessage ? '连接测试成功，但暂时无法自动获取接口数据集：' + check.generateMessage
      : source?.connectorType === 'api' ? '连接测试成功。' : '连接测试成功，可在分析单元的数据范围中直接选用该库下所有表与视图。') + testedRequest(check))
  })

  return <>
    <PageHead title={source?.name || '数据源详情'} description={sourceId} breadcrumb={link('/sources', '数据源')}
      status={source && <Status status={sourceStatus(source)} />}
      actions={source && <>
        {permitted(allowed, 'content.transfer') && <OwnerTransfer base={base} kind="sources" code={source.sourceId}
          ownerId={source.ownerId} csrf={csrf} disabled={testing} onTransfer={ownerId => setUpdated({ ...source, ownerId })} />}
        {permitted(allowed, 'source.edit') && <EditSource source={source} base={base} csrf={csrf} haierIAMConfigured={haierIAMConfigured} disabled={testing}
          canTest={permitted(allowed, 'source.test')} onSavedTest={check => {
            setUpdated({ ...source, lastTest: check })
            clearError()
            setFeedback('')
          }} onSave={saved => {
            setUpdated(saved)
            clearError()
            setFeedback('连接配置已保存。')
          }} />}
        {permitted(allowed, 'source.test') && <Button primary busy={testing} onClick={() => {
          setFeedback('')
          void test()
        }}>{!testing && <Cable size={17} aria-hidden="true" />}{testing ? '正在测试…' : '测试连接'}</Button>}
        {permitted(allowed, 'source.' + statusAction(source)) && <ChangeSourceStatus source={source} path={path} csrf={csrf} disabled={testing}
          onUpdate={saved => {
            setUpdated(saved)
            clearError()
            setFeedback(saved.status === 'disabled' ? '数据源已停用。' : '数据源已启用。')
          }} />}
        {permitted(allowed, 'source.delete') && <DeleteSource source={source} path={path} csrf={csrf} disabled={testing}
          onDelete={() => navigate(root + '/sources', { replace: true })} />}
      </>} />
    <SourceTestError error={error} haierIAMConfigured={haierIAMConfigured} />
    {feedback && <Success>{feedback}</Success>}
    <GenerateNotes notes={notes} />
    {result.loading && <Loading />}
    <ErrorNotice error={result.error} retry={result.reload} />
    {source && <div className="management-connection-detail">
      <Card title="连接状态" className="management-connection-summary">
        <div className="fields">
          <InfoPairs rows={[
            ['最近测试', <Status status={source.lastTest?.status} />],
            ['测试时间', formatTime(source.lastTest?.testedAt)],
            // 接口数据源列出最近一次测试实际请求的端点与固定查询参数名称。
            ...(source.lastTest?.request ? [['测试请求', <span style={{ overflowWrap: 'anywhere' }}>{source.lastTest.request}</span>] as [string, React.ReactNode]] : []),
            ['更新时间', formatTime(source.updatedAt)],
          ]} />
          {source.lastTest?.message && <Guidance tone={source.lastTest.status === 'failed' ? 'warning' : 'info'}>{source.lastTest.message}</Guidance>}
        </div>
      </Card>
      <Card title="连接配置" className="management-connection-summary">
        <InfoPairs rows={connectionRows(source)} />
      </Card>
      <SourceDatasetsCard base={base} root={root} csrf={csrf} source={source} link={link} revision={source.updatedAt || source.lastTest?.testedAt || ''} />
    </div>}
  </>
}

function SourceDatasetsCard({ base, root, csrf, source, link, revision }: {
  base: string
  root: string
  csrf: string
  source: Source
  link: (href: string, label: string) => React.ReactNode
  revision: string
}) {
  const [search, setSearch] = useState('')
  const [syncing, setSyncing] = useState(false)
  const [syncError, setSyncError] = useState<unknown>()
  const [syncFeedback, setSyncFeedback] = useState('')
  const [expandedSchemas, setExpandedSchemas] = useState<Record<string, SourceTable>>({})
  const [loadingSchemaKey, setLoadingSchemaKey] = useState('')
  const api = source.connectorType === 'api'
  const disabled = source.status === 'disabled'
  const datasets = useLoad(
    signal => disabled ? Promise.resolve([] as SourceTable[]) : listSourceDatasets(base, source.sourceId, '', signal),
    `${base}/sources/${source.sourceId}/datasets:${revision}:${disabled}`,
  )
  const term = search.trim().toLowerCase()
  const visible = datasets.data?.filter(item => !term || [item.name, item.schema, item.table, item.tableId].some(v => v?.toLowerCase().includes(term)))

  async function toggleDBSchema(ds: SourceTable) {
    const key = (ds.schema || '') + '.' + (ds.table || ds.tableId)
    if (expandedSchemas[key]) {
      setExpandedSchemas(curr => {
        const next = { ...curr }
        delete next[key]
        return next
      })
      return
    }
    if (ds.fields?.length) {
      setExpandedSchemas(curr => ({ ...curr, [key]: ds }))
      return
    }
    if (loadingSchemaKey || !ds.table) return
    setLoadingSchemaKey(key)
    setSyncError(undefined)
    try {
      const items = await ensureSourceDatasets(base, source.sourceId, csrf, {
        items: [{ schema: ds.schema ?? '', table: ds.table, name: ds.name }],
      })
      if (items[0]) setExpandedSchemas(curr => ({ ...curr, [key]: items[0] }))
    } catch (err) {
      setSyncError(err)
    } finally {
      setLoadingSchemaKey('')
    }
  }

  async function syncAPI() {
    if (syncing) return
    setSyncing(true)
    setSyncError(undefined)
    setSyncFeedback('')
    try {
      await ensureSourceDatasets(base, source.sourceId, csrf, { refresh: true })
      setSyncFeedback('已同步接口返回的数据集与字段结构。')
      datasets.reload()
    } catch (err) {
      setSyncError(err)
    } finally {
      setSyncing(false)
    }
  }

  return <Card title={api ? '接口数据集' : '可用数据集（表与视图）'} className="full-span"
    subtitle={api ? '添加或保存接口后自动识别数据集与字段，可在分析单元「数据范围」中直接选用。'
      : '连接就绪后自动发现该数据源下全部表与视图（含无主键宽表），在分析单元「数据范围」中选择即可使用。'}
    actions={<>
      {!api && !disabled && (datasets.data?.length ?? 0) > 5 && <SearchInput label="筛选数据集" placeholder="按表名或模式筛选"
        value={search} onChange={e => setSearch(e.target.value)} />}
      {api && !disabled && source.authType !== 'haier_iam' && <Button className="compact-button" busy={syncing} onClick={() => void syncAPI()}>
        {!syncing && <RefreshCw size={15} aria-hidden="true" />}{syncing ? '正在同步…' : '重新同步接口字段'}
      </Button>}
      {!disabled && <Button className="compact-button" onClick={datasets.reload}><RefreshCw size={15} aria-hidden="true" />刷新列表</Button>}
      {link(root + '/scenes/new', '前往新建分析单元')}
    </>}>
    {syncFeedback && <Success>{syncFeedback}</Success>}
    <ErrorNotice error={syncError ?? datasets.error} retry={datasets.reload} />
    {disabled && <Empty>数据源已停用，启用后可读取其下的数据集。</Empty>}
    {!disabled && datasets.loading && <Loading label={api ? '正在识别接口数据集' : '正在读取数据库表与视图目录'} />}
    {!disabled && visible && (visible.length > 0 ? (
      api ? <div className="fields">
        {visible.map(ds => <div key={ds.tableId || ds.name} className="fields">
          <p><strong>{ds.name || source.name}</strong> · 共 {ds.fields?.length ?? 0} 个字段</p>
          {!!ds.fields?.length && <TableScroll label="接口数据集字段"><table className="management-list-table">
            <thead><tr><th scope="col">字段名</th><th scope="col">别名</th><th scope="col">类型</th><th scope="col">样本取值</th></tr></thead>
            <tbody>{ds.fields.map(field => <tr key={field.fieldId}>
              <th scope="row"><code>{field.columnName || field.fieldId}</code></th>
              <td>{field.alias || field.columnName}</td>
              <td>{field.type}</td>
              <td className="management-description">{ds.sampleValues?.[field.fieldId]?.join('、') ?? '—'}</td>
            </tr>)}</tbody>
          </table></TableScroll>}
        </div>)}
      </div> : <TableScroll label="数据库数据集列表"><table className="management-list-table">
        <thead><tr><th scope="col">数据集名称</th><th scope="col">模式 / 来源</th><th scope="col">字段结构</th><th scope="col">状态</th></tr></thead>
        <tbody>{visible.map(ds => {
          const key = (ds.schema || '') + '.' + (ds.table || ds.tableId)
          const loaded = expandedSchemas[key]
          const fields = loaded?.fields ?? ds.fields
          return <tr key={key}>
            <th scope="row"><code>{ds.name || ds.table}</code></th>
            <td><code>{ds.schema ? `${ds.schema}.${ds.table}` : ds.table || ds.tableId}</code></td>
            <td className="management-description">
              <Button className="compact-button" busy={loadingSchemaKey === key} onClick={() => void toggleDBSchema(ds)}>
                {loaded ? '收起字段' : fields?.length ? `查看字段（${fields.length}）` : '查看字段结构'}
              </Button>
              {loaded && !!loaded.fields?.length && <div className="field-legend" style={{ marginTop: 6 }}>
                {loaded.fields.map(f => <Badge key={f.fieldId}><code>{f.columnName || f.fieldId}</code> · {f.type}</Badge>)}
              </div>}
            </td>
            <td><Badge tone="success">可直接选用</Badge></td>
          </tr>
        })}</tbody>
      </table></TableScroll>
    ) : !datasets.loading && !datasets.error && <Empty>{term ? '没有匹配的数据集。' : api ? '点击上方「重新同步接口字段」或「测试连接」获取接口数据集。' : '当前数据库下暂无可读取的表或视图。'}</Empty>)}
  </Card>
}

/**
 * GenerateNotes shows what automatic result-table registration left out
 * (arrays, deeper nesting) and which text fields deserve a business name, so
 * the user reviews the generated table instead of finding fields missing
 * later. It renders nothing when registration had nothing to report.
 */
function GenerateNotes({ notes }: { notes?: string[] }) {
  if (!notes?.length) return null
  return <Guidance className="generate-notes">
    <strong>结果表登记提示</strong>
    <ul>{notes.map(note => <li key={note}>{note}</li>)}</ul>
  </Guidance>
}
