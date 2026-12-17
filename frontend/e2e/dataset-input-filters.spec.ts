import { expect, test, type Page, type Route } from '@playwright/test'
import type { SceneDataset } from '../src/SceneFields'
import type { SourceTable } from '../src/api'
import type { SceneLocalParameter } from '../src/localParameters'

const asset = { parameterId: 'param_category', code: 'category', name: '分类', type: 'string' }
const binding = { input: '/area', parameterIds: [asset.parameterId] }

// Open a saved API dataset through the regular editor. Keep draft writes in the
// fixture so reloads use the submitted document and the workspace stays untouched.
async function openScope(page: Page, loadAssets: (route: Route) => Promise<void>, extraDatasets: SceneDataset[] = [], extraTables: SourceTable[] = []) {
  const login = await page.request.get('/api/v1/admin/auth/login?account=primary&returnTo=%2Fapi%2Fv1%2Fadmin%2Fsession')
  expect(login.status()).toBe(200)
  const { data: { contentScope } } = await login.json()
  const base = '/api/v1/admin/records/' + contentScope
  const path = base + '/scenes/filter_regression'
  const table = { sourceId: 'src_api', sourceName: '接口', tableId: 'tbl_api', name: '订单', connectorType: 'api',
    queryInputs: ['/area', '/category', '/status'] }
  const dataset: SceneDataset = { datasetId: 'orders', sourceId: table.sourceId, tableId: table.tableId,
    apiInputParams: [binding], apiInputFilters: [{ input: '/category', values: [{ fixed: 'old' }] }] }
  const config: { name: string; datasets: SceneDataset[]; localParameters?: SceneLocalParameter[] } = {
    name: '订单过滤', datasets: [dataset, ...extraDatasets],
  }
  const scene = { code: 'filter_regression', draftRevision: 1, capabilities: ['scene.edit'], config }
  await page.route('**' + base + '/parameter-assets?*', loadAssets)
  await page.route('**' + base + '/result-tables?*', route => route.fulfill({ json: { data: { items: [table, ...extraTables] } } }))
  await page.route('**' + base + '/sources/src_api/query-parameters', route => route.fulfill({ json: { data: { parameters: {} } } }))
  await page.route('**' + path + '/versions?*', route => route.fulfill({ json: { data: { items: [] } } }))
  await page.route('**' + path, route => route.fulfill({ json: { data: scene } }))
  await page.route('**' + path + '/draft', route => {
    scene.config = route.request().postDataJSON().config
    scene.draftRevision++
    return route.fulfill({ json: { data: scene } })
  })
  await page.goto('/records/' + contentScope + '/scenes/filter_regression?tab=scope')
  const filters = page.getByRole('region', { name: '数据集 1的入参过滤' })
  return { filters, row: filters.getByRole('group', { name: '过滤项 1' }), scene }
}

// Exercise individual keystrokes, adjacent fixed fields and mixed values through
// save and reload, including the independent binding managed on the other tab.
test('数据范围保留独立的固定值和参数行，保存后按原顺序读回', async ({ page }) => {
  const { filters, row, scene } = await openScope(page, route => route.fulfill({ json: { data: { items: [asset] } } }))
  await expect(page.getByRole('heading', { name: '可控参数', exact: true })).toHaveCount(0)
  await expect(row.getByLabel('过滤项 1的入参').locator('option[value="/area"]')).toBeEnabled()
  await filters.getByRole('button', { name: '添加入参过滤' }).click()
  await expect(filters.getByLabel('过滤项 2的入参')).toHaveValue('/area')
  await filters.getByRole('button', { name: '移除过滤项 2', exact: true }).click()

  const first = row.getByLabel('过滤项 1 第 1 个固定值')
  await first.fill('')
  await first.pressSequentially('a, b')
  await expect(first).toHaveValue('a, b')
  await row.getByRole('button', { name: '添加固定值' }).click()
  await expect(row.getByRole('textbox')).toHaveCount(2)
  await row.getByLabel('过滤项 1 第 2 个固定值').fill('c')
  await row.getByRole('button', { name: '添加全局参数', exact: true }).click()
  await row.getByLabel('过滤项 1 第 3 个取值选择的参数').selectOption(asset.parameterId)
  await row.getByRole('button', { name: '添加固定值' }).click()
  await row.getByLabel('过滤项 1 第 4 个固定值').fill('d')
  await page.getByRole('button', { name: '保存', exact: true }).click()
  await expect(page.getByText('已保存。', { exact: true })).toBeVisible()
  expect(scene.config.datasets[0].apiInputFilters).toEqual([{ input: '/category', values: [
    { fixed: 'a' }, { fixed: 'b' }, { fixed: 'c' }, { parameterId: asset.parameterId }, { fixed: 'd' },
  ] }])
  expect(scene.config.datasets[0].apiInputParams).toEqual([binding])
  await page.reload()
  await expect(row.getByRole('textbox')).toHaveCount(4)
  await expect(row.getByLabel('过滤项 1 第 4 个取值选择的参数')).toHaveValue(asset.parameterId)
  await row.getByRole('button', { name: '移除过滤项 1 第 2 个取值' }).click()
  await expect(row.getByLabel('过滤项 1 第 2 个固定值')).toHaveValue('c')

  await page.getByRole('link', { name: '统一参数', exact: true }).click()
  const input = page.getByRole('combobox', { name: / 可控参数 1$/ })
  await expect(input).toHaveValue('/area')
  await input.selectOption('/category')
  await page.getByRole('button', { name: '保存', exact: true }).click()
  await expect(page.getByText('已保存。', { exact: true })).toBeVisible()
  expect(scene.config.datasets[0].apiInputParams).toEqual([{ input: '/category', parameterIds: [asset.parameterId] }])
  expect(scene.config.datasets[0].apiInputFilters?.[0].input).toBe('/category')
})

// Simulate a delayed request, a failure and an empty catalog before refresh returns
// an asset. Both kinds of draft row must survive every catalog state.
test('参数列表加载、失败和为空时可继续编辑，并可在原表单重试', async ({ page }) => {
  let release!: () => void
  const pending = new Promise<void>(resolve => { release = resolve })
  let attempts = 0
  const { filters, row } = await openScope(page, async route => {
    attempts++
    if (attempts === 1) {
      await pending
      return route.fulfill({ status: 503, json: { error: { code: 'CATALOG_UNAVAILABLE', message: '读取参数失败' } } })
    }
    await route.fulfill({ json: { data: { items: attempts === 2 ? [] : [asset] } } })
  })
  await expect(filters.getByText('正在读取参数列表')).toBeVisible()
  await row.getByRole('button', { name: '添加固定值' }).click()
  await row.getByLabel('过滤项 1 第 2 个固定值').fill('kept')
  await row.getByRole('button', { name: '添加全局参数', exact: true }).click()
  const selection = row.getByLabel('过滤项 1 第 3 个取值选择的参数')
  await expect(selection).toBeDisabled()
  release()
  await expect(filters.getByText('参数列表加载失败')).toBeVisible()
  await filters.getByRole('button', { name: '重试' }).click()
  await expect(filters.getByText('当前没有可选全局参数。', { exact: false })).toBeVisible()
  await expect(filters.getByRole('link', { name: '参数管理' })).toHaveAttribute('target', '_blank')
  await filters.getByRole('button', { name: '刷新参数列表' }).click()
  await selection.selectOption(asset.parameterId)
  await expect(selection).toHaveValue(asset.parameterId)
  await expect(row.getByLabel('过滤项 1 第 2 个固定值')).toHaveValue('kept')
})

// Two IDs for the same result table model two independent dataset cards. Selecting,
// moving or deleting a binding on either card must preserve the other one's draft.
test('同一资产和入参可在两个数据集复用，移动及移除只更新当前卡片', async ({ page }) => {
  const { scene } = await openScope(page, route => route.fulfill({ json: { data: { items: [asset] } } }), [
    { datasetId: 'other', name: '第二份订单', sourceId: 'src_api', tableId: 'tbl_api',
      apiInputFilters: [{ input: '/category', values: [{ fixed: 'c' }] }] },
  ])
  await page.getByRole('link', { name: '统一参数', exact: true }).click()
  const first = page.locator('section.editor-item').filter({ has: page.getByRole('heading', { name: /数据集 1/ }) })
  const second = page.locator('section.editor-item').filter({ has: page.getByRole('heading', { name: '第二份订单' }) })
  await first.getByRole('combobox', { name: / 可控参数 1$/ }).selectOption('/category')
  await second.getByRole('button', { name: '添加可控参数' }).click()
  const secondInput = second.getByRole('combobox', { name: / 可控参数 1$/ })
  await secondInput.selectOption('/category')
  await second.getByRole('button', { name: /添加统一参数$/ }).click()
  const picker = page.getByRole('dialog', { name: '为 category 添加统一参数' })
  await picker.getByRole('checkbox', { name: '分类（category）' }).check()
  await picker.getByRole('button', { name: '添加所选参数（1）' }).click()
  await page.getByRole('button', { name: '保存', exact: true }).click()
  await expect(page.getByText('已保存。', { exact: true })).toBeVisible()
  for (const dataset of scene.config.datasets) {
    expect(dataset.apiInputParams).toEqual([{ input: '/category', parameterIds: [asset.parameterId] }])
    expect(dataset.apiInputFilters?.[0].input).toBe('/category')
  }
  await page.reload()
  await expect(secondInput).toHaveValue('/category')
  await first.getByRole('button', { name: /移除统一参数 分类/ }).click()
  await expect(second.getByText('分类（category）', { exact: true })).toBeVisible()
  await page.getByRole('button', { name: '保存', exact: true }).click()
  await expect(page.getByText('已保存。', { exact: true })).toBeVisible()
  expect(scene.config.datasets[0].apiInputParams).toBeUndefined()
  expect(scene.config.datasets[1].apiInputParams).toEqual([{ input: '/category', parameterIds: [asset.parameterId] }])
})
