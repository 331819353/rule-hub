import assert from 'node:assert/strict'
import { once } from 'node:events'
import { createServer } from 'node:http'
import test from 'node:test'
import { createAssistantMessageEventStream } from '@earendil-works/pi-ai'
import {
  CandidateValidationLimitError,
  ModelProviderRejectedError,
  WorkflowIncompleteError,
  clipActivity,
  extractAcceptedConclusion,
  runUnifiedAgent,
  summarizeArgs,
} from '../dist/agent-runner.js'
import { McpError } from '../dist/mcp-client.js'

async function listen(server) {
  server.listen(0, '127.0.0.1')
  await once(server, 'listening')
  return server.address().port
}

function close(server) {
  return new Promise((resolve, reject) => {
    server.close(err => (err ? reject(err) : resolve()))
    server.closeAllConnections()
  })
}

const testModel = {
  id: 'unit-test-model',
  name: 'unit-test-model',
  api: 'openai-completions',
  provider: 'openai',
  baseUrl: 'http://127.0.0.1:1/v1',
  reasoning: false,
  input: ['text'],
  cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0 },
  contextWindow: 65_536,
  maxTokens: 4096,
}

function makeAssistantMessage(content, stopReason = 'toolUse', extra = {}) {
  return {
    role: 'assistant',
    content,
    api: testModel.api,
    provider: testModel.provider,
    model: testModel.id,
    usage: { input: 100, output: 50, cacheRead: 0, cacheWrite: 0, totalTokens: 150, cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0 } },
    stopReason,
    timestamp: Date.now(),
    ...extra,
  }
}

function streamFromMessage(message, providerResponse) {
  return (_model, _context, options) => {
    if (providerResponse) options?.onResponse?.(providerResponse, _model)
    const stream = createAssistantMessageEventStream()
    queueMicrotask(() => {
      stream.push({ type: 'start', partial: message })
      stream.push({ type: 'done', reason: message.stopReason, message })
      stream.end(message)
    })
    return stream
  }
}

function startMockMcp(t, handlers) {
  const server = createServer(async (req, res) => {
    let raw = ''
    req.setEncoding('utf8')
    for await (const chunk of req) raw += chunk
    const rpc = JSON.parse(raw)
    if (rpc.method === 'initialize') {
      res.writeHead(200, { 'Content-Type': 'application/json' })
      res.end(JSON.stringify({ jsonrpc: '2.0', id: rpc.id, result: { protocolVersion: '2025-03-26' } }))
      return
    }
    if (rpc.method === 'notifications/initialized') {
      res.writeHead(202).end()
      return
    }
    if (rpc.method === 'tools/list') {
      res.writeHead(200, { 'Content-Type': 'application/json' })
      res.end(JSON.stringify({ jsonrpc: '2.0', id: rpc.id, result: { tools: handlers.tools } }))
      return
    }
    if (rpc.method === 'tools/call') {
      const outcome = handlers.onCall(rpc.params.name, rpc.params.arguments ?? {}, req, res)
      if (res.writableEnded) return
      res.writeHead(200, { 'Content-Type': 'application/json' })
      res.end(JSON.stringify({ jsonrpc: '2.0', id: rpc.id, result: outcome }))
      return
    }
    res.writeHead(404).end()
  })
  return listen(server).then(port => {
    t.after(() => close(server))
    return `http://127.0.0.1:${port}/mcp`
  })
}

test('extractAcceptedConclusion handles accepted, direct, and rejected payloads', () => {
  const canonical = { title: '结论', sections: [{ heading: '概览', layout: 'paragraphs', items: ['正常'] }] }

  assert.deepEqual(
    extractAcceptedConclusion({ content: [], structuredContent: { accepted: true, conclusion: canonical }, isError: false, text: '' }),
    { accepted: true, conclusion: canonical },
  )
  assert.deepEqual(
    extractAcceptedConclusion({ content: [{ type: 'text', text: JSON.stringify({ accepted: true, conclusion: canonical }) }], isError: false, text: JSON.stringify({ accepted: true, conclusion: canonical }) }),
    { accepted: true, conclusion: canonical },
  )
  assert.deepEqual(
    extractAcceptedConclusion({ content: [{ type: 'text', text: JSON.stringify(canonical) }], isError: false, text: JSON.stringify(canonical) }),
    { accepted: true, conclusion: canonical },
  )

  const rejected = extractAcceptedConclusion({
    content: [{ type: 'text', text: '{"accepted":false,"feedback":"行号越界","errors":["row 99 out of range"]}' }],
    structuredContent: { accepted: false, feedback: '行号越界', errors: ['row 99 out of range'] },
    isError: true,
    text: '{"accepted":false}',
  })
  assert.equal(rejected.accepted, false)
  assert.match(rejected.feedback, /行号越界/)
  assert.match(rejected.feedback, /row 99 out of range/)
})

test('clipActivity and summarizeArgs format readable bounded strings', () => {
  assert.equal(clipActivity('  a\n\nb  '), 'a b')
  assert.equal(clipActivity('达成率 <span style="color:#d93025">77.77%</span>，<strong>高危</strong>'), '达成率 77.77%，高危')
  assert.ok(Buffer.byteLength(clipActivity('中文测试'.repeat(50), 'head', 40)) <= 40)
  assert.equal(summarizeArgs({ dataset: 'orders', groupBy: ['region', 'channel'] }), 'dataset=orders；groupBy=[region、channel]')
  assert.equal(
    summarizeArgs({ title: '简报：<span class="badge critical">东区断货</span>与<strong>北区积压</strong>' }),
    'title=简报：东区断货与北区积压',
  )
})

test('runUnifiedAgent tells the model when it repeats an identical failing call', async t => {
  const seen = []
  const canonical = { title: 'ok', sections: [{ heading: 'h', layout: 'bullets', items: ['x'] }], evidence: [] }
  const mcpUrl = await startMockMcp(t, {
    tools: [
      { name: 'get_unit_context', description: 'ctx', inputSchema: { type: 'object', properties: {} } },
      { name: 'process_dataset', description: 'process', inputSchema: { type: 'object', properties: { dataset: { type: 'string' } } } },
      { name: 'submit_unit_conclusion', description: 'submit', inputSchema: { type: 'object', properties: { title: { type: 'string' } } } },
    ],
    onCall: name => {
      if (name === 'get_unit_context') return { content: [{ type: 'text', text: '{}' }], isError: false }
      if (name === 'process_dataset') return { content: [{ type: 'text', text: 'unknown field {YLTQ}' }], isError: true }
      return { content: [{ type: 'text', text: JSON.stringify({ accepted: true, conclusion: canonical }) }], structuredContent: { accepted: true, conclusion: canonical }, isError: false }
    },
  })
  let turn = 0
  const streamFn = (_m, ctx, opts) => {
    turn++
    const last = ctx.messages.at(-1)
    if (last?.role === 'toolResult') seen.push(last.content[0].text)
    const call = turn === 1
      ? { type: 'toolCall', id: 'c1', name: 'get_unit_context', arguments: {} }
      : turn <= 4
        ? { type: 'toolCall', id: 'c' + turn, name: 'process_dataset', arguments: { dataset: 'p1' } }
        : { type: 'toolCall', id: 'c' + turn, name: 'submit_unit_conclusion', arguments: { title: 'ok' } }
    return streamFromMessage(makeAssistantMessage([call]))(_m, ctx, opts)
  }
  await runUnifiedAgent({ skill: 'rule-configuration', mcpUrl, executionToken: 'tok', task: { title: 't', mode: 'preview' }, model: testModel, streamFn, signal: AbortSignal.timeout(10_000) })
  // Results of the 1st and 2nd identical failure are plain; the 3rd warns.
  assert.equal(seen[1].includes('不要原样重试'), false)
  assert.equal(seen[2].includes('不要原样重试'), false)
  assert.ok(seen[3].includes('第 3 次'))
})

test('runUnifiedAgent grants repair turns after a gate rejection', async t => {
  // The turn limit is 2, and the only submission is rejected on turn 2: the
  // rejection buys repair turns, so the corrected submission on turn 4 lands.
  let submitCount = 0
  const canonical = { title: '制冷快报', sections: [{ heading: '海外', layout: 'bullets', items: ['GEA收入同增-1%'] }], evidence: [] }
  const mcpUrl = await startMockMcp(t, {
    tools: [
      { name: 'get_unit_context', description: 'Read unit context', inputSchema: { type: 'object', properties: {} } },
      { name: 'submit_unit_conclusion', description: 'Submit conclusion', inputSchema: { type: 'object', properties: { title: { type: 'string' }, sections: { type: 'array' } }, required: ['title', 'sections'] } },
    ],
    onCall: name => {
      if (name === 'get_unit_context') return { content: [{ type: 'text', text: '{}' }], isError: false }
      submitCount++
      if (submitCount === 1) {
        return { content: [{ type: 'text', text: '结论表述与规则不符' }], structuredContent: { accepted: false, feedback: '结论表述与规则不符' }, isError: true }
      }
      return { content: [{ type: 'text', text: JSON.stringify({ accepted: true, conclusion: canonical }) }], structuredContent: { accepted: true, conclusion: canonical }, isError: false }
    },
  })
  let turn = 0
  const streamFn = (_m, _ctx, opts) => {
    turn++
    const call = turn === 1
      ? { type: 'toolCall', id: 'c1', name: 'get_unit_context', arguments: {} }
      : turn === 3
        ? { type: 'toolCall', id: 'c3', name: 'get_unit_context', arguments: {} }
        : { type: 'toolCall', id: 'c' + turn, name: 'submit_unit_conclusion', arguments: { title: canonical.title, sections: canonical.sections } }
    return streamFromMessage(makeAssistantMessage([call]))(_m, _ctx, opts)
  }
  const result = await runUnifiedAgent({
    skill: 'rule-configuration', mcpUrl, executionToken: 'tok', task: { title: '制冷', mode: 'preview' },
    model: testModel, maxTurns: 2, streamFn, signal: AbortSignal.timeout(10_000),
  })
  assert.deepEqual(result, canonical)
  assert.equal(submitCount, 2)
  assert.equal(turn, 4)
})

test('runUnifiedAgent repairs rejected submission and handles text-only steering', async t => {
  let submitCount = 0
  const canonical = { title: '销售毛利单元结论', sections: [{ heading: '核心发现', layout: 'bullets', items: ['华东区毛利合计 120 万元。'] }], evidence: [{ id: 'e1', dataset: 'ds1', row: 1 }] }
  const mcpUrl = await startMockMcp(t, {
    tools: [
      { name: 'get_unit_context', description: 'Read unit context', inputSchema: { type: 'object', properties: {} } },
      { name: 'query_dataset', description: 'Query dataset', inputSchema: { type: 'object', properties: { dataset: { type: 'string' } }, required: ['dataset'] } },
      { name: 'submit_unit_conclusion', description: 'Submit conclusion', inputSchema: { type: 'object', properties: { title: { type: 'string' }, sections: { type: 'array' } }, required: ['title', 'sections'] } },
    ],
    onCall: (name) => {
      if (name === 'get_unit_context') {
        return { content: [{ type: 'text', text: JSON.stringify({ title: '销售毛利', datasets: [{ id: 'ds1', rowCount: 3 }] }) }], isError: false }
      }
      if (name === 'query_dataset') {
        return { content: [{ type: 'text', text: JSON.stringify({ matchedRows: 3, rows: [{ region: '华东', sum_margin: 120, _row: 1 }] }) }], isError: false }
      }
      if (name === 'submit_unit_conclusion') {
        submitCount++
        if (submitCount === 1) {
          return {
            content: [{ type: 'text', text: JSON.stringify({ accepted: false, feedback: '数字 999 未在查询结果中出现' }) }],
            structuredContent: { accepted: false, feedback: '数字 999 未在查询结果中出现' },
            isError: true,
          }
        }
        return {
          content: [{ type: 'text', text: JSON.stringify({ accepted: true, conclusion: canonical }) }],
          structuredContent: { accepted: true, conclusion: canonical },
          isError: false,
        }
      }
      throw new Error('unexpected tool ' + name)
    },
  })

  const activities = []
  let turn = 0
  const streamFn = (_m, _ctx, opts) => {
    turn++
    if (turn === 1) {
      return streamFromMessage(makeAssistantMessage([{ type: 'toolCall', id: 'c1', name: 'get_unit_context', arguments: {} }]))(_m, _ctx, opts)
    }
    if (turn === 2) {
      // Text-only turn triggers steering
      return streamFromMessage(makeAssistantMessage([{ type: 'text', text: '我先想一下' }], 'stop'))(_m, _ctx, opts)
    }
    if (turn === 3) {
      return streamFromMessage(makeAssistantMessage([{ type: 'toolCall', id: 'c2', name: 'query_dataset', arguments: { dataset: 'ds1' } }]))(_m, _ctx, opts)
    }
    if (turn === 4) {
      return streamFromMessage(makeAssistantMessage([{ type: 'toolCall', id: 'c3', name: 'submit_unit_conclusion', arguments: { title: '草稿', sections: [] } }]))(_m, _ctx, opts)
    }
    return streamFromMessage(makeAssistantMessage([{ type: 'toolCall', id: 'c4', name: 'submit_unit_conclusion', arguments: { title: canonical.title, sections: canonical.sections } }]))(_m, _ctx, opts)
  }

  const result = await runUnifiedAgent({
    skill: 'rule-configuration',
    mcpUrl,
    executionToken: 'tok-1',
    task: { title: '销售毛利', mode: 'preview' },
    model: testModel,
    streamFn,
    signal: AbortSignal.timeout(10_000),
    onActivity: event => activities.push(event),
  })

  assert.deepEqual(result, canonical)
  assert.equal(submitCount, 2)
  assert.ok(activities.some(a => a.stage === 'planning'))
  assert.ok(activities.some(a => a.stage === 'validating'))
  assert.ok(activities.some(a => a.stage === 'repairing'))
  assert.ok(activities.some(a => a.stage === 'reviewing'))
})

// Streams a message whose tool calls arrive as incremental argument chunks, so
// conclusion deltas and resets run exactly as with a real provider stream.
function streamToolCallsIncrementally(message) {
  return () => {
    const stream = createAssistantMessageEventStream()
    queueMicrotask(() => {
      stream.push({ type: 'start', partial: message })
      message.content.forEach((call, contentIndex) => {
        stream.push({ type: 'toolcall_start', contentIndex, partial: message })
        const json = JSON.stringify(call.arguments)
        for (let i = 0; i < json.length; i += 8) {
          stream.push({ type: 'toolcall_delta', contentIndex, delta: json.slice(i, i + 8), partial: message })
        }
        stream.push({ type: 'toolcall_end', contentIndex, toolCall: call, partial: message })
      })
      stream.push({ type: 'done', reason: message.stopReason, message })
      stream.end(message)
    })
    return stream
  }
}

test('runUnifiedAgent keeps only the last of several submit calls in one turn without a reset or extra turn', async t => {
  const submitted = []
  const canonical = { title: '主题结论', sections: [{ heading: '核心判断', layout: 'bullets', items: ['完整版'] }] }
  const mcpUrl = await startMockMcp(t, {
    tools: [
      { name: 'get_topic_context', description: 'ctx', inputSchema: { type: 'object', properties: {} } },
      { name: 'submit_topic_conclusion', description: 'submit', inputSchema: { type: 'object', properties: { title: { type: 'string' }, sections: { type: 'array' } }, required: ['title', 'sections'] } },
    ],
    onCall: (name, args) => {
      if (name === 'get_topic_context') return { content: [{ type: 'text', text: '{}' }], isError: false }
      submitted.push(args)
      return { content: [{ type: 'text', text: '{}' }], structuredContent: { accepted: true, conclusion: canonical }, isError: false }
    },
  })

  let turn = 0
  const resets = []
  const deltas = []
  const streamFn = (_m, _ctx, opts) => {
    turn++
    if (turn === 1) {
      return streamFromMessage(makeAssistantMessage([{ type: 'toolCall', id: 'c1', name: 'get_topic_context', arguments: {} }]))(_m, _ctx, opts)
    }
    // The model abandons a partial draft and restarts the submission in the same message.
    return streamToolCallsIncrementally(makeAssistantMessage([
      { type: 'toolCall', id: 'draft', name: 'submit_topic_conclusion', arguments: { title: '草稿', sections: [{ heading: '核心判断', layout: 'bullets', items: ['半成品'] }] } },
      { type: 'toolCall', id: 'final', name: 'submit_topic_conclusion', arguments: canonical },
    ]))(_m, _ctx, opts)
  }

  const result = await runUnifiedAgent({
    skill: 'analysis-topic',
    mcpUrl,
    executionToken: 'tok',
    model: testModel,
    streamFn,
    signal: AbortSignal.timeout(10_000),
    onConclusionDelta: delta => deltas.push(delta),
    onConclusionReset: reason => resets.push(reason),
  })

  assert.deepEqual(result, canonical)
  assert.equal(turn, 2, 'no extra model turn is needed to resubmit')
  // The runner adds its own platformFinalSubmission flag to submit calls.
  assert.deepEqual(submitted.map(({ platformFinalSubmission, ...rest }) => rest), [canonical], 'only the last submit call reaches the platform')
  assert.deepEqual(resets, ['retry'], 'only the in-message restart resets; skipping the earlier draft does not')
  const finalTitle = deltas.slice(deltas.findLastIndex(d => d.type === 'title' && d.delta.startsWith('主'))).filter(d => d.type === 'title').map(d => d.delta).join('')
  assert.equal(finalTitle, canonical.title)
})

test('runUnifiedAgent still blocks a submit call mixed with query tools in one turn', async t => {
  const submitted = []
  const canonical = { title: '单元结论', sections: [{ heading: '发现', layout: 'bullets', items: ['ok'] }] }
  const mcpUrl = await startMockMcp(t, {
    tools: [
      { name: 'get_unit_context', description: 'ctx', inputSchema: { type: 'object', properties: {} } },
      { name: 'query_dataset', description: 'query', inputSchema: { type: 'object', properties: {} } },
      { name: 'submit_unit_conclusion', description: 'submit', inputSchema: { type: 'object', properties: { title: { type: 'string' }, sections: { type: 'array' } }, required: ['title', 'sections'] } },
    ],
    onCall: (name, args) => {
      if (name !== 'submit_unit_conclusion') return { content: [{ type: 'text', text: '{}' }], isError: false }
      submitted.push(args)
      return { content: [{ type: 'text', text: '{}' }], structuredContent: { accepted: true, conclusion: canonical }, isError: false }
    },
  })
  let turn = 0
  const streamFn = (_m, _ctx, opts) => {
    turn++
    const content = turn === 1
      ? [{ type: 'toolCall', id: 'q', name: 'query_dataset', arguments: {} }, { type: 'toolCall', id: 's1', name: 'submit_unit_conclusion', arguments: canonical }]
      : [{ type: 'toolCall', id: 's2', name: 'submit_unit_conclusion', arguments: canonical }]
    return streamFromMessage(makeAssistantMessage(content))(_m, _ctx, opts)
  }
  const result = await runUnifiedAgent({
    skill: 'rule-configuration', mcpUrl, executionToken: 'tok', model: testModel, streamFn, signal: AbortSignal.timeout(10_000),
  })
  assert.deepEqual(result, canonical)
  assert.equal(turn, 2, 'the mixed submit is blocked and resubmitted alone')
  assert.equal(submitted.length, 1)
})

test('runUnifiedAgent enforces validation limit, turn limit, provider rejection, and fatal MCP 401', async t => {
  const baseTools = [
    { name: 'get_topic_context', description: 'Context', inputSchema: { type: 'object', properties: {} } },
    { name: 'submit_topic_conclusion', description: 'Submit', inputSchema: { type: 'object', properties: { title: { type: 'string' } } } },
  ]

  // 1. Validation limit
  const mcpRejectUrl = await startMockMcp(t, {
    tools: baseTools,
    onCall: () => ({ content: [{ type: 'text', text: 'invalid' }], structuredContent: { accepted: false, feedback: 'invalid' }, isError: true }),
  })
  await assert.rejects(
    () => runUnifiedAgent({
      skill: 'analysis-topic',
      mcpUrl: mcpRejectUrl,
      executionToken: 'tok',
      model: testModel,
      maxSubmissions: 2,
      signal: AbortSignal.timeout(10_000),
      streamFn: streamFromMessage(makeAssistantMessage([{ type: 'toolCall', id: 's1', name: 'submit_topic_conclusion', arguments: { title: 'bad' } }])),
    }),
    CandidateValidationLimitError,
  )

  // 2. Turn limit
  await assert.rejects(
    () => runUnifiedAgent({
      skill: 'analysis-topic',
      mcpUrl: mcpRejectUrl,
      executionToken: 'tok',
      model: testModel,
      maxTurns: 2,
      signal: AbortSignal.timeout(10_000),
      streamFn: streamFromMessage(makeAssistantMessage([{ type: 'text', text: 'thinking' }], 'stop')),
    }),
    err => err instanceof WorkflowIncompleteError && err.reason === 'turn_limit',
  )

  // 3. Provider rejected (HTTP 400)
  await assert.rejects(
    () => runUnifiedAgent({
      skill: 'analysis-topic',
      mcpUrl: mcpRejectUrl,
      executionToken: 'tok',
      model: testModel,
      signal: AbortSignal.timeout(10_000),
      streamFn: streamFromMessage(
        makeAssistantMessage([], 'error', { errorMessage: 'bad request' }),
        { status: 400, headers: {} },
      ),
    }),
    ModelProviderRejectedError,
  )

  // 4. Fatal MCP 401 during tool call
  const mcpAuthFailUrl = await startMockMcp(t, {
    tools: baseTools,
    onCall: (_name, _args, _req, res) => {
      res.writeHead(401, { 'Content-Type': 'application/json' })
      res.end(JSON.stringify({ error: 'expired' }))
    },
  })
  await assert.rejects(
    () => runUnifiedAgent({
      skill: 'analysis-topic',
      mcpUrl: mcpAuthFailUrl,
      executionToken: 'tok',
      model: testModel,
      signal: AbortSignal.timeout(10_000),
      streamFn: streamFromMessage(makeAssistantMessage([{ type: 'toolCall', id: 'g1', name: 'get_topic_context', arguments: {} }])),
    }),
    err => err instanceof McpError && err.status === 401,
  )
})

test('runUnifiedAgent prunes older tool results once the conversation exceeds the context budget', async t => {
  const big = 'r'.repeat(40_000)
  const mcpUrl = await startMockMcp(t, {
    tools: [
      { name: 'get_unit_context', description: 'Context', inputSchema: { type: 'object', properties: {} } },
      { name: 'query_dataset', description: 'Query', inputSchema: { type: 'object', properties: { dataset: { type: 'string' } } } },
      { name: 'submit_unit_conclusion', description: 'Submit', inputSchema: { type: 'object', properties: { title: { type: 'string' } } } },
    ],
    onCall: name => name === 'submit_unit_conclusion'
      ? { content: [], structuredContent: { accepted: true, conclusion: { title: '结论', sections: [{ heading: '概览', layout: 'paragraphs', items: ['完成'] }] } }, isError: false }
      : { content: [{ type: 'text', text: big }], isError: false },
  })
  const sent = []
  const script = [
    [{ type: 'toolCall', id: 'c0', name: 'get_unit_context', arguments: {} }],
    ...Array.from({ length: 6 }, (_, i) => [{ type: 'toolCall', id: 'q' + i, name: 'query_dataset', arguments: { dataset: 'd' + i } }]),
    [{ type: 'toolCall', id: 's1', name: 'submit_unit_conclusion', arguments: { title: '结论' } }],
  ]
  let turn = 0
  const activity = []
  const result = await runUnifiedAgent({
    skill: 'rule-configuration',
    mcpUrl,
    executionToken: 'tok',
    model: { ...testModel, contextWindow: 65_536, maxTokens: 4096 },
    signal: AbortSignal.timeout(10_000),
    onActivity: a => activity.push(a.message),
    streamFn: (model, context, options) => {
      sent.push(context.messages)
      return streamFromMessage(makeAssistantMessage(script[Math.min(turn++, script.length - 1)]))(model, context, options)
    },
  })
  assert.equal(result.title, '结论')
  const last = sent.at(-1)
  const texts = last.filter(m => m.role === 'toolResult').map(m => m.content[0].text)
  assert.ok(texts.some(text => text.includes('已省略这次「query_dataset」')), 'older queries become placeholders')
  // The context read is pinned and the latest results stay whole.
  assert.equal(texts[0].length, big.length)
  assert.equal(texts.at(-1).length, big.length)
  assert.ok(activity.some(message => message.includes('已省略')))
})

test('runUnifiedAgent re-sends a turn with older results pruned after a context overflow, and reports context_overflow when it cannot shrink', async t => {
  const tools = [
    { name: 'get_topic_context', description: 'Context', inputSchema: { type: 'object', properties: {} } },
    { name: 'get_unit_conclusions', description: 'Units', inputSchema: { type: 'object', properties: {} } },
    { name: 'submit_topic_conclusion', description: 'Submit', inputSchema: { type: 'object', properties: { title: { type: 'string' } } } },
  ]
  const mcpUrl = await startMockMcp(t, {
    tools,
    onCall: name => name === 'submit_topic_conclusion'
      ? { content: [], structuredContent: { accepted: true, conclusion: { title: '主题', sections: [{ heading: '综合', layout: 'paragraphs', items: ['完成'] }] } }, isError: false }
      : { content: [{ type: 'text', text: 'u'.repeat(6000) }], isError: false },
  })
  const overflow = makeAssistantMessage([], 'error', { errorMessage: "This model's maximum context length is 65536 tokens. However, you requested about 90000 tokens" })
  const script = [
    [{ type: 'toolCall', id: 'g1', name: 'get_topic_context', arguments: {} }],
    [{ type: 'toolCall', id: 'g2', name: 'get_unit_conclusions', arguments: {} }],
    [{ type: 'toolCall', id: 'g3', name: 'get_unit_conclusions', arguments: {} }],
    [{ type: 'toolCall', id: 'g4', name: 'get_unit_conclusions', arguments: {} }],
    [{ type: 'toolCall', id: 'g5', name: 'get_unit_conclusions', arguments: {} }],
    'overflow',
    [{ type: 'toolCall', id: 's1', name: 'submit_topic_conclusion', arguments: { title: '主题' } }],
  ]
  let turn = 0
  const sent = []
  const result = await runUnifiedAgent({
    skill: 'analysis-topic',
    mcpUrl,
    executionToken: 'tok',
    model: testModel,
    signal: AbortSignal.timeout(10_000),
    streamFn: (model, context, options) => {
      sent.push(context.messages)
      const step = script[Math.min(turn++, script.length - 1)]
      return streamFromMessage(step === 'overflow' ? overflow : makeAssistantMessage(step), step === 'overflow' ? { status: 400, headers: {} } : undefined)(model, context, options)
    },
  })
  assert.equal(result.title, '主题')
  // The retry after the overflow carried placeholders instead of the oldest results.
  const retried = sent[6].filter(m => m.role === 'toolResult').map(m => m.content[0].text)
  assert.ok(retried.some(text => text.includes('已省略')))

  // A conversation with nothing left to prune ends as context_overflow, not as
  // a provider rejection, so the platform retries it with feedback.
  await assert.rejects(
    () => runUnifiedAgent({
      skill: 'analysis-topic',
      mcpUrl,
      executionToken: 'tok',
      model: testModel,
      signal: AbortSignal.timeout(10_000),
      streamFn: streamFromMessage(overflow, { status: 400, headers: {} }),
    }),
    err => err instanceof WorkflowIncompleteError && err.reason === 'context_overflow',
  )
})

test('runUnifiedAgent marks only the last possible submission as final, overriding the model', async t => {
  const tools = [
    { name: 'get_topic_context', description: 'Context', inputSchema: { type: 'object', properties: {} } },
    { name: 'submit_topic_conclusion', description: 'Submit', inputSchema: { type: 'object', properties: { title: { type: 'string' } } } },
  ]
  const flags = []
  const mcpUrl = await startMockMcp(t, {
    tools,
    onCall: (_name, args) => {
      flags.push(args.platformFinalSubmission)
      // The platform delivers the final submission instead of rejecting it.
      if (args.platformFinalSubmission) {
        return { content: [{ type: 'text', text: '{}' }], structuredContent: { accepted: true, conclusion: { title: 'ok' } } }
      }
      return { content: [{ type: 'text', text: 'invalid' }], structuredContent: { accepted: false, feedback: 'invalid' }, isError: true }
    },
  })
  // The model tries to set the flag itself; the runner overrides it.
  const result = await runUnifiedAgent({
    skill: 'analysis-topic', mcpUrl, executionToken: 'tok', model: testModel, maxSubmissions: 3,
    signal: AbortSignal.timeout(10_000),
    streamFn: streamFromMessage(makeAssistantMessage([{ type: 'toolCall', id: 's1', name: 'submit_topic_conclusion', arguments: { title: 'x', platformFinalSubmission: true } }])),
  })
  assert.deepEqual(result, { title: 'ok' })
  assert.deepEqual(flags, [false, false, true])
})

test('runUnifiedAgent tells a run that has not submitted to submit before its turn limit', async t => {
  const tools = [
    { name: 'get_topic_context', description: 'Context', inputSchema: { type: 'object', properties: {} } },
    { name: 'query_dataset', description: 'Query', inputSchema: { type: 'object', properties: {} } },
    { name: 'submit_topic_conclusion', description: 'Submit', inputSchema: { type: 'object', properties: { title: { type: 'string' } } } },
  ]
  const mcpUrl = await startMockMcp(t, {
    tools,
    onCall: name => name === 'submit_topic_conclusion'
      ? { content: [{ type: 'text', text: '{}' }], structuredContent: { accepted: true, conclusion: { title: 'ok' } } }
      : { content: [{ type: 'text', text: '{"rows":[]}' }] },
  })
  // The model keeps querying until it is told to submit, then submits.
  let told = false
  const streamFn = (model, context, options) => {
    told ||= context.messages.some(m => m.role === 'user' && JSON.stringify(m.content).includes('只剩 4 轮且尚未提交'))
    const call = told
      ? { type: 'toolCall', id: `s${context.messages.length}`, name: 'submit_topic_conclusion', arguments: { title: 'x' } }
      : { type: 'toolCall', id: `q${context.messages.length}`, name: 'query_dataset', arguments: {} }
    return streamFromMessage(makeAssistantMessage([call]))(model, context, options)
  }
  const result = await runUnifiedAgent({
    skill: 'analysis-topic', mcpUrl, executionToken: 'tok', model: testModel, maxTurns: 8,
    signal: AbortSignal.timeout(10_000), streamFn,
  })
  assert.equal(told, true)
  assert.deepEqual(result, { title: 'ok' })
})
