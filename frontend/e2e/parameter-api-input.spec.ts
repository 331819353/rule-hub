import { randomUUID } from 'node:crypto'
import { once } from 'node:events'
import { createServer } from 'node:http'
import { type AddressInfo } from 'node:net'
import { expect, test as base, type Page } from '@playwright/test'

// An interface dataset is laid out by controllable parameter: the author adds an
// input first, then attaches parameters of the parameter library under it. Several
// parameters on one input are sent as a single comma-joined value, so the list is
// stored on the dataset. The local upstream echoes the query it actually receives.
const inputRows = ['/paracollections', '/area']
const test = base.extend<{ upstream: string }>({
  upstream: async ({}, use) => {
    const server = createServer((request, response) => {
      const values = new URL(request.url!, 'http://localhost').searchParams.getAll('area')
      response.writeHead(200, { 'Content-Type': 'application/json' })
      response.end(JSON.stringify([{ id: 1, received: values.join('|') }]))
    })
    server.listen(0, '127.0.0.1')
    await once(server, 'listening')
    try { await use('http://127.0.0.1:' + (server.address() as AddressInfo).port) }
    finally { server.closeAllConnections(); await new Promise<void>(resolve => server.close(() => resolve())) }
  },
})

test('接口数据集的可控参数可挂多个统一参数并按顺序拼接', async ({ page, baseURL, upstream }) => {
  await page.goto('/api/v1/admin/auth/login?account=primary&returnTo=%2F')
  const { data: { csrfToken, contentScope } } = await (await page.request.get('/api/v1/admin/session')).json()
  const admin = '/api/v1/admin/records/' + contentScope
  const headers = { Origin: baseURL!, 'X-CSRF-Token': csrfToken }
  // Create and publish through the management API used by the editor.
  async function post(path: string, data: unknown, status = 201) {
    const response = await page.request.post(path, { headers: { ...headers, 'Idempotency-Key': randomUUID() }, data })
    expect(response.status(), response.ok() ? undefined : await response.text()).toBe(status)
    return (await response.json()).data
  }
  const { sourceId } = await post(admin + '/sources', { name: '参数回显', connectorType: 'api', baseUrl: upstream,
    authType: 'none', queryParams: new URLSearchParams({ area: 'default', paracollections: '', year: '2026',
      region: JSON.stringify({ province: '', city: '' }) }).toString() })
  const tables = (await (await page.request.get(admin + '/result-tables')).json()).data.items
  const { tableId, fields } = tables.find((item: { sourceId: string }) => item.sourceId === sourceId)
  const assets: Record<string, string> = {}
  for (const [code, name, type] of [['year', '年', 'integer'], ['subject', '科目', 'string'], ['quarter', '季度', 'integer'],
    ['currency', '币种', 'string'], ['consolidatedOperatingRegionCode', '海外经营区域', 'string']]) {
    const created = await post(admin + '/parameter-assets', { code, name, type, description: name + '查询条件' })
    assets[code] = created.parameterId
  }
  // This declaration will receive its binding through the dataset's API input.
  const subject = { parameterId: assets.subject, bindings: [] }
  const { code } = await post(admin + '/scenes', { config: {
    name: '可控参数布局回归',
    datasets: [{ datasetId: 'api', sourceId, tableId }],
    unifiedParameterBindings: [subject],
  } })

  // Older table metadata can omit the connector type and list fewer inputs than the saved connection.
  await page.route('**/result-tables*', async route => {
    const items = (await (await route.fetch()).json()).data.items
      .map((item: { tableId: string }) => item.tableId === tableId ? { ...item, connectorType: undefined, queryInputs: inputRows } : item)
    await route.fulfill({ json: { data: { items, truncated: false } } })
  })

  await page.goto('/workspaces/' + contentScope + '/scenes/' + code + '?tab=parameters')
  const card = dataset(page, /数据集 1/)
  await expect(card.getByText('此数据集尚未添加可控参数。', { exact: true })).toBeVisible()
  await expect(card.getByText('0 个可控参数', { exact: true })).toBeVisible()
  // Every fixed query parameter is selectable, including the nested ones and the ones
  // the result table does not report.
  await card.getByRole('button', { name: '添加可控参数' }).click()
  const offered = await card.getByRole('combobox', { name: / 可控参数 1$/ }).locator('option').allTextContents()
  expect(offered).toEqual(['area', 'paracollections', 'region', 'region › city', 'region › province', 'year'])
  await card.getByRole('button', { name: /^移除数据集 1 .*可控参数 1$/ }).click()

  // One controllable parameter takes several unified parameters, in that order.
  await card.getByRole('button', { name: '添加可控参数' }).click()
  const row = card.getByRole('group', { name: /可控参数 1$/ })
  await expect(row.getByRole('combobox', { name: / 可控参数 1$/ })).toHaveValue('/area')
  const addParameter = row.getByRole('button', { name: / 可控参数 1 添加统一参数$/ })
  const picker = page.getByRole('dialog', { name: '为 area 添加统一参数' })
  await addParameter.click()
  await picker.getByRole('checkbox', { name: '季度（quarter）' }).check()
  await picker.getByRole('button', { name: '取消' }).click()
  await addParameter.click()
  await picker.getByRole('checkbox', { name: '年（year）' }).check()
  await picker.getByRole('checkbox', { name: '科目（subject）' }).check()
  await picker.getByRole('button', { name: '添加所选参数（2）' }).click()
  await expect(row.getByText('年（year）', { exact: true })).toBeVisible()
  await expect(row.getByText('科目（subject）', { exact: true })).toBeVisible()
  await addParameter.click()
  await expect(picker.getByRole('checkbox', { name: '年（year）' })).toHaveCount(0)
  await picker.getByRole('checkbox', { name: '季度（quarter）' }).check()
  await picker.getByRole('button', { name: '添加所选参数（1）' }).click()
  await expect(row.getByText('该可控参数将按此顺序以英文逗号拼接成一个值下发。', { exact: true })).toBeVisible()

  // Reproduce a five-link input in the split preview, then resize the same draft down to a phone.
  await addParameter.click()
  await picker.getByRole('checkbox', { name: '币种（currency）' }).check()
  await picker.getByRole('checkbox', { name: '海外经营区域（consolidatedOperatingRegionCode）' }).check()
  await picker.getByRole('button', { name: '添加所选参数（2）' }).click()
  const selector = row.getByRole('combobox')
  const removeInput = row.getByRole('button', { name: /^移除数据集 1 .*可控参数 1$/ })
  for (const width of [1728, 1440, 1280, 1120, 390, 320]) {
    await page.setViewportSize({ width, height: 800 })
    const bounds = (await row.boundingBox())!
    const input = (await selector.boundingBox())!
    const remove = (await removeInput.boundingBox())!
    expect([remove.y, remove.height]).toEqual([input.y, input.height])
    const gap = remove.x - input.x - input.width
    expect(gap).toBeGreaterThan(0)
    expect(gap).toBeLessThanOrEqual(16)
    expect((await addParameter.boundingBox())!.height).toBe(input.height)
    // Names may wrap, but their text must stay clear of the status and the removal control.
    const fits = await row.getByRole('listitem').evaluateAll(items => items.every(item => {
      const name = item.querySelector('span')!
      const status = item.querySelector('.badge')!.getBoundingClientRect()
      const button = item.querySelector('button')!.getBoundingClientRect()
      const range = document.createRange()
      range.selectNodeContents(name)
      return [...range.getClientRects()].every(line => line.right <= button.left &&
        (line.right <= status.left || line.bottom <= status.top || line.top >= status.bottom))
    }))
    expect(fits, width + 'px 的关联参数').toBe(true)
    for (const control of await row.locator('select, button').all()) {
      const box = (await control.boundingBox())!
      expect(box.x).toBeGreaterThanOrEqual(bounds.x - 1)
      expect(box.x + box.width).toBeLessThanOrEqual(bounds.x + bounds.width + 1)
      expect(box.width).toBeGreaterThanOrEqual(32)
    }
  }
  await row.getByRole('button', { name: /移除统一参数 币种/ }).click()
  await row.getByRole('button', { name: /移除统一参数 海外经营区域/ }).click()

  await page.getByRole('button', { name: '保存', exact: true }).click()
  await expect(page.getByText('已保存。', { exact: true })).toBeVisible()
  await page.reload()
  await expect(row.getByRole('listitem').locator('span:first-child')).toHaveText(['年（year）', '科目（subject）', '季度（quarter）'])
  await expect(card.getByText('1 个可控参数', { exact: true })).toBeVisible()
  await expect(page.getByText('部分统一参数尚未关联任何数据集。', { exact: true })).toHaveCount(0)
  const { data: saved } = await (await page.request.get(admin + '/scenes/' + code)).json()
  expect(saved.config.datasets[0].apiInputParams).toEqual([
    { input: '/area', parameterIds: [assets.year, assets.subject, assets.quarter] },
  ])
  expect(saved.config.unifiedParameterBindings).toEqual([subject])

  // Removing one parameter keeps the other on the same input.
  await card.getByRole('button', { name: /移除统一参数 年（year）/ }).click()
  await expect(card.getByRole('button', { name: /移除统一参数 年（year）/ })).toHaveCount(0)
  await expect(card.getByRole('button', { name: /移除统一参数 科目（subject）/ })).toBeVisible()
  await card.getByRole('button', { name: /移除统一参数 季度（quarter）/ }).click()
  await expect(card.getByText('该可控参数将按此顺序以英文逗号拼接成一个值下发。', { exact: true })).toHaveCount(0)

  // Use the persisted three-member binding for release, docs, discovery and execution.
  const publish = (path: string, draftRevision: number) => post(admin + path + '/publish', {
    draftRevision, expectedCurrentVersion: null, changeNote: '可控参数契约回归' }, 200)
  const scene = await publish('/scenes/' + code, saved.draftRevision)
  const topic = await post(admin + '/topics', { config: { name: '可控参数接口文档', sections: [
    { sectionCode: 'main', title: '参数回显', sceneCode: code, sceneVersion: scene.currentVersion },
  ] } })
  await page.goto('/workspaces/' + contentScope + '/topics/' + topic.code + '?tab=outputs')
  const preview = page.getByRole('form', { name: '预览检索条件' })
  for (const name of ['year', 'subject', 'quarter']) await expect(preview.locator('[name="' + name + '"]')).toBeVisible()
  const released = await publish('/topics/' + topic.code, topic.draftRevision)
  const service = await post(admin + '/data-services', { code: 'joined_input_data', config: { name: '可控参数查询', topicCode: topic.code,
    topicVersion: released.currentVersion, useTopicParameters: true,
    sections: [{ sectionCode: 'main', publicFieldIds: fields.map((field: { fieldId: string }) => field.fieldId) }] } })
  await publish('/data-services/' + service.code, service.draftRevision)
  await page.goto('/workspaces/' + contentScope + '/topics/' + topic.code + '?tab=api-document')
  const parameters = page.getByRole('table').filter({ has: page.getByRole('columnheader', { name: '必填' }) })
  await expect(parameters.getByRole('rowheader')).toHaveText(['year', 'subject', 'quarter'])
  await expect(page.getByText('year → subject → quarter', { exact: true })).toBeVisible()
  await expect(parameters.getByRole('row').filter({ has: page.getByRole('rowheader', { name: 'subject' }) }))
    .toContainText('科目查询条件')
  expect(JSON.parse(await page.locator('.topic-api-example').innerText()).params).toEqual({ year: 1, subject: '<subject>', quarter: 1 })
  await page.getByRole('button', { name: '生成分享链接' }).click()
  await page.goto(await page.getByRole('textbox', { name: '分享链接' }).inputValue())
  await expect(parameters.getByRole('rowheader')).toHaveText(['year', 'subject', 'quarter'])
  const { apiKey } = await post('/api/v1/admin/api-keys', { name: '可控参数回归', topics: [{ scope: contentScope, code: topic.code }] })
  const auth = { 'X-API-Key': apiKey }
  const root = '/api/v1/topics/' + topic.code
  const contract = await (await page.request.get(root + '/data/parameters', { headers: auth })).json()
  expect(contract.parameters.map((p: { name: string }) => p.name)).toEqual(['year', 'subject', 'quarter'])
  const spec = await (await page.request.get(root + '/openapi.json', { headers: auth })).json()
  const schema = spec.paths[root + '/data'].post.requestBody.content['application/json'].schema.properties.params
  expect(schema.properties.subject).toMatchObject({ title: '科目', description: '科目查询条件' })
  for (const [params, expected] of [[{ quarter: 3, subject: '销售', year: 2026 }, '2026,销售,3'],
    [{ quarter: 3, year: 2026 }, '2026,3'], [{}, 'default']] as const) {
    const response = await page.request.post(root + '/data', { headers: auth, data: { params } })
    expect(response.status(), await response.text()).toBe(200)
    expect((await response.json()).sections[0].rows[0].data.received).toBe(expected)
  }
})

function dataset(page: Page, name: string | RegExp) {
  return page.locator('section.editor-item').filter({ has: page.getByRole('heading', { name }) })
}
