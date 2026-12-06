import { expect, test } from '@playwright/test'
import { ADMIN_EMAIL, ADMIN_PASSWORD, login, navigate, screenshot } from '../helpers/ui'
import { scalar, sql } from '../helpers/db'
import { seed } from '../helpers/seed'
import { openAccountEdit, pickOption, saveAccountDialog } from '../helpers/v07-ui'

const ZH = 'zh-CN' as const

function oauthAccount(email: string) {
  return {
    type: 'oauth',
    credentials: {
      access_token: 'e2e-access',
      refresh_token: 'e2e-refresh',
      expires_at: 4102444800,
      email,
    },
  }
}

test('V07-UI-12 账号编辑：Codex 身份策略选择会话档并生成种子', async ({ page }, testInfo) => {
  const s = await seed({
    prefix: 'v07fp',
    platform: 'openai',
    accounts: [oauthAccount('fp@v07e2e.local')],
  })
  await login(page, ADMIN_EMAIL, ADMIN_PASSWORD, ZH)
  await navigate(page, '/admin/accounts')
  const dialog = await openAccountEdit(page, s.account.name)

  const select = dialog.locator('[data-testid="codex-identity-mode-select"]')
  await pickOption(page, select, '设备 + 会话')
  await screenshot(page, testInfo, 'v07-ui-12-fingerprint-before-save')
  await saveAccountDialog(page, dialog, s.account.id)

  const stored = sql(
    `select (extra->>'codex_fingerprint_mode') || '~' || (extra ? 'codex_fingerprint_seed') from accounts where id=${s.account.id}`,
  )
  expect(stored).toBe('session~true')
  expect(scalar(`select length(extra->>'codex_fingerprint_seed') from accounts where id=${s.account.id}`)).toBe('36')

  await page.reload()
  await expect(page.locator('main')).toBeVisible()
  const reopened = await openAccountEdit(page, s.account.name)
  await expect(reopened.locator('[data-testid="codex-identity-mode-select"]')).toContainText('设备 + 会话')
  await screenshot(page, testInfo, 'v07-ui-12-fingerprint-after-reload')
})

test('V07-UI-13 账号编辑：图像工具拦截、URL 回填与尺寸档位一起保存', async ({ page }, testInfo) => {
  const s = await seed({ prefix: 'v07it', platform: 'openai' })
  await login(page, ADMIN_EMAIL, ADMIN_PASSWORD, ZH)
  await navigate(page, '/admin/accounts')
  const dialog = await openAccountEdit(page, s.account.name)

  const block = dialog.getByTestId('codex-image-tool-block')
  await block.scrollIntoViewIfNeeded()
  await block.click()
  await expect(block).toHaveClass(/border-/)

  const b64 = dialog.getByTestId('openai-images-url-to-b64-json-toggle')
  await b64.scrollIntoViewIfNeeded()
  if ((await b64.getAttribute('aria-checked')) !== 'true') await b64.click()
  await expect(b64).toHaveAttribute('aria-checked', 'true')

  // Leaving only 4K allowed writes an explicit tier list to extra.
  for (const tier of ['1K', '2K']) {
    const box = dialog.getByTestId(`openai-image-size-tier-${tier}`)
    await box.scrollIntoViewIfNeeded()
    if (await box.isChecked()) await box.uncheck()
  }
  await screenshot(page, testInfo, 'v07-ui-13-image-policy-before-save')
  await saveAccountDialog(page, dialog, s.account.id)

  const stored = sql(
    `select (extra->>'codex_image_generation_explicit_tool_policy') || '~' || (extra->>'images_url_to_b64_json') || '~' || (extra->'openai_image_size_tiers')::text from accounts where id=${s.account.id}`,
  )
  expect(stored).toBe('strip~true~["4K"]')

  await page.reload()
  await expect(page.locator('main')).toBeVisible()
  const reopened = await openAccountEdit(page, s.account.name)
  await expect(reopened.getByTestId('openai-images-url-to-b64-json-toggle')).toHaveAttribute('aria-checked', 'true')
  await expect(reopened.getByTestId('openai-image-size-tier-4K')).toBeChecked()
  await expect(reopened.getByTestId('openai-image-size-tier-1K')).not.toBeChecked()
  await screenshot(page, testInfo, 'v07-ui-13-image-policy-after-reload')
})

test('V07-UI-14 批量编辑：为多个 OAuth 账号统一写入会话级身份策略', async ({ page }, testInfo) => {
  const s = await seed({
    prefix: 'v07bulk',
    platform: 'openai',
    accounts: [oauthAccount('bulk1@v07e2e.local'), oauthAccount('bulk2@v07e2e.local')],
  })
  await login(page, ADMIN_EMAIL, ADMIN_PASSWORD, ZH)
  await navigate(page, '/admin/accounts')

  const search = page.getByPlaceholder(/Search accounts|搜索账号/i)
  await search.fill(`acct-${s.suffix}`)
  await search.press('Enter')
  await expect(page.locator('tr').filter({ hasText: `acct-${s.suffix}` })).toHaveCount(2)

  await page.getByTestId('bulk-edit-filtered').click()
  const bulk = page.getByRole('dialog').last()
  await expect(bulk).toBeVisible()
  const enabled = bulk.locator('#bulk-edit-openai-codex-identity-enabled')
  await enabled.scrollIntoViewIfNeeded()
  if (!(await enabled.isChecked())) await enabled.check()
  await pickOption(page, bulk.locator('[data-testid="bulk-edit-openai-codex-identity-mode-select"]'), '设备 + 会话')
  await screenshot(page, testInfo, 'v07-ui-14-bulk-fingerprint-before-save')

  const [resp] = await Promise.all([
    page.waitForResponse(
      (r) => r.request().method() === 'POST' && new URL(r.url()).pathname.endsWith('/admin/accounts/bulk-update'),
    ),
    bulk.locator('button[form="bulk-edit-account-form"]').click(),
  ])
  expect(resp.status(), await resp.text()).toBe(200)
  await expect(bulk).toBeHidden()

  const stored = sql(
    `select count(*) || '~' || count(*) filter (where extra ? 'codex_fingerprint_seed') from accounts where id in (${s.accounts.map((a: any) => a.id).join(',')}) and extra->>'codex_fingerprint_mode'='session'`,
  )
  expect(stored).toBe('2~2')
  await screenshot(page, testInfo, 'v07-ui-14-bulk-fingerprint-after-save')
})

test('V07-UI-15 账号页：Claude OAuth 行渲染重置额度入口且未查询前不可兑换', async ({ page }, testInfo) => {
  const s = await seed({
    prefix: 'v07claude',
    platform: 'anthropic',
    accounts: [oauthAccount('claude-reset@v07e2e.local')],
  })
  await login(page, ADMIN_EMAIL, ADMIN_PASSWORD, ZH)
  await navigate(page, '/admin/accounts')

  const search = page.getByPlaceholder(/Search accounts|搜索账号/i)
  await search.fill(s.account.name)
  await search.press('Enter')
  const row = page.locator('tr').filter({ hasText: s.account.name }).first()
  await expect(row).toBeVisible()

  const count = row.getByTestId('claude-reset-count')
  const redeem = row.getByTestId('claude-reset-redeem')
  await count.scrollIntoViewIfNeeded()
  await expect(count).toBeVisible()
  await expect(redeem).toBeVisible()
  // The orange reset button only becomes usable after an operator query.
  await expect(redeem).toBeDisabled()
  await screenshot(page, testInfo, 'v07-ui-15-claude-reset-entry')
})

test('V07-UI-16 账号编辑：OpenAI OAuth 自动重置额度开关与阈值保存', async ({ page }, testInfo) => {
  const s = await seed({
    prefix: 'v07auto',
    platform: 'openai',
    accounts: [oauthAccount('autoreset@v07e2e.local')],
  })
  await login(page, ADMIN_EMAIL, ADMIN_PASSWORD, ZH)
  await navigate(page, '/admin/accounts')
  const dialog = await openAccountEdit(page, s.account.name)

  const settings = dialog.getByTestId('auto-reset-credit-settings')
  await settings.scrollIntoViewIfNeeded()
  await expect(settings).toBeVisible()
  const enabled = dialog.getByTestId('auto-reset-credit-enabled')
  if ((await enabled.getAttribute('class'))?.includes('bg-gray-200')) await enabled.click()
  await expect(enabled).toHaveClass(/bg-primary-600/)

  const fiveHour = dialog.getByTestId('auto-reset-credit-5h-threshold')
  const sevenDay = dialog.getByTestId('auto-reset-credit-7d-threshold')
  await fiveHour.fill('75')
  await sevenDay.fill('90')
  await screenshot(page, testInfo, 'v07-ui-16-auto-reset-before-save')
  await saveAccountDialog(page, dialog, s.account.id)

  const stored = sql(
    `select (extra->>'auto_reset_credit_enabled') || '~' || (extra->>'auto_reset_credit_5h_threshold') || '~' || (extra->>'auto_reset_credit_7d_threshold') from accounts where id=${s.account.id}`,
  )
  expect(stored).toBe('true~0.75~0.9')

  await page.reload()
  await expect(page.locator('main')).toBeVisible()
  const reopened = await openAccountEdit(page, s.account.name)
  await expect(reopened.getByTestId('auto-reset-credit-enabled')).toHaveClass(/bg-primary-600/)
  await expect(reopened.getByTestId('auto-reset-credit-5h-threshold')).toHaveValue('75')
  await expect(reopened.getByTestId('auto-reset-credit-7d-threshold')).toHaveValue('90')
  await screenshot(page, testInfo, 'v07-ui-16-auto-reset-after-reload')
})
