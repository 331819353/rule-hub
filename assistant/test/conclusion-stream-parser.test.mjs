import assert from 'node:assert/strict'
import test from 'node:test'
import { ConclusionStreamParser } from '../dist/conclusion-stream-parser.js'

function collectDeltas(jsonText, chunkSize) {
  const deltas = []
  const parser = new ConclusionStreamParser(delta => deltas.push(delta))
  for (let i = 0; i < jsonText.length; i += chunkSize) {
    parser.push(jsonText.slice(i, i + chunkSize))
  }
  parser.finish()
  return deltas
}

function reconstruct(deltas) {
  let title = ''
  const sections = []
  const ensureSection = index => {
    while (sections.length <= index) {
      sections.push({ heading: '', layout: '', items: [], columns: [], rows: [] })
    }
    return sections[index]
  }
  for (const d of deltas) {
    if (d.type === 'title') {
      title += d.delta
    } else if (d.type === 'section_heading') {
      ensureSection(d.index).heading += d.delta
    } else if (d.type === 'section_layout') {
      ensureSection(d.index).layout = d.layout
    } else if (d.type === 'section_item') {
      const sec = ensureSection(d.index)
      while (sec.items.length <= d.itemIndex) sec.items.push('')
      sec.items[d.itemIndex] += d.delta
    } else if (d.type === 'section_column') {
      const sec = ensureSection(d.index)
      while (sec.columns.length <= d.columnIndex) sec.columns.push('')
      sec.columns[d.columnIndex] += d.delta
    } else if (d.type === 'section_cell') {
      const sec = ensureSection(d.index)
      while (sec.rows.length <= d.rowIndex) sec.rows.push([])
      while (sec.rows[d.rowIndex].length <= d.columnIndex) sec.rows[d.rowIndex].push('')
      sec.rows[d.rowIndex][d.columnIndex] += d.delta
    }
  }
  return { title, sections }
}

test('ConclusionStreamParser streams title, paragraphs, and tables across arbitrary chunk sizes while ignoring internal fields', () => {
  const payload = {
    references: [{ dataset: 'd1', row: 2, secret: 'do-not-leak' }],
    tones: { '/title': 'critical' },
    title: '华东经营结论 <span style="color:#d93025">重点</span>',
    sections: [
      {
        heading: '核心判断',
        layout: 'paragraphs',
        items: [
          '达成率 <strong>104.2%</strong>，超出目标。\n第二行"引用"\\斜杠。',
          '风险提示：华东区 < 90% 的门店共 3 家。',
        ],
      },
      {
        columns: ['渠道', '收入'],
        rows: [
          ['直营', '1200'],
          ['分销', '800'],
        ],
        layout: 'table',
        heading: '分渠道明细',
      },
    ],
  }
  const raw = JSON.stringify(payload)

  for (const chunkSize of [1, 2, 3, 7, 31, raw.length]) {
    const deltas = collectDeltas(raw, chunkSize)
    const built = reconstruct(deltas)
    assert.equal(built.title, payload.title, `chunkSize=${chunkSize}`)
    assert.equal(built.sections.length, 2, `chunkSize=${chunkSize}`)
    assert.equal(built.sections[0].heading, '核心判断')
    assert.equal(built.sections[0].layout, 'paragraphs')
    assert.deepEqual(built.sections[0].items, payload.sections[0].items)
    assert.equal(built.sections[1].heading, '分渠道明细')
    assert.equal(built.sections[1].layout, 'table')
    assert.deepEqual(built.sections[1].columns, ['渠道', '收入'])
    assert.deepEqual(built.sections[1].rows, [['直营', '1200'], ['分销', '800']])

    // Verify no internal fields leaked
    const serialized = JSON.stringify(deltas)
    assert.ok(!serialized.includes('do-not-leak'))
    assert.ok(!serialized.includes('references'))
    assert.ok(!serialized.includes('tones'))
  }
})

test('ConclusionStreamParser decodes split unicode escapes and surrogate pairs', () => {
  const raw = '{"title":"\\u534e\\u4e1c \\uD83D\\uDE00 \\u4e2d\\u6587","sections":[]}'
  const deltas = collectDeltas(raw, 2)
  const built = reconstruct(deltas)
  assert.equal(built.title, '华东 😀 中文')
})

test('ConclusionStreamParser stops safely on malformed JSON without throwing', () => {
  const deltas = collectDeltas('{"title":"ok", broken!!!', 3)
  assert.equal(reconstruct(deltas).title, 'ok')
})
