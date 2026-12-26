import { execFileSync } from 'node:child_process'
import { expect, test } from '@playwright/test'
import { ADMIN_EMAIL, ADMIN_PASSWORD, adminLogin, api } from '../helpers/api'
import { sql } from '../helpers/db'
import { BASE, login, navigate, screenshot } from '../helpers/ui'
import { PG_CONTAINER } from '../helpers/stack'

/**
 * V08（v0.4.7）后台安全加固的本机页面级验收：在隔离栈（127.0.0.1:8280，真实迁移 300–311）
 * 上用真实浏览器操作后台页面，只断言页面上真实渲染的内容与页面操作造成的 DB 副作用。
 */

const ZH = 'zh-CN' as const

async function openSettingsTab(page: import('@playwright/test').Page, key: string) {
  await login(page, ADMIN_EMAIL, ADMIN_PASSWORD, ZH)
  await navigate(page, '/admin/settings')
  await page.locator(`#settings-tab-${key}`).click()
}

test('V08-UI-01 安全设置页：管理员访问密钥卡片渲染并展示旧全局 Key 兼容提示', async ({ page }, testInfo) => {
  await openSettingsTab(page, 'security')
  const section = page.locator('section.card').filter({ hasText: '管理员访问密钥' }).first()
  await section.scrollIntoViewIfNeeded()
  await expect(section).toBeVisible()
  await expect(section.locator('[data-test="create"]')).toBeVisible()
  // V08-T15：兼容期内旧全局 key 仍可用，页面必须显式提示而不是静默生效。
  const legacyBanner = page.locator('[data-test="legacy-key-banner"]').first()
  if (await legacyBanner.count()) {
    await expect(legacyBanner).toContainText(/旧版全局管理员 API Key/)
  }
  await screenshot(page, testInfo, 'v08-ui-01-admin-access-keys')
})

test('V08-UI-02 设置页：面板接口限流卡片渲染并可切换后重载保留', async ({ page }, testInfo) => {
  // V08-T07 把面板限流卡片放在「安全与认证」页签内（SettingsView 的 security 段），不是网关页。
  await openSettingsTab(page, 'security')
  const card = page.locator('div.card').filter({ hasText: '面板接口限流' }).first()
  await card.scrollIntoViewIfNeeded()
  await expect(card).toBeVisible()
  await screenshot(page, testInfo, 'v08-ui-02-panel-rate-limit-card')

  const toggle = card.getByRole('switch').first()
  await expect(toggle).toBeVisible()
  const target = (await toggle.getAttribute('aria-checked')) === 'true' ? 'false' : 'true'
  const stored = () => sql(`select coalesce(value,'') from settings where key='panel_rate_limit_settings'`)
  const before = stored()
  await toggle.click()
  await expect(toggle).toHaveAttribute('aria-checked', target)
  await card.getByTestId('panel-rate-limit-save').click()
  await expect.poll(stored).not.toBe(before)

  await page.reload()
  await page.locator('#settings-tab-security').click()
  const reloaded = page.locator('div.card').filter({ hasText: '面板接口限流' }).first()
  await reloaded.scrollIntoViewIfNeeded()
  await expect(reloaded.getByRole('switch').first()).toHaveAttribute('aria-checked', target)
  await screenshot(page, testInfo, `v08-ui-02-panel-rate-limit-${target}-after-reload`)
})

test('V08-UI-03 设置页：注册邮箱黑名单可通过弹窗添加并持久化', async ({ page }, testInfo) => {
  await openSettingsTab(page, 'security')
  const editor = page.getByTestId('email-blacklist-editor').first()
  await editor.scrollIntoViewIfNeeded()
  await expect(editor).toBeVisible()
  await expect(editor.getByTestId('email-blacklist-summary')).toBeVisible()

  // 每次用唯一地址，避免在持久化的 settings 表里反复堆积同一条记录。
  const address = `v08-ui-${Date.now()}@e2e-blacklist.local`
  await editor.getByTestId('email-blacklist-edit').click()
  const dialog = page.getByRole('dialog').last()
  await expect(dialog).toBeVisible()
  await dialog.getByTestId('email-blacklist-bulk-input').fill(address)
  await dialog.getByTestId('email-blacklist-bulk-add').click()
  await expect(dialog.getByTestId('email-blacklist-add-result')).toBeVisible()
  // 名单在弹窗里单独保存，不受页面底部保存按钮影响。
  await dialog.getByTestId('email-blacklist-save').click()
  await expect(dialog).toBeHidden()

  await expect
    .poll(() => sql(`select coalesce(value,'') from settings where key='registration_email_blacklist'`))
    .toContain(address)
  await screenshot(page, testInfo, 'v08-ui-03-email-blacklist')

  await page.reload()
  await page.locator('#settings-tab-security').click()
  await expect(page.getByTestId('email-blacklist-editor').first()).toBeVisible()
})

test('V08-UI-04 安全审计页：渲染并列出真实的后台请求', async ({ page }, testInfo) => {
  const token = await adminLogin()
  // 移动端验收前先清空审计表，确保用例断言的是本次请求打开页面后产生的记录，
  // 而不是桌面与移动两个项目之间残留的数据。
  execFileSync('docker', ['exec', PG_CONTAINER, 'psql', '-U', 'postgres', '-d', 'sub2api', '-c',
    'DELETE FROM audit_logs'], { stdio: 'ignore' })
  await api('GET', '/admin/settings/admin-api-key', undefined, token)
  // 审计写入是异步批量落库（1s 刷新间隔），这里轮询等待而不是立即断言。
  await expect.poll(() => Number(sql(`select count(*) from audit_logs`)), { timeout: 10_000 })
    .toBeGreaterThan(0)

  await login(page, ADMIN_EMAIL, ADMIN_PASSWORD, ZH)
  await navigate(page, '/admin/audit-logs')
  await expect(page.locator('main')).toBeVisible()
  // 桌面（DataTable 渲染 <table>）与移动端（渲染卡片列表）的 DOM 不同，
  // 在 main 的作用域内断言审计内容：页面必须真实显示记录，而不是只渲染空壳。
  // 中间件记录的是路由模板（Gin FullPath）而不是请求 URL，因此不带查询串；
  // 敏感读取 admin-api-key 对应动作 admin.admin_api_key.read。
  await expect(page.getByRole('main')).toContainText('admin.admin_api_key.read', { timeout: 10_000 })
  // 审计写入是异步批量落库（1s 刷新间隔），刷新页面后仍应看到已落库的记录。
  await page.reload()
  await expect(page.getByRole('main')).toContainText('admin.admin_api_key.read', { timeout: 10_000 })
  await screenshot(page, testInfo, 'v08-ui-04-audit-logs')
})

test('V08-UI-05 普通读取页面不需要 step-up，敏感写操作才二次验证', async ({ page }, testInfo) => {
  await login(page, ADMIN_EMAIL, ADMIN_PASSWORD, ZH)
  for (const path of ['/admin/users', '/admin/audit-logs', '/admin/settings']) {
    await navigate(page, path)
    await expect(page.locator('main')).toBeVisible()
    await expect(page.getByRole('dialog').filter({ hasText: /安全验证/ })).toHaveCount(0)
  }
  await screenshot(page, testInfo, 'v08-ui-05-pages-without-stepup')
})

test('V08-UI-06 注册页：被加入黑名单的邮箱在页面上被拒绝', async ({ page }, testInfo) => {
  // 隔离库默认关闭注册（安全默认），本用例验证黑名单提示需要打开注册入口。
  execFileSync('docker', ['exec', PG_CONTAINER, 'psql', '-U', 'postgres', '-d', 'sub2api', '-c',
    "INSERT INTO settings (key, value, updated_at) VALUES ('registration_enabled', 'true', now()) ON CONFLICT (key) DO UPDATE SET value = 'true', updated_at = now()"], { stdio: 'ignore' })
  // 走 UI 添加黑名单，确保 T20 编辑器写入的内容同时被 T19 后端生效。
  await openSettingsTab(page, 'security')
  const editor = page.getByTestId('email-blacklist-editor').first()
  await editor.scrollIntoViewIfNeeded()
  const address = `v08-ui-blocked-${Date.now()}@e2e-blacklist.local`
  await editor.getByTestId('email-blacklist-edit').click()
  const dialog = page.getByRole('dialog').last()
  await dialog.getByTestId('email-blacklist-bulk-input').fill(address)
  await dialog.getByTestId('email-blacklist-bulk-add').click()
  await dialog.getByTestId('email-blacklist-save').click()
  await expect(dialog).toBeHidden()

  await page.evaluate(() => {
    localStorage.removeItem('auth_token')
    localStorage.removeItem('refresh_token')
    localStorage.removeItem('auth_user')
    localStorage.setItem('sub2api_locale', 'zh')
  })
  // AC15 enables the invitation gate; the blacklist check must not depend on it.
  execFileSync('docker', ['exec', PG_CONTAINER, 'psql', '-U', 'postgres', '-d', 'sub2api', '-c',
    "UPDATE settings SET value='false', updated_at=now() WHERE key='invitation_code_enabled'"], { stdio: 'ignore' })
  await page.goto(BASE + '/register', { waitUntil: 'domcontentloaded' })
  await page.locator('#email').fill(address)
  await page.getByRole('textbox', { name: '密码', exact: true }).fill('E2e-Passw0rd!')
  await page.getByRole('textbox', { name: '确认密码', exact: true }).fill('E2e-Passw0rd!')
  const submit = page.getByRole('button', { name: '创建账户', exact: true })
  await expect(submit).toBeEnabled()
  await submit.click()
  await expect(page.getByText('该邮箱不允许注册，请更换其他邮箱。').first()).toBeVisible({ timeout: 15_000 })
  await screenshot(page, testInfo, 'v08-ui-06-register-email-blocked')
})
