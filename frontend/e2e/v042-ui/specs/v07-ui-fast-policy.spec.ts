import { expect, test } from '@playwright/test'
import { ADMIN_EMAIL, ADMIN_PASSWORD, login, navigate, screenshot } from '../helpers/ui'
import { sql } from '../helpers/db'
import { seed } from '../helpers/seed'
import { chooseFromListbox, saveSettings, selectBelowLabel } from '../helpers/v07-ui'

const ZH = 'zh-CN' as const

async function openFastPolicyCard(page: import('@playwright/test').Page) {
  await page.getByRole('tab', { name: '网关服务' }).click()
  const card = page.locator('div.card').filter({ hasText: 'OpenAI Fast/Flex 策略' }).first()
  await card.scrollIntoViewIfNeeded()
  await expect(card).toBeVisible()
  return card
}

test('V07-UI-22 设置页：Fast 策略规则的用户范围、拦截消息与模型白名单保存重载', async ({ page }, testInfo) => {
  const s = await seed({ prefix: 'v07fast', platform: 'openai' })
  await login(page, ADMIN_EMAIL, ADMIN_PASSWORD, ZH)
  await navigate(page, '/admin/settings')
  const card = await openFastPolicyCard(page)

  // Settings persist between runs; start from an empty rule list so the DB
  // assertion below refers to the rule this test creates.
  const remove = card.getByRole('button', { name: '删除规则' })
  while ((await remove.count()) > 0) await remove.first().click()

  await card.getByRole('button', { name: '新增规则', exact: true }).click()
  const rule = card.locator('div.rounded-lg.border').filter({ hasText: 'service_tier 匹配' }).last()
  await expect(rule).toBeVisible()

  await chooseFromListbox(page, selectBelowLabel(rule, page, 'service_tier 匹配'), 'priority（fast）')
  await chooseFromListbox(page, selectBelowLabel(rule, page, '处理方式'), '拦截（拒绝请求）')
  await chooseFromListbox(page, selectBelowLabel(rule, page, '生效范围'), '仅 OAuth 账号')

  await rule.getByPlaceholder('拦截时返回的自定义错误消息', { exact: true }).fill('V07 fast blocked')
  await rule.getByRole('button', { name: '添加模型规则', exact: true }).click()
  await rule.getByPlaceholder('例如: gpt-5.5 或 gpt-5.5*').fill('gpt-5.5*')

  // A whitelist reveals the fallback action, which also blocks.
  await chooseFromListbox(
    page,
    selectBelowLabel(rule, page, '未匹配模型处理方式'),
    '拦截（拒绝请求）',
  )
  await rule.getByPlaceholder('未匹配模型被拦截时返回的自定义错误消息', { exact: true }).fill('V07 fallback blocked')

  // Narrow the rule to one user through the real admin user-search API.
  const userPicker = rule.getByPlaceholder('按邮箱搜索用户')
  await userPicker.fill(s.user.email)
  const option = rule.getByRole('option').filter({ hasText: s.user.email }).first()
  await expect(option).toBeVisible()
  await option.click()
  await expect(rule.locator(`[data-user-id="${s.user.id}"]`)).toContainText(s.user.email)
  await screenshot(page, testInfo, 'v07-ui-22-fast-rule-before-save')

  await saveSettings(page)

  const core = sql(
    `select (value::jsonb->'rules'->0->>'service_tier') || '~' || (value::jsonb->'rules'->0->>'action') || '~' || (value::jsonb->'rules'->0->>'scope') || '~' || (value::jsonb->'rules'->0->>'error_message') || '~' || (value::jsonb->'rules'->0->>'fallback_action') || '~' || (value::jsonb->'rules'->0->>'fallback_error_message') from settings where key='openai_fast_policy_settings'`,
  )
  expect(core).toBe('priority~block~oauth~V07 fast blocked~block~V07 fallback blocked')
  expect(sql(`select (value::jsonb->'rules'->0->'user_ids')::text from settings where key='openai_fast_policy_settings'`)).toBe(
    `[${s.user.id}]`,
  )
  expect(
    sql(`select (value::jsonb->'rules'->0->'model_whitelist')::text from settings where key='openai_fast_policy_settings'`),
  ).toBe('["gpt-5.5*"]')

  await page.reload()
  await expect(page.locator('main')).toBeVisible()
  const reloaded = await openFastPolicyCard(page)
  const reloadedRule = reloaded.locator('div.rounded-lg.border').filter({ hasText: 'service_tier 匹配' }).last()
  await expect(reloadedRule).toContainText('拦截')
  await expect(reloadedRule).toContainText('OAuth')
  await expect(reloadedRule.getByPlaceholder('拦截时返回的自定义错误消息', { exact: true })).toHaveValue('V07 fast blocked')
  await expect(
    reloadedRule.getByPlaceholder('未匹配模型被拦截时返回的自定义错误消息', { exact: true }),
  ).toHaveValue('V07 fallback blocked')
  // Chips hydrate the email from the admin API on load.
  await expect(reloadedRule.locator(`[data-user-id="${s.user.id}"]`)).toContainText(s.user.email)
  await screenshot(page, testInfo, 'v07-ui-22-fast-rule-after-reload')
})
