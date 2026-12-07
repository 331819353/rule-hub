import assert from 'node:assert/strict'
import { once } from 'node:events'
import { createServer } from 'node:http'
import test from 'node:test'
import { McpClient, McpError, validateMcpUrl } from '../dist/mcp-client.js'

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

test('validateMcpUrl rejects invalid schemes and embedded credentials', () => {
  assert.equal(validateMcpUrl('http://127.0.0.1:8080/internal/v1/mcp/rule-config').pathname, '/internal/v1/mcp/rule-config')
  assert.throws(() => validateMcpUrl('ftp://example.com/mcp'), McpError)
  assert.throws(() => validateMcpUrl('http://user:pass@127.0.0.1/mcp'), McpError)
  assert.throws(() => validateMcpUrl('not-a-url'), McpError)
})

test('McpClient completes initialize, notifications/initialized, tools/list, and tools/call (JSON + SSE)', async t => {
  const received = []
  const server = createServer(async (req, res) => {
    assert.equal(req.headers.authorization, 'Bearer exec-secret-token')
    let raw = ''
    req.setEncoding('utf8')
    for await (const chunk of req) raw += chunk
    const rpc = JSON.parse(raw)
    received.push({ method: rpc.method, id: rpc.id, session: req.headers['mcp-session-id'] })

    if (rpc.method === 'initialize') {
      res.writeHead(200, { 'Content-Type': 'application/json', 'Mcp-Session-Id': 'sess-42' })
      res.end(JSON.stringify({
        jsonrpc: '2.0',
        id: rpc.id,
        result: { protocolVersion: '2025-03-26', serverInfo: { name: 'rulehub-mcp', version: '1.0.0' } },
      }))
      return
    }
    if (rpc.method === 'notifications/initialized') {
      res.writeHead(202)
      res.end()
      return
    }
    if (rpc.method === 'tools/list') {
      res.writeHead(200, { 'Content-Type': 'application/json' })
      res.end(JSON.stringify({
        jsonrpc: '2.0',
        id: rpc.id,
        result: {
          tools: [
            { name: 'get_unit_context', description: 'Read context' },
            { name: 'query_dataset', description: 'Query data', inputSchema: { type: 'object', properties: { dataset: { type: 'string' } }, required: ['dataset'] } },
          ],
        },
      }))
      return
    }
    if (rpc.method === 'tools/call' && rpc.params.name === 'get_unit_context') {
      res.writeHead(200, { 'Content-Type': 'application/json' })
      res.end(JSON.stringify({
        jsonrpc: '2.0',
        id: rpc.id,
        result: {
          content: [{ type: 'text', text: JSON.stringify({ title: '毛利分析' }) }],
          structuredContent: { title: '毛利分析' },
          isError: false,
        },
      }))
      return
    }
    if (rpc.method === 'tools/call' && rpc.params.name === 'query_dataset') {
      res.writeHead(200, { 'Content-Type': 'text/event-stream' })
      res.end(`event: message\ndata: ${JSON.stringify({
        jsonrpc: '2.0',
        id: rpc.id,
        result: {
          content: [{ type: 'text', text: '{"matchedRows":5}' }],
          isError: false,
        },
      })}\n\n`)
      return
    }
    res.writeHead(200, { 'Content-Type': 'application/json' })
    res.end(JSON.stringify({ jsonrpc: '2.0', id: rpc.id, error: { code: -32601, message: 'Method not found' } }))
  })
  const port = await listen(server)
  t.after(() => close(server))

  const client = new McpClient(`http://127.0.0.1:${port}/internal/v1/mcp/rule-config`, 'exec-secret-token')
  const initRes = await client.initialize()
  assert.equal(initRes.protocolVersion, '2025-03-26')

  const tools = await client.listTools()
  assert.equal(tools.length, 2)
  assert.deepEqual(tools[0].inputSchema, { type: 'object', properties: {} })
  assert.deepEqual(tools[1].inputSchema.required, ['dataset'])

  const ctxRes = await client.callTool('get_unit_context', {})
  assert.equal(ctxRes.isError, false)
  assert.deepEqual(ctxRes.structuredContent, { title: '毛利分析' })

  const queryRes = await client.callTool('query_dataset', { dataset: 'ds1' })
  assert.equal(queryRes.text, '{"matchedRows":5}')

  // Verify session id was echoed after initialize
  assert.equal(received[1].method, 'notifications/initialized')
  assert.equal(received[1].id, undefined)
  assert.equal(received[1].session, 'sess-42')
  assert.equal(received[2].session, 'sess-42')

  await assert.rejects(() => client.callTool('unknown_tool', {}), err => err instanceof McpError && err.code === -32601)
})

test('McpClient surfaces HTTP 401 status in McpError', async t => {
  const server = createServer((_req, res) => {
    res.writeHead(401, { 'Content-Type': 'application/json' })
    res.end(JSON.stringify({ error: 'unauthorized' }))
  })
  const port = await listen(server)
  t.after(() => close(server))

  const client = new McpClient(`http://127.0.0.1:${port}/mcp`, 'bad-token')
  await assert.rejects(
    () => client.initialize(),
    err => err instanceof McpError && err.status === 401,
  )
})
