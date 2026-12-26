import { expect, test, type Locator, type Page } from '@playwright/test'
import { ADMIN_EMAIL, ADMIN_PASSWORD, login, navigate, screenshot } from '../helpers/ui'
import { gatewayOpenAITry, openaiChatBody } from '../helpers/api'
import { scenario } from '../helpers/mock'
import { scalar, sql } from '../helpers/db'
import { seed } from '../helpers/seed'
import { rowByText } from '../helpers/v07-ui'

/**
 * V07 page-level acceptance.
 *
 * Every assertion below is produced by driving the real SPA served by the real
 * backend: log in, navigate the admin/user pages, operate the control, save,
 * reload, and re-read the rendering. Data setup goes through the real admin API
 * (`seed`) and the mock upstream; nothing asserts an API response in place of
 * what an operator would see.
 */

const ZH = 'zh-CN' as const

async function openGroupEdit(page: Page, name: string) {
  await page.getByRole('textbox', { name: /搜索分组|Search groups/i }).fill(name)
  const row = rowByText(page, name)
  await row.getByRole('button', { name: /编辑|Edit/i }).first().click()
  const dialog = page.getByRole('dialog').last()
  await expect(dialog).toBeVisible()
  return dialog
}

/** The shared Select component puts the id/aria-label on its root div. */
async function pickOption(page: Page, root: Locator, option: string) {
  await root.scrollIntoViewIfNeeded()
  await root.locator('button.select-trigger').click()
  const list = page.locator('div[role="listbox"]').last()
  await expect(list).toBeVisible()
  await list.getByRole('option', { name: option, exact: true }).click()
  await expect(list).toBeHidden()
}

test('V07-UI-01 分组页面：推理强度上限/映射与 OpenAI Fast 保存后重载仍在', async ({ page }, testInfo) => {
  const s = await seed({ prefix: 'v07grp', platform: 'openai' })
  await login(page, ADMIN_EMAIL, ADMIN_PASSWORD, ZH)
  await navigate(page, '/admin/groups')

  let dialog = await openGroupEdit(page, s.group.name)

  // Reasoning effort policy: ceiling + over-limit action.
  await expect(dialog.getByText('推理强度上限', { exact: true })).toBeVisible()
  await pickOption(page, dialog.locator('[id="edit-reasoning-max-effort"]'), 'high')
  await expect(dialog.getByText('请求强度超过上限时', { exact: true })).toBeVisible()
  await pickOption(page, dialog.locator('[id="edit-reasoning-over-limit"]'), '拒绝请求')

  // One exact-model mapping low -> high.
  await dialog.getByRole('button', { name: '添加映射', exact: true }).click()
  const mapping = dialog.locator('div.rounded-lg.border').filter({ hasText: '模型匹配' }).last()
  await expect(mapping).toBeVisible()
  await pickOption(page, mapping.locator('[aria-label="模型匹配"]'), '精确模型')
  await mapping.locator('input[aria-label="模型名"]').fill('gpt-6-astra')
  await pickOption(page, mapping.locator('[aria-label="原值"]'), 'low')
  await pickOption(page, mapping.locator('[aria-label="映射为"]'), 'high')

  // OpenAI Fast force toggle.
  const fast = dialog.getByTestId('edit-force-openai-fast')
  await fast.scrollIntoViewIfNeeded()
  await fast.click()
  await expect(fast).toHaveClass(/bg-primary-500/)

  await screenshot(page, testInfo, 'v07-ui-01-groups-before-save')

  const [resp] = await Promise.all([
    page.waitForResponse(
      (r) =>
        r.request().method() === 'PUT' &&
        new RegExp(`/admin/groups/${s.group.id}$`).test(new URL(r.url()).pathname),
    ),
    dialog.getByRole('button', { name: /^更新$/ }).click(),
  ])
  expect(resp.status(), await resp.text()).toBe(200)
  await expect(dialog).toBeHidden()

  // Persisted in the database with the semantics the operator chose.
  // sql() keeps the raw row; scalar()/rows() treat '|' as a field separator.
  const row = sql(
    `select max_reasoning_effort || '~' || max_reasoning_effort_over_limit || '~' || force_openai_fast || '~' || jsonb_array_length(reasoning_effort_mappings) || '~' || (reasoning_effort_mappings->0->>'match_type') || '~' || (reasoning_effort_mappings->0->>'model') || '~' || (reasoning_effort_mappings->0->>'from') || '~' || (reasoning_effort_mappings->0->>'to') from groups where id=${s.group.id}`,
  )
  expect(row).toBe('high~deny~true~1~exact~gpt-6-astra~low~high')

  // Reload and re-open: the SPA must render the saved policy from the API.
  await page.reload()
  await expect(page.locator('main')).toBeVisible()
  dialog = await openGroupEdit(page, s.group.name)
  await expect(dialog.locator('[id="edit-reasoning-max-effort"]')).toContainText('high')
  await expect(dialog.locator('[id="edit-reasoning-over-limit"]')).toContainText('拒绝请求')
  await expect(dialog.locator('input[aria-label="模型名"]').first()).toHaveValue('gpt-6-astra')
  await expect(dialog.getByTestId('edit-force-openai-fast')).toHaveClass(/bg-primary-500/)

  await screenshot(page, testInfo, 'v07-ui-01-groups-after-reload')
})

test('V07-UI-02 设置页：OpenAI Codex UA 保存后重载仍在', async ({ page }, testInfo) => {
  const ua = 'codex-tui/9.9.9 (E2E 1.0; x86_64) e2e-terminal (codex-tui; 9.9.9)'
  await login(page, ADMIN_EMAIL, ADMIN_PASSWORD, ZH)
  await navigate(page, '/admin/settings')
  await page.getByRole('tab', { name: '网关服务' }).click()

  const input = page.locator('input[placeholder^="codex-tui/0.146.1"]')
  await input.scrollIntoViewIfNeeded()
  await expect(input).toBeVisible()
  await input.fill(ua)
  await screenshot(page, testInfo, 'v07-ui-02-settings-codex-ua-filled')

  const [resp] = await Promise.all([
    page.waitForResponse((r) => r.request().method() === 'PUT' && r.url().includes('/settings')),
    page.getByRole('button', { name: /^保存设置$/ }).click(),
  ])
  expect(resp.status(), await resp.text()).toBe(200)

  await page.reload()
  await expect(page.locator('main')).toBeVisible()
  await page.getByRole('tab', { name: '网关服务' }).click()
  const reloaded = page.locator('input[placeholder^="codex-tui/0.146.1"]')
  await reloaded.scrollIntoViewIfNeeded()
  await expect(reloaded).toHaveValue(ua)
  await screenshot(page, testInfo, 'v07-ui-02-settings-codex-ua-after-reload')
})

test('V07-UI-03 备份页：异步生图对象存储配置保存后重载仍在', async ({ page }, testInfo) => {
  await login(page, ADMIN_EMAIL, ADMIN_PASSWORD, ZH)
  await navigate(page, '/admin/settings')
  await page.getByRole('tab', { name: '数据备份' }).click()

  const card = page.locator('div.card').filter({ hasText: '异步生图对象存储' }).first()
  await expect(card).toBeVisible()
  const enabled = card.getByRole('checkbox').first()
  if (!(await enabled.isChecked())) await enabled.check()
  await expect(enabled).toBeChecked()

  const fillByLabel = async (label: string, value: string) => {
    const input = card.locator(`label:text-is("${label}")`).locator('..').locator('input')
    await input.scrollIntoViewIfNeeded()
    await input.fill(value)
  }
  await fillByLabel('存储桶', 'v07-e2e-bucket')
  await fillByLabel('Key 前缀', 'images/v07/')
  await fillByLabel('公开访问域名', 'https://img.v07-e2e.local')
  await fillByLabel('预签名链接有效期（小时）', '12')
  await screenshot(page, testInfo, 'v07-ui-03-image-storage-filled')

  await card.getByRole('button', { name: /^保存$/ }).click()
  await expect(page.getByText('异步生图对象存储配置已保存')).toBeVisible()

  await page.reload()
  await expect(page.locator('main')).toBeVisible()
  await page.getByRole('tab', { name: '数据备份' }).click()
  const reloadedCard = page.locator('div.card').filter({ hasText: '异步生图对象存储' }).first()
  await expect(reloadedCard.getByRole('checkbox').first()).toBeChecked()
  await expect(reloadedCard.locator('label:text-is("存储桶")').locator('..').locator('input')).toHaveValue('v07-e2e-bucket')
  await expect(reloadedCard.locator('label:text-is("Key 前缀")').locator('..').locator('input')).toHaveValue('images/v07/')
  await expect(reloadedCard.locator('label:text-is("公开访问域名")').locator('..').locator('input')).toHaveValue('https://img.v07-e2e.local')
  await screenshot(page, testInfo, 'v07-ui-03-image-storage-after-reload')
})

test('V07-UI-04 用量页面：cyber 阻断请求在用户页与管理页都可见且实收为 0', async ({ page, browser }, testInfo) => {
  const s = await seed({ prefix: 'v07cyber', platform: 'openai' })
  await scenario(s.upstreamKey, {
    status: 400,
    error_body: { error: { code: 'cyber_policy', message: 'blocked by upstream cyber policy' } },
  })
  const r = await gatewayOpenAITry({
    path: '/v1/chat/completions',
    apiKey: s.key.key,
    body: openaiChatBody('gpt-5.4'),
  })
  expect(r.status).toBe(400)

  await expect
    .poll(() => scalar(`select request_type from usage_logs where api_key_id=${s.key.id}`), { timeout: 20000 })
    .toBe('4')
  expect(Number(scalar(`select actual_cost from usage_logs where api_key_id=${s.key.id}`))).toBe(0)

  // User-facing usage page.
  await login(page, s.email, s.password, ZH)
  await navigate(page, '/usage')
  await expect(page.locator('main')).toContainText('gpt-5.4')
  await screenshot(page, testInfo, 'v07-ui-04-user-usage-cyber')

  // Admin usage page in an isolated session so the user login stays intact.
  const adminContext = await browser.newContext()
  const adminPage = await adminContext.newPage()
  await login(adminPage, ADMIN_EMAIL, ADMIN_PASSWORD, ZH)
  await navigate(adminPage, '/admin/usage')
  // The 模型分布 table also has a gpt-5.4 row; the detail row is the one carrying
  // the request's user email and the request-kind badge.
  const adminRow = rowByText(adminPage, s.email).first()
  await expect(adminRow).toBeVisible()
  await expect(adminRow).toContainText(/\$0(\.0+)?/)
  // request_type=4 must render as its own kind, not as a successful sync/stream row.
  await expect(adminRow).toContainText('Cyber 拦截')
  await screenshot(adminPage, testInfo, 'v07-ui-04-admin-usage-cyber')
  await adminContext.close()
})

test('V07-UI-05 账号页面：额度重置/点数入口与邀请卡片渲染', async ({ page }, testInfo) => {
  const s = await seed({
    prefix: 'v07acc',
    platform: 'openai',
    accounts: [
      {
        type: 'oauth',
        credentials: {
          access_token: 'e2e-access',
          refresh_token: 'e2e-refresh',
          expires_at: 4102444800,
          email: 'e2e-oauth@v07e2e.local',
        },
      },
    ],
  })
  await login(page, ADMIN_EMAIL, ADMIN_PASSWORD, ZH)
  await navigate(page, '/admin/accounts')

  // Earlier accounts in the shared database push this row past page 1 (name asc,
  // 20 per page), so search for it instead of assuming the first page.
  const search = page.getByPlaceholder(/Search accounts|搜索账号/i)
  await search.fill(s.account.name)
  await search.press('Enter')
  const row = rowByText(page, s.account.name).first()
  await expect(row).toBeVisible()
  // The usage cell loads its data asynchronously; with a page full of accounts
  // that request can outlive the default assertion timeout.
  await row.scrollIntoViewIfNeeded()
  // Codex points / reset-credit query entry rendered from the real account row.
  await expect(row.getByText('次数', { exact: false }).first()).toBeVisible({ timeout: 30000 })
  await expect(row.getByText('点数', { exact: false }).first()).toBeVisible({ timeout: 30000 })

  // AC175/AC179 require the referral invite form to be reachable from this row.
  // Assert inside the seeded row (a page-wide lookup would pass for any other
  // OpenAI OAuth account) and let the assertion retry, since the quota cell
  // mounts after the row itself becomes visible.
  await expect(
    row.getByTestId('referral-count'),
    'AC175/AC179: OpenAIReferralCell (邀请卡片) must be mounted in the account row',
  ).toBeVisible({ timeout: 30000 })
  await screenshot(page, testInfo, 'v07-ui-05-accounts-cells')
})
