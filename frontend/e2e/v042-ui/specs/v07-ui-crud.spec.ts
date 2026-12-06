import { expect, test } from '@playwright/test'
import { ADMIN_EMAIL, ADMIN_PASSWORD, login, navigate, screenshot } from '../helpers/ui'
import { sql } from '../helpers/db'
import { seed, MOCK_UPSTREAM } from '../helpers/seed'
import { chooseFromListboxContaining } from '../helpers/v07-ui'

const ZH = 'zh-CN' as const

test('V07-UI-23 账号页面：通过创建弹窗新增 OpenAI API Key 账号并可检索', async ({ page }, testInfo) => {
  const s = await seed({ prefix: 'v07cacc', platform: 'openai' })
  const name = 'ui-created-' + s.suffix
  const apiKey = 'sk-ui-created-' + s.suffix

  await login(page, ADMIN_EMAIL, ADMIN_PASSWORD, ZH)
  await navigate(page, '/admin/accounts')
  await page.getByRole('button', { name: '添加账号', exact: true }).first().click()
  const dialog = page.getByRole('dialog').last()
  await expect(dialog).toBeVisible()

  // Platform segmented control, then the API Key category card.
  await dialog.getByRole('button', { name: 'OpenAI', exact: true }).click()
  await dialog
    .locator('[data-tour="account-form-type"]')
    .getByRole('button')
    .filter({ hasText: 'API Key' })
    .first()
    .click()

  await dialog.getByPlaceholder('请输入账号名称').fill(name)
  await dialog.getByText('Base URL', { exact: true }).locator('..').locator('input').first().fill(MOCK_UPSTREAM)
  await dialog.getByText('API Key *', { exact: true }).locator('..').locator('input').first().fill(apiKey)
  await screenshot(page, testInfo, 'v07-ui-23-account-create-filled')

  const [resp] = await Promise.all([
    page.waitForResponse(
      (r) => r.request().method() === 'POST' && new URL(r.url()).pathname.endsWith('/admin/accounts'),
    ),
    dialog.locator('button[form="create-account-form"]').click(),
  ])
  expect(resp.status(), await resp.text()).toBe(200)
  await expect(dialog).toBeHidden()

  const stored = sql(
    `select platform || '~' || type || '~' || (credentials->>'base_url') || '~' || (credentials->>'api_key') from accounts where name='${name}'`,
  )
  expect(stored).toBe(`openai~apikey~${MOCK_UPSTREAM}~${apiKey}`)

  // Reload and search on the page: the new row is served by the API and rendered.
  await page.reload()
  await expect(page.locator('main')).toBeVisible()
  const search = page.getByPlaceholder(/Search accounts|搜索账号/i)
  await search.fill(name)
  await search.press('Enter')
  await expect(page.locator('tr').filter({ hasText: name }).first()).toBeVisible()
  await screenshot(page, testInfo, 'v07-ui-23-account-create-row')
})

test('V07-UI-24 分组页面：通过创建弹窗新建 OpenAI 分组并保存计费与 Fast 开关', async ({ page }, testInfo) => {
  const s = await seed({ prefix: 'v07cgrp', platform: 'openai' })
  const name = 'ui-group-' + s.suffix

  await login(page, ADMIN_EMAIL, ADMIN_PASSWORD, ZH)
  await navigate(page, '/admin/groups')
  await page.getByRole('button', { name: '创建分组', exact: true }).first().click()
  const dialog = page.getByRole('dialog').last()
  await expect(dialog).toBeVisible()

  await dialog.getByPlaceholder('请输入分组名称').fill(name)
  await dialog.locator('#create-group-form button.select-trigger').first().click()
  const list = page.locator('div[role="listbox"]').last()
  await expect(list).toBeVisible()
  await list.getByRole('option', { name: 'OpenAI', exact: true }).click()
  await expect(list).toBeHidden()

  await dialog.locator('[data-tour="group-form-multiplier"]').fill('1.25')

  // The toggle is exposed as a switch and starts enabled for new groups.
  const failover = dialog.getByTestId('createForm-failover-on-any-error').getByRole('switch')
  if ((await failover.getAttribute('aria-checked')) !== 'true') await failover.click()
  await expect(failover).toHaveAttribute('aria-checked', 'true')

  await dialog.locator('input[name="allow_image_generation"]').check()
  const countBilling = dialog.locator('#create-image-count-billing-input')
  await expect(countBilling).toBeVisible()
  await countBilling.check()

  const forceFast = dialog.getByTestId('create-force-openai-fast')
  await forceFast.click()
  await expect(forceFast).toHaveClass(/bg-primary-500/)
  const freeFast = dialog.getByTestId('create-free-openai-fast')
  await freeFast.click()
  await expect(freeFast).toHaveClass(/bg-primary-500/)
  await screenshot(page, testInfo, 'v07-ui-24-group-create-filled')

  const [resp] = await Promise.all([
    page.waitForResponse(
      (r) => r.request().method() === 'POST' && new URL(r.url()).pathname.endsWith('/admin/groups'),
    ),
    dialog.locator('button[form="create-group-form"]').click(),
  ])
  expect(resp.status(), await resp.text()).toBe(200)
  await expect(dialog).toBeHidden()

  const stored = sql(
    `select platform || '~' || trim_scale(rate_multiplier)::text || '~' || failover_on_any_error || '~' || allow_image_generation || '~' || image_count_billing || '~' || force_openai_fast || '~' || free_openai_fast from groups where name='${name}'`,
  )
  expect(stored).toBe('openai~1.25~true~true~true~true~true')

  await page.reload()
  await expect(page.locator('main')).toBeVisible()
  await page.getByRole('textbox', { name: /搜索分组|Search groups/i }).fill(name)
  await expect(page.locator('tr').filter({ hasText: name }).first()).toBeVisible()
  await screenshot(page, testInfo, 'v07-ui-24-group-create-row')
})

test('V07-UI-25 密钥页面：用户通过弹窗创建自定义密钥并绑定分组', async ({ page }, testInfo) => {
  const s = await seed({ prefix: 'v07ckey', platform: 'openai' })
  const keyName = 'ui-key-' + s.suffix
  const customKey = 'sk-ui-' + s.suffix

  await login(page, s.email, s.password, ZH)
  await navigate(page, '/keys')
  await page.getByRole('button', { name: '创建密钥', exact: true }).first().click()
  const dialog = page.getByRole('dialog').last()
  await expect(dialog).toBeVisible()

  await dialog.getByPlaceholder('我的 API 密钥').fill(keyName)
  await chooseFromListboxContaining(page, dialog.locator('[data-tour="key-form-group"] button.select-trigger'), s.group.name)

  // Enable the custom key and provide an allowed 16+ char value.
  await dialog.getByText('自定义密钥', { exact: true }).locator('..').getByRole('button').click()
  await dialog.getByPlaceholder('输入自定义密钥（至少16个字符）').fill(customKey)
  await screenshot(page, testInfo, 'v07-ui-25-key-create-filled')

  const [resp] = await Promise.all([
    page.waitForResponse(
      (r) => r.request().method() === 'POST' && new URL(r.url()).pathname.endsWith('/keys'),
    ),
    dialog.locator('button[form="key-form"]').click(),
  ])
  expect(resp.status(), await resp.text()).toBe(200)
  await expect(dialog).toBeHidden()

  expect(sql(`select name || '~' || group_id from api_keys where key='${customKey}'`)).toBe(`${keyName}~${s.group.id}`)

  await page.reload()
  await expect(page.locator('main')).toBeVisible()
  await expect(page.locator('tr').filter({ hasText: keyName }).first()).toBeVisible()
  await screenshot(page, testInfo, 'v07-ui-25-key-created-row')
})

test('V07-UI-26 用户页面：管理员创建用户后新账号可直接登录', async ({ page, browser }, testInfo) => {
  const stamp = Date.now().toString(36)
  const email = `ui-user-${stamp}@v042e2e.local`
  const password = 'E2e-Passw0rd!'

  await login(page, ADMIN_EMAIL, ADMIN_PASSWORD, ZH)
  await navigate(page, '/admin/users')
  await page.getByRole('button', { name: '创建用户', exact: true }).first().click()
  const dialog = page.getByRole('dialog').last()
  await expect(dialog).toBeVisible()

  await dialog.getByPlaceholder('请输入邮箱').fill(email)
  await dialog.getByPlaceholder('请输入密码').fill(password)
  await dialog.getByPlaceholder('请输入用户名（选填）').fill('ui-user-' + stamp)
  await screenshot(page, testInfo, 'v07-ui-26-user-create-filled')

  const [resp] = await Promise.all([
    page.waitForResponse(
      (r) => r.request().method() === 'POST' && new URL(r.url()).pathname.endsWith('/admin/users'),
    ),
    dialog.locator('button[form="create-user-form"]').click(),
  ])
  expect(resp.status(), await resp.text()).toBe(200)
  await expect(dialog).toBeHidden()

  expect(sql(`select email || '~' || username from users where email='${email}'`)).toBe(`${email}~ui-user-${stamp}`)

  await page.reload()
  await expect(page.locator('main')).toBeVisible()
  await expect(page.locator('tr').filter({ hasText: email }).first()).toBeVisible()

  // The created credentials work against the real login page in a separate session.
  const context = await browser.newContext()
  const newUser = await context.newPage()
  await login(newUser, email, password, ZH)
  await expect(newUser.locator('main')).toBeVisible()
  await screenshot(newUser, testInfo, 'v07-ui-26-created-user-login')
  await context.close()
})
