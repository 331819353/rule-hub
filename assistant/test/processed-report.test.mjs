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
  // A model that wrote nothing gets it back to fix: with processed rows there is
  // always something to report, so an empty report is never a valid answer.
  assert.throws(() => checkReport({ title: '无发现', sections: [], references: [] }, datasets),
    /报告不能为空/)
  // Only a run with no rows at all may conclude that there is nothing to report.
  assert.deepEqual(checkReport({ title: '无发现', sections: [], references: [] }, [{ id: 'd1', rows: [] }]),
    { title: '无发现', sections: [], references: [] })
})

test('the writer never receives the analysis unit name, section code or per-dataset design', async () => {
  const { writerDatasets } = await import('../dist/processed-report.js')
  const [dataset] = writerDatasets([{ id: 'd1', name: '订单', unit: 'aa', sectionCode: 's1', design: '思路', datasetId: 'o', rule: {}, rows: [] }])
  // units is what the writer must read the measurement unit from.
  assert.deepEqual(Object.keys(dataset).sort(), ['datasetId', 'id', 'name', 'rows', 'rule', 'units'])
})

test('readability notes flag process wording, raw field names and a unit name used as a unit', async () => {
  const { readabilityNotes } = await import('../dist/processed-report.js')
  const columns = [{ field: 'amount_sum', label: '金额合计' }, { field: '区域', label: '区域' }]
  const report = { title: '经营概况', sections: [
    { heading: '概况', items: ['金额合计 210 aa，口径校验一致', 'amount_sum 最高的是华东'] },
    { heading: '明细', columns: ['区域', '金额合计'], rows: [['华东', '210']] },
  ] }
  const notes = readabilityNotes(report, [{ id: 'd1', columns, rows: [] }], ['aa'])
  assert.equal(notes.length, 3)
  assert.match(notes[0], /口径校验/)
  assert.match(notes[1], /amount_sum→金额合计/)
  assert.match(notes[2], /「aa」是分析单元名称/)
  const clean = { title: '经营概况', sections: [{ heading: '概况', items: ['华东金额合计 210 元，占全部的 70%'] }] }
  assert.deepEqual(readabilityNotes(clean, [{ id: 'd1', columns, rows: [] }], ['aa']), [])
})

test('the writer is told to translate raw enum values into business wording', async () => {
  const { processedReportPrompt, chunkReportPrompt } = await import('../dist/processed-report.js')
  for (const prompt of [processedReportPrompt, chunkReportPrompt]) {
    assert.match(prompt, /decreaseOverTarget/)
    assert.match(prompt, /译成业务中文|译成/)
  }
})

test('a self-contradicting report is detected so the writer must repair it', async () => {
  const { reportContradictions } = await import('../dist/processed-report.js')
  const observed = { title: '达成', sections: [{ heading: '异常与风险',
    items: ['国内产业整体月度利润中已有0个月为负，说明亏损并非单月偶发。'] }] }
  const found = reportContradictions(observed)
  assert.equal(found.length, 1)
  assert.match(found[0].problem, /0/)

  const counted = reportContradictions({ title: '达成', sections: [{ heading: '概况',
    items: ['本期无对象为负。', '另有 4 个对象为负，合计亏损 3000 万。'] }] })
  assert.equal(counted.length, 1)

  // A consistent report and one split across sections are not contradictions.
  assert.deepEqual(reportContradictions({ title: '达成', sections: [{ heading: '概况',
    items: ['4 个产业当月利润为负。', '9 个产业完成率不足 80%。'] }] }), [])
  assert.deepEqual(reportContradictions({ title: '达成', sections: [
    { heading: 'A', items: ['0 个月为负。'] }, { heading: 'B', items: ['3 个月为负。'] }] }), [])
})

test('a dataset states its unit through its unit columns', async () => {
  const { datasetUnitHints, processedManifest, writerDatasets } = await import('../dist/processed-report.js')
  const rows = [
    { name: '制冷', yl_sj: '1411.7', cunit: '元', iunit: '1' },
    { name: '空调', yl_sj: '900.1', cunit: '元', iunit: '1' },
  ]
  assert.deepEqual(datasetUnitHints(rows), [{ column: 'cunit', values: ['元'] }, { column: 'iunit', values: ['1'] }])
  // Values are deduplicated and bounded.
  const many = Array.from({ length: 20 }, (_, i) => ({ cunit: '单位' + i }))
  assert.deepEqual(datasetUnitHints(many), [{ column: 'cunit', values: ['单位0', '单位1', '单位2', '单位3', '单位4'] }])
  // A dataset without a unit column yields no hint.
  assert.deepEqual(datasetUnitHints([{ amount: '1' }]), [])

  const dataset = { id: 'd1', name: '利润', datasetId: 'ds', rule: {}, rows }
  assert.deepEqual(processedManifest([dataset])[0].units, datasetUnitHints(rows))
  assert.deepEqual(writerDatasets([dataset])[0].units, datasetUnitHints(rows))

  const { processedReportPrompt } = await import('../dist/processed-report.js')
  assert.match(processedReportPrompt, /units/)
  assert.match(processedReportPrompt, /不换算成/)
  const { datasetBriefPrompt } = await import('../dist/dataset-brief.js')
  assert.match(datasetBriefPrompt, /units/)
})

test('a diagnostic dump of dataset ids and row counts is rejected', () => {
  const dumps = {
    title: '数据诊断',
    sections: [
      { heading: 'd1 全球利润-国内 行数=3', layout: 'table', columns: ['行数'], rows: [['3']] },
      { heading: 'd2 行数=4', layout: 'table', columns: ['行数'], rows: [['4']] },
    ],
    references: [{ dataset: 'd1', row: 1 }],
  }
  assert.throws(() => checkReport(dumps, datasets), /罗列数据集或行数/)
})

test('the outline shows the writer what its own script produced', async () => {
  const { reportOutline } = await import('../dist/processed-report.js')
  const outline = reportOutline({
    title: '达成分析',
    sections: [
      { heading: '经营概况', items: ['完成率 85.9%'] },
      { heading: '明细', columns: ['对象', '收入'], rows: [['制冷', '-0.7%'], ['厨电', '-7.5%']] },
    ],
    references: [{ dataset: 'd1', row: 1 }, { dataset: 'd1', row: 3 }, { dataset: 'd2', row: 2 }],
  })
  assert.match(outline, /报告标题：达成分析/)
  assert.match(outline, /板块 1「经营概况」正文 完成率 85\.9%/)
  assert.match(outline, /板块 2「明细」表格 2 行，首行 制冷 \/ -0\.7%/)
  assert.match(outline, /引用加工记录：d1=2 行、d2=1 行/)
})

test('a section titled with a dataset and its row count is a dump, not a finding', () => {
  for (const heading of ['全球利润-国内（3行）', '产品收入 (4 rows)', 'd7 产品收入 行数=4', '明细 rows=12 partial=undefined']) {
    assert.throws(() => checkReport({
      title: '数据通读',
      sections: [{ heading, layout: 'table', columns: ['对象'], rows: [['制冷']] }],
      references: [{ dataset: 'd1', row: 1 }],
    }, datasets), /罗列数据集或行数/, heading)
  }
  // A business heading that happens to name a dataset stays valid.
  const ok = checkReport({ title: '达成', sections: [{ heading: '全球利润-国内 完成率', layout: 'bullets', items: ['82.1%'] }],
    references: [{ dataset: 'd1', row: 1 }] }, datasets)
  assert.equal(ok.sections[0].heading, '全球利润-国内 完成率')
})

test('raw machine-precision numbers must be formatted before delivery', () => {
  assert.throws(() => checkReport({
    title: '达成',
    sections: [{ heading: '收入', layout: 'bullets', items: ['年累实际 3519854.0087032844 元'] }],
    references: [{ dataset: 'd1', row: 1 }],
  }, datasets), /未整理的原始数值/)
  // Two decimals and percentages stay valid.
  const ok = checkReport({ title: '达成', sections: [{ heading: '收入', layout: 'bullets', items: ['年累实际 351.99 万元，完成率 82.15%'] }],
    references: [{ dataset: 'd1', row: 1 }] }, datasets)
  assert.equal(ok.sections.length, 1)
})

test('a long record dump and an exploration title are rejected', () => {
  const rows = Array.from({ length: 20 }, (_, i) => ['对象' + i, '100'])
  assert.throws(() => checkReport({
    title: '达成', sections: [{ heading: '明细', layout: 'table', columns: ['对象', '金额'], rows }],
    references: [{ dataset: 'd1', row: 1 }],
  }, datasets), /像是把加工记录直接列出来/)
  assert.throws(() => checkReport({
    title: '数据勘察', sections: [{ heading: '概览', layout: 'bullets', items: ['收入 100 元'] }],
    references: [{ dataset: 'd1', row: 1 }],
  }, datasets), /是在勘察数据/)
})
