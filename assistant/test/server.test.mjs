import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { once } from 'node:events'
import { createServer } from 'node:http'
import { createInterface } from 'node:readline'
import test from 'node:test'
import { setTimeout as delay } from 'node:timers/promises'
import { fileURLToPath } from 'node:url'
import { publicConclusion, publicRunError, remainingAnswer, requestBudgetMs } from '../dist/index.js'

const host = '127.0.0.1'
const piToken = 'unified-pi-test-token'
const entrypoint = fileURLToPath(new URL('../dist/index.js', import.meta.url))

async function listen(server) {
  server.listen(0, host)
  await once(server, 'listening')
  return server.address().port
}

function close(server) {
  return new Promise((resolve, reject) => {
    server.close(err => (err ? reject(err) : resolve()))
    server.closeAllConnections()
  })
}

function completionChunk(turn, delta, finishReason = null) {
  return `data: ${JSON.stringify({
    id: `chatcmpl-${turn}`,
    object: 'chat.completion.chunk',
    created: 1,
    model: 'mock-pi-model',
    choices: [{ index: 0, delta, finish_reason: finishReason }],
  })}\n\n`
}

function writeCompletion(response, turn, completion) {
  const delta = typeof completion === 'string'
    ? { content: completion }
    : { tool_calls: [{ index: 0, id: `call_${turn}`, type: 'function', function: { name: completion.name, arguments: JSON.stringify(completion.args) } }] }
  if (!response.headersSent) response.writeHead(200, { 'Content-Type': 'text/event-stream' })
  response.end(
    completionChunk(turn, { role: 'assistant', ...delta }) +
    completionChunk(turn, {}, typeof completion === 'string' ? 'stop' : 'tool_calls') +
    'data: [DONE]\n\n',
  )
}

async function startPiProcess(t, { reply, extraEnv = {} } = {}) {
  const modelRequests = []
  let providerPort = 0

  if (reply) {
    const provider = createServer(async (req, res) => {
      assert.equal(req.url, '/v1/chat/completions')
      let raw = ''
      req.setEncoding('utf8')
      for await (const chunk of req) raw += chunk
      const payload = JSON.parse(raw)
      modelRequests.push(payload)
      const outcome = reply(payload, modelRequests.length, res)
      if (outcome !== undefined) writeCompletion(res, modelRequests.length, outcome)
    })
    providerPort = await listen(provider)
    t.after(() => close(provider))
  }

  const probe = createServer()
  const piPort = await listen(probe)
  await close(probe)

  const env = {
    ...process.env,
    RULEHUB_PI_HOST: host,
    RULEHUB_PI_PORT: String(piPort),
    RULEHUB_PI_TOKEN: piToken,
    ...(reply
      ? {
          RULEHUB_PI_MODEL: 'mock-pi-model',
          RULEHUB_PI_MODEL_URL: `http://${host}:${providerPort}/v1`,
          RULEHUB_PI_MODEL_API_KEY: 'mock-api-key',
        }
      : {
          RULEHUB_PI_ALLOW_NO_MODEL: '1',
          RULEHUB_PI_MODEL: '',
          RULEHUB_PI_MODEL_URL: '',
        }),
    ...extraEnv,
  }

  const child = spawn(process.execPath, [entrypoint], { env, stdio: ['ignore', 'pipe', 'pipe'] })
  const exited = once(child, 'exit')
  let stderr = ''
  const logs = []
  child.stderr.setEncoding('utf8').on('data', chunk => { stderr += chunk })
  createInterface({ input: child.stdout }).on('line', line => {
    if (line.startsWith('{"event":"pi_agent_run",')) {
      logs.push(JSON.parse(line))
    }
  })

  t.after(async () => {
    child.kill()
    await exited
  })

  const origin = `http://${host}:${piPort}`
  let healthy = false
  for (let i = 0; i < 80; i++) {
    if (child.exitCode !== null) break
    const res = await fetch(`${origin}/healthz`, { signal: AbortSignal.timeout(200) }).catch(() => undefined)
    if (res?.ok) {
      healthy = true
      break
    }
    await delay(25)
  }
  assert.ok(healthy, `Pi server did not become healthy. stderr=${stderr}`)
  return { origin, modelRequests, logs }
}

async function startMockMcpServer(t, { expectedToken, tools, onToolCall }) {
  const methods = []
  const server = createServer(async (req, res) => {
    assert.equal(req.headers.authorization, `Bearer ${expectedToken}`)
    let raw = ''
    req.setEncoding('utf8')
    for await (const chunk of req) raw += chunk
    const rpc = JSON.parse(raw)
    methods.push(rpc.method)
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
      res.end(JSON.stringify({ jsonrpc: '2.0', id: rpc.id, result: { tools } }))
      return
    }
    if (rpc.method === 'tools/call') {
      const result = onToolCall(rpc.params.name, rpc.params.arguments ?? {})
      res.writeHead(200, { 'Content-Type': 'application/json' })
      res.end(JSON.stringify({ jsonrpc: '2.0', id: rpc.id, result }))
      return
    }
    res.writeHead(404).end()
  })
  const port = await listen(server)
  t.after(() => close(server))
  return { url: `http://${host}:${port}/mcp`, methods }
}

test('HTTP server validates healthz, 404 legacy paths, auth, content-type, and input payload', async t => {
  const { origin } = await startPiProcess(t, { reply: () => 'unused' })

  const health = await fetch(`${origin}/healthz`)
  assert.equal(health.status, 200)
  assert.deepEqual(await health.json(), { status: 'ok' })

  const legacy = await fetch(`${origin}/internal/v1/rules/optimize`, { method: 'POST' })
  assert.equal(legacy.status, 404)

  const unauth = await fetch(`${origin}/internal/v1/agent/run`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: '{}',
  })
  assert.equal(unauth.status, 401)

  const wrongType = await fetch(`${origin}/internal/v1/agent/run`, {
    method: 'POST',
    headers: { Authorization: `Bearer ${piToken}`, 'Content-Type': 'text/plain' },
    body: '{}',
  })
  assert.equal(wrongType.status, 415)

  const badSkill = await fetch(`${origin}/internal/v1/agent/run`, {
    method: 'POST',
    headers: { Authorization: `Bearer ${piToken}`, 'Content-Type': 'application/json; charset=utf-8' },
    body: JSON.stringify({ skill: 'page-help', mcpUrl: 'http://127.0.0.1:8080/mcp', executionToken: 'tok' }),
  })
  assert.equal(badSkill.status, 400)
  assert.deepEqual(await badSkill.json(), { error: 'invalid_input' })
})

test('POST /internal/v1/agent/run executes rule-configuration skill over MCP and returns canonical conclusion JSON', async t => {
  const canonicalConclusion = {
    method: 'pi_agent',
    title: '月度工单积压分析',
    sections: [{ heading: '总体情况', layout: 'paragraphs', items: ['华北区共 42 单，占比 60%。'] }],
    evidence: [{ id: 'e1', dataset: 'tickets', row: 2 }],
  }

  const mcp = await startMockMcpServer(t, {
    expectedToken: 'scoped-unit-token',
    tools: [
      { name: 'get_unit_context', description: '读取单元上下文', inputSchema: { type: 'object', properties: {} } },
      { name: 'query_dataset', description: '聚合查询数据集', inputSchema: { type: 'object', properties: { dataset: { type: 'string' }, groupBy: { type: 'array', items: { type: 'string' } } }, required: ['dataset'] } },
      { name: 'submit_unit_conclusion', description: '提交单元结论', inputSchema: { type: 'object', properties: { title: { type: 'string' }, sections: { type: 'array' }, references: { type: 'array' } }, required: ['title', 'sections'] } },
    ],
    onToolCall: (name, args) => {
      if (name === 'get_unit_context') {
        return { content: [{ type: 'text', text: JSON.stringify({ title: '月度工单积压', datasets: [{ id: 'tickets', name: '工单明细', rowCount: 70 }] }) }], isError: false }
      }
      if (name === 'query_dataset') {
        assert.equal(args.dataset, 'tickets')
        return { content: [{ type: 'text', text: JSON.stringify({ matchedRows: 70, rows: [{ region: '华北', count: 42, _row: 2 }] }) }], isError: false }
      }
      if (name === 'submit_unit_conclusion') {
        return {
          content: [{ type: 'text', text: JSON.stringify({ accepted: true, conclusion: canonicalConclusion }) }],
          structuredContent: { accepted: true, conclusion: canonicalConclusion },
          isError: false,
        }
      }
      throw new Error('Unexpected tool ' + name)
    },
  })

  const { origin, modelRequests, logs } = await startPiProcess(t, {
    reply: (_payload, turn) => {
      if (turn === 1) return { name: 'get_unit_context', args: {} }
      if (turn === 2) return { name: 'query_dataset', args: { dataset: 'tickets', groupBy: ['region'] } }
      return {
        name: 'submit_unit_conclusion',
        args: { title: canonicalConclusion.title, sections: canonicalConclusion.sections, references: [{ dataset: 'tickets', row: 2 }] },
      }
    },
  })

  const res = await fetch(`${origin}/internal/v1/agent/run`, {
    method: 'POST',
    headers: {
      Authorization: `Bearer ${piToken}`,
      'Content-Type': 'application/json',
      Accept: 'application/json',
      'X-Request-Id': 'req-1234567890abcdef',
    },
    body: JSON.stringify({
      skill: 'rule-configuration',
      mcpUrl: mcp.url,
      executionToken: 'scoped-unit-token',
      task: { title: '月度工单积压', mode: 'preview', notes: ['核对华北区域'] },
    }),
  })

  assert.equal(res.status, 200)
  assert.deepEqual(await res.json(), canonicalConclusion)
  assert.deepEqual(mcp.methods.slice(0, 3), ['initialize', 'notifications/initialized', 'tools/list'])
  assert.equal(modelRequests.length, 3)

  // Verify SKILL.md content was loaded into the system prompt and MCP tools were declared
  const systemMsg = modelRequests[0].messages.find(m => m.role === 'system')
  assert.ok(systemMsg.content.includes('规则配置分析技能'))
  assert.ok(systemMsg.content.includes('expectedSections'))
  assert.ok(systemMsg.content.includes('简体中文'))
  assert.deepEqual(modelRequests[0].tools.map(tool => tool.function.name).sort(), [
    'get_unit_context',
    'query_dataset',
    'submit_unit_conclusion',
  ])

  await delay(50)
  assert.equal(logs.length, 1)
  assert.equal(logs[0].skill, 'rule-configuration')
  assert.equal(logs[0].status, 'completed')
  assert.equal(logs[0].requestId, 'req-1234567890abcdef')
})

test('POST /internal/v1/agent/run streams NDJSON activity frames for analysis-topic with validation repair', async t => {
  const canonicalTopic = {
    method: 'pi_agent',
    title: '经营月报综合结论',
    sections: [
      { heading: '跨单元核心判断', layout: 'bullets', items: ['收入单元增长 12%，库存单元暂缺数据。'] },
    ],
    evidence: [{ id: 'u1', unit: '收入分析' }],
  }

  let submitAttempts = 0
  const mcp = await startMockMcpServer(t, {
    expectedToken: 'scoped-topic-token',
    tools: [
      { name: 'get_topic_context', description: '读取主题上下文', inputSchema: { type: 'object', properties: {} } },
      { name: 'get_unit_conclusions', description: '获取单元结论', inputSchema: { type: 'object', properties: {} } },
      { name: 'submit_topic_conclusion', description: '提交主题结论', inputSchema: { type: 'object', properties: { title: { type: 'string' }, sections: { type: 'array' }, references: { type: 'array', items: { type: 'string' } } }, required: ['title', 'sections', 'references'] } },
    ],
    onToolCall: (name) => {
      if (name === 'get_topic_context') {
        return { content: [{ type: 'text', text: JSON.stringify({ title: '经营月报', topicDesign: '# 跨单元核心判断' }) }], isError: false }
      }
      if (name === 'get_unit_conclusions') {
        return { content: [{ type: 'text', text: JSON.stringify([{ id: 'u1', unit: '收入分析', status: 'complete' }, { id: 'u2', unit: '库存分析', status: 'missing' }]) }], isError: false }
      }
      if (name === 'submit_topic_conclusion') {
        submitAttempts++
        if (submitAttempts === 1) {
          return {
            content: [{ type: 'text', text: JSON.stringify({ accepted: false, feedback: '请引用有效单元 ID u1' }) }],
            structuredContent: { accepted: false, feedback: '请引用有效单元 ID u1' },
            isError: true,
          }
        }
        return {
          content: [{ type: 'text', text: JSON.stringify({ accepted: true, conclusion: canonicalTopic }) }],
          structuredContent: { accepted: true, conclusion: canonicalTopic },
          isError: false,
        }
      }
      throw new Error('Unexpected tool ' + name)
    },
  })

  const { origin, modelRequests } = await startPiProcess(t, {
    reply: (_payload, turn) => {
      if (turn === 1) return { name: 'get_topic_context', args: {} }
      if (turn === 2) return { name: 'get_unit_conclusions', args: {} }
      if (turn === 3) return { name: 'submit_topic_conclusion', args: { title: '草稿', sections: canonicalTopic.sections, references: ['bad-id'] } }
      return { name: 'submit_topic_conclusion', args: { title: canonicalTopic.title, sections: canonicalTopic.sections, references: ['u1'] } }
    },
  })

  const res = await fetch(`${origin}/internal/v1/agent/run`, {
    method: 'POST',
    headers: {
      Authorization: `Bearer ${piToken}`,
      'Content-Type': 'application/json',
      Accept: 'application/x-ndjson',
    },
    body: JSON.stringify({
      skill: 'analysis-topic',
      mcpUrl: mcp.url,
      executionToken: 'scoped-topic-token',
      task: { title: '经营月报', mode: 'service' },
    }),
  })

  assert.equal(res.status, 200)
  assert.match(res.headers.get('content-type') ?? '', /application\/x-ndjson/)
  const lines = (await res.text()).trim().split('\n').map(line => JSON.parse(line))
  const dataFrames = lines.filter(frame => frame.type === 'data')
  const completeFrame = lines.at(-1)

  assert.ok(dataFrames.length >= 4)
  const validStages = new Set(['planning', 'executing', 'validating', 'repairing', 'reviewing', 'retrying'])
  for (const frame of dataFrames) {
    assert.ok(validStages.has(frame.data.stage), `unexpected stage ${frame.data.stage}`)
    assert.ok(typeof frame.data.message === 'string' && frame.data.message.length > 0)
  }
  assert.ok(dataFrames.some(frame => frame.data.stage === 'repairing'))
  assert.equal(completeFrame.type, 'complete')
  assert.deepEqual(completeFrame.data, canonicalTopic)

  const systemMsg = modelRequests[0].messages.find(m => m.role === 'system')
  assert.ok(systemMsg.content.includes('分析主题综合技能'))
  assert.ok(systemMsg.content.includes('defaultDesign=false'))
  assert.ok(systemMsg.content.includes('简体中文'))
  assert.ok(systemMsg.content.includes('行内 HTML'))
  assert.equal(modelRequests[0].temperature, 0)
})

test('returns 503 when model is not configured and NDJSON 504 error frame on timeout', async t => {
  const noModel = await startPiProcess(t, { reply: undefined })
  const res503 = await fetch(`${noModel.origin}/internal/v1/agent/run`, {
    method: 'POST',
    headers: { Authorization: `Bearer ${piToken}`, 'Content-Type': 'application/json' },
    body: JSON.stringify({
      skill: 'rule-configuration',
      mcpUrl: 'http://127.0.0.1:8080/internal/v1/mcp/rule-config',
      executionToken: 'tok',
    }),
  })
  assert.equal(res503.status, 503)
  assert.deepEqual(await res503.json(), { error: 'model_not_configured' })

  const mcp = await startMockMcpServer(t, {
    expectedToken: 'tok-timeout',
    tools: [
      { name: 'get_unit_context', description: 'ctx', inputSchema: { type: 'object', properties: {} } },
      { name: 'submit_unit_conclusion', description: 'submit', inputSchema: { type: 'object', properties: {} } },
    ],
    onToolCall: () => ({ content: [{ type: 'text', text: '{}' }], isError: false }),
  })

  const slowPi = await startPiProcess(t, {
    extraEnv: { RULEHUB_PI_RUN_TIMEOUT_MS: '1000' },
    reply: (_payload, _turn, res) => {
      // Never respond so the run deadline aborts the request
      res.writeHead(200, { 'Content-Type': 'text/event-stream' })
      return undefined
    },
  })

  const resTimeout = await fetch(`${slowPi.origin}/internal/v1/agent/run`, {
    method: 'POST',
    headers: {
      Authorization: `Bearer ${piToken}`,
      'Content-Type': 'application/json',
      Accept: 'application/x-ndjson',
    },
    body: JSON.stringify({
      skill: 'rule-configuration',
      mcpUrl: mcp.url,
      executionToken: 'tok-timeout',
    }),
  })
  assert.equal(resTimeout.status, 200)
  const frames = (await resTimeout.text()).trim().split('\n').map(line => JSON.parse(line))
  const last = frames.at(-1)
  assert.equal(last.type, 'error')
  assert.equal(last.status, 504)
  assert.equal(last.error, 'model_run_failed')
  assert.equal(last.reason, 'timeout')
})

test('POST /internal/v1/agent/run streams the public SSE conclusion contract with deltas, reset, conclusion and done', async t => {
  const canonicalTopic = {
    method: 'unit-conclusions',
    title: '经营月报综合结论',
    sections: [
      { heading: '核心判断', layout: 'paragraphs', items: ['收入增长 12%。'] },
    ],
  }

  let submitAttempts = 0
  const mcp = await startMockMcpServer(t, {
    expectedToken: 'scoped-delta-token',
    tools: [
      { name: 'get_topic_context', description: 'ctx', inputSchema: { type: 'object', properties: {} } },
      { name: 'get_unit_conclusions', description: 'units', inputSchema: { type: 'object', properties: {} } },
      { name: 'submit_topic_conclusion', description: 'submit', inputSchema: { type: 'object', properties: { title: { type: 'string' }, sections: { type: 'array' }, references: { type: 'array' } }, required: ['title', 'sections'] } },
    ],
    onToolCall: name => {
      if (name === 'get_topic_context') {
        return { content: [{ type: 'text', text: JSON.stringify({ title: '经营月报' }) }], isError: false }
      }
      if (name === 'get_unit_conclusions') {
        return { content: [{ type: 'text', text: JSON.stringify([{ id: 'u1', unit: '收入', status: 'complete' }]) }], isError: false }
      }
      if (name === 'submit_topic_conclusion') {
        submitAttempts++
        if (submitAttempts === 1) {
          return {
            content: [{ type: 'text', text: JSON.stringify({ accepted: false, feedback: '请补充有效引用' }) }],
            structuredContent: { accepted: false, feedback: '请补充有效引用' },
            isError: true,
          }
        }
        return {
          content: [{ type: 'text', text: JSON.stringify({ accepted: true, conclusion: canonicalTopic }) }],
          structuredContent: { accepted: true, conclusion: canonicalTopic },
          isError: false,
        }
      }
      throw new Error('Unexpected tool ' + name)
    },
  })

  const { origin } = await startPiProcess(t, {
    reply: (_payload, turn, res) => {
      if (turn === 1) return { name: 'get_topic_context', args: {} }
      if (turn === 2) return { name: 'get_unit_conclusions', args: {} }
      const argsJson = JSON.stringify(
        turn === 3
          ? { title: '草稿标题', sections: [{ heading: '草稿', layout: 'paragraphs', items: ['待修正'] }], references: ['bad'] }
          : { title: canonicalTopic.title, sections: canonicalTopic.sections, references: ['u1'] },
      )
      res.writeHead(200, { 'Content-Type': 'text/event-stream' })
      // Emit tool call arguments in small incremental chunks to verify real token streaming
      let first = true
      for (let i = 0; i < argsJson.length; i += 6) {
        const piece = argsJson.slice(i, i + 6)
        const fn = first ? { name: 'submit_topic_conclusion', arguments: piece } : { arguments: piece }
        const tc = first
          ? { index: 0, id: `call_${turn}`, type: 'function', function: fn }
          : { index: 0, function: fn }
        res.write(completionChunk(turn, first ? { role: 'assistant', tool_calls: [tc] } : { tool_calls: [tc] }))
        first = false
      }
      res.write(completionChunk(turn, {}, 'tool_calls'))
      res.end('data: [DONE]\n\n')
      return undefined
    },
  })

  const res = await fetch(`${origin}/internal/v1/agent/run`, {
    method: 'POST',
    headers: {
      Authorization: `Bearer ${piToken}`,
      'Content-Type': 'application/json',
      Accept: 'text/event-stream',
    },
    body: JSON.stringify({
      skill: 'analysis-topic',
      mcpUrl: mcp.url,
      executionToken: 'scoped-delta-token',
      task: { title: '经营月报', mode: 'service' },
    }),
  })

  assert.equal(res.status, 200)
  assert.match(res.headers.get('content-type'), /^text\/event-stream/)
  const raw = await res.text()
  assert.ok(raw.endsWith('\n\n'), 'every SSE event block ends with a blank line')
  const events = raw.trim().split('\n\n').map(block => {
    const lines = block.split('\n')
    assert.equal(lines.some(line => line.startsWith('event:')), false, 'events carry their name in data.event only')
    assert.equal(lines.length, 1, 'each event is a single data line')
    return JSON.parse(lines[0].slice('data: '.length))
  })
  // Pi → Go stream: only message events plus a final message_end for Go's records.
  assert.deepEqual([...new Set(events.map(e => e.event))], ['message', 'message_end'])
  const expectedAnswer = `<h3>${canonicalTopic.title}</h3><section><h4>核心判断</h4><p>收入增长 12%。</p></section>`
  const fragments = events.filter(e => e.event === 'message').map(e => e.answer)
  assert.ok(fragments.length > 3, 'expected multiple incremental message events')
  // The rejected first submission streamed a draft; live fragments then pause
  // and the final message carries the new answer, since text cannot be retracted.
  assert.ok(fragments[0].startsWith('<h3>草稿'), 'first submission streams live')
  assert.equal(fragments.at(-1), expectedAnswer)
  assert.deepEqual(events.at(-1), {
    event: 'message_end',
    answer: expectedAnswer,
    conclusion: { title: canonicalTopic.title, sections: [{ heading: '核心判断', layout: 'paragraphs', items: ['收入增长 12%。'] }] },
  })
})

test('remainingAnswer sends only the unsent tail of a continued answer', () => {
  assert.equal(remainingAnswer('<h3>标题</h3><section><h4>A', '<h3>标题</h3><section><h4>A</h4></section>'), '</h4></section>')
  assert.equal(remainingAnswer('<h3>草稿', '<h3>正式</h3>'), '<h3>正式</h3>')
  assert.equal(remainingAnswer('', '<h3>正式</h3>'), '<h3>正式</h3>')
})

test('publicConclusion and publicRunError keep the published SSE payload shapes', () => {
  assert.deepEqual(publicConclusion({
    method: 'x', evidence: [1], title: 'T',
    sections: [{ heading: 'A', items: ['a'] }, { heading: 'B', layout: 'table', columns: ['c'], rows: [['1']], items: ['drop'] }, { heading: 'C', layout: 'bullets' }],
  }), {
    title: 'T',
    sections: [
      { heading: 'A', layout: 'paragraphs', items: ['a'] },
      { heading: 'B', layout: 'table', columns: ['c'], rows: [['1']] },
      { heading: 'C', layout: 'bullets', items: [] },
    ],
  })
  assert.deepEqual(publicRunError(504, 'model_run_failed'), { code: 'PI_TIMEOUT', message: '分析结果暂未生成' })
  assert.deepEqual(publicRunError(502, 'model_output_invalid'), { code: 'INVALID_PI_OUTPUT', message: '分析结果暂未生成' })
  assert.deepEqual(publicRunError(502, 'model_run_failed'), { code: 'PI_RUN_FAILED', message: '分析结果暂未生成' })
})

test('requestBudgetMs reads the per-attempt budget the platform sends', () => {
  assert.equal(requestBudgetMs('295000'), 295000)
  assert.equal(requestBudgetMs(' 175000 '), 175000)
  assert.equal(requestBudgetMs(undefined), undefined)
  assert.equal(requestBudgetMs(['1000', '2000']), undefined)
  assert.equal(requestBudgetMs('500'), undefined)
  assert.equal(requestBudgetMs('abc'), undefined)
  assert.equal(requestBudgetMs('-5000'), undefined)
  assert.equal(requestBudgetMs('99999999'), 900000)
})
