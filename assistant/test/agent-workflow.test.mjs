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
import { budgetPackageSource, packagePrompt } from '../dist/calculation.js'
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
  const delta = typeof completion === 'string' ? { content: completion } : {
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
    ['topic-conclusion', scopeHeaders('rule-preview', rulePreviewSession), 403, 'agent_operation_forbidden'],
    ['data-layout', scopeHeaders('rule-publish', publishSession), 403, 'agent_operation_forbidden'],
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
  summary: ['  只保留每日工单中未关闭的工单。', '紧急工单标红。  '],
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
    ...optimization, summary: '只保留每日工单中未关闭的工单。\n\n紧急工单标红。',
  })
  assert.equal(service.turns.length, replies.length)
})

// Exercise the same optimizer tool loop as the rule editor. Pi gets to repair
// a technical question using its authorized catalog before the user sees it.
test('resolves a business metric after a request for a column name', { timeout: 12_000 }, async t => {
  const input = { datasetIds: ['orders'], datasets: { orders: '订单明细' }, analysisMarkdown: '成交按实付金额统计。', implicitMetrics: { sales: ['成交额'] },
    datasetFields: { orders: [{ fieldId: 'paid', field: 'netPaid', type: 'decimal' }] },
    drafts: { logic: [{ ruleId: 'sales', enabled: true, instruction: '統計成交額' }], style: [] } }
  const base = { summary: [], logicCards: [], styleCards: [], changes: [], conflicts: [] }
  const binding = { datasetId: 'orders', term: '成交额', fieldId: 'paid', aggregation: 'sum' }
  const card = { title: '成交額', instruction: '加總訂單的實付金額。', sourceRuleIds: ['sales'], fieldBindings: [binding] }
  const service = await startService(t, (payload, turn) => {
    if (turn === 1) return plan
    if (turn === 2) return tool('submit_optimization', { ...base, conflicts: [{ sourceRuleIds: ['sales'], message: '請指定成交額的欄位名稱。' }] })
    if (turn === 3) {
      assert.match(lastToolFeedback(payload), /结合可用字段/)
      return tool('submit_optimization', { ...base, summary: [card.instruction], logicCards: [card] })
    }
    return review('v2')
  })
  const response = await service.run('optimize', input)
  assert.equal(response.status, 200)
  const result = await response.json()
  assert.deepEqual(result.logicCards[0].fieldBindings, [binding])
  assert.deepEqual(result.conflicts, [])
})

// Hold the first model turn open so a buffered response cannot pass this test.
// A usable submission reports its advisory review before the final revision arrives.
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
  assert.equal(first.data.modelAttempt, 1)
  assert.equal(first.data.stage, 'planning')
  assert.match(first.data.message, /第 1 轮模型请求/)
  const partial = JSON.parse((await lines.next()).value)
  assert.equal(partial.data.modelAttempt, 1)
  assert.match(partial.data.message, /已收到 1 个片段/)
  assert.doesNotMatch(partial.data.message, /private provider payload/)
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
  assert.ok(activity.some(event => event.modelAttempt === 1 && event.message.includes('已收到 3 个片段')))
  const tools = activity.filter(event => !event.modelAttempt)
  assert.deepEqual(tools.map(event => event.stage), ['executing', 'validating', 'reviewing', 'validating', 'reviewing', 'reviewing'])
  assert.match(tools[2].message, /1 条校验建议/)
  assert.match(tools[0].message, /2 个计划步骤/)
  assert.match(tools[3].message, /第 2 次提交/)
  assert.match(tools[4].message, /1 条逻辑卡片、1 条样式卡片及 0 条待确认事项/)
  assert.match(tools[5].message, /1 项复核.*v2/)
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

test('returns a verified budget calculation and reuses its script without a model call', { timeout: 12_000 }, async t => {
  const script = packagePrompt.slice(packagePrompt.indexOf('\n(input) =>') + 1)
  const service = await startService(t, payload => {
    assert.deepEqual(payload.tools.map(item => item.function.name), ['run_calculation'])
    return tool('run_calculation', { script })
  })
  const row = { period: '2026-11-28', channel: '直营门店', actualCents: '10000', budgetCents: '20000', through: '' }
  const response = await service.run('calculate', { includeScript: true, datasets: [{ id: 'daily', rows: [row] }] })
  assert.equal(response.status, 200)
  const { scriptSha256, datasets, script: reusable } = await response.json()
  assert.equal(reusable, script)
  assert.equal(scriptSha256, createHash('sha256').update(script).digest('hex'))
  assert.equal(datasets[0].groups.length, 3)
  assert.deepEqual(datasets[0].groups.find(group => group.channel === row.channel), {
    ...row, rows: 1, gapCents: '-10000', attainmentBps: '5000',
  })
  const changedRow = { ...row, actualCents: '35000' }
  const replay = await service.run('calculate', { reuseScript: reusable, datasets: [{ id: 'daily', rows: [changedRow] }] })
  assert.equal(replay.status, 200)
  const executed = await replay.json()
  assert.equal(executed.scriptSha256, scriptSha256)
  assert.equal(executed.script, undefined)
  assert.deepEqual(executed.datasets[0].groups.find(group => group.channel === row.channel), {
    ...changedRow, rows: 1, gapCents: '15000', attainmentBps: '17500',
  })
  assert.equal(service.turns.length, 1)
})

test('repairs an invalid unit conclusion selection and returns the verified evidence', { timeout: 12_000 }, async t => {
  const service = await startService(t, (payload, turn) => {
    if (turn === 1) assert.deepEqual(payload.tools.map(item => item.function.name), ['submit_conclusions'])
    if (turn === 2) assert.match(lastToolFeedback(payload), /已有的完整证据标识/)
    return tool('submit_conclusions', { topicEvidenceIds: [], unitEvidenceIds: [turn === 1 ? 'unknown' : '1-2'] })
  })
  const response = await service.run('conclusions', {
    skill: 'oracle-budget-conclusions@1', instructions: '选择已核验的证据。',
    datasets: [{ datasetId: '1', candidates: [{ id: '1-2', kind: 'largestBudgetGap' }] }],
  })
  assert.equal(response.status, 200)
  assert.deepEqual(await response.json(), { evidenceIds: ['1-2'] })
  assert.equal(service.turns.length, 2)
})

const topicTotal = ['r1', '', '', '100.00', '110.00', '-10.00', '90.91%', '未达标', '', '55']
const topicLatest = ['r2', '2026-11-29', '', '80.00', '90.00', '-10.00', '88.89%', '未达标', '', '55']
const topicDetail = ['r3', '2026-11-29', '合作渠道', '1.00', '4.00', '-3.00', '25.00%', '未达标', '', '1']
const otherTopicRows = Array.from({ length: 52 }, (_, index) => [
  `r${index + 4}`, '2026-11-29', `其他渠道 ${index + 1}`, '1.00', '1.00', '0.00', '100.00%', '已达标', '', '1',
])
const topicTarget = ['r56', '2026-11-28', '直营门店', '46.00', '45.00', '1.00', '102.22%', '已达标', '', '1']
const topicSecondTarget = ['r57', '2026-11-29', '直营门店', '47.00', '45.00', '2.00', '104.44%', '已达标', '', '1']
const topicInput = {
  title: '预实差',
  instructions: '按设计查找证据，引用已核验的预算差额。',
  datasets: [{ id: 'd1', unit: '日度经营', name: '日报', grain: 'day', unitConclusions: [],
    rows: [topicTotal, topicLatest, topicDetail, ...otherTopicRows, topicTarget, topicSecondTarget] }],
}
const topicReport = {
  title: '直营门店预算执行',
  sections: [{ heading: '预算差额', layout: 'paragraphs', items: ['{{r56.channel}}的预算差额为 {{r56.budgetGap}}。'], columns: [], rows: [] }],
}

function topicMemoryInput(title) {
  return { ...topicInput, title, topicDesign: '核对总计。', datasets: [{ ...topicInput.datasets[0], rows: [topicTotal] }] }
}

const topicMemoryReport = {
  ...topicReport,
  sections: [{ ...topicReport.sections[0], items: ['总体预算差额为 {{r1.budgetGap}}。'] }],
}
const badTopicMemoryReport = {
  ...topicMemoryReport,
  sections: [{ ...topicMemoryReport.sections[0], items: ['总体预算差额为 {{r999.budgetGap}}。'] }],
}

test('remembers only fixed repair guidance for the same scoped agent and operation', { timeout: 12_000 }, async t => {
  const guide = /平台对上次结果的校验反馈：请精简正文/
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
      return tool('submit_topic_conclusion', repair && toolCount === 0 ? badTopicMemoryReport : topicMemoryReport)
    }
    return review(repair ? 'v2' : 'v1')
  })
  const scoped = scopeHeaders('topic-preview', topicPreviewSession)
  const otherProfile = scopeHeaders('service-output', topicPreviewSession)
  const otherSession = scopeHeaders('topic-preview', replacementTopicSession)
  const run = (title, headers) => service.run('topic-conclusion', topicMemoryInput(title), undefined, undefined, undefined, headers)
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
      started.resolve(() => writeCompletion(response, turn, tool('submit_topic_conclusion', badTopicMemoryReport)))
      return
    }
    if (toolCount < (title === 'late-repair' ? 2 : 1)) return tool('submit_topic_conclusion', topicMemoryReport)
    return review(title === 'late-repair' ? 'v2' : 'v1')
  })
  const scoped = scopeHeaders('topic-preview', topicPreviewSession)
  const run = title => service.run('topic-conclusion', topicMemoryInput(title), undefined, undefined, undefined, scoped)
  const slow = run('late-repair')
  const finishOlder = await started.promise
  assert.equal((await run('newer-clean')).status, 200)
  finishOlder()
  assert.equal((await slow).status, 200)
  assert.equal((await run('next-clean')).status, 200)
})

test('presents verified evidence for named channels and periods in the first topic turn', { timeout: 12_000 }, async t => {
  const service = await startService(t, (payload, turn) => {
    if (turn === 1) {
      const { datasets } = JSON.parse(messageText(payload.messages.at(-1)))
      assert.equal(datasets[0].availableRows, 57)
      assert.deepEqual(datasets[0].rows, [topicTotal, topicTarget, topicSecondTarget, topicLatest, topicDetail])
      return tool('submit_topic_conclusion', topicReport)
    }
    assert.match(lastToolFeedback(payload), /候选结果 v1/)
    return review('v1')
  })
  const response = await service.run('topic-conclusion', { ...topicInput, topicDesign: '查看 20261128 直营门店的预算差额。' })
  assert.equal(response.status, 200)
  assert.deepEqual(await response.json(), topicReport)
  assert.equal(service.turns.length, 2)
})

test('omits redundant lookup for fully visible topic evidence and reports actual coverage for review', async t => {
  const input = { ...topicInput, topicDesign: '说明渠道的预算执行情况。', datasets: [{ ...topicInput.datasets[0], rows: [topicTotal, topicTarget] }] }
  const service = await startService(t, (payload, turn) => {
    if (turn === 1) {
      const first = JSON.parse(messageText(payload.messages.at(-1)))
      assert.deepEqual(payload.tools.map(item => item.function.name), ['submit_topic_conclusion', 'complete_task'])
      assert.match(first.evidenceScope, /全部展示/)
      assert.match(first.referenceSyntaxExample.heading, /r56\.period/)
      return tool('submit_topic_conclusion', { ...topicReport, sections: [
        ...topicReport.sections, { heading: '明细', layout: 'table', fields: ['period', 'budgetGap'], rowIds: ['r56'] },
        { heading: '补充', layout: 'table', fields: ['channel', 'budgetGap'], rowIds: ['r56'] },
      ] })
    }
    assert.match(lastToolFeedback(payload), /d1（day）1 条.*各表行数依次为 1、1.*正文有 1 段.*第1表和第2表重复展示了 1 条证据/)
    return review('v1')
  })
  const response = await service.run('topic-conclusion', input)
  assert.equal(response.status, 200)
  assert.equal(service.turns.length, 2)
})

test('repairs a compact evidence table, reviews it and returns canonical references to the platform', async t => {
  const service = await startService(t, (payload, turn) => {
    if (turn === 3) {
      assert.match(lastToolFeedback(payload), /候选结果 v2/)
      return review('v2')
    }
    if (turn === 2) assert.match(lastToolFeedback(payload), /sections\[0\]\.fields\[1\].*amount.*netRevenue/)
    return tool('submit_topic_conclusion', {
      title: '预算核对', sections: [{ heading: '日度', layout: 'table',
        fields: ['period', turn === 1 ? 'amount' : 'netRevenue', 'attainmentRate'], rowIds: ['r2'],
      }],
    })
  })
  const response = await service.run('topic-conclusion', { ...topicInput, topicDesign: '按日展示净收入和达成率。' })
  assert.equal(response.status, 200)
  assert.deepEqual(await response.json(), {
    title: '预算核对', sections: [{ heading: '日度', layout: 'table', items: [], columns: ['期间', '净收入', '达成率'],
      rows: [['{{r2.period}}', '{{r2.netRevenue}}', '{{r2.attainmentRate}}']],
    }],
  })
  assert.deepEqual((await service.finishedWorkflow).validationFailures, { topic_evidence_field: 1 })
})

test('only permits citing unshown topic evidence after retrieving it in a batch', { timeout: 12_000 }, async t => {
  const report = { ...topicReport, sections: [{ ...topicReport.sections[0],
    items: [...topicReport.sections[0].items, '次日预算差额为 {{r57.budgetGap}}。'],
  }] }
  const submit = tool('submit_topic_conclusion', report)
  const replies = [
    submit,
    tool('lookup_verified_rows', { queries: ['2026-11-28', '2026-11-29'].map(period => ({
      unit: '日度经营', dataset: '日报', period, channel: '直营门店', order: 'natural',
    })) }),
    submit,
    tool('complete_task', { candidate: 'v2', checks: ['使用了日度证据中的渠道和预算差额。'] }),
  ]
  const service = await startService(t, (payload, turn) => {
    if (turn === 1) {
      assert.deepEqual(payload.tools.map(item => item.function.name), ['lookup_verified_rows', 'submit_topic_conclusion', 'complete_task'])
      assert.deepEqual(JSON.parse(messageText(payload.messages.at(-1))).datasets[0].rows, [topicTotal, topicLatest, topicDetail])
    }
    if (turn === 2) assert.match(lastToolFeedback(payload), /需要其他依据时先查询/)
    if (turn === 3) {
      const lookup = JSON.parse(lastToolFeedback(payload))
      assert.deepEqual(lookup.results.map(result => result.matchingRows), [1, 1])
      assert.deepEqual(lookup.results.map(result => result.rows.map(item => item.row)), [[topicTarget], [topicSecondTarget]])
    }
    if (turn === 4) assert.match(lastToolFeedback(payload), /候选结果 v2/)
    return replies[turn - 1]
  })
  const response = await service.run('topic-conclusion', { ...topicInput, topicDesign: '对比两个期间的预算差额。' })
  assert.equal(response.status, 200)
  assert.deepEqual(await response.json(), report)
  assert.equal(service.turns.length, replies.length)
})

// Confirming an advisory candidate and exhausting its revision budget both
// return checked cards with notes. An invalid replacement cannot erase them.
test('delivers a usable polish with outstanding advice on confirmation or at the revision limit', { timeout: 12_000 }, async t => {
  const empty = tool('submit_optimization', { summary: [], logicCards: [], styleCards: [], changes: [], conflicts: [] })
  const replies = [plan, missingStyle, review('v1'), plan, missingStyle, missingStyle, empty]
  const service = await startService(t, (payload, turn) => {
    if ([3, 6, 7].includes(turn)) assert.match(lastToolFeedback(payload), /可交付.*complete_task/s)
    return replies[turn - 1]
  })
  for (let i = 0; i < 2; i++) {
    const response = await service.run('optimize', optimizationInput)
    assert.equal(response.status, 200)
    const result = await response.json()
    assert.deepEqual(result.logicCards, optimization.logicCards)
    assert.equal(result.styleCards[0].instruction, optimizationInput.drafts.style[0].instruction)
    assert.deepEqual(result.conflicts, [])
    assert.match(result.validationNotes[0], /已保留草稿原文/)
  }
  const workflows = await service.workflowLogs(2)
  assert.deepEqual(workflows.map(w => [w.status, w.rejected]), [['completed', 0], ['completed', 1]])
  assert.equal(service.turns.length, replies.length)
})

test('stops after exhausting submissions without a usable optimization', { timeout: 12_000 }, async t => {
  const empty = tool('submit_optimization', { summary: [], logicCards: [], styleCards: [], changes: [], conflicts: [] })
  const service = await startService(t, (_payload, turn) => turn === 1 ? plan : empty)
  const requestId = 'req-0123456789abcdef'
  const response = await service.run('optimize', optimizationInput, undefined, requestId)
  assert.equal(response.status, 502)
  assert.deepEqual(await response.json(), { error: 'model_output_invalid' })
  assert.equal(service.turns.length, 4)
  const workflow = await service.finishedWorkflow
  assert.equal(workflow.requestId, requestId)
  assert.equal(workflow.status, 'validation_limit')
  assert.deepEqual(workflow.validationFailures, { optimization_empty: 3 })
  assert.doesNotMatch(JSON.stringify(workflow), /priority|未关闭|工单/)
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

test('stops at the model-turn limit when the model keeps replying without tools', { timeout: 12_000 }, async t => {
  const service = await startService(t, (payload, turn) => {
    if (turn > 1) assert.match(messageText(payload.messages.at(-1)), /请继续当前任务并调用 plan_task/)
    return '可以继续。'
  })
  const response = await service.run('optimize', optimizationInput, undefined, 'invalid request id')
  assert.equal(response.status, 502)
  assert.deepEqual(await response.json(), { error: 'model_run_failed' })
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

test('executes a published package without calling the model', { timeout: 12_000 }, async t => {
  const service = await startService(t, () => assert.fail('published execution called the model'))
  const source = 'input => ({ datasets: [{ id: input.datasets[0].id, views: ["overview"], gapColors: false, groups: [] }] })'
  const response = await service.run('execute-package', { source, dataset: { id: 'daily', grain: 'day', rows: [] } })
  assert.equal(response.status, 200)
  assert.deepEqual(await response.json(), {
    scriptSha256: createHash('sha256').update(source).digest('hex'),
    datasets: [{ id: 'daily', views: ['overview'], gapColors: false, groups: [] }],
  })
  assert.equal(service.turns.length, 0)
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

const packageInput = {
  datasets: [
    { id: 'daily', grain: 'day', rule: { note: 'daily rule' } },
    { id: 'monthly', grain: 'month', rule: { note: 'monthly rule' } },
  ],
}
const packageSource = packagePrompt.slice(packagePrompt.indexOf('\n(input) =>') + 1)
const wrongPackageSource = packageSource.replace('(group.actual - group.budget).toString()', 'group.actual.toString()')

test('authors each fixed Oracle budget contract from its schema and replays its pinned script', { timeout: 12_000 }, async t => {
  const daily = { id: 'daily', grain: 'day', rule: { presentation: { gapColors: true, views: ['channels', 'overview', 'largestGaps'] } } }
  const monthly = { id: 'monthly', grain: 'month', rule: { presentation: { views: ['periods', 'trend'], gapColors: false } } }
  const request = { datasets: [monthly, daily] }
  const service = await startService(t, (payload, turn) => {
    const { datasets: [contract] } = JSON.parse(messageText(payload.messages.find(m => m.role === 'user')))
    assert.equal(contract.fieldProfile.actualCents.numericText, 1)
    assert.equal(contract.sampleRows, undefined)
    if (turn % 3 === 1) return plan
    if (turn % 3 === 2) {
      const { views, gapColors } = contract.rule.presentation
      const source = `({datasets:[d]})=>({datasets:[{id:d.id,views:${JSON.stringify(views)},gapColors:${gapColors},groups:budgetGroups(d.rows)}]})`
      return tool('register_scripts', { scripts: [{ datasetId: contract.id, source }] })
    }
    return tool('complete_task', { candidate: 'v1', checks: ['已复核预算口径。'] })
  })
  for (const [i, contract] of request.datasets.entries()) {
    const generated = await service.run('generate-package', { datasets: [{ ...contract, sampleRows: [{ actualCents: '12345' }] }] })
    assert.equal(generated.status, 200)
    const { scripts: [{ datasetId, source }] } = await generated.json()
    assert.equal(datasetId, contract.id)
    assert.match(source, /const budgetGroups=/)
    const { grain, rule: { presentation } } = request.datasets[i]
    const period = grain === 'month' ? '2026-11' : '2026-11-28'
    const rows = [
      { period, channel: '甲', actualCents: '90071992547409935', budgetCents: '0', through: '' },
      { period, channel: '乙', actualCents: '1', budgetCents: '-32', through: '2026-11-28' },
    ]
    const execution = await service.run('execute-package', { source, dataset: { id: 'another-id', grain, rows } })
    assert.equal(execution.status, 200)
    const replay = await execution.json()
    assert.equal(replay.scriptSha256, createHash('sha256').update(source).digest('hex'))
    const [out] = replay.datasets
    assert.equal(out.id, 'another-id')
    assert.equal(out.gapColors, presentation.gapColors)
    assert.deepEqual(out.views, presentation.views)
    assert.equal(out.groups.length, 4)
    assert.equal(out.groups.find(g => !g.period).gapCents, '90071992547409968')
    assert.equal(out.groups.find(g => g.channel === '甲').attainmentBps, null)
    assert.equal(out.groups.find(g => g.channel === '乙').attainmentBps, '-313')
  }
  assert.equal(service.turns.length, 6)
})

test('keeps unrecognized package instructions on the agent path without discarding fields', { timeout: 12_000 }, async t => {
  let sent
  const service = await startService(t, (payload, _turn, response) => {
    assert.deepEqual(JSON.parse(messageText(payload.messages.find(message => message.role === 'user'))), sent)
    response.writeHead(401, { 'Content-Type': 'application/json' }).end(JSON.stringify({ error: { message: 'test' } }))
  })
  const presentation = { views: ['overview'], gapColors: false }
  const dataset = { id: 'd', grain: 'day', rule: { presentation } }
  const cases = [
    { datasets: [dataset], instructions: '独立核对每条退货' },
    { datasets: [dataset], correction: '额外核对原有规则' },
    { datasets: [{ ...dataset, requirement: '只统计指定渠道' }] },
    { datasets: [{ ...dataset, rule: { presentation, filter: '剔除退货' } }] },
    { datasets: [{ ...dataset, rule: { presentation: { ...presentation, rounding: 'truncate' } } }] },
    ...[{}, { views: [], gapColors: true }, { views: ['channels', 'channels'], gapColors: true },
      { views: ['unrecognized'], gapColors: false }, { views: ['channels'], gapColors: 'false' }].map(p =>
      ({ datasets: [{ ...dataset, rule: { presentation: p } }] })),
  ]
  for (sent of cases) {
    const response = await service.run('generate-package', sent)
    assert.equal(response.status, 502)
    assert.deepEqual(await response.json(), { error: 'model_provider_rejected' })
  }
  assert.equal(service.turns.length, cases.length)
})

test('requires the agent to author both the fixed and open scripts in a mixed package', { timeout: 12_000 }, async t => {
  const pending = { id: 'open', grain: 'day', rule: { note: '旧版契约，展示规则由发布代理生成' } }
  const fixed = { id: 'fixed', grain: 'month', rule: { presentation: { views: ['trend'], gapColors: true } } }
  const service = await startService(t, (payload, turn) => {
    assert.deepEqual(JSON.parse(messageText(payload.messages.find(message => message.role === 'user'))).datasets, [pending, fixed])
    if (turn === 1) return plan
    if (turn === 2) return tool('register_scripts', { scripts: [{ datasetId: pending.id, source: packageSource }, { datasetId: fixed.id, source: budgetPackageSource(fixed.rule.presentation) }] })
    return tool('complete_task', { candidate: 'v1', checks: ['已复核合成样本。'] })
  })
  const response = await service.run('generate-package', { datasets: [pending, fixed] })
  assert.equal(response.status, 200)
  const { scripts } = await response.json()
  assert.deepEqual(scripts.map(script => script.datasetId), ['open', 'fixed'])
  assert.equal(scripts[0].source, packageSource)
  assert.notEqual(scripts[1].source, packageSource)
  assert.equal(service.turns.length, 3)
})

test('delegates independent package scripts and repairs a worker candidate before assembly', { timeout: 12_000 }, async t => {
  const workerTurns = new Map()
  let coordinatorTurns = 0
  const service = await startService(t, payload => {
    const { datasets, step } = JSON.parse(messageText(payload.messages.find(message => message.role === 'user')))
    if (datasets.length === 1) {
      const [dataset] = datasets
      assert.deepEqual(dataset, packageInput.datasets.find(item => item.id === dataset.id))
      assert.equal(step, dataset.id === 'daily' ? '编写日度脚本' : '编写月度脚本')
      assert.ok(!JSON.stringify(payload).includes(dataset.id === 'daily' ? 'monthly rule' : 'daily rule'))
      const next = (workerTurns.get(dataset.id) ?? 0) + 1
      workerTurns.set(dataset.id, next)
      if (next === 2) assert.match(lastToolFeedback(payload), /金额或达成率未通过复算/)
      const source = dataset.id === 'monthly' && next === 1 ? wrongPackageSource : packageSource
      return tool('register_scripts', { scripts: [{ datasetId: dataset.id, source }] })
    }
    coordinatorTurns++
    if (coordinatorTurns === 1) return tool('plan_task', { steps: ['编写日度脚本', '编写月度脚本', '复核并组装发布结果'] })
    if (coordinatorTurns === 2) return tool('assign_tasks', { assignments: [
      { taskId: 'dataset-1', step: 1 }, { taskId: 'dataset-2', step: 2 },
    ] })
    if (coordinatorTurns === 3) {
      const feedback = lastToolFeedback(payload)
      assert.match(feedback, /daily/)
      assert.match(feedback, /monthly/)
      assert.doesNotMatch(feedback, /const groups/)
      return tool('register_scripts', { scripts: [] })
    }
    return tool('complete_task', { candidate: 'v1', checks: ['日度和月度脚本均已独立预检。'] })
  })
  const response = await service.run('generate-package', packageInput, undefined, undefined, undefined,
    scopeHeaders('rule-publish', publishSession))
  assert.equal(response.status, 200)
  assert.deepEqual(await response.json(), { scripts: packageInput.datasets.map(({ id }) => ({ datasetId: id, source: packageSource })) })
  assert.equal(coordinatorTurns, 4)
  assert.equal(workerTurns.get('daily'), 1)
  assert.equal(workerTurns.get('monthly'), 2)
  const logs = await service.workflowLogs(3)
  assert.ok(logs.every(workflow => workflow.agent === 'rule-publish' && workflow.sessionId === publishSession))
  const workers = logs.filter(workflow => workflow.operation === 'generate-package-worker')
  assert.ok(workers.every(workflow => /^pi_[a-f0-9]{64}$/.test(workflow.workerSessionId)))
  assert.equal(new Set([publishSession, ...workers.map(workflow => workflow.workerSessionId)]).size, 3)
  assert.equal(logs.find(workflow => workflow.operation === 'generate-package').workerSessionId, undefined)
})

test('retains a checked package script while repairing a different dataset in the same request', { timeout: 12_000 }, async t => {
  const service = await startService(t, (payload, turn) => {
    if (turn === 1) return plan
    if (turn === 2) return tool('register_scripts', { scripts: [
      { datasetId: 'monthly', source: wrongPackageSource }, { datasetId: 'daily', source: packageSource },
    ] })
    if (turn === 3) {
      assert.match(lastToolFeedback(payload), /monthly.*预检未通过/)
      return tool('register_scripts', { scripts: [{ datasetId: 'monthly', source: packageSource }] })
    }
    return tool('complete_task', { candidate: 'v2', checks: ['已复核修订脚本和保留的日度脚本。'] })
  })
  const response = await service.run('generate-package', packageInput)
  assert.equal(response.status, 200)
  assert.deepEqual(await response.json(), { scripts: packageInput.datasets.map(({ id }) => ({ datasetId: id, source: packageSource })) })
  assert.equal(service.turns.length, 4)
})

test('requires a fresh submission when a replacement script fails package preflight', { timeout: 12_000 }, async t => {
  const input = { datasets: [packageInput.datasets[0]] }
  const submit = source => tool('register_scripts', { scripts: [{ datasetId: 'daily', source }] })
  const service = await startService(t, (payload, turn) => {
    if (turn === 1) return plan
    if (turn === 2) return submit(packageSource)
    if (turn === 3) return submit(wrongPackageSource)
    assert.match(lastToolFeedback(payload), /daily.*预检未通过/)
    return tool('register_scripts', { scripts: [] })
  })
  const response = await service.run('generate-package', input)
  assert.equal(response.status, 502)
  assert.deepEqual(await response.json(), { error: 'model_output_invalid' })
  assert.equal(service.turns.length, 4)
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
  const actions = [
    tool('plan_task',{steps:['核对接口字段','计算跨页合计']}),
    tool('run_data_script',{script:'()=>({state:0,records:[]})',checks,cardinality:'aggregate-or-other'}),
    tool('inspect_data',{dataset:'d1'}),
    tool('plan_task',{steps:['排查空值','按全局累计值完成汇总']}),
    tool('run_data_script',{script,checks,cardinality:'aggregate-or-other'}),
    tool('complete_task',{candidate:'v2',checks:['分块和空值均已验证']}),
  ]
  const service = await startService(t, (_payload, turn) => actions[turn-1])
  const response = await service.run('generate-analysis',{specification:{stage:'process-data',design:'金额合计'},rows:[{amount:'9',name:'private-example'}, {amount:null}]})
  assert.equal(response.status,200)
  const {source} = await response.json()
  assert.ok(source.startsWith('/*rulehub:batch-v1*/'))
  const { executeSandbox } = await import('../dist/calculation.js')
  const compatible = await executeSandbox(source,{rows:[{amount:'20'},{amount:'22'}]},new AbortController().signal,true,true)
  assert.deepEqual(compatible,{records:[{total:42}],conclusions:[]})
  const logs = await service.workflowLogs(1)
  assert.equal(logs[0].rejected,1)
  assert.ok(service.turns.some(turn => JSON.stringify(turn.messages).includes('差异字段') || JSON.stringify(turn.messages).includes('预期 1 行')))
  assert.ok(service.turns.every(turn=>!JSON.stringify(turn.messages).includes('private-example')))
  const replay = await service.run('execute-analysis',{source,rows:[{amount:'20'},{amount:'22'},{amount:null}]})
  assert.deepEqual((await replay.json()).records,[{total:42}])
})

test('a processed conclusion reads both complete datasets and resolves references past the model examples', async t => {
  const source = '({datasets})=>{const picks=datasets.map(d=>({dataset:d.id,row:d.rows.length}));return {title:"比较",sections:[{heading:"结果",layout:"table",columns:["来源","指标"],rows:datasets.map(d=>[d.name,String(d.rows.at(-1).value)])}],references:picks,tones:{"/sections/0/rows/1/1":"emphasis"}}}'
  const actions = [tool('plan_task',{steps:['核对两套口径']}),tool('run_conclusion',{script:source.replace('/rows/1/1','/rows/9/1')}),tool('run_conclusion',{script:source}),tool('complete_task',{candidate:'v2',checks:['核对来源行号和样式位置']})]
  const service = await startService(t, (_payload,turn)=>actions[turn-1])
  const datasets = ['A','B'].map((name,i)=>({id:'d'+(i+1),datasetId:name,name,unit:'比较',rule:{},rows:[{value:1},{value:2},{value:i?'late-b':'late-a'}]}))
  const resp = await service.run('processed-conclusion',{title:'比较',design:'列出末项',datasets})
  assert.equal(resp.status,200)
  const report = await resp.json()
  assert.deepEqual(report.sections[0].rows,[['A','late-a'],['B','late-b']])
  assert.deepEqual(report.references,[{dataset:'d1',row:3},{dataset:'d2',row:3}])
  assert.ok(!JSON.stringify(service.turns[0].messages).includes('late-a'))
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
