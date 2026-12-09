import assert from 'node:assert/strict'
import test from 'node:test'
import { ConclusionHtmlStream, conclusionAnswerHtml } from '../dist/conclusion-html-stream.js'
import { ConclusionStreamParser } from '../dist/conclusion-stream-parser.js'

const conclusion = {
  title: '库存<strong>风险</strong>结论',
  sections: [
    { heading: '总体概况', layout: 'paragraphs', items: ['东区工单 3 笔，\n其中 P1 1 笔。', '整体可控。'] },
    { heading: '行动建议', layout: 'bullets', items: ['补货', '促销'] },
    { heading: '分品类', layout: 'table', columns: ['品类', '缺口'], rows: [['空调', '12'], ['冰箱', '0']] },
  ],
}

const expected = '<h3>库存<strong>风险</strong>结论</h3>'
  + '<section><h4>总体概况</h4><p>东区工单 3 笔，<br>其中 P1 1 笔。</p><p>整体可控。</p></section>'
  + '<section><h4>行动建议</h4><ul><li>补货</li><li>促销</li></ul></section>'
  + '<section><h4>分品类</h4><table><thead><tr><th>品类</th><th>缺口</th></tr></thead>'
  + '<tbody><tr><td>空调</td><td>12</td></tr><tr><td>冰箱</td><td>0</td></tr></tbody></table></section>'

test('conclusionAnswerHtml renders paragraphs, bullets and tables as one HTML answer', () => {
  assert.equal(conclusionAnswerHtml(conclusion), expected)
})

test('streamed fragments from token-sized deltas concatenate to the final answer', () => {
  for (const chunkSize of [1, 3, 7, 64]) {
    const stream = new ConclusionHtmlStream()
    let answer = ''
    const parser = new ConclusionStreamParser(delta => { answer += stream.push(delta) })
    const json = JSON.stringify(conclusion)
    for (let i = 0; i < json.length; i += chunkSize) parser.push(json.slice(i, i + chunkSize))
    answer += stream.finish()
    assert.equal(answer, expected, `chunk size ${chunkSize}`)
  }
})

test('items written before their layout fall back to paragraphs and stay well-formed', () => {
  const stream = new ConclusionHtmlStream()
  const html = stream.push({ type: 'section_item', index: 0, itemIndex: 0, delta: '甲' })
    + stream.push({ type: 'section_heading', index: 1, delta: '乙' })
    + stream.finish()
  assert.equal(html, '<section><p>甲</p></section><section><h4>乙</h4></section>')
})
