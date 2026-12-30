import { randomUUID } from 'node:crypto'
import { expect, test } from '@playwright/test'
import type { SourceTable } from '../src/api'

// 定位不到元素时尽快失败，不等到整个用例超时。
test.use({ actionTimeout: 10_000 })

/**
 * 规则配置中的数据集选择：在真实实例中新建一个临时分析单元，从正常入口添加规则并切换数据集，
 * 核对分组、默认折叠、搜索、键盘操作与重新打开后的保存结果。只清理本次创建的单元。
 */
test('规则的数据集分为内置与通用两组，通用数据集默认折叠', async ({ page, baseURL }) => {
  if (!baseURL || !['localhost', '127.0.0.1'].includes(new URL(baseURL).hostname)) throw new Error('请指定本机验收实例')
  const login = await page.request.get('/api/v1/admin/auth/login?account=primary&returnTo=%2Fapi%2Fv1%2Fadmin%2Fsession')
  const { data: { contentScope, csrfToken } } = await login.json()
  const root = '/records/' + contentScope
  const api = '/api/v1/admin' + root
  const headers = { Origin: baseURL, 'X-CSRF-Token': csrfToken }
  const tables: SourceTable[] = (await (await page.request.get(api + '/result-tables')).json()).data.items
  // 名称不重复的目录数据集，保证按名称能唯一定位；第二个用来切换，第三个用来关联。
  const catalog = tables.flatMap(table => table.assetKind && table.current && table.name ? [{ ...table, name: table.name }] : [])
  const [own, other, related] = catalog.filter(table => catalog.filter(item => item.name.includes(table.name)).length === 1)
  expect(related).toBeTruthy()
  const code = 'rulehub_check_' + randomUUID().slice(0, 8)
  const dataset = { datasetId: 'ds_own', name: own.name, sourceId: own.sourceId, tableId: own.tableId }
  const created = await page.request.post(api + '/scenes', { headers, data: { code, config: { name: code, ruleMode: 'structured', datasets: [dataset] } } })
  expect(created.status()).toBe(201)
  try {
    await page.goto(root + '/scenes/' + code + '?tab=rules')
    await page.getByRole('button', { name: '添加数据集' }).click()
    await page.getByRole('button', { name: /^分类规则/ }).click()
    // 同一个数据集可以再加一条规则，两条规则的结果列都在同一份输出中，且默认列名不重复。
    await page.getByRole('button', { name: '＋ 添加规则' }).click()
    await page.getByRole('button', { name: /^分类规则/ }).click()
    await expect(page.getByRole('list', { name: '业务规则', exact: true }).locator(':scope > li')).toHaveCount(2)
    // 比较值还没有填写时就可以选择输出。
    const outputs = page.getByRole('group', { name: '输出字段' })
    await expect(outputs.getByRole('button', { name: '分类', exact: true })).toHaveAttribute('aria-pressed', 'true')
    await expect(outputs.getByRole('button', { name: '分类2', exact: true })).toHaveAttribute('aria-pressed', 'true')
    const values = page.getByRole('textbox', { name: '比较值' })
    for (const input of await values.all()) await input.fill('1')
    // 汇总与逐行之间切换时保留各条规则与已填写的比较值，两种方式都能选择输出。
    for (const mode of ['逐行判断', '汇总后判断']) {
      await page.getByRole('button', { name: mode, exact: true }).click()
      await expect(page.getByRole('list', { name: '业务规则', exact: true }).locator(':scope > li')).toHaveCount(2)
      for (const input of await values.all()) await expect(input).toHaveValue('1')
      await expect(outputs.getByRole('button', { name: '分类2', exact: true })).toHaveAttribute('aria-pressed', 'true')
    }
    // 过滤在对象之前直接可见，先筛选明细再汇总。
    await page.getByRole('button', { name: '＋ 过滤条件' }).click()
    await page.getByRole('button', { name: '移除过滤条件' }).click()
    const trigger = page.getByRole('button', { name: /^数据集 1：/ })
    const panel = page.getByRole('dialog', { name: '数据集 1', exact: true })
    const common = panel.getByRole('button', { name: /^通用数据集/ })
    const option = (name: string) => panel.locator('.dataset-picker-option').filter({ hasText: name })
    await expect(trigger).toContainText(own.name)

    // 打开时只列出内置数据集，通用数据集收起；展开后可见，重新打开恢复收起。
    await trigger.click()
    await expect(panel.getByRole('region', { name: /^分析单元内置/ }).locator('.dataset-picker-option')).toHaveCount(1)
    await expect(common).toHaveAttribute('aria-expanded', 'false')
    await expect(option(other.name)).toHaveCount(0)
    await common.click()
    await expect(option(other.name)).toBeVisible()
    await page.keyboard.press('Escape')
    await expect(panel).toBeHidden()
    await expect(trigger).toBeFocused()
    await trigger.click()
    await expect(common).toHaveAttribute('aria-expanded', 'false')

    // 搜索自动展开通用数据集；没有匹配时给出提示；回车选中第一个命中的数据集。
    const search = panel.getByRole('searchbox', { name: '搜索数据集' })
    await search.fill('不存在的数据集名称')
    await expect(panel.getByRole('status')).toContainText('没有匹配')
    await search.fill(other.name)
    await expect(option(other.name)).toBeVisible()
    await search.press('Enter')
    await expect(panel).toBeHidden()
    await expect(trigger).toContainText(other.name)

    // 关联数据集使用同一个选择面板，已被本规则使用的数据集不再列出。
    await page.locator('.rule-form summary').filter({ hasText: '更多设置' }).click()
    await page.getByRole('button', { name: /关联数据集$/ }).click()
    await page.getByRole('button', { name: /^关联的数据集：/ }).click()
    const relatedPanel = page.getByRole('dialog', { name: '关联的数据集', exact: true })
    await expect(relatedPanel.locator('.dataset-picker-option').filter({ hasText: other.name })).toHaveCount(0)
    await relatedPanel.getByRole('searchbox').fill(related.name)
    await relatedPanel.locator('.dataset-picker-option').first().click()
    await expect(page.getByRole('button', { name: /^关联的数据集：/ })).toContainText(related.name)

    // 自动保存后重新打开，选择结果保持不变。
    await expect.poll(async () => {
      const { data } = await (await page.request.get(api + '/scenes/' + code)).json()
      return JSON.stringify(data)
    }).toContain(related.tableId)
    await page.reload()
    await expect(trigger).toContainText(other.name)

    // 手机宽度下面板不超出画面。
    await page.setViewportSize({ width: 390, height: 800 })
    await trigger.click()
    await common.click()
    const box = (await panel.boundingBox())!
    expect(box.x).toBeGreaterThanOrEqual(0)
    expect(box.x + box.width).toBeLessThanOrEqual(390)
    expect(box.y + box.height).toBeLessThanOrEqual(800)
  } finally {
    await page.goto('about:blank')
    const { data } = await (await page.request.get(api + '/scenes/' + code)).json()
    const removed = await page.request.delete(api + '/scenes/' + code, { headers: { ...headers, 'If-Match': String(data?.draftRevision ?? '') } })
    expect(removed.ok(), await removed.text()).toBeTruthy()
  }
})
