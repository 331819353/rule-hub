import assert from 'node:assert/strict'
import test from 'node:test'
import { checkBrief, groupDatasets, runDatasetBrief } from '../dist/dataset-brief.js'

const datasets = [
  { id: 'd1', name: '订单', rows: [{ amount: '120' }, { amount: '90' }] },
  { id: 'd2', name: '退款', rows: [{ amount: '15' }] },
]

test('groups datasets into at most three sub-agents, keeping order', () => {
  const many = ['a', 'b', 'c', 'd', 'e'].map(id => ({ id, rows: [] }))
  assert.deepEqual(groupDatasets(many).map(group => group.map(d => d.id)), [['a', 'd'], ['b', 'e'], ['c']])
  assert.deepEqual(groupDatasets(datasets).map(group => group.map(d => d.id)), [['d1'], ['d2']])
})

test('a brief is computed in the sandbox from the complete rows', async () => {
  const script = '({datasets})=>({datasets:datasets.map(d=>({id:d.id,metrics:[{name:"金额合计",value:d.rows.reduce((s,r)=>s+Number(r.amount),0)}],findings:[{text:"最大一笔在第 1 行",rows:[1,1]}]}))})'
  const brief = await runDatasetBrief(script, datasets, new AbortController().signal)
  assert.deepEqual(brief.datasets.map(d => [d.id, d.name, d.rowCount, d.metrics[0].value, d.findings[0].rows]),
    [['d1', '订单', 2, '210', [1]], ['d2', '退款', 1, '15', [1]]])
})

test('rejects briefs that miss a dataset or cite rows that do not exist', () => {
  assert.throws(() => checkBrief({ datasets: [{ id: 'd1' }] }, datasets), /缺少数据集 d2/)
  assert.throws(() => checkBrief({ datasets: [{ id: 'd9' }] }, datasets), /不存在的数据集 d9/)
  assert.throws(() => checkBrief({ datasets: [{ id: 'd1', findings: [{ text: '异常', rows: [3] }] }, { id: 'd2' }] }, datasets), /行号 3 超出范围 1-2/)
  assert.throws(() => checkBrief([], datasets), /须返回/)
})

test('caps and clips a brief so it fits the main agent context', () => {
  const brief = checkBrief({ datasets: [
    { id: 'd1', metrics: Array.from({ length: 20 }, (_, i) => ({ name: '指标' + i, value: i })), findings: [{ text: '长'.repeat(500), rows: [] }, { text: '' }] },
    { id: 'd2', metrics: [{ name: '', value: 1 }, { name: '空值' }] },
  ] }, datasets)
  assert.equal(brief.datasets[0].metrics.length, 12)
  assert.equal(brief.datasets[0].findings.length, 1)
  assert.ok(Buffer.byteLength(brief.datasets[0].findings[0].text) <= 300)
  assert.deepEqual(brief.datasets[1].metrics, [])
})

test('the dataset brief asks for business wording instead of raw enum identifiers', async () => {
  const { datasetBriefPrompt } = await import('../dist/dataset-brief.js')
  assert.match(datasetBriefPrompt, /decreaseOverTarget/)
})
