import assert from 'node:assert/strict'
import test from 'node:test'
import { analysisBrief, collectNumbers, runQuery, uncoveredSections, ungroundedNumbers, withGapSection } from '../dist/unit-analysis.js'

// Six raw orders as the Go service sends them: numbers arrive as decimal text.
const orders = [
  { kind: 'A', region: 'east', status: 'open', amount: '100' },
  { kind: 'A', region: 'west', status: 'closed', amount: '50' },
  { kind: 'B', region: 'east', status: 'open', amount: '300' },
  { kind: 'B', region: 'east', status: 'closed', amount: '20' },
  { kind: 'C', region: 'west', status: 'open', amount: '30' },
  { kind: 'C', region: 'west', status: '', amount: null },
]

// The query tool groups, filters and ranks the complete rows, and share is a
// percentage of the filtered total, so ratios never depend on model arithmetic.
test('query aggregates the complete raw rows', () => {
  const byRegion = runQuery(orders, { groupBy: ['region'], metrics: [{ op: 'count' }, { op: 'sum', field: 'amount', as: 'total' }, { op: 'share', field: 'amount', as: 'pct' }], orderBy: [{ field: 'total', desc: true }] })
  assert.equal(byRegion.matchedRows, 6)
  assert.deepEqual(byRegion.rows, [
    { region: 'east', count: 3, total: 420, pct: 84 },
    { region: 'west', count: 3, total: 80, pct: 16 },
  ])
  const open = runQuery(orders, { where: [{ field: 'status', op: 'eq', value: 'open' }], groupBy: ['kind'], metrics: [{ op: 'sum', field: 'amount' }], orderBy: [{ field: 'sum_amount', desc: true }], limit: 1 })
  assert.deepEqual(open, { matchedRows: 3, groups: 3, rows: [{ kind: 'B', sum_amount: 300 }] })
  assert.equal(runQuery(orders, { where: [{ field: 'status', op: 'isNull' }] }).rows[0].count, 1)
  assert.throws(() => runQuery(orders, { metrics: [{ op: 'sum' }] }), /需要 field/)
  assert.throws(() => runQuery(orders, { metrics: [{ op: 'median', field: 'amount' }] }), /不支持的统计/)
})

// Figures in the conclusion must come from something a tool returned; ratios
// may be written as percentages and small ordinals or years are not checked.
test('flags figures that no tool result supports', () => {
  const observed = new Set()
  collectNumbers({ rows: [{ total: 420, pct: 0.84 }, { note: 'east 占 16.04' }] }, observed)
  const report = { title: '2026 年订单', sections: [{ heading: '地区', items: ['east 金额 420，占 84%，west 占 16.0%', '第 3 名', '未知金额 999'] }] }
  assert.deepEqual(ungroundedNumbers(report, observed), ['999'])
})

// Each authored section must be answered or named as a gap.
test('reports design sections left unanswered and surfaces gaps', () => {
  const design = '## 各地區訂單表現\n比較\n## 未結案風險\n統計\n## 建議\n跟進'
  const report = { title: 't', sections: [{ heading: '各地區訂單表現：east 領先', items: ['x'] }] }
  assert.deepEqual(uncoveredSections(design, report, [{ section: '建議' }]), ['未結案風險'])
  const shown = withGapSection({ title: 't', sections: [], gaps: [{ section: '未結案風險', reason: '缺少狀態字段' }, { section: ' ', reason: '' }] })
  assert.deepEqual(shown.sections, [{ heading: '未能分析的部分', layout: 'bullets', items: ['未結案風險：缺少狀態字段'] }])
})

// Small data is sent whole in the first message; large data only as examples.
test('inlines rows only when they fit the first message', () => {
  const small = analysisBrief({ title: 't', design: 'd', rules: { logic: [], style: [] }, datasets: [{ id: 'd1', name: '訂單', rows: orders }] })
  assert.equal(small.rowsInline, true)
  assert.equal(small.datasets[0].rows.length, 6)
  assert.equal(small.datasets[0].rows[0].row, 1)
  const many = Array.from({ length: 3000 }, (_, i) => ({ id: i, note: 'x'.repeat(30) }))
  const large = analysisBrief({ title: 't', design: 'd', rules: { logic: [], style: [] }, datasets: [{ id: 'd1', name: '大表', rows: many }] })
  assert.equal(large.rowsInline, false)
  assert.equal(large.datasets[0].rowCount, 3000)
  assert.equal(large.datasets[0].rows.length, 5)
})
