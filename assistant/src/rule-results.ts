import { arr, compile, int, obj, opt, str, type Static } from '@earendil-works/pi-schema'
import { CandidateValidationError } from './agent-workflow.js'

const sourceRuleIds = arr(str(), { minItems: 1 })
const card = obj({ title: str(), instruction: str(), sourceRuleIds: arr(str(), { minItems: 1, maxItems: 1 }) })

// Data processing resolves business terms against the authorized columns of one dataset.
export const dataRuleBindingsParameters = obj({
  rules: arr(obj({
    ruleId: str(),
    bindings: arr(obj({
      term: str({ description: '从原规则复制需要解析的业务词' }),
      fieldId: opt(str({ description: '授权列的完整 fieldId，按行计数时省略' })),
      aggregation: opt(str({ description: 'sum、avg、min、max、median、distinct、count 或 rows；维度省略' })),
    }), { maxItems: 128 }),
  })),
})
export const optimizationParameters = obj({
  summary: arr(str(), { description: '按执行顺序排列的业务步骤段落，每段以「小标题：」开头，可为空数组' }),
  logicCards: arr(card),
  styleCards: arr(card),
  changes: arr(str(), { maxItems: 40 }),
  conflicts: arr(obj({ sourceRuleIds, message: str({ description: '说明草稿文字中的矛盾或缺少的业务条件' }) })),
  fieldNotes: opt(arr(obj({
    sourceRuleIds,
    datasetIds: opt(arr(str(), { description: '涉及的数据集标识，取自 datasetFields' })),
    message: str({ description: '用业务语言说明找不到依据的用词、可选字段或可由接口输入满足的条件' }),
  }), { maxItems: 40 })),
})

export const previewParameters = obj({
  title: str(),
  html: str({ description: '由已闭合的 span 组成的结果卡片' }),
  sampleRows: arr(int({ minimum: 1 }), { uniqueItems: true }),
  notes: arr(str(), { maxItems: 20 }),
})

type RuleDraft = {
  ruleId: string
  enabled: boolean
  name?: string
  instruction: string
  datasetIds?: string[]
  excludedDatasetIds?: string[]
}

type RuleCard = Static<typeof card>
type RuleGroup = 'logicCards' | 'styleCards'
type DraftSource = { group: RuleGroup; draft: RuleDraft; order: number }
type DataRuleBinding = Static<typeof dataRuleBindingsParameters>['rules'][number]['bindings'][number]

const optimizationShape = compile(optimizationParameters)
const previewShape = compile(previewParameters)

function fits(text: string, maxBytes: number) {
  return text.trim().length > 0 && Buffer.byteLength(text) <= maxBytes
}

/** Rules with disjoint scopes can execute independently. */
function hasSharedScope(sources: readonly RuleDraft[], datasetIds: readonly string[]) {
  return sources.length < 2 || !datasetIds.length || datasetIds.some(id => sources.every(rule =>
    (!rule.datasetIds?.length || rule.datasetIds.includes(id)) && !rule.excludedDatasetIds?.includes(id)))
}

/** Checks candidate bindings and returns one independent set of bindings per source rule. */
export function validateDataRuleBindings(
  input: { rules: { ruleId: string }[]; columns: { fieldId: string; type: string }[] },
  candidate: Static<typeof dataRuleBindingsParameters>,
) {
  const remaining = new Set(input.rules.map(rule => rule.ruleId))
  const columns = new Map(input.columns.map(col => [col.fieldId, col.type]))
  for (const { ruleId, bindings } of candidate.rules) {
    if (!remaining.delete(ruleId)) throw new Error('请为每条输入规则分别提交字段对应关系。')
    const terms = new Set<string>()
    for (const binding of bindings) {
      const term = binding.term.trim().toLowerCase()
      if (!fits(term, 400) || terms.has(term) || !allowedDataRuleBinding(binding, columns)) {
        throw new Error(`请核对规则 ${ruleId} 中「${term}」的字段、统计方式和重复对应关系。`)
      }
      terms.add(term)
    }
  }
  if (remaining.size) throw new Error('请提交每条输入规则；没有可确定的对应关系时使用空数组。')
  return candidate
}

/** A numeric aggregation needs a numeric column; a row count has no column. */
function allowedDataRuleBinding({ fieldId, aggregation }: DataRuleBinding, columns: ReadonlyMap<string, string>) {
  if (aggregation === 'rows') return !fieldId
  const type = fieldId && columns.get(fieldId)
  if (!type || type === 'stringList') return false
  if (aggregation === undefined || aggregation === 'distinct' || aggregation === 'count') return true
  return (type === 'integer' || type === 'decimal') && ['sum', 'avg', 'min', 'max', 'median'].includes(aggregation)
}

function ruleIDList(ids: string[]) {
  const shown = ids.slice(0, 8).map(id => id.length <= 128 ? id : id.slice(0, 127) + '…')
  return JSON.stringify(shown) + (ids.length > shown.length ? ` 等 ${ids.length} 条` : '')
}

// An inherited card uses the editor's title when it fits the stored schema.
// Older or unnamed drafts can still be identified by their rule ID and group.
function draftTitle({ group, draft }: DraftSource) {
  if (draft.name && fits(draft.name, 400)) return draft.name
  return group === 'logicCards' ? '逻辑草稿' : '样式草稿'
}

// Collect review suggestions across the whole submission. Only traceable cards
// enter the executable result.
export function validateRuleOptimization(input: Record<string, unknown>, result: unknown) {
  if (!optimizationShape.check(result)) {
    throw new CandidateValidationError('optimization_shape', '请按提交格式提供 summary、logicCards、styleCards、changes 和 conflicts 数组，并检查每项字段。')
  }
  const submittedSummary = result.summary.map(paragraph => paragraph.trim()).filter(Boolean).join('\n\n')
  const notes = new Set<string>()
  // Bound each piece of feedback before echoing business names or source IDs.
  const suggest = (note: string) => {
    const chars = [...note]
    notes.add(chars.length > 480 ? chars.slice(0, 479).join('') + '…' : note)
  }
  // Omit optional text that cannot be stored intact. In particular, never
  // truncate a rule mid-condition just to fit a display limit.
  const summary = Buffer.byteLength(submittedSummary) <= 12_000 ? submittedSummary : ''
  if (summary !== submittedSummary) suggest('润色正文已超出 12000 字节，当前保留逐条规则卡片。建议精简正文。')
  const changes = result.changes.filter(change => fits(change, 2_000))
  if (changes.length !== result.changes.length) suggest('已略过空白或超过 2000 字节的优化记录。请简述主要修改。')
  const { logic, style } = input.drafts as { logic: RuleDraft[]; style: RuleDraft[] }
  const datasetIds = Object.keys(input.datasets ?? {})
  const drafts = new Map<string, DraftSource>()
  for (const [group, rules] of [['logicCards', logic], ['styleCards', style]] as const) {
    for (const [order, draft] of rules.entries()) {
      if (draft.enabled) drafts.set(draft.ruleId, { group, draft, order })
    }
  }
  const uncovered = new Set(drafts.keys())
  const cards: Record<RuleGroup, RuleCard[]> = { logicCards: [], styleCards: [] }
  for (const group of ['logicCards', 'styleCards'] as const) {
    for (const [index, submitted] of result[group].entries()) {
      const field = `${group === 'logicCards' ? '逻辑' : '样式'}卡片 ${index + 1}`
      const item = { ...submitted, sourceRuleIds: [...new Set(submitted.sourceRuleIds)] }
      const source = drafts.get(item.sourceRuleIds[0])
      if (!source || source.group !== group) {
        suggest(`${field} 已略过。请核对来源 ${ruleIDList(item.sourceRuleIds)}，只引用同组的一条已启用草稿。`)
        continue
      }
      if (!fits(item.instruction, 8_000)) {
        suggest(`${field} 的执行说明为空或超过 8000 字节，已略过这张卡片。请补充完整、简洁的执行步骤。`)
        continue
      }
      if (!fits(item.title, 400)) {
        item.title = draftTitle(source)
        suggest(`${field} 已沿用草稿标题。建议用简短标题概括执行步骤。`)
      }
      cards[group].push(item)
      for (const id of item.sourceRuleIds) uncovered.delete(id)
    }
  }
  const conflicts: typeof result.conflicts = []
  for (const [index, conflict] of result.conflicts.entries()) {
    // A traceable conflict is a real execution blocker. Keep it in the
    // conflict list until the agent supplies a storable business question.
    if (conflict.sourceRuleIds.some(id => !drafts.has(id))) {
      suggest(`待确认事项 ${index + 1} 已略过。请核对该事项引用的草稿编号。`)
      continue
    }
    if (!hasSharedScope(conflict.sourceRuleIds.map(id => drafts.get(id)!.draft), datasetIds)) {
      suggest(`待确认事项 ${index + 1} 已略过。对应规则的适用范围没有重叠。`)
      continue
    }
    let message = conflict.message
    if (!fits(message, 2_000)) {
      message = '这条规则仍有待确认的业务问题。'
      suggest(`待确认事项 ${index + 1} 的说明为空或超过 2000 字节。请补充需要确认的业务选项。`)
    }
    conflicts.push({ message, sourceRuleIds: [...new Set(conflict.sourceRuleIds)] })
    for (const id of conflict.sourceRuleIds) uncovered.delete(id)
  }
  // Field notes are advisory. A note that cannot be traced is dropped with a
  // suggestion instead of rejecting an otherwise valid polish.
  const fieldNotes: { sourceRuleIds: string[]; datasetIds?: string[]; message: string }[] = []
  const fieldScopes = new Set(Object.keys((input.datasetFields ?? {}) as object))
  for (const [index, note] of (result.fieldNotes ?? []).entries()) {
    const ids = [...new Set(note.sourceRuleIds)]
    if (!ids.length || ids.some(id => !drafts.has(id)) || !fits(note.message, 2_000)) {
      suggest(`字段提示 ${index + 1} 已略过。请引用已启用的草稿编号，并用不超过 2000 字节的业务语言说明。`)
      continue
    }
    const datasets = [...new Set(note.datasetIds ?? [])].filter(id => fieldScopes.has(id))
    fieldNotes.push({ sourceRuleIds: ids, ...(datasets.length ? { datasetIds: datasets } : {}), message: note.message })
  }
  if (!summary && !cards.logicCards.length && !cards.styleCards.length && !conflicts.length) {
    throw new CandidateValidationError('optimization_empty', ['请提交润色正文、可追溯的规则卡片或待确认的业务问题。', ...[...notes].slice(0, 2)].join('\n'))
  }
  // Restore omitted rules verbatim in their own group and priority order so
  // saving a partial polish still preserves every enabled source instruction.
  for (const group of ['logicCards', 'styleCards'] as const) {
    const missing = [...uncovered].filter(id => drafts.get(id)!.group === group)
    if (!missing.length) continue
    for (const id of missing) {
      const source = drafts.get(id)!
      const { draft } = source
      if (!fits(draft.instruction ?? '', 8_000)) {
        throw new CandidateValidationError('optimization_coverage', `请为 ${ruleIDList([id])} 提供完整且不超过 8000 字节的执行说明。`)
      }
      cards[group].push({ title: draftTitle(source), instruction: draft.instruction, sourceRuleIds: [id] })
    }
    const priority = (item: RuleCard) => Math.min(...item.sourceRuleIds.map(id => drafts.get(id)!.order))
    cards[group].sort((a, b) => priority(a) - priority(b))
    suggest(`${group === 'logicCards' ? '逻辑' : '样式'}草稿 ${ruleIDList(missing)} 缺少对应卡片，已保留草稿原文。请复核这些规则是否需要补充润色。`)
  }
  const validationNotes = [...notes]
  if (validationNotes.length > 20) validationNotes.splice(19, Infinity, `另有 ${validationNotes.length - 19} 条建议，请一并核对其余卡片。`)
  return { summary, ...cards, changes, conflicts, ...(fieldNotes.length ? { fieldNotes } : {}), ...(validationNotes.length ? { validationNotes } : {}) }
}

const spanClasses = new Set(['line', 'heading', 'emphasis', 'muted', 'info', 'warning', 'critical'])
const color = /^(#[0-9a-fA-F]{3}|#[0-9a-fA-F]{6}|black|white|red|green|blue|orange|gray|purple)$/
const spanStyles = new Map<string, RegExp>([
  ['color', color],
  ['background-color', color],
  ['font-weight', /^(normal|bold|400|500|600|700)$/],
  ['font-style', /^(normal|italic)$/],
  ['text-decoration', /^(none|underline|line-through)$/],
])
const entities = new Map([
  ['amp', '&'], ['lt', '<'], ['gt', '>'], ['quot', '"'], ['apos', "'"], ['nbsp', '\u00a0'],
])
const xmlCharacters = /^[\u0009\u000a\u000d\u0020-\ud7ff\ue000-\ufffd\u{10000}-\u{10ffff}]*$/u

function decodeSpanText(text: string) {
  if (!xmlCharacters.test(text) || text.includes(']]>') || /&(?!#(?:[0-9]+|x[0-9a-fA-F]+);|[a-z]+;)/.test(text)) {
    throw new Error('请转义卡片中的 &、<、> 并检查 HTML 字符。')
  }
  return text.replace(/&([^;]+);/g, (_match, name: string) => {
    if (name[0] === '#') {
      const point = name[1] === 'x' ? Number.parseInt(name.slice(2), 16) : Number(name.slice(1))
      if (point <= 0x10ffff) {
        const value = String.fromCodePoint(point)
        if (xmlCharacters.test(value)) return value
      }
    } else {
      const value = entities.get(name)
      if (value !== undefined) return value
    }
    throw new Error('请使用标准 XML 字符实体或 &nbsp;。')
  })
}

function validateSpanAttributes(attributes: string) {
  for (const [, name, doubleQuoted, singleQuoted] of attributes.matchAll(/(class|style)\s*=\s*(?:"([^"<]*)"|'([^'<]*)')/g)) {
    const value = decodeSpanText(doubleQuoted ?? singleQuoted).trim()
    if (name === 'class') {
      if (value && !value.split(/\s+/).every(className => spanClasses.has(className))) {
        throw new Error('请只使用规定的 span class。')
      }
      continue
    }
    for (const declaration of value.split(';').map(item => item.trim()).filter(Boolean)) {
      const parts = declaration.split(':')
      const [property, setting] = parts.map(part => part.trim())
      if (parts.length !== 2 || !spanStyles.get(property)?.test(setting)) {
        throw new Error('请只使用规定的 span 样式和属性值。颜色仅接受 #RGB、#RRGGBB 或 black、white、red、green、blue、orange、gray、purple。')
      }
    }
  }
}

// Feedback for generation. Go still sanitizes the fragment before display.
function validateSpanFragment(html: string) {
  if (!fits(html, 48 * 1024)) throw new Error('HTML 卡片须包含正文且不超过 48 KB。')
  const fragment = /<span((?:[ \t\r\n]+(?:class|style)[ \t\r\n]*=[ \t\r\n]*(?:"[^"<]*"|'[^'<]*'))*)[ \t\r\n]*(\/?)>|<\/span[ \t\r\n]*>|[^<]+/gy
  let offset = 0
  let depth = 0
  let hasContent = false
  for (let token = fragment.exec(html); token; token = fragment.exec(html)) {
    offset = fragment.lastIndex
    if (token[1] !== undefined) {
      if (depth >= 12) throw new Error('span 的嵌套不能超过 12 层。')
      validateSpanAttributes(token[1])
      if (!token[2]) depth++
    } else if (token[0].startsWith('</')) {
      if (--depth < 0) break
    } else if (decodeSpanText(token[0]).trim()) {
      if (depth === 0) throw new Error('请把全部正文放在 span 内。')
      hasContent = true
    }
  }
  if (offset !== html.length || depth !== 0 || !hasContent) {
    throw new Error('请把全部正文放在成对闭合的 span 内，只使用 class 和 style 属性。')
  }
}

export function validateEffectPreview(input: Record<string, unknown>, result: unknown, topic: boolean) {
  if (!previewShape.check(result)) {
    throw new Error('请按提交格式提供 title、html、sampleRows、notes，行号使用互不重复的正整数。')
  }
  if (!fits(result.title, 400) || result.notes.some(note => !fits(note, 2_000))) {
    throw new Error('标题和备注必须非空，且分别不超过 400 和 2000 字节。')
  }
  if (topic && result.sampleRows.length) throw new Error('主题预览的 sampleRows 必须为空数组。')
  const sampleCount = Array.isArray(input.rows) ? input.rows.length : 0
  if (result.sampleRows.some(row => row > sampleCount)) {
    throw new Error('sampleRows 只能引用输入样本中实际存在的行号。')
  }
  validateSpanFragment(result.html)
  return result
}

// Wording that reads as data engineering rather than a business rule, in
// simplified and traditional forms.
const technicalWords = ['字段', '欄位', '资料列', '資料列', '数据行', '數據行', '维度', '維度', '数值型', '數值型',
  '分层', '分層', '参与求和', '參與求和', '参与汇总', '參與彙總', '参与平均', '參與平均', '枚举', '枚舉', '布尔', '布林']

// A step heading: a short label of two to six CJK characters before a full-width colon.
const stepHeading = /^[㐀-鿿]{2,6}：/

/**
 * Lists readability problems in a polished rule summary for the agent to fix
 * before delivery: paragraphs without a step heading, technical wording the
 * drafts themselves do not use, and dataset identifiers shown instead of
 * names. The notes are advice only and are never stored with the result.
 */
export function polishReadabilityNotes(summary: string, input: { drafts: { logic: object[]; style: object[] }; datasets?: Record<string, unknown> }) {
  const paragraphs = summary.split(/\n+/).map(line => line.trim()).filter(Boolean)
  if (!paragraphs.length) return []
  const notes: string[] = []
  if (paragraphs.some(line => !stepHeading.test(line))) {
    notes.push('润色正文每段请以「小标题：」开头，小标题取自 适用范围、筛选条件、统计方式、例外处理、结果呈现。')
  }
  const drafts = ([...input.drafts.logic, ...input.drafts.style] as { name?: unknown; instruction?: unknown }[])
    .map(draft => [draft.name, draft.instruction].filter(text => typeof text === 'string').join('\n')).join('\n')
  const technical = technicalWords.filter(word => summary.includes(word) && !drafts.includes(word))
  if (technical.length) notes.push('润色正文出现了技术用语（' + technical.join('、') + '），请改用业务人员熟悉的说法。')
  const ids = Object.entries(input.datasets ?? {})
    .filter(([id, name]) => typeof name === 'string' && name !== id && summary.includes(id))
    .map(([id, name]) => id + '→' + name)
  if (ids.length) notes.push('润色正文请写数据集名称而非标识：' + ids.join('、') + '。')
  return notes
}
