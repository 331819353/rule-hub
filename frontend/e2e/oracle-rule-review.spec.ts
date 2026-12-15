import { expect, test } from '@playwright/test'

/** 只读取本机验收单元。勾选后返回编辑，验证交互不产生新的发布版本。 */
for (const [profile, count, label] of [['budget', 7, '预算月报'], ['retail', 4, '门店明细']] as const) {
  test('Oracle 试点业务口径与试算 · ' + label, async ({ page, baseURL }) => {
    if (!baseURL || !['localhost', '127.0.0.1'].includes(new URL(baseURL).hostname)) {
      throw new Error('请用 RULEHUB_E2E_BASE_URL 指定已部署的本机验收实例')
    }
    test.setTimeout(160000)
    const login = await page.request.get('/api/v1/admin/auth/login?account=primary&returnTo=%2Fapi%2Fv1%2Fadmin%2Fsession')
    const { data: { contentScope } } = await login.json()
    await page.goto('/records/' + contentScope + '/rule-configurations/rulehub_v3_' + profile)
    await page.getByRole('button', { name: '发布版本', exact: true }).click()
    const dialog = page.getByRole('dialog', { name: '发布规则配置' })
    const review = dialog.getByRole('region', { name: '核对规则口径' })
    const confirm = dialog.getByRole('button', { name: '确认发布', exact: true })
    await expect(review.getByRole('article')).toHaveCount(count)
    await expect(confirm).toBeDisabled()
    if (profile === 'budget') {
      await expect(review.getByText('明确排除 年度利润趋势')).toBeVisible()
      const filter = review.getByRole('combobox', { name: /按数据集查看/ })
      await filter.selectOption('trend')
      await expect(review.getByRole('article')).toHaveCount(3)
      await expect(review.getByText('区分当月与累计')).toHaveCount(0)
      await filter.selectOption('')
    }
    const trial = review.getByRole('region', { name: '试点数据核对' })
    for (const month of ['2026-11']) {
      await trial.getByRole('combobox', { name: '月份' }).selectOption(month)
      await expect(trial.getByRole('status')).toHaveCount(0)
      await trial.getByRole('button', { name: '编制计算方案' }).click()
      const first = trial.getByRole('checkbox', { name: /同意试算/ })
      await expect(first).toBeVisible({ timeout: 125000 })
      await expect(confirm).toBeDisabled()
      await first.check()
      await trial.getByRole('button', { name: '试算并核对' }).click()
      await expect(trial.getByRole('status')).toHaveText((profile === 'budget' ? 8 : 3) + ' 项结果核对一致 · ' + label)
    }
    await page.setViewportSize({ width: 390, height: 844 })
    await expect.poll(() => dialog.evaluate(el => el.scrollWidth <= el.clientWidth)).toBe(true)
    await review.getByRole('checkbox', { name: /我已核对全部/ }).check()
    await expect(confirm).toBeEnabled()
    await dialog.getByRole('button', { name: '返回编辑', exact: true }).click()
    await expect(dialog).toBeHidden()
    await page.getByRole('button', { name: '发布版本', exact: true }).click()
    await expect(review.getByRole('checkbox', { name: /我已核对全部/ })).not.toBeChecked()
    await expect(confirm).toBeDisabled()
  })
}

/** 未授权端点时确认 HTTP 表单完整、保存与连接测试被阻止，切换协议清空私密字段。 */
test('HTTP API 连接器可配置，未开通时不会请求外部端点', async ({ page, baseURL }) => {
  if (!baseURL || !['localhost', '127.0.0.1'].includes(new URL(baseURL).hostname)) throw new Error('请指定本机验收实例')
  const login = await page.request.get('/api/v1/admin/auth/login?account=primary&returnTo=%2Fapi%2Fv1%2Fadmin%2Fsession')
  const { data } = await login.json()
  expect(data.httpApiEnabled).toBe(false)
  await page.goto('/records/' + data.contentScope + '/sources/new')
  const protocol = page.locator('select[name="connectorType"]')
  await expect(protocol).toBeVisible()
  await protocol.selectOption({ label: 'HTTP API' })
  await expect(page.locator('input[name="baseUrl"]')).toBeVisible()
  await page.locator('input[name="baseUrl"]').fill('https://example.invalid/v1')
  await expect(page.locator('select[name="authType"]')).toBeVisible()
  await expect(page.locator('input[name="recordsPath"]')).toBeVisible()
  await expect(page.getByText(/HTTP API 暂未开通外部端点/)).toBeVisible()
  await expect(page.getByRole('button', { name: '测试连接' })).toBeDisabled()
  await expect(page.getByRole('button', { name: '新增数据源', exact: true })).toBeDisabled()
  await protocol.selectOption('mysql')
  await expect(page.locator('input[name="host"]')).toHaveValue('mock-mysql')
  await protocol.selectOption('api')
  await expect(page.locator('input[name="baseUrl"]')).toHaveValue('')
})
