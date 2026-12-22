import { expect, test } from '@playwright/test'

/** 仅复用本地管理员的正常会话。读取已授权的页面，不发布、不提交表单、不替换后端数据。 */
test.beforeEach(async ({ page, baseURL }) => {
  if (baseURL !== 'http://127.0.0.1:18080') throw new Error('仅对当前本机验收实例运行界面回归')
  const response = await page.request.get('/api/v1/admin/auth/login?account=primary&returnTo=%2Fapi%2Fv1%2Fadmin%2Fsession')
  expect(response.ok()).toBe(true)
})

/** 暂缓真实目录请求，分别检查点击前、等待中和成功后的滚动位置、筛选与字段展开状态。 */
test('刷新数据源列表时保持桌面和手机的阅读位置', async ({ page }) => {
  await page.emulateMedia({reducedMotion:'reduce'})
  await page.goto('/sources')
  await page.locator('main a[href$="/sources/rulehub_v3_mysql"]').first().click()
  const table = page.getByRole('region', {name:'数据库数据集列表'})
  const refresh = page.getByRole('button', {name:'刷新列表'})
  const search = page.getByRole('searchbox', {name:'筛选数据集'})
  await search.fill('mock_data')
  // 只展开已读到字段的一行，刷新后应保持展开。
  await table.locator('tr', {hasText:/\d+ 个字段/}).first().getByRole('button', {name:/^展开 .+ 字段详情$/}).click()
  const rows = await table.locator('tbody tr').count()
  const request = '**/sources/rulehub_v3_mysql/datasets*'
  for (const [width,height] of [[1366,768],[390,844]]) {
    await page.setViewportSize({width,height})
    // 等待 React 完成桌面侧栏与手机抽屉的切换，避免把顶栏换行引起的滚动计入刷新。
    await expect(page.locator('#workspace-navigation')).toHaveJSProperty('inert', width === 390)
    await refresh.evaluate(el=>el.scrollIntoView({block:'center'}))
    const before = await page.evaluate(()=>window.scrollY)
    expect(before).toBeGreaterThan(0)
    // 等待和完成后都检查，防止先滚回顶端、再强制滚回原位的闪跳。
    const checkPosition = async () => {
      expect(Math.abs(await page.evaluate(()=>window.scrollY) - before)).toBeLessThanOrEqual(1)
      await expect(search).toHaveValue('mock_data')
      await expect(table.locator('tbody tr')).toHaveCount(rows)
      await expect(table.getByRole('button', {name:/^收起 .+ 字段详情$/})).toBeVisible()
      await expect(refresh).toBeFocused()
    }
    let resume!: () => void
    const wait = new Promise<void>(resolve=>{resume=resolve})
    await page.route(request, async route=>{await wait; await route.continue()}, {times:1})
    const pending = page.waitForRequest(request)
    try {
      await refresh.click()
      await pending
      await expect(refresh).toHaveAttribute('aria-busy','true')
      await checkPosition()
    } finally {
      resume()
    }
    await expect(refresh).not.toHaveAttribute('aria-busy','true')
    await expect(page.getByRole('alert')).toHaveCount(0)
    await checkPosition()
  }
})

/** 只中断本次浏览器请求，验证失败时保留原列表并明确提示，重试仍从本机接口读取。 */
test('数据源刷新遇到断网可在原表格上重试', async ({ page }) => {
  await page.setViewportSize({width:1366,height:768})
  await page.goto('/sources')
  await page.locator('main a[href$="/sources/rulehub_v3_mysql"]').first().click()
  const table = page.getByRole('region', {name:'数据库数据集列表'})
  const refresh = page.getByRole('button', {name:'刷新列表'})
  await expect(table).toBeVisible()
  const count = await table.locator('tbody tr').count()
  await refresh.evaluate(el=>el.scrollIntoView({block:'center'}))
  const before = await page.evaluate(()=>window.scrollY)
  await page.route('**/sources/rulehub_v3_mysql/datasets*', route=>route.abort('internetdisconnected'), {times:1})
  await refresh.click()
  await expect(page.getByText('刷新未完成，当前显示上次读取的列表。')).toBeVisible()
  await expect(table.locator('tbody tr')).toHaveCount(count)
  expect(await page.evaluate(()=>window.scrollY)).toBe(before)
  // 等待提示在原位置完成入场，防止 Playwright 为点击移动中的按钮主动滚动页面。
  await page.getByRole('alert').evaluate(async el => {
    await Promise.all(el.getAnimations().map(animation => animation.finished))
  })
  const response = page.waitForResponse('**/sources/rulehub_v3_mysql/datasets*')
  await page.getByRole('button', {name:'重试'}).click()
  expect((await response).ok()).toBe(true)
  await expect(refresh).not.toHaveAttribute('aria-busy','true')
  await expect(page.getByRole('alert')).toHaveCount(0)
  await expect(table.locator('tbody tr')).toHaveCount(count)
  expect(await page.evaluate(()=>window.scrollY)).toBe(before)
})

/** 窄屏抽屉打开时阻止焦点落入页面，关闭和尺寸变化后恢复导航。 */
test('侧栏收展、键盘关闭和抽屉焦点', async ({ page }) => {
  await page.setViewportSize({width:1440,height:900})
  await page.goto('/sources')
  const toggle = page.locator('.sidebar-toggle')
  await toggle.click()
  await expect(toggle).toHaveAttribute('aria-expanded', 'false')
  await toggle.click()
  await expect(toggle).toHaveAttribute('aria-expanded', 'true')
  await page.setViewportSize({width:390,height:844})
  const menu = page.getByRole('button', {name:'打开导航'})
  await menu.click()
  await expect(page.locator('.sidebar-open a[aria-current=page]')).toBeFocused()
  await expect(page.locator('main')).toHaveAttribute('inert', '')
  await page.keyboard.press('Escape')
  await expect(menu).toBeFocused()
  await expect(page.locator('main')).not.toHaveAttribute('inert', '')
  await menu.click()
  await page.setViewportSize({width:1280,height:800})
  await expect(toggle).toBeVisible()
  await expect(page.locator('main')).not.toHaveAttribute('inert', '')
})

/** 用实际明细核对三种可累加计数。切换图例不会改变逐行成功率、耗时或表格。 */
test('日志图例、精确数值及减少动效', async ({ page }) => {
  await page.emulateMedia({reducedMotion:'reduce'})
  await page.goto('/logs')
  const panel = page.locator('.call-overview')
  await expect(panel.locator('.chart-panel, .empty').first()).toBeVisible()
  if (await panel.locator('.empty').count()) {
    await expect(panel.locator('.management-metric')).toHaveCount(0)
    return
  }
  const rows = panel.locator('tbody tr')
  const details = await rows.allTextContents()
  for (const [index, name] of ['调用量','超时','限流'].entries()) {
    const total = await rows.evaluateAll((list, column) => list.reduce((n, row) =>
      n + Number(row.children[column].textContent), 0), [2,5,6][index])
    const toggle = panel.getByRole('button',{name,exact:true})
    await toggle.click()
    await expect(toggle).toHaveAttribute('aria-pressed','true')
    await expect(panel.locator('.animated-number').nth(index)).toHaveText(total.toLocaleString('zh-CN'))
    expect(await panel.locator('.series-value').evaluateAll(list => list.reduce((n, el) =>
      n + Number(el.textContent?.replace(/[, 次]/g,'')), 0))).toBe(total)
    expect(await rows.allTextContents()).toEqual(details)
  }
  await expect(panel.locator('[data-frame]')).toHaveCount(0)
  expect(await panel.evaluate(el=>el.getAnimations({subtree:true}).length)).toBe(0)
})

/** 以真实算子库逐行检查卡片边缘，跨行高度独立。允许至多一个布局像素的舍入差。 */
test('算子库在八种宽度逐行等高且没有页面横向滚动', async ({ page }) => {
  await page.emulateMedia({reducedMotion:'reduce'})
  await page.goto('/operators')
  const cards = page.locator('.operator-grid .hub-tile')
  await expect(cards.first()).toBeVisible()
  for (const [width,height] of [[1920,1080],[1680,1050],[1440,900],[1366,768],[1280,800],[1024,768],[768,1024],[390,844]]) {
    await page.setViewportSize({width,height})
    const aligned = await cards.evaluateAll(list=>{
      const rows = new Map<number,number>()
      return document.documentElement.scrollWidth <= innerWidth + 1 && list.every(card=>{
        const box = card.getBoundingClientRect()
        const y = Math.round(box.top)
        if (!rows.has(y)) rows.set(y, box.bottom)
        return Math.abs(box.bottom - rows.get(y)!) <= 1
      })
    })
    expect(aligned, width+'px 的卡片').toBe(true)
  }
})

test.describe('编辑视图', () => {
  test.use({ storageState: { cookies: [], origins: [] }, viewport: { width: 1440, height: 900 } })

  /** 默认编辑占满宽度，切换视图保留当前输入，重新打开时沿用「并排」但不停留在「预览」。 */
  test('编辑默认占满宽度，切换并排与预览保留编辑现场', async ({ page }) => {
    await page.goto('/topics/new')
    const editor = page.getByRole('region', { name: '主题编辑' })
    const preview = page.getByRole('complementary', { name: '效果预览' })
    const views = page.getByRole('group', { name: '编辑视图' })
    const pick = (name: string) => views.getByRole('button', { name, exact: true }).click()
    const width = async (target: typeof editor) => (await target.boundingBox())!.width
    // 只填描述：主题填写名称后会自动保存并创建，这里不留下数据。
    const field = page.getByRole('textbox', { name: '描述', exact: true }).first()
    await field.fill('未保存的编辑内容')
    await expect(preview).toBeHidden()
    const full = await width(editor)
    expect(full).toBeGreaterThan(1000)

    await pick('并排')
    await expect(preview).toBeVisible()
    expect(Math.abs(await width(editor) - await width(preview))).toBeLessThanOrEqual(1)
    await pick('预览')
    await expect(editor).toBeHidden()
    expect(await width(preview)).toBeCloseTo(full, 0)
    // 只看预览时点击页签回到编辑内容。
    await page.getByRole('link', { name: '基本信息', exact: true }).click()
    await expect(editor).toBeVisible()
    await expect(preview).toBeHidden()
    await expect(field).toHaveValue('未保存的编辑内容')

    // 宽度不足时不提供并排，恢复后还原原来的选择。
    await pick('并排')
    await page.setViewportSize({ width: 1024, height: 768 })
    await expect(views.getByRole('button')).toHaveText(['编辑', '预览'])
    await expect(preview).toBeHidden()
    await page.setViewportSize({ width: 1440, height: 900 })
    await expect(preview).toBeVisible()
    await pick('预览')
    page.on('dialog', dialog => void dialog.accept())
    await page.goto('/topics/new')
    await expect(views.getByRole('button', { name: '并排' })).toHaveAttribute('aria-pressed', 'true')
  })

  /** 六种宽度下编辑与预览都不产生页面横向滚动，页签与视图切换互不重叠。 */
  test('编辑页在各种宽度没有横向滚动', async ({ page }) => {
    await page.emulateMedia({ reducedMotion: 'reduce' })
    await page.goto('/topics/new')
    const views = page.getByRole('group', { name: '编辑视图' })
    for (const width of [1920, 1440, 1280, 1024, 768, 390]) {
      await page.setViewportSize({ width, height: 844 })
      // 视图选项随内容区宽度增减，等按钮更新后再逐个点击。
      await expect(views.getByRole('button')).toHaveText(width >= 1280 ? ['编辑', '并排', '预览'] : ['编辑', '预览'])
      for (const button of await views.getByRole('button').all()) {
        await button.click()
        expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 1), width + 'px').toBe(true)
      }
      const [tabs, group] = await Promise.all([page.getByRole('navigation', { name: '分析主题页签' }).boundingBox(), views.boundingBox()])
      expect(tabs!.x + tabs!.width <= group!.x + 1 || tabs!.y + tabs!.height <= group!.y + 1, width + 'px 的页签与视图切换').toBe(true)
    }
  })
})

/** 从真实数据源数量观察中间帧。生产 CSS 可能以秒表示毫秒变量，两种写法都应完成插值并保留可访问的原值。 */
test('数字动画在生产构建保留中间帧与最终精度', async ({ page }) => {
  await page.emulateMedia({reducedMotion:'no-preference'})
  await page.addInitScript(() => {
    const frames = new Set<string>()
    const observer = new MutationObserver(changes => {
      for (const change of changes) {
        const el = change.target as HTMLElement
        if (!el.closest('.management-metric') || !el.dataset.frame) continue
        frames.add(el.dataset.frame)
        document.documentElement.dataset.sampleCount = String(frames.size)
      }
    })
    observer.observe(document, {subtree:true, attributes:true, attributeFilter:['data-frame']})
  })
  await page.goto('/sources')
  const total = page.locator('.management-metric').first().locator('.animated-number')
  await expect(total).toBeVisible()
  const sourceCount = await page.getByRole('region',{name:'数据源列表'}).locator('tbody tr').count()
  if (!sourceCount) return
  await expect.poll(() => page.evaluate(() => Number(document.documentElement.dataset.sampleCount || 0))).toBeGreaterThan(1)
  await expect(total).not.toHaveAttribute('data-frame', /.+/)
  await expect(total).toHaveText(sourceCount.toLocaleString('zh-CN'))
})
