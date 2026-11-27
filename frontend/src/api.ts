export const adminPath = '/api/v1/admin'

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

async function request(path: string, options: Options) {
  const headers = new Headers({ Accept: 'application/json' })
  if (options.body !== undefined) headers.set('Content-Type', 'application/json')
  if (options.csrf) headers.set('X-CSRF-Token', options.csrf)
  if (options.key) headers.set('Idempotency-Key', options.key)
  if (options.token) headers.set('Authorization', 'Bearer ' + options.token)
  const response = await fetch(path, {
    method: options.method,
    headers,
    credentials: options.token ? 'omit' : 'same-origin',
    body: options.body === undefined ? undefined : JSON.stringify(options.body),
    signal: options.signal,
    cache: 'no-store',
  })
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

export async function admin<T>(path: string, options: Options = {}): Promise<T> {
  return (await request(adminPath + path, options)).data as T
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

export function spacePath(tenantId: string) {
  return '/tenants/' + encodeURIComponent(tenantId)
}

export type Tenant = { tenantId: string; name?: string; code?: string; role: string; type?: string; status?: string }
export type Session = {
  user: { userId: string; displayName?: string; name?: string; email?: string; platformRole?: string | null }
  tenants: Tenant[]
  tenantId: string | null
  csrfToken: string
  capabilities: string[]
  haierIAMConfigured?: boolean
}

export type Source = {
  sourceId: string
  name: string
  status?: string
  connectorType: string
  host?: string
  port?: number
  database?: string
  username?: string
  schema?: string
  baseUrl?: string
  authType?: SourceAuthType
  authHeader?: string
  authPrefix?: string
  recordsPath?: string
  headersConfigured?: boolean
  options?: { testPath?: string }
  settingsManaged?: boolean
  synthetic?: boolean
  credentialConfigured?: boolean
  lastTest?: SourceConnectionTest
  updatedAt?: string
  capabilities?: string[]
}
export type SourceAuthType = 'none' | 'standard' | 'haier_iam'
export type SourceConnectionTest = { status: string; testedAt?: string; message?: string }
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
export type SourceTable = ResultTable & { sourceId: string; sourceName: string }

export function getTables(base: string, signal?: AbortSignal): Promise<SourceTable[]> {
  return collect<SourceTable>(base + '/result-tables', signal)
}

export const resources = {
  scenes: { label: '规则场景', capability: 'scene' },
  topics: { label: '主题', capability: 'topic' },
  'rule-services': { label: '规则服务', capability: 'ruleService' },
  'data-services': { label: '数据服务', capability: 'dataService' },
} as const
export type ResourceType = keyof typeof resources

export type Resource = {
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
export type Version = {
  version: number
  status: string
  publishedAt?: string
  publishedBy?: string
  changeNote?: string
  dependencies?: { kind: string; code: string; version: number }[]
  config?: JsonObject
}

export function permitted(capabilities: string[] | undefined, action: string) {
  return capabilities?.includes(action) === true
}

export function formatTime(timestamp?: string) {
  if (!timestamp) return '—'
  const date = new Date(timestamp)
  if (Number.isNaN(date.getTime())) return timestamp
  return new Intl.DateTimeFormat('zh-CN', {
    dateStyle: 'medium',
    timeStyle: 'short',
    timeZone: 'Asia/Shanghai',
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
