import { arr, compile, int, obj, opt, str } from '@earendil-works/pi-schema'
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
  datasetIds: opt(arr(str(), { minItems: 1, description: '按字段推断出的适用数据集，仅可收窄来源草稿的范围' })),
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
  datasetId?: string
  datasetIds?: string[]
  excludedDatasetIds?: string[]
}

type CardInference = { datasetIds?: string[]; excludedDatasetIds?: string[] }
type FieldBinding = { datasetId: string; term: string; fieldId?: string; aggregation?: string }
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

// A binding has to fit the source draft, the proposed card and the field type.
// Rejecting it here gives Pi a chance to repair its own work in the same run.
function validateBindings(bindings: FieldBinding[], scope: CardInference, source: RuleDraft, catalog: FieldCatalog, group: string) {
  const seen = new Set<string>()
  for (const binding of bindings) {
    const { datasetId, fieldId, term, aggregation } = binding
    const key = JSON.stringify([datasetId, term.trim().toLowerCase()])
    const allowed = appliesTo(scope, datasetId) && appliesTo(source, datasetId)
    const fields = Object.hasOwn(catalog, datasetId) ? catalog[datasetId] : undefined
    const rowCount = aggregation === 'rows' && !fieldId
    const column = fieldId ? fields?.find(f => f.fieldId === fieldId) : undefined
    if (group !== 'logicCards' || !allowed || !fields || (!rowCount && !column) || column?.type === 'stringList' || !fits(term, 400) || seen.has(key)) {
      throw new CandidateValidationError('optimization_field_binding', '请核对业务词与实际数据。在适用的逻辑卡片中，每个业务词在每个数据集只能绑定一次，使用该数据集清单中的完整 fieldId。')
    }
    if (!rowCount && aggregation !== undefined && !(['distinct', 'count'].includes(aggregation) ||
      (['sum', 'avg', 'min', 'max', 'median'].includes(aggregation) && (column?.type === 'integer' || column?.type === 'decimal')))) {
      throw new CandidateValidationError('optimization_metric_type', '请依据指标含义与类型选择统计口径。金额可合计，人数可按人员标识去重，分组维度省略 aggregation。')
    }
    seen.add(key)
  }
}

// Route implementation questions back to the agent for another attempt.
// A genuine business choice (e.g. paid or invoiced revenue) remains deliverable.
const technicalConflict = /字段|欄位|栏位|列名|表名|数据库列|資料庫列|field[_ ]?(?:id|name|mapping)|\bcolumns?\b|\bschema\b/i
const asksForField = /(?:(?:请|請|需要?|须|須|待)(?:[^。！？\n]{0,18})(?:提供|指定|明确|明確|补充|補充|确认|確認|填写|填寫)|(?:提供|指定|补充|補充)(?:具体|具體|实际|實際|对应|對應)?)[^。！？\n]{0,24}(?:字段名|欄位名|栏位名|列名|field[_ ]?id)/i
const fieldRepair = '请自行比对 datasetFields 和分析设计，核实能确定的对应关系并提交执行卡片。只有统计口径仍有实质差异时，才用具体业务选项询问，例如“销售额按下单金额还是实收金额？”；缺少数据时用业务名称说明。'

// An inferred scope may only drop datasets the source drafts already applied to.
function narrowing(card: CardInference, draft: RuleDraft) {
  const bound = boundIDs(card)
  if (bound.length > 0) {
    const source = boundIDs(draft)
    const excluded = draft.excludedDatasetIds ?? []
    if (bound.some(id => (source.length > 0 && !source.includes(id)) || excluded.includes(id))) return false
  }
  const excluded = card.excludedDatasetIds ?? []
  const source = boundIDs(draft)
  return !(source.length > 0) || excluded.every(id => source.includes(id))
}

function ruleIDList(ids: string[]) {
  const shown = ids.slice(0, 8).map(id => id.length <= 128 ? id : id.slice(0, 127) + '…')
  return JSON.stringify(shown) + (ids.length > shown.length ? ` 等 ${ids.length} 条` : '')
}

export function validateRuleOptimization(input: Record<string, unknown>, result: unknown) {
  if (!optimizationShape.check(result)) {
    throw new CandidateValidationError('optimization_shape', '请按提交格式提供 summary、logicCards、styleCards、changes 和 conflicts 数组，并检查每项字段。')
  }
  const summary = result.summary.map(paragraph => paragraph.trim()).filter(Boolean).join('\n\n')
  const prose = [...result.summary, ...result.changes, ...result.logicCards.flatMap(c => [c.title, c.instruction]),
    ...result.styleCards.flatMap(c => [c.title, c.instruction])]
  if (prose.some(line => asksForField.test(line))) {
    throw new CandidateValidationError('optimization_business_question', fieldRepair)
  }
  if (Buffer.byteLength(summary) > 12_000 || result.changes.some(change => !fits(change, 2_000))) {
    throw new CandidateValidationError('optimization_text_size', '润色正文不能超过 12000 字节，每条优化记录须非空且不超过 2000 字节。')
  }
  const { logic, style } = input.drafts as { logic: RuleDraft[]; style: RuleDraft[] }
  const known = new Set((input.datasetIds as string[] | undefined) ?? [])
  const catalog = (input.datasetFields ?? {}) as FieldCatalog
  const technicalNames = new Set(Object.values(catalog).flatMap(cols => (cols ?? []).flatMap(c =>
    [c.field, c.sourceName, c.fieldId].filter((name): name is string => !!name && /_|[a-z][A-Z]/.test(name)))))
  const implicitMetrics = (input.implicitMetrics ?? {}) as Record<string, string[]>
  const drafts = new Map<string, { group: string; scope: string; draft: RuleDraft }>()
  for (const [group, rules] of [['logicCards', logic], ['styleCards', style]] as const) {
    for (const draft of rules) {
      if (draft.enabled) drafts.set(draft.ruleId, { group, scope: scopeKey(draft), draft })
    }
  }
  const uncovered = new Set(drafts.keys())
  for (const group of ['logicCards', 'styleCards'] as const) {
    if (result[group].length > drafts.size) {
      throw new CandidateValidationError('optimization_card_count', `${group} 的卡片数不能超过已启用的 ${drafts.size} 条草稿。请保留每条草稿的一张完整卡片或相应冲突。`)
    }
    for (const [index, item] of result[group].entries()) {
      const field = `${group}[${index}]`
      if (!fits(item.title, 400) || !fits(item.instruction, 8_000)) {
        throw new CandidateValidationError('optimization_card_text', `${field} 的标题和执行说明须非空，且分别不超过 400 和 8000 字节。`)
      }
      if (item.sourceRuleIds.length > drafts.size) {
        throw new CandidateValidationError('optimization_source_count', `${field} 引用的草稿条数不能超过已启用草稿数。`)
      }
      const scope = drafts.get(item.sourceRuleIds[0])?.scope
      for (const id of item.sourceRuleIds) {
        const draft = drafts.get(id)
        if (!draft) {
          throw new CandidateValidationError('optimization_source_id', `${field} 引用了未知来源 ${ruleIDList([id])}。请直接使用输入中启用草稿的完整 ruleId。`)
        }
        if (draft.group !== group) {
          throw new CandidateValidationError('optimization_source_group', `${field} 中的来源 ${ruleIDList([id])} 属于 ${draft.group}。每张卡片只能合并同组规则，请在正确数组中为该草稿建卡。`)
        }
        if (draft.scope !== scope) {
          throw new CandidateValidationError('optimization_source_scope', `${field} 的来源 ${ruleIDList(item.sourceRuleIds)} 作用范围不同。只合并数据集绑定和排除范围相同的草稿。难以合并时，请按原文分别建卡并各自引用完整 ruleId。`)
        }
        if (!narrowing(item, draft.draft)) {
          throw new CandidateValidationError('optimization_inference_scope',
            `${field} 推断的数据集超出了来源 ${ruleIDList(item.sourceRuleIds)} 的范围。只能收窄来源草稿已绑定的数据集，排除优先；无法确定时省略 datasetIds 与 excludedDatasetIds。`)
        }
        if ([...(item.datasetIds ?? []), ...(item.excludedDatasetIds ?? [])].some(id => !known.has(id))) {
          throw new CandidateValidationError('optimization_inference_dataset',
            `${field} 引用了不存在的数据集。请只使用输入 datasetIds 中列出的标识。`)
        }
        if (item.fieldBindings?.length) validateBindings(item.fieldBindings, item, draft.draft, catalog, group)
        uncovered.delete(id)
      }
    }
  }
  if (result.conflicts.length > drafts.size) {
    throw new CandidateValidationError('optimization_conflict_count', '待确认冲突的数量不能超过已启用草稿数。')
  }
  for (const [index, conflict] of result.conflicts.entries()) {
    if (!fits(conflict.message, 2_000) || conflict.sourceRuleIds.length > drafts.size ||
      conflict.sourceRuleIds.some(id => !drafts.has(id))) {
      throw new CandidateValidationError('optimization_conflict', `请修正 conflicts[${index}]，引用已有的草稿标识，并提供非空且不超过 2000 字节的说明。`)
    }
    if (technicalConflict.test(conflict.message) ||
      conflict.message.match(/[A-Za-z_][A-Za-z0-9_]*/g)?.some(name => technicalNames.has(name))) {
      throw new CandidateValidationError('optimization_business_question', fieldRepair)
    }
    for (const id of conflict.sourceRuleIds) uncovered.delete(id)
  }
  // A polished sentence alone cannot run an implicit metric. Check all cards
  // for the source together so one rule can cover several independent datasets.
  for (const [id, terms] of Object.entries(implicitMetrics)) {
    const source = drafts.get(id)?.draft
    if (!source || result.conflicts.some(c => c.sourceRuleIds.includes(id))) continue
    for (const dataset of known) {
      if (!appliesTo(source, dataset)) continue
      const cards = result.logicCards.filter(c => c.sourceRuleIds.includes(id) && appliesTo(c, dataset))
      if (!cards.length) continue
      for (const term of terms) {
        if (!cards.some(c => c.fieldBindings?.some(b => b.datasetId === dataset && b.term === term && b.aggregation))) {
          throw new CandidateValidationError('optimization_implicit_metric',
            `请为 ${dataset} 的「${term}」提交可执行口径。term 原样复制 implicitMetrics 中的业务词，并给出 aggregation。按行计数用 rows，其余从当前数据集选 fieldId。确有业务歧义才提出业务选项。`)
        }
      }
    }
  }
  if (uncovered.size) {
    const hint = (['logicCards', 'styleCards'] as const).flatMap(group => {
      const ids = [...uncovered].filter(id => drafts.get(id)?.group === group)
      return ids.length ? [`在 ${group} 中补全 ${ruleIDList(ids)}`] : []
    }).join('，')
    throw new CandidateValidationError('optimization_coverage', `仍有 ${uncovered.size} 条已启用草稿缺少对应卡片或待确认冲突。请${hint}。难以合并时为每条缺失草稿单独建卡。`)
  }
  return { ...result, summary }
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
