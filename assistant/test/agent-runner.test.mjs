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
