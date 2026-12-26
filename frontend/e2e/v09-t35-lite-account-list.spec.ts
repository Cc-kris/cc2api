import { mkdirSync } from 'node:fs'
import { expect, test, type Page, type TestInfo } from '@playwright/test'

const ARTIFACT_DIR = process.env.V09_T35_ARTIFACT_DIR || '/tmp/v09-t35-e2e'
const ACCOUNTS_PATH = '/api/v1/admin/accounts'
const admin = { id: 35, username: 'fixture-admin', email: 'admin@example.test', role: 'admin', balance: 0, concurrency: 1, status: 'active' }
const now = '2026-12-11T01:00:00Z'
const groups = [
  { id: 1, name: 'Synthetic Group Alpha', platform: 'openai', status: 'active', rate_multiplier: 1 },
  { id: 2, name: 'Synthetic Group Beta', platform: 'openai', status: 'active', rate_multiplier: 1 }
]

type LiteRow = Record<string, unknown> & { id: number; name: string; platform: string; group_ids: number[] }
type Hit = { params: URLSearchParams; ifNoneMatch: string | null; status: number }

mkdirSync(ARTIFACT_DIR, { recursive: true })
test.use({ serviceWorkers: 'block', locale: 'en-US' })

// Mirrors the lite row DTO in backend/internal/handler/dto/account_list_item.go.
// It has no credentials, credentials_status, groups or account_groups, only group_ids.
function liteRow(id: number): LiteRow {
  const ollama = id % 3 === 0
  return {
    id,
    name: `Lite account ${String(id).padStart(2, '0')}`,
    notes: null,
    platform: ollama ? 'ollama' : 'openai',
    type: 'apikey',
    ollama_cloud_usage_eligible: ollama && id % 2 === 0,
    ollama_cloud_session_configured: id === 6,
    extra: {},
    proxy_id: null,
    concurrency: 1,
    priority: 1,
    rate_multiplier: 1,
    upstream_cost_multiplier: null,
    upstream_cost_multiplier_updated_at: null,
    status: 'active',
    error_message: '',
    last_used_at: null,
    expires_at: null,
    auto_pause_on_expired: false,
    created_at: now,
    updated_at: now,
    schedulable: true,
    group_ids: id % 2 ? [1] : [2],
    current_concurrency: 0
  }
}

async function installMocks(page: Page) {
  const state = {
    rows: Array.from({ length: 25 }, (_, index) => liteRow(index + 1)),
    version: 1,
    hits: [] as Hit[],
    detailReads: [] as string[],
    external: [] as string[],
    pageErrors: [] as string[]
  }
  page.on('pageerror', (error) => state.pageErrors.push(error.message))
  await page.addInitScript((user) => {
    localStorage.setItem('auth_token', 'synthetic-admin-token')
    localStorage.setItem('auth_user', JSON.stringify(user))
    localStorage.setItem('sub2api_locale', 'en')
    localStorage.setItem('admin_guide_35_admin_v4_interactive', 'true')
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
    if (url.pathname === '/api/v1/settings/public') return fulfill({ site_name: 'Lite list fixture', custom_menu_items: [] })
    if (url.pathname.endsWith('/groups/all')) return fulfill(groups)
    if (url.pathname.endsWith('/all') || url.pathname.endsWith('/tls-fingerprint-profiles')) return fulfill([])
    if (url.pathname === `${ACCOUNTS_PATH}/usage/batch`) {
      const { account_ids } = request.postDataJSON() as { account_ids: number[] }
      return fulfill({ usage: {}, errors: Object.fromEntries(account_ids.map(id => [id, 'synthetic: not in lite fixture'])) })
    }
    if (url.pathname === ACCOUNTS_PATH && request.method() === 'GET') {
      const params = url.searchParams
      const ifNoneMatch = request.headers()['if-none-match'] ?? null
      const etag = `"t35-v${state.version}${url.search}"`
      const search = params.get('search') ?? ''
      const platform = params.get('platform') ?? ''
      const direction = params.get('sort_order') === 'desc' ? -1 : 1
      const byId = params.get('sort_by') === 'id'
      const rows = state.rows
        .filter(row => (!search || row.name.includes(search)) && (!platform || row.platform === platform))
        .sort((a, b) => byId ? (a.id - b.id) * direction : a.name.localeCompare(b.name) * direction)
      const page = Number(params.get('page') || 1)
      const pageSize = Number(params.get('page_size') || 20)
      const includeScore = params.get('include_scheduler_score') === 'true'
      const items = rows
        .slice((page - 1) * pageSize, page * pageSize)
        .map(row => includeScore ? { ...row, scheduler_scores: [{ group_id: null, score: 0.87 }] } : row)
      const status = ifNoneMatch === etag ? 304 : 200
      state.hits.push({ params, ifNoneMatch, status })
      const headers = { ETag: etag, Vary: 'If-None-Match' }
      if (status === 304) return route.fulfill({ status: 304, headers })
      return route.fulfill({
        status: 200,
        headers,
        json: { code: 0, message: 'success', data: { items, total: rows.length, page, page_size: pageSize, pages: Math.ceil(rows.length / pageSize) } }
      })
    }
    const detail = /^\/api\/v1\/admin\/accounts\/(\d+)$/.exec(url.pathname)
    if (detail) {
      state.detailReads.push(url.pathname)
      return fulfill(state.rows.find(row => row.id === Number(detail[1])))
    }
    if (url.pathname.startsWith(`${ACCOUNTS_PATH}/`)) return fulfill({ source: 'estimate', updated_at: now })
    return fulfill({ stats: {} })
  })
  return state
}

const isMobile = (testInfo: TestInfo) => testInfo.project.name === 'mobile-chrome'

test('lite list requests lite=1 and renders redacted rows with group names from group_ids', async ({ page }, testInfo) => {
  const state = await installMocks(page)
  await page.goto('/admin/accounts')
  await expect.poll(() => state.hits.length).toBeGreaterThan(0)
  const first = state.hits[0].params
  expect(first.get('lite')).toBe('1')
  expect(first.get('include_scheduler_score')).toBe('false')
  expect(first.get('page_size')).toBe('20')

  const main = page.getByRole('main')
  if (isMobile(testInfo)) {
    await expect(page.getByRole('table')).toBeHidden()
    await expect(main.getByText('Lite account 01', { exact: true })).toBeVisible()
    await expect(main.getByText('Lite account 06', { exact: true })).toBeVisible()
    await expect(main.getByText('Synthetic Group Beta').first()).toBeVisible()
  } else {
    await expect(page.getByRole('table')).toBeVisible()
    await expect(main.getByText('Lite account 01', { exact: true })).toBeVisible()
    // The desktop table virtualizes rows, so rows near the bottom of page 1 are not in the DOM.
    await expect(main.getByText('Lite account 25', { exact: true })).toHaveCount(0)
    await expect(main.getByText('Synthetic Group Alpha').first()).toBeVisible()
    await expect(main.getByText('Synthetic Group Beta').first()).toBeVisible()
  }
  // Group names come from group_ids plus the groups list, so the list never needs the per-account detail route.
  expect(state.detailReads).toEqual([])
  expect(await main.innerText()).not.toContain('session=')
  await page.screenshot({ path: `${ARTIFACT_DIR}/${testInfo.project.name}-lite-list.png`, fullPage: true })
  expect(state.pageErrors).toEqual([])
  expect(state.external).toEqual([])
})

test('lite list paginates through the server pages', async ({ page }, testInfo) => {
  const state = await installMocks(page)
  await page.goto('/admin/accounts')
  await expect.poll(() => state.hits.length).toBeGreaterThan(0)
  const main = page.getByRole('main')
  if (isMobile(testInfo)) {
    await expect(main.getByText('Lite account 18', { exact: true })).toBeVisible()
  } else {
    await expect(main.getByText('Lite account 01', { exact: true })).toBeVisible()
  }
  await main.getByRole('button', { name: 'Next', exact: true }).first().click()
  await expect.poll(() => state.hits.at(-1)?.params.get('page')).toBe('2')
  // Page 2 holds accounts 21-25. The mobile check uses 24, which is inside the card list window.
  await expect(main.getByText(isMobile(testInfo) ? 'Lite account 24' : 'Lite account 21', { exact: true })).toBeVisible()
  await expect(main.getByText('Lite account 01', { exact: true })).toHaveCount(0)
  expect(state.hits.at(-1)?.params.get('lite')).toBe('1')
  expect(state.pageErrors).toEqual([])
  expect(state.external).toEqual([])
})

test('lite list sends the sort order and reuses the ETag on auto-refresh', async ({ page }, testInfo) => {
  test.setTimeout(60_000)
  test.skip(isMobile(testInfo), 'the sortable column headers are only rendered in the table view')
  const state = await installMocks(page)
  await page.addInitScript(() => localStorage.setItem('account-auto-refresh', JSON.stringify({ enabled: true, interval_seconds: 5 })))
  await page.goto('/admin/accounts')
  await expect.poll(() => state.hits.length).toBeGreaterThan(0)
  const main = page.getByRole('main')

  // The initial sort is name asc, so one click on the header flips it. The test reads the order it sent rather than assuming one.
  const nameHeader = page.getByRole('columnheader', { name: /^Name/ })
  const before = state.hits.at(-1)?.params.get('sort_order')
  await nameHeader.click()
  await expect.poll(() => state.hits.at(-1)?.params.get('sort_order')).not.toBe(before)
  await expect.poll(() => state.hits.at(-1)?.params.get('sort_by')).toBe('name')
  const order = state.hits.at(-1)!.params.get('sort_order')
  if (order === 'desc') {
    await expect(main.getByText('Lite account 25', { exact: true })).toBeVisible()
    await expect(main.getByText('Lite account 01', { exact: true })).toHaveCount(0)
  } else {
    await expect(main.getByText('Lite account 01', { exact: true })).toBeVisible()
    await expect(main.getByText('Lite account 25', { exact: true })).toHaveCount(0)
  }

  // The first auto-refresh has no validator yet. The next one sends If-None-Match and gets 304 with no body.
  await expect.poll(() => state.hits.some(hit => hit.ifNoneMatch !== null), { timeout: 30_000 }).toBe(true)
  const conditional = state.hits.find(hit => hit.ifNoneMatch !== null)!
  expect(conditional.status).toBe(304)
  expect(conditional.params.get('lite')).toBe('1')
  expect(conditional.params.get('include_scheduler_score')).toBe('false')

  // Changing the row and bumping the version gives a 200 with a new ETag, and the row must update.
  // Rename the first row in the current order, since the virtualized table only renders rows near the top.
  const target = order === 'desc' ? state.rows[24] : state.rows[0]
  target.name = `${String(target.name)} renamed`
  state.version++
  await expect(main.getByText(String(target.name), { exact: true })).toBeVisible({ timeout: 30_000 })
  expect(state.pageErrors).toEqual([])
  expect(state.external).toEqual([])
})

test('scheduler score is requested only after its column is shown', async ({ page }, testInfo) => {
  test.skip(isMobile(testInfo), 'the column menu is only reachable in the table view')
  const state = await installMocks(page)
  await page.goto('/admin/accounts')
  await expect.poll(() => state.hits.length).toBeGreaterThan(0)
  expect(state.hits.every(hit => hit.params.get('include_scheduler_score') === 'false')).toBe(true)

  await page.getByRole('button', { name: 'More Actions', exact: true }).click()
  await page.getByRole('button', { name: 'Scheduler score', exact: true }).click()
  await expect.poll(() => state.hits.at(-1)?.params.get('include_scheduler_score')).toBe('true')
  await expect(page.getByRole('main').getByText('0.87', { exact: true }).first()).toBeVisible()
  expect(state.pageErrors).toEqual([])
  expect(state.external).toEqual([])
})

// E2E-only labels for this fixture. They are not product translations: the spec has to
// assert real localized text without importing the whole locale bundle into Playwright.
const LOCALE_LABELS = {
  en: { next: 'Next', name: 'Name' },
  zh: { next: '下一页', name: '名称' },
  ru: { next: 'Следующий', name: 'Name' },
  fr: { next: 'Suivant', name: 'Name' },
  de: { next: 'Weiter', name: 'Name' }
} as const

for (const locale of ['en', 'zh', 'ru', 'fr', 'de'] as const) {
  test(`lite list renders its rows in the ${locale} locale`, async ({ page }, testInfo) => {
    const state = await installMocks(page)
    await page.addInitScript((value) => localStorage.setItem('sub2api_locale', value), locale)
    await page.goto('/admin/accounts')
    await expect.poll(() => state.hits.length).toBeGreaterThan(0)
    const main = page.getByRole('main')
    const row = isMobile(testInfo) ? 'Lite account 06' : 'Lite account 01'
    await expect(main.getByText(row, { exact: true })).toBeVisible()

    // The row is fixture data; the table header and the paginator come from the locale bundle.
    // The card layout on mobile has no table header, so it asserts the paginator alone.
    if (!isMobile(testInfo)) {
      await expect(page.getByRole('columnheader', { name: LOCALE_LABELS[locale].name, exact: true })).toBeVisible()
    }
    const next = main.getByRole('button', { name: LOCALE_LABELS[locale].next, exact: true }).first()
    await expect(next).toBeVisible()
    await next.click()
    await expect.poll(() => state.hits.at(-1)?.params.get('page')).toBe('2')
    if (!isMobile(testInfo)) {
      // A locale that silently fell back to English would also show 'Next'; this pins the localized label.
      await expect(main.getByRole('button', { name: 'Next', exact: true })).toHaveCount(locale === 'en' ? 1 : 0)
    }
    await expect(main.getByText(isMobile(testInfo) ? 'Lite account 24' : 'Lite account 21', { exact: true })).toBeVisible()
    await page.screenshot({ path: `${ARTIFACT_DIR}/${testInfo.project.name}-${locale}-lite-list.png`, fullPage: true })
    expect(state.pageErrors).toEqual([])
    expect(state.external).toEqual([])
  })
}
