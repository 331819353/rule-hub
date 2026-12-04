import assert from 'node:assert/strict'
import test from 'node:test'
import { validateEffectPreview, validateRuleOptimization } from '../dist/rule-results.js'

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
  logicCards: [card(['month', 'month2']), card(['all'])],
  styleCards: [],
  changes: ['合并同范围的规则'],
  conflicts: [{ sourceRuleIds: ['format'], message: '请确认金额精度。' }],
}

test('rule optimization preserves coverage, compatible legacy scope and the Go response shape', () => {
  assert.deepEqual(validateRuleOptimization({ drafts }, optimization), {
    ...optimization, summary: '按期间汇总。\n\n展示金额。',
  })
})

test('keeps attributable work, restores omitted drafts in priority order and advises on all dropped sources', () => {
  const kept = card(['month2'])
  const reviewed = validateRuleOptimization({ drafts }, { ...optimization,
    logicCards: [card(['month', 'all']), kept, card(['month', 'format']), card(['unknown'])],
    conflicts: [{ sourceRuleIds: ['disabled'], message: '未知规则' }] })
  assert.deepEqual(reviewed.logicCards.map(c => c.sourceRuleIds), [['month'], ['month2'], ['all']])
  assert.deepEqual(reviewed.logicCards.map(c => c.instruction), [drafts.logic[0].instruction, kept.instruction, drafts.logic[2].instruction])
  assert.deepEqual(reviewed.styleCards.map(c => c.instruction), [drafts.style[0].instruction])
  assert.deepEqual(reviewed.conflicts, [])
  assert.match(reviewed.validationNotes.join('\n'), /只合并同组且作用范围相同/)
  assert.match(reviewed.validationNotes.join('\n'), /样式草稿.*format.*保留草稿原文/)
  assert.equal(reviewed.validationNotes.length, 6)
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

test('rule optimization accepts an inferred scope that only narrows its source drafts', () => {
  const input = { drafts, datasetIds: ['monthly', 'daily'] }
  const inferred = { ...optimization, logicCards: [{ ...card(['month', 'month2']), datasetIds: ['monthly'] }, card(['all'])] }
  assert.ok(validateRuleOptimization(input, inferred))
  const widened = { ...optimization, logicCards: [{ ...card(['month', 'month2']), datasetIds: ['daily', 'monthly'] }, card(['all'])] }
  const restored = validateRuleOptimization(input, widened)
  assert.equal(restored.logicCards[0].datasetIds, undefined)
  assert.match(restored.validationNotes[0], /沿用草稿范围/)
  const unknown = { ...optimization, logicCards: [{ ...card(['all']), excludedDatasetIds: ['unknown'] }, card(['month', 'month2'])] }
  assert.equal(validateRuleOptimization(input, unknown).logicCards[0].excludedDatasetIds, undefined)
  assert.match(validateRuleOptimization(input, unknown).validationNotes[0], /不存在的数据集/)
  const exchanged = { ...optimization, logicCards: [{ ...card(['month', 'month2']), excludedDatasetIds: ['monthly'] }, card(['all'])] }
  assert.equal(validateRuleOptimization(input, exchanged).logicCards[0].excludedDatasetIds, undefined)
  // Without an explicit binding an earlier rule already applies everywhere, so dropping a dataset is still narrowing.
  const dropped = { ...optimization, logicCards: [{ ...card(['all']), excludedDatasetIds: ['daily'] }, card(['month', 'month2'])] }
  assert.ok(validateRuleOptimization(input, dropped))
})

const preview = {
  title: '样本分析',
  html: `<span class='line' style='color: #2457c5; font-weight: bold'>工单 &amp; 分析 <span class="warning">P1</span></span><span>50&nbsp;条</span>`,
  sampleRows: [2],
  notes: [],
}

// Keep missing data and meaningful business choices visible while rejecting
// invented fields, invalid aggregates, and bindings outside the source scope.
test('checks inferred metrics against their dataset and permits business clarification', () => {
  const input = { drafts, datasetIds: ['monthly', 'daily'], datasetFields: {
    monthly: [{ fieldId: 'buyer', field: 'buyerKey', type: 'string' }], daily: [{ fieldId: 'net', type: 'decimal' }] } }
  const candidate = binding => ({ ...optimization, logicCards: [
    { ...card(['month', 'month2']), fieldBindings: [binding] }, card(['all'])],
    conflicts: [{ sourceRuleIds: ['format'], message: '销售额按下单金额还是实收金额？' }] })
  const good = { term: '购买人数', datasetId: 'monthly', fieldId: 'buyer', aggregation: 'distinct' }
  assert.ok(validateRuleOptimization(input, candidate(good)))
  const named = { ...input, implicitMetrics: { month: ['订单数'] } }
  assert.match(validateRuleOptimization(named, candidate(good)).validationNotes[0], /订单数.*尚缺统计口径/)
  assert.ok(validateRuleOptimization(named, candidate({ datasetId: 'monthly', term: '订单数', aggregation: 'rows' })))
  for (const invalid of [{ fieldId: 'unknown' }, { fieldId: 'net' }, { datasetId: 'daily', fieldId: 'net' }, { aggregation: 'sum' }]) {
    const reviewed = validateRuleOptimization(input, candidate({ ...good, ...invalid }))
    assert.deepEqual(reviewed.logicCards[0].fieldBindings, [])
    assert.match(reviewed.validationNotes[0], /已略过/)
  }
  const questioned = validateRuleOptimization(named, { ...candidate(good), summary: ['请提供要统计的字段名称'],
    conflicts: [{ sourceRuleIds: ['format'], message: '要使用 buyerKey 吗？' }] })
  assert.equal(questioned.validationNotes.length, 2)
  assert.match(questioned.validationNotes.join('\n'), /结合可用字段/)
  assert.deepEqual(questioned.logicCards[0].fieldBindings, [good])
  const duplicate = candidate(good)
  duplicate.logicCards[0].fieldBindings.push({ ...good, aggregation: 'count' }, { ...good, term: '买家' })
  assert.deepEqual(validateRuleOptimization(input, duplicate).logicCards[0].fieldBindings, [{ ...good, term: '买家' }])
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
