import { expect, test } from '@playwright/test'

// Use a normal fixture session so row permissions and form controls come from the application.
test.beforeEach(async ({ page }) => {
  const login = await page.request.get('/api/v1/admin/auth/login?account=primary&returnTo=/api/v1/admin/session')
  expect(login.ok()).toBe(true)
})

// A wide table and its phone layout must expose every available action without panning.
test('数据源操作在桌面与手机上均位于记录范围内', async ({ page }) => {
  await page.goto('/sources')
  const list = page.getByRole('region', { name: '数据源列表' })
  const actions = list.locator('.management-table-actions > button')
  await expect(actions.first()).toBeVisible()
  for (const width of [1600, 1280, 900, 768, 617, 390, 320]) {
    await page.setViewportSize({ width, height: 800 })
    const inside = await list.evaluate(element => {
      const frame = element.getBoundingClientRect()
      const buttons = [...element.querySelectorAll<HTMLButtonElement>('.management-table-actions > button')]
      return buttons.filter(button => button.offsetWidth).every(button => {
        const box = button.getBoundingClientRect()
        return box.left >= frame.left && box.right <= frame.right + 1
      })
    })
    expect(inside, width + 'px 的行操作').toBe(true)
  }
})

// Validation has its own track. Scrolling a tall form must keep its submitter and cancel action reachable.
test('校验提示保留同行控件对齐，短视口弹窗操作固定', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 800 })
  await page.goto('/sources')
  await page.getByRole('button', { name: '新增数据源' }).click()
  const name = page.getByRole('textbox', { name: '数据源名称' })
  const type = page.getByRole('combobox', { name: '数据源类型' })
  await name.fill('长'.repeat(101))
  await expect(name).toHaveAttribute('aria-invalid', 'true')
  // 弹窗入场动画结束后再量位置，避免两次测量之间仍在移动。
  await page.getByRole('dialog', { name: '新增数据源' }).evaluate(el => Promise.all(el.getAnimations({ subtree: true }).map(animation => animation.finished)))
  const inputBox = (await name.boundingBox())!
  const selectBox = (await type.boundingBox())!
  expect([inputBox.y, inputBox.height]).toEqual([selectBox.y, selectBox.height])
  expect(inputBox.height).toBe(40)

  await page.setViewportSize({ width: 390, height: 460 })
  await page.goto('/parameter-assets')
  const trigger = page.getByRole('button', { name: '新增参数' })
  await trigger.click()
  const dialog = page.getByRole('dialog', { name: '新增参数' })
  const cancel = dialog.getByRole('button', { name: '取消' })
  const before = (await cancel.boundingBox())!
  const scrolled = await dialog.locator('.dialog-body').evaluate(body => {
    body.scrollTop = body.scrollHeight
    return body.scrollTop
  })
  expect(scrolled).toBeGreaterThan(0)
  expect(await cancel.boundingBox()).toEqual(before)
  expect(before.y + before.height).toBeLessThan(460)
  await page.keyboard.press('Escape')
  await expect(dialog).toBeHidden()
  await expect(trigger).toBeFocused()
})
