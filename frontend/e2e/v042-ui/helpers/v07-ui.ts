import { expect, type Locator, type Page } from '@playwright/test'

/**
 * Shared page-level helpers for the V07 suite. Everything here operates the
 * real SPA: the returned locators are live page elements, never API payloads.
 */

/**
 * One data row selected by its text. DataTable (frontend/src/components/common/DataTable.vue)
 * renders a real <tr> at desktop width and one bordered card per row below the
 * 1024px breakpoint, so a `tr`-only locator silently matches nothing on mobile.
 * Both projects must assert the same real content, hence the union.
 */
export function rowByText(page: Page, text: string | RegExp) {
  const tableRow = page.locator('tr').filter({ hasText: text })
  const card = page.locator('div.rounded-lg.border').filter({ hasText: text })
  return tableRow.or(card)
}

export async function openGroupEdit(page: Page, name: string) {
  const search = page.getByRole('textbox', { name: /搜索分组|Search groups/i })
  await search.fill(name)
  const row = rowByText(page, name)
  await row.getByRole('button', { name: /编辑|Edit/i }).first().click()
  const dialog = page.getByRole('dialog').last()
  await expect(dialog).toBeVisible()
  return dialog
}

/** The shared Select component puts the test id / aria-label on its root div. */
export async function pickOption(page: Page, root: Locator, option: string) {
  await root.scrollIntoViewIfNeeded()
  await root.locator('button.select-trigger').click()
  const list = page.locator('div[role="listbox"]').last()
  await expect(list).toBeVisible()
  await list.getByRole('option', { name: option, exact: true }).click()
  await expect(list).toBeHidden()
}

export async function saveGroupDialog(page: Page, dialog: Locator, groupID: number) {
  const [resp] = await Promise.all([
    page.waitForResponse(
      (r) =>
        r.request().method() === 'PUT' &&
        new RegExp(`/admin/groups/${groupID}$`).test(new URL(r.url()).pathname),
    ),
    dialog.getByRole('button', { name: /^更新$/ }).click(),
  ])
  expect(resp.status(), await resp.text()).toBe(200)
  await expect(dialog).toBeHidden()
}

export async function openAccountEdit(page: Page, name: string) {
  const search = page.getByPlaceholder(/Search accounts|搜索账号/i)
  await search.fill(name)
  await search.press('Enter')
  const row = rowByText(page, name)
  await row.getByRole('button', { name: /编辑|Edit/i }).first().click()
  const dialog = page.getByRole('dialog').last()
  await expect(dialog).toBeVisible()
  return dialog
}

export async function saveAccountDialog(page: Page, dialog: Locator, accountID: number) {
  const [resp] = await Promise.all([
    page.waitForResponse(
      (r) =>
        r.request().method() === 'PUT' &&
        new RegExp(`/admin/accounts/${accountID}$`).test(new URL(r.url()).pathname),
    ),
    dialog.locator('button[form="edit-account-form"]').click(),
  ])
  expect(resp.status(), await resp.text()).toBe(200)
  await expect(dialog).toBeHidden()
}

export async function saveSettings(page: Page) {
  const [resp] = await Promise.all([
    page.waitForResponse((r) => r.request().method() === 'PUT' && r.url().includes('/settings')),
    page.getByRole('button', { name: /^保存设置$/ }).click(),
  ])
  expect(resp.status(), await resp.text()).toBe(200)
}

/** The Select rendered directly under a settings label (no test id exists). */
export function selectBelowLabel(root: Locator, page: Page, label: string) {
  return root.getByText(label, { exact: true }).locator('..').locator('button.select-trigger')
}

export async function chooseFromListbox(page: Page, trigger: Locator, option: string) {
  await trigger.scrollIntoViewIfNeeded()
  await trigger.click()
  const list = page.locator('div[role="listbox"]').last()
  await expect(list).toBeVisible()
  await list.getByRole('option', { name: option, exact: true }).click()
  await expect(list).toBeHidden()
}

/**
 * Pick an option by substring. Group options carry badges (platform, rate), so
 * their accessible name is not exactly the group name.
 */
export async function chooseFromListboxContaining(page: Page, trigger: Locator, text: string) {
  await trigger.scrollIntoViewIfNeeded()
  await trigger.click()
  const list = page.locator('div[role="listbox"]').last()
  await expect(list).toBeVisible()
  await list.getByRole('option').filter({ hasText: text }).first().click()
  await expect(list).toBeHidden()
}

/** Open the account test modal through the row's 更多 / More action menu. */
export async function openAccountTest(page: Page, name: string) {
  const search = page.getByPlaceholder(/Search accounts|搜索账号/i)
  await search.fill(name)
  await search.press('Enter')
  const row = rowByText(page, name).first()
  await expect(row).toBeVisible()
  await row.scrollIntoViewIfNeeded()
  await row.getByRole('button', { name: /更多|More/ }).first().click()
  await page.getByRole('button', { name: /^测试连接$/ }).click()
  const dialog = page.getByRole('dialog').last()
  await expect(dialog).toBeVisible()
  return dialog
}
