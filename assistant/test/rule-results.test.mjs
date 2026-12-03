import assert from 'node:assert/strict'
import test from 'node:test'
import { validateEffectPreview, validateRuleOptimization } from '../dist/rule-results.js'

const drafts = {
  logic: [
    { ruleId: 'month', enabled: true, datasetId: 'monthly' },
    { ruleId: 'month2', enabled: true, datasetIds: ['monthly'] },
    { ruleId: 'all', enabled: true },
  ],
  style: [
    { ruleId: 'format', enabled: true, excludedDatasetIds: ['daily'] },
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

test('rule optimization explains errors before an invalid plan leaves Pi', () => {
  assert.throws(() => validateRuleOptimization({ drafts }, {
    ...optimization, logicCards: [card(['month', 'all']), card(['month2'])],
  }), { code: 'optimization_source_scope', message: /logicCards\[0\].*month.*all.*范围相同/ })
  assert.throws(() => validateRuleOptimization({ drafts }, {
    ...optimization, logicCards: [card(['month', 'format']), card(['month2', 'all'])],
  }), /同组/)
  assert.throws(() => validateRuleOptimization({ drafts }, {
    ...optimization, conflicts: [{ sourceRuleIds: ['disabled'], message: '未知规则' }],
  }), /已有的草稿/)
  assert.throws(() => validateRuleOptimization({ drafts }, {
    ...optimization, conflicts: [],
  }), { code: 'optimization_coverage', message: /1 条已启用草稿缺少.*styleCards.*format/ })
})

test('rule optimization accepts an inferred scope that only narrows its source drafts', () => {
  const input = { drafts, datasetIds: ['monthly', 'daily'] }
  const inferred = { ...optimization, logicCards: [{ ...card(['month', 'month2']), datasetIds: ['monthly'] }, card(['all'])] }
  assert.ok(validateRuleOptimization(input, inferred))
  const widened = { ...optimization, logicCards: [{ ...card(['month', 'month2']), datasetIds: ['daily', 'monthly'] }, card(['all'])] }
  assert.throws(() => validateRuleOptimization(input, widened),
    { code: 'optimization_inference_scope', message: /只能收窄/ })
  // An unknown id is reported as an unknown dataset once it no longer widens the source scope.
  const unknown = { ...optimization, logicCards: [{ ...card(['all']), excludedDatasetIds: ['unknown'] }, card(['month', 'month2'])] }
  assert.throws(() => validateRuleOptimization(input, unknown),
    { code: 'optimization_inference_dataset', message: /不存在的数据集/ })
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
