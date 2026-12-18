import { expect, type Locator, type Page } from '@playwright/test'

/**
 * 规则草稿的 e2e 操作：草稿列表每条规则一行，点击一行在对话框中修改，新建也在对话框中填写，
 * 确认后才写回列表。kind 为「逻辑」或「样式」。
 */
type Kind = '逻辑' | '样式'

/** 草稿列表中各行显示的规则内容，按优先级顺序。 */
export function ruleDraftTexts(scope: Page | Locator, kind: Kind = '逻辑') {
  return scope.getByRole('list', { name: kind + '规则草稿列表', exact: true }).locator('.rule-draft-text')
}

/** 打开第 n 条（从 1 开始）规则草稿的对话框并返回该对话框。 */
export async function openRuleDraft(page: Page, n: number, kind: Kind = '逻辑') {
  await page.getByRole('button', { name: '编辑' + kind + '规则草稿 ' + n, exact: true }).click()
  const dialog = page.getByRole('dialog', { name: kind + '规则草稿 ' + n, exact: true })
  await expect(dialog).toBeVisible()
  return dialog
}

/** 修改第 n 条规则草稿的内容并确认。 */
export async function editRuleDraft(page: Page, n: number, text: string, kind: Kind = '逻辑') {
  const dialog = await openRuleDraft(page, n, kind)
  await dialog.getByRole('textbox', { name: kind + '规则草稿 ' + n, exact: true }).fill(text)
  await dialog.getByRole('button', { name: '确定', exact: true }).click()
  await expect(dialog).toBeHidden()
}

/** 打开「添加规则草稿」对话框并填写内容，返回对话框以便继续设置数据集；不点击添加。 */
export async function startRuleDraft(page: Page, text: string, kind: Kind = '逻辑') {
  await page.getByRole('button', { name: '添加' + kind + '规则草稿', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: '添加' + kind + '规则草稿', exact: true })
  await dialog.getByRole('textbox').first().fill(text)
  return dialog
}

/** 新建一条规则草稿并确认添加。 */
export async function addRuleDraft(page: Page, text: string, kind: Kind = '逻辑') {
  const dialog = await startRuleDraft(page, text, kind)
  await dialog.getByRole('button', { name: '添加', exact: true }).click()
  await expect(dialog).toBeHidden()
}
