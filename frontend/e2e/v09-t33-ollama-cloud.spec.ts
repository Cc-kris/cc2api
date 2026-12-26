import { expect, test, type Page } from '@playwright/test'
import type { Account, CreateAccountRequest, UpdateAccountRequest } from '../src/types'

const admin = { id: 33, username: 'fixture-admin', email: 'admin@example.test', role: 'admin', balance: 0, concurrency: 1, status: 'active' }
const now = '2026-12-11T01:00:00Z'
const path = '/api/v1/admin/accounts'
const sessionLabel = 'Ollama Cloud session cookie (optional)'
const officialLabel = 'Official Ollama Cloud usage'

test.use({ serviceWorkers: 'block', locale: 'en-US' })

async function mockAccounts(page: Page) {
  const state = {
    accounts: [] as Account[],
    created: [] as CreateAccountRequest[],
    updated: [] as UpdateAccountRequest[],
    usageReads: [] as number[],
    external: [] as string[]
  }
  await page.addInitScript((user) => {
    localStorage.setItem('auth_token', 'synthetic-admin-token')
    localStorage.setItem('auth_user', JSON.stringify(user))
    localStorage.setItem('sub2api_locale', 'en')
    localStorage.setItem('admin_guide_33_admin_v4_interactive', 'true')
  }, admin)
  await page.context().route('**/*', async (route) => {
    const request = route.request()
    const url = new URL(request.url())
    if (url.hostname !== '127.0.0.1') {
      state.external.push(url.origin)
      await route.abort('blockedbyclient')
      return
    }
    const fulfill = (data: unknown) => route.fulfill({ json: { code: 0, message: 'success', data } })
    if (url.pathname === '/setup/status') return fulfill({ needs_setup: false })
    if (!url.pathname.startsWith('/api/')) return route.continue()
    if (url.pathname === '/api/v1/auth/me') return fulfill(admin)
    if (url.pathname === '/api/v1/settings/public') return fulfill({ site_name: 'Ollama browser test', custom_menu_items: [] })
    if (url.pathname.endsWith('/all') || url.pathname.endsWith('/tls-fingerprint-profiles')) return fulfill([])
    if (url.pathname === path) {
      if (request.method() === 'POST') {
        const input: CreateAccountRequest = request.postDataJSON()
        state.created.push(input)
        const { api_key, session_cookie, ...credentials } = input.credentials
        const account: Account = {
          ...input, id: state.accounts.length + 1, credentials,
          credentials_status: { has_api_key: !!api_key, has_session_cookie: !!session_cookie },
          extra: input.extra || {}, proxy_id: null, concurrency: 1, priority: 1, status: 'active',
          error_message: null, last_used_at: null, expires_at: null, auto_pause_on_expired: false,
          schedulable: true, created_at: now, updated_at: now
        }
        state.accounts.push(account)
        return fulfill(account)
      }
      const items = state.accounts.map(({ credentials, credentials_status, ...account }) => ({
        ...account,
        ollama_cloud_usage_eligible: credentials?.base_url === 'https://ollama.com/v1',
        ollama_cloud_session_configured: credentials_status?.has_session_cookie === true
      }))
      expect(url.searchParams.get('lite')).toBe('1')
      return fulfill({ items, total: state.accounts.length, page: 1, page_size: 20, total_pages: 1 })
    }
    const usage = (id: number) => {
      state.usageReads.push(id)
      const account = state.accounts.find((item) => item.id === id)
      if (account?.credentials_status?.has_session_cookie) return {
        source: 'official', updated_at: now,
        five_hour: { utilization: 12.5, resets_at: '2026-12-11T05:00:00Z', remaining_seconds: 14400 },
        seven_day: { utilization: 42, resets_at: null, remaining_seconds: 0 }
      }
      return {
        source: 'estimate', updated_at: now,
        five_hour: { utilization: 0, resets_at: null, remaining_seconds: 0,
          window_stats: { requests: 3, tokens: 3200, cost: 0, standard_cost: 0, user_cost: 0 } }
      }
    }
    if (url.pathname === `${path}/usage/batch`) {
      const { account_ids } = request.postDataJSON() as { account_ids: number[] }
      return fulfill({ usage: Object.fromEntries(account_ids.map(id => [id, usage(id)])), errors: {} })
    }
    const match = /^\/api\/v1\/admin\/accounts\/(\d+)(\/usage)?$/.exec(url.pathname)
    if (match) {
      const id = Number(match[1])
      if (match[2]) return fulfill(usage(id))
      const account = state.accounts.find(item => item.id === id)!
      if (request.method() === 'PUT') {
        const input: UpdateAccountRequest = request.postDataJSON()
        state.updated.push(input)
        const { api_key, session_cookie, ...credentials } = input.credentials ?? {}
        const credentials_status = { ...account.credentials_status }
        if (api_key !== undefined) credentials_status.has_api_key = !!api_key
        if (session_cookie !== undefined) credentials_status.has_session_cookie = !!session_cookie
        Object.assign(account, input, {
          credentials, credentials_status,
          load_factor: input.load_factor && input.load_factor > 0 ? input.load_factor : null,
          proxy_id: input.proxy_id || null,
          expires_at: input.expires_at || null
        })
      }
      return fulfill(account)
    }
    return fulfill({ stats: {} })
  })
  return state
}

for (const provider of ['Ollama Cloud', 'Kimi'] as const) {
  test(`${provider} offers redacted Ollama session editing and renders official and estimated usage`, async ({ page }) => {
    const state = await mockAccounts(page)
    await page.goto('/admin/accounts')
    await page.getByRole('button', { name: 'Create Account', exact: true }).click()
    const create = page.getByRole('dialog', { name: 'Create Account' })
    await create.locator('[data-tour="account-form-name"]').fill(`Usage fixture for ${provider}`)
    await create.getByRole('button', { name: provider, exact: true }).click()
    const base = create.getByPlaceholder(provider === 'Kimi' ? 'https://api.moonshot.cn' : 'https://ollama.com', { exact: true })
    const session = create.getByLabel(sessionLabel, { exact: true })
    await base.fill('https://ollama.com.example.test/v1')
    await expect(session).toHaveCount(0)
    await base.fill('https://ollama.com/v1')
    await expect(session).toHaveAttribute('type', 'password')
    await create.locator('input[type="password"]').first().fill('synthetic-model-api-key')
    await session.fill('session=synthetic-create')
    await create.locator('[data-tour="account-form-submit"]').click()

    await expect.poll(() => state.created[0]?.credentials).toMatchObject({ api_key: 'synthetic-model-api-key', session_cookie: 'session=synthetic-create' })
    const accounts = page.getByRole('main')
    await expect(accounts.getByText(`Usage fixture for ${provider}`, { exact: true })).toBeVisible()
    await expect(accounts.getByText(officialLabel, { exact: true })).toBeVisible()
    await expect(accounts.getByText('12.5%', { exact: true })).toBeVisible()
    await expect(accounts.getByText('42%', { exact: true })).toBeVisible()
    await expect(accounts.getByText(/^Resets /)).toBeVisible()
    const refresh = accounts.getByRole('button', { name: 'Refresh', exact: true })
    const refreshed = page.waitForResponse(response => new URL(response.url()).pathname === path && response.request().method() === 'GET')
    await refresh.click()
    await refreshed
    await expect(refresh).toBeEnabled()
    await expect(accounts.getByText(officialLabel, { exact: true })).toBeVisible()
    expect(state.usageReads).toEqual([1])

    const openEdit = async () => {
      await accounts.getByRole('button', { name: 'Edit', exact: true }).click()
      return page.getByRole('dialog', { name: 'Edit Account' })
    }
    let edit = await openEdit()
    await expect(edit.getByLabel(sessionLabel, { exact: true })).toHaveValue('')
    await expect(edit.getByText(/A session is saved/)).toBeVisible()
    await edit.locator('[data-tour="account-form-submit"]').click()
    await expect(edit).toBeHidden()
    expect(state.updated[0]?.credentials).not.toHaveProperty('session_cookie')
    expect(state.updated[0]?.credentials).not.toHaveProperty('api_key')

    edit = await openEdit()
    await edit.getByLabel(sessionLabel, { exact: true }).fill('session=synthetic-replacement')
    await edit.locator('[data-tour="account-form-submit"]').click()
    await expect(edit).toBeHidden()
    expect(state.updated[1]?.credentials?.session_cookie).toBe('session=synthetic-replacement')

    edit = await openEdit()
    const replacement = edit.getByLabel(sessionLabel, { exact: true })
    await expect(replacement).toHaveValue('')
    await edit.getByRole('checkbox', { name: 'Remove saved Ollama Cloud session' }).check()
    await expect(replacement).toBeDisabled()
    await edit.locator('[data-tour="account-form-submit"]').click()
    await expect(edit).toBeHidden()
    expect(state.updated[2]?.credentials?.session_cookie).toBe('')
    await expect(accounts.getByText('Local estimate · 5 hours', { exact: true })).toBeVisible()
    await expect(accounts.getByText('3 requests · 3,200 tokens', { exact: true })).toBeVisible()
    await expect(accounts.getByText(officialLabel, { exact: true })).toHaveCount(0)
    expect(state.external).toEqual([])
  })
}
