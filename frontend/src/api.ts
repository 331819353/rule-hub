export const adminPath = '/api/v1/admin'

// 子路径发布时的基址（构建期注入，始终以 / 结尾，默认根路径 /）。
declare const __RULEHUB_BASE__: string
export const BASE_PATH: string = typeof __RULEHUB_BASE__ === 'string' ? __RULEHUB_BASE__ : '/'

// 在同源请求路径前加上部署基址；已是绝对 URL 或已含基址时保持不变。
export function withBase(path: string): string {
  if (/^[a-z]+:\/\//i.test(path) || path.startsWith('//')) return path
  if (BASE_PATH === '/') return path
  return BASE_PATH.replace(/\/$/, '') + (path.startsWith('/') ? path : '/' + path)
}

// 去掉部署基址，得到应用内部使用的相对路径。
export function stripBase(pathname: string): string {
  if (BASE_PATH === '/') return pathname
  const base = BASE_PATH.replace(/\/$/, '')
  if (pathname === base) return '/'
  if (pathname.startsWith(base + '/')) return pathname.slice(base.length)
  return pathname
}

export type JsonObject = Record<string, unknown>

export type Issue = {
  field?: string
  message: string
  code?: string
}

type ErrorBody = {
  code: string
  message: string
  field?: string
  issues?: Issue[]
  details?: JsonObject
}

export class APIError extends Error {
  constructor(
    readonly status: number,
    readonly requestId: string,
    readonly body: ErrorBody,
  ) {
    super(body.message)
  }
}

type Options = { method?: string; body?: unknown; csrf?: string; key?: string; signal?: AbortSignal; token?: string }

function requestResponse(path: string, options: Options, headers = new Headers({ Accept: 'application/json' })) {
  if (options.body !== undefined) headers.set('Content-Type', 'application/json')
  if (options.csrf) headers.set('X-CSRF-Token', options.csrf)
  if (options.key) headers.set('Idempotency-Key', options.key)
  if (options.token) headers.set('Authorization', 'Bearer ' + options.token)
  return fetch(withBase(path), {
    method: options.method,
    headers,
    credentials: options.token ? 'omit' : 'same-origin',
    body: options.body === undefined ? undefined : JSON.stringify(options.body),
    signal: options.signal,
    cache: 'no-store',
  })
}

async function responsePayload(response: Response) {
  const contentType = response.headers.get('Content-Type') || ''
  const payload = contentType.includes('json') ? await response.json() : null
  if (!response.ok || payload === null) {
    throw new APIError(response.status, payload?.requestId || '', payload?.error || {
      code: 'RESPONSE_UNAVAILABLE',
      message: response.status >= 500 ? '服务暂时无法连接，请稍后重试。' : '服务返回了无法读取的响应。',
    })
  }
  return payload
}

async function request(path: string, options: Options) {
  return responsePayload(await requestResponse(path, options))
}

export async function admin<T>(path: string, options: Options = {}): Promise<T> {
  return (await request(adminPath + path, options)).data as T
}

type PreviewMessage<Result, Update> = { type: 'data'; data: Update } | { type: 'complete'; data: Result } |
  { type: 'error'; status?: number; requestId?: string; error: ErrorBody }

// Read each complete progress or preview frame as it arrives. Servers returning
// ordinary JSON still deliver the same final result through this entry point.
export async function adminPreviewStream<Result, Update = Result>(path: string, options: Options & { editorId?: string }, onData: (data: Update) => void): Promise<Result> {
  const format = 'application/x-ndjson'
  const headers = new Headers({ Accept: format })
  if (options.editorId) headers.set('X-RuleHub-Preview-Editor', options.editorId)
  const response = await requestResponse(adminPath + path, options, headers)
  if (!response.ok || response.headers.get('Content-Type')?.split(';', 1)[0].trim().toLowerCase() !== format) {
    return (await responsePayload(response)).data as Result
  }

  const requestId = response.headers.get('X-Request-ID') ?? ''
  const interrupted = () => new APIError(502, requestId, {
    code: 'PREVIEW_STREAM_INTERRUPTED', message: '处理进度连接中断，请重试。',
  })
  const reader = response.body?.getReader()
  if (!reader) throw interrupted()
  const decoder = new TextDecoder()
  let remaining = ''
  let complete = false
  try {
    while (true) {
      const { done, value } = await reader.read()
      remaining += decoder.decode(value, { stream: !done })
      const lines = remaining.split('\n')
      remaining = lines.pop() ?? ''
      for (const line of lines) {
        if (!line.trim()) continue
        const message = JSON.parse(line) as PreviewMessage<Result, Update>
        if (message?.type === 'error' && message.error) {
          throw new APIError(message.status ?? 502, message.requestId ?? requestId, message.error)
        }
        if (message?.type === 'data' && message.data != null) {
          onData(message.data)
        } else if (message?.type === 'complete' && message.data != null) {
          complete = true
          // Drain trailing chunks until EOF so the browser closes the stream cleanly without ERR_ABORTED.
          if (!done) {
            while (!(await reader.read().catch(() => ({ done: true }))).done) {
              // ignore trailing whitespace/EOF packets
            }
          }
          return message.data
        } else {
          throw interrupted()
        }
      }
      if (done) throw interrupted()
    }
  } catch (error) {
    if (error instanceof APIError || options.signal?.aborted) throw error
    throw interrupted()
  } finally {
    if (!complete) void reader.cancel().catch(() => {})
    reader.releaseLock()
  }
}

export async function external<T>(path: string, options: Options): Promise<T> {
  return (await request('/api/v1' + path, options)) as T
}

export type Collection<T> = { items: T[]; nextCursor: string | null }

export async function collect<T>(path: string, signal?: AbortSignal): Promise<T[]> {
  const result: T[] = []
  const cursors = new Set<string>()
  const separator = path.includes('?') ? '&' : '?'
  let cursor: string | null = null
  do {
    const suffix: string = cursor ? '&cursor=' + encodeURIComponent(cursor) : ''
    const page: Collection<T> = await admin<Collection<T>>(path + separator + 'limit=100' + suffix, { signal })
    result.push(...(page.items ?? []))
    cursor = page.nextCursor
    if (cursor && cursors.has(cursor)) throw new Error('服务重复返回了续页游标。')
    if (cursor) cursors.add(cursor)
  } while (cursor)
  return result
}

export function recordPath(scope: string) {
  return '/records/' + encodeURIComponent(scope)
}

export type Session = {
  user: { userId: string; displayName?: string; name?: string; email?: string; role: 'admin' | 'user' }
  contentScope: string
  csrfToken: string
  capabilities: string[]
  haierIAMConfigured?: boolean
  httpApiEnabled?: boolean
}

/** 只声明取数位置和完整性验证方法。快照和游标值仅在本次扫描中存在。 */
export type Pagination = {
  mode?: 'cursor' | 'page' | 'offset' | 'keyset'
  sizeKey?: string
  size?: number
  total?: string
  snapshot?: string
  key?: string
  immutable?: boolean
  strict?: boolean
}

export type QueryInputFormat = 'text' | 'array' | 'json' | 'repeat'
export type QueryInputFormats = Record<string, QueryInputFormat>

export type Source = {
  scope?: string
  ownerId?: string
  sourceId: string
  name: string
  status?: string
  connectorType: string
  host?: string
  port?: number
  database?: string
  username?: string
  schema?: string
  oracleProtocol?: OracleProtocol
  baseUrl?: string
  method?: SourceMethod
  requestBodyConfigured?: boolean
  authType?: SourceAuthType
  authHeader?: string
  authPrefix?: string
  /** standard 鉴权的 API Key 位置，缺省为请求头。 */
  authIn?: SourceAuthIn
  /** HTTP Basic 鉴权的用户名，密码只保存在加密凭据中。 */
  authUsername?: string
  /** 动态令牌的令牌接口，令牌请求内容只保存在加密凭据中。 */
  tokenEndpoint?: TokenEndpoint
  /** POST 请求体格式，缺省为 JSON。 */
  bodyFormat?: BodyFormat
  recordsPath?: string
  headersConfigured?: boolean
  queryParamsConfigured?: boolean
  queryInputs?: string[]
  queryInputFormats?: QueryInputFormats
  apiAuthorized?: boolean
  datasetMessage?: string
  datasetNotes?: string[]
  options?: { testPath?: string; resultPath?: string; nextCursorPath?: string; cursorParameter?: string; pagination?: Pagination }
  credentialConfigured?: boolean
  lastTest?: SourceConnectionTest
  updatedAt?: string
  capabilities?: string[]
}
export type OracleProtocol = '' | 'tcp' | 'tcps'
export type SourceAuthType = 'none' | 'standard' | 'basic' | 'token' | 'haier_iam'
export type SourceAuthIn = '' | 'header' | 'query' | 'cookie'
export type BodyFormat = '' | 'json' | 'form' | 'xml'
export type TokenEndpoint = { url?: string; method?: SourceMethod; format?: 'form' | 'json'; from?: 'body' | 'cookie'; field?: string; expiresField?: string }
export type SourceMethod = 'GET' | 'POST'
export type BaseURLCheck = { reachable: boolean; httpStatus?: number; elapsedMs: number; message: string }
export type SourceConnectionTest = { status: string; testedAt?: string; message?: string; request?: string; generatedTableId?: string; generateMessage?: string; generateNotes?: string[] }
export type Field = {
  fieldId: string
  columnName?: string
  field?: string
  alias?: string
  label?: string
  type: string
  nullable?: boolean
  enum?: unknown[]
}
export type ResultTable = {
  scope?: string
  ownerId?: string
  tableId: string
  datasetId?: string
  name?: string
  kind?: string
  status?: string
  metadataRevision?: number
  fields?: Field[]
  sortKeyFieldIds?: string[]
  organizationFieldId?: string
}
export type SourceTable = ResultTable & {
  assetKind?: 'base' | 'filtered' | 'sql' | 'processed'
  assetCode?: string
  current?: boolean
  sourceId: string
  sourceName: string
  connectorType?: string
  queryInputs?: string[]
  queryInputFormats?: QueryInputFormats
  recordsPath?: string
  baseDatasetIds?: string[]
  additionalRecords?: boolean
  schema?: string
  table?: string
  registered?: boolean
  sampleValues?: Record<string, string[]>
}

// Use the registered API result kind when an older table listing omits its
// connector type, so that editing still offers the dataset's controllable inputs.
export function isAPITable(table?: SourceTable) {
  return table?.connectorType === 'api' || (!table?.connectorType && table?.kind === 'apiResult')
}

/** 按名称排序，含数字的名称按数值比较；各处的来源与数据集选项因此顺序稳定、便于查找。 */
export function byName(a?: string, b?: string) {
  return (a ?? '').localeCompare(b ?? '', 'zh-CN', { numeric: true })
}

/** 可用的结果表与数据集，按来源、名称排序。 */
export async function getTables(base: string, signal?: AbortSignal): Promise<SourceTable[]> {
  const tables = await collect<SourceTable>(base + '/result-tables', signal)
  return tables.sort((a, b) => byName(a.sourceName, b.sourceName) || byName(a.name, b.name))
}

export function listSourceDatasets(base: string, sourceId: string, q = '', signal?: AbortSignal): Promise<SourceTable[]> {
  const query = q.trim() ? '?q=' + encodeURIComponent(q.trim()) : ''
  return collect<SourceTable>(base + '/sources/' + encodeURIComponent(sourceId) + '/datasets' + query, signal)
}

export async function ensureSourceDatasets(
  base: string,
  sourceId: string,
  csrf: string,
  body: { items?: { schema: string; table: string; name?: string }[]; refresh?: boolean; recordsPath?: string; name?: string },
  signal?: AbortSignal,
): Promise<SourceTable[]> {
  const res = await admin<Collection<SourceTable>>(base + '/sources/' + encodeURIComponent(sourceId) + '/datasets/ensure', {
    method: 'POST',
    csrf,
    body,
    signal,
  })
  return res.items ?? []
}

export const resources = {
  scenes: { label: '分析单元', capability: 'scene' },
  topics: { label: '分析主题', capability: 'topic' },
  'conclusion-services': { label: '结论服务', capability: 'conclusionService' },
} as const
export type ResourceType = keyof typeof resources
export type ServiceType = 'conclusion-services'

export type Resource = {
  apiCallable?: boolean
  scope?: string
  ownerId?: string
  code: string
  name?: string
  description?: string
  tags?: string[]
  status?: string
  draftRevision: number
  currentVersion: number | null
  config?: JsonObject
  issues?: Issue[]
  capabilities?: string[]
}
/** 单元最新版本与算子链路的关系；unitVersion 是主题实际使用的单元版本。 */
export type ChainState = { state: 'ready' | 'stale' | 'missing' | 'none'; unitVersion: number; version?: number }
export type Version = {
  /** 仅分析单元版本列表返回。 */
  chain?: ChainState
  chainParameters?: Record<string, boolean>
  version: number
  status: string
  publishedAt?: string
  publishedBy?: string
  changeNote?: string
  dependencies?: { kind: string; code: string; version: number }[]
  config?: JsonObject
  /** 发布时冻结的计算包摘要；含规则的分析单元版本才有。 */
  rulePackage?: { compiled: boolean; digest: string }
}

export function permitted(capabilities: string[] | undefined, action: string) {
  return capabilities?.includes(action) === true
}

export const defaultBusinessTimeZone = 'Asia/Shanghai'

export function formatTime(timestamp?: string) {
  if (!timestamp) return '—'
  const date = new Date(timestamp)
  if (Number.isNaN(date.getTime())) return timestamp
  return new Intl.DateTimeFormat('zh-CN', {
    dateStyle: 'medium',
    timeStyle: 'short',
    timeZone: defaultBusinessTimeZone,
  }).format(date)
}

export function textValue(input: unknown): string {
  if (typeof input === 'string') return input
  if (input === undefined || input === null) return ''
  return typeof input === 'object' ? JSON.stringify(input) : String(input)
}

export function arrayValue<T>(input: unknown): T[] {
  return Array.isArray(input) ? input : []
}

export function objectValue(input: unknown): JsonObject {
  return input && typeof input === 'object' && !Array.isArray(input) ? input as JsonObject : {}
}
