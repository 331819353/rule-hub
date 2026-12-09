import { randomBytes, timingSafeEqual } from 'node:crypto'
import { linkSync, lstatSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { createServer, type IncomingMessage, type Server, type ServerResponse } from 'node:http'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { type Model } from '@earendil-works/pi-ai'
import { streamSimple } from '@earendil-works/pi-ai/api/openai-completions'
import {
  CandidateValidationLimitError,
  ModelProviderRejectedError,
  WorkflowIncompleteError,
  runUnifiedAgent,
  type AgentTaskInput,
  type WorkflowActivity,
} from './agent-runner.js'
import { ConclusionHtmlStream, conclusionAnswerHtml } from './conclusion-html-stream.js'
import { McpError, validateMcpUrl } from './mcp-client.js'
import { isSkillName, type SkillName } from './skills.js'

const inputLimit = 256 * 1024

const repairFeedback = {
  retry_turn_limit: '上次运行在允许的轮次内没有完成。请先快速读取上下文与核心汇总，尽早提交最小可校验的结论，避免反复修改。',
  retry_validation: '上次提交的结论没有可输出的内容。请确保提交包含非空标题和至少一个有内容的板块。',
  retry_timeout: '上次运行未在时限内完成。请精简查询步骤与推理，优先提交准确且可校验的结论。',
  retry_incomplete: '上次运行未提交最终结论。请简化流程，确保通过提交工具完成交付。',
  retry_context_overflow: '上次运行的对话超出了模型上下文长度。请分批读取上下文（只读取当前要处理的规则或单元），查询时使用筛选、聚合与较小的 limit，读过的内容不要重复读取，尽早提交结论。',
} as const

export class ModelNotConfiguredError extends Error {
  constructor() {
    super('Pi Agent model is not configured')
    this.name = 'ModelNotConfiguredError'
  }
}

function generateTokenFile(path: string) {
  const directory = mkdtempSync(join(dirname(path), '.token-'))
  const temporaryPath = join(directory, 'token')
  try {
    writeFileSync(temporaryPath, randomBytes(32).toString('base64url'), { mode: 0o600 })
    linkSync(temporaryPath, path)
  } catch (error) {
    if (!(error instanceof Error && 'code' in error && error.code === 'EEXIST')) throw error
  } finally {
    rmSync(directory, { recursive: true, force: true })
  }
}

export function readSecret(name: string, generateIfMissing = false): string | undefined {
  const value = process.env[name]?.trim()
  const path = process.env[name + '_FILE']
  if (value || !path) return value
  let info = lstatSync(path, { throwIfNoEntry: false })
  if (!info && generateIfMissing) {
    generateTokenFile(path)
    info = lstatSync(path)
  }
  if (!info?.isFile() || (info.mode & 0o077) !== 0 || info.size > 4096) {
    throw new Error(name + '_FILE must be a private regular file')
  }
  const secret = readFileSync(path, 'utf8').trim()
  if (!secret) throw new Error(name + '_FILE is empty')
  return secret
}

function modelPrices() {
  const rates = { input: 0, output: 0, cacheRead: 0, cacheWrite: 0 }
  const raw = process.env.RULEHUB_PI_USD_PER_MILLION?.trim()
  if (!raw) return rates
  const value = JSON.parse(raw)
  if (!value || typeof value !== 'object' || Array.isArray(value) ||
      Object.keys(value).sort().join() !== Object.keys(rates).sort().join()) {
    throw new Error('RULEHUB_PI_USD_PER_MILLION requires input, output, cacheRead and cacheWrite rates')
  }
  for (const key of Object.keys(rates) as Array<keyof typeof rates>) {
    const rate = value[key]
    if (typeof rate !== 'number' || !Number.isFinite(rate) || rate < 0) throw new Error('Invalid Pi model rate')
    rates[key] = rate
  }
  return rates
}

/** Default per-turn output budget. Reasoning models spend part of it on
 * reasoning, so long rule sets need room for reasoning plus a full
 * conclusion; 8192 left resubmissions after a gate rejection truncated. */
const defaultModelMaxTokens = 32_768

/**
 * Reads RULEHUB_PI_MODEL_MAX_TOKENS (1024–131072), the most tokens the model
 * may produce in one turn including reasoning; defaults when unset or invalid.
 */
export function modelMaxTokens(): number {
  const raw = process.env.RULEHUB_PI_MODEL_MAX_TOKENS?.trim()
  const value = raw ? Number(raw) : NaN
  return Number.isInteger(value) && value >= 1024 && value <= 131_072 ? value : defaultModelMaxTokens
}

/** Default context window. The output budget of each turn is clamped to the
 * window minus the input so far, so a window smaller than the provider's
 * real one (65,536 before) cut late turns down to a single token. */
const defaultModelContextWindow = 131_072

/**
 * Reads RULEHUB_PI_MODEL_CONTEXT_WINDOW (16384–1048576), the model's context
 * window in tokens; defaults when unset or invalid.
 */
export function modelContextWindow(): number {
  const raw = process.env.RULEHUB_PI_MODEL_CONTEXT_WINDOW?.trim()
  const value = raw ? Number(raw) : NaN
  return Number.isInteger(value) && value >= 16_384 && value <= 1_048_576 ? value : defaultModelContextWindow
}

export function configureModel(): Model<'openai-completions'> | undefined {
  const modelId = process.env.RULEHUB_PI_MODEL?.trim()
  const configuredModelUrl = process.env.RULEHUB_PI_MODEL_URL?.trim()
  if (!modelId && !configuredModelUrl && process.env.RULEHUB_PI_ALLOW_NO_MODEL === '1') return undefined
  if (!modelId || !configuredModelUrl) throw new Error('Set both RULEHUB_PI_MODEL and RULEHUB_PI_MODEL_URL')

  const modelUrl = new URL(configuredModelUrl)
  if (!['http:', 'https:'].includes(modelUrl.protocol) || modelUrl.username || modelUrl.password || modelUrl.search || modelUrl.hash) {
    throw new Error('RULEHUB_PI_MODEL_URL must be an HTTP(S) API base URL')
  }
  return {
    id: modelId,
    name: modelId,
    api: 'openai-completions',
    provider: 'openai',
    baseUrl: modelUrl.href.replace(/\/$/, ''),
    reasoning: false,
    input: ['text'],
    cost: modelPrices(),
    contextWindow: modelContextWindow(),
    maxTokens: modelMaxTokens(),
    compat: { supportsStore: false, supportsDeveloperRole: false },
  }
}

function respond(response: ServerResponse, status: number, data: unknown) {
  response.writeHead(status, { 'Content-Type': 'application/json; charset=utf-8', 'Cache-Control': 'no-store' })
  response.end(JSON.stringify(data))
}

function writeNdjsonFrame(response: ServerResponse, frame: object) {
  if (response.destroyed) return
  if (!response.headersSent) {
    response.writeHead(200, { 'Content-Type': 'application/x-ndjson', 'Cache-Control': 'no-store' })
  }
  response.write(JSON.stringify(frame) + '\n')
}

/**
 * Writes one SSE event as a single `data:` line carrying
 * `{"event": name, ...fields}`. Go forwards only `message` events to the
 * external caller (the public contract); `message_end` (the structured
 * conclusion Go records) and `error` are internal to the Pi → Go stream.
 */
function writeSseEvent(response: ServerResponse, event: string, data: Record<string, unknown> = {}) {
  if (response.destroyed) return
  if (!response.headersSent) {
    response.writeHead(200, { 'Content-Type': 'text/event-stream; charset=utf-8', 'Cache-Control': 'no-store' })
  }
  response.write(`data: ${JSON.stringify({ event, ...data })}\n\n`)
}

type ConclusionBlock = { heading: string; layout: string; items?: string[]; columns?: string[]; rows?: string[][] }

/**
 * Reduces the accepted conclusion to the public {title, sections} shape (the
 * same projection Go used before): no evidence, styled text or method, layout
 * defaults to paragraphs, and table/list fields are always arrays.
 */
export function publicConclusion(report: Record<string, unknown>): { title: string; sections: ConclusionBlock[] } {
  const strings = (value: unknown): string[] => Array.isArray(value) ? value.filter((v): v is string => typeof v === 'string') : []
  const sections = (Array.isArray(report.sections) ? report.sections : []).map(raw => {
    const section = (raw && typeof raw === 'object' ? raw : {}) as Record<string, unknown>
    const layout = typeof section.layout === 'string' && section.layout ? section.layout : 'paragraphs'
    const heading = typeof section.heading === 'string' ? section.heading : ''
    if (layout === 'table') {
      const rows = Array.isArray(section.rows) ? section.rows.map(strings) : []
      return { heading, layout, columns: strings(section.columns), rows }
    }
    return { heading, layout, items: strings(section.items) }
  })
  return { title: typeof report.title === 'string' ? report.title : '', sections }
}

/**
 * Returns what the full HTML answer still lacks beyond the streamed text:
 * normally just the closing tags; after a model resubmission (when live
 * streaming was paused) the rest of the new answer. If the new answer does
 * not continue the streamed text, the whole answer is returned.
 */
export function remainingAnswer(sent: string, full: string): string {
  return full.startsWith(sent) ? full.slice(sent.length) : full
}

/**
 * Completes the caller's answer with one last `message` (the caller only sees
 * message events), then hands Go the structured conclusion via message_end.
 */
function finishSseConclusion(response: ServerResponse, report: Record<string, unknown>, sent: string) {
  const conclusion = publicConclusion(report)
  const answer = conclusionAnswerHtml(conclusion)
  const rest = remainingAnswer(sent, answer)
  if (rest) writeSseEvent(response, 'message', { answer: rest })
  writeSseEvent(response, 'message_end', { answer, conclusion })
  response.end()
}

/**
 * Maps a failed run to the public error codes Go used to emit, so callers see
 * the same codes whether the error comes from the platform or from Pi.
 */
export function publicRunError(status: number, error: string): { code: string; message: string } {
  if (status === 504) return { code: 'PI_TIMEOUT', message: '分析结果暂未生成' }
  if (error === 'model_not_configured') return { code: 'PI_NOT_CONFIGURED', message: '分析模型尚未配置' }
  if (error === 'model_provider_rejected') return { code: 'PI_PROTOCOL_ERROR', message: '分析结果暂不可用' }
  if (error === 'model_output_invalid') return { code: 'INVALID_PI_OUTPUT', message: '分析结果暂未生成' }
  return { code: 'PI_RUN_FAILED', message: '分析结果暂未生成' }
}

function writeActivity(response: ServerResponse, activity: WorkflowActivity) {
  writeNdjsonFrame(response, { type: 'data', data: activity })
}

function finishAgentRun(response: ServerResponse, status: number, data: object, sse = false) {
  if (response.destroyed) return
  if (!response.headersSent) return respond(response, status, data)
  if (sse) {
    // Headers are out, so the failure travels as a public SSE error event.
    const failure = data as { error?: string }
    writeSseEvent(response, 'error', publicRunError(status, failure.error ?? ''))
    response.end()
    return
  }
  const frame = status === 200 ? { type: 'complete', data } : { type: 'error', status, ...data }
  response.end(JSON.stringify(frame) + '\n')
}

async function readJsonObject(request: IncomingMessage, limit: number): Promise<Record<string, unknown>> {
  const chunks: Buffer[] = []
  let length = 0
  for await (const chunk of request) {
    length += chunk.length
    if (length > limit) throw new Error('Input exceeds limit')
    chunks.push(chunk)
  }
  const input: unknown = JSON.parse(Buffer.concat(chunks).toString('utf8'))
  if (!input || typeof input !== 'object' || Array.isArray(input)) {
    throw new Error('Expected JSON object')
  }
  return input as Record<string, unknown>
}

type ValidatedRunRequest = {
  skill: SkillName
  mcpUrl: string
  executionToken: string
  task: AgentTaskInput
}

function parseRunRequest(body: Record<string, unknown>): ValidatedRunRequest {
  if (!isSkillName(body.skill)) {
    throw new Error('skill must be "rule-configuration", "analysis-topic", "recompute" or "arbitration"')
  }
  if (typeof body.mcpUrl !== 'string' || !body.mcpUrl.trim()) {
    throw new Error('mcpUrl is required')
  }
  validateMcpUrl(body.mcpUrl.trim())
  if (typeof body.executionToken !== 'string' || !body.executionToken.trim()) {
    throw new Error('executionToken is required')
  }

  let task: AgentTaskInput = {}
  if (body.task !== undefined) {
    if (!body.task || typeof body.task !== 'object' || Array.isArray(body.task)) {
      throw new Error('task must be an object')
    }
    const rawTask = body.task as Record<string, unknown>
    if (rawTask.title !== undefined && typeof rawTask.title !== 'string') {
      throw new Error('task.title must be a string')
    }
    if (rawTask.mode !== undefined && rawTask.mode !== 'preview' && rawTask.mode !== 'service') {
      throw new Error('task.mode must be "preview" or "service"')
    }
    if (rawTask.notes !== undefined && (!Array.isArray(rawTask.notes) || !rawTask.notes.every(n => typeof n === 'string'))) {
      throw new Error('task.notes must be an array of strings')
    }
    task = {
      title: rawTask.title as string | undefined,
      mode: rawTask.mode as 'preview' | 'service' | undefined,
      notes: rawTask.notes as string[] | undefined,
    }
  }

  return {
    skill: body.skill,
    mcpUrl: body.mcpUrl.trim(),
    executionToken: body.executionToken.trim(),
    task,
  }
}

function acceptsSse(acceptHeader: string | undefined): boolean {
  if (!acceptHeader) return false
  return acceptHeader.toLowerCase().includes('text/event-stream')
}

function acceptsNdjson(acceptHeader: string | undefined): boolean {
  if (!acceptHeader) return false
  return acceptHeader.toLowerCase().includes('application/x-ndjson')
}

function isJsonContentType(contentType: string | undefined): boolean {
  if (!contentType) return false
  return contentType.split(';')[0].trim().toLowerCase() === 'application/json'
}

// Upper bound for the per-request budget the platform may grant one run.
const maxRequestBudgetMs = 900_000

/**
 * Reads the run budget the platform sends for this attempt
 * (X-RuleHub-Pi-Budget-Ms, already short of its own deadline). The platform
 * gives a first attempt longer than a retry, so this takes precedence over
 * the per-skill default; an invalid value is ignored and a huge one capped.
 */
export function requestBudgetMs(header: string | string[] | undefined): number | undefined {
  if (typeof header !== 'string' || !/^\d{1,9}$/.test(header.trim())) return undefined
  const ms = Number(header.trim())
  if (ms < 1000) return undefined
  return Math.min(ms, maxRequestBudgetMs)
}

function runTimeoutMs(skill: SkillName): number {
  const configured = Number(process.env.RULEHUB_PI_RUN_TIMEOUT_MS || '')
  if (Number.isFinite(configured) && configured >= 1000) return configured
  // analysis-topic may fan out into multiple unit conclusions via get_unit_conclusions;
  // recompute runs inside a unit's submission gate, so it gets a shorter default
  // (Go normally passes its own budget in the request header).
  if (skill === 'analysis-topic') return 330_000
  if (skill === 'recompute') return 140_000
  if (skill === 'arbitration') return 85_000
  return 175_000
}

export type PiServerOptions = {
  token: string
  model?: Model<'openai-completions'>
  modelKey?: string
  skillsDir?: string
  runTimeoutMs?: number
  modelInactivityTimeoutMs?: number
}

export function createPiServer(options: PiServerOptions): Server {
  const expectedAuth = Buffer.from('Bearer ' + options.token)
  const modelKey = options.modelKey || 'local'

  return createServer({ headersTimeout: 5000, requestTimeout: 15000 }, async (request, response) => {
    const path = (request.url ?? '').split('?')[0]
    if (request.method === 'GET' && path === '/healthz') {
      respond(response, 200, { status: 'ok' })
      return
    }
    if (request.method !== 'POST' || path !== '/internal/v1/agent/run') {
      respond(response, 404, { error: 'not_found' })
      return
    }

    const auth = Buffer.from(request.headers.authorization ?? '')
    if (auth.length !== expectedAuth.length || !timingSafeEqual(auth, expectedAuth)) {
      respond(response, 401, { error: 'unauthorized' })
      return
    }
    if (!isJsonContentType(request.headers['content-type'])) {
      respond(response, 415, { error: 'expected_json' })
      return
    }

    const disconnect = new AbortController()
    response.once('close', () => disconnect.abort())

    let parsedRequest: ValidatedRunRequest
    try {
      const rawBody = await readJsonObject(request, inputLimit)
      parsedRequest = parseRunRequest(rawBody)
    } catch {
      if (!response.destroyed) respond(response, 400, { error: 'invalid_input' })
      return
    }

    if (!options.model) {
      respond(response, 503, { error: 'model_not_configured' })
      return
    }

    const timeout = options.runTimeoutMs ?? requestBudgetMs(request.headers['x-rulehub-pi-budget-ms']) ?? runTimeoutMs(parsedRequest.skill)
    const deadline = AbortSignal.timeout(timeout)
    const signal = AbortSignal.any([disconnect.signal, deadline])
    const requestIdHeader = request.headers['x-request-id']
    const requestId = typeof requestIdHeader === 'string' && /^req-[A-Za-z0-9_-]{16,64}$/.test(requestIdHeader)
      ? requestIdHeader
      : undefined
    const feedbackHeader = request.headers['x-rulehub-pi-feedback']
    const feedback = typeof feedbackHeader === 'string' && Object.hasOwn(repairFeedback, feedbackHeader)
      ? repairFeedback[feedbackHeader as keyof typeof repairFeedback]
      : undefined
    const activeModel = options.model
    // SSE: the conclusion API stream that Go relays verbatim to the caller.
    // NDJSON: the editor preview activity log. Plain JSON otherwise.
    const streamSse = acceptsSse(request.headers.accept)
    const streamActivity = !streamSse && acceptsNdjson(request.headers.accept)
    // Converts structured conclusion deltas into HTML answer fragments. The
    // public stream cannot retract text, so after a model resubmission live
    // fragments pause and the final message sends only what is still missing.
    const answerStream = new ConclusionHtmlStream()
    let sentAnswer = ''
    let streamPaused = false

    try {
      const result = await runUnifiedAgent({
        skill: parsedRequest.skill,
        mcpUrl: parsedRequest.mcpUrl,
        executionToken: parsedRequest.executionToken,
        task: parsedRequest.task,
        requestId,
        feedback,
        skillsDir: options.skillsDir,
        model: activeModel,
        modelInactivityTimeoutMs: options.modelInactivityTimeoutMs,
        signal,
        onActivity: streamActivity
          ? activity => writeActivity(response, activity)
          : undefined,
        onConclusionDelta: streamSse
          ? delta => {
              if (streamPaused) return
              const answer = answerStream.push(delta)
              if (!answer) return
              sentAnswer += answer
              writeSseEvent(response, 'message', { answer })
            }
          : undefined,
        onConclusionReset: streamSse
          ? () => {
              streamPaused = true
            }
          : undefined,
        streamFn: (_model, context, streamOptions) => streamSimple(activeModel, context, {
          ...streamOptions,
          apiKey: modelKey,
          temperature: 0,
          maxTokens: activeModel.maxTokens,
          cacheRetention: 'none',
          maxRetries: 0,
          timeoutMs: 44_000,
          fetch: (input, init) => fetch(input, { ...init, redirect: 'error' }),
        }),
      })
      if (streamSse) finishSseConclusion(response, result, sentAnswer)
      else finishAgentRun(response, 200, result)
    } catch (error) {
      if (response.destroyed) return
      if (deadline.aborted) {
        finishAgentRun(response, 504, { error: 'model_run_failed', reason: 'timeout' }, streamSse)
      } else if (error instanceof ModelNotConfiguredError) {
        finishAgentRun(response, 503, { error: 'model_not_configured' }, streamSse)
      } else if (error instanceof ModelProviderRejectedError) {
        finishAgentRun(response, 502, { error: 'model_provider_rejected' }, streamSse)
      } else if (error instanceof CandidateValidationLimitError) {
        finishAgentRun(response, 502, { error: 'model_output_invalid', reason: 'validation_limit' }, streamSse)
      } else if (error instanceof WorkflowIncompleteError) {
        finishAgentRun(response, 502, { error: 'model_run_failed', reason: error.reason }, streamSse)
      } else if (error instanceof McpError) {
        finishAgentRun(response, 502, { error: 'model_run_failed', reason: 'incomplete' }, streamSse)
      } else {
        finishAgentRun(response, 502, { error: 'model_run_failed' }, streamSse)
      }
    }
  })
}

const isEntrypoint = process.argv[1] && resolve(process.argv[1]) === fileURLToPath(import.meta.url)

if (isEntrypoint) {
  const token = readSecret('RULEHUB_PI_TOKEN', process.env.RULEHUB_PI_GENERATE_TOKEN === '1')
  if (!token) throw new Error('Set RULEHUB_PI_TOKEN or RULEHUB_PI_TOKEN_FILE')
  const model = configureModel()
  const modelKey = readSecret('RULEHUB_PI_MODEL_API_KEY') || 'local'
  const port = Number(process.env.RULEHUB_PI_PORT || '8091')
  const host = process.env.RULEHUB_PI_HOST || '127.0.0.1'
  createPiServer({ token, model, modelKey }).listen(port, host)
}
