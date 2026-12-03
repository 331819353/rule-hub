import { randomUUID } from 'node:crypto'
import { expect, test, type Page } from '@playwright/test'

// 规则润色只在已保存的草稿修订上触发：编辑输入时不请求，点保存后按新修订润色一次。
const polished = {
  draftFingerprint: '',
  summary: '库存低时标记为复核。',
  logicCards: [{ title: '低库存复核', instruction: '当 amount 小于 7 时，标记为 复核', sourceRuleIds: ['logic_polish'] }],
  styleCards: [],
  changes: ['合并判定'],
  conflicts: [],
}

async function ruleFixture(page: Page, baseURL: string, name: string) {
  const fixture = JSON.parse(process.env.RULEHUB_E2E_DATA!) as {
    tenantId: string; tableId: string; fields: Record<string, string>
  }
  await page.goto('/api/v1/admin/auth/login?account=primary&returnTo=%2F')
  const base = '/api/v1/admin/records/' + fixture.tenantId
  const { data: { csrfToken } } = await (await page.request.get('/api/v1/admin/session')).json()
  async function admin(method: string, path: string, data?: object, status = 200) {
    const response = await page.request.fetch(base + path, {
      method, data, headers: { Origin: baseURL, 'X-CSRF-Token': csrfToken, 'Idempotency-Key': randomUUID() },
    })
    const result = await response.json()
    expect(response.status(), method + ' ' + path + ': ' + JSON.stringify(result.error)).toBe(status)
    return result.data
  }
  const sourceId = (await admin('GET', '/result-tables')).items.find(
    (item: { tableId: string }) => item.tableId === fixture.tableId).sourceId
  const unit = await admin('POST', '/scenes', { config: { name,
    datasets: [{ datasetId: 'inventory', tableId: fixture.tableId, sourceId, name: '库存样本',
      filter: { fieldId: fixture.fields.id, operator: 'gte', value: 12000 } }] } }, 201)
  await admin('POST', '/scenes/' + unit.code + '/publish', { draftRevision: unit.draftRevision, expectedCurrentVersion: null, changeNote: '润色触发基线' })
  const rules = '/rule-configurations/' + unit.code
  await admin('PUT', rules + '/draft', { draftRevision: 0, config: {
    analysisUnitCode: unit.code, analysisUnitVersion: 1, agentLogicRules: [{
      ruleId: 'logic_polish', type: 'anomaly', name: '库存复核', enabled: true, instruction: '当 amount 小于 7 时，标记为 复核',
    }],
  } })
  return { fixture, base, rules }
}

test('规则润色按字段推断数据集范围，越界时回退来源范围', async ({ page, baseURL }) => {
  const { fixture, base, rules } = await ruleFixture(page, baseURL!, '规则润色字段推断验收')
  // The draft stays unbound, so a card that states the dataset it inferred from
  // the field list is narrower than its source and is labelled for review.
  await page.route('**' + base + rules + '/rule-optimization', route => route.fulfill({
    status: 200, contentType: 'application/json', body: JSON.stringify({ data: { ...polished, summary: '',
      logicCards: [{ ...polished.logicCards[0], datasetIds: ['inventory'] }] } }),
  }))
  await page.goto('/records/' + fixture.tenantId + rules)
  const polish = page.getByRole('heading', { name: '规则润色', exact: true })
  await expect(polish).toBeVisible()
  const step = page.getByRole('listitem').filter({ hasText: '当 amount 小于 7 时，标记为 复核' }).first()
  await expect(step.getByText('绑定 库存样本')).toBeVisible()
  await expect(step.getByText('按字段推断', { exact: true })).toBeVisible()
})

test('规则润色只在保存草稿时触发', async ({ page, baseURL }) => {
  const { fixture, base, rules } = await ruleFixture(page, baseURL!, '规则润色保存触发验收')
  const polishPath = base + rules + '/rule-optimization'
  const requests: { revision: number }[] = []
  let releaseFirst!: () => void
  const firstGate = new Promise<void>(resolve => { releaseFirst = resolve })
  // 首次加载保存的草稿时润色一次；之后每次保存的润色都等待放行，便于断言顺序。
  await page.route('**' + polishPath, async route => {
    const body = route.request().postDataJSON() as { draftRevision: number }
    requests.push({ revision: body.draftRevision })
    if (requests.length > 1) await firstGate
    await route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({
      data: { ...polished, draftFingerprint: '' },
    }) })
  })

  await page.goto('/records/' + fixture.tenantId + rules)
  const instruction = page.getByRole('textbox', { name: '逻辑规则草稿 1', exact: true })
  await expect(instruction).toHaveValue('当 amount 小于 7 时，标记为 复核')
  await expect.poll(() => requests.length).toBe(1)
  await expect(page.getByRole('heading', { name: '规则润色', exact: true })).toBeVisible()

  await test.step('编辑规则不会请求润色，并提示保存后重新润色', async () => {
    await instruction.fill('当 amount 小于 5 时，标记为 复核')
    await instruction.fill('当 amount 小于 4 时，标记为 复核')
    await page.waitForTimeout(1200)
    expect(requests.map(item => item.revision)).toEqual([1])
    await expect(page.getByText('草稿已修改，保存草稿后将重新润色规则。').first()).toBeVisible()
  })

  await test.step('点保存草稿后按新修订润色一次', async () => {
    await page.getByRole('button', { name: '保存草稿', exact: true }).click()
    await expect.poll(() => requests.length).toBe(2)
    expect(requests[1].revision).toBe(2)
    releaseFirst()
    await expect(page.getByText(/已保存草稿修订 2/)).toBeVisible()
    await expect(page.getByText('库存低时标记为复核。', { exact: true })).toBeVisible()
    await expect(page.getByText('草稿已修改，保存草稿后将重新润色规则。')).toHaveCount(0)
    await page.waitForTimeout(1200)
    expect(requests).toHaveLength(2)
  })

  await test.step('语言助手的规则修改同样只在保存后润色', async () => {
    const second = page.getByRole('textbox', { name: '逻辑规则草稿 1', exact: true })
    await second.fill('当 amount 小于 3 时，标记为 复核')
    await page.waitForTimeout(1200)
    expect(requests).toHaveLength(2)
    await page.getByRole('button', { name: '保存草稿', exact: true }).click()
    await expect.poll(() => requests.length).toBe(3)
    expect(requests[2].revision).toBe(3)
    releaseFirst()
    await expect(page.getByText(/已保存草稿修订 3/)).toBeVisible()
  })
})
