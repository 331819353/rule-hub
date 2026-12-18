import { writeFileSync } from 'node:fs'
import { expect, test, type Page } from '@playwright/test'

/**
 * 智能体任务的中断与恢复：使用旅程测试已创建的单元，只操作页面。
 * RULEHUB_RESILIENCE_UNIT 为单元名称，结果写入 RULEHUB_JOURNEY_OUT。
 */
const unit = process.env.RULEHUB_RESILIENCE_UNIT ?? ''
const out = process.env.RULEHUB_JOURNEY_OUT ?? ''
test.skip(!unit || !out, '设置 RULEHUB_RESILIENCE_UNIT 与 RULEHUB_JOURNEY_OUT 后运行')
test.setTimeout(400_000)

const running = (page: Page) => page.getByRole('button', { name: '正在编排…' })
const phase = (page: Page) => page.getByRole('region', { name: '效果预览进度' })
const stamp = async (page: Page) => (await page.getByText(/^(历史预览 · )?生成于/).first().innerText()).replace('历史预览 · ', '')

test('编排中编辑、离开、断网与停止都不丢失任务或误报', async ({ page, context }) => {
  const notes: Record<string, unknown> = {}
  await page.goto('/')
  await page.getByRole('link', { name: '本地用户登录' }).click()
  await page.goto('/scenes')
  await page.getByRole('link', { name: unit, exact: true }).click()
  await page.getByRole('link', { name: '规则配置' }).click()
  await expect(page.getByText(/生成于/).first()).toBeVisible({ timeout: 20_000 })
  const url = page.url()

  // 一、编排中改标签（触发自动保存）、离开到其他页面、断网数秒，任务仍应完成并交付新结果。
  await page.getByRole('button', { name: '重新编排' }).click()
  await expect(running(page)).toBeVisible()
  await page.getByRole('link', { name: '基本信息' }).click()
  await page.getByRole('textbox', { name: '标签' }).fill('韧性' + Date.now() % 10_000)
  await page.keyboard.press('Enter')
  await expect(page.getByText('已保存')).toBeVisible({ timeout: 15_000 })
  await page.getByRole('link', { name: '数据集目录' }).first().click()
  await expect(page.getByRole('heading', { name: '数据集目录' })).toBeVisible()
  await page.goto(url)
  await expect(running(page), '回到页面应接回进度').toBeVisible({ timeout: 15_000 })
  await page.screenshot({ path: out + '/韧性-接回.png' })
  await context.setOffline(true)
  await page.waitForTimeout(3000)
  await context.setOffline(false)
  await expect(running(page)).toBeHidden({ timeout: 180_000 })
  await expect(phase(page), '完成后不应停留在失败状态').toBeHidden()
  notes.completed = await stamp(page)
  await expect(page.getByRole('article', { name: '综合结论' })).toBeVisible()
  await page.screenshot({ path: out + '/韧性-完成.png' })

  // 二、停止：给出明确说明，原有结果保留，执行记录不计为失败。
  await page.getByRole('button', { name: '重新编排' }).click()
  await expect(phase(page)).toBeVisible()
  await page.waitForTimeout(4000)
  await phase(page).getByRole('button', { name: '停止' }).click()
  await expect(page.getByText('已停止，本次没有生成新的结果。').first()).toBeVisible({ timeout: 15_000 })
  await page.screenshot({ path: out + '/韧性-停止.png' })
  await page.reload()
  await expect(page.getByRole('article', { name: '综合结论' })).toBeVisible({ timeout: 20_000 })
  notes.afterStop = await stamp(page)
  expect(notes.afterStop).toBe(notes.completed)
  await page.goto('/runs')
  const row = page.getByRole('row').filter({ hasText: unit }).first()
  await expect(row).toContainText('已停止')
  notes.run = await row.innerText()
  writeFileSync(out + '/韧性.json', JSON.stringify(notes, null, 2))
})
