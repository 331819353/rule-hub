import { Agent, type AgentTool, type StreamFn } from '@earendil-works/pi-agent-core'
import { type AssistantMessage, type AssistantMessageEvent, type Model, type ProviderResponse } from '@earendil-works/pi-ai'
import { createAssistantMessageEventStream } from '@earendil-works/pi-ai/utils/event-stream'
import { isContextOverflow } from '@earendil-works/pi-ai/utils/overflow'
import { isRetryableAssistantError } from '@earendil-works/pi-ai/utils/retry'
import { randomBytes } from 'node:crypto'
import { setTimeout as delay } from 'node:timers/promises'
import { McpClient, McpError, type McpToolCallResult, type McpToolDefinition } from './mcp-client.js'
import { ConclusionStreamParser, type ConclusionStreamDelta } from './conclusion-stream-parser.js'
import { contextBudget, pruneToolResults, type PruneOptions } from './context-budget.js'
import { loadSkill, type SkillName } from './skills.js'

export type { ConclusionStreamDelta }

const defaultMaxTurns = 24
/**
 * Extra turns granted for each submission the platform sends back (processing
 * verification, statement checks, number reconciliation). A rejection late in
 * the run must still leave room to re-process, recompute and resubmit; the
 * gates themselves cap how many rejections there can be.
 */
const repairTurnsPerRejection = 6
/** Upper bound on the extra repair turns, whatever the number of rejections. */
const maxRepairTurns = 18

/**
 * Turns before the turn limit at which a recompute run that has not finished
 * is told to save what it has and submit, so the results it proved are kept.
 */
const recomputeWrapUpTurns = 4

/**
 * Turns before the turn limit at which any other run that has not submitted
 * yet is told to stop adjusting and submit what it has. Without it a run
 * stuck on a check it cannot satisfy (for example an assertion that
 * misreads the rule) spends every turn retrying and delivers nothing; once
 * submitted, the platform's last-chance rule delivers the conclusion with
 * the failed checks marked unverified.
 */
const submitWrapUpTurns = 4

const defaultMaxSubmissions = 5
// finalSubmissionArg marks a submit call as the run's last chance; the
// platform then delivers instead of rejecting (see execute below).
const finalSubmissionArg = 'platformFinalSubmission'
const defaultMaxModelRetries = 2
const defaultModelInactivityTimeoutMs = 25_000
const maxRetryDelayMs = 2_000
const maxToolTextChars = 48_000
/**
 * Times one turn is re-sent with a tighter context after the provider reports
 * a context overflow; each retry shrinks the message budget to
 * overflowShrinkRatio of what was sent.
 */
const maxOverflowRetries = 2
const overflowShrinkRatio = 0.6
/**
 * Context reads: pruned only after every other older tool result, since the
 * rules and design they return guide the whole run.
 */
const contextReadTools = ['get_unit_context', 'get_unit_context_part', 'get_group_findings', 'get_topic_context', 'get_unit_conclusion_detail']
export const maxResultBytes = 128 * 1024

export class CandidateValidationLimitError extends Error {
  constructor(message = 'Pi Agent reached the candidate validation limit') {
    super(message)
    this.name = 'CandidateValidationLimitError'
  }
}

export class ModelProviderRejectedError extends Error {
  constructor(message = 'Model provider rejected the request') {
    super(message)
    this.name = 'ModelProviderRejectedError'
  }
}

export class WorkflowIncompleteError extends Error {
  constructor(readonly reason: 'model_stopped' | 'turn_limit' | 'incomplete' | 'context_overflow') {
    super('Pi Agent workflow did not complete: ' + reason)
    this.name = 'WorkflowIncompleteError'
  }
}

export type ActivityStage = 'planning' | 'executing' | 'validating' | 'repairing' | 'reviewing' | 'retrying'

export type WorkflowActivity = {
  stage: ActivityStage
  message: string
  modelAttempt?: number
}

export type AgentTaskInput = {
  title?: string
  mode?: 'preview' | 'service'
  notes?: string[]
}

export type AgentRunOptions = {
  skill: SkillName
  mcpUrl: string
  executionToken: string
  task?: AgentTaskInput
  requestId?: string
  feedback?: string
  skillsDir?: string
  skillInstructions?: string
  model: Model<'openai-completions'>
  streamFn: StreamFn
  signal: AbortSignal
  onActivity?: (activity: WorkflowActivity) => void
  onConclusionDelta?: (delta: ConclusionStreamDelta) => void
  onConclusionReset?: (reason: string) => void
  fetchImpl?: typeof fetch
  maxTurns?: number
  maxSubmissions?: number
  maxModelRetries?: number
  modelInactivityTimeoutMs?: number
}

const skillLabels: Record<SkillName, string> = {
  'rule-configuration': '规则配置分析',
  'analysis-topic': '分析主题综合',
  recompute: '独立重算核对',
  arbitration: '争议仲裁',
}

const expectedSubmitTools: Record<SkillName, string> = {
  'rule-configuration': 'submit_unit_conclusion',
  'analysis-topic': 'submit_topic_conclusion',
  recompute: 'submit_recomputation',
  arbitration: 'submit_verdicts',
}

const expectedContextTools: Record<SkillName, string> = {
  'rule-configuration': 'get_unit_context',
  'analysis-topic': 'get_topic_context',
  recompute: 'get_recompute_context',
  arbitration: 'get_arbitration_context',
}

const knownToolLabels: Record<string, string> = {
  get_unit_context: '读取分析单元上下文',
  process_dataset: '加工数据集',
  declare_assertions: '声明规则断言',
  verify_processing: '核验加工结果',
  compute: '精确计算',
  query_dataset: '查询聚合数据',
  submit_unit_conclusion: '提交单元结论',
  get_unit_context_part: '分批读取单元上下文',
  get_group_findings: '读取分组分析发现',
  get_topic_context: '读取分析主题上下文',
  get_unit_conclusions: '获取分析单元结论',
  get_unit_conclusion_detail: '读取单元结论详情',
  submit_topic_conclusion: '提交主题结论',
  get_recompute_context: '读取独立重算任务',
  run_sql: '执行只读 SQL',
  record_recomputation: '保存重算结果',
  get_arbitration_context: '读取仲裁任务',
  submit_verdicts: '提交仲裁裁定',
  submit_recomputation: '提交重算结果',
}

const activityBytes = 1800

const inlineHtmlTagPattern = /<\/?(?:span|strong|b|em|i|u|s|del|mark)\b[^>]*>/gi

export function stripInlineHtmlTags(text: string): string {
  return text.replace(inlineHtmlTagPattern, '')
}

export function clipActivity(text: string, keep: 'head' | 'tail' = 'head', limit = activityBytes): string {
  const clean = stripInlineHtmlTags(text).replace(/\s+/g, ' ').trim()
  if (Buffer.byteLength(clean) <= limit) return clean
  const chars = [...clean]
  const out: string[] = []
  let bytes = Buffer.byteLength('…')
  for (const char of keep === 'head' ? chars : chars.reverse()) {
    bytes += Buffer.byteLength(char)
    if (bytes > limit) break
    out.push(char)
  }
  return keep === 'head' ? out.join('') + '…' : '…' + out.reverse().join('')
}

export function summarizeArgs(args: unknown): string {
  if (!args || typeof args !== 'object') return ''
  const value = (v: unknown): string => {
    if (typeof v === 'string') {
      const plain = stripInlineHtmlTags(v).replace(/\s+/g, ' ').trim()
      return plain.length > 80 ? `${plain.slice(0, 60)}…（${plain.length} 字）` : plain
    }
    if (Array.isArray(v)) {
      return v.length && v.every(item => typeof item === 'string')
        ? `[${v.slice(0, 3).map(value).join('、')}${v.length > 3 ? ` 等 ${v.length} 项` : ''}]`
        : `${v.length} 项`
    }
    if (v && typeof v === 'object') return `{${Object.keys(v).slice(0, 4).join('、')}}`
    return String(v)
  }
  return Object.entries(args as Record<string, unknown>).map(([key, v]) => `${key}=${value(v)}`).join('；')
}

function isPlainObject(value: unknown): value is Record<string, unknown> {
  return Boolean(value) && typeof value === 'object' && !Array.isArray(value)
}

function asRecord(value: unknown): Record<string, unknown> {
  return isPlainObject(value) ? value : {}
}

function tryParseJson(text: string): unknown {
  const trimmed = text.trim()
  if (!trimmed || (!trimmed.startsWith('{') && !trimmed.startsWith('['))) return undefined
  try {
    return JSON.parse(trimmed)
  } catch {
    return undefined
  }
}

function formatRejectionFeedback(payload: unknown, fallbackText: string): string {
  if (isPlainObject(payload)) {
    const parts: string[] = []
    if (typeof payload.feedback === 'string' && payload.feedback.trim()) {
      parts.push(payload.feedback.trim())
    }
    if (Array.isArray(payload.errors)) {
      const errs = payload.errors.filter((item): item is string => typeof item === 'string' && item.trim().length > 0)
      if (errs.length) parts.push(errs.join('；'))
    }
    if (typeof payload.message === 'string' && payload.message.trim() && !parts.length) {
      parts.push(payload.message.trim())
    }
    if (parts.length) return parts.join('：')
  }
  return fallbackText.trim() || '提交的结论没有可输出的内容，请补全后重新提交。'
}

export type SubmitExtraction =
  | { accepted: true; conclusion: Record<string, unknown> }
  | { accepted: false; feedback: string }

/**
 * Extracts an accepted canonical conclusion from a submit_* MCP tools/call result.
 * Supports both `{ accepted: true, conclusion: {...} }` (in structuredContent or JSON text)
 * and a direct canonical conclusion object `{ title, sections, ... }`.
 */
export function extractAcceptedConclusion(result: McpToolCallResult): SubmitExtraction {
  const parsed = result.structuredContent !== undefined ? result.structuredContent : tryParseJson(result.text)
  if (result.isError) {
    return { accepted: false, feedback: formatRejectionFeedback(parsed, result.text) }
  }
  if (isPlainObject(parsed)) {
    if (parsed.accepted === false) {
      return { accepted: false, feedback: formatRejectionFeedback(parsed, result.text) }
    }
    if (parsed.accepted === true) {
      if (isPlainObject(parsed.conclusion)) {
        return { accepted: true, conclusion: parsed.conclusion }
      }
      if (isPlainObject(parsed.report)) {
        return { accepted: true, conclusion: parsed.report }
      }
      if (isPlainObject(parsed.result)) {
        return { accepted: true, conclusion: parsed.result }
      }
      return { accepted: false, feedback: '平台返回 accepted=true 但缺少有效的 conclusion 结构。' }
    }
    if (typeof parsed.title === 'string' && Array.isArray(parsed.sections)) {
      return { accepted: true, conclusion: parsed }
    }
  }
  return { accepted: false, feedback: formatRejectionFeedback(parsed, result.text) }
}

function modelFailure(message: AssistantMessage, response: ProviderResponse | undefined, timedOut: boolean) {
  if (timedOut && message.stopReason === 'aborted') return 'retryable'
  if (message.stopReason !== 'error') return undefined
  if (response?.headers['x-should-retry'] === 'false') return 'rejected'
  const status = response?.status
  if (status !== undefined && (status < 200 || status >= 300)) {
    if (status === 429) return isRetryableAssistantError(message) ? 'retryable' : 'rejected'
    return status === 408 || status === 409 || status >= 500 ? 'retryable' : 'rejected'
  }
  return isRetryableAssistantError(message) ? 'retryable' : undefined
}

function retryDelay(response: ProviderResponse | undefined, retries: number) {
  const headers = response?.headers
  const milliseconds = Number.parseFloat(headers?.['retry-after-ms'] ?? '')
  if (Number.isFinite(milliseconds)) return Math.max(0, milliseconds)
  const retryAfter = headers?.['retry-after']
  if (retryAfter) {
    const seconds = Number(retryAfter)
    const requested = Number.isFinite(seconds) ? seconds * 1000 : Date.parse(retryAfter) - Date.now()
    if (Number.isFinite(requested)) return Math.max(0, requested)
  }
  return 200 * 2 ** retries
}

function toolText(result: unknown): string {
  const content = (result as { content?: { type: string; text?: string }[] } | undefined)?.content ?? []
  return content.filter(part => part.type === 'text').map(part => part.text ?? '').join(' ')
}

function truncateToolText(text: string): string {
  if (text.length <= maxToolTextChars) return text
  return text.slice(0, maxToolTextChars) + '…（结果过长已截断，请缩小查询范围或增加筛选/聚合条件）'
}

function pickSubmitTool(skill: SkillName, tools: McpToolDefinition[]): string {
  const preferred = expectedSubmitTools[skill]
  if (tools.some(tool => tool.name === preferred)) return preferred
  const fallback = tools.find(tool => tool.name.startsWith('submit_'))
  if (!fallback) {
    throw new McpError(`MCP server for skill "${skill}" did not expose a submit_* conclusion tool`, 'missing_submit_tool')
  }
  return fallback.name
}

function pickContextTool(skill: SkillName, tools: McpToolDefinition[]): string {
  const preferred = expectedContextTools[skill]
  if (tools.some(tool => tool.name === preferred)) return preferred
  return tools.find(tool => tool.name.startsWith('get_'))?.name ?? tools[0]?.name ?? preferred
}

export async function runUnifiedAgent(options: AgentRunOptions): Promise<Record<string, unknown>> {
  const {
    skill,
    mcpUrl,
    executionToken,
    task = {},
    requestId,
    feedback,
    skillsDir,
    skillInstructions,
    model,
    streamFn,
    signal,
    onActivity,
    onConclusionDelta,
    onConclusionReset,
    fetchImpl,
    maxTurns = defaultMaxTurns,
    maxSubmissions = defaultMaxSubmissions,
    maxModelRetries = defaultMaxModelRetries,
    modelInactivityTimeoutMs = defaultModelInactivityTimeoutMs,
  } = options

  const started = performance.now()
  const sessionId = 'pi_' + randomBytes(16).toString('hex')
  let stage: ActivityStage | 'completed' = 'planning'
  let turns = 0
  let toolCalls = 0
  let submissions = 0
  let rejected = 0
  let toolErrors = 0
  let attempts = 0
  let meteredAttempts = 0
  let modelRetries = 0
  let estimatedUSD = 0
  let providerRejected = false
  let contextLoaded = false
  let textOnlyTurns = 0
  let entries = 0
  let completed: Record<string, unknown> | undefined
  let mcpFatalError: McpError | undefined
  // Cast prevents TypeScript from narrowing across Agent callbacks.
  let failure = 'incomplete' as 'incomplete' | 'model_stopped' | 'turn_limit' | 'provider_rejected' | 'validation_limit' | 'mcp_error' | 'context_overflow'
  // Context budget state: set once the system prompt and tools are known.
  let budgetTokens = Number.POSITIVE_INFINITY
  let pruneOptions: PruneOptions = {}
  let prunedResults = 0
  let overflowRetries = 0
  let contextOverflow = false
  const tokens = { input: 0, output: 0, cacheRead: 0, cacheWrite: 0 }
  const labels = new Map<string, string>()

  const log = (message: string, id?: number, at: ActivityStage | 'completed' = stage) => {
    if (!onActivity || signal.aborted || at === 'completed' || !message) return
    onActivity({ stage: at, message: clipActivity(message), ...(id ? { modelAttempt: id } : {}) })
  }

  signal.throwIfAborted()

  const loadedInstructions = skillInstructions?.trim() || loadSkill(skill, skillsDir).instructions
  log(`加载技能「${skillLabels[skill]}」并连接 MCP 工具服务。`, undefined, 'planning')

  const mcp = new McpClient(mcpUrl, executionToken, { fetchImpl })
  let discoveredTools: McpToolDefinition[]
  try {
    await mcp.initialize(signal)
    discoveredTools = await mcp.listTools(signal)
  } catch (error) {
    failure = 'mcp_error'
    console.info(JSON.stringify({
      event: 'pi_agent_run',
      requestId,
      sessionId,
      skill,
      mode: task.mode ?? 'preview',
      status: signal.aborted ? 'aborted' : 'mcp_error',
      model: model.id,
      error: error instanceof Error ? error.message : String(error),
      durationMs: Math.round(performance.now() - started),
    }))
    throw error
  }

  if (!discoveredTools.length) {
    failure = 'mcp_error'
    throw new McpError(`MCP server for skill "${skill}" returned no tools`, 'empty_tools_list')
  }

  const submitToolName = pickSubmitTool(skill, discoveredTools)
  const contextToolName = pickContextTool(skill, discoveredTools)
  stage = 'executing'
  log(`已挂载 ${discoveredTools.length} 个 MCP 工具（${discoveredTools.map(t => knownToolLabels[t.name] ?? t.name).join('、')}）。`, undefined, 'executing')

  const internalAbort = new AbortController()
  const runSignal = AbortSignal.any([signal, internalAbort.signal])

  let streamedConclusion = false
  let submitParser: { contentIndex: number; parser: ConclusionStreamParser } | undefined
  const resetStreamedConclusion = (reason: string) => {
    submitParser = undefined
    if (!streamedConclusion) return
    streamedConclusion = false
    if (!runSignal.aborted) onConclusionReset?.(reason)
  }

  // Repeated identical failing calls: the model retrying the same arguments
  // after the same error learns nothing; after the second repeat the error it
  // gets back says so, so it changes the arguments or its approach.
  const failedCalls = new Map<string, number>()
  const repeatNotice = (name: string, args: unknown, failed: boolean): string => {
    const key = name + '\u0000' + JSON.stringify(args ?? null)
    if (!failed) {
      failedCalls.delete(key)
      return ''
    }
    const count = (failedCalls.get(key) ?? 0) + 1
    failedCalls.set(key, count)
    return count >= 3
      ? `\n\n注意：这是第 ${count} 次用完全相同的参数调用并得到同样的错误。不要原样重试：请按错误信息修改参数（例如改用错误中列出的可用字段，或换用包含所需字段的数据集），或换一种加工方式。`
      : ''
  }

  const agentTools: AgentTool<any>[] = discoveredTools.map(def => {
    const label = knownToolLabels[def.name] ?? def.name
    labels.set(def.name, label)
    const isSubmit = def.name === submitToolName

    return {
      name: def.name,
      label,
      description: def.description?.trim() || `调用 MCP 工具 ${def.name}`,
      parameters: def.inputSchema,
      execute: async (_toolCallId: string, args: unknown, toolSignal?: AbortSignal) => {
        toolCalls++
        const effectiveSignal = toolSignal ? AbortSignal.any([runSignal, toolSignal]) : runSignal
        if (isSubmit) {
          submissions++
          log(`第 ${submissions} 次提交「${label}」。`, undefined, 'validating')
        }
        let result: McpToolCallResult
        // The platform must not send back the last submission this run can
        // make (the submission cap, or no turn left to repair after another
        // rejection): it delivers it with its checks marked unverified rather
        // than losing the conclusion. The flag is always set here, so the
        // model cannot set it itself.
        let callArgs = asRecord(args)
        if (isSubmit) {
          const lastChance = submissions >= maxSubmissions ||
            turns >= maxTurns + Math.min((rejected + 1) * repairTurnsPerRejection, maxRepairTurns)
          callArgs = { ...callArgs, [finalSubmissionArg]: lastChance }
        }
        try {
          result = await mcp.callTool(def.name, callArgs, effectiveSignal)
        } catch (error) {
          if (signal.aborted) throw error
          if (error instanceof McpError && (error.status === 401 || error.status === 403)) {
            mcpFatalError = error
            failure = 'mcp_error'
            internalAbort.abort(error)
            throw error
          }
          const message = error instanceof Error ? error.message : String(error)
          if (isSubmit) {
            rejected++
            stage = 'repairing'
            resetStreamedConclusion('retry')
            log(`第 ${submissions} 次提交调用失败：${message}`, undefined, 'repairing')
          }
          return { content: [{ type: 'text' as const, text: message }], details: null, isError: true }
        }

        if (!isSubmit) {
          if (!result.isError && def.name.startsWith('get_')) {
            contextLoaded = true
          }
          const text = truncateToolText(result.text || (result.isError ? '工具执行失败' : '{}')) + repeatNotice(def.name, args, result.isError)
          return {
            content: [{ type: 'text' as const, text }],
            details: null,
            isError: result.isError,
          }
        }

        const extracted = extractAcceptedConclusion(result)
        if (!extracted.accepted) {
          rejected++
          stage = 'repairing'
          resetStreamedConclusion('retry')
          log(`第 ${submissions} 次提交被退回：${extracted.feedback}`, undefined, 'repairing')
          return {
            content: [{ type: 'text' as const, text: extracted.feedback }],
            details: null,
            isError: true,
          }
        }

        const encodedBytes = Buffer.byteLength(JSON.stringify(extracted.conclusion))
        if (encodedBytes > maxResultBytes) {
          rejected++
          stage = 'repairing'
          resetStreamedConclusion('retry')
          const feedbackText = `提交的结论体积（${encodedBytes} 字节）超出上限（${maxResultBytes} 字节），请精简后重新提交。`
          log(`第 ${submissions} 次提交未通过校验，退回修正：${feedbackText}`, undefined, 'repairing')
          return {
            content: [{ type: 'text' as const, text: feedbackText }],
            details: null,
            isError: true,
          }
        }

        completed = extracted.conclusion
        stage = 'completed'
        log(`第 ${submissions} 次提交已交付。`, undefined, 'reviewing')
        return {
          content: [{ type: 'text' as const, text: '结论已通过校验并交付。' }],
          details: null,
          terminate: true,
        }
      },
    }
  })

  const live = new Map<number, { id: number; prefix: string; text: string; at: number; tool?: string; isSubmit?: boolean }>()
  const flush = (index: number, final = false) => {
    const entry = live.get(index)
    if (!entry || !entry.text.trim()) return
    entry.at = performance.now()
    const body = entry.tool !== undefined
      ? (entry.isSubmit || final
          ? `（已写 ${entry.text.length} 字）`
          : `（已写 ${entry.text.length} 字）：${clipActivity(entry.text, 'tail', 240)}`)
      : clipActivity(entry.text, final ? 'head' : 'tail', activityBytes - 200)
    log(entry.prefix + body, entry.id)
  }

  const logResponse = (event: AssistantMessageEvent) => {
    switch (event.type) {
      case 'thinking_start':
      case 'text_start':
        live.set(event.contentIndex, {
          id: ++entries,
          prefix: event.type === 'thinking_start' ? '思考：' : '说明：',
          text: '',
          at: -Infinity,
        })
        return
      case 'toolcall_start': {
        const call = event.partial.content[event.contentIndex]
        const name = call?.type === 'toolCall' ? call.name : ''
        const tool = labels.get(name) ?? (name || '工具调用')
        live.set(event.contentIndex, {
          id: ++entries,
          prefix: `正在编写「${tool}」的参数`,
          text: '',
          at: -Infinity,
          tool,
          isSubmit: name === submitToolName,
        })
        return
      }
      case 'thinking_delta':
      case 'text_delta':
      case 'toolcall_delta': {
        const entry = live.get(event.contentIndex)
        if (!entry) return
        entry.text += event.delta
        if (performance.now() - entry.at >= 1000) flush(event.contentIndex)
        return
      }
      case 'thinking_end':
      case 'text_end': {
        const entry = live.get(event.contentIndex)
        if (entry) entry.text = event.content
        flush(event.contentIndex, true)
        live.delete(event.contentIndex)
        return
      }
      case 'toolcall_end': {
        const entry = live.get(event.contentIndex)
        live.delete(event.contentIndex)
        if (!entry) return
        const summary = summarizeArgs(event.toolCall.arguments)
        log(`已准备「${entry.tool}」参数（${entry.text.length} 字）${summary ? '：' + summary : ''}`, entry.id)
      }
    }
  }

  const ensureSubmitParser = (contentIndex: number, name: string) => {
    if (!onConclusionDelta || name !== submitToolName) return undefined
    if (submitParser?.contentIndex === contentIndex) return submitParser.parser
    if (streamedConclusion) resetStreamedConclusion('retry')
    const parser = new ConclusionStreamParser(delta => {
      if (runSignal.aborted) return
      streamedConclusion = true
      onConclusionDelta(delta)
    })
    submitParser = { contentIndex, parser }
    return parser
  }

  const streamConclusionEvent = (event: AssistantMessageEvent) => {
    if (!onConclusionDelta || runSignal.aborted) return
    switch (event.type) {
      case 'toolcall_start': {
        const call = event.partial.content[event.contentIndex]
        const name = call?.type === 'toolCall' ? call.name : ''
        ensureSubmitParser(event.contentIndex, name)
        return
      }
      case 'toolcall_delta': {
        const call = event.partial.content[event.contentIndex]
        const name = call?.type === 'toolCall' ? call.name : ''
        const parser = submitParser?.contentIndex === event.contentIndex
          ? submitParser.parser
          : ensureSubmitParser(event.contentIndex, name)
        parser?.push(event.delta)
        return
      }
      case 'toolcall_end': {
        if (submitParser?.contentIndex === event.contentIndex) {
          submitParser.parser.finish()
          submitParser = undefined
        }
        return
      }
    }
  }

  const streamWithRetry: StreamFn = async (reqModel, requestContext, reqOptions) => {
    let context = requestContext
    for (;;) {
      let response: ProviderResponse | undefined
      const attemptDeadline = new AbortController()
      const timeout = setTimeout(() => attemptDeadline.abort(), modelInactivityTimeoutMs)
      let stream
      let message: AssistantMessage
      try {
        attempts++
        log(`第 ${turns} 轮：已向模型发出请求，等待回复。`)
        stream = await streamFn(reqModel, context, {
          ...reqOptions,
          signal: AbortSignal.any([reqOptions?.signal ?? runSignal, attemptDeadline.signal]),
          onResponse: (result, m) => {
            timeout.refresh()
            response = result
            return reqOptions?.onResponse?.(result, m)
          },
          onProviderStreamEvent: (event, m) => {
            timeout.refresh()
            return reqOptions?.onProviderStreamEvent?.(event, m)
          },
        })
        const events: AssistantMessageEvent[] = []
        for await (const event of stream) {
          events.push(event)
          if (onActivity && !runSignal.aborted) logResponse(event)
          if (onConclusionDelta && !runSignal.aborted) streamConclusionEvent(event)
        }
        live.clear()
        submitParser = undefined
        message = await stream.result()
        const replay = createAssistantMessageEventStream()
        for (const event of events) replay.push(event)
        replay.end(message)
        stream = replay
        if (message.usage?.totalTokens > 0) {
          meteredAttempts++
          for (const key of Object.keys(tokens) as Array<keyof typeof tokens>) {
            tokens[key] += message.usage[key]
          }
          estimatedUSD += message.usage.cost.total
        }
      } finally {
        clearTimeout(timeout)
      }

      if (runSignal.aborted) return stream
      // Context overflow: re-send the turn with older tool results replaced by
      // placeholders, under a tighter budget kept for the rest of the run.
      // When nothing is left to prune the run ends as context_overflow, which
      // the platform retries with feedback instead of treating it as a
      // provider rejection.
      if (isContextOverflow(message, model.contextWindow)) {
        providerRejected = false
        const sent = pruneToolResults(context.messages, Number.POSITIVE_INFINITY).tokens
        budgetTokens = Math.min(budgetTokens, Math.floor(sent * overflowShrinkRatio))
        const pruned = overflowRetries < maxOverflowRetries
          ? pruneToolResults(context.messages, budgetTokens, pruneOptions)
          : undefined
        if (!pruned?.pruned) {
          contextOverflow = true
          return stream
        }
        overflowRetries++
        prunedResults += pruned.pruned
        context = { ...context, messages: pruned.messages }
        resetStreamedConclusion('retry')
        log(`第 ${turns} 轮请求超出模型上下文长度，已省略 ${pruned.pruned} 条较早的工具结果后重新发送。`, undefined, 'retrying')
        continue
      }
      const reason = modelFailure(message, response, attemptDeadline.signal.aborted)
      providerRejected = reason === 'rejected'
      if (reason !== 'retryable') return stream
      const wait = retryDelay(response, modelRetries)
      if (wait > maxRetryDelayMs) {
        providerRejected = true
        return stream
      }
      if (modelRetries >= maxModelRetries) return stream
      resetStreamedConclusion('retry')
      log(
        `第 ${turns} 轮模型请求中断（${message.errorMessage ? clipActivity(message.errorMessage, 'head', 300) : '无响应'}），${wait / 1000} 秒后开始第 ${modelRetries + 1} 次重试。`,
        undefined,
        'retrying',
      )
      try {
        await delay(wait, undefined, { signal: runSignal })
      } catch {
        return stream
      }
      modelRetries++
    }
  }

  const feedbackSuffix = feedback?.trim() ? `\n\n平台对上次运行的补充反馈：${feedback.trim()}` : ''
  // How the design guides the run. The design is an analysis brief (what to
  // look at, which metrics and thresholds matter), not text to re-emit, so the
  // prompt asks the agent to understand it and write from data, and leaves the
  // section layout to the agent unless the author declared display titles.
  const designName = skill === 'analysis-topic' ? 'topicDesign' : 'designMarkdown'
  const evidenceSource = skill === 'analysis-topic' ? '各单元结论与证据' : 'process_dataset 加工结果与 query_dataset 查到的数据'
  const structureConstraint = `\n- 当 defaultDesign=false 时，${designName} 是作者给你的分析指引：说明要分析什么、关注哪些指标与维度、按什么口径与阈值判断。请先理解其意图，再依据${evidenceSource}用自己的话写出发现与判断；不要复述、摘抄或仅改排版地搬运设计思路原文，文案模板与示例数值须换成真实结果。\n- 板块的数量、标题与版式按分析结果自行组织；仅当上下文返回 expectedSections（作者明确声明的展示标题）时，需包含这些板块并保持顺序，sectionRequirements 只用于理解各板块要回答什么。\n- 撰写前先结合数据情况与设计意图确定展示的结构层级（板块 → 要点 → 必要明细），再按该结构用数据逐项丰富结论；结构只是工作提纲，不要输出提纲本身。`
  // The recompute skill derives figures with SQL and writes no conclusion, so
  // it gets its own run constraints instead of the conclusion-writing ones.
  const recomputeConstraints = `${loadedInstructions}

运行约束：
- 只通过当前挂载的 MCP 工具工作：先调用 ${contextToolName}，用少量 run_sql 弄清数据结构，然后把每个编号的 SQL 直接写进 record_recomputation 分批保存（每批 10–15 个，平台会执行并返回取值，不必先用 run_sql 试算同一条 SQL），全部保存后调用 ${submitToolName} 结束。
- 轮数有限：尽早开始保存，算出一批就保存一批；已保存的结果在任何情况下都会被采用。
- 数字只能来自 SQL 的执行结果，不要心算、估算或手写数字；平台会重新执行你提交的 SQL 取值。
- 若 ${submitToolName} 返回错误，只需按反馈补交缺少或出错的编号，不要仅用纯文本结束。${feedbackSuffix}`
  // The arbitration skill judges disputed figures and writes no conclusion.
  const arbitrationConstraints = `${loadedInstructions}

运行约束：
- 只通过当前挂载的 MCP 工具工作：先调用 ${contextToolName}，用 run_sql 在原始数据上核对双方口径，最后调用 ${submitToolName} 一次性提交全部编号的裁定。
- 只依据规则原文、设计思路、参数与原始数据裁定；裁定结论方正确时必须附上得出该数字的 SQL。
- 若 ${submitToolName} 返回错误，请按反馈修正后重新提交全部编号，不要仅用纯文本结束。${feedbackSuffix}`
  const systemPrompt = skill === 'recompute' ? recomputeConstraints : skill === 'arbitration' ? arbitrationConstraints : `${loadedInstructions}

运行约束：
- 请严格通过当前挂载的 MCP 工具完成上下文获取、数据查询与结论交付；最终结论必须调用 ${submitToolName} 提交，提交即交付。
- 读取/查询类工具可按需多次或同轮组合调用；提交类工具 ${submitToolName} 每轮仅调用一次。
- 若 ${submitToolName} 返回错误，请根据反馈补全内容后重新提交，不要仅用纯文本结束。
- 所有输出内容（标题、板块标题、正文、表头与单元格）必须严格使用简体中文，不得输出繁体中文。
- 落实样式规则时请直接在文本中使用安全白名单行内 HTML（如 <span class="badge critical">高危</span>、<span style="color:#d93025;font-weight:bold">77.77%</span>、<strong>重点</strong>），不要输出未渲染的 Markdown **加粗** 语法。${structureConstraint}${feedbackSuffix}`

  budgetTokens = contextBudget(
    model.contextWindow,
    model.maxTokens,
    systemPrompt + JSON.stringify(agentTools.map(tool => ({ name: tool.name, description: tool.description, parameters: tool.parameters }))),
  ).messageTokens
  pruneOptions = {
    pinnedTools: new Set([contextToolName, ...contextReadTools]),
    keptTools: new Set([submitToolName]),
    describeArgs: summarizeArgs,
  }

  const agent = new Agent({
    sessionId,
    initialState: {
      model,
      messages: [],
      systemPrompt,
      tools: agentTools,
    },
    toolExecution: 'sequential',
    identity: { attribution: null },
    streamFn: streamWithRetry,
    // Keep each request within the context budget (see context-budget.ts).
    // Must not throw: on any error the messages go out unchanged.
    transformContext: async messages => {
      try {
        const result = pruneToolResults(messages, budgetTokens, pruneOptions)
        if (result.pruned > prunedResults) {
          log(`对话内容接近模型上下文上限，已省略 ${result.pruned} 条较早的工具结果（数据仍可重新读取）。`, undefined, 'executing')
        }
        prunedResults = Math.max(prunedResults, result.pruned)
        return result.messages
      } catch {
        return messages
      }
    },
    prepareRequest: () => { turns++ },
    // Gate submit calls by what else the same assistant message asked for:
    // - submit mixed with read/query tools: block every call, because the
    //   conclusion was written before the model saw those results;
    // - several submit calls only (the model restarted its draft mid-message):
    //   keep the last one, whose deltas are the ones currently streamed, and
    //   skip the earlier drafts without a reset, so the caller is not made to
    //   redraw and the model does not have to rewrite the same conclusion.
    beforeToolCall: async ({ assistantMessage, toolCall: { id, name } }) => {
      if (name === submitToolName) {
        const allCalls = assistantMessage.content.filter(part => part.type === 'toolCall')
        if (allCalls.some(call => call.name !== submitToolName)) {
          resetStreamedConclusion('retry')
          return { block: true, reason: `请先完成其他工具查询并查看返回结果，再单独调用 ${submitToolName} 提交结论。` }
        }
        if (allCalls.at(-1)?.id !== id) {
          return { block: true, reason: `同一轮内多次调用 ${submitToolName}，已忽略此前的草稿，仅采用最后一次提交。` }
        }
        if (submissions >= maxSubmissions) {
          resetStreamedConclusion('retry')
          return { block: true, reason: '结论提交次数已达上限。' }
        }
      }
    },
    finishTurn: ({ message, toolResults }) => {
      toolErrors += toolResults.filter(result => result.isError).length
      if (completed || runSignal.aborted) return { action: 'end' }
      if (message.stopReason === 'error' || message.stopReason === 'aborted') {
        failure = contextOverflow ? 'context_overflow' : providerRejected ? 'provider_rejected' : 'model_stopped'
        return { action: 'end' }
      }
      if (submissions >= maxSubmissions) {
        failure = 'validation_limit'
        return { action: 'end' }
      }
      // Each rejection by a platform gate buys repair turns, bounded overall.
      const turnLimit = maxTurns + Math.min(rejected * repairTurnsPerRejection, maxRepairTurns)
      if (turns >= turnLimit) {
        failure = 'turn_limit'
        return { action: 'end' }
      }
      // A recompute run close to its limit saves what it has and finishes;
      // whatever it recorded is kept even if it then runs out.
      if (skill === 'recompute' && turns === turnLimit - recomputeWrapUpTurns) {
        log(`剩余 ${recomputeWrapUpTurns} 轮，提示保存已算出的结果并结束。`, undefined, 'executing')
        agent.steer({
          role: 'user',
          content: `只剩 ${recomputeWrapUpTurns} 轮：请立即停止探查，用 record_recomputation 保存所有已能写出 SQL 的编号，其余编号填写 unresolved 说明原因，然后调用 ${submitToolName} 结束。`,
          timestamp: Date.now(),
        })
      }
      if (skill !== 'recompute' && submissions === 0 && turns === turnLimit - submitWrapUpTurns) {
        log(`剩余 ${submitWrapUpTurns} 轮仍未提交，提示用已有结果提交。`, undefined, 'executing')
        agent.steer({
          role: 'user',
          content: `只剩 ${submitWrapUpTurns} 轮且尚未提交：请停止调整加工与反复核验，立即用已有的加工结果撰写结论并调用 ${submitToolName} 提交。仍未通过的核验项无需再修，若你认为某条断言与规则原文不符，请在结论中说明理由；平台会把未通过的核验标注为未完全验证，而不是丢弃结论。`,
          timestamp: Date.now(),
        })
      }
      if (!toolResults.length || message.stopReason === 'length') {
        // Record why the turn produced no tool result, so a run that stalls
        // (output budget exhausted, empty replies) can be diagnosed from the
        // activity log rather than guessed.
        log(
          `第 ${turns} 轮未产生工具调用（结束原因 ${message.stopReason}，输出 ${message.usage?.output ?? 0} tokens）${message.stopReason === 'length' ? '：已达单轮输出上限，参数被截断' : ''}。`,
          undefined,
          stage === 'completed' ? 'executing' : stage,
        )
        const nextTool = contextLoaded ? submitToolName : contextToolName
        const hint = message.stopReason === 'length' ? '上一轮超出输出长度，请精简内容并保持工具参数完整。' : ''
        textOnlyTurns++
        if (textOnlyTurns >= 2) {
          agent.steer({
            role: 'user',
            content: `${hint}不要只输出说明文字，请立即调用 ${nextTool} 推进或提交可校验的结论。`,
            timestamp: Date.now(),
          })
        } else {
          agent.steer({
            role: 'user',
            content: `${hint}请继续当前任务并调用 ${nextTool}，结果以工具提交为准。`,
            timestamp: Date.now(),
          })
        }
      } else {
        textOnlyTurns = 0
      }
      return { action: 'continue' }
    },
  })

  if (onActivity) {
    agent.subscribe(event => {
      const label = 'toolName' in event ? (labels.get(event.toolName) ?? event.toolName) : ''
      if (event.type === 'tool_execution_start' && event.toolName !== submitToolName) {
        const summary = summarizeArgs(event.args)
        log(`调用「${label}」${summary ? '：' + summary : ''}`, undefined, 'executing')
      } else if (event.type === 'tool_execution_end' && event.isError) {
        if (event.toolName !== submitToolName) {
          log(`「${label}」调用出错：${clipActivity(toolText(event.result), 'head', 400)}`, undefined, 'repairing')
        }
      } else if (event.type === 'tool_execution_end' && event.toolName !== submitToolName) {
        const seconds = event.durationMs ? `（${(event.durationMs / 1000).toFixed(1)} 秒）` : ''
        log(`「${label}」返回${seconds}：${clipActivity(toolText(event.result), 'head', 600)}`, undefined, 'executing')
      }
    })
  }

  const abort = () => agent.abort()
  runSignal.addEventListener('abort', abort, { once: true })

  const taskPayload = {
    skill,
    title: task.title ?? '',
    mode: task.mode ?? 'preview',
    notes: Array.isArray(task.notes) ? task.notes : [],
  }
  const initialPrompt = skill === 'arbitration'
    ? `请执行本次「${skillLabels[skill]}」任务：先调用 ${contextToolName} 读取规则、设计思路、原始数据表与争议，逐个找出双方口径的分歧点并对照规则原文，用 run_sql 核对后通过 ${submitToolName} 为每个编号提交裁定。\n任务信息：${JSON.stringify(taskPayload)}`
    : skill === 'recompute'
    ? `请执行本次「${skillLabels[skill]}」任务：先调用 ${contextToolName} 读取规则、设计思路、原始数据表与待重算的数字，按规则口径独立推导每个被遮盖的数字：用少量 run_sql 弄清数据结构后，把得出各编号的 SQL 用 record_recomputation 分批保存，全部保存后调用 ${submitToolName} 结束。\n任务信息：${JSON.stringify(taskPayload)}`
    : skill === 'analysis-topic'
    ? `请执行本次「${skillLabels[skill]}」任务：先调用 ${contextToolName} 读取上下文与 topicDesign，理解作者的分析意图后获取各单元结论，围绕该意图做跨单元综合，并通过 ${submitToolName} 提交结论。\n任务信息：${JSON.stringify(taskPayload)}`
    : `请执行本次「${skillLabels[skill]}」任务：先调用 ${contextToolName} 读取上下文与 designMarkdown，按作者的分析意图通过工具查数，再依据查数结果撰写结论并通过 ${submitToolName} 提交。\n任务信息：${JSON.stringify(taskPayload)}`

  try {
    await agent.prompt(initialPrompt)
    if (mcpFatalError) throw mcpFatalError
    signal.throwIfAborted()
    if (failure === 'validation_limit') throw new CandidateValidationLimitError()
    if (failure === 'provider_rejected') throw new ModelProviderRejectedError()
    if (!completed) {
      throw new WorkflowIncompleteError(failure === 'model_stopped' || failure === 'turn_limit' || failure === 'context_overflow' ? failure : 'incomplete')
    }
    return completed
  } catch (error) {
    if (signal.aborted) completed = undefined
    throw error
  } finally {
    runSignal.removeEventListener('abort', abort)
    const status = completed ? 'completed' : signal.aborted ? 'aborted' : failure
    console.info(JSON.stringify({
      event: 'pi_agent_run',
      requestId,
      sessionId,
      skill,
      mode: task.mode ?? 'preview',
      status,
      model: model.id,
      attempts,
      meteredAttempts,
      tokens,
      ...(process.env.RULEHUB_PI_USD_PER_MILLION?.trim() && meteredAttempts === attempts && attempts > 0 ? { estimatedUSD } : {}),
      turns,
      toolCalls,
      submissions,
      rejected,
      toolErrors,
      modelRetries,
      prunedResults,
      overflowRetries,
      durationMs: Math.round(performance.now() - started),
    }))
  }
}
