import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { createHash } from 'node:crypto'
import { once } from 'node:events'
import { createServer } from 'node:http'
import { createInterface } from 'node:readline'
import { Readable } from 'node:stream'
import test from 'node:test'
import { setTimeout as delay } from 'node:timers/promises'
import { fileURLToPath } from 'node:url'
import { createAssistantMessageEventStream } from '@earendil-works/pi-ai'
import { runWorkflow } from '../dist/agent-workflow.js'
import { optimizationParameters, validateRuleOptimization } from '../dist/rule-results.js'

const host = '127.0.0.1'
const token = 'workflow-test-token'
const entrypoint = fileURLToPath(new URL('../dist/index.js', import.meta.url))

async function listen(server) {
  server.listen(0, host)
  await once(server, 'listening')
  return server.address().port
}

function close(server) {
  return new Promise((resolve, reject) => {
    server.close(error => error ? reject(error) : resolve())
    server.closeAllConnections()
  })
}

function tool(name, args) {
  return { name, arguments: JSON.stringify(args) }
}

// Encode a single provider event so a test can hold the next chunk in flight.
function completionChunk(turn, delta, finishReason = null) {
  return `data: ${JSON.stringify({
    id: `chatcmpl-${turn}`, object: 'chat.completion.chunk', created: 1, model: 'workflow-test-model',
    choices: [{ index: 0, delta, finish_reason: finishReason }],
  })}\n\n`
}

function writeCompletion(response, turn, completion) {
  // Several tool calls in one response model a batch of independent lookups.
  const delta = typeof completion === 'string' ? { content: completion } : Array.isArray(completion) ? {
    tool_calls: completion.map((call, index) => ({ index, id: `call_${turn}_${index}`, type: 'function', function: call })),
  } : {
    tool_calls: [{ index: 0, id: `call_${turn}`, type: 'function', function: completion }],
  }
  if (!response.headersSent) response.writeHead(200, { 'Content-Type': 'text/event-stream' })
  response.end(completionChunk(turn, { role: 'assistant', ...delta }) +
    completionChunk(turn, {}, typeof completion === 'string' ? 'stop' : 'tool_calls') + 'data: [DONE]\n\n')
}

async function startService(t, reply) {
  const turns = []
  const errors = []
  const workflows = []
  const workflow = Promise.withResolvers()
  const provider = createServer(async (request, response) => {
    try {
      assert.equal(request.url, '/v1/chat/completions')
      request.setEncoding('utf8')
      let body = ''
      for await (const chunk of request) body += chunk
      const payload = JSON.parse(body)
      turns.push(payload)
      const completion = reply(payload, turns.length, response)
      if (completion !== undefined) writeCompletion(response, turns.length, completion)
    } catch (error) {
      errors.push(error)
      t.diagnostic(error.stack ?? String(error))
      response.writeHead(500).end()
    }
  })
  const providerPort = await listen(provider)
  t.after(() => close(provider))

  const reservation = createServer()
  const piPort = await listen(reservation)
  await close(reservation)
  const pi = spawn(process.execPath, [entrypoint], { env: {
    ...process.env,
    RULEHUB_PI_HOST: host,
    RULEHUB_PI_PORT: String(piPort),
    RULEHUB_PI_TOKEN: token,
    RULEHUB_PI_MODEL: 'workflow-test-model',
    RULEHUB_PI_MODEL_URL: `http://${host}:${providerPort}/v1`,
    RULEHUB_PI_MODEL_API_KEY: 'workflow-test-key',
  }, stdio: ['ignore', 'pipe', 'pipe'] })
  const exited = once(pi, 'exit')
  let stderr = ''
  pi.stderr.setEncoding('utf8').on('data', chunk => { stderr += chunk })
  createInterface({ input: pi.stdout }).on('line', line => {
    if (line.startsWith('{"event":"pi_workflow",')) {
      const record = JSON.parse(line)
      workflows.push(record)
      workflow.resolve(record)
    }
  })
  t.after(async () => {
    pi.kill()
    await exited
    assert.deepEqual(errors, [])
  })

  const origin = `http://${host}:${piPort}`
  let ready = false
  for (let attempt = 0; attempt < 100; attempt++) {
    if (pi.exitCode !== null || pi.signalCode !== null) break
    const response = await fetch(origin, { signal: AbortSignal.timeout(200) }).catch(() => undefined)
    if (response) {
      await response.arrayBuffer()
      ready = response.status === 404
      break
    }
    await delay(25)
  }
  assert.ok(ready, `Pi service did not start. ${stderr}`)

  return {
    turns,
    finishedWorkflow: workflow.promise,
    async workflowLogs(count) {
      for (let attempt = 0; workflows.length < count && attempt < 100; attempt++) await delay(10)
      assert.equal(workflows.length, count)
      return workflows
    },
    health: () => fetch(`${origin}/healthz`),
    run: (operation, input, signal = AbortSignal.timeout(8_000), requestId, feedback, scopeHeaders) => fetch(`${origin}/internal/v1/rules/${operation}`, {
      method: 'POST',
      headers: {
        'Content-Type': 'application/json', Authorization: `Bearer ${token}`,
        ...(requestId ? { 'X-Request-ID': requestId } : {}),
        ...(feedback ? { 'X-RuleHub-Pi-Feedback': feedback } : {}),
        ...scopeHeaders,
      },
      body: JSON.stringify(input),
      signal,
    }),
  }
}

const rulePreviewSession = 'pi_' + '1'.repeat(64)
const topicPreviewSession = 'pi_' + '2'.repeat(64)
const replacementTopicSession = 'pi_' + '3'.repeat(64)
const publishSession = 'pi_' + '4'.repeat(64)

function scopeHeaders(agent, sessionId) {
  return {
    ...(agent !== undefined ? { 'X-RuleHub-Pi-Agent': agent } : {}),
    ...(sessionId !== undefined ? { 'X-RuleHub-Pi-Session': sessionId } : {}),
  }
}

test('rejects incomplete or invalid agent scope and operations outside its allowed profile', { timeout: 12_000 }, async t => {
  const service = await startService(t, () => assert.fail('invalid agent scope reaches the model'))
  const cases = [
    ['preview', scopeHeaders('rule-preview'), 400, 'invalid_agent_scope'],
    ['preview', scopeHeaders(undefined, rulePreviewSession), 400, 'invalid_agent_scope'],
    ['preview', scopeHeaders('rule-preview', 'pi_' + 'A'.repeat(64)), 400, 'invalid_agent_scope'],
    ['preview', scopeHeaders('constructor', rulePreviewSession), 400, 'invalid_agent_scope'],
    ['optimize', scopeHeaders('topic-preview', topicPreviewSession), 403, 'agent_operation_forbidden'],
    ['topic-synthesis', scopeHeaders('rule-preview', rulePreviewSession), 403, 'agent_operation_forbidden'],
    ['processed-conclusion', scopeHeaders('rule-publish', publishSession), 403, 'agent_operation_forbidden'],
  ]
  for (const [operation, headers, status, error] of cases) {
    const response = await service.run(operation, {}, undefined, undefined, undefined, headers)
    assert.equal(response.status, status)
    assert.deepEqual(await response.json(), { error })
  }
  assert.equal(service.turns.length, 0)
})

const optimizationInput = {
  scene: '工单处理',
  datasets: { daily: '每日工单' },
  drafts: {
    logic: [{ ruleId: 'open', enabled: true, instruction: '只保留未关闭的工单', datasetIds: ['daily'] }],
    style: [{ ruleId: 'priority', enabled: true, instruction: '紧急工单标红' }],
  },
}

const optimization = {
  summary: ['  筛选条件：只保留未关闭的工单。', '结果呈现：紧急工单标红。  '],
  logicCards: [{ title: '筛选未关闭工单', instruction: '只保留未关闭的工单。', sourceRuleIds: ['open'] }],
  styleCards: [{ title: '标注紧急工单', instruction: '紧急工单标红。', sourceRuleIds: ['priority'] }],
  changes: [],
  conflicts: [],
}

const plan = tool('plan_task', { steps: ['整理筛选条件和适用范围', '核对样式规则和草稿来源'] })
const missingStyle = tool('submit_optimization', { ...optimization, styleCards: [] })
const review = candidate => tool('complete_task', { candidate, checks: ['筛选与标红都有草稿依据，适用范围各自保留。'] })

function messageText(message) {
  return typeof message.content === 'string' ? message.content : message.content.map(part => part.text).join('')
}

function lastToolFeedback(payload) {
  const message = payload.messages.at(-1)
  assert.equal(message.role, 'tool')
  return messageText(message)
}

test('plans, revises an optimization with advice and delivers the reviewed revision', { timeout: 12_000 }, async t => {
  const submit = tool('submit_optimization', optimization)
  const replies = [submit, plan, missingStyle, submit, review('v1'), review('v2')]
  const feedback = [/先调用 plan_task/, /计划已记录/, /样式草稿.*priority.*缺少对应卡片/, /候选结果 v2/, /最近一次成功提交/]
  const service = await startService(t, (payload, turn) => {
    if (turn === 1) {
      assert.deepEqual(payload.tools.map(item => item.function.name), ['plan_task', 'submit_optimization', 'complete_task'])
      const instructions = messageText(payload.messages.find(message => message.role === 'system'))
      assert.match(instructions, /逻辑、样式分别按各自列表从上到下的顺序表示优先级/)
      assert.match(instructions, /兼容的规则均须保留/)
    } else {
      assert.match(lastToolFeedback(payload), feedback[turn - 2])
    }
    return replies[turn - 1]
  })
  const response = await service.run('optimize', optimizationInput)
  assert.equal(response.status, 200)
  assert.deepEqual(await response.json(), {
    ...optimization, summary: '筛选条件：只保留未关闭的工单。\n\n结果呈现：紧急工单标红。',
  })
  assert.equal(service.turns.length, replies.length)
})

// Older callers may still attach dataset and sample context. The optimizer
// receives only the text of enabled rules.
test('passes rule text, declared scopes and the field dictionary without samples', { timeout: 12_000 }, async t => {
  const dictionary = { daily: { name: '每日工单', kind: 'table', fields: [{ field: '工单状态', sourceName: 'STATUS', type: 'string', enum: ['open', 'closed'] }] } }
  const input = { ...optimizationInput, analysisMarkdown: 'private-design', datasetFields: { ...dictionary, legacy: ['private-column'] },
    drafts: { ...optimizationInput.drafts, logic: [{ ...optimizationInput.drafts.logic[0], before: 'private-example' }] } }
  const service = await startService(t, (payload, turn) => {
    const draftInput = JSON.parse(messageText(payload.messages.find(message => message.role === 'user')))
    assert.deepEqual(draftInput, { datasets: optimizationInput.datasets, datasetFields: dictionary, drafts: {
      logic: [{ ruleId: 'open', enabled: true, instruction: '只保留未关闭的工单', datasetIds: ['daily'] }],
      style: optimizationInput.drafts.style,
    } })
    return [plan, tool('submit_optimization', optimization), review('v1')][turn - 1]
  })
  const response = await service.run('optimize', input)
  assert.equal(response.status, 200)
  assert.deepEqual((await response.json()).logicCards, optimization.logicCards)
})

// Hold the first model turn open so a buffered response cannot pass this test.
// The log carries the agent's actual work: its streamed reply, its plan, the
// validation feedback and its review, before the final revision arrives.
test('streams actual optimization activity before delivering its reviewed result', { timeout: 12_000 }, async t => {
  const firstTurn = Promise.withResolvers()
  const service = await startService(t, (_payload, turn, response) => {
    if (turn === 1) {
      response.writeHead(200, { 'Content-Type': 'text/event-stream' })
      response.write(completionChunk(turn, { role: 'assistant', content: 'private provider payload' }))
      firstTurn.resolve(() => writeCompletion(response, turn, plan))
      return
    }
    return [missingStyle, tool('submit_optimization', optimization), review('v2')][turn - 2]
  })
  const response = await service.run('optimize', optimizationInput, undefined, undefined, undefined, { Accept: 'application/x-ndjson' })
  assert.equal(response.headers.get('content-type'), 'application/x-ndjson')
  const lines = createInterface({ input: Readable.fromWeb(response.body), crlfDelay: Infinity })[Symbol.asyncIterator]()
  const first = JSON.parse((await lines.next()).value)
  assert.equal(first.data.stage, 'planning')
  assert.match(first.data.message, /第 1 轮：已向模型发出请求/)
  const partial = JSON.parse((await lines.next()).value)
  assert.ok(partial.data.modelAttempt > 0)
  assert.equal(partial.data.message, '说明：private provider payload')
  const release = await firstTurn.promise
  release()
  const activity = []
  let delivered
  for await (const line of lines) {
    const frame = JSON.parse(line)
    if (frame.type === 'complete') delivered = frame
    else {
      assert.equal(frame.type, 'data')
      activity.push(frame.data)
    }
  }
  assert.ok(activity.every(event => !/个片段/.test(event.message) && Buffer.byteLength(event.message) <= 2048))
  assert.ok(activity.some(event => event.modelAttempt && /^已写好「提交优化后的规则」的内容（\d+ 字）：summary=.+；logicCards=1 项/.test(event.message)))
  const steps = activity.filter(event => !event.modelAttempt && !/已向模型发出请求/.test(event.message))
  assert.deepEqual(steps.map(event => event.stage), ['executing', 'validating', 'reviewing', 'validating', 'reviewing', 'reviewing'])
  assert.match(steps[0].message, /^制定计划：1\. .+ 2\. /)
  assert.match(steps[1].message, /提交第 1 版「提交优化后的规则」/)
  assert.match(steps[2].message, /另有 1 条建议交给 Agent 复核：.+/)
  assert.match(steps[3].message, /提交第 2 版/)
  assert.match(steps[4].message, /1 条逻辑卡片、1 条样式卡片及 0 条待确认事项/)
  assert.match(steps[5].message, /复核完成，交付第 2 版：.+/)
  assert.deepEqual(delivered.data.logicCards, optimization.logicCards)
})

test('starts effect preview with submission and reviews the corrected effect', { timeout: 12_000 }, async t => {
  const result = { title: '工单预览', html: '<span>有一张待处理工单</span>', sampleRows: [1], notes: [] }
  const submit = args => tool('submit_preview', args)
  const replies = [submit({ ...result, sampleRows: [2] }), submit(result), review('v2')]
  const service = await startService(t, (payload, turn) => {
    if (turn === 1) assert.deepEqual(payload.tools.map(item => item.function.name), ['submit_preview', 'complete_task'])
    if (turn === 2) assert.match(lastToolFeedback(payload), /实际存在的行号/)
    if (turn === 3) assert.match(lastToolFeedback(payload), /候选结果 v2/)
    return replies[turn - 1]
  })
  const response = await service.run('preview', { rows: [{ status: '待处理' }] })
  assert.equal(response.status, 200)
  assert.deepEqual(await response.json(), result)
  assert.equal(service.turns.length, replies.length)
})

// The model writes a dataset-specific function. Execution must use current rows,
// preserve inclusive boundaries and keep sample values out of the authoring prompt.
test('authors and replays an analysis script with grounded threshold conclusions', { timeout: 12_000 }, async t => {
  const script = `({rows}) => ({records:rows, conclusions:rows.flatMap((r,i) => {
    if (r.rate == null || Number(r.rate) > 80) return [];
    return [{summary:r.org+'整体完成率仅'+r.rate+'%',sourceRows:[i+1],tone:'warning'}];
  })})`
  const checks = [
    { rows: [{ org: '甲', rate: '80' }], expectedConclusions: 1 },
    { rows: [{ org: '乙', rate: '81' }], expectedConclusions: 0 },
  ]
  const spuriousSummary = '({rows}) => ({records:rows, conclusions:rows.length ? [{summary:"状态",sourceRows:[1]}] : []})'
  const service = await startService(t, (payload, turn) => {
    assert.ok(!JSON.stringify(payload.messages).includes('private-sample'))
    if (turn === 2) assert.match(lastToolFeedback(payload), /应得到 0 条结论，实际为 1 条/)
    return tool('run_analysis', { script: turn === 1 ? spuriousSummary : script, checks })
  })
  const reply = await service.run('generate-analysis', {
    specification: { design: '按组织列出完成率≤80%的异常', dataset: '全球利润', columns: [{ field: 'rate' }, { field: 'org' }] },
    rows: [{ org: 'private-sample', rate: '70' }],
  })
  assert.equal(reply.status, 200)
  assert.equal((await reply.json()).source, script)
  const rows = ['79.99', '80', '80.01', null].map((rate, i) => ({ org: '组织' + i, rate }))
  const executed = await service.run('execute-analysis', { source: script, rows })
  assert.equal(executed.status, 200)
  const { records, conclusions, scriptSha256 } = await executed.json()
  assert.deepEqual(records, rows)
  assert.deepEqual(conclusions.map(r => [r.summary, r.sourceRows]), [['组织0整体完成率仅79.99%', [1]], ['组织1整体完成率仅80%', [2]]])
  assert.equal(scriptSha256, createHash('sha256').update(script).digest('hex'))
  const invalid = await service.run('execute-analysis', { source: '()=>({records:[],conclusions:[{summary:"无依据",sourceRows:[99]}]})', rows })
  assert.notEqual(invalid.status, 200)
  assert.equal(service.turns.length, 2)
})

// Topic synthesis inputs used by the repair-memory tests. A report that cites
// an unknown unit is rejected, which records repair guidance for the scope.
const synthesisUnits = [{ id: 'u1', unit: '日度经营', status: 'complete',
  conclusion: { title: '日度经营', sections: [{ heading: '结论', layout: 'paragraphs', items: ['总体达成。'] }], evidence: [{ id: 'u1.e1', data: { total: '100.00' } }] } }]

function topicMemoryInput(title) {
  return { title, topicDesign: '核对总计。', units: synthesisUnits }
}

const topicMemoryReport = {
  title: '经营综合', sections: [{ heading: '结论', layout: 'paragraphs', items: ['总体达成。'] }], references: ['u1.e1'],
}
const badTopicMemoryReport = { ...topicMemoryReport, references: ['u9'] }

test('remembers only fixed repair guidance for the same scoped agent and operation', { timeout: 12_000 }, async t => {
  const guide = /平台对上次结果的校验反馈：请按主题设计组织/
  const preview = { title: '另一个预览操作', html: '<span>汇总</span>', sampleRows: [], notes: [] }
  const service = await startService(t, payload => {
    const prompt = messageText(payload.messages[0])
    const input = JSON.parse(messageText(payload.messages.find(message => message.role === 'user')))
    const toolCount = payload.messages.filter(message => message.role === 'tool').length
    if (input.title === 'elsewhere-profile') assert.match(prompt, /负责当前已发布服务的业务输出/)
    else assert.match(prompt, /负责当前分析主题的效果预览/)
    if (input.title === 'scoped-recall') assert.match(prompt, guide)
    else assert.doesNotMatch(prompt, guide)
    assert.doesNotMatch(prompt, /raw-original-tenant-input|unexposed-legacy-input|r999/)
    if (input.topic === 'elsewhere-operation') {
      return toolCount ? review('v1') : tool('submit_preview', preview)
    }
    const repair = input.title === 'raw-original-tenant-input' || input.title === 'unexposed-legacy-input'
    if (toolCount < (repair ? 2 : 1)) {
      return tool('submit_topic_synthesis', repair && toolCount === 0 ? badTopicMemoryReport : topicMemoryReport)
    }
    return review(repair ? 'v2' : 'v1')
  })
  const scoped = scopeHeaders('topic-preview', topicPreviewSession)
  const otherProfile = scopeHeaders('service-output', topicPreviewSession)
  const otherSession = scopeHeaders('topic-preview', replacementTopicSession)
  const run = (title, headers) => service.run('topic-synthesis', topicMemoryInput(title), undefined, undefined, undefined, headers)
  assert.equal((await run('raw-original-tenant-input', scoped)).status, 200)
  const logged = await service.finishedWorkflow
  assert.equal(logged.agent, 'topic-preview')
  assert.equal(logged.sessionId, topicPreviewSession)
  assert.doesNotMatch(JSON.stringify(logged), /raw-original-tenant-input|r999/)
  assert.equal((await run('elsewhere-profile', otherProfile)).status, 200)
  assert.equal((await run('elsewhere-session', otherSession)).status, 200)
  const otherOperation = await service.run('topic-preview', { topic: 'elsewhere-operation' }, undefined, undefined, undefined, scoped)
  assert.equal(otherOperation.status, 200)
  assert.equal((await run('scoped-recall', scoped)).status, 200)
  assert.equal((await run('scoped-then-clean', scoped)).status, 200)
  assert.equal((await run('unexposed-legacy-input')).status, 200)
  assert.equal((await run('legacy-follow-up')).status, 200)
  const legacySessions = (await service.workflowLogs(8)).slice(-2).map(workflow => workflow.sessionId)
  assert.ok(legacySessions.every(sessionId => /^pi_[a-f0-9]{64}$/.test(sessionId)))
  assert.notEqual(legacySessions[0], legacySessions[1])
})

test('keeps parallel runs independent and discards a late older memory update', { timeout: 12_000 }, async t => {
  const started = Promise.withResolvers()
  const service = await startService(t, (payload, turn, response) => {
    const prompt = messageText(payload.messages[0])
    assert.doesNotMatch(prompt, /平台对上次结果的校验反馈/)
    const userMessages = payload.messages.filter(message => message.role === 'user')
    assert.equal(userMessages.length, 1)
    const { title } = JSON.parse(messageText(userMessages[0]))
    const toolCount = payload.messages.filter(message => message.role === 'tool').length
    if (title === 'late-repair' && toolCount === 0) {
      started.resolve(() => writeCompletion(response, turn, tool('submit_topic_synthesis', badTopicMemoryReport)))
      return
    }
    if (toolCount < (title === 'late-repair' ? 2 : 1)) return tool('submit_topic_synthesis', topicMemoryReport)
    return review(title === 'late-repair' ? 'v2' : 'v1')
  })
  const scoped = scopeHeaders('topic-preview', topicPreviewSession)
  const run = title => service.run('topic-synthesis', topicMemoryInput(title), undefined, undefined, undefined, scoped)
  const slow = run('late-repair')
  const finishOlder = await started.promise
  assert.equal((await run('newer-clean')).status, 200)
  finishOlder()
  assert.equal((await slow).status, 200)
  assert.equal((await run('next-clean')).status, 200)
})

// A retained candidate can be confirmed after any number of revisions,
// including after an invalid replacement.
test('polishes past the former submission and model turn limits', { timeout: 12_000 }, async t => {
  const empty = tool('submit_optimization', { summary: [], logicCards: [], styleCards: [], changes: [], conflicts: [] })
  const service = await startService(t, (payload, turn) => {
    if (turn === 1) return plan
    if (turn <= 13) return turn % 2 === 0 ? missingStyle : empty
    assert.match(lastToolFeedback(payload), /已保留的候选结果 v11/)
    return review('v11')
  })
  const response = await service.run('optimize', optimizationInput)
  assert.equal(response.status, 200)
  const result = await response.json()
  assert.deepEqual(result.logicCards, optimization.logicCards)
  assert.equal(result.styleCards[0].instruction, optimizationInput.drafts.style[0].instruction)
  assert.match(result.validationNotes[0], /已保留草稿原文/)
  const workflow = await service.finishedWorkflow
  assert.equal(workflow.turns, 14)
  assert.equal(workflow.rejected, 6)
})

// Interrupt the workflow immediately after a usable candidate reaches review.
// The service deadline may deliver it, whereas a disconnected caller cancels it.
test('retains a polish at its service deadline and honors cancellation after the same submission', async () => {
  for (const name of ['TimeoutError', 'AbortError']) {
    const controller = new AbortController()
    const model = { id: 'workflow-test-model', api: 'openai-completions', provider: 'openai' }
    let calls = 0
    const run = runWorkflow({
      agent: 'rule-preview', sessionId: rulePreviewSession, operation: 'optimize', input: optimizationInput,
      planFirst: false, model, systemPrompt: '', signal: controller.signal,
      submit: { name: 'submit_optimization', label: '提交', description: '提交规则', parameters: optimizationParameters,
        validate: args => validateRuleOptimization(optimizationInput, args), verification: '核对草稿',
        advisoryReview: result => result.validationNotes ?? [] },
      streamFn: () => {
        calls++
        const stream = createAssistantMessageEventStream()
        stream.push({ type: 'done', reason: 'toolUse', message: { ...model, model: model.id, role: 'assistant',
          timestamp: Date.now(), stopReason: 'toolUse', content: [{ type: 'toolCall', id: 'first',
            name: 'submit_optimization', arguments: { ...optimization, styleCards: [] } }] } })
        return stream
      },
      onActivity: event => {
        if (event.stage === 'reviewing' && !controller.signal.aborted) controller.abort(new DOMException(name, name))
      },
    })
    if (name === 'AbortError') await assert.rejects(run, { name })
    else assert.match((await run).validationNotes[0], /已保留草稿原文/)
    assert.equal(calls, 1)
  }
})

test('keeps the model-turn limit on the page assistant', { timeout: 12_000 }, async t => {
  const service = await startService(t, (payload, turn) => {
    // The first nudge asks for the tool; repeated text-only turns demand a
    // submission without further explanation.
    if (turn > 1) assert.match(messageText(payload.messages.at(-1)), /请继续当前任务并调用 select_page_facts|不要再用文字说明/)
    return '可以继续。'
  })
  const response = await service.run('page-help', { question: '怎样预览？', facts: [] }, undefined, 'invalid request id')
  assert.equal(response.status, 502)
  assert.deepEqual(await response.json(), { error: 'model_run_failed', reason: 'turn_limit' })
  assert.equal(service.turns.length, 12)
  assert.equal((await service.finishedWorkflow).requestId, undefined)
})

test('disconnecting the caller aborts an in-flight model stream and stops the workflow', { timeout: 12_000 }, async t => {
  const started = Promise.withResolvers()
  const disconnected = Promise.withResolvers()
  const service = await startService(t, (_payload, turn, response) => {
    assert.equal(turn, 1)
    response.once('close', () => disconnected.resolve(!response.writableFinished))
    response.writeHead(200, { 'Content-Type': 'text/event-stream' }).flushHeaders()
    started.resolve()
  })
  const caller = new AbortController()
  const request = assert.rejects(service.run('optimize', optimizationInput, caller.signal, undefined, undefined,
    scopeHeaders('rule-preview', rulePreviewSession)), { name: 'AbortError' })
  await started.promise
  caller.abort()
  await request
  assert.equal(await disconnected.promise, true)
  const workflow = await service.finishedWorkflow
  assert.equal(workflow.status, 'aborted')
  assert.equal(workflow.agent, 'rule-preview')
  assert.equal(workflow.sessionId, rulePreviewSession)
  assert.equal(workflow.turns, 1)
  assert.equal(service.turns.length, 1)
})

test('resumes the same planned turn after throttling and an interrupted tool stream', { timeout: 12_000 }, async t => {
  const submit = tool('submit_optimization', optimization)
  let priorMessages
  const service = await startService(t, (payload, turn, response) => {
    if (turn === 1) return plan
    if (turn === 2) {
      assert.match(lastToolFeedback(payload), /计划已记录/)
      priorMessages = payload.messages
      response.writeHead(429, { 'Retry-After': '0', 'Content-Type': 'application/json' })
      response.end(JSON.stringify({ error: { code: 'rate_limit_exceeded', message: 'Too many requests' } }))
      return
    }
    if (turn === 3) {
      assert.deepEqual(payload.messages, priorMessages)
      response.writeHead(200, { 'Content-Type': 'text/event-stream' })
      const partial = { index: 0, id: 'interrupted', type: 'function', function: missingStyle }
      response.end(`data: ${JSON.stringify({ choices: [{ index: 0, delta: { tool_calls: [partial] } }] })}\n\n`)
      return
    }
    if (turn === 4) {
      assert.deepEqual(payload.messages, priorMessages)
      return submit
    }
    assert.match(lastToolFeedback(payload), /候选结果 v1/)
    return review('v1')
  })
  const response = await service.run('optimize', optimizationInput)
  assert.equal(response.status, 200)
  const workflow = await service.finishedWorkflow
  assert.equal(workflow.turns, 3)
  assert.equal(workflow.modelRetries, 2)
  assert.equal(workflow.submissions, 1)
  assert.equal(workflow.plannedSteps, 2)
  assert.equal(service.turns.length, 5)
})

test('does not retry permanent model provider rejection', { timeout: 12_000 }, async t => {
  const service = await startService(t, (_payload, turn, response) => {
    assert.equal(turn, 1)
    response.writeHead(401, { 'Content-Type': 'application/json', 'X-Should-Retry': 'true' })
    response.end(JSON.stringify({ error: { message: 'Invalid provider credential' } }))
  })
  const response = await service.run('optimize', optimizationInput)
  assert.equal(response.status, 502)
  assert.deepEqual(await response.json(), { error: 'model_provider_rejected' })
  const workflow = await service.finishedWorkflow
  assert.equal(workflow.status, 'provider_rejected')
  assert.equal(workflow.modelRetries, 0)
  assert.doesNotMatch(JSON.stringify(workflow), /Invalid provider credential/)
})

test('disconnecting the caller cancels provider retry backoff', { timeout: 12_000 }, async t => {
  const throttled = Promise.withResolvers()
  const service = await startService(t, (_payload, turn, response) => {
    assert.equal(turn, 1)
    response.once('finish', throttled.resolve)
    response.writeHead(503, { 'Retry-After': '1' }).end()
  })
  const caller = new AbortController()
  const request = assert.rejects(service.run('optimize', optimizationInput, caller.signal), { name: 'AbortError' })
  await throttled.promise
  await delay(50)
  caller.abort()
  await request
  const workflow = await service.finishedWorkflow
  assert.equal(workflow.status, 'aborted')
  assert.equal(workflow.modelRetries, 0)
  assert.equal(service.turns.length, 1)
})

test('uses allowlisted upstream repair feedback and ignores unknown feedback codes', { timeout: 12_000 }, async t => {
  const result = { title: '工单预览', html: '<span>待处理</span>', sampleRows: [1], notes: [] }
  const service = await startService(t, (payload, turn) => {
    const instructions = messageText(payload.messages.find(message => message.role === 'system'))
    if (turn <= 2) assert.match(instructions, /样本行号须对应实际输入/)
    else assert.doesNotMatch(instructions, /样本行号须对应实际输入|unrecognized_feedback/)
    return turn % 2 ? tool('submit_preview', result) : review('v1')
  })
  const health = await service.health()
  assert.equal(health.status, 200)
  assert.deepEqual(await health.json(), { status: 'ok' })
  for (const code of ['preview_contract', 'unrecognized_feedback']) {
    const response = await service.run('preview', { rows: [{ status: '待处理' }] }, undefined, undefined, code)
    assert.equal(response.status, 200)
    assert.deepEqual(await response.json(), result)
  }
})

test('page help can select only known facts and has no editing tool', { timeout: 12_000 }, async t => {
  const service = await startService(t, (payload, turn) => {
    assert.deepEqual(payload.tools.map(item => item.function.name), ['select_page_facts'])
    return tool('select_page_facts', { ids: [turn === 1 ? 'unknown_fact' : 'status'] })
  })
  const response = await service.run('page-help', { question: '已发布吗？', facts: [{ id: 'status', text: '当前发布版本 v2' }] })
  assert.equal(response.status, 200)
  assert.deepEqual(await response.json(), { ids: ['status'] })
  assert.equal(service.turns.length, 2)
})

test('plans, diagnoses, revises and reviews a chunked API transformation against frozen cases', async t => {
  const script = '({rows,state,done})=>{const n=(state??0)+rows.reduce((n,r)=>n+(r.amount==null?0:Number(r.amount)),0);return {state:n,records:done&&n?[{total:n}]:[]}}'
  const checks = [{ rows: [{amount:'2'},{amount:'3'}], expected:[{total:5}] }]
  const invalid = tool('run_data_script',{script:'()=>({state:0,records:[]})',checks,cardinality:'aggregate-or-other'})
  const actions = [
    tool('plan_task',{steps:['核对接口字段','计算跨页合计']}),
    ...Array.from({ length: 6 }, () => [invalid, tool('inspect_data',{dataset:'d1'})]).flat(),
    tool('plan_task',{steps:['排查空值','按全局累计值完成汇总']}),
    tool('run_data_script',{script,checks,cardinality:'aggregate-or-other'}),
    tool('complete_task',{candidate:'v7',checks:['分块和空值均已验证']}),
  ]
  const service = await startService(t, (_payload, turn) => actions[turn-1])
  const response = await service.run('generate-analysis',{specification:{stage:'process-data',design:'金额合计'},rows:[{amount:'9',name:'private-example'}, {amount:null}]})
  assert.equal(response.status,200)
  const {source} = await response.json()
  assert.ok(source.startsWith('/*rulehub:batch-v1*/'))
  const { executeSandbox } = await import('../dist/sandbox.js')
  const compatible = await executeSandbox(source,{rows:[{amount:'20'},{amount:'22'}]},new AbortController().signal,true,true)
  assert.deepEqual(compatible,{records:[{total:42}],conclusions:[]})
  const logs = await service.workflowLogs(1)
  assert.equal(logs[0].rejected,6)
  assert.ok(logs[0].turns > 12)
  assert.ok(service.turns.some(turn => JSON.stringify(turn.messages).includes('差异字段') || JSON.stringify(turn.messages).includes('预期 1 行')))
  assert.ok(service.turns.every(turn=>!JSON.stringify(turn.messages).includes('private-example')))
  const replay = await service.run('execute-analysis',{source,rows:[{amount:'20'},{amount:'22'},{amount:null}]})
  assert.deepEqual((await replay.json()).records,[{total:42}])
})

test('a processed conclusion reads both complete datasets and resolves references past the model examples', async t => {
  const source = '({datasets})=>{const picks=datasets.map(d=>({dataset:d.id,row:d.rows.length}));return {title:"比较",sections:[{heading:"结果",layout:"table",columns:["来源","指标"],rows:datasets.map(d=>[d.name,String(d.rows.at(-1).value)])}],references:picks,tones:{"/sections/0/rows/1/1":"emphasis"}}}'
  // The writer starts executing directly: only a delegated conclusion plans.
  const actions = [tool('run_conclusion',{script:source.replace('row:d.rows.length','row:d.rows.length+1')}),tool('run_conclusion',{script:source}),tool('complete_task',{candidate:'v2',checks:['核对来源行号和样式位置']})]
  const service = await startService(t, (_payload,turn)=>actions[turn-1])
  const datasets = ['A','B'].map((name,i)=>({id:'d'+(i+1),datasetId:name,name,unit:'比较',
    rule:{logic:[name + '观察末项'], style:i ? ['强调末项'] : []}, rows:[{value:1},{value:2},{value:i?'late-b':'late-a'}]}))
  const resp = await service.run('processed-conclusion', { title: '比较', design: '列出末项', datasets },
    undefined, undefined, undefined, { Accept: 'application/x-ndjson' })
  assert.equal(resp.status, 200)
  assert.equal(resp.headers.get('content-type'), 'application/x-ndjson')
  const frames = (await resp.text()).trim().split('\n').map(line => JSON.parse(line))
  assert.equal(frames[0].data.stage, 'executing')
  assert.match(frames[0].data.message, /第 1 轮：已向模型发出请求/)
  assert.ok(frames.some(frame => frame.type === 'data' && /未通过校验，退回修正：.+/.test(frame.data.message)))
  assert.ok(frames.some(frame => frame.type === 'data' && frame.data.stage === 'repairing'))
  assert.ok(frames.some(frame => frame.type === 'data' && frame.data.stage === 'reviewing'))
  assert.equal(frames.at(-1).type, 'complete')
  const report = frames.at(-1).data
  assert.deepEqual(report.sections[0].rows,[['A','late-a'],['B','late-b']])
  assert.deepEqual(report.references,[{dataset:'d1',row:3},{dataset:'d2',row:3}])
  assert.equal(report.tones['/sections/0/rows/1/1'], 'emphasis')
  const manifest = JSON.parse(messageText(service.turns[0].messages.find(message => message.role === 'user')))
  assert.deepEqual(manifest.datasets.map(d => d.rule), datasets.map(d => d.rule))
  assert.ok(!JSON.stringify(manifest).includes('late-a'))
})

// The writer hands each dataset to a sub-agent, uses the sandbox-computed
// briefs, and still delivers when one sub-agent fails its checks.
test('a delegated conclusion assigns dataset sub-agents and finishes when one fails', { timeout: 20_000 }, async t => {
  const goodBrief = '({datasets})=>({datasets:datasets.map(d=>({id:d.id,metrics:[{name:"合计",value:d.rows.reduce((s,r)=>s+Number(r.value),0)}],findings:[{text:"末项",rows:[d.rows.length]}]}))})'
  const badBrief = '({datasets})=>({datasets:datasets.map(d=>({id:d.id,findings:[{text:"越界",rows:[99]}]}))})'
  const report = '({datasets})=>({title:"汇总",sections:[{heading:"合计",layout:"bullets",items:datasets.map(d=>d.name+" "+d.rows.length+" 行")}],references:datasets.map(d=>({dataset:d.id,row:1}))})'
  let assigned
  const service = await startService(t, payload => {
    const tools = payload.messages.filter(message => message.role === 'tool').length
    if (payload.tools.some(item => item.function.name === 'run_dataset_brief')) {
      const own = messageText(payload.messages.find(message => message.role === 'user'))
      return tool('run_dataset_brief', { script: own.includes('"d2"') ? badBrief : goodBrief })
    }
    assert.ok(payload.tools.some(item => item.function.name === 'assign_tasks'))
    if (tools === 2) assigned = JSON.parse(lastToolFeedback(payload))
    return [
      tool('plan_task', { steps: ['分析各数据集', '编写综合结论'] }),
      tool('assign_tasks', { assignments: [{ taskId: 'brief-1', step: 1 }, { taskId: 'brief-2', step: 1 }] }),
      tool('run_conclusion', { script: report }),
      tool('complete_task', { candidate: 'v1', checks: ['已核对子任务结果'] }),
    ][tools]
  })
  const datasets = ['A', 'B'].map((name, i) => ({ id: 'd' + (i + 1), datasetId: name, name, unit: '比较', rule: { logic: [name], style: [] },
    rows: [{ value: 1 + i }, { value: 10 }] }))
  const resp = await service.run('processed-conclusion', { title: '比较', design: '合计', datasets, delegate: true },
    AbortSignal.timeout(15_000), undefined, undefined, { Accept: 'application/x-ndjson' })
  assert.equal(resp.status, 200)
  const frames = (await resp.text()).trim().split('\n').map(line => JSON.parse(line))
  assert.equal(frames.at(-1).type, 'complete')
  assert.equal(frames.at(-1).data.title, '汇总')
  const [ok, failed] = assigned.results
  assert.deepEqual([ok.taskId, ok.status, ok.result.datasets[0].metrics[0].value], ['brief-1', 'completed', '11'])
  assert.deepEqual([failed.taskId, failed.status], ['brief-2', 'failed'])
  // Sub-agent lines carry their own prefix and entry range, apart from the writer's.
  const worker = frames.filter(frame => frame.type === 'data' && frame.data.message.startsWith('子任务1（A）：'))
  assert.ok(worker.length > 0 && worker.every(frame => !frame.data.modelAttempt || frame.data.modelAttempt > 1000))
  assert.ok(frames.filter(frame => frame.data?.modelAttempt && !frame.data.message.startsWith('子任务')).every(frame => frame.data.modelAttempt < 1000))
  const logs = await service.workflowLogs(3)
  const main = logs.find(log => log.operation === 'processed-conclusion')
  assert.deepEqual([main.status, main.assignedTasks, main.failedTasks], ['completed', 2, 1])
  assert.equal(logs.filter(log => log.operation === 'dataset-brief').length, 2)
})

test('a conclusion without delegation offers no sub-agents', async t => {
  const report = '({datasets})=>({title:"汇总",sections:[{heading:"合计",layout:"bullets",items:["一项"]}],references:[{dataset:"d1",row:1}]})'
  const service = await startService(t, payload => {
    assert.ok(!payload.tools.some(item => item.function.name === 'assign_tasks'))
    const tools = payload.messages.filter(message => message.role === 'tool').length
    return [tool('plan_task', { steps: ['编写结论'] }), tool('run_conclusion', { script: report }),
      tool('complete_task', { candidate: 'v1', checks: ['已核对'] })][tools]
  })
  const datasets = ['A', 'B'].map((name, i) => ({ id: 'd' + (i + 1), datasetId: name, name, unit: '比较', rule: {}, rows: [{ value: 1 }] }))
  const resp = await service.run('processed-conclusion', { title: '比较', design: '合计', datasets })
  assert.equal(resp.status, 200)
  assert.equal((await resp.json()).title, '汇总')
})

// Check a valid, partition-independent function that nevertheless pollutes the
// API's one-record-per-order dataset with a seemingly plausible total row.
test('rejects an extra summary in a one-record-per-input rule', async () => {
  const { verifyRecipe } = await import('../dist/dataset-reducer.js')
  const script='({rows,state,done})=>({state:(state||0)+rows.length,records:done?(state>1?[{max:99}]:[]):rows})'
  await assert.rejects(verifyRecipe(script,[{rows:[{id:'a'}],expected:[{id:'a'}]}],[{id:'a'},{id:'b'}],new AbortController().signal,'one-per-input'), /输入 2 行、输出 3 行/)
})

// Use the real sidecar HTTP and QuickJS checkpoints. A later API page contains
// a missing value that was absent when the signed recipe was published.
test('repairs a failed API page, keeps the released examples, and replays more than 8 MiB in chunks', {timeout:30_000}, async t => {
  const { freezeRecipe, readRecipe } = await import('../dist/dataset-reducer.js')
  const initial='({rows,state,done})=>{let s=BigInt(state??0);for(const r of rows)s+=BigInt(r.amount.trim());return {state:String(s),records:done&&state!==null?[{sum:String(s)}]:[]}}'
  const corrected=initial.replace('BigInt(r.amount.trim())','BigInt(r.amount?.trim()||0)')
  const checks=[{rows:[{amount:'4'},{amount:'6'}],expected:[{sum:'10'}]}]
  const locked=freezeRecipe(initial,checks,'aggregate-or-other')
  const actions=[tool('plan_task',{steps:['定位异常字段','核对原用例并重放']}),
    tool('inspect_data',{dataset:'d1'}),tool('run_data_script',{script:corrected,checks,cardinality:'aggregate-or-other'}),
    tool('complete_task',{candidate:'v1',checks:['空值按已发布业务约定计零']})]
  const svc=await startService(t,(_payload,turn)=>actions[turn-1])
  const fault=await svc.run('execute-step',{script:initial,mode:'data',rows:[{amount:null}],dataset:'d1',state:'20',done:false,offset:10})
  assert.equal(fault.status,422)
  assert.deepEqual(await fault.json(),{error:'step_invalid'})
  const repaired=await svc.run('repair-analysis',{specification:{stage:'process-data',originalRecipe:locked,design:'金额合计，空值计零',diagnostic:'第 11 笔类型异常'},rows:[{amount:null}]})
  assert.equal(repaired.status,200)
  const {source}=await repaired.json()
  const recipe=readRecipe(source)
  assert.deepEqual(recipe.checks,checks)
  const padding='x'.repeat(16*1024)
  let state=null, offset=0
  for(let page=0;page<9;page++){
    const rows=Array.from({length:64},(_,i)=>({padding,amount:page===0&&i===10?null:'2'}))
    const response=await svc.run('execute-step',{script:recipe.script,mode:'data',rows,dataset:'d1',state,done:false,offset})
    assert.equal(response.status,200)
    const out=await response.json()
    assert.deepEqual(out.records,[])
    state=out.state;offset+=rows.length
  }
  const end=await svc.run('execute-step',{script:recipe.script,mode:'data',rows:[],dataset:'d1',state,done:true,offset})
  assert.deepEqual((await end.json()).records,[{sum:'1150'}])
  assert.equal(svc.turns.length,4)
})

// Activity messages stay within the platform's byte limit without splitting a
// character, and tool arguments are summarized on one line.
test('clips activity text by bytes and summarizes tool arguments', async () => {
  const { clipActivity, summarizeArgs } = await import('../dist/agent-workflow.js')
  const long = '经营'.repeat(2000)
  assert.ok(Buffer.byteLength(clipActivity(long)) <= 1800)
  assert.ok(clipActivity(long).endsWith('…'))
  assert.ok(clipActivity(long + '末尾', 'tail').endsWith('末尾'))
  assert.equal(clipActivity(' a \n b '), 'a b')
  assert.equal(summarizeArgs({ dataset: 'd1', steps: ['甲', '乙', '丙', '丁'], script: 'x'.repeat(100) }),
    'dataset=d1；steps=[甲、乙、丙 等 4 项]；script=' + 'x'.repeat(60) + '…（100 字）')
})

// Reading tools are independent lookups: a response may call several of them.
// Only business tools (plan, submit, review, assign) must stay one per turn.
test('a turn may read several datasets at once but only one business tool', async t => {
  const source = '({datasets})=>({title:"合计",sections:[{heading:"合计金额",layout:"bullets",items:["两集合计金额 "+datasets.reduce((s,d)=>s+d.rows.length,0)+" 元"]}],references:[{dataset:"d1",row:1}]})'
  const service = await startService(t, (_payload, turn) => {
    if (turn === 1) return [tool('inspect_data', { dataset: 'd1' }), tool('inspect_data', { dataset: 'd2' })]
    if (turn === 2) return tool('run_conclusion', { script: source })
    return tool('complete_task', { candidate: 'v1', checks: ['两集均已读取'] })
  })
  const datasets = ['A', 'B'].map((name, i) => ({ id: 'd' + (i + 1), datasetId: name, name, unit: '比较', rule: { logic: [], style: [] },
    rows: [{ value: 1 + i }] }))
  const resp = await service.run('processed-conclusion', { title: '比较', design: '合计', datasets })
  assert.equal(resp.status, 200)
  const report = await resp.json()
  assert.equal(report.title, '合计')
  assert.deepEqual(report.references, [{ dataset: 'd1', row: 1 }])
  // Both lookups ran in the first turn instead of being blocked one by one.
  assert.equal(service.turns.length, 3)
})
