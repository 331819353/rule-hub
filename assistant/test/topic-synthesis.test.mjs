import assert from 'node:assert/strict'
import test from 'node:test'
import { validateTopicSynthesis } from '../dist/topic-synthesis.js'

const units = [
  { id: 'u1', unit: '销售', status: 'complete', conclusion: { title: '销售', sections: [], evidence: [{ id: 'u1.e1' }] } },
  { id: 'u2', unit: '库存', status: 'missing' },
]

test('normalizes presentation details instead of rejecting the report', () => {
  const result = validateTopicSynthesis({
    title: ' 经营综合 ',
    sections: [
      { heading: '', layout: 'bullets', items: ['丢弃'] },
      { heading: '发现', layout: 'bullets', items: ['销售增长', ''] },
      { heading: '对比', layout: 'table', columns: ['单元', '结论'], rows: [['销售', '增长', '多余'], ['库存']] },
    ],
    references: ['u1.e1', 'u2', 'u9'],
    tones: [{ path: '/sections/0/items/0', tone: 'warning' }, { path: '/sections/9/items/0', tone: 'info' }],
  }, units)
  assert.equal(result.title, '经营综合')
  assert.deepEqual(result.sections.map(s => s.heading), ['发现', '对比'])
  assert.deepEqual(result.sections[0].items, ['销售增长'])
  assert.deepEqual(result.sections[1].rows, [['销售', '增长'], ['库存', '—']])
  assert.deepEqual(result.references, ['u1.e1', 'u2'])
  assert.deepEqual(result.tones, { '/sections/0/items/0': 'warning' })
})

test('rejects only a report without a title or content', () => {
  assert.throws(() => validateTopicSynthesis({ title: 't', sections: [{ heading: 'h', layout: 'bullets', items: [] }], references: ['u1'] }, units))
  assert.throws(() => validateTopicSynthesis({ title: ' ', sections: [{ heading: 'h', layout: 'bullets', items: ['x'] }], references: ['u1'] }, units))
  // Without a valid reference the synthesis cites the units it was written from,
  // and an overlong title is clipped instead of sending the report back.
  const loose = validateTopicSynthesis({ title: '长'.repeat(300), sections: [{ heading: 'h', layout: 'bullets', items: ['x'] }], references: ['u7'] }, units)
  assert.deepEqual(loose.references, ['u1', 'u2'])
  assert.ok(Buffer.byteLength(loose.title) <= 400)
})
