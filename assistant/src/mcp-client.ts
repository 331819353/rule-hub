export type McpToolDefinition = {
  name: string
  description?: string
  inputSchema: Record<string, unknown>
}

export type McpTextContent = {
  type: 'text'
  text: string
}

export type McpToolCallResult = {
  content: McpTextContent[]
  structuredContent?: unknown
  isError: boolean
  text: string
}

export class McpError extends Error {
  constructor(
    message: string,
    readonly code?: number | string,
    readonly status?: number,
  ) {
    super(message)
    this.name = 'McpError'
  }
}

export type McpClientOptions = {
  fetchImpl?: typeof fetch
  clientName?: string
  clientVersion?: string
  protocolVersion?: string
}

const DEFAULT_PROTOCOL_VERSION = '2025-03-26'

export function validateMcpUrl(rawUrl: string): URL {
  let parsed: URL
  try {
    parsed = new URL(rawUrl)
  } catch {
    throw new McpError('Invalid MCP URL', 'invalid_mcp_url')
  }
  if ((parsed.protocol !== 'http:' && parsed.protocol !== 'https:') || parsed.username || parsed.password || parsed.hash) {
    throw new McpError('MCP URL must be a plain HTTP(S) URL without credentials', 'invalid_mcp_url')
  }
  return parsed
}

function isPlainObject(value: unknown): value is Record<string, unknown> {
  return Boolean(value) && typeof value === 'object' && !Array.isArray(value)
}

function normalizeInputSchema(schema: unknown): Record<string, unknown> {
  if (!isPlainObject(schema)) {
    return { type: 'object', properties: {} }
  }
  const normalized: Record<string, unknown> = { ...schema }
  if (typeof normalized.type !== 'string') {
    normalized.type = 'object'
  }
  if (normalized.type === 'object' && !isPlainObject(normalized.properties)) {
    normalized.properties = {}
  }
  return normalized
}

type JsonRpcResponse = {
  jsonrpc?: string
  id?: number | string | null
  result?: unknown
  error?: { code?: number; message?: string; data?: unknown }
}

function parseSseJsonRpc(body: string, expectedId: number): JsonRpcResponse {
  let matched: JsonRpcResponse | undefined
  let fallback: JsonRpcResponse | undefined
  const blocks = body.replace(/\r\n/g, '\n').split('\n\n')
  for (const block of blocks) {
    const dataLines = block
      .split('\n')
      .filter(line => line.startsWith('data:'))
      .map(line => line.slice(5).trimStart())
    if (!dataLines.length) continue
    const raw = dataLines.join('\n').trim()
    if (!raw || raw === '[DONE]') continue
    let parsed: unknown
    try {
      parsed = JSON.parse(raw)
    } catch {
      continue
    }
    if (!isPlainObject(parsed)) continue
    const envelope = parsed as JsonRpcResponse
    if (envelope.id === expectedId) {
      matched = envelope
      break
    }
    if (envelope.result !== undefined || envelope.error !== undefined) {
      fallback = envelope
    }
  }
  const chosen = matched ?? fallback
  if (!chosen) {
    throw new McpError('MCP SSE response did not contain a JSON-RPC payload', 'invalid_sse_response')
  }
  return chosen
}

export class McpClient {
  private readonly url: URL
  private readonly token: string
  private readonly fetchImpl: typeof fetch
  private readonly clientName: string
  private readonly clientVersion: string
  private readonly protocolVersion: string
  private nextId = 1
  private sessionId?: string

  constructor(mcpUrl: string, executionToken: string, options: McpClientOptions = {}) {
    this.url = validateMcpUrl(mcpUrl)
    if (!executionToken || !executionToken.trim()) {
      throw new McpError('MCP executionToken is required', 'missing_execution_token')
    }
    this.token = executionToken.trim()
    this.fetchImpl = options.fetchImpl ?? fetch
    this.clientName = options.clientName ?? 'rulehub-pi-agent'
    this.clientVersion = options.clientVersion ?? '2.0.0'
    this.protocolVersion = options.protocolVersion ?? DEFAULT_PROTOCOL_VERSION
  }

  private async request(method: string, params: Record<string, unknown> | undefined, expectResponse: boolean, signal?: AbortSignal): Promise<unknown> {
    const id = expectResponse ? this.nextId++ : undefined
    const body = expectResponse
      ? { jsonrpc: '2.0', id, method, ...(params !== undefined ? { params } : {}) }
      : { jsonrpc: '2.0', method, ...(params !== undefined ? { params } : {}) }

    const headers: Record<string, string> = {
      'Content-Type': 'application/json',
      Accept: 'application/json, text/event-stream',
      Authorization: `Bearer ${this.token}`,
    }
    if (this.sessionId) {
      headers['Mcp-Session-Id'] = this.sessionId
    }

    let response: Response
    try {
      response = await this.fetchImpl(this.url.href, {
        method: 'POST',
        headers,
        body: JSON.stringify(body),
        redirect: 'error',
        signal,
      })
    } catch (error) {
      if (signal?.aborted) throw error
      throw new McpError(
        `MCP transport failure calling ${method}: ${error instanceof Error ? error.message : String(error)}`,
        'transport_error',
      )
    }

    const headerSession = response.headers.get('mcp-session-id')?.trim()
    if (headerSession) {
      this.sessionId = headerSession
    }

    if (!response.ok) {
      let detail = ''
      try {
        detail = (await response.text()).slice(0, 1000).trim()
      } catch {
        // ignore body read error
      }
      throw new McpError(
        `MCP HTTP ${response.status} on ${method}${detail ? ': ' + detail : ''}`,
        'http_error',
        response.status,
      )
    }

    if (!expectResponse) {
      try {
        await response.arrayBuffer()
      } catch {
        // ignore empty notification response
      }
      return undefined
    }

    const contentType = (response.headers.get('content-type') ?? '').toLowerCase()
    const rawText = await response.text()
    let envelope: JsonRpcResponse
    if (contentType.includes('text/event-stream')) {
      envelope = parseSseJsonRpc(rawText, id!)
    } else {
      let parsed: unknown
      try {
        parsed = JSON.parse(rawText)
      } catch {
        throw new McpError(`Invalid JSON returned by MCP server on ${method}`, 'invalid_json', response.status)
      }
      if (!isPlainObject(parsed)) {
        throw new McpError(`Expected JSON-RPC object from MCP server on ${method}`, 'invalid_jsonrpc', response.status)
      }
      envelope = parsed as JsonRpcResponse
    }

    if (envelope.error) {
      throw new McpError(
        envelope.error.message || `MCP JSON-RPC error on ${method}`,
        envelope.error.code ?? 'jsonrpc_error',
        response.status,
      )
    }
    return envelope.result
  }

  async initialize(signal?: AbortSignal): Promise<Record<string, unknown>> {
    const result = await this.request(
      'initialize',
      {
        protocolVersion: this.protocolVersion,
        capabilities: {},
        clientInfo: { name: this.clientName, version: this.clientVersion },
      },
      true,
      signal,
    )
    await this.request('notifications/initialized', undefined, false, signal)
    return isPlainObject(result) ? result : {}
  }

  async listTools(signal?: AbortSignal): Promise<McpToolDefinition[]> {
    const result = await this.request('tools/list', {}, true, signal)
    if (!isPlainObject(result) || !Array.isArray(result.tools)) {
      throw new McpError('MCP tools/list response missing tools array', 'invalid_tools_list')
    }
    const tools: McpToolDefinition[] = []
    for (const entry of result.tools) {
      if (!isPlainObject(entry) || typeof entry.name !== 'string' || !entry.name.trim()) continue
      tools.push({
        name: entry.name.trim(),
        description: typeof entry.description === 'string' ? entry.description : undefined,
        inputSchema: normalizeInputSchema(entry.inputSchema),
      })
    }
    return tools
  }

  async callTool(name: string, args: Record<string, unknown> = {}, signal?: AbortSignal): Promise<McpToolCallResult> {
    const result = await this.request('tools/call', { name, arguments: args }, true, signal)
    if (!isPlainObject(result)) {
      throw new McpError(`MCP tools/call "${name}" returned non-object result`, 'invalid_tool_result')
    }
    const rawContent = Array.isArray(result.content) ? result.content : []
    const content: McpTextContent[] = []
    for (const part of rawContent) {
      if (isPlainObject(part) && part.type === 'text' && typeof part.text === 'string') {
        content.push({ type: 'text', text: part.text })
      }
    }
    const structuredContent = 'structuredContent' in result ? result.structuredContent : undefined
    const isError = result.isError === true
    let text = content.map(item => item.text).join('\n').trim()
    if (!text && structuredContent !== undefined) {
      text = JSON.stringify(structuredContent)
    }
    return { content, structuredContent, isError, text }
  }
}
