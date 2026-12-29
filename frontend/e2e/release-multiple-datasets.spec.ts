import { randomUUID } from 'node:crypto'
import { expect, test, type Page } from '@playwright/test'

type Asset = { code: string; name: string; table: { tableId: string; fields: Array<{ fieldId: string; type: string }> } }

/** 登录本机实例，由现有接口数据集派生三个临时数据集；结束时停止对外并删除，不改动已有数据集。 */
async function temporaryDatasets(page: Page, baseURL?: string) {
  if (baseURL !== 'http://127.0.0.1:18080') throw new Error('请指定当前本地 Rule Hub 实例')
  const session = (await (await page.request.get('/api/v1/admin/auth/login?account=primary&returnTo=%2Fapi%2Fv1%2Fadmin%2Fsession')).json()).data
  const api = '/api/v1/admin/records/' + session.contentScope
  const headers = { Origin: baseURL, 'X-CSRF-Token': session.csrfToken as string }
  const items = (await (await page.request.get('/api/v1/admin/catalog/datasets?limit=100')).json()).data.items as Array<{ available: boolean; editable: boolean; asset: Asset & { kind: string; fields: Array<{ id: string }> } }>
  const parent = items.find(item => item.available && item.editable && item.asset.kind === 'base' && item.asset.table.fields.some(field => field.type === 'string'))?.asset
  test.skip(!parent, '本机没有可派生的直取数据集')
  // 定制数据集必须有过滤条件。这里只核对发布，不读取数据。
  const field = parent!.table.fields.find(field => field.type === 'string')!
  const prefix = '多选发行' + randomUUID().slice(0, 8)
  const assets: Asset[] = []

  /** 逐个停止对外后删除；未发布的数据集没有可停止的版本。 */
  async function cleanup() {
    for (const { code, table } of assets) {
      const path = api + '/datasets/' + code + '/releases'
      const { currentVersion } = (await (await page.request.get(path)).json()).data
      if (currentVersion) expect.soft((await page.request.post(path + '/deactivate', { headers, data: { expectedCurrentVersion: currentVersion } })).ok()).toBe(true)
      expect.soft((await page.request.delete(api + '/datasets/' + table.tableId, { headers })).ok()).toBe(true)
    }
  }
  try {
    for (const suffix of ['甲', '乙', '丙']) {
      const response = await page.request.post(api + '/datasets', { headers, data: { spec: { kind: 'filtered', parent: parent!.table.tableId, name: prefix + suffix, description: '页面验收临时数据集', fields: parent!.fields,
        filter: { all: [{ fieldId: field.fieldId, operator: 'eq', value: '页面验收' }] } } } })
      expect(response.ok(), await response.text()).toBe(true)
      assets.push((await response.json()).data)
    }
  } catch (problem) {
    await cleanup()
    throw problem
  }
  return { api, prefix, assets, cleanup }
}

/** 从发行管理列表打开弹窗，选择数据集类别并按名称搜索。 */
async function openPicker(page: Page, prefix: string) {
  await page.goto('/service-versions?kind=dataset')
  await page.getByRole('button', { name: '新建发行版' }).click()
  const dialog = page.getByRole('dialog', { name: '新建发行版' })
  await expect(dialog.getByRole('button', { name: '确认发布' })).toBeDisabled()
  await dialog.getByRole('searchbox', { name: '搜索可发布的数据集' }).fill(prefix)
  await expect(dialog.locator('.release-dataset-choices input')).toHaveCount(3)
  return dialog
}

test('一次选择多个数据集发布，失败的保留并可重试', async ({ page, baseURL }) => {
  const { api, prefix, assets, cleanup } = await temporaryDatasets(page, baseURL)
  try {
    const dialog = await openPicker(page, prefix)
    await dialog.getByRole('button', { name: '全选' }).click()
    const items = dialog.getByRole('region', { name: '待发布的数据集' }).locator('details')
    await expect(items).toHaveCount(3)
    // 搜索只影响显示，已选的数据集不变。
    await dialog.getByRole('searchbox').fill(prefix + '甲')
    await expect(items).toHaveCount(3)
    // 各数据集的字段选择互不影响。
    const [first, second] = ['甲', '乙'].map(suffix => items.filter({ hasText: prefix + suffix }))
    await first.locator('summary').click()
    await first.getByRole('checkbox', { name: /^公开 / }).first().uncheck()
    const total = await first.getByRole('checkbox', { name: /^公开 / }).count()
    await expect(first.locator('summary')).toContainText(`公开 ${total - 1} / ${total}`)
    await expect(second.locator('summary')).toContainText(`公开 ${total} / ${total}`)
    await dialog.getByRole('textbox', { name: '变更说明' }).fill('多选验收')
    await page.setViewportSize({ width: 390, height: 844 })
    expect(await dialog.evaluate(node => node.scrollWidth <= node.clientWidth + 1)).toBe(true)
    await page.setViewportSize({ width: 1280, height: 900 })

    // 第二个数据集首次提交返回冲突：其余照常发布，失败的留下并说明原因。
    let rejected = false
    await page.route('**' + api + '/datasets/' + assets[1].code + '/releases', async route => {
      if (route.request().method() !== 'POST' || rejected) return route.continue()
      rejected = true
      await route.fulfill({ status: 409, json: { error: { code: 'VERSION_CONFLICT', message: '当前发行版已变化，请刷新后重试' } } })
    })
    await dialog.getByRole('button', { name: '确认发布 3 个' }).click()
    await expect(dialog.getByRole('status')).toContainText(new RegExp(`${prefix}[甲丙] R1、${prefix}[甲丙] R1`))
    await expect(items).toHaveCount(1)
    await expect(items).toContainText('发布失败')
    await expect(items).toContainText('当前发行版已变化')
    await dialog.getByRole('button', { name: '确认发布' }).click()
    await expect(dialog).toHaveCount(0)
    await expect(page.getByRole('status')).toContainText('已发布 3 个数据集')

    // 重新打开页面，核对每个数据集各有一个生效的发行版，字段数与所选一致。
    await page.goto('/service-versions?kind=dataset')
    await page.getByRole('searchbox', { name: '搜索数据集' }).fill(prefix)
    const rows = page.getByRole('region', { name: '数据集', exact: true }).locator('tbody tr')
    await expect(rows).toHaveCount(3)
    await expect(rows.filter({ hasText: '已开放' })).toHaveCount(3)
    for (const [index, asset] of assets.entries()) {
      await page.goto('/service-versions?kind=dataset&code=' + asset.code)
      const history = page.getByRole('region', { name: '发行历史' }).locator('tbody tr')
      await expect(history).toHaveCount(1)
      await expect(history).toContainText(`${index ? total : total - 1} 个，其中`)
      await expect(history).toContainText('多选验收')
    }
  } finally {
    await cleanup()
  }
})

test('有不能发布的数据集时须先移除，只选一个时进入详情', async ({ page, baseURL }) => {
  const { api, prefix, assets, cleanup } = await temporaryDatasets(page, baseURL)
  try {
    await page.route('**' + api + '/datasets/' + assets[1].code + '/releases', async route => {
      const response = await route.fetch()
      const json = await response.json()
      json.data.candidate.problems = ['数据集的上游来源或字段结构已变化，请重新核对并保存数据集。']
      await route.fulfill({ response, json })
    })
    const dialog = await openPicker(page, prefix)
    await dialog.getByRole('checkbox', { name: new RegExp(prefix + '甲') }).check()
    await dialog.getByRole('checkbox', { name: new RegExp(prefix + '乙') }).check()
    await expect(dialog).toContainText(`「${prefix}乙」现在不能发布`)
    const publish = dialog.getByRole('button', { name: '确认发布' })
    await expect(publish).toBeDisabled()
    await dialog.getByRole('button', { name: `移除 ${prefix}乙` }).click()
    await expect(publish).toBeEnabled()
    await publish.click()
    await expect(page).toHaveURL(new RegExp('code=' + assets[0].code))
    await expect(page.locator('main')).toContainText('对外生效 R1')
  } finally {
    await cleanup()
  }
})
