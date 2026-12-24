import { Activity, Cable, ChevronRight, Power, Settings2, Table2, Database, Layers3, Pencil, Plus, RefreshCw, Trash2 } from 'lucide-react'
import { createContext, Fragment, useContext, useEffect, useId, useMemo, useRef, useState } from 'react'
import { FixedQueryInputs, businessQueryInputs, inputFormatLabels, parseFixedQuery, queryInputLabel } from './FixedQueryInputs'
import { APIError, admin, adminPath, collect, ensureSourceDatasets, formatTime, listSourceDatasets, permitted, recordPath, type BaseURLCheck, type OracleProtocol, type QueryInputFormats, type Source, type SourceAuthType, type SourceAuthIn, type BodyFormat, type TokenEndpoint, type SourceConnectionTest, type SourceMethod, type SourceTable } from './api'
import { OwnerTransfer } from './WorkspaceAdmin'
import { ManagementMetrics } from './ManagementMetrics'
import { ActionLabel, DialogHeading, Badge, Button, Card, HelpTip, ConfirmAction, Empty, ErrorNotice, Guidance, InfoPairs, Loading, PageHead, ProgressSpinner, SearchInput, Select, Status, Success, TableScroll, Tabs, TextArea, TextInput, useLoad } from './ui'

import { PagingFields, pagingSummary, type PagingDraft } from './PagingFields'
import { inspectAPIRequest } from './apiSourceDraft'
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
  link: (href: string, label: string) => React.ReactNode
  navigate: (href: string, options?: { replace?: boolean }) => void
}

const authLabels: Record<SourceAuthType, string> = {
  none: '无鉴权',
  standard: '令牌 / API Key',
  basic: 'HTTP Basic',
  token: '动态令牌（OAuth2 / 登录换取）',
  haier_iam: '海尔 IAM',
}

const authInLabels: Record<string, string> = { '': '请求头', header: '请求头', query: '查询参数', cookie: 'Cookie' }
const bodyFormatLabels: Record<string, string> = { '': 'JSON', json: 'JSON', form: '表单', xml: 'XML' }

const oracleProtocolLabels: Record<OracleProtocol, string> = {
  '': '默认（远程 TCPS，回环 TCP）',
  tcp: 'TCP',
  tcps: 'TCPS（TLS）',
}

const authHelp: Record<SourceAuthType, string> = {
  none: '适用于上游允许直接访问的接口。',
  standard: '将上游已签发的令牌或 API Key 放在请求头、查询参数或 Cookie 中。',
  basic: '以用户名和密码发送 Authorization: Basic 请求头。',
  token: '先请求令牌接口（如 OAuth2 client_credentials、账号密码登录），再携带取得的令牌取数；令牌按有效期缓存，失效时自动重取。',
  haier_iam: '以当前登录用户身份访问上游接口。连接测试需部署环境已接入海尔 IAM 用户授权。',
}

function connectorName(connector: string) {
  if (connector === 'api') return 'HTTP API'
  return databases[connector as DatabaseConnector]?.label ?? connector
}

/** 在路径分隔处提供换行机会，保留原地址便于复制。数据库地址单独处理 IPv6 和端口。 */
function connectionAddress(source: Source) {
  if (source.connectorType === 'api') {
    if (!source.baseUrl) return '—'
    const [origin, ...segments] = source.baseUrl.split(/(?<!\/)\/(?!\/)/)
    return <>{origin}{segments.map((segment, index) => <Fragment key={index}><wbr />/{segment}</Fragment>)}</>
  }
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

function SourceList({ base, root, csrf, capabilities, haierIAMConfigured, link, navigate }: Props) {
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
    [source.name, source.sourceId, connectorName(source.connectorType), source.host, source.database, source.baseUrl, source.method]
      .some(value => value?.toLowerCase().includes(term))
  const hasMatches = items?.some(matchesFilter)

  return <>
    <PageHead title="数据源管理"
      actions={permitted(capabilities, 'source.create') && <CreateSourceDialog base={base} root={root} csrf={csrf}
        canTest={permitted(capabilities, 'source.test')} haierIAMConfigured={haierIAMConfigured}
        onCreated={created => navigate(sourceHref(root, created.sourceId))} />} />
    <div className="card-stack">
      {result.loading && <Loading shape="metrics" label="正在读取数据源概况" />}
      {items && <ManagementMetrics label="数据源概况" distribution={{
        label: '启用状态', total: items.length, count: items.filter(source => sourceStatus(source) === 'enabled').length,
        included: '已启用', other: '未启用',
      }} metrics={[
        { label: '数据源总数', value: items.length, icon: Layers3, tint: 'blue' },
        { label: '数据库连接', value: items.filter(source => Object.hasOwn(databases, source.connectorType)).length, icon: Database, tint: 'violet' },
        { label: 'API 连接', value: items.filter(source => source.connectorType === 'api').length, icon: Cable, tint: 'mint' },
      ]} />}
      <Card icon={Database} title="数据源" actions={<SearchInput label="筛选数据源" ref={filterInput}
        placeholder="按名称、类型或地址筛选" value={filter} onChange={event => {
          setFilter(event.target.value)
          setFeedback('')
        }} />}>
        {feedback && <Success>{feedback}</Success>}
        {result.loading && <Loading shape="table" />}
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
        {items && !hasMatches && <Empty kind={term ? 'filter' : 'empty'}
          action={!term && link(root + '/datasets', '前往数据集目录')}>
          {term ? '没有符合当前筛选条件的数据源。' : '你还没有可管理的数据源。可在数据集目录使用已授权的数据，无需新增连接。'}
        </Empty>}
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
  const blocked = api && source.apiAuthorized === false

  return <tr hidden={hidden}>
    <th scope="row" className="management-description"><div className="item-name"><span className="item-icon" data-connector={source.connectorType} aria-hidden="true">{api ? <Cable size={17} /> : <Database size={17} />}</span><div>
      {link(sourceHref(root, source.sourceId), source.name)}<code className="subline">{source.sourceId}</code>
    </div></div></th>
    <td data-label="类型"><div className="field-legend"><Badge>{connectorName(source.connectorType)}</Badge>
      {api && <span className="api-method" data-method={source.method}>{source.method ?? 'GET'}</span>}</div></td>
    <td data-label="连接地址" className="source-address"><code>{connectionAddress(source)}</code>{source.database && <small className="subline">{source.database}</small>}</td>
    <td data-label="启用状态"><Status status={sourceStatus(source)} />{blocked && <small className="subline">基址未授权</small>}</td>
    <td data-label="最近测试" className="source-last-test"><div aria-live="polite"><Status status={testing ? 'testing' : source.lastTest?.status} />
      {!testing && source.lastTest?.testedAt && <small className="subline management-date">{formatTime(source.lastTest.testedAt)}</small>}
      {!testing && !error && source.lastTest?.message && <small className="subline source-test-error">{source.lastTest.message}</small>}
      {!testing && !error && (source.datasetMessage || source.lastTest?.generateMessage) &&
        <small className="subline source-test-error">{source.datasetMessage || source.lastTest?.generateMessage}</small>}
    </div>
      {!!error && <div className="source-test-error"><SourceTestError error={error} haierIAMConfigured={haierIAMConfigured} /></div>}
    </td>
    {hasActions && <td className="row-actions"><div className="actions management-table-actions">
      {canTest && <Button className="compact-button" busy={testing} disabled={blocked} aria-label={'测试连接 ' + source.name + '（' + source.sourceId + '）'}
        onClick={() => { onTestStart(); void test() }}>{!testing && <Cable size={16} aria-hidden="true" />}{testing ? '测试中…' : '测试'}</Button>}
      {permitted(allowed, 'source.edit') && <EditSource source={source} base={base} csrf={csrf} canTest={canTest} haierIAMConfigured={haierIAMConfigured} disabled={testing} compact
        onSavedTest={check => { clearError(); onUpdate({ ...source, lastTest: check }) }}
        onSave={updated => { clearError(); onUpdate(updated, '已保存「' + updated.name + '」的连接配置。') }} />}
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
  method: SourceMethod
  requestBody?: string
  queryParams?: string
  queryInputFormats: QueryInputFormats
  authType: SourceAuthType
  authHeader: string
  authPrefix: string
  authIn: SourceAuthIn
  authUsername: string
  tokenEndpoint: TokenEndpoint
  bodyFormat: BodyFormat
  token: string
  recordsPath: string
  headers: string
  testPath: string
  resultPath: string
  nextCursorPath: string
  cursorParameter: string
  pagination?: PagingDraft['pagination']
}

type ConnectionFieldProps = {
  fields: ConnectionFields
  change: (updates: Partial<ConnectionFields>) => void
  fieldPath?: string
  readOnly: boolean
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
    queryInputFormats: source?.queryInputFormats ?? {},
    method: source?.method ?? 'GET',
    requestBody: undefined,
    authType: source?.authType ?? 'none',
    authHeader: source?.authType === 'standard' || source?.authType === 'token' ? source.authHeader ?? '' : '',
    authPrefix: source?.authType === 'standard' || source?.authType === 'token' ? source.authPrefix ?? '' : '',
    authIn: source?.authIn ?? '',
    authUsername: source?.authUsername ?? '',
    tokenEndpoint: source?.tokenEndpoint ?? {},
    bodyFormat: source?.bodyFormat ?? '',
    token: '',
    recordsPath: source?.recordsPath ?? '',
    headers: '',
    testPath: source?.options?.testPath ?? '',
    resultPath: source?.options?.resultPath ?? '',
    nextCursorPath: source?.options?.nextCursorPath ?? '',
    cursorParameter: source?.options?.cursorParameter ?? '',
    pagination: source?.options?.pagination,
  }
}

function validPort(input: string) {
  return /^\d+$/.test(input) && Number(input) >= 1 && Number(input) <= 65535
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

/** 保留请求方式和路径用于识别配置变化，正文与其他加密字段单独提交。 */
function apiPayload(fields: ConnectionFields) {
  return {
    connectorType: fields.connectorType,
    baseUrl: apiAddress(fields).baseUrl,
    method: fields.method,
    authType: fields.authType,
    ...((fields.authType === 'standard' || fields.authType === 'token') && { authHeader: fields.authHeader.trim(), authPrefix: fields.authPrefix.trim() }),
    ...(fields.authType === 'standard' && { authIn: fields.authIn }),
    ...(fields.authType === 'basic' && { authUsername: fields.authUsername.trim() }),
    ...(fields.authType === 'token' && { tokenEndpoint: { ...fields.tokenEndpoint, url: fields.tokenEndpoint.url?.trim() } }),
    ...(fields.method === 'POST' && { bodyFormat: fields.bodyFormat }),
    recordsPath: fields.recordsPath.trim(),
    queryInputFormats: fields.queryInputFormats,
    options: {
      testPath: fields.testPath.trim(),
      ...(fields.authType !== 'haier_iam' && {
        resultPath: fields.resultPath.trim(),
        nextCursorPath: fields.nextCursorPath.trim(),
        cursorParameter: fields.cursorParameter.trim(),
        pagination: fields.pagination,
      }),
    },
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
  const [action, setAction] = useState<'test' | 'save' | 'probe'>()
  const [error, setError] = useState<unknown>()
  const [check, setCheck] = useState<SourceConnectionTest>()
  const [baseFailed, setBaseFailed] = useState(false)
  const [testFailedOnSave, setTestFailedOnSave] = useState(false)
  const customCode = fields.code.trim()
  const codeInvalid = !source && !!customCode && !/^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$/.test(customCode)
  const name = fields.name.trim()
  const nameTooLong = Array.from(name).length > 100
  const api = fields.connectorType === 'api'
  const endpointsEnabled = useContext(HttpApiEnabled)
  const initial = initialFields(source)
  const address = apiAddress(fields)
  const savedPath = source ? sourceHref(base, source.sourceId) : undefined
  const baseChanged = !!source && address.baseUrl !== initial.baseUrl
  const lockedApi = api && (!endpointsEnabled || !baseChanged && source?.apiAuthorized === false)
  const request = inspectAPIRequest(address.baseUrl, fields)
  // 保留服务端返回的 URL 编码，避免编辑其他参数时把 %26、%2B 或 %23 还原成分隔符。
  const savedQuery = useLoad(signal => source?.connectorType === 'api' && source.queryParamsConfigured && savedPath
    ? admin<{ queryParams?: string }>(savedPath + '/query-parameters', { signal })
    : Promise.resolve({ queryParams: '' }), savedPath ?? '')
  const savedQueryText = savedQuery.data?.queryParams ?? ''
  const retainQuery = !!source && !baseChanged && address.queryParams === undefined
  const queryText = address.queryParams ?? (retainQuery ? savedQueryText : '')
  const draftQuery = useMemo(() => parseFixedQuery(queryText), [queryText])
  // 删除或更换查询位置后丢弃对应的旧格式。编辑表单回填期间保留已有选择。
  const inputPaths = businessQueryInputs(draftQuery.parameters, fields.cursorParameter, fields.pagination?.sizeKey)
  const formats = retainQuery && !savedQuery.data ? fields.queryInputFormats
    : Object.fromEntries(Object.entries(fields.queryInputFormats).filter(([path])=>inputPaths.includes(path)))
  const settings = api ? apiPayload({...fields, queryInputFormats: formats}) : databasePayload(fields)
  const connectionChanged = !!source && JSON.stringify(settings) !== JSON.stringify(api ? apiPayload(initial) : databasePayload(initial))
  const settingsChanged = connectionChanged
  const headers = parseHeaders(fields.headers)
  // 令牌、Basic 密码与令牌请求内容都作为加密凭据保存。动态令牌更换令牌接口时须重新填写。
  const needsToken = fields.authType === 'standard' || fields.authType === 'basic' || fields.authType === 'token'
  const tokenConfigured = needsToken && source?.authType === fields.authType && source.credentialConfigured === true
    && (fields.authType !== 'token' || (source.tokenEndpoint?.url === fields.tokenEndpoint.url?.trim() && (source.tokenEndpoint?.format ?? 'form') === (fields.tokenEndpoint.format ?? 'form')))
  const token = needsToken ? fields.token : ''
  const secret = api ? token : fields.password
  const secretTooLong = new TextEncoder().encode(secret).length > (api && fields.authType === 'token' ? 16384 : 4096)
  const requestBody = fields.method === 'POST' ? fields.requestBody?.trim() : undefined
  const secretsChanged = !!secret || (api && (headers.value !== undefined || address.queryParams !== undefined || requestBody !== undefined))
  const secretRequired = api ? needsToken && (!tokenConfigured || baseChanged) : !source || settingsChanged
  const secretPayload = api ? { token: token || undefined, headers: headers.value, queryParams: address.queryParams, requestBody } : { password: fields.password }
  const ready = api
    ? request.ready && headers.valid && !draftQuery.error
    : !!fields.host.trim() && !!fields.database.trim() && !!fields.username.trim() && validPort(fields.port)
  const sourcesPath = base + '/sources'
  const savedTestPath = savedPath && !connectionChanged && !secretsChanged && headers.valid ? savedPath + '/test' : undefined
  const readyToTest = !lockedApi && !baseFailed && (!!savedTestPath || (ready && !secretTooLong && (!secretRequired || !!secret)))
  const writeConnection = !source || settingsChanged || secretsChanged
  const canSave = !lockedApi && !baseFailed && !!name && !nameTooLong && !codeInvalid && (writeConnection || name !== source?.name)
    && (!api || headers.valid) && (!writeConnection || ready && !secretTooLong && (!secretRequired || !!secret))
  const fieldPath = error instanceof APIError ? error.body.field : undefined

  function change(updates: Partial<ConnectionFields>) {
    setFields(current => ({ ...current, ...updates }))
    if ('connectorType' in updates || apiAddress({ ...fields, ...updates }).baseUrl !== address.baseUrl || updates.authType === 'haier_iam') {
      setBaseFailed(false)
    }
    setError(undefined)
    setTestFailedOnSave(false)
    if (!('name' in updates) && !('code' in updates)) setCheck(undefined)
  }

  function begin(kind: 'test' | 'save' | 'probe') {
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
      // 保存后会自动发现并验证数据集。POST 不再为刷新测试时间额外重复提交一次。
      if (!source && !skipAutoTest && canTest && (!api || fields.authType !== 'haier_iam' && fields.method === 'GET')) {
        const persistedTest = await admin<SourceConnectionTest>(
          sourcesPath + '/' + encodeURIComponent(saved.sourceId) + '/test',
          { method: 'POST', csrf, body: {} },
        ).catch(() => undefined)
        if (persistedTest) saved = { ...saved, lastTest: persistedTest }
      }
      setFields(current => ({ ...current, password: '', token: '', headers: '', queryParams: undefined, requestBody: undefined }))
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

  // 新增与编辑共用可独立滚动的正文。独立页面仍让表单随文档滚动。
  const inDialog = !!onBusy
  return <form className={inDialog ? 'dialog-form' : 'fields'} autoComplete="off" aria-busy={!!action} onSubmit={event => { event.preventDefault(); void save(false) }}>
    <div className={inDialog ? 'fields connection-fields dialog-body' : 'fields connection-fields'}>
      <section className="fields connection-identity">
      <h3>基本信息</h3>
      <div className="field-grid management-pair connection-identity-grid">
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
          {/* 类型数量少，直接平铺类型值，不再分组。 */}
          {(!source || !api) && Object.entries(databases).filter(([value]) => !!source || value !== 'postgresql').map(([value, connector]) => <option value={value} key={value}>{connector.label}</option>)}
          {(!source || api) && <option value="api">HTTP API</option>}
        </Select>
      <TextInput label="数据源编码" name="code" value={fields.code}
        readOnly={!!source || !!action} placeholder={source ? undefined : '留空自动生成，例如 erp_sales_db'}
        spellCheck={false} autoCapitalize="none" maxLength={64} aria-invalid={fieldPath === '/code' || codeInvalid}
        hint={codeInvalid ? '编码须以字母或数字开头，仅含字母、数字、下划线或连字符（最长 64 位）。'
          : source ? '编码与类型创建后不可修改。' : '创建后锁定，留空自动生成。'}
        onChange={event => change({ code: event.target.value })} />
      </div>
      </section>
      <section className="fields connection-settings">
      <h3>{api ? '请求与认证' : '连接与凭据'}</h3>
      {lockedApi && <Guidance tone="warning"><p role="status">{endpointsEnabled ? '此接口基址尚未授权。' : 'HTTP API 暂未开通外部端点。'}可填写并预览请求配置。请联系管理员授权不含查询参数的完整 Base URL 后再测试或保存。</p></Guidance>}
      {api
        ? <APIConnectionFields {...fieldProps} source={source} baseChanged={baseChanged} validHeaders={headers.valid} haierIAMConfigured={haierIAMConfigured}
            probe={canTest && fields.authType !== 'haier_iam' && <BaseURLProbe key={address.baseUrl}
              base={base} csrf={csrf} baseUrl={address.baseUrl} disabled={readOnly || lockedApi || !!request.issues.baseUrl}
              onFailure={setBaseFailed}
              onBusy={busy => busy ? begin('probe') : finish()} />}
            request={request} queryInvalid={!!draftQuery.error} savedQueryText={queryText}
            queryChoices={retainQuery && source?.queryParamsConfigured && !savedQuery.data
              ? savedQuery.error ? <ErrorNotice error={savedQuery.error} retry={savedQuery.reload} /> : <Loading label="正在读取固定查询参数" />
              : <FixedQueryInputs draft={draftQuery} disabled={readOnly} paths={inputPaths} formats={formats}
                  change={queryInputFormats=>change({queryInputFormats})} />}
            tokenConfigured={tokenConfigured} tokenRequired={secretRequired} tokenTooLong={secretTooLong} />
        : <DatabaseConnectionFields {...fieldProps} source={source} passwordRequired={secretRequired}
            passwordTooLong={secretTooLong} settingsChanged={settingsChanged} />}
      </section>
      <ErrorNotice error={error} />
      {testFailedOnSave && <Guidance tone="warning">
        <div className="control-row">
          <span>{api ? '业务请求测试未通过，请核对请求方式、参数和鉴权。跳过测试时仍会验证新基址是否可达。'
            : '连接测试未通过，建议核对地址与凭据后再保存。如目标库暂未开放网络，也可强制保存配置。'}</span>
          <Button className="compact-button" disabled={!!action} onClick={() => void save(true)}>跳过测试直接保存</Button>
        </div>
      </Guidance>}
      {check && <Success>连接测试成功。{check.generatedTableId ? '已自动获取接口数据集，可在分析单元中直接选择。' : check.generateMessage ? '暂未自动识别接口数据集：' + check.generateMessage : api ? '' : '连接就绪，可在分析单元直接选用该库下所有表与视图。'}{testedRequest(check)}{check.testedAt && ' ' + formatTime(check.testedAt)}</Success>}
      {check && <GenerateNotes notes={check.generateNotes} />}
    </div>
    <div className={inDialog ? 'dialog-actions connection-actions' : 'actions management-form-actions connection-actions'}>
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
      <TextInput label="Schema" name="schema" value={fields.schema} readOnly={readOnly} spellCheck={false} autoCapitalize="none"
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

/** 用已拆掉查询串的基址单独验证网络。父组件用基址作为 key，切换地址时丢弃旧结果并中止等待。 */
function BaseURLProbe({ base, csrf, baseUrl, disabled, onBusy, onFailure }: {
  base: string
  csrf: string
  baseUrl: string
  disabled: boolean
  onBusy?: (busy: boolean) => void
  onFailure?: (failed: boolean) => void
}) {
  const [result, setResult] = useState<BaseURLCheck>()
  const [error, setError] = useState<unknown>()
  const [busy, setBusy] = useState(false)
  const controller = useRef<AbortController | null>(null)
  useEffect(() => () => controller.current?.abort(), [])

  /** 仅提交基址。未授权、网络失败和收到非 2xx 应答使用不同提示，均不写入最近业务测试。 */
  async function verify() {
    if (busy || disabled || !baseUrl) return
    const task = new AbortController()
    controller.current = task
    setBusy(true)
    onBusy?.(true)
    setResult(undefined)
    setError(undefined)
    try {
      const check = await admin<BaseURLCheck>(base + '/sources/test-base-url', {
        method: 'POST', csrf, body: { baseUrl }, signal: task.signal,
      })
      if (!task.signal.aborted) {
        setResult(check)
        onFailure?.(!check.reachable)
      }
    } catch (problem) {
      if (!task.signal.aborted) {
        setError(problem)
        onFailure?.(true)
      }
    } finally {
      if (!task.signal.aborted) {
        setBusy(false)
        onBusy?.(false)
      }
    }
  }

  const code = result?.httpStatus
  const message = result && <><strong>{result.reachable ? '基址可达' : '基址不可达'}</strong>
    {code && ' · HTTP ' + code} · {result.elapsedMs || '<1'} ms。{result.message}</>
  return <>
    <Button className="api-probe-button" disabled={disabled || !baseUrl} busy={busy} onClick={() => void verify()}>
      {!busy && <Activity size={16} aria-hidden />}{busy ? '正在验证…' : '验证 Base URL'}
    </Button>
    {!!error && <ErrorNotice error={error} />}
    {result && (!result.reachable ? <div className="field-error" role="alert">{message}</div>
      : code && code >= 200 && code < 300 ? <Success>{message}</Success>
      : <Guidance tone="warning"><p role="status">{message}</p></Guidance>)}
  </>
}

/** 展示请求、鉴权与分页设置，独立的 HEAD 探测只依赖基址，不要求先填写凭据或业务参数。 */
function APIConnectionFields({ fields, change, fieldPath, readOnly, source, probe, baseChanged, validHeaders, haierIAMConfigured, tokenConfigured, tokenRequired, tokenTooLong, request, queryChoices, queryInvalid, savedQueryText }: ConnectionFieldProps & {
  source?: Source
  probe: React.ReactNode
  queryChoices: React.ReactNode
  queryInvalid: boolean
  savedQueryText: string
  baseChanged: boolean
  validHeaders: boolean
  haierIAMConfigured: boolean
  tokenConfigured: boolean
  tokenRequired: boolean
  tokenTooLong: boolean
  request: ReturnType<typeof inspectAPIRequest>
}) {
  const tabsId = useId()
  const baseHintId = useId()
  const { issues } = request
  const canAuthorize = haierIAMConfigured && fields.authType === 'haier_iam'
  const address = apiAddress(fields)
  // 地址错误直接显示在请求行下方；正常情况下的填写说明收进 Base URL 字段名旁的问号提示。
  const baseError = issues.baseUrl ?? issues.resultPath
  const baseHelp = fields.authType === 'haier_iam' ? '填写 IAM 账号信息接口地址。'
    : '远程接口使用 HTTPS，粘贴完整 URL 会自动分离查询参数。取数路径相对于 Base URL，可用 {参数名} 声明路径参数（如 orgs/{org_id}/members），留空直接读取基址。'
  const savedQuery = source?.queryParamsConfigured && !baseChanged
  const savedBody = source?.requestBodyConfigured && !baseChanged && fields.method === 'POST'
  const bodyFormat = fields.bodyFormat || ''
  const bodyHint = savedBody && fields.requestBody === undefined
    ? '已加密保存，留空沿用。输入新内容可替换。'
    : savedBody && !fields.requestBody?.trim() ? '保存后将移除原请求体。'
    : bodyFormat === 'form' ? '填写 key=value&key2=value2，以 application/x-www-form-urlencoded 发送，最多 64 KiB。'
    : bodyFormat === 'xml' ? '填写完整 XML 文档（如 SOAP Envelope），以 text/xml 发送，最多 64 KiB；SOAPAction 等请求头在“请求头”中填写。'
    : '填写 JSON 对象或数组，最多 64 KiB。留空发送空请求。'
  const tokenHint = tokenTooLong ? (fields.authType === 'token' ? '令牌请求内容最多 16 KiB。' : '令牌或密码最多 4096 字节。')
    : tokenRequired && baseChanged ? 'Base URL 已变更，请重新输入凭据。'
    : tokenConfigured ? '已加密保存，留空沿用。' : fields.authType === 'basic' ? '密码加密保存，不回显。' : '加密保存，不回显。'
  const tokenEndpoint = fields.tokenEndpoint
  /** 更新令牌接口设置。令牌接口或格式变化时，已保存的令牌请求内容不再沿用。 */
  const changeToken = (next: Partial<TokenEndpoint>) => change({ tokenEndpoint: { ...tokenEndpoint, ...next } })
  const tokenCookie = tokenEndpoint.from === 'cookie'
  const tokenJSON = tokenEndpoint.format === 'json'
  const bodyPlaceholder = savedBody && fields.requestBody === undefined ? '已保存请求体，内容不回显'
    : bodyFormat === 'form' ? 'startDate=2026-10-01&endDate=2026-11-30'
    : bodyFormat === 'xml' ? '<?xml version="1.0"?>\n<soap:Envelope xmlns:soap="http://schemas.xmlsoap.org/soap/envelope/">…</soap:Envelope>'
    : '{"startDate":"2026-10-01","endDate":"2026-11-30"}'
  const headersHint = !validHeaders ? '请输入 JSON 对象，所有请求头的值均须为字符串。'
    : source?.headersConfigured && baseChanged ? 'Base URL 已变更，留空保存将清除原请求头。'
    : source?.headersConfigured ? '留空沿用已配置的请求头。输入 {} 清除。'
    : '使用 JSON 对象填写公共请求头。'

  const iam = fields.authType === 'haier_iam'
  // 参考常见 API 调试工具：请求行固定在上方，其余配置按页签分组，只显示当前页签的内容。
  type APITab = 'params' | 'body' | 'auth' | 'headers' | 'response' | 'settings'
  const pagingConfigured = !!(fields.cursorParameter.trim() || fields.nextCursorPath.trim()
    || Object.values(fields.pagination ?? {}).some(value => value !== undefined && value !== '' && value !== false))
  type TabInfo = { id: APITab; label: string; configured: boolean; problem: boolean; paths: RegExp }
  const allTabs: TabInfo[] = [
    { id: 'params', label: '查询参数', configured: !!(fields.queryParams ?? savedQueryText).trim(), problem: queryInvalid, paths: /^\/(queryParams|queryInputFormats)/ },
    ...(fields.method === 'POST' ? [{ id: 'body' as APITab, label: '请求体', configured: !!fields.requestBody?.trim() || !!savedBody, problem: !!issues.requestBody, paths: /^\/(requestBody|bodyFormat)/ }] : []),
    { id: 'auth', label: '鉴权', configured: fields.authType !== 'none', problem: tokenTooLong, paths: /^\/(authType|authHeader|authPrefix|authIn|authUsername|tokenEndpoint|token)/ },
    { id: 'headers', label: '请求头', configured: !!fields.headers.trim() || (!!source?.headersConfigured && !baseChanged), problem: !validHeaders, paths: /^\/headers/ },
    { id: 'response', label: '响应与分页', configured: !!fields.recordsPath.trim() || pagingConfigured,
      problem: !!(issues.recordsPath || issues.nextCursorPath || issues.cursorParameter || issues.pagination), paths: /^\/(recordsPath|options\/(nextCursorPath|cursorParameter|pagination))/ },
    { id: 'settings', label: '测试设置', configured: !!fields.testPath.trim(), problem: !!issues.testPath, paths: /^\/options\/testPath/ },
  ]
  const tabs = allTabs.filter(tab => !iam || ['auth', 'headers', 'settings'].includes(tab.id))
  const [tab, setTab] = useState<APITab>(iam ? 'auth' : 'params')
  const current = tabs.some(item => item.id === tab) ? tab : tabs[0].id
  // 保存失败时切到出错字段所在的页签，避免错误被隐藏在未选中的页签中。
  useEffect(() => {
    const target = fieldPath && tabs.find(item => item.paths.test(fieldPath))
    if (target) setTab(target.id)
  }, [fieldPath])
  const panel = (id: APITab) => ({ id: tabsId + '-' + id, role: 'tabpanel', hidden: current !== id, className: 'api-tab-panel' })

  return <>
    {/* 请求行：请求方式、Base URL、取数路径与基址验证并列。 */}
    <div className="api-base-address api-request-line">
      <Select label="请求方式" name="method" value={fields.method} disabled={readOnly || iam}
        aria-invalid={fieldPath === '/method'} onChange={event => change({ method: event.target.value as SourceMethod, requestBody: undefined })}>
        <option value="GET">GET</option>
        <option value="POST">POST</option>
      </Select>
      <TextInput label="Base URL" name="baseUrl" type="url" required value={fields.baseUrl} placeholder="https://api.example.com/v1"
        spellCheck={false} autoCapitalize="none" readOnly={readOnly} aria-invalid={fieldPath === '/baseUrl' || !!issues.baseUrl}
        aria-describedby={baseError ? baseHintId : undefined} hint={baseError ? undefined : baseHelp}
        onChange={event => change({ baseUrl: event.target.value })} onBlur={() => {
          if (address.baseUrl !== fields.baseUrl.trim()) change(address)
        }} />
      {!iam && <TextInput label="取数路径" name="resultPath" value={fields.resultPath} placeholder="orders"
        readOnly={readOnly} spellCheck={false} aria-invalid={fieldPath === '/options/resultPath' || !!issues.resultPath}
        aria-describedby={baseError ? baseHintId : undefined} onChange={event => change({ resultPath: event.target.value })} />}
      {probe}
      {baseError && <small id={baseHintId} className="field-error">{baseError}</small>}

    </div>
    <div className="api-tabs">
      <Tabs active={current} buttons label="请求配置">
        {tabs.map(item => <button type="button" key={item.id} aria-pressed={current === item.id} aria-controls={tabsId + '-' + item.id}
          onClick={() => setTab(item.id)}>
          {item.label}
          {item.problem ? <i className="api-tab-mark" data-problem aria-label="有待修正的内容" />
            : item.configured && <i className="api-tab-mark" aria-label="已配置" />}
        </button>)}
      </Tabs>
      {!iam && <div {...panel('params')}>
        <div className="fixed-query-parameters">
          <TextArea label="固定查询参数" name="queryParams" value={fields.queryParams ?? savedQueryText}
            placeholder="region=east&year=2026" rows={2}
            readOnly={readOnly} spellCheck={false} autoCapitalize="none" aria-invalid={fieldPath === '/queryParams' || queryInvalid}
            hint={(savedQuery ? '保留 URL 编码。值中的加号写作 %2B，& 写作 %26。清空后保存可移除全部参数。'
              : '填写 URL 中 ? 后的内容。这些参数默认都可关联统一参数，未映射时使用这里的固定值。')
              + (request.pathParameters.length ? '路径参数 ' + request.pathParameters.join('、') + ' 也在这里填写默认值，发送时替换路径中的 {…}，不再出现在查询串中。' : '')}
            onChange={event => change({ queryParams: event.target.value })} />
          {queryChoices}
        </div>
      </div>}
      {fields.method === 'POST' && <div {...panel('body')}>
        <div className="api-request-body">
          <Select label="请求体格式" name="bodyFormat" value={bodyFormat} disabled={readOnly} aria-invalid={fieldPath === '/bodyFormat'}
            hint="仅用于只读查询。测试、同步和每页取数都会发送 POST，分页及可控参数仍通过 URL 传递。"
            onChange={event => change({ bodyFormat: event.target.value as BodyFormat })}>
            <option value="">JSON（application/json）</option>
            <option value="form">表单（x-www-form-urlencoded）</option>
            <option value="xml">XML / SOAP（text/xml）</option>
          </Select>
          <TextArea label="请求体" name="requestBody" value={fields.requestBody ?? ''} rows={5}
            className="monospace" readOnly={readOnly} spellCheck={false} autoCapitalize="none"
            placeholder={bodyPlaceholder}
            aria-invalid={fieldPath === '/requestBody' || !!issues.requestBody} hint={issues.requestBody ?? bodyHint}
            onChange={event => change({ requestBody: event.target.value })} />
          {savedBody && <Button className="compact-button" disabled={readOnly}
            onClick={() => change({ requestBody: fields.requestBody === undefined ? '' : undefined })}>
            {fields.requestBody === undefined ? '移除已保存的请求体' : '沿用已保存的请求体'}
          </Button>}
        </div>
      </div>}
      <div {...panel('auth')}>
        <div className="field-grid management-pair">
          <Select label="鉴权方式" name="authType" value={fields.authType} disabled={readOnly} aria-invalid={fieldPath === '/authType'}
            hint={canAuthorize ? '以当前登录用户身份访问上游接口。完成授权后，返回本页测试连接。' : authHelp[fields.authType]}
            onChange={event => {
              const authType = event.target.value as SourceAuthType
              // 切换鉴权方式时清空凭据并填入该方式的常用默认值。
              const headerAuth = authType === 'standard' || authType === 'token'
              let tokenDefaults: TokenEndpoint = {}
              if (authType === 'token') {
                let origin = ''
                try { origin = new URL(address.baseUrl).origin } catch { /* Base URL 尚未填写 */ }
                tokenDefaults = { url: origin ? origin + '/oauth/token' : '', method: 'POST', format: 'form', from: 'body', field: 'access_token', expiresField: 'expires_in' }
              }
              change({ authType, authHeader: headerAuth ? 'Authorization' : '', authPrefix: headerAuth ? 'Bearer' : '', authIn: '', authUsername: '',
                tokenEndpoint: tokenDefaults, token: '',
                ...(authType === 'haier_iam' && { method: 'GET', requestBody: undefined, queryParams: undefined, queryInputFormats: {}, recordsPath: '', resultPath: '', nextCursorPath: '', cursorParameter: '', pagination: undefined }) })
            }}>
            {Object.entries(authLabels).map(([value, label]) => <option value={value} key={value}>{label}</option>)}
          </Select>
          {fields.authType === 'standard' && <TextInput label="令牌 / API Key" name="token" type="password" value={fields.token} required={tokenRequired}
            autoComplete="new-password" readOnly={readOnly} aria-invalid={fieldPath === '/token' || tokenTooLong} hint={tokenHint}
            onChange={event => change({ token: event.target.value })} />}
        </div>
        {canAuthorize && <div className="api-auth-help"><HaierAuthorizationLink /></div>}
        {fields.authType === 'standard' && <div className="field-grid management-pair">
          <Select label="API Key 位置" name="authIn" value={fields.authIn || ''} disabled={readOnly} aria-invalid={fieldPath === '/authIn'}
            onChange={event => {
              const authIn = event.target.value as SourceAuthIn
              change({ authIn, authHeader: authIn ? 'api_key' : 'Authorization', authPrefix: authIn ? '' : 'Bearer' })
            }}>
            <option value="">请求头</option>
            <option value="query">查询参数（?api_key=…）</option>
            <option value="cookie">Cookie</option>
          </Select>
          <TextInput label={fields.authIn === 'query' ? '查询参数名' : fields.authIn === 'cookie' ? 'Cookie 名称' : '鉴权请求头名称'} name="authHeader"
            value={fields.authHeader} required readOnly={readOnly} spellCheck={false} placeholder={fields.authIn ? 'api_key' : 'Authorization'}
            aria-invalid={fieldPath === '/authHeader'} hint={fields.authIn ? '按接口文档填写，例如 api_key。' : '默认 Authorization。API Key 按接口文档填写，例如 X-API-Key。'}
            onChange={event => change({ authHeader: event.target.value })} />
          <TextInput label="凭据前缀" name="authPrefix" value={fields.authPrefix} readOnly={readOnly} spellCheck={false}
            aria-invalid={fieldPath === '/authPrefix'} hint="Bearer 令牌填 Bearer，API Key 通常留空。" onChange={event => change({ authPrefix: event.target.value })} />
        </div>}
        {fields.authType === 'basic' && <div className="field-grid management-pair">
          <TextInput label="用户名" name="authUsername" required value={fields.authUsername} readOnly={readOnly} spellCheck={false} autoComplete="off"
            aria-invalid={fieldPath === '/authUsername'} hint="不能包含冒号。" onChange={event => change({ authUsername: event.target.value })} />
          <TextInput label="密码" name="token" type="password" value={fields.token} required={tokenRequired}
            autoComplete="new-password" readOnly={readOnly} aria-invalid={fieldPath === '/token' || tokenTooLong} hint={tokenHint}
            onChange={event => change({ token: event.target.value })} />
        </div>}
        {fields.authType === 'token' && <fieldset className="query-choices api-token-endpoint">
          <legend>令牌接口</legend>
          <div className="api-base-address api-request-line">
            <Select label="请求方式" name="tokenMethod" value={tokenEndpoint.method ?? 'POST'} disabled={readOnly}
              onChange={event => changeToken({ method: event.target.value as SourceMethod, ...(event.target.value === 'GET' && { format: 'form' }) })}>
              <option value="POST">POST</option>
              <option value="GET">GET</option>
            </Select>
            <TextInput label="令牌接口地址" name="tokenUrl" type="url" required value={tokenEndpoint.url ?? ''} readOnly={readOnly} spellCheck={false}
              placeholder="https://api.example.com/oauth/token" aria-invalid={fieldPath?.startsWith('/tokenEndpoint/url')}
              hint="须与 Base URL 同源，或由管理员单独授权。"
              onChange={event => changeToken({ url: event.target.value })} />
          </div>
          <div className="field-grid management-pair">
            <Select label="请求内容格式" name="tokenFormat" value={tokenEndpoint.format ?? 'form'} disabled={readOnly || tokenEndpoint.method === 'GET'}
              onChange={event => changeToken({ format: event.target.value as 'form' | 'json' })}>
              <option value="form">表单（OAuth2 标准）</option>
              <option value="json">JSON（账号密码登录）</option>
            </Select>
            <Select label="令牌来源" name="tokenFrom" value={tokenEndpoint.from ?? 'body'} disabled={readOnly}
              hint={tokenCookie ? '登录响应中的 Set-Cookie 会随每次取数一并发送，会话失效（返回 401）时自动重新登录。' : '从令牌接口响应 JSON 中读取令牌，按下方请求头发送。'}
              onChange={event => {
                const from = event.target.value as 'body' | 'cookie'
                change({ tokenEndpoint: { ...tokenEndpoint, from, field: from === 'body' ? 'access_token' : '', expiresField: from === 'body' ? 'expires_in' : '' },
                  authHeader: from === 'body' ? 'Authorization' : '', authPrefix: from === 'body' ? 'Bearer' : '' })
              }}>
              <option value="body">响应 JSON 中的令牌</option>
              <option value="cookie">登录返回的 Cookie（会话）</option>
            </Select>
          </div>
          <TextArea label="令牌请求内容" name="token" value={fields.token} rows={3} className="monospace" required={tokenRequired}
            readOnly={readOnly} spellCheck={false} autoCapitalize="none" aria-invalid={fieldPath === '/token' || tokenTooLong}
            placeholder={tokenConfigured ? '已加密保存，内容不回显' : tokenJSON ? '{"username":"alice@example.com","password":"…"}' : 'grant_type=client_credentials&client_id=…&client_secret=…&scope=…'}
            hint={tokenHint + (tokenJSON ? ' 以 JSON 发送。' : tokenEndpoint.method === 'GET' ? ' 作为查询串发送。' : ' 以表单发送。')}
            onChange={event => change({ token: event.target.value })} />
          {!tokenCookie && <div className="field-grid management-pair">
            <TextInput label="令牌字段" name="tokenField" value={tokenEndpoint.field ?? ''} placeholder="access_token" readOnly={readOnly} spellCheck={false}
              aria-invalid={fieldPath === '/tokenEndpoint/field'} hint="响应 JSON 中令牌的点分路径。" onChange={event => changeToken({ field: event.target.value })} />
            <TextInput label="有效期字段" name="tokenExpiresField" value={tokenEndpoint.expiresField ?? ''} placeholder="expires_in" readOnly={readOnly} spellCheck={false}
              aria-invalid={fieldPath === '/tokenEndpoint/expiresField'} hint="秒数；缺失时按 10 分钟缓存。" onChange={event => changeToken({ expiresField: event.target.value })} />
            <TextInput label="发送请求头" name="authHeader" value={fields.authHeader} readOnly={readOnly} spellCheck={false} placeholder="Authorization"
              aria-invalid={fieldPath === '/authHeader'} onChange={event => change({ authHeader: event.target.value })} />
            <TextInput label="令牌前缀" name="authPrefix" value={fields.authPrefix} readOnly={readOnly} spellCheck={false}
              aria-invalid={fieldPath === '/authPrefix'} hint="通常为 Bearer。" onChange={event => change({ authPrefix: event.target.value })} />
          </div>}
        </fieldset>}
      </div>
      <div {...panel('headers')}>
        <TextArea label="公共请求头" name="headers" value={fields.headers} placeholder={'{"Accept":"application/json"}'} rows={4}
          className="monospace" readOnly={readOnly} spellCheck={false} aria-invalid={fieldPath?.startsWith('/headers') || !validHeaders} hint={headersHint}
          onChange={event => change({ headers: event.target.value })} />
      </div>
      {!iam && <div {...panel('response')}>
        <TextInput label="记录路径" name="recordsPath" value={fields.recordsPath} placeholder="data.records"
          readOnly={readOnly} spellCheck={false} aria-invalid={fieldPath === '/recordsPath' || !!issues.recordsPath}
          hint={issues.recordsPath ?? '记录数组的位置，根数组使用 $，留空自动识别。CSV、NDJSON、SSE 与 XML 响应按 Content-Type 自动转换为记录；XML 填元素路径，如 Products.Product。'}
          onChange={event => change({ recordsPath: event.target.value })} />
        <PagingFields fields={fields} change={change} issues={issues} readOnly={readOnly} fieldPath={fieldPath}/>
      </div>}
      <div {...panel('settings')}>
        <TextInput label="测试请求路径" name="testPath" value={fields.testPath} placeholder="health"
          readOnly={readOnly} spellCheck={false} aria-invalid={fieldPath === '/options/testPath' || !!issues.testPath}
          hint={issues.testPath ?? '留空时测试取数地址。单独填写时相对于 Base URL，响应须符合已填写的记录路径。'}
          onChange={event => change({ testPath: event.target.value })} />
      </div>
    </div>
    {request.ready && !iam && <Guidance className="api-request-preview">
      <section aria-label="请求预览">
        <strong>请求预览<HelpTip label="请求预览说明" text="预览已隐藏查询参数值、请求头和请求体内容。" /></strong>
        <p>取数 <code>{fields.method} {request.result}</code></p>
        {request.test !== request.result && <p>测试 <code>{fields.method} {request.test}</code></p>}
        {fields.method === 'POST' && <p>请求体 {fields.requestBody?.trim() ? bodyFormatLabels[bodyFormat] : savedBody && fields.requestBody === undefined ? '沿用已保存的' + bodyFormatLabels[bodyFormat] : '无'}</p>}
        {request.pathParameters.length > 0 && <p>路径参数 {request.pathParameters.map(name => '{' + name + '}').join('、')} 取自同名查询参数</p>}
        <p>记录位置 {fields.recordsPath.trim() || '自动识别'} · {pagingSummary(fields)}</p>
      </section>
    </Guidance>}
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
      <DialogHeading id={titleId} icon={Database} pending={busy}>新增数据源</DialogHeading>
      {open && <ConnectionForm base={base} csrf={csrf} canTest={canTest} haierIAMConfigured={haierIAMConfigured}
        onBusy={setBusy} onCancel={close} onSave={created => { close(); onCreated(created) }} />}
    </dialog>
  </>
}

function SourceCreate({ base, root, csrf, capabilities, haierIAMConfigured, link, navigate }: Props) {
  return <>
    <PageHead title="新增数据源" breadcrumb={link('/sources', '数据源')} />
    <Card icon={Settings2} title="连接配置">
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
    <Button disabled={disabled} className={compact ? 'compact-button' : undefined} tooltip={compact ? '编辑' : undefined} aria-haspopup="dialog"
      aria-label={compact ? '编辑数据源 ' + source.name + '（' + source.sourceId + '）' : undefined} onClick={() => {
        setOpen(true)
        dialog.current?.showModal()
      }}><Pencil size={16} />{compact ? <ActionLabel>编辑</ActionLabel> : '编辑数据源'}</Button>
    <dialog className="dialog dialog-panes management-form-dialog" ref={dialog} aria-labelledby={titleId} onClose={() => {
      setOpen(false)
      const check = savedCheck.current
      savedCheck.current = undefined
      if (check) onSavedTest(check)
    }}
      onCancel={event => { if (busy) event.preventDefault() }}>
      <DialogHeading id={titleId} icon={Pencil} pending={busy}>编辑数据源</DialogHeading>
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
    description={'将删除「' + source.name + '」在平台中的连接配置、已保存凭据，以及未被引用的自动直取数据集和结果表。手工定义或下游引用会阻止删除。'}
    compact={compact} disabled={disabled}
    tooltip={compact ? '删除' : undefined}
    label={compact ? '删除数据源 ' + source.name + '（' + source.sourceId + '）' : undefined}
    action={async () => { await admin(path, { method: 'DELETE', csrf }); onDelete() }}>
    <Trash2 size={16} />{compact ? <ActionLabel>删除</ActionLabel> : '删除数据源'}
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
  return <ConfirmAction danger={!enabled} title={label + '数据源'}
    description={enabled ? '启用后，有权访问已登记结果表的分析单元可使用此数据源。' : '停用后，引用此数据源的分析单元和服务将暂停查数。'}
    confirmLabel={'确认' + label} pendingLabel="正在提交…" disabled={disabled} compact={compact}
    tooltip={compact ? label : undefined}
    label={compact ? label + '数据源 ' + source.name + '（' + source.sourceId + '）' : undefined}
    action={async () => { onUpdate(await admin<Source>(path + '/' + action, { method: 'POST', csrf })) }}>
    <Power size={16} aria-hidden />{compact ? <ActionLabel>{label}</ActionLabel> : label + '数据源'}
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
    if (source.method === 'POST') apiRows.push([bodyFormatLabels[source.bodyFormat ?? ''] + ' 请求体', source.requestBodyConfigured ? '已配置' : '未配置'])
    if (source.authType === 'standard') {
      apiRows.push(['API Key 位置', authInLabels[source.authIn ?? '']], [source.authIn === 'query' ? '查询参数名' : source.authIn === 'cookie' ? 'Cookie 名称' : '请求头名称', source.authHeader || '—'],
        ['凭据前缀', source.authPrefix || '—'], ['令牌 / API Key', credential])
    }
    if (source.authType === 'basic') apiRows.push(['用户名', source.authUsername || '—'], ['密码', credential])
    if (source.authType === 'token') {
      const t = source.tokenEndpoint ?? {}
      apiRows.push(['令牌接口', (t.method ?? 'POST') + ' ' + (t.url || '—')], ['令牌请求内容', credential],
        ['令牌来源', t.from === 'cookie' ? '登录 Cookie' : (t.field || 'access_token') + ' → ' + (source.authHeader || 'Authorization') + (source.authPrefix ? ' ' + source.authPrefix : '')])
    }
    if (source.authType && source.authType !== 'haier_iam') {
      apiRows.push(['固定查询参数', source.queryParamsConfigured ? '已配置' : '未配置'])
      if (source.queryInputs?.length) apiRows.push(['可绑定入参', source.queryInputs.map(queryInputLabel).join('、')])
      if (source.queryParamsConfigured) apiRows.push(['入参格式', Object.entries(source.queryInputFormats ?? {}).map(([path,format])=>
        queryInputLabel(path)+' · '+inputFormatLabels[format]).join('、') || inputFormatLabels.text])
    }
    return [
      type,
      ['请求方式', source.method ?? 'GET'],
      ['Base URL', source.baseUrl || '—'],
      ['鉴权方式', source.authType ? authLabels[source.authType] : '—'],
      ...apiRows,
      ...(source.authType !== 'haier_iam' ? [
        ['取数路径', source.options?.resultPath || '直接读取 Base URL'],
        ['记录路径', source.recordsPath || '自动识别'],
        ['分页方式', pagingSummary(source.options ?? {})],
      ] as [string, string][] : []),
      ['公共请求头', source.headersConfigured ? '已配置' : '未配置'],
      ['测试请求路径', source.options?.testPath || source.options?.resultPath || '直接读取 Base URL'],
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
  const [updated, setUpdated] = useState<Source>()
  const source = updated ?? result.data
  const allowed = source ? sourcePermissions(source, capabilities) : []
  const blocked = source?.connectorType === 'api' && source.apiAuthorized === false
  const { testing, error, test, clearError } = useSourceTest(path, csrf, check => {
    if (source) setUpdated({ ...source, lastTest: check, datasetMessage: undefined, datasetNotes: undefined })
    if (check.status !== 'failed') setFeedback((check.generatedTableId
      ? '连接测试成功，已自动获取接口数据集，可在分析单元的数据范围中直接选择。'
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
        {permitted(allowed, 'source.test') && <Button primary busy={testing} disabled={blocked} onClick={() => {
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
    {blocked && <Guidance tone="warning">此基址尚未授权。当前显示已保存的连接与字段，测试、同步和取数需先授权。</Guidance>}
    <GenerateNotes notes={source?.datasetNotes ?? source?.lastTest?.generateNotes} />
    {result.loading && <Loading />}
    <ErrorNotice error={result.error} retry={result.reload} />
    {source && <div className="management-connection-detail">
      <Card icon={Activity} title="连接状态" className="management-connection-summary">
        <div className="fields">
          <InfoPairs rows={[
            ['最近测试', <Status status={source.lastTest?.status} />],
            ['测试时间', formatTime(source.lastTest?.testedAt)],
            // 接口数据源列出最近一次测试实际请求的端点与固定查询参数名称。
            ...(source.lastTest?.request ? [['测试请求', <span style={{ overflowWrap: 'anywhere' }}>{source.lastTest.request}</span>] as [string, React.ReactNode]] : []),
            ['更新时间', formatTime(source.updatedAt)],
          ]} />
          {source.connectorType === 'api' && source.authType !== 'haier_iam' && source.baseUrl && permitted(allowed, 'source.test') &&
            <div className="api-saved-probe"><BaseURLProbe key={source.baseUrl} base={base} csrf={csrf} baseUrl={source.baseUrl}
              disabled={blocked || testing} /></div>}
          {source.lastTest?.message && <Guidance tone={source.lastTest.status === 'failed' ? 'warning' : 'info'}>{source.lastTest.message}</Guidance>}
        </div>
      </Card>
      <Card icon={Settings2} title="连接配置" className="management-connection-summary">
        <InfoPairs rows={connectionRows(source)} />
      </Card>
      <SourceDatasetsCard key={[source.sourceId, source.updatedAt, source.lastTest?.testedAt].join('/')} base={base} root={root} csrf={csrf} source={source} link={link} />
    </div>}
  </>
}

function SourceDatasetsCard({ base, root, csrf, source, link }: {
  base: string
  root: string
  csrf: string
  source: Source
  link: (href: string, label: string) => React.ReactNode
}) {
  const [search, setSearch] = useState('')
  const [syncing, setSyncing] = useState(false)
  const [syncError, setSyncError] = useState<unknown>()
  const [syncFeedback, setSyncFeedback] = useState('')
  const [adding, setAdding] = useState(false)
  const [recordsPath, setRecordsPath] = useState('')
  const [recordsName, setRecordsName] = useState('')
  const [expandedSchemas, setExpandedSchemas] = useState<Record<string, SourceTable>>({})
  const [loadingSchemaKey, setLoadingSchemaKey] = useState('')
  const api = source.connectorType === 'api'
  const disabled = source.status === 'disabled'
  const canSync = api && !disabled && source.authType !== 'haier_iam' && source.apiAuthorized !== false
  // 同一数据源刷新时保留表格与筛选框，直到新目录完整返回。首次进入仍显示加载提示。
  const datasets = useLoad(
    signal => disabled ? Promise.resolve([] as SourceTable[]) : listSourceDatasets(base, source.sourceId, '', signal),
    `${base}/sources/${source.sourceId}/datasets:${disabled}`,
    { keepDataOnReload: true },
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

  /** 仅明确同步后显示成功状态，失败保留已登记字段，重试重新访问上游。 */
  async function syncAPI(addPath = false) {
    if (syncing || !canSync) return
    setSyncing(true)
    setSyncError(undefined)
    setSyncFeedback('')
    try {
      const updated = await ensureSourceDatasets(base, source.sourceId, csrf, addPath
        ? { recordsPath: recordsPath.trim(), name: recordsName.trim() } : { refresh: true })
      if (addPath) {
        setAdding(false)
        setRecordsPath('')
        setRecordsName('')
        setSyncFeedback('已识别新记录路径并创建直取数据集。')
      } else {
        setSyncFeedback('已核对 ' + updated.length + ' 个接口结果，共 ' + updated.reduce((n, item) => n + (item.fields?.length ?? 0), 0) + ' 个已登记字段。')
      }
      datasets.reload()
    } catch (err) {
      setSyncError(err)
    } finally {
      setSyncing(false)
    }
  }

  return <Card icon={Table2} title={api ? '接口数据集' : '可用数据集（表与视图）'} className="full-span"
    help={api ? source.authType === 'haier_iam' ? '当前用户授权仅供 IAM 连接测试。后台取数请使用无鉴权或令牌方式。'
      : '每个记录路径自动建立直取数据集。同步保留已有字段标识和业务别名。'
      : '点击行可展开字段详情。每张表或视图可直取生成一份数据集，需要不同业务口径时基于它定制。'}
    actions={<>
      {!api && !disabled && (datasets.data?.length ?? 0) > 5 && <SearchInput label="筛选数据集" placeholder="按表名或模式筛选"
        value={search} onChange={e => setSearch(e.target.value)} />}
      {canSync && !adding && datasets.data?.some(ds=>ds.recordsPath && ds.recordsPath !== '$') &&
        <Button disabled={syncing} onClick={()=>{setAdding(true);setSyncError(undefined);setSyncFeedback('')}}><Plus size={15} aria-hidden />添加记录路径</Button>}
      {canSync && !adding && <Button busy={syncing} onClick={() => void syncAPI()}>
        {!syncing && <RefreshCw size={15} aria-hidden="true" />}{syncing ? '正在同步…' : '重新同步接口字段'}
      </Button>}
      {/* 刷新时保留键盘焦点，仅暂停重复点击。图标等宽替换，不在表格上方插入加载行。 */}
      {!disabled && <Button aria-busy={datasets.loading} aria-disabled={datasets.loading} onClick={datasets.loading ? undefined : datasets.reload}>
        {datasets.loading ? <ProgressSpinner /> : <RefreshCw size={16} aria-hidden />}刷新列表
      </Button>}
      {!api && !disabled && link(root + '/datasets?source=' + encodeURIComponent(source.sourceId), '新建数据集')}
    </>}>
    {canSync && adding && <div className="fields">
      <form className="api-record-form" onSubmit={e=>{e.preventDefault();void syncAPI(true)}}>
        <TextInput label="新增记录路径" placeholder="data.items" required value={recordsPath} maxLength={256} readOnly={syncing}
          hint="同一响应包含多组记录时，可再指定一个数组。例如订单使用 data.orders，明细使用 data.items。各路径共用接口入参和分页设置。"
          onChange={e=>{setRecordsPath(e.target.value);setSyncError(undefined)}}/>
        <TextInput label="数据集名称" placeholder="默认使用数组名称" value={recordsName} maxLength={40} readOnly={syncing}
          onChange={e=>setRecordsName(e.target.value)}/>
        <div className="actions"><Button disabled={syncing} onClick={()=>{setAdding(false);setSyncError(undefined)}}>取消</Button>
          <Button primary type="submit" busy={syncing} disabled={!recordsPath.trim() || syncing}>识别并添加</Button></div>
      </form>
    </div>}
    {syncFeedback && <Success>{syncFeedback}</Success>}
    {!syncFeedback && !syncError && canSync && (source.datasetMessage || !datasets.data?.length && source.lastTest?.generateMessage) &&
      <Guidance tone="warning">接口字段未同步。{source.datasetMessage || source.lastTest?.generateMessage}</Guidance>}
    <ErrorNotice error={syncError ?? datasets.error} retry={syncError ? adding ? undefined : () => void syncAPI() : datasets.reload} />
    {datasets.error != null && datasets.data && <p className="muted">刷新未完成，当前显示上次读取的列表。</p>}
    {disabled && <Empty>数据源已停用，启用后可读取其下的数据集。</Empty>}
    {!disabled && datasets.loading && !datasets.data && <Loading label={api ? '正在识别接口数据集' : '正在读取数据库表与视图目录'} />}
    {!disabled && visible && (visible.length > 0 ? (
      api ? <div className="fields">
        {visible.map(ds => <div key={ds.tableId || ds.name} className="fields">
          <div className="api-result-heading">
            <p><strong>{ds.name || source.name}</strong> · <code>{ds.recordsPath || source.recordsPath || '$'}</code> · {ds.fields?.length ?? 0} 个字段</p>
            <div className="actions">
            {ds.baseDatasetIds?.length ? link(root+'/datasets?'+(ds.baseDatasetIds.length===1
              ? 'id='+encodeURIComponent(ds.baseDatasetIds[0]) : 'upstream='+encodeURIComponent(ds.tableId)),
              ds.baseDatasetIds.length===1 ? '查看数据集' : '查看数据集（'+ds.baseDatasetIds.length+'）')
              : <Badge tone="warning">直取数据集待同步</Badge>}
            {ds.additionalRecords && canSync && <ConfirmAction danger title="移除记录路径？" confirmLabel="确认移除" pendingLabel="移除中"
              disabled={syncing || adding} description={'移除 '+ds.recordsPath+' 和未被引用的自动直取数据集。已有手工定义或下游引用时无法移除。'}
              action={async()=>{
                await admin(base+'/result-table-registrations/'+encodeURIComponent(ds.tableId),{method:'DELETE',csrf})
                setSyncFeedback('已移除记录路径。')
                setSyncError(undefined)
                datasets.reload()
              }}>移除路径</ConfirmAction>}
            </div>
          </div>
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
        <thead><tr><th scope="col">数据集名称</th><th scope="col">模式 / 来源</th><th scope="col">字段</th><th scope="col">操作</th></tr></thead>
        <tbody>{visible.map(ds => {
          const key = (ds.schema || '') + '.' + (ds.table || ds.tableId)
          const loaded = expandedSchemas[key]
          const fields = loaded?.fields ?? ds.fields
          const title = ds.name || ds.table || ds.tableId
          const toggle = () => void toggleDBSchema(ds)
          // 整行可点击展开字段详情；行首按钮承载键盘操作与展开状态，操作列的链接不触发展开。
          return <Fragment key={key}>
            <tr className="expandable-row" data-expanded={!!loaded || undefined} onClick={toggle}>
              <th scope="row">
                <button type="button" className="row-toggle" aria-expanded={!!loaded} aria-controls={'fields-' + key}
                  aria-label={(loaded ? '收起 ' : '展开 ') + title + ' 字段详情'} onClick={e => { e.stopPropagation(); toggle() }}>
                  <ChevronRight size={16} aria-hidden="true" /><code>{title}</code>
                </button>
              </th>
              <td><code>{ds.schema ? `${ds.schema}.${ds.table}` : ds.table || ds.tableId}</code></td>
              <td>{loadingSchemaKey === key ? <ProgressSpinner /> : fields?.length ? `${fields.length} 个字段` : '点击加载'}</td>
              <td onClick={e => e.stopPropagation()}>{link(root + '/datasets?source=' + encodeURIComponent(source.sourceId) + '&relation=' + encodeURIComponent(key), '新建数据集')}</td>
            </tr>
            {loaded && <tr className="expanded-detail" id={'fields-' + key}>
              <td colSpan={4}>
                {loaded.fields?.length ? <table className="source-fields-table" aria-label={title + ' 字段详情'}>
                  <thead><tr><th scope="col">字段名</th><th scope="col">业务名称</th><th scope="col">类型</th><th scope="col">可为空</th></tr></thead>
                  <tbody>{loaded.fields.map(f => <tr key={f.fieldId}>
                    <td><code>{f.columnName || f.fieldId}</code></td>
                    <td>{f.alias && f.alias !== f.columnName ? f.alias : '—'}</td>
                    <td>{f.type}</td>
                    <td>{f.nullable == null ? '—' : f.nullable ? '是' : '否'}</td>
                  </tr>)}</tbody>
                </table> : <p className="muted">该表或视图没有可读字段。</p>}
              </td>
            </tr>}
          </Fragment>
        })}</tbody>
      </table></TableScroll>
    ) : <Empty kind={term ? 'filter' : 'empty'}>{term ? '没有匹配的数据集。' : api ? canSync ? '点击「重新同步接口字段」或「测试连接」获取接口数据集。' : '暂无已登记的接口数据集。' : '当前数据库下暂无可读取的表或视图。'}</Empty>)}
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
