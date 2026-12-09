import assert from 'node:assert/strict'
import test from 'node:test'
import { contextBudget, messageTokens, pruneToolResults } from '../dist/context-budget.js'

// toolResult builds one tool result message with a text body of the given size.
function toolResult(id, name, chars) {
  return { role: 'toolResult', toolCallId: id, toolName: name, content: [{ type: 'text', text: 'x'.repeat(chars) }], isError: false, timestamp: 0 }
}

// call builds the assistant message that issued a tool call.
function call(id, name, args = {}) {
  return { role: 'assistant', content: [{ type: 'toolCall', id, name, arguments: args }], stopReason: 'toolUse', timestamp: 0 }
}

function conversation() {
  return [
    { role: 'user', content: '任务', timestamp: 0 },
    call('c1', 'get_unit_context'), toolResult('c1', 'get_unit_context', 8000),
    call('c2', 'query_dataset', { dataset: 'd1', limit: 50 }), toolResult('c2', 'query_dataset', 8000),
    call('c3', 'query_dataset', { dataset: 'd2' }), toolResult('c3', 'query_dataset', 8000),
    call('c4', 'submit_unit_conclusion'), toolResult('c4', 'submit_unit_conclusion', 8000),
    call('c5', 'process_dataset'), toolResult('c5', 'process_dataset', 8000),
    call('c6', 'query_dataset'), toolResult('c6', 'query_dataset', 8000),
    call('c7', 'compute'), toolResult('c7', 'compute', 8000),
  ]
}

const total = messages => messages.reduce((sum, m) => sum + messageTokens(m), 0)

test('contextBudget reserves output, fixed text and a safety margin', () => {
  const budget = contextBudget(100_000, 8_000, '')
  assert.equal(budget.messageTokens, 82_000)
  // A tiny window still leaves a quarter for messages.
  assert.equal(contextBudget(20_000, 16_000, 'x'.repeat(80_000)).messageTokens, 5_000)
})

test('pruneToolResults leaves messages within budget untouched', () => {
  const messages = conversation()
  const result = pruneToolResults(messages, Number.POSITIVE_INFINITY)
  assert.equal(result.messages, messages)
  assert.equal(result.pruned, 0)
})

test('pruneToolResults replaces the oldest unpinned results first and keeps recent, kept and pinned ones', () => {
  const messages = conversation()
  const before = JSON.stringify(messages)
  const budget = total(messages) - 3000
  const result = pruneToolResults(messages, budget, {
    pinnedTools: new Set(['get_unit_context']),
    keptTools: new Set(['submit_unit_conclusion']),
    keepRecent: 3,
    describeArgs: args => JSON.stringify(args),
  })
  // The input is never modified.
  assert.equal(JSON.stringify(messages), before)
  assert.ok(result.tokens <= budget)
  assert.equal(result.pruned, 2)
  const text = i => result.messages[i].content[0].text
  // c2 and c3 (oldest queries) are placeholders naming the tool and its arguments.
  assert.match(text(4), /已省略这次「query_dataset」调用的较早结果/)
  assert.match(text(4), /"dataset":"d1"/)
  assert.match(text(6), /query_dataset/)
  // Pinned context, kept submission and the three latest results stay whole.
  for (const i of [2, 8, 10, 12, 14]) assert.equal(text(i).length, 8000)
})

test('pruneToolResults falls back to pinned results only when nothing else is left', () => {
  const messages = conversation()
  const result = pruneToolResults(messages, 1, {
    pinnedTools: new Set(['get_unit_context']),
    keptTools: new Set(['submit_unit_conclusion']),
    keepRecent: 3,
  })
  assert.match(result.messages[2].content[0].text, /get_unit_context/)
  assert.equal(result.messages[8].content[0].text.length, 8000)
  assert.equal(result.pruned, 3)
})

test('pruneToolResults skips results too small to matter', () => {
  const messages = [call('a', 'query_dataset'), toolResult('a', 'query_dataset', 100), call('b', 'compute'), toolResult('b', 'compute', 100)]
  const result = pruneToolResults(messages, 1, { keepRecent: 0 })
  assert.equal(result.pruned, 0)
})
