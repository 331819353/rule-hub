import { expect, test } from '@playwright/test'

const source = 'search_demo'
const tables = [
  ...Array.from({ length: 60 }, (_, i) => ({ schema: 'dw', table: 'dim_other_' + i, name: '其他维度 ' + i })),
  { schema: 'dw', table: 'ads_store_sales', name: '门店销售' },
  { schema: 'ods', table: 'store_sales_raw', name: '门店销售' },
].map(t => ({ ...t, tableId: '', sourceId: source, sourceName: '搜索示例', connectorType: 'mysql' }))

/** 登录真实实例，只替换来源与对象清单，使选项数量固定；全程不写入数据。 */
test.beforeEach(async ({ page, baseURL }) => {
  if (baseURL !== 'http://127.0.0.1:18080') throw new Error('请指定当前本地 Rule Hub 实例')
  await page.request.get('/api/v1/admin/auth/login?account=primary&returnTo=%2Fapi%2Fv1%2Fadmin%2Fsession')
  await page.route(/\/sources(\/search_demo\/datasets)?(\?|$)/, async route => {
    const url = new URL(route.request().url())
    if (!url.pathname.startsWith('/api/')) return route.continue()
    const items = url.pathname.endsWith('/datasets') ? tables
      : [{ sourceId: source, name: '搜索示例', connectorType: 'mysql', status: 'active' }]
    await route.fulfill({ json: { data: { items } } })
  })
  await page.goto('/datasets?new=base')
  await page.getByRole('combobox', { name: '数据源', exact: true }).selectOption(source)
})

test('来源对象可按业务名称或表名搜索，并用键盘选中', async ({ page }) => {
  const input = page.getByRole('combobox', { name: '物理表、视图或接口' })
  const options = page.getByRole('option').filter({ visible: true }).and(page.locator('.search-select-panel [role=option]'))
  await input.click()
  await expect(options).toHaveCount(tables.length + 1)
  await input.fill('门店销售')
  await expect(options).toHaveCount(2)
  // 名称相同时靠表名区分；大小写与关键词顺序不影响结果。
  await input.fill('SALES dw')
  await expect(options).toHaveCount(1)
  await expect(options).toContainText('dw.ads_store_sales')
  await input.fill('门店销售')
  await input.press('ArrowDown')
  await input.press('Enter')
  await expect(options).toHaveCount(0)
  await expect(input).toHaveValue('门店销售')
  await expect(input).toHaveAttribute('title', 'ods.store_sales_raw')
  await expect(page.getByRole('button', { name: '加载字段' })).toBeVisible()
})

test('无匹配时给出提示，离开或按 Escape 恢复原选择，可重新清空', async ({ page }) => {
  const input = page.getByRole('combobox', { name: '物理表、视图或接口' })
  const panel = page.locator('.search-select-panel')
  await input.fill('ads_store')
  await panel.getByRole('option').click()
  await input.fill('不存在')
  await expect(panel).toContainText('没有匹配')
  await input.press('Enter')
  await input.press('Escape')
  await expect(input).toHaveValue('门店销售')
  await input.fill('不存在')
  await input.press('Tab')
  await expect(panel).toHaveCount(0)
  await expect(input).toHaveValue('门店销售')
  // 重新展开后直接输入会替换原名称，点击与方向键两种展开方式一致。
  for (const reopen of [() => input.click(), () => input.press('ArrowDown')]) {
    await reopen()
    await page.keyboard.type('其他维度 5')
    await expect(input).toHaveValue('其他维度 5')
    await expect(panel.getByRole('option')).toHaveCount(15)
    await input.press('Escape')
  }
  await input.click()
  await panel.getByRole('option', { name: '选择来源对象' }).click()
  await expect(input).toHaveValue('')
  await expect(page.getByRole('button', { name: '加载字段' })).toHaveCount(0)
})

test('手机宽度下列表不撑宽页面', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 })
  await page.getByRole('combobox', { name: '物理表、视图或接口' }).click()
  await expect(page.locator('.search-select-panel')).toBeVisible()
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 1)).toBe(true)
})

/** 使用实例中已有的数据集，只选择上游，不保存。 */
test('定制时可按编码搜索上游数据集并带出字段', async ({ page }) => {
  await page.goto('/datasets?new=filtered')
  const input = page.getByRole('combobox', { name: '上游数据集' })
  const options = page.locator('.search-select-panel').getByRole('option')
  await input.click()
  const all = await options.count()
  test.skip(all < 3, '本机可用数据集不足')
  const [name, detail] = (await options.nth(1).innerText()).split('\n')
  await input.fill(detail)
  await expect(options.first()).toContainText(detail)
  expect(await options.count()).toBeLessThan(all)
  await options.first().click()
  // 收起后仍显示版本号，同名的不同修订可以分辨。
  expect(name).toMatch(/ · v\d+$/)
  await expect(input).toHaveValue(name)
  await expect(page.getByRole('heading', { name: '业务字段' })).toBeVisible()
})
