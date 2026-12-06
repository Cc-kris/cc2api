import { expect, test } from '@playwright/test'
import { ADMIN_EMAIL, ADMIN_PASSWORD, login, navigate, screenshot } from '../helpers/ui'
import { sql } from '../helpers/db'
import { chooseFromListbox, saveSettings, selectBelowLabel } from '../helpers/v07-ui'

const ZH = 'zh-CN' as const

async function openSettingsTab(page: import('@playwright/test').Page, tab: string) {
  await login(page, ADMIN_EMAIL, ADMIN_PASSWORD, ZH)
  await navigate(page, '/admin/settings')
  await page.getByRole('tab', { name: tab }).click()
}

test('V07-UI-09 设置页：OpenAI 首 token 统计口径切换后保存重载仍在', async ({ page }, testInfo) => {
  await openSettingsTab(page, '网关服务')
  const mode = page.getByTestId('openai-ttft-mode')
  await mode.scrollIntoViewIfNeeded()
  // Settings persist across runs (global setup keeps the settings table), so
  // flip to whichever value is not stored instead of assuming a default.
  const target = (await mode.inputValue()) === 'visible' ? 'semantic' : 'visible'
  await mode.selectOption(target)
  await screenshot(page, testInfo, 'v07-ui-09-ttft-before-save')
  await saveSettings(page)

  const stored = sql(`select value from settings where key='openai_ttft_mode'`)
  expect(stored.replace(/"/g, '')).toBe(target)

  await page.reload()
  await expect(page.locator('main')).toBeVisible()
  await page.getByRole('tab', { name: '网关服务' }).click()
  await expect(page.getByTestId('openai-ttft-mode')).toHaveValue(target)
  await screenshot(page, testInfo, 'v07-ui-09-ttft-visible-after-reload')
})

test('V07-UI-10 设置页：OpenAI Fast 拦截规则保存后重载仍渲染', async ({ page }, testInfo) => {
  await openSettingsTab(page, '网关服务')
  const card = page.locator('div.card').filter({ hasText: 'OpenAI Fast/Flex 策略' }).first()
  await card.scrollIntoViewIfNeeded()
  await expect(card).toBeVisible()

  // Rules persist in the settings table between runs; start from a clean list
  // so the DB assertion below refers to the rule this test creates.
  const remove = card.getByRole('button', { name: '删除规则' })
  while ((await remove.count()) > 0) await remove.first().click()

  await card.getByRole('button', { name: '新增规则', exact: true }).click()
  const rule = card.locator('div.rounded-lg.border').filter({ hasText: 'service_tier 匹配' }).last()
  await expect(rule).toBeVisible()

  await chooseFromListbox(page, selectBelowLabel(rule, page, '处理方式'), '拦截（拒绝请求）')
  await chooseFromListbox(page, selectBelowLabel(rule, page, '生效范围'), '仅 OAuth 账号')
  await expect(rule).toContainText('拦截')
  await screenshot(page, testInfo, 'v07-ui-10-fast-policy-before-save')

  await saveSettings(page)

  const stored = sql(
    `select (value::jsonb->'rules'->0->>'service_tier') || '~' || (value::jsonb->'rules'->0->>'action') || '~' || (value::jsonb->'rules'->0->>'scope') from settings where key='openai_fast_policy_settings'`,
  )
  expect(stored).toBe('priority~block~oauth')

  await page.reload()
  await expect(page.locator('main')).toBeVisible()
  await page.getByRole('tab', { name: '网关服务' }).click()
  const reloadedCard = page.locator('div.card').filter({ hasText: 'OpenAI Fast/Flex 策略' }).first()
  const reloadedRule = reloadedCard.locator('div.rounded-lg.border').filter({ hasText: 'service_tier 匹配' }).last()
  await expect(reloadedRule).toContainText('拦截')
  await expect(reloadedRule).toContainText('OAuth')
  await screenshot(page, testInfo, 'v07-ui-10-fast-policy-after-reload')
})

test('V07-UI-11 设置页：原生 Remote Compaction V2 开关保存后重载仍在', async ({ page }, testInfo) => {
  await openSettingsTab(page, '功能开关')
  const card = page.locator('div.card').filter({ hasText: '启用 Remote Compaction V2' }).first()
  await card.scrollIntoViewIfNeeded()
  const toggle = card.getByRole('switch').first()
  const target = (await toggle.getAttribute('aria-checked')) === 'true' ? 'false' : 'true'
  await toggle.click()
  await expect(toggle).toHaveAttribute('aria-checked', target)
  await screenshot(page, testInfo, 'v07-ui-11-compaction-before-save')

  await saveSettings(page)
  expect(sql(`select value from settings where key='openai_remote_compaction_v2_enabled'`)).toContain(target)

  await page.reload()
  await expect(page.locator('main')).toBeVisible()
  await page.getByRole('tab', { name: '功能开关' }).click()
  const reloaded = page.locator('div.card').filter({ hasText: '启用 Remote Compaction V2' }).first()
  await expect(reloaded.getByRole('switch').first()).toHaveAttribute('aria-checked', target)
  await screenshot(page, testInfo, 'v07-ui-11-compaction-off-after-reload')
})
