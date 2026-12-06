import { expect, test } from '@playwright/test'
import { ADMIN_EMAIL, ADMIN_PASSWORD, login, navigate, screenshot } from '../helpers/ui'
import { sql } from '../helpers/db'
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

/**
 * The WS mode control has no data-testid; it is the only `w-52` wrapper inside
 * the edit dialog (see EditAccountModal.vue).
 */
function wsModeSelect(dialog: import('@playwright/test').Locator) {
  return dialog.locator('div.w-52')
}

test('V07-UI-19 账号编辑：API Key 账号 WS mode 四态切换后保存重载仍在', async ({ page }, testInfo) => {
  const s = await seed({ prefix: 'v07wsk', platform: 'openai' })
  await login(page, ADMIN_EMAIL, ADMIN_PASSWORD, ZH)
  await navigate(page, '/admin/accounts')
  const dialog = await openAccountEdit(page, s.account.name)

  const ws = wsModeSelect(dialog)
  await ws.scrollIntoViewIfNeeded()
  await expect(ws).toContainText('关闭（off）')
  await pickOption(page, ws, '上下文池（ctx_pool）')
  // Selecting a non-off mode reveals the mode's operational hint.
  await expect(dialog.getByText(/网关从连接池获取并复用上游 WS 连接/)).toBeVisible()
  await screenshot(page, testInfo, 'v07-ui-19-ws-ctx-pool-before-save')

  await saveAccountDialog(page, dialog, s.account.id)
  const stored = sql(
    `select (extra->>'openai_apikey_responses_websockets_v2_mode') || '~' || (extra->>'openai_apikey_responses_websockets_v2_enabled') || '~' || (extra ? 'responses_websockets_v2_enabled') || '~' || (extra ? 'openai_ws_enabled') from accounts where id=${s.account.id}`,
  )
  // Legacy keys are removed on save so the explicit mode is the single source.
  expect(stored).toBe('ctx_pool~true~false~false')

  await page.reload()
  await expect(page.locator('main')).toBeVisible()
  const reopened = await openAccountEdit(page, s.account.name)
  await expect(wsModeSelect(reopened)).toContainText('ctx_pool')
  await screenshot(page, testInfo, 'v07-ui-19-ws-ctx-pool-after-reload')

  // Cycle back to off through the same control.
  await pickOption(page, wsModeSelect(reopened), '关闭（off）')
  await saveAccountDialog(page, reopened, s.account.id)
  expect(
    sql(
      `select (extra->>'openai_apikey_responses_websockets_v2_mode') || '~' || (extra->>'openai_apikey_responses_websockets_v2_enabled') from accounts where id=${s.account.id}`,
    ),
  ).toBe('off~false')
})

test('V07-UI-20 账号编辑：OAuth 账号 WS mode 选择 HTTP 桥接并渲染提示', async ({ page }, testInfo) => {
  const s = await seed({
    prefix: 'v07wso',
    platform: 'openai',
    accounts: [oauthAccount('ws-oauth@v07e2e.local')],
  })
  await login(page, ADMIN_EMAIL, ADMIN_PASSWORD, ZH)
  await navigate(page, '/admin/accounts')
  const dialog = await openAccountEdit(page, s.account.name)

  const ws = wsModeSelect(dialog)
  await ws.scrollIntoViewIfNeeded()
  await pickOption(page, ws, 'HTTP 桥接（http_bridge）')
  await expect(dialog.getByText(/网关将客户端 WS 请求转换为上游 HTTP 请求/)).toBeVisible()
  await screenshot(page, testInfo, 'v07-ui-20-ws-http-bridge-before-save')

  await saveAccountDialog(page, dialog, s.account.id)
  expect(
    sql(
      `select (extra->>'openai_oauth_responses_websockets_v2_mode') || '~' || (extra->>'openai_oauth_responses_websockets_v2_enabled') from accounts where id=${s.account.id}`,
    ),
  ).toBe('http_bridge~true')

  await page.reload()
  await expect(page.locator('main')).toBeVisible()
  const reopened = await openAccountEdit(page, s.account.name)
  await expect(wsModeSelect(reopened)).toContainText('http_bridge')
  await screenshot(page, testInfo, 'v07-ui-20-ws-http-bridge-after-reload')
})

test('V07-UI-21 账号编辑：Responses 强制模式、严格输出与端点能力一起保存', async ({ page }, testInfo) => {
  const s = await seed({ prefix: 'v07resp', platform: 'openai' })
  await login(page, ADMIN_EMAIL, ADMIN_PASSWORD, ZH)
  await navigate(page, '/admin/accounts')
  const dialog = await openAccountEdit(page, s.account.name)

  const responses = dialog.getByTestId('openai-responses-mode-select')
  await responses.scrollIntoViewIfNeeded()
  await pickOption(page, responses, '强制 Responses')
  await pickOption(
    page,
    dialog.getByTestId('openai-structured-output-mode-select'),
    'SAG 兼容（强制非严格）',
  )

  // Drop embeddings, keeping the text endpoint. The remaining endpoint cannot be
  // removed through the UI: the last capability must stay enabled.
  const embeddings = dialog.getByTestId('openai-endpoint-capability-embeddings')
  const chat = dialog.getByTestId('openai-endpoint-capability-chat_completions')
  await embeddings.scrollIntoViewIfNeeded()
  if (await embeddings.isChecked()) await embeddings.uncheck()
  await expect(embeddings).not.toBeChecked()
  await chat.click()
  await expect(chat).toBeChecked()
  await screenshot(page, testInfo, 'v07-ui-21-responses-before-save')

  await saveAccountDialog(page, dialog, s.account.id)
  const stored = sql(
    `select (extra->>'openai_responses_mode') || '~' || (extra->>'structured_output_mode') || '~' || (credentials->'openai_capabilities')::text from accounts where id=${s.account.id}`,
  )
  expect(stored).toBe('force_responses~force_non_strict~["chat_completions"]')

  await page.reload()
  await expect(page.locator('main')).toBeVisible()
  const reopened = await openAccountEdit(page, s.account.name)
  await expect(reopened.getByTestId('openai-responses-mode-select')).toContainText('强制 Responses')
  await expect(reopened.getByTestId('openai-structured-output-mode-select')).toContainText('SAG 兼容')
  await expect(reopened.getByTestId('openai-endpoint-capability-embeddings')).not.toBeChecked()
  await expect(reopened.getByTestId('openai-endpoint-capability-chat_completions')).toBeChecked()
  await screenshot(page, testInfo, 'v07-ui-21-responses-after-reload')
})
