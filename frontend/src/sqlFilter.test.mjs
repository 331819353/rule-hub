import assert from 'node:assert/strict'
import test from 'node:test'
import { addConditions, buildConditions, operatorsFor, removableParameters, removeCondition, splitFilter, suggestName } from './sqlFilter.ts'

test('首次添加时外包原语句，再次添加只追加条件，全部移除后还原', () => {
  const source = 'SELECT region, SUM(amt) AS total\nFROM sales\nGROUP BY region'
  const once = addConditions(source+' ;\n', buildConditions('mysql',['region'],'in','region'))
  assert.equal(once, 'SELECT * FROM (\n'+source+'\n) rulehub_filter\nWHERE rulehub_filter.`region` IN (:region)')
  const twice = addConditions(once, buildConditions('mysql',['total'],'between','total'))
  assert.equal(twice, once+'\n  AND rulehub_filter.`total` >= :total_start\n  AND rulehub_filter.`total` <= :total_end')
  assert.deepEqual([...removableParameters(twice)], ['region','total_start','total_end'])
  assert.equal(['region','total_start','total_end'].reduce(removeCondition, twice), source)
})

test('各种条件都能识别，列名中的引号加倍', () => {
  for (const connector of ['mysql','starrocks','oracle']) for (const type of ['string','decimal','boolean']) for (const operator of operatorsFor(type)) {
    const conditions = buildConditions(connector,['a`"b'],operator,'p')
    assert.deepEqual(splitFilter(addConditions('select 1',conditions)), {inner:'select 1',conditions:conditions.map(text=>({text,optional:false}))})
  }
  assert.deepEqual(buildConditions('oracle',['A"B'],'contains','p'), ['INSTR(rulehub_filter."A""B", :p) > 0'])
})

test('手工改动过的条件不识别，原语句也使用的参数不可移除', () => {
  const edited = addConditions('select 1 a',buildConditions('mysql',['a'],'eq','a'))+' OR 1 = 1'
  assert.deepEqual(splitFilter(edited), {inner:edited,conditions:[]})
  const shared = addConditions('select a from t where b = :a',buildConditions('mysql',['a'],'eq','a'))
  assert.equal(removableParameters(shared).size, 0)
})

test('参数名取自列名并避开重复', () => {
  assert.equal(suggestName('REGION',[]), 'region')
  assert.equal(suggestName('storeCode',['STORECODE']), 'storeCode_2')
  assert.equal(suggestName('amt',['amt_start']), 'amt_2')
  assert.equal(suggestName('销售额',['param1']), 'param2')
})

test('可选条件以 1 = 1 开头，与必填条件混用时仍可识别和移除', () => {
  const text = addConditions(addConditions('select 1 a',buildConditions('mysql',['a'],'eq','a')),
    [...buildConditions('mysql',['x','y','z'],'contains','keyword'),...buildConditions('mysql',['c'],'any','category')],true)
  assert.equal(text, 'SELECT * FROM (\nselect 1 a\n) rulehub_filter\nWHERE 1 = 1\n  AND rulehub_filter.`a` = :a'
    +'\n  [[AND (INSTR(rulehub_filter.`x`, :keyword) > 0 OR INSTR(rulehub_filter.`y`, :keyword) > 0 OR INSTR(rulehub_filter.`z`, :keyword) > 0)]]'
    +'\n  [[AND HAS_ANY(rulehub_filter.`c`, :category)]]')
  assert.deepEqual([...removableParameters(text)], ['a','keyword','category'])
  assert.equal(removeCondition(removeCondition(text,'keyword'),'category'), 'SELECT * FROM (\nselect 1 a\n) rulehub_filter\nWHERE rulehub_filter.`a` = :a')
  assert.equal(['a','keyword','category'].reduce(removeCondition,text), 'select 1 a')
})
