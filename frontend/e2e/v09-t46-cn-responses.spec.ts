import { expect, test, type Page, type Route } from '@playwright/test'
import type { Account, CreateAccountRequest, UpdateAccountRequest } from '../src/types'

const admin = {
  id: 46,
  username: 'v09-t46-admin',
  email: 'v09-t46@example.test',
  role: 'admin',
  balance: 0,
  concurrency: 1,
  status: 'active',
}

const providers = [
  { platform: 'kimi', label: 'Kimi', model: 'kimi-k2.5' },
  { platform: 'deepseek', label: 'DeepSeek', model: 'deepseek-chat' },
] as const

const protocolHint = '固定 Anthropic 模式使用 Messages 地址。Kimi 和 DeepSeek 在 Responses 或自适应模式下配置 Responses 地址后使用原生 Responses。未配置 Responses 地址的旧 Kimi 账号和智谱账号继续通过 Chat 地址桥接 Responses。'

test.use({ serviceWorkers: 'block' })

async function fulfill(route: Route, data: unknown) {
  await route.fulfill({ json: { code: 0, message: 'success', data } })
}

// DataTable renders <tr data-row-id> at >=768px and stacked cards (no row id) below that.
function accountRow(page: Page, id: number, name: string) {
  if ((page.viewportSize()?.width ?? 0) >= 768) {
    return page.locator(`tr[data-row-id="${id}"]`)
  }
  return page.locator('div.rounded-lg.border')
    .filter({ hasText: name })
    .filter({ has: page.getByRole('button', { name: '编辑', exact: true }) })
}

async function mockAccounts(page: Page, model: string) {
  const state = {
    account: null as Account | null,
    created: null as CreateAccountRequest | null,
    updated: null as UpdateAccountRequest | null,
    testPath: '',
    testBody: null as { model_id: string; prompt: string } | null,
    externalRequests: [] as string[],
  }

  await page.addInitScript((savedAdmin) => {
    localStorage.setItem('auth_token', 'synthetic-v09-t46-token')
    localStorage.setItem('auth_user', JSON.stringify(savedAdmin))
    localStorage.setItem('sub2api_locale', 'zh')
    localStorage.setItem('admin_guide_46_admin_v4_interactive', 'true')
  }, admin)

  // All API responses are local fixtures. Unexpected external resources are
  // aborted before a socket can be opened, including requests from popups.
  await page.context().route('**/*', async (route) => {
    const request = route.request()
    const url = new URL(request.url())
    if (!['127.0.0.1', 'localhost', '[::1]'].includes(url.hostname)) {
      state.externalRequests.push(request.url())
      await route.abort('blockedbyclient')
      return
    }
    const path = url.pathname
    const method = request.method()
    if (path === '/setup/status') {
      await fulfill(route, { needs_setup: false })
      return
    }
    if (!path.startsWith('/api/')) {
      await route.continue()
      return
    }
    if (path === '/api/v1/auth/me') {
      await fulfill(route, admin)
      return
    }
    if (path === '/api/v1/settings/public') {
      await fulfill(route, { site_name: 'T46 browser tests', custom_menu_items: [] })
      return
    }
    if (path.endsWith('/admin/groups/all') || path.endsWith('/admin/proxies/all')) {
      await fulfill(route, [])
      return
    }
    if (path === '/api/v1/admin/accounts' && method === 'GET') {
      await fulfill(route, {
        items: state.account ? [state.account] : [],
        total: state.account ? 1 : 0,
        page: 1,
        page_size: 20,
        total_pages: state.account ? 1 : 0,
      })
      return
    }
    if (path === '/api/v1/admin/accounts' && method === 'POST') {
      const payload: CreateAccountRequest = request.postDataJSON()
      state.created = payload
      const { api_key: _syntheticKey, ...credentials } = payload.credentials
      state.account = {
        ...payload,
        id: 4600,
        credentials,
        credentials_status: { has_api_key: true },
        extra: payload.extra || {},
        proxy_id: null,
        concurrency: 1,
        priority: 1,
        status: 'active',
        error_message: null,
        last_used_at: null,
        expires_at: null,
        auto_pause_on_expired: false,
        schedulable: true,
        created_at: '2026-12-11T00:00:00Z',
        updated_at: '2026-12-11T00:00:00Z',
      }
      await fulfill(route, state.account)
      return
    }
    if (path === '/api/v1/admin/accounts/4600') {
      if (method === 'PUT') {
        const payload: UpdateAccountRequest = request.postDataJSON()
        state.updated = payload
        state.account = { ...state.account!, ...payload } as Account
      }
      await fulfill(route, state.account)
      return
    }
    if (path === '/api/v1/admin/accounts/4600/models') {
      await fulfill(route, [{ id: model, display_name: model, type: 'model' }])
      return
    }
    if (path === '/api/v1/admin/accounts/4600/test' && method === 'POST') {
      state.testPath = path
      state.testBody = request.postDataJSON()
      await route.fulfill({
        contentType: 'text/event-stream',
        body: [
          { type: 'test_start', model },
          { type: 'content', text: 'mocked local account test' },
          { type: 'test_complete', success: true },
        ].map(event => `data: ${JSON.stringify(event)}\n\n`).join(''),
      })
      return
    }
    await fulfill(route, {})
  })
  return state
}

for (const provider of providers) {
  test(`V09-T46 ${provider.label} Responses account create/edit and platform account test entry`, async ({ page }, testInfo) => {
    const state = await mockAccounts(page, provider.model)
    const name = `T46 ${provider.label} Responses`
    const baseURL = `https://${provider.platform}.example.test/v1`
    const responsesURL = `https://${provider.platform}-responses.example.test/v1`
    const editedResponsesURL = `https://${provider.platform}-edited.example.test/v1`
    await page.goto('/admin/accounts')
    await page.getByRole('button', { name: '添加账号', exact: true }).click()

    const createDialog = page.getByRole('dialog', { name: '添加账号', exact: true })
    await createDialog.locator('[data-tour="account-form-name"]').fill(name)
    await createDialog.getByRole('button', { name: provider.label, exact: true }).click()
    await expect(createDialog.getByText(protocolHint, { exact: true })).toBeVisible()
    await createDialog.locator('select').filter({ has: page.locator('option[value="responses"]') }).selectOption('responses')
    await createDialog.locator('input[type="password"]').first().fill(`synthetic-${provider.platform}-key`)
    await createDialog.getByPlaceholder(provider.platform === 'kimi' ? 'https://api.moonshot.cn' : 'https://api.deepseek.com', { exact: true }).fill(baseURL)
    await createDialog.getByPlaceholder('Responses 端点 Base URL（Kimi / DeepSeek 原生）', { exact: true }).fill(responsesURL)
    await createDialog.locator('[data-tour="account-form-submit"]').click()

    await expect.poll(() => state.created).toMatchObject({
      name,
      platform: provider.platform,
      type: 'apikey',
      credentials: {
        api_key: `synthetic-${provider.platform}-key`,
        api_protocol: 'responses',
        base_url: baseURL,
        api_base_urls: { responses: responsesURL },
      },
    })
    await expect(createDialog).toBeHidden()
    const row = accountRow(page, 4600, name)
    await expect(row).toContainText(name)
    // The table's upstream-site link follows this account's platform/base URL.
    // Provider-specific probe URL construction is covered by backend tests.
    await expect(row.getByRole('link')).toHaveAttribute('href', new URL(baseURL).origin)
    await row.getByRole('button', { name: '编辑', exact: true }).click()

    const editDialog = page.getByRole('dialog', { name: '编辑账号', exact: true })
    await expect(editDialog.getByText(protocolHint, { exact: true })).toBeVisible()
    const protocolSelect = editDialog.locator('select').filter({ has: page.locator('option[value="responses"]') })
    await expect(protocolSelect).toHaveValue('responses')
    const editResponsesEndpoint = editDialog.getByPlaceholder('Responses 端点 Base URL（Kimi / DeepSeek 原生）', { exact: true })
    await expect(editResponsesEndpoint).toHaveValue(responsesURL)
    // The mock response redacts the key, exercising normal edit preservation.
    await expect(editDialog.locator('input[type="password"]').first()).toHaveValue('')
    await editResponsesEndpoint.fill(editedResponsesURL)
    await editResponsesEndpoint.evaluate(input => input.scrollIntoView({ block: 'center' }))
    const editScreenshot = testInfo.outputPath(`${provider.platform}-responses-edit.png`)
    await editDialog.screenshot({ path: editScreenshot, animations: 'disabled' })
    await testInfo.attach('responses-account-edit', { path: editScreenshot, contentType: 'image/png' })
    await editDialog.locator('[data-tour="account-form-submit"]').click()
    await expect.poll(() => state.updated).toMatchObject({
      credentials: {
        api_protocol: 'responses',
        base_url: baseURL,
        api_base_urls: { responses: editedResponsesURL },
      },
    })
    expect(state.updated?.credentials).not.toHaveProperty('api_key')
    await expect(editDialog).toBeHidden()

    // Reload through normal list/detail routes to check persisted edit hydration.
    await page.reload()
    await row.getByRole('button', { name: '编辑', exact: true }).click()
    await expect(protocolSelect).toHaveValue('responses')
    await expect(editResponsesEndpoint).toHaveValue(editedResponsesURL)
    await editDialog.getByRole('button', { name: '取消', exact: true }).click()
    await expect(editDialog).toBeHidden()
    await row.getByRole('button', { name: '更多', exact: true }).click()
    await page.getByRole('button', { name: '测试连接', exact: true }).click()

    const testDialog = page.getByRole('dialog', { name: '测试账号连接', exact: true })
    await expect(testDialog.locator('button.select-trigger')).toContainText(provider.model)
    await testDialog.getByRole('button', { name: '开始测试', exact: true }).click()
    await expect(testDialog.getByText('测试完成！')).toBeVisible()
    expect(state.testPath).toBe('/api/v1/admin/accounts/4600/test')
    expect(state.testBody).toEqual({ model_id: provider.model, prompt: '' })
    await expect(testDialog.getByText('mocked local account test')).toBeVisible()
    expect(state.externalRequests).toEqual([])
    const testScreenshot = testInfo.outputPath(`${provider.platform}-responses-test.png`)
    await testDialog.screenshot({ path: testScreenshot, animations: 'disabled' })
    await testInfo.attach('responses-account-test', { path: testScreenshot, contentType: 'image/png' })
  })
}
