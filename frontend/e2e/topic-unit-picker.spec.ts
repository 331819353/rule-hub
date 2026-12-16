import { randomUUID } from 'node:crypto'
import { expect, test, type Page } from '@playwright/test'
import type { PublishedResource } from '../src/ConfigFields'
import type { Resource } from '../src/api'
import { newTopicSection, publishedTopicUnits, topicSectionUnitCode, topicUnitRule } from '../src/topicUnits'

/** 验证只有实际绑定到当前单元版本的发布规则才有效。规则编码和版本无需与单元相同。 */
test('选择器仅提供已绑定发布规则的单元，兼容旧规则章节', () => {
  const unit: PublishedResource = { kind: 'scenes', code: 'bill', version: 2, status: 'current', config: { name: '账单' } }
  const rule: PublishedResource = { kind: 'rule-configurations', code: 'fee', version: 4, status: 'current',
    config: { analysisUnitCode: 'bill', analysisUnitVersion: 2 } }
  const versions = [rule, unit, { ...unit, version: 1, status: 'historical' }, { ...rule, version: 3, status: 'historical' }]
  expect(publishedTopicUnits(versions)).toEqual([unit])
  expect(publishedTopicUnits([unit])).toEqual([])
  for (const status of ['draft', 'historical', 'retired']) {
    expect(publishedTopicUnits([unit, { ...rule, status }])).toEqual([])
    expect(publishedTopicUnits([{ ...unit, status }, rule])).toEqual([])
  }
  expect(publishedTopicUnits([unit, { ...rule, disabled: true }])).toEqual([])
  expect(publishedTopicUnits([{ ...unit, disabled: true }, rule])).toEqual([])
  expect(publishedTopicUnits([unit, { ...rule, code: unit.code, config: { analysisUnitCode: 'other', analysisUnitVersion: 2 } }])).toEqual([])
  expect(publishedTopicUnits([unit, { ...rule, config: { analysisUnitCode: unit.code, analysisUnitVersion: 1 } }])).toEqual([])
  expect(publishedTopicUnits([...versions, { ...rule, code: 'duplicate' }])).toEqual([])
  expect(newTopicSection(unit)).toEqual({ title: '账单', sectionCode: 'bill', sceneCode: 'bill', sceneVersion: 2 })
  expect(() => newTopicSection(rule)).toThrow('分析单元')
  expect(topicSectionUnitCode(versions, { ruleConfiguration: true, sceneCode: 'fee', sceneVersion: 3 })).toBe('bill')
  expect(topicUnitRule(versions, unit)).toEqual(rule)
  expect(topicUnitRule([...versions, { ...rule, code: 'duplicate' }], unit)).toBeUndefined()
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

  /** 依赖逆序删除本次创建的测试主题、规则或分析单元。 */
  async function cleanup() {
    for (const url of created) expect.soft((await page.request.delete(url, { headers })).status()).toBe(200)
  }
  return { root, api, headers, create, cleanup }
}

/** 在已有试点数据集上发布两个单元，一个未绑定，一个仅有规则草稿。旧章节仍能回显，
 * 新增列表、搜索和批量选择都不能将它们加入主题。 */
test('无规则及仅有规则草稿的已发布单元不出现在新增清单', async ({ page, baseURL }) => {
  const { root, api, headers, create, cleanup } = await localContext(page, baseURL)
  const pilot = (await (await page.request.get(api + '/scenes/rulehub_v3_cross/versions/1')).json()).data.config
  expect(pilot.name).toBe('本机验收 · 跨源住院日')
  try {
    const prefix = '单元过滤回归' + randomUUID().slice(0, 8)
    const unbound = await create('scenes', { name: prefix + '甲', datasets: pilot.datasets })
    const draftOnly = await create('scenes', { name: prefix + '乙', datasets: pilot.datasets })
    for (const code of [unbound, draftOnly]) {
      const release = await page.request.post(api + '/scenes/' + code + '/publish', {
        headers: { ...headers, 'Idempotency-Key': randomUUID() },
        data: { draftRevision: 1, expectedCurrentVersion: null, changeNote: '本机新增清单回归' },
      })
      expect(release.status(), JSON.stringify((await release.json()).error)).toBe(200)
    }
    await create('rule-configurations', { analysisUnitCode: draftOnly, analysisUnitVersion: 1, ruleName: '未发布规则' })
    const sections = [{ sectionCode: 'legacy', sceneCode: unbound, sceneVersion: 1, title: prefix + '甲' }]
    const topic = await create('topics', { name: prefix, executionMode: 'direct', sections, outputs: { conclusions: false } })
    await page.goto(root + '/topics/' + topic + '?tab=sections')
    await expect(page.getByRole('list', { name: '已添加的分析单元' })).toContainText(prefix + '甲')
    await page.getByRole('button', { name: '添加单元', exact: true }).click()
    const picker = page.getByRole('dialog', { name: '添加单元' })
    await expect(picker.getByRole('checkbox', { name: '选择' + pilot.name })).toBeVisible()
    await expect(picker.getByText(prefix, { exact: false })).toHaveCount(0)
    await picker.getByRole('button', { name: '全选未添加结果' }).click()
    await expect(picker.getByRole('checkbox', { name: '选择' + pilot.name })).toBeChecked()
    await picker.getByRole('button', { name: '清空选择' }).click()
    for (const query of [prefix, unbound, draftOnly]) {
      await picker.getByLabel('搜索已发布单元').fill(query)
      await expect(picker.getByRole('checkbox')).toHaveCount(0)
      await expect(picker.getByRole('button', { name: '全选未添加结果' })).toBeDisabled()
      await expect(picker.getByRole('button', { name: '添加所选单元' })).toBeDisabled()
    }
    await picker.getByRole('button', { name: '取消' }).click()
    expect((await (await page.request.get(api + '/topics/' + topic)).json()).data.config.sections).toEqual(sections)
  } finally {
    await cleanup()
  }
})

/** 同时检查多选、保存后回读、草稿预览和发布快照，避免只隐藏规则入口却丢失计算。 */
test('一个主题选择多个分析单元，自动执行并固定各自的规则', async ({ page, baseURL }) => {
  const { root, api, headers, create, cleanup } = await localContext(page, baseURL)
  const scenes: Resource[] = (await (await page.request.get(api + '/scenes')).json()).data.items
  const published = scenes.filter(item => item.currentVersion)
  const cross = 'rulehub_v3_cross'
  const budget = 'rulehub_v3_budget'
  const names = [cross, budget].map(code => published.find(item => item.code === code)?.name)
  expect(names).toEqual(['本机验收 · 跨源住院日', '本机验收 · 国内预算'])
  try {
    const code = await create('topics', { name: '本机验收 · 多单元编排', executionMode: 'direct', sections: [], outputs: { conclusions: false } })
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
    await expect(units.getByText(/自动应用.*规则 v/)).toHaveCount(2)
    const saving = page.waitForResponse(r => r.url().endsWith(path + '/draft') && r.request().method() === 'PUT')
    await page.getByRole('button', { name: '保存草稿', exact: true }).click()
    expect((await saving).status()).toBe(200)
    const saved = (await (await page.request.get(path)).json()).data
    expect(saved.config.sections).toEqual([cross, budget].map((sceneCode, i) => ({
      sectionCode: sceneCode, sceneCode, sceneVersion: 1, title: names[i],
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
    await preview.getByRole('button', { name: '生成预览', exact: true }).click()
    await expect(preview).toContainText('8.33天', { timeout: 30000 })
    await expect(preview).toContainText('完成率')
    const draftRevision = saved.draftRevision
    const validation = await page.request.post(path + '/validate', { headers, data: { draftRevision } })
    const { data, error } = await validation.json()
    expect(validation.status(), JSON.stringify(error)).toBe(200)
    expect(data.dependencies).toEqual([cross, budget].flatMap((code, i) => [
      { kind: 'scenes', code, version: 1 }, { kind: 'rule-configurations', code, version: i + 1 },
    ]))
    const release = await page.request.post(path + '/publish', { headers: { ...headers, 'Idempotency-Key': randomUUID() },
      data: { draftRevision, expectedCurrentVersion: null, topicReviewDigest: data.topicReview.digest, changeNote: '本机多单元回归' } })
    expect(release.status(), JSON.stringify((await release.json()).error)).toBe(200)
    const released = (await (await page.request.get(path + '/versions/1')).json()).data
    expect(released.config.sections).toEqual(saved.config.sections.map((s: { sceneCode: string }, i: number) => ({
      ...s, boundRule: { code: s.sceneCode, version: i + 1 },
    })))
    const result = await page.request.post(path + '/effect-preview', { headers, data: { version: 1, params: {} } })
    const body = await result.json()
    expect(result.status(), JSON.stringify(body.error)).toBe(200)
    expect(JSON.stringify(body.data.topicConclusion)).toContain('8.33天')
    expect(JSON.stringify(body.data.topicConclusion)).toContain('完成率')
  } finally {
    await cleanup()
  }
})

/** 旧规则章节也按实际单元去重。批量选完后移除并单独添加，无须先保存草稿，
 * 另开主题仍能选择相同单元。 */
test('同一主题隐藏已添加单元，移除后恢复可选，其他主题不受影响', async ({ page, baseURL }) => {
  const { root, api, create, cleanup } = await localContext(page, baseURL)
  const sceneCode = 'rulehub_v3_cross'
  const pilot = (await (await page.request.get(api + '/scenes/' + sceneCode + '/versions/1')).json()).data.config
  expect(pilot.name).toBe('本机验收 · 跨源住院日')
  const title = '自定义章节标题'
  const sections = [{ sectionCode: 'custom', title, sceneCode, sceneVersion: 1, ruleConfiguration: true }]
  try {
    const code = await create('topics', { name: '本机验收 · 去重', executionMode: 'direct', sections, outputs: { conclusions: false } })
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
    await picker.getByRole('button', { name: '添加' + pilot.name, exact: true }).click()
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

/** 自定义编码的草稿也占用单元，确保新建和改绑界面与服务端检查一致。 */
test('同一单元只能创建一个规则配置，不能通过另一个草稿改绑覆盖', async ({ page, baseURL }) => {
  const { root, api, headers, create, cleanup } = await localContext(page, baseURL)
  const pilot = (await (await page.request.get(api + '/scenes/rulehub_v3_cross/versions/1')).json()).data.config
  expect(pilot.name).toBe('本机验收 · 跨源住院日')
  try {
    const a = await create('scenes', { name: '绑定测试甲', datasets: pilot.datasets })
    const b = await create('scenes', { name: '绑定测试乙', datasets: pilot.datasets })
    const rule = await create('rule-configurations', { analysisUnitCode: a, ruleName: '规则甲' })
    const other = await create('rule-configurations', { analysisUnitCode: b, ruleName: '规则乙' })
    await page.goto(root + '/rule-configurations/new?scene=' + a)
    const existing = page.getByRole('link', { name: '打开已有配置「规则甲」' })
    await expect(existing).toHaveAttribute('href', root + '/rule-configurations/' + rule)
    await expect(page.getByRole('button', { name: '创建并进入规则配置' })).toHaveCount(0)
    await existing.click()
    const select = page.getByRole('combobox', { name: '所属分析单元', exact: true })
    await expect(select).toBeEnabled()
    await expect(select).toHaveValue(a)
    await expect(select.locator('option[value="' + b + '"]')).toHaveCount(0)
    const rules = api + '/rule-configurations'
    const config = { analysisUnitCode: a, ruleName: '重复规则' }
    const duplicate = await page.request.post(rules, { headers, data: { code: 'rulehub_check_' + randomUUID(), config } })
    if (duplicate.status() === 201) await page.request.delete(rules + '/' + (await duplicate.json()).data.code, { headers })
    expect(duplicate.status()).toBe(409)
    expect((await duplicate.json()).error.code).toBe('ANALYSIS_UNIT_ALREADY_BOUND')
    const rebind = await page.request.put(rules + '/' + other + '/draft', { headers, data: { config, draftRevision: 1 } })
    expect(rebind.status()).toBe(409)
    expect((await rebind.json()).error.code).toBe('ANALYSIS_UNIT_ALREADY_BOUND')
    expect((await (await page.request.get(rules + '/' + other)).json()).data.config.analysisUnitCode).toBe(b)
  } finally {
    await cleanup()
  }
})
