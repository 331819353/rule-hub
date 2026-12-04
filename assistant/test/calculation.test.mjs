import assert from 'node:assert/strict'
import test from 'node:test'
import {
  assertPublishedCalculationOutput, executeCalculation, executeVerifiedCalculation,
  packagePrompt, preflightPublishedCalculation,
} from '../dist/calculation.js'

const signal = new AbortController().signal

test('runs a generated function on JSON values without access to host APIs', async () => {
  const script = `input => ({
    datasets: [String(BigInt(input.cents) + 1n), typeof process, typeof fetch, typeof require, typeof Deno]
  })`
  assert.deepEqual(await executeCalculation(script, { cents: '9007199254740999' }, signal),
    ['9007199254741000', 'undefined', 'undefined', 'undefined', 'undefined'])
})

test('interrupts unbounded execution and allocation before returning results', async () => {
  await assert.rejects(executeCalculation('() => { while (true) {} }', {}, signal), /脚本执行失败/)
  const allocate = '() => { const held = []; while (true) held.push(new Array(10000).fill(0)) }'
  await assert.rejects(executeCalculation(allocate, {}, signal), /脚本执行失败/)
})

test('requires a structured result', async () => {
  await assert.rejects(executeCalculation('() => [1, 2, 3]', {}, signal), /datasets/)
})

test('published scripts have no clock or random number source', async () => {
  const script = '() => ({datasets:[typeof Date, typeof Math.random]})'
  assert.deepEqual(await executeCalculation(script, {}, signal, true), ['undefined', 'undefined'])
})

test('published scripts must return explicit, portable field types', () => {
  const group = { period: '', channel: '', through: '', rows: 1, actualCents: '25', budgetCents: '0', gapCents: '25', attainmentBps: null }
  const result = [{ id: 'daily', gapColors: false, views: ['overview'], groups: [group] }]
  assert.doesNotThrow(() => assertPublishedCalculationOutput(result))
  assert.throws(() => assertPublishedCalculationOutput([{ ...result[0], groups: [{ ...group, through: null }] }]), /契约/)
})

const publishedExample = packagePrompt.slice(packagePrompt.indexOf('\n(input) =>') + 1)

test('checks sandbox output against all requested groups and exact signed arithmetic', async () => {
  const input = { datasets: [{ id: 'month', rows: [
    { period: '2034-02', channel: '甲', actualCents: '90071992547409935', budgetCents: '0', through: '2034-02-28' },
    { period: '2034-03', channel: '乙', actualCents: '1', budgetCents: '-32', through: '' },
  ] }] }
  const [dataset] = await executeVerifiedCalculation(publishedExample, input, signal)
  assert.equal(dataset.groups.length, 5)
  assert.equal(dataset.groups.find(group => group.channel === '甲').actualCents, '90071992547409935')
  assert.equal(dataset.groups.find(group => group.channel === '甲').attainmentBps, null)
  assert.equal(dataset.groups.find(group => group.channel === '乙').attainmentBps, '-313')

  const wrongGap = publishedExample.replace('(group.actual - group.budget).toString()', 'group.actual.toString()')
  await assert.rejects(executeVerifiedCalculation(wrongGap, input, signal), /金额或达成率未通过复算/)
})

test('preflights generated packages across empty and populated data with consistent display settings', async () => {
  await preflightPublishedCalculation(publishedExample, 'day', signal)
  await preflightPublishedCalculation(publishedExample, 'month', signal)

  await assert.rejects(preflightPublishedCalculation(publishedExample, 'day', signal, { views: ['channels'], gapColors: false }), /已编译的规则一致/)
  await assert.rejects(preflightPublishedCalculation(publishedExample, 'month', signal, { views: ['overview', 'periods', 'channels'], gapColors: true }), /已编译的规则一致/)

  const variableDisplay = publishedExample.replace('gapColors: false', 'gapColors: dataset.rows.length > 0')
  assert.notEqual(variableDisplay, publishedExample)
  await assert.rejects(preflightPublishedCalculation(variableDisplay, 'month', signal), /相同的视图顺序和标色设置/)
})
