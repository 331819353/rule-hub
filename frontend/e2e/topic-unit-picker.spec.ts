import { randomUUID } from 'node:crypto'
import { expect, test, type Page } from '@playwright/test'
import type { PublishedResource } from '../src/ConfigFields'
import type { Resource } from '../src/api'
import { newTopicSection, publishedTopicUnits, topicSectionUnitCode } from '../src/topicUnits'

/** 规则随分析单元发布：选择器列出当前发布且未停用的单元，历史、草稿或停用状态不出现。 */
test('选择器列出当前发布且未停用的分析单元', () => {
  const unit: PublishedResource = { kind: 'scenes', code: 'bill', version: 2, status: 'current', config: { name: '账单' } }
  const other: PublishedResource = { kind: 'scenes', code: 'fee', version: 4, status: 'current', config: { name: '费用' } }
  const versions = [other, unit, { ...unit, version: 1, status: 'historical' }]
  expect(publishedTopicUnits(versions)).toEqual([other, unit])
  for (const status of ['draft', 'historical', 'retired']) expect(publishedTopicUnits([{ ...unit, status }])).toEqual([])
  expect(publishedTopicUnits([{ ...unit, disabled: true }])).toEqual([])
  expect(newTopicSection(unit)).toEqual({ title: '账单', sectionCode: 'bill', sceneCode: 'bill', sceneVersion: 0, followCurrent: true })
  expect(() => newTopicSection({ ...unit, status: 'historical' })).toThrow('分析单元')
  expect(topicSectionUnitCode({ sceneCode: 'bill', sceneVersion: 1 })).toBe('bill')
})

/** 只允许本机测试登录。用随机编码记录新建资源，清理时只删除测试自身成功创建的内容。 */
async function localContext(page: Page, baseURL?: string) {
  if (!baseURL || !['localhost', '127.0.0.1'].includes(new URL(baseURL).hostname)) throw new Error('请指定本机验收实例')
  const login = await page.request.get('/api/v1/admin/auth/login?account=primary&returnTo=%2Fapi%2Fv1%2Fadmin%2Fsession')
  const { data: { contentScope, csrfToken, haierIAMConfigured } } = await login.json()
  expect(haierIAMConfigured).toBeFalsy()
  const root = '/records/' + contentScope
  const api = '/api/v1/admin' + root
  const headers = { Origin: baseURL, 'X-CSRF-Token': csrfToken }
  const created: string[] = []

  /** 使用本机真实管理接口，避免失败的创建请求在清理阶段误删同名资源。 */
  async function create(kind: string, config: object) {
    const code = 'rulehub_check_' + randomUUID().slice(0, 12)
    const response = await page.request.post(api + '/' + kind, { headers, data: { code, config } })
    expect(response.status()).toBe(201)
    expect((await response.json()).data.code).toBe(code)
    created.unshift(api + '/' + kind + '/' + code)
    return code
  }

  /** 依赖逆序删除本次创建的测试主题或分析单元。 */
  async function cleanup() {
    for (const url of created) expect.soft((await page.request.delete(url, { headers })).status()).toBe(200)
  }
  return { root, api, headers, create, cleanup }
}

/** 已发布但没有规则的单元也可加入主题（按数据集展示授权记录数）；从未发布的单元不出现。 */
test('新增清单列出已发布单元，未发布的单元不出现', async ({ page, baseURL }) => {
  const { root, api, headers, create, cleanup } = await localContext(page, baseURL)
  const pilot = (await (await page.request.get(api + '/scenes/rulehub_v3_cross/versions/1')).json()).data.config
  expect(pilot.name).toBe('本机验收 · 跨源住院日')
  try {
    const prefix = '单元过滤回归' + randomUUID().slice(0, 8)
    const releasedUnit = await create('scenes', { name: prefix + '甲', datasets: pilot.datasets })
    const draftOnly = await create('scenes', { name: prefix + '乙', datasets: pilot.datasets })
    const release = await page.request.post(api + '/scenes/' + releasedUnit + '/publish', {
      headers: { ...headers, 'Idempotency-Key': randomUUID() },
      data: { draftRevision: 1, expectedCurrentVersion: null, changeNote: '本机新增清单回归' },
    })
    expect(release.status(), JSON.stringify((await release.json()).error)).toBe(200)
    const topic = await create('topics', { name: prefix, executionMode: 'deep', sections: [], outputs: { conclusions: false } })
    await page.goto(root + '/topics/' + topic + '?tab=sections')
    await page.getByRole('button', { name: '添加单元', exact: true }).click()
    const picker = page.getByRole('dialog', { name: '添加单元' })
    await picker.getByLabel('搜索已发布单元').fill(releasedUnit)
    await expect(picker.getByRole('checkbox', { name: '选择' + prefix + '甲' })).toBeVisible()
    await picker.getByLabel('搜索已发布单元').fill(draftOnly)
    await expect(picker.getByRole('checkbox')).toHaveCount(0)
    await picker.getByRole('button', { name: '取消' }).click()
  } finally {
    await cleanup()
  }
})

/** 同时检查多选、保存后回读、草稿预览和发布快照，避免只隐藏规则入口却丢失计算。 */
test('一个主题选择多个分析单元，按各单元发布的规则执行', async ({ page, baseURL }) => {
  // 主题结论由智能体深度分析生成，草稿与发布版本各运行一次。
  test.setTimeout(1500000)
  const { root, api, headers, create, cleanup } = await localContext(page, baseURL)
  const scenes: Resource[] = (await (await page.request.get(api + '/scenes')).json()).data.items
  const published = scenes.filter(item => item.currentVersion)
  const cross = 'rulehub_v3_cross'
  const budget = 'rulehub_v3_budget'
  const names = [cross, budget].map(code => published.find(item => item.code === code)?.name)
  const currentVersions = [cross, budget].map(code => published.find(item => item.code === code)?.currentVersion)
  expect(names).toEqual(['本机验收 · 跨源住院日', '本机验收 · 国内预算'])
  try {
    const code = await create('topics', { name: '本机验收 · 多单元编排', executionMode: 'deep', sections: [], outputs: { conclusions: false } })
    const path = api + '/topics/' + code
    await page.goto(root + '/topics/' + code + '?tab=sections')
    const open = page.getByRole('button', { name: '添加单元', exact: true })
    const picker = page.getByRole('dialog', { name: '添加单元' })
    await open.click()
    for (const name of names) await expect(picker.getByRole('checkbox', { name: '选择' + name, exact: true })).toHaveCount(1)
    await expect(picker.getByRole('combobox')).toHaveCount(0)
    await expect(picker.getByText('规则配置', { exact: true })).toHaveCount(0)
    const search = picker.getByLabel('搜索已发布单元')
    await search.fill(cross)
    await expect(picker.getByRole('checkbox')).toHaveCount(1)
    await picker.getByRole('button', { name: '全选未添加结果' }).click()
    await search.fill(budget)
    await picker.getByRole('checkbox', { name: '选择' + names[1] }).check()
    await picker.getByRole('button', { name: '添加所选单元（2）' }).click()
    const units = page.getByRole('list', { name: '已添加的分析单元' })
    await expect(units.locator(':scope > li')).toHaveCount(2)
    await expect(units.getByText(/按规则计算/)).toHaveCount(2)
    const saving = page.waitForResponse(r => r.url().endsWith(path + '/draft') && r.request().method() === 'PUT')
    expect((await saving).status()).toBe(200)
    const saved = (await (await page.request.get(path)).json()).data
    expect(saved.config.sections).toEqual([cross, budget].map((sceneCode, i) => ({
      sectionCode: sceneCode, sceneCode, sceneVersion: 0, followCurrent: true, title: names[i],
    })))
    await page.reload()
    await open.click()
    await expect(picker.getByRole('checkbox', { name: /零售门店/ })).toBeVisible()
    for (const name of names) await expect(picker.getByRole('checkbox', { name: '选择' + name, exact: true })).toHaveCount(0)
    for (const query of [cross, budget, ...names]) {
      await search.fill(query!)
      await expect(picker.getByRole('checkbox')).toHaveCount(0)
      await expect(picker.getByRole('button', { name: '全选未添加结果' })).toBeDisabled()
    }
    await picker.getByRole('button', { name: '取消' }).click()
    const preview = page.getByRole('complementary', { name: '效果预览' })
    await preview.getByRole('button', { name: /^(生成预览|按检索条件预览)$/ }).click()
    await expect(preview).toContainText(/8\.33\s*天/, { timeout: 600000 })
    await expect(preview).toContainText('完成率')
    // 数据与图形卡片页签直接读取加工结果，不重新生成结论；切回后结论仍在。
    await preview.getByRole('button', { name: '数据', exact: true }).click()
    await expect(preview.getByRole('region', { name: '加工后数据' })).toBeVisible({ timeout: 30000 })
    await preview.getByRole('button', { name: '图形卡片', exact: true }).click()
    await expect(preview.locator('.result-chart').first()).toBeVisible({ timeout: 30000 })
    await preview.getByRole('button', { name: '结论', exact: true }).click()
    await expect(preview).toContainText(/8\.33\s*天/)
    const draftRevision = saved.draftRevision
    const validation = await page.request.post(path + '/validate', { headers, data: { draftRevision } })
    const { data, error } = await validation.json()
    expect(validation.status(), JSON.stringify(error)).toBe(200)
    expect(data.dependencies).toEqual([cross, budget].map(code => ({ kind: 'scenes', code, version: 0 })))
    // 主题跟随最新版本，实际使用的单元与链路由 units 给出。
    expect([cross, budget].map(code => [data.units[code].state, data.units[code].unitVersion])).toEqual(currentVersions.map(version => ['ready', version]))
    const release = await page.request.post(path + '/publish', { headers: { ...headers, 'Idempotency-Key': randomUUID() },
      data: { draftRevision, expectedCurrentVersion: null, changeNote: '本机多单元回归' } })
    expect(release.status(), JSON.stringify((await release.json()).error)).toBe(200)
    const released = (await (await page.request.get(path + '/versions/1')).json()).data
    expect(released.config.sections).toEqual(saved.config.sections)
    const result = await page.request.post(path + '/effect-preview', { headers, data: { version: 1, params: {} }, timeout: 600000 })
    const body = await result.json()
    expect(result.status(), JSON.stringify(body.error)).toBe(200)
    expect(JSON.stringify(body.data.topicConclusion)).toMatch(/8\.33\s*天/)
    expect(JSON.stringify(body.data.topicConclusion)).toContain('完成率')
  } finally {
    await cleanup()
  }
})

/** 新建主题没有创建按钮：填写名称后自动保存并换成正式地址，正在输入的内容与焦点保留，后续编辑照常保存。 */
test('新建主题填写名称后自动保存', async ({ page, baseURL }) => {
  const { root, api, headers } = await localContext(page, baseURL)
  const code = 'rulehub_check_' + randomUUID().slice(0, 12)
  await page.goto(root + '/topics/new')
  await expect(page.getByText('填写名称后自动保存')).toBeVisible()
  await expect(page.getByRole('button', { name: '创建', exact: true })).toHaveCount(0)
  await page.getByRole('textbox', { name: '编码' }).fill(code)
  await page.getByRole('textbox', { name: '名称' }).fill('本机验收 · 自动保存')
  const description = page.getByRole('textbox', { name: '描述' })
  const created = page.waitForResponse(r => r.url().endsWith(api + '/topics') && r.request().method() === 'POST')
  await description.fill('第一段')
  try {
    expect((await created).status()).toBe(201)
    await expect(page).toHaveURL(new RegExp('/topics/' + code))
    await expect(description).toBeFocused()
    await description.pressSequentially('，第二段')
    await expect(page.getByRole('status', { name: '已保存' })).toBeVisible({ timeout: 10000 })
    expect((await (await page.request.get(api + '/topics/' + code)).json()).data.config.description).toBe('第一段，第二段')
  } finally {
    expect.soft((await page.request.delete(api + '/topics/' + code, { headers })).status()).toBe(200)
  }
})

/** 已添加的单元按单元编码去重。批量选完后移除并单独添加，无须先保存草稿，
 * 另开主题仍能选择相同单元。 */
test('同一主题隐藏已添加单元，移除后恢复可选，其他主题不受影响', async ({ page, baseURL }) => {
  const { root, api, create, cleanup } = await localContext(page, baseURL)
  const sceneCode = 'rulehub_v3_cross'
  const pilot = (await (await page.request.get(api + '/scenes/' + sceneCode + '/versions/1')).json()).data.config
  expect(pilot.name).toBe('本机验收 · 跨源住院日')
  const title = '自定义章节标题'
  const sections = [{ sectionCode: 'custom', title, sceneCode, sceneVersion: 0, followCurrent: true }]
  try {
    const code = await create('topics', { name: '本机验收 · 去重', executionMode: 'deep', sections, outputs: { conclusions: false } })
    await page.goto(root + '/topics/' + code + '?tab=sections')
    const open = page.getByRole('button', { name: '添加单元', exact: true })
    const picker = page.getByRole('dialog', { name: '添加单元' })
    const units = page.getByRole('list', { name: '已添加的分析单元' })
    await open.click()
    await expect(picker.getByRole('checkbox', { name: /国内预算/ })).toBeVisible()
    await expect(picker.getByText(pilot.name, { exact: true })).toHaveCount(0)
    await expect(picker.getByRole('button', { name: /再次添加/ })).toHaveCount(0)
    const remaining = await picker.getByRole('checkbox').count()
    await picker.getByRole('button', { name: '全选未添加结果' }).click()
    await picker.getByRole('button', { name: '添加所选单元（' + remaining + '）' }).click()
    await expect(units.locator(':scope > li')).toHaveCount(remaining + 1)
    await expect(open).toBeDisabled()
    await expect(page.getByText('当前可用的分析单元已全部添加。')).toBeVisible()
    await units.getByRole('button', { name: '移除' + title, exact: true }).click()
    await open.click()
    await expect(picker.getByRole('checkbox')).toHaveCount(1)
    await picker.getByRole('checkbox', { name: '选择' + pilot.name, exact: true }).check()
    await picker.getByRole('button', { name: '添加所选单元（1）' }).click()
    await expect(open).toBeDisabled()
    await expect(units.locator(':scope > li')).toHaveCount(remaining + 1)
    const other = await page.context().newPage()
    try {
      await other.goto(root + '/topics/new?tab=sections')
      await other.getByRole('button', { name: '添加单元', exact: true }).click()
      await expect(other.getByRole('dialog', { name: '添加单元' }).getByRole('checkbox', { name: '选择' + pilot.name })).toBeVisible()
    } finally {
      await other.close()
    }
  } finally {
    await cleanup()
  }
})

/** 可添加单元一次读取，请求数不随单元数量增加；读取失败时说明原因，重试后恢复可用。 */
test('新建主题一次读取可添加的单元，失败后可重试', async ({ page, baseURL }) => {
  const { root, api } = await localContext(page, baseURL)
  const batch: string[] = []
  const single: string[] = []
  page.on('request', request => {
    const url = new URL(request.url())
    if (url.pathname === api + '/scenes' && url.searchParams.get('view') === 'versions') batch.push(request.url())
    if (new RegExp('^' + api + '/scenes/[^/]+/versions$').test(url.pathname)) single.push(request.url())
  })
  const isBatch = (url: URL) => url.pathname === api + '/scenes' && url.searchParams.get('view') === 'versions'
  await page.route(isBatch, route => route.fulfill({ status: 503, json: { error: { code: 'SERVICE_UNAVAILABLE', message: '服务暂时不可用' } } }), { times: 1 })
  await page.goto(root + '/topics/new?tab=sections')
  const add = page.getByRole('button', { name: '添加单元', exact: true })
  await expect(page.getByText('服务暂时不可用')).toBeVisible()
  await expect(add).toBeDisabled()
  await page.getByRole('button', { name: /重试|重新加载/ }).first().click()
  await expect(add).toBeEnabled()
  await add.click()
  await expect(page.getByRole('dialog', { name: '添加单元' }).getByRole('checkbox', { name: '选择本机验收 · 跨源住院日' })).toBeVisible()
  expect(batch).toHaveLength(2)
  expect(single).toEqual([])
})
