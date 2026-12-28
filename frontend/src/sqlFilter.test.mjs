import assert from 'node:assert/strict'
import test from 'node:test'
import { buildFilters, separateFilters, suggestName } from './sqlFilter.ts'

const wrap = (inner, lines) => 'SELECT * FROM (\n'+inner+'\n) rulehub_filter\nWHERE '+lines.join('\n')

test('介于拆成两个过滤参数，其余条件只有一个', () => {
  assert.deepEqual(buildFilters('between',['total'],'total'), [{name:'total_start',operator:'ge',columns:['total']},{name:'total_end',operator:'le',columns:['total']}])
  assert.deepEqual(buildFilters('contains',['a','b'],'keyword'), [{name:'keyword',operator:'contains',columns:['a','b']}])
})

test('早期写进语句的条件还原为原语句与过滤参数', () => {
  const inner = 'SELECT a, b\nFROM t\nWHERE d > :day'
  const text = wrap(inner,['1 = 1','  AND rulehub_filter.`a` >= :low','  [[AND (INSTR(rulehub_filter.`a`, :keyword) > 0 OR INSTR(rulehub_filter.`b``x`, :keyword) > 0)]]',
    '  [[AND HAS_ANY(rulehub_filter.`b`, :kind)]]','  [[AND INSTR(rulehub_filter."C", :c) > 0]]'])
  assert.deepEqual(separateFilters(text,()=>true), {text:inner,filters:[{name:'low',operator:'ge',columns:['a']},{name:'keyword',operator:'contains',columns:['a','b`x']},
    {name:'kind',operator:'any',columns:['b']},{name:'c',operator:'contains',columns:['C']}]})
  assert.deepEqual(separateFilters(text,()=>false), {text,filters:[]})
  assert.deepEqual(separateFilters(wrap(inner,['rulehub_filter.`a` IN (:a)','  AND rulehub_filter.`b` <> :b']),()=>true).filters.map(f=>f.operator), ['in','ne'])
})

test('手工改动、共用参数与普通语句保持原样', () => {
  for (const text of ['select 1', wrap('select a',['rulehub_filter.`a` = :a OR 1 = 1']), wrap('select a from t where b = :a',['1 = 1','  [[AND rulehub_filter.`a` = :a]]'])]) {
    assert.deepEqual(separateFilters(text,()=>true), {text,filters:[]})
  }
})

test('参数名取自列名并避开重复', () => {
  assert.equal(suggestName('REGION',[]), 'region')
  assert.equal(suggestName('storeCode',['STORECODE']), 'storeCode_2')
  assert.equal(suggestName('amt',['amt_start']), 'amt_2')
  assert.equal(suggestName('销售额',['param1']), 'param2')
})
