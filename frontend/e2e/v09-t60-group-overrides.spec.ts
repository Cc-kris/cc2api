import { expect, test } from '@playwright/test'

test.use({ serviceWorkers: 'block', locale: 'en-US' })

const admin = {
  id: 60, username: 'fixture-admin', email: 'admin@example.test', role: 'admin',
  balance: 0, concurrency: 1, status: 'active'
}
const group = {
  id: 60, name: 'Override fixture', platform: 'openai', status: 'active',
  rate_multiplier: 1, subscription_type: 'standard', account_count: 0,
  created_at: '2026-12-14T00:00:00Z', updated_at: '2026-12-14T00:00:00Z'
}

for (const action of ['Rate Multipliers', 'RPM Overrides']) {
  test(`${action}: a late search cannot replace results after reopening`, async ({ page, baseURL }) => {
    const external: string[] = []
    const errors: string[] = []
    const writes: string[] = []
    let releaseOld!: () => void
    const held = new Promise<void>(resolve => { releaseOld = resolve })
    const origin = new URL(baseURL!).origin
    page.on('pageerror', error => errors.push(error.message))
    await page.addInitScript(user => {
      localStorage.setItem('auth_token', 'synthetic-admin-token')
      localStorage.setItem('auth_user', JSON.stringify(user))
      localStorage.setItem('sub2api_locale', 'en')
      localStorage.setItem('admin_guide_60_admin_v4_interactive', 'true')
    }, admin)
    await page.context().route('**/*', async route => {
      const request = route.request()
      const url = new URL(request.url())
      if (url.origin !== origin) {
        external.push(url.origin)
        return route.abort('blockedbyclient')
      }
      const respond = (data: unknown) => route.fulfill({ json: { code: 0, message: 'success', data } })
      const list = (items: unknown[]) => respond({ items, total: items.length, page: 1, page_size: 20, pages: 1 })
      if (url.pathname === '/setup/status') return respond({ needs_setup: false })
      if (!url.pathname.startsWith('/api/')) return route.continue()
      if (request.method() !== 'GET') {
        writes.push(`${request.method()} ${url.pathname}`)
        return route.abort()
      }
      switch (url.pathname) {
        case '/api/v1/auth/me': return respond(admin)
        case '/api/v1/settings/public': return respond({ site_name: 'Groups fixture', custom_menu_items: [] })
        case '/api/v1/admin/groups': return list([group])
        case '/api/v1/admin/groups/all': return respond([group])
        case '/api/v1/admin/groups/60/rate-multipliers': return respond([])
        case '/api/v1/admin/users': {
          const query = url.searchParams.get('search')
          if (query === 'old') await held
          return list([{ id: query === 'old' ? 1 : 2, email: `${query}@example.test`, status: 'active' }])
        }
        default: return respond({})
      }
    })

    await page.goto('/admin/groups')
    const launch = page.getByRole('button', { name: action, exact: true })
    const dialog = page.getByRole('dialog', { name: `Group ${action}` })
    const search = dialog.getByPlaceholder('Search user email...')
    const isOldSearch = (raw: string) => {
      const url = new URL(raw)
      return url.pathname === '/api/v1/admin/users' && url.searchParams.get('search') === 'old'
    }
    try {
      await launch.click()
      const started = page.waitForRequest(request => isOldSearch(request.url()))
      await search.fill('old')
      await started
      await dialog.getByRole('button', { name: 'Close modal' }).click()
      await expect(dialog).toBeHidden()
      await launch.click()
      await expect(search).toHaveValue('')
      await search.fill('current')
      const current = dialog.getByText('current@example.test', { exact: true })
      await expect(current).toBeVisible()
      const completed = page.waitForResponse(response => isOldSearch(response.url()))
      releaseOld()
      await (await completed).finished()
      // Let the XHR callback and Vue's render queue settle before checking for stale options.
      await page.evaluate(() => new Promise<void>(resolve => {
        requestAnimationFrame(() => requestAnimationFrame(() => resolve()))
      }))
      await expect(dialog.getByText('old@example.test', { exact: true })).toHaveCount(0)
      await current.click()
      await expect(search).toHaveValue('current@example.test')
      expect(writes).toEqual([])
      expect(errors).toEqual([])
      expect(external).toEqual([])
    } finally {
      releaseOld()
    }
  })
}
