import { expect, test } from '@playwright/test'
import { ADMIN_EMAIL, ADMIN_PASSWORD, login, navigate, screenshot } from '../helpers/ui'
import { sql } from '../helpers/db'
import { seed } from '../helpers/seed'
import { openGroupEdit, saveGroupDialog } from '../helpers/v07-ui'

const ZH = 'zh-CN' as const

test('V07-UI-06 分组页面：Codex 固定账号模型清单保存后重载仍在', async ({ page }, testInfo) => {
  const s = await seed({ prefix: 'v07man', platform: 'openai' })
  await login(page, ADMIN_EMAIL, ADMIN_PASSWORD, ZH)
  await navigate(page, '/admin/groups')
  const dialog = await openGroupEdit(page, s.group.name)

  const toggle = dialog.getByTestId('codex-manifest-toggle')
  await toggle.scrollIntoViewIfNeeded()
  const toggleClass = (await toggle.getAttribute('class')) || ''
  if (!toggleClass.includes('bg-primary-500')) {
    await toggle.click()
  }
  await expect(toggle).toHaveClass(/bg-primary-500/)

  const search = dialog.getByTestId('codex-manifest-search')
  await search.fill(s.account.name)
  const dropdown = dialog.getByTestId('codex-manifest-dropdown')
  await expect(dropdown).toBeVisible()
  await dropdown.locator('button').filter({ hasText: s.account.name }).first().click()
  await expect(dialog.getByTestId('codex-manifest-selected-tags')).toContainText(s.account.name)

  await screenshot(page, testInfo, 'v07-ui-06-manifest-before-save')
  await saveGroupDialog(page, dialog, s.group.id)

  const stored = sql(
    `select (codex_models_manifest_config->>'enabled') || '~' || (codex_models_manifest_config->'account_ids'->>0) from groups where id=${s.group.id}`,
  )
  expect(stored).toBe(`true~${s.account.id}`)

  await page.reload()
  await expect(page.locator('main')).toBeVisible()
  const reopened = await openGroupEdit(page, s.group.name)
  await expect(reopened.getByTestId('codex-manifest-toggle')).toHaveClass(/bg-primary-500/)
  await expect(reopened.getByTestId('codex-manifest-selected-tags')).toContainText(s.account.name)
  await screenshot(page, testInfo, 'v07-ui-06-manifest-after-reload')
})

test('V07-UI-07 分组页面：图像按张计费与 OpenAI 搜索按次价格保存后重载仍在', async ({ page }, testInfo) => {
  const s = await seed({ prefix: 'v07img', platform: 'openai' })
  await login(page, ADMIN_EMAIL, ADMIN_PASSWORD, ZH)
  await navigate(page, '/admin/groups')
  const dialog = await openGroupEdit(page, s.group.name)

  // Enabling image generation is what reveals the per-image billing control.
  const allow = dialog.locator('label').filter({ hasText: '允许当前分组生图' }).locator('input')
  await allow.scrollIntoViewIfNeeded()
  if (!(await allow.isChecked())) await allow.check()
  await expect(allow).toBeChecked()

  const billing = dialog.locator('[data-testid="edit-image-count-billing"]')
  await billing.scrollIntoViewIfNeeded()
  const billingInput = dialog.locator('#edit-image-count-billing-input')
  if (!(await billingInput.isChecked())) await billingInput.check()
  await expect(billingInput).toBeChecked()

  const webSearch = dialog.locator('#edit-group-web-search-price')
  await webSearch.scrollIntoViewIfNeeded()
  await webSearch.fill('0.005')

  await screenshot(page, testInfo, 'v07-ui-07-pricing-before-save')
  await saveGroupDialog(page, dialog, s.group.id)

  const stored = sql(
    `select image_count_billing || '~' || trim_scale(web_search_price_per_call)::text || '~' || allow_image_generation from groups where id=${s.group.id}`,
  )
  expect(stored).toBe('true~0.005~true')

  await page.reload()
  await expect(page.locator('main')).toBeVisible()
  const reopened = await openGroupEdit(page, s.group.name)
  await expect(reopened.locator('#edit-image-count-billing-input')).toBeChecked()
  await expect(reopened.locator('#edit-group-web-search-price')).toHaveValue('0.005')
  await screenshot(page, testInfo, 'v07-ui-07-pricing-after-reload')
})

test('V07-UI-08 分组页面：复制分组继承推理/定价策略并重置固定账号清单', async ({ page }, testInfo) => {
  const s = await seed({
    prefix: 'v07dup',
    platform: 'openai',
    group: {
      max_reasoning_effort: 'high',
      max_reasoning_effort_over_limit: 'deny',
      force_openai_fast: true,
      free_openai_fast: true,
      web_search_price_per_call: '0.005',
      allow_image_generation: true,
      image_count_billing: true,
    },
  })
  await login(page, ADMIN_EMAIL, ADMIN_PASSWORD, ZH)
  await navigate(page, '/admin/groups')

  // Turn on the pinned-account manifest through the edit dialog so the copy
  // path has something to reset.
  const dialog = await openGroupEdit(page, s.group.name)
  await dialog.getByTestId('codex-manifest-toggle').click()
  await dialog.getByTestId('codex-manifest-search').fill(s.account.name)
  const dropdown = dialog.getByTestId('codex-manifest-dropdown')
  await expect(dropdown).toBeVisible()
  await dropdown.locator('button').filter({ hasText: s.account.name }).first().click()
  await saveGroupDialog(page, dialog, s.group.id)
  await expect(page.getByRole('dialog')).toHaveCount(0)

  await page.getByRole('textbox', { name: /搜索分组|Search groups/i }).fill(s.group.name)
  const row = page.locator('tr').filter({ hasText: s.group.name }).first()
  await row.scrollIntoViewIfNeeded()
  const [resp] = await Promise.all([
    page.waitForResponse(
      (r) =>
        r.request().method() === 'POST' &&
        new URL(r.url()).pathname.endsWith(`/admin/groups/${s.group.id}/duplicate`),
    ),
    row.getByTestId('group-duplicate').click(),
  ])
  expect(resp.status(), await resp.text()).toBe(200)

  const copy = sql(
    `select id || '~' || max_reasoning_effort || '~' || max_reasoning_effort_over_limit || '~' || force_openai_fast || '~' || free_openai_fast || '~' || trim_scale(web_search_price_per_call)::text || '~' || image_count_billing || '~' || (codex_models_manifest_config->>'enabled') from groups where id<>${s.group.id} order by id desc limit 1`,
  )
  // The pinned-account manifest is intentionally reset: copied account ids
  // would point at memberships the new group does not have.
  expect(copy.split('~').slice(1).join('~')).toBe('high~deny~true~true~0.005~true~false')

  const copyName = sql(`select name from groups where id<>${s.group.id} order by id desc limit 1`)
  expect(copyName).toContain(s.group.name)
  await page.getByRole('textbox', { name: /搜索分组|Search groups/i }).fill(copyName)
  await expect(page.locator('tr').filter({ hasText: copyName }).first()).toBeVisible()
  await screenshot(page, testInfo, 'v07-ui-08-duplicated-group')
})
