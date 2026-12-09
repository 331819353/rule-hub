/**
 * Context budget for one agent run.
 *
 * Tool results pile up in the conversation: every page the model reads stays
 * there for the rest of the run, so a long run can outgrow the model's context
 * window even when each single result is small. Before every model request
 * the runner estimates the conversation; when it is over budget, older tool
 * results the model has already worked with are replaced by a one-line
 * placeholder that names the tool and its arguments. Nothing is summarized:
 * the data stays on the platform (processed datasets p1…, queries, rule
 * cards), so the model re-reads it exactly with the same tool when needed,
 * and no figure is ever paraphrased.
 *
 * The agent's own history keeps every result; pruning only shapes what is
 * sent in each request, and is deterministic for a given budget.
 */
import { type Message } from '@earendil-works/pi-ai'
import { estimateMessageTokens, estimateTextTokens } from '@earendil-works/pi-ai/utils/estimate'

/** Share of the context window kept free for estimation error. */
const safetyRatio = 0.1
/** Output reserved per turn is at most this share of the window. */
const maxOutputShare = 0.25
/** Tool results shorter than this are never worth pruning. */
const minPrunableChars = 600
/** The most recent tool results the model has not reasoned over yet. */
const defaultKeepRecent = 3

export type ContextBudget = {
  /** Most tokens the conversation messages may take in one request. */
  messageTokens: number
}

/**
 * The token budget for conversation messages: the context window minus the
 * output reserved for the turn, the system prompt and tool declarations, and
 * a safety margin for estimation error. Never below a quarter of the window.
 */
export function contextBudget(contextWindow: number, maxOutputTokens: number, fixedText: string): ContextBudget {
  const reserved = Math.min(maxOutputTokens, Math.floor(contextWindow * maxOutputShare))
  const fixed = estimateTextTokens(fixedText)
  const available = Math.floor(contextWindow * (1 - safetyRatio)) - reserved - fixed
  return { messageTokens: Math.max(Math.floor(contextWindow / 4), available) }
}

export type PruneOptions = {
  /** Tool results to keep until nothing else is left to prune (context reads). */
  pinnedTools?: ReadonlySet<string>
  /** Tool results never pruned (submission feedback must stay visible). */
  keptTools?: ReadonlySet<string>
  /** How many of the latest tool results are never pruned. */
  keepRecent?: number
  /** Short description of a call's arguments, for the placeholder. */
  describeArgs?: (args: unknown) => string
}

export type PruneResult<M> = {
  messages: M[]
  /** Estimated tokens of the messages returned. */
  tokens: number
  /** Number of tool results replaced by placeholders. */
  pruned: number
}

type ToolResultLike = {
  role: 'toolResult'
  toolCallId: string
  toolName: string
  content: Array<{ type: string; text?: string }>
}

type ToolCallLike = { type: 'toolCall'; id: string; arguments?: unknown }

function isToolResult(message: unknown): message is ToolResultLike {
  return (message as { role?: string } | undefined)?.role === 'toolResult'
}

function textLength(message: ToolResultLike): number {
  return message.content.reduce((sum, part) => sum + (part.type === 'text' ? (part.text ?? '').length : 0), 0)
}

/** Estimated tokens of one message; messages of unknown shape count as JSON text. */
export function messageTokens(message: unknown): number {
  try {
    return estimateMessageTokens(message as Message)
  } catch {
    return estimateTextTokens(JSON.stringify(message ?? ''))
  }
}

/**
 * Returns the messages unchanged when they fit the budget. Otherwise replaces
 * older tool results, oldest first, with placeholders until they fit: first
 * the unpinned ones, then pinned context reads. The latest results and kept
 * tools (submissions) are never replaced. The input array and its messages
 * are not modified.
 */
export function pruneToolResults<M>(messages: readonly M[], budgetTokens: number, options: PruneOptions = {}): PruneResult<M> {
  const sizes = messages.map(messageTokens)
  let tokens = sizes.reduce((sum, size) => sum + size, 0)
  if (tokens <= budgetTokens) return { messages: messages as M[], tokens, pruned: 0 }

  const keepRecent = options.keepRecent ?? defaultKeepRecent
  const resultIndexes = messages.flatMap((message, index) => (isToolResult(message) ? [index] : []))
  const protectedIndexes = new Set(resultIndexes.slice(Math.max(0, resultIndexes.length - keepRecent)))

  // Arguments of each tool call, so a placeholder can say how to re-read it.
  const callArgs = new Map<string, unknown>()
  for (const message of messages) {
    const content = (message as { role?: string; content?: unknown }).role === 'assistant'
      ? (message as { content?: unknown }).content
      : undefined
    if (!Array.isArray(content)) continue
    for (const part of content as ToolCallLike[]) {
      if (part?.type === 'toolCall') callArgs.set(part.id, part.arguments)
    }
  }

  const out = messages.slice()
  let pruned = 0
  const passes: Array<(name: string) => boolean> = [
    name => !options.pinnedTools?.has(name),
    name => !!options.pinnedTools?.has(name),
  ]
  for (const eligible of passes) {
    for (const index of resultIndexes) {
      if (tokens <= budgetTokens) break
      const message = out[index] as unknown as ToolResultLike
      if (protectedIndexes.has(index) || options.keptTools?.has(message.toolName) || !eligible(message.toolName)) continue
      const length = textLength(message)
      if (length < minPrunableChars) continue
      const args = options.describeArgs?.(callArgs.get(message.toolCallId)) ?? ''
      const placeholder: ToolResultLike = {
        ...message,
        content: [{
          type: 'text',
          text: `[为控制上下文长度，已省略这次「${message.toolName}」调用的较早结果（约 ${length} 字符）${args ? '；调用参数：' + args : ''}。数据仍保存在平台，需要时请用相同工具重新读取（加工结果集可按编号用 query_dataset 查询），不要凭记忆引用其中的数字。]`,
        }],
      }
      out[index] = placeholder as unknown as M
      const size = messageTokens(placeholder)
      tokens += size - sizes[index]
      sizes[index] = size
      pruned++
    }
    if (tokens <= budgetTokens) break
  }
  return { messages: out, tokens, pruned }
}
