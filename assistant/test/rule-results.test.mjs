import assert from 'node:assert/strict'
import test from 'node:test'
import { validateDataRuleBindings, validateEffectPreview, validateRuleOptimization, polishReadabilityNotes } from '../dist/rule-results.js'

const drafts = {
  logic: [
    { ruleId: 'month', enabled: true, datasetId: 'monthly', instruction: '按月汇总。' },
    { ruleId: 'month2', enabled: true, datasetIds: ['monthly'], instruction: '保留月合计。' },
    { ruleId: 'all', enabled: true, instruction: '展示金额。' },
  ],
  style: [
    { ruleId: 'format', enabled: true, excludedDatasetIds: ['daily'], instruction: '金额保留两位小数。' },
    { ruleId: 'disabled', enabled: false },
  ],
}
const card = sourceRuleIds => ({ title: '汇总金额', instruction: '按期间汇总金额', sourceRuleIds })
const optimization = {
  summary: [' 按期间汇总。 ', '', '展示金额。'],
  logicCards: [card(['month']), card(['month2']), card(['all'])],
  styleCards: [],
  changes: ['整理统计规则'],
  conflicts: [{ sourceRuleIds: ['format'], message: '请确认金额精度。' }],
}

test('rule optimization preserves coverage and the Go response shape', () => {
  assert.deepEqual(validateRuleOptimization({ drafts }, optimization), {
    ...optimization, summary: '按期间汇总。\n\n展示金额。',
  })
})

test('keeps attributable work, restores omitted drafts in priority order and advises on all dropped sources', () => {
  const kept = card(['month2'])
  const reviewed = validateRuleOptimization({ drafts }, { ...optimization,
    logicCards: [kept, card(['format']), card(['unknown'])],
    conflicts: [{ sourceRuleIds: ['disabled'], message: '未知规则' }] })
  assert.deepEqual(reviewed.logicCards.map(c => c.sourceRuleIds), [['month'], ['month2'], ['all']])
  assert.deepEqual(reviewed.logicCards.map(c => c.instruction), [drafts.logic[0].instruction, kept.instruction, drafts.logic[2].instruction])
  assert.deepEqual(reviewed.styleCards.map(c => c.instruction), [drafts.style[0].instruction])
  assert.deepEqual(reviewed.conflicts, [])
  assert.match(reviewed.validationNotes.join('\n'), /只引用同组的一条已启用草稿/)
  assert.match(reviewed.validationNotes.join('\n'), /样式草稿.*format.*保留草稿原文/)
  assert.equal(reviewed.validationNotes.length, 5)
})

// A malformed envelope, oversized text or entirely empty submission has no
// deliverable result. Advisory review must not manufacture a successful polish.
test('requires a well-formed result with usable content within the response contract', () => {
  assert.throws(() => validateRuleOptimization({ drafts }, {}), { code: 'optimization_shape' })
  const oversized = validateRuleOptimization({ drafts }, { ...optimization, summary: ['文'.repeat(4001)] })
  assert.equal(oversized.summary, '')
  assert.deepEqual(oversized.logicCards, optimization.logicCards)
  assert.match(oversized.validationNotes[0], /精简正文/)
  assert.throws(() => validateRuleOptimization({ drafts }, { summary: [], logicCards: [card(['unknown'])],
    styleCards: [], changes: [], conflicts: [] }), { code: 'optimization_empty' })
})

const preview = {
  title: '样本分析',
  html: `<span class='line' style='color: #2457c5; font-weight: bold'>工单 &amp; 分析 <span class="warning">P1</span></span><span>50&nbsp;条</span>`,
  sampleRows: [2],
  notes: [],
}

test('validates statistical bindings within the data author’s authorized columns', () => {
  const input = { rules: [{ ruleId: 'orders' }], columns: [{ fieldId: 'buyer', type: 'string' }, { fieldId: 'amount', type: 'decimal' }] }
  const binding = { term: '购买人数', fieldId: 'buyer', aggregation: 'distinct' }
  const candidate = bindings => ({ rules: [{ ruleId: 'orders', bindings }] })
  assert.deepEqual(validateDataRuleBindings(input, candidate([binding])), candidate([binding]))
  assert.ok(validateDataRuleBindings(input, candidate([{ term: '记录数', aggregation: 'rows' }])))
  assert.throws(() => validateDataRuleBindings(input, candidate([{ ...binding, fieldId: 'private' }])), /核对/)
  assert.throws(() => validateDataRuleBindings(input, candidate([{ ...binding, aggregation: 'sum' }])), /核对/)
  assert.throws(() => validateDataRuleBindings(input, candidate([binding, binding])), /核对/)
})
const input = { rows: [{}, {}] }

test('effect previews verify sample references and retain formatting for Go', () => {
  assert.deepEqual(validateEffectPreview(input, preview, false), preview)
  assert.throws(() => validateEffectPreview(input, { ...preview, sampleRows: [3] }, false), /实际存在/)
  assert.throws(() => validateEffectPreview(input, { ...preview, sampleRows: [1, 1] }, false), /互不重复/)
  assert.throws(() => validateEffectPreview({ units: [] }, preview, true), /必须为空数组/)
  assert.deepEqual(validateEffectPreview({ units: [] }, { ...preview, sampleRows: [] }, true).sampleRows, [])
})

test('effect previews reject unsupported or malformed span fragments with feedback', () => {
  for (const html of [
    '<span>工单</span>尾部',
    '<span><span>工单</span>',
    '<div>工单</div>',
    '<span style="position:fixed">工单</span>',
    '<span class="other">工单</span>',
    '<span>工单 &unknown;</span>',
    '<span>工单 &</span>',
  ]) {
    assert.throws(() => validateEffectPreview(input, { ...preview, html }, false), /span|转义|实体/, html)
  }
})

test('rule optimization keeps traceable field notes and drops the rest without rejecting', () => {
  const datasetFields = { monthly: { name: '月报', kind: 'table', fields: [] }, api: { name: '订单接口', kind: 'api', fields: [] } }
  const result = validateRuleOptimization({ drafts, datasetFields }, { ...optimization, fieldNotes: [
    { sourceRuleIds: ['month', 'month'], datasetIds: ['monthly', 'unknown'], message: '月报中没有成本字段，毛利率无法计算。' },
    { sourceRuleIds: ['all'], datasetIds: ['api'], message: '区域条件已由接口输入满足，无需逐行筛选。' },
    { sourceRuleIds: ['missing'], message: '引用了不存在的草稿。' },
    { sourceRuleIds: ['all'], message: ' ' },
  ] })
  assert.deepEqual(result.fieldNotes, [
    { sourceRuleIds: ['month'], datasetIds: ['monthly'], message: '月报中没有成本字段，毛利率无法计算。' },
    { sourceRuleIds: ['all'], datasetIds: ['api'], message: '区域条件已由接口输入满足，无需逐行筛选。' },
  ])
  assert.deepEqual(result.conflicts, optimization.conflicts)
  assert.equal(result.validationNotes.filter(note => note.startsWith('字段提示')).length, 2)
})

// Readability advice flags missing step headings, technical wording the drafts
// do not use, and dataset identifiers; a well-written summary gets no advice.
test('polish readability notes guide business wording', () => {
  const input = {
    drafts: { logic: [{ ruleId: 'g', enabled: true, instruction: '按種類分組，統計各個分組的所有指標情況' }], style: [] },
    datasets: { ds_9f2: '銷售明細' },
  }
  const poor = polishReadabilityNotes('不設篩選條件，全部資料列都參與統計（適用資料集：ds_9f2）。\n數值型指標僅金額一項需匯總。', input)
  assert.equal(poor.length, 3)
  assert.match(poor[0], /小标题/)
  assert.match(poor[1], /資料列/)
  assert.match(poor[1], /數值型/)
  assert.match(poor[2], /ds_9f2→銷售明細/)
  const good = polishReadabilityNotes('適用範圍：銷售明細。\n統計方式：按種類分組，統計每類的筆數、金額合計和平均金額。', input)
  assert.deepEqual(good, [])
  assert.deepEqual(polishReadabilityNotes('', input), [])
  // A word the drafts themselves use is the business's own term.
  const own = { ...input, drafts: { logic: [{ ruleId: 'g', enabled: true, instruction: '按維度彙總' }], style: [] } }
  assert.deepEqual(polishReadabilityNotes('統計方式：按維度彙總。', own), [])
})
