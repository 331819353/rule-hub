import assert from 'node:assert/strict'
import test from 'node:test'
import { checkReport } from '../dist/processed-report.js'

const datasets = [{ id: 'd1', rows: [{ total: '210' }, { total: '90' }] }]

test('normalizes unit report presentation instead of rejecting it', () => {
  const report = checkReport({
    title: ' 销售结论 ', extra: 'ignored',
    sections: [
      { heading: '', layout: 'bullets', items: ['略过'] },
      { heading: '发现', layout: 'unknown', items: ['合计 210', ''] },
      { heading: '明细', layout: 'table', columns: ['种类', '金额'], rows: [['a', '210', '多余'], ['b'], ['', '']] },
    ],
    references: [{ dataset: 'd1', row: 1 }, { dataset: 'd1', row: 1 }, { dataset: 'd1', row: 2 }],
    tones: { '/sections/0/items/0': 'warning', '/sections/9/items/0': 'info', '/title': 'glow' },
  }, datasets)
  assert.equal(report.title, '销售结论')
  assert.deepEqual(report.sections.map(s => s.layout), ['paragraphs', 'table'])
  assert.deepEqual(report.sections[1].rows, [['a', '210'], ['b', '—']])
  assert.deepEqual(report.references, [{ dataset: 'd1', row: 1 }, { dataset: 'd1', row: 2 }])
  assert.deepEqual(report.tones, { '/sections/0/items/0': 'warning' })
})

test('keeps the hard checks on title and citations', () => {
  const sections = [{ heading: '发现', layout: 'bullets', items: ['合计 210'] }]
  assert.throws(() => checkReport({ sections, references: [{ dataset: 'd1', row: 1 }] }, datasets))
  assert.throws(() => checkReport({ title: 't', sections, references: [] }, datasets))
  assert.throws(() => checkReport({ title: 't', sections, references: [{ dataset: 'd1', row: 9 }] }, datasets))
  assert.throws(() => checkReport({ title: 't', sections, references: [{ dataset: 'd9', row: 1 }] }, datasets))
  assert.deepEqual(checkReport({ title: '无发现', sections: [], references: [] }, datasets), { title: '无发现', sections: [], references: [] })
})
