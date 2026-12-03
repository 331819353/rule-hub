import { randomUUID } from 'node:crypto'
import { expect, test, type Page } from '@playwright/test'

// An interface dataset is laid out by controllable parameter: the author adds an
// input first, then attaches parameters of the parameter library under it. Several
// parameters on one input are sent as a single comma-joined value, so the list is
// stored on the dataset. The result table list and the saved connection parameters are
// stubbed so the editor sees an interface table without a live upstream, and the draft
// write is captured. The connection offers more fixed query parameters than the result
// table reports, which is what proves nothing is filtered out.
const inputRows = ['/paracollections', '/area']
const savedQuery = { paracollections: '', area: '', year: '2026', region: { province: '', city: '' } }

test('接口数据集的可控参数可挂多个统一参数并按顺序拼接', async ({ page, baseURL }) => {
  const fixture = JSON.parse(process.env.RULEHUB_E2E_DATA!) as { tenantId: string; tableId: string }
  await page.goto('/api/v1/admin/auth/login?account=primary&returnTo=%2F')
  const admin = '/api/v1/admin/records/' + fixture.tenantId
  const { data: { csrfToken } } = await (await page.request.get('/api/v1/admin/session')).json()
  const headers = { Origin: baseURL!, 'X-CSRF-Token': csrfToken }
  const post = (path: string, data: unknown) => page.request.post(path, {
    headers: { ...headers, 'Idempotency-Key': randomUUID() }, data })
  const tables = (await (await page.request.get(admin + '/result-tables')).json()).data.items
  const { sourceId } = tables.find((item: { tableId: string }) => item.tableId === fixture.tableId)
  const assets: Record<string, string> = {}
  for (const [code, name] of [['year', '年'], ['subject', '科目']]) {
    const created = await post(admin + '/parameter-assets', { code, name, type: 'string' })
    expect(created.status()).toBe(201)
    assets[code] = (await created.json()).data.parameterId
  }
  const scene = await post(admin + '/scenes', { config: {
    name: '可控参数布局回归',
    datasets: [{ datasetId: 'api', sourceId, tableId: fixture.tableId }],
    unifiedParameterBindings: [],
  } })
  expect(scene.status(), await scene.text()).toBe(201)
  const created = (await scene.json()).data
  const { code } = created
  const capabilities = created.capabilities as string[]

  // The dataset keeps the fixture table; only the list read reports it as an
  // interface table, which is what drives the controllable-parameter layout.
  await page.route('**/result-tables*', async route => {
    const items = (await (await route.fetch()).json()).data.items
      .map((item: { tableId: string }) => item.tableId === fixture.tableId
        ? { ...item, connectorType: 'api', kind: 'apiResult', queryInputs: inputRows } : item)
    await route.fulfill({ json: { data: { items, truncated: false } } })
  })
  await page.route('**/sources/*/query-parameters', async route => {
    await route.fulfill({ json: { data: { parameters: savedQuery } } })
  })
  let submitted: any
  await page.route('**/scenes/' + code + '/draft', async route => {
    submitted = route.request().postDataJSON()
    await route.fulfill({ json: { data: { code, draftRevision: (submitted.draftRevision ?? 1) + 1,
      config: submitted.config, capabilities } } })
  })

  await page.goto('/workspaces/' + fixture.tenantId + '/scenes/' + code + '?tab=parameters')
  const card = dataset(page, /数据集 1/)
  await expect(card.getByText('此数据集尚未添加可控参数。', { exact: true })).toBeVisible()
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
  const addParameter = row.getByRole('combobox', { name: / 可控参数 1 添加统一参数$/ })
  await addParameter.selectOption(assets.year)
  await expect(row.getByText('年（year）', { exact: true })).toBeVisible()
  await addParameter.selectOption(assets.subject)
  await expect(row.getByText('科目（subject）', { exact: true })).toBeVisible()
  await expect(row.getByText('该可控参数将按此顺序以英文逗号拼接成一个值下发。', { exact: true })).toBeVisible()

  await page.getByRole('button', { name: '保存', exact: true }).click()
  expect(submitted?.config?.datasets?.[0]?.apiInputParams).toEqual([
    { input: '/area', parameterIds: [assets.year, assets.subject] },
  ])
  // The input is described once, on the dataset, not as two parameter bindings.
  expect(submitted?.config?.unifiedParameterBindings).toEqual([])

  // Removing one parameter keeps the other on the same input.
  await card.getByRole('button', { name: /移除统一参数 年（year）/ }).click()
  await expect(card.getByRole('button', { name: /移除统一参数 年（year）/ })).toHaveCount(0)
  await expect(card.getByRole('button', { name: /移除统一参数 科目（subject）/ })).toBeVisible()
  await expect(card.getByText('该可控参数将按此顺序以英文逗号拼接成一个值下发。', { exact: true })).toHaveCount(0)
})

function dataset(page: Page, name: string | RegExp) {
  return page.locator('section.editor-item').filter({ has: page.getByRole('heading', { name }) })
}
