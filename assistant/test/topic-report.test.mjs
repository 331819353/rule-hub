import assert from 'node:assert/strict'
import test from 'node:test'
import { validateTopicReport } from '../dist/topic-report.js'

const ids = new Set(['r2', 'r3', 'r7'])
const candidate = {
  title: '预算执行',
  sections: [
    { heading: '月度预算缺口', layout: 'paragraphs', items: ['{{r7.channel}}当月的差额为{{r7.budgetGap}}。'] },
    { heading: '月度', layout: 'table', fields: ['period', 'channel', 'netRevenue', 'budgetRevenue', 'budgetGap', 'attainmentRate'], rowIds: ['r7'] },
    { heading: '日度', layout: 'table', fields: ['channel', 'budgetStatus', 'budgetGap'], columns: ['渠道', '状态', '差额'], rowIds: ['r3', 'r2'] },
  ],
}
test('expands each evidence table row from exactly its selected record in the declared order', () => {
  const result = validateTopicReport(candidate, ids)
  assert.deepEqual(result.sections[1], {
    heading: '月度', layout: 'table', items: [],
    columns: ['期间', '渠道', '净收入', '预算收入', '预算差额', '达成率'],
    rows: [['{{r7.period}}', '{{r7.channel}}', '{{r7.netRevenue}}', '{{r7.budgetRevenue}}', '{{r7.budgetGap}}', '{{r7.attainmentRate}}']],
  })
  assert.deepEqual(result.sections[2].columns, ['渠道', '状态', '差额'])
  assert.deepEqual(result.sections[2].rows, [
    ['{{r3.channel}}', '{{r3.budgetStatus}}', '{{r3.budgetGap}}'],
    ['{{r2.channel}}', '{{r2.budgetStatus}}', '{{r2.budgetGap}}'],
  ])
  assert.deepEqual(result.sections[0], { ...candidate.sections[0], columns: [], rows: [] })
})

test('rejects unsupported cells, unknown rows and ungrounded numbers with their exact location', () => {
  const table = candidate.sections[1]
  const check = (block, code, message) => assert.throws(() => validateTopicReport({ title: '预算执行', sections: [block] }, ids), { code, message })
  check({ ...table, rowIds: ['r999'] }, 'topic_evidence_id', /rowIds\[0\].*先查询/)
  check({ ...table, fields: ['channel', 'amount'] }, 'topic_evidence_field', /fields\[1\].*amount.*netRevenue/)
  check({ ...table, columns: ['期间'] }, 'topic_evidence_table_shape', /须与 fields 等长/)
  check({ ...table, rows: [['0', '2']] }, 'topic_evidence_table_shape', /rows 留空/)
  check({ ...table, heading: '11 月渠道' }, 'topic_unreferenced_number', /heading.*11.*period/)
  check({ ...table, layout: 'paragraphs' }, 'topic_evidence_table_shape', /证据表/)
  check({ heading: '缺口', layout: 'table', columns: ['日期', '差额'], rows: [['{{r3.period}}', '5.00']] },
    'topic_unreferenced_number', /rows\[0\]\[1\].*5/)
  check({ ...candidate.sections[0], items: ['存在缺口'] }, 'topic_missing_metric', /至少引用一个/)
})

test('grounds only complete dates from a single explicitly cited visible observation', () => {
  const rows = new Map([
    ['r2', ['r2', '2030-07-09', '西区', '103.00', '90.00', '13.00', '114.44%', '已达标', '', '1']],
    ['r7', ['r7', '2030-07', '西区', '103.00', '90.00', '13.00', '114.44%', '已达标', '2030-07-19', '1']],
  ])
  const asDraft = items => ({ title: '收入分析', sections: [{ heading: '表现', layout: 'paragraphs', items }] })
  const prose = asDraft(['2030年7月9日，{{r2.channel}}的净收入为{{r2.netRevenue}}。',
    '截至2030-07-19，{{r7.channel}}的达成率为{{r7.attainmentRate}}。'])
  assert.deepEqual(validateTopicReport(prose, rows).sections[0].items, [
    '{{r2.period}}，{{r2.channel}}的净收入为{{r2.netRevenue}}。',
    '截至{{r7.dataThrough}}，{{r7.channel}}的达成率为{{r7.attainmentRate}}。',
  ])
  const table = { title: '收入分析', sections: [{ heading: '明细', layout: 'table',
    columns: ['日期', '净收入'], rows: [['2030-07-09', '{{r2.netRevenue}}']] }] }
  assert.deepEqual(validateTopicReport(table, rows).sections[0].rows, [['{{r2.period}}', '{{r2.netRevenue}}']])
  for (const unsafe of [
    '2030-07-09 的整体表现。',
    '2030-07-09，{{r2.channel}}与{{r7.channel}}的差额为{{r2.budgetGap}}。',
    '2030-07-10，{{r2.channel}}收入{{r2.netRevenue}}。',
    '2030-07-19，{{r7.channel}}收入{{r7.netRevenue}}。',
    '截至2030-07-09，{{r2.channel}}的预算{{r2.budgetStatus}}。',
    '7月9日，{{r2.channel}}预算{{r2.budgetStatus}}。',
    '20300709，{{r2.channel}}差额13.00元，达成率114.44%。',
    '2030-07-09.01，{{r2.channel}}净收入{{r2.netRevenue}}。',
    '2030-07-09，{{r2.channel}}净收入103.00，达成率114.44%。',
  ]) {
    assert.throws(() => validateTopicReport(asDraft([unsafe]), rows), { code: 'topic_unreferenced_number' })
  }
  assert.throws(() => validateTopicReport(asDraft(['7月渠道{{r2.budgetStatus}}。', '净收入103.00元。']), rows),
    { code: 'topic_unreferenced_number', message: /items\[0\].*items\[1\]/ })
})

test('requires two comparable verified observations and checks the actual direction of a change', () => {
  const rows = new Map([
    ['r1', ['r1', '2032-10', '甲', '82.39', '100.00', '-17.61', '82.39%', '未达标', '2032-10-31', '1']],
    ['r2', ['r2', '2032-11', '甲', '84.05', '100.00', '-15.95', '84.05%', '未达标', '2032-11-30', '1']],
    ['r3', ['r3', '2032-08', '甲', '80.00', '100.00', '-20.00', '80.00%', '未达标', '2032-08-31', '1']],
    ['r4', ['r4', '2032-10', '乙', '79.00', '100.00', '-21.00', '79.00%', '未达标', '2032-10-31', '1']],
    ['r5', ['r5', '2032-10', '甲', '72.50', '100.00', '-27.50', '72.50%', '未达标', '2032-10-31', '1']],
  ])
  const sources = new Map([...rows.keys()].map(id => [id, id === 'r5' ? 'other' : 'source']))
  const run = item => validateTopicReport({ title: '业务观察', sections: [{ heading: '表现', layout: 'paragraphs', items: [item] }] }, rows, sources)
  for (const [text, why] of [
    ['{{r2.period}}的达成率为{{r2.attainmentRate}}，较上月回落。', /缺少明确/],
    ['达成率从{{r1.attainmentRate}}回落至{{r2.attainmentRate}}。', /相反.*82.39%.*84.05%/],
    ['{{r2.period}}的达成率环比持平，基期为{{r1.attainmentRate}}，本期为{{r2.attainmentRate}}。', /相反/],
    ['达成率环比上升，从{{r3.attainmentRate}}到{{r2.attainmentRate}}。', /比较基准不符/],
    ['达成率同比上升，从{{r1.attainmentRate}}到{{r2.attainmentRate}}。', /比较基准不符/],
    ['达成率由{{r4.attainmentRate}}升至{{r2.attainmentRate}}。', /同一来源和渠道/],
    ['达成率由{{r5.attainmentRate}}升至{{r2.attainmentRate}}。', /同一来源和渠道/],
    ['收入从{{r1.budgetRevenue}}回落到{{r2.netRevenue}}。', /多个指标/],
    ['不能判断业绩原因，{{r2.period}}的达成率{{r2.attainmentRate}}较上月回落。', /缺少明确/],
  ]) assert.throws(() => run(text), { code: 'topic_comparison_evidence', message: why })
  for (const text of [
    '达成率从{{r1.attainmentRate}}上升至{{r2.attainmentRate}}。',
    '达成率本期为{{r2.attainmentRate}}，高于上期的{{r1.attainmentRate}}。',
    '本期的收入预算{{r2.budgetRevenue}}，与上期的{{r1.budgetRevenue}}持平。',
    '预算缺口从{{r1.budgetGap}}收窄至{{r2.budgetGap}}。',
    '{{r2.period}}的达成率为{{r2.attainmentRate}}。缺少上期同口径依据，无法判断是否回落。',
    '{{r2.period}}的达成率为{{r2.attainmentRate}}，建议核实后续可提升的空间。',
    '{{r2.period}}的净收入{{r2.netRevenue}}低于预算。',
    '预算规则旨在扩大覆盖面。{{r2.period}}的净收入为{{r2.netRevenue}}。',
    '提高库存核算精度可以加强管理。该期的达成率为{{r2.attainmentRate}}。',
  ]) assert.equal(run(text).sections[0].items[0], text)
})
