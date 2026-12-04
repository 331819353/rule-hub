import { arr, compile, int, obj, opt, str, type Static } from '@earendil-works/pi-schema'
import { CandidateValidationError } from './agent-workflow.js'

const sourceRuleIds = arr(str(), { minItems: 1 })
const fieldBinding = obj({
  datasetId: str(), term: str({ description: '草稿中的业务名称，保留原词，不含单独写出的合计等运算符' }),
  fieldId: opt(str({ description: '从该数据集 datasetFields 中复制完整的 fieldId；按行计数时省略' })),
  aggregation: opt(str({ description: '单独点名指标时采用的口径：sum、avg、min、max、median、distinct、count 或 rows（每行一笔）；分组维度省略' })),
})
// A card may state the datasets it inferred from the available fields. The
// platform keeps it only when it narrows the scope of the source drafts.
const card = obj({
  title: str(), instruction: str(), sourceRuleIds,
  datasetIds: opt(arr(str(), { description: '按字段推断出的适用数据集，仅可收窄来源草稿的范围' })),
  excludedDatasetIds: opt(arr(str(), { description: '按字段推断出的排除数据集，仅可收窄来源草稿的范围' })),
  fieldBindings: opt(arr(fieldBinding, { maxItems: 128, description: '统计规则在各适用数据集内核实的业务词与字段，仅供执行使用' })),
})
export const optimizationParameters = obj({
  summary: arr(str(), { description: '按执行顺序排列的纯文本段落，可为空数组' }),
  logicCards: arr(card),
  styleCards: arr(card),
  changes: arr(str(), { maxItems: 40 }),
  conflicts: arr(obj({ sourceRuleIds, message: str({ description: '用业务用语说明缺少的数据或需要选择的统计口径' }) })),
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
  datasetId?: string
  datasetIds?: string[]
  excludedDatasetIds?: string[]
}

type CardInference = { datasetIds?: string[]; excludedDatasetIds?: string[] }
type RuleCard = Static<typeof card>
type RuleGroup = 'logicCards' | 'styleCards'
type DraftSource = { group: RuleGroup; scope: string; draft: RuleDraft; order: number }
type FieldCatalog = Record<string, { fieldId: string; type: string; field?: string; sourceName?: string }[]>

const optimizationShape = compile(optimizationParameters)
const previewShape = compile(previewParameters)

function fits(text: string, maxBytes: number) {
  return text.trim().length > 0 && Buffer.byteLength(text) <= maxBytes
}

function scopeKey(rule: RuleDraft) {
  const bound = rule.datasetIds?.length ? rule.datasetIds : rule.datasetId ? [rule.datasetId] : []
  return JSON.stringify([[...bound].sort(), [...(rule.excludedDatasetIds ?? [])].sort()])
}

function boundIDs(scope: RuleDraft | CardInference) {
  const ids = scope.datasetIds ?? []
  return ids.length ? ids : 'datasetId' in scope && scope.datasetId ? [scope.datasetId] : []
}

// Unbound cards apply to all datasets except their explicit exclusions.
function appliesTo(scope: RuleDraft | CardInference, id: string) {
  const bound = boundIDs(scope)
  return (!bound.length || bound.includes(id)) && !scope.excludedDatasetIds?.includes(id)
}

// Keep only unambiguous bindings within the authorized catalog and the source's
// effective scope. The rest of the card can still be reviewed and delivered.
function checkedBindings(item: RuleCard, source: RuleDraft, catalog: FieldCatalog, group: RuleGroup, suggest: (note: string) => void) {
  const bindings = new Map<string, Static<typeof fieldBinding> | null>()
  for (const binding of item.fieldBindings ?? []) {
    const { datasetId, fieldId, term, aggregation } = binding
    const key = JSON.stringify([datasetId, term.trim().toLowerCase()])
    const allowed = appliesTo(item, datasetId) && appliesTo(source, datasetId)
    const fields = Object.hasOwn(catalog, datasetId) ? catalog[datasetId] : undefined
    const rowCount = aggregation === 'rows' && !fieldId
    const column = fieldId ? fields?.find(f => f.fieldId === fieldId) : undefined
    if (group !== 'logicCards' || !allowed || !fields || (!rowCount && !column?.type) || column?.type === 'stringList' || !fits(term, 400)) {
      suggest(`已略过「${term}」在 ${datasetId} 的字段绑定。请用适用逻辑卡片所属数据集中的完整 fieldId 核对。`)
      continue
    }
    if (!rowCount && aggregation !== undefined && !(['distinct', 'count'].includes(aggregation) ||
      (['sum', 'avg', 'min', 'max', 'median'].includes(aggregation) && (column?.type === 'integer' || column?.type === 'decimal')))) {
      suggest(`已略过「${term}」在 ${datasetId} 的统计绑定。请依据字段类型核对 aggregation，分组维度可省略运算。`)
      continue
    }
    if (!bindings.has(key)) {
      bindings.set(key, binding)
    } else {
      const prior = bindings.get(key)
      if (prior?.fieldId !== fieldId || prior?.aggregation !== aggregation) {
        bindings.set(key, null)
        suggest(`「${term}」在 ${datasetId} 有多种字段或运算绑定，已略过这些绑定。请核对统计口径。`)
      }
    }
  }
  return [...bindings.values()].filter(binding => binding !== null)
}

// Flag likely implementation questions for review while preserving the agent's
// actual business questions, including legitimate uses of technical vocabulary.
const technicalConflict = /字段|欄位|栏位|列名|表名|数据库列|資料庫列|field[_ ]?(?:id|name|mapping)|\bcolumns?\b|\bschema\b/i
const asksForField = /(?:(?:请|請|需要?|须|須|待)(?:[^。！？\n]{0,18})(?:提供|指定|明确|明確|补充|補充|确认|確認|填写|填寫)|(?:提供|指定|补充|補充)(?:具体|具體|实际|實際|对应|對應)?)[^。！？\n]{0,24}(?:字段名|欄位名|栏位名|列名|field[_ ]?id)/i
const fieldRepair = '建议结合可用字段和分析设计核对口径。能确定的对应关系可写入执行卡片，缺少的数据可用业务名称说明。有多种合理口径时，可列出具体选项，例如“销售额按下单金额还是实收金额？”'

// Match the platform's effective-scope check, including exclusions-only
// proposals. Omitting the proposal lets Go inherit the original scope.
function checkInferredScope(item: RuleCard, source: RuleDraft, known: Set<string>, suggest: (note: string) => void) {
  const bound = boundIDs(item)
  const excluded = item.excludedDatasetIds ?? []
  if (!bound.length && !excluded.length) return
  const unknown = [...bound, ...excluded].some(id => !known.has(id))
  const widened = bound.some(id => !appliesTo(source, id)) ||
    [...known].some(id => appliesTo(item, id) && !appliesTo(source, id))
  if (unknown || widened) {
    suggest(`推断范围${unknown ? '包含不存在的数据集' : '超出了来源草稿'}，已沿用草稿范围。请核对适用数据集。`)
    delete item.datasetIds
    delete item.excludedDatasetIds
  } else {
    if (item.datasetIds) item.datasetIds = [...new Set(bound)]
    if (item.excludedDatasetIds) item.excludedDatasetIds = [...new Set(excluded)]
  }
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
// and catalog-checked bindings enter the executable result.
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
  const prose = [...result.summary, ...result.changes, ...result.logicCards.flatMap(c => [c.title, c.instruction]),
    ...result.styleCards.flatMap(c => [c.title, c.instruction])]
  if (prose.some(line => asksForField.test(line))) {
    suggest(fieldRepair)
  }
  // Omit optional text that cannot be stored intact. In particular, never
  // truncate a rule mid-condition just to fit a display limit.
  const summary = Buffer.byteLength(submittedSummary) <= 12_000 ? submittedSummary : ''
  if (summary !== submittedSummary) suggest('润色正文已超出 12000 字节，当前保留逐条规则卡片。建议精简正文。')
  const changes = result.changes.filter(change => fits(change, 2_000))
  if (changes.length !== result.changes.length) suggest('已略过空白或超过 2000 字节的优化记录。请简述主要修改。')
  const { logic, style } = input.drafts as { logic: RuleDraft[]; style: RuleDraft[] }
  const known = new Set((input.datasetIds as string[] | undefined) ?? [])
  const catalog = (input.datasetFields ?? {}) as FieldCatalog
  const technicalNames = new Set(Object.values(catalog).flatMap(cols => (cols ?? []).flatMap(c =>
    [c.field, c.sourceName, c.fieldId].filter((name): name is string => !!name && /_|[a-z][A-Z]/.test(name)))))
  const implicitMetrics = (input.implicitMetrics ?? {}) as Record<string, string[]>
  const drafts = new Map<string, DraftSource>()
  for (const [group, rules] of [['logicCards', logic], ['styleCards', style]] as const) {
    for (const [order, draft] of rules.entries()) {
      if (draft.enabled) drafts.set(draft.ruleId, { group, scope: scopeKey(draft), draft, order })
    }
  }
  const uncovered = new Set(drafts.keys())
  const cards: Record<RuleGroup, RuleCard[]> = { logicCards: [], styleCards: [] }
  for (const group of ['logicCards', 'styleCards'] as const) {
    for (const [index, submitted] of result[group].entries()) {
      const field = `${group === 'logicCards' ? '逻辑' : '样式'}卡片 ${index + 1}`
      const item = { ...submitted, sourceRuleIds: [...new Set(submitted.sourceRuleIds)] }
      const source = drafts.get(item.sourceRuleIds[0])
      if (!source || item.sourceRuleIds.some(id => drafts.get(id)?.group !== group || drafts.get(id)?.scope !== source.scope)) {
        suggest(`${field} 已略过。请核对来源 ${ruleIDList(item.sourceRuleIds)}，只合并同组且作用范围相同的已启用草稿。`)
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
      const adviseCard = (note: string) => suggest(`${field}「${item.title}」${note}`)
      checkInferredScope(item, source.draft, known, adviseCard)
      if (item.fieldBindings?.length) item.fieldBindings = checkedBindings(item, source.draft, catalog, group, adviseCard)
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
    if (technicalConflict.test(conflict.message) ||
      conflict.message.match(/[A-Za-z_][A-Za-z0-9_]*/g)?.some(name => technicalNames.has(name))) {
      suggest(fieldRepair)
    }
    let message = conflict.message
    if (!fits(message, 2_000)) {
      message = '这条规则仍有待确认的业务问题。'
      suggest(`待确认事项 ${index + 1} 的说明为空或超过 2000 字节。请补充需要确认的业务选项。`)
    }
    conflicts.push({ message, sourceRuleIds: [...new Set(conflict.sourceRuleIds)] })
    for (const id of conflict.sourceRuleIds) uncovered.delete(id)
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
  // A polished sentence alone cannot run an implicit metric. Check all cards
  // for the source together so one rule can cover several independent datasets.
  for (const [id, terms] of Object.entries(implicitMetrics)) {
    const source = drafts.get(id)?.draft
    if (!source || conflicts.some(c => c.sourceRuleIds.includes(id))) continue
    for (const dataset of known) {
      if (!appliesTo(source, dataset)) continue
      const applicable = cards.logicCards.filter(c => c.sourceRuleIds.includes(id) && appliesTo(c, dataset))
      if (!applicable.length) continue
      for (const term of terms) {
        if (!applicable.some(c => c.fieldBindings?.some(b => b.datasetId === dataset && b.term === term && b.aggregation))) {
          suggest(`${dataset} 的「${term}」尚缺统计口径。请核对 aggregation 与对应字段。按行计数可用 rows，业务含义有歧义时可列为待确认事项。`)
        }
      }
    }
  }
  const validationNotes = [...notes]
  if (validationNotes.length > 20) validationNotes.splice(19, Infinity, `另有 ${validationNotes.length - 19} 条建议，请一并核对其余卡片。`)
  return { summary, ...cards, changes, conflicts, ...(validationNotes.length ? { validationNotes } : {}) }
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
