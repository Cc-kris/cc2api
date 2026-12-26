import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { nextTick } from 'vue'
import AccountsView from '../AccountsView.vue'
import AccountUsageCell from '@/components/account/AccountUsageCell.vue'
import type { BatchAccountUsageResponse } from '@/api/admin/accounts'
import type { AccountUsageInfo } from '@/types'

const { list, listWithEtag, getById, getBatchUsage, getUsage } = vi.hoisted(() => ({
  list: vi.fn(), listWithEtag: vi.fn(), getById: vi.fn(), getBatchUsage: vi.fn(), getUsage: vi.fn()
}))
vi.mock('@/api/admin', () => ({ adminAPI: {
  accounts: { list, listWithEtag, getById, getBatchUsage, getUsage, getBatchTodayStats: async () => ({ stats: {} }) },
  proxies: { getAll: async () => [] }, groups: { getAll: async () => [] }
} }))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({}) }))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => ({ token: 'fixture' }) }))
vi.mock('vue-i18n', async importOriginal => ({
  ...await importOriginal<typeof import('vue-i18n')>(), useI18n: () => ({ t: (key: string) => key, locale: { value: 'en' } })
}))

enableAutoUnmount(afterEach)

function account(id: number, platform = 'openai', type = 'oauth') {
  return { id, platform, type, name: `Fixture ${id}`, status: 'active', schedulable: true }
}
function page(items: unknown[]) { return { items, total: 5, pages: 3 } }
function usage(utilization: number): AccountUsageInfo { return { five_hour: { utilization, resets_at: null } } }
function deferred<T>() {
  let resolve!: (result: T) => void
  const promise = new Promise<T>(done => { resolve = done })
  return { promise, resolve }
}

let media: EventTarget & { matches: boolean }
let intersect: Array<() => void>
function setDesktop(matches: boolean) {
  media.matches = matches
  media.dispatchEvent(Object.assign(new Event('change'), { matches }))
}

function mountView() {
  return mount(AccountsView, { global: { stubs: {
    AppLayout: { template: '<main><slot /></main>' },
    TablePageLayout: { template: '<div><slot name="filters" /><slot name="table" /><slot name="pagination" /></div>' },
    DataTable: {
      props: ['columns', 'data'],
      template: `<div v-if="columns.some(column => column.key === 'usage')">
        <div v-for="row in data.slice(0, 20)" :key="row.id" :data-test="'row-' + row.id">
          <slot name="cell-platform_type" :row="row" />
          <slot name="cell-usage" :row="row" />
        </div>
      </div>`
    },
    PlatformTypeBadge: {
      props: ['platform', 'type', 'planType'],
      template: '<span data-test="plan-badge" :data-plan-type="planType || \'\'">{{ planType || "" }}</span>'
    },
    Pagination: { emits: ['update:page'], template: `<div><button data-test="p1" @click="$emit('update:page', 1)">one</button>
      <button data-test="p2" @click="$emit('update:page', 2)">two</button></div>` },
    AccountTableActions: { emits: ['refresh'], template: '<button data-test="refresh" @click="$emit(\'refresh\')">refresh</button>' },
    AccountTableFilters: { emits: ['update:searchQuery'], template: '<input data-test="search" @input="$emit(\'update:searchQuery\', $event.target.value)" />' },
    UsageProgressBar: { props: ['utilization'], template: '<output>{{ utilization }}</output>' },
    ConfirmDialog: true, AccountBulkActionsBar: true, AccountActionMenu: true, ImportDataModal: true,
    ReAuthAccountModal: true, AccountTestModal: true, AccountStatsModal: true, ScheduledTestsPanel: true,
    SyncFromCrsModal: true, TempUnschedStatusModal: true, ErrorPassthroughRulesModal: true,
    TLSFingerprintProfilesModal: true, CreateAccountModal: true,
    EditAccountModal: {
      props: ['show', 'account'],
      template: '<div v-if="show" data-test="edit-modal-stub" :data-account-updated="account?.extra?.grok_billing_snapshot?.usage_percent ?? \'\'" :data-codex-5h="account?.extra?.codex_5h_used_percent ?? \'\'" />'
    },
    BulkEditAccountModal: true,
    GrokQuotaProbeCell: true, Icon: true
  } } })
}

beforeEach(() => {
  localStorage.clear()
  list.mockReset().mockResolvedValue(page([account(1), account(2), account(3, 'openai', 'apikey')]))
  listWithEtag.mockReset().mockResolvedValue({ notModified: true })
  getById.mockReset()
  getBatchUsage.mockReset().mockResolvedValue({ usage: {}, errors: {} })
  getUsage.mockReset().mockResolvedValue(usage(45))
  media = Object.assign(new EventTarget(), { matches: true })
  vi.stubGlobal('matchMedia', () => media)
  intersect = []
  vi.stubGlobal('IntersectionObserver', class {
    constructor(callback: IntersectionObserverCallback) {
      intersect.push(() => callback([{ isIntersecting: true } as IntersectionObserverEntry], this as unknown as IntersectionObserver))
    }
    observe() {}
    disconnect() {}
  })
})
afterEach(() => { vi.unstubAllGlobals(); vi.useRealTimers() })

describe('desktop account usage batches', () => {
  it('renders partial success, retries only failed rows on revisit, and expires successes after five minutes', async () => {
    const now = Date.now()
    vi.spyOn(Date, 'now').mockReturnValue(now)
    list.mockImplementation(async (number: number) => page(number === 1 ? [account(1), account(2), account(3, 'openai', 'apikey')] : []))
    getBatchUsage.mockResolvedValueOnce({ usage: { 1: usage(12) }, errors: { 2: 'unavailable' } })
      .mockResolvedValueOnce({ usage: { 2: usage(23) }, errors: {} })
    const wrapper = mountView()
    try {
      await flushPromises()
      expect(getBatchUsage).toHaveBeenCalledTimes(1)
      expect(getBatchUsage).toHaveBeenLastCalledWith([1, 2], false, expect.any(AbortSignal))
      expect(getUsage).not.toHaveBeenCalled()
      expect(wrapper.get('[data-test="row-1"] output').text()).toBe('12')
      expect(wrapper.get('[data-test="row-2"]').text()).toContain('common.error')
      await wrapper.get('[data-test="p2"]').trigger('click')
      await flushPromises()
      vi.mocked(Date.now).mockReturnValue(now + 299_999)
      await wrapper.get('[data-test="p1"]').trigger('click')
      await flushPromises()
      expect(getBatchUsage).toHaveBeenLastCalledWith([2], false, expect.any(AbortSignal))
      expect(wrapper.get('[data-test="row-1"] output').text()).toBe('12')
      expect(wrapper.get('[data-test="row-2"] output').text()).toBe('23')
      await wrapper.get('[data-test="p2"]').trigger('click')
      await flushPromises()
      vi.mocked(Date.now).mockReturnValue(now + 300_000)
      await wrapper.get('[data-test="p1"]').trigger('click')
      await flushPromises()
      expect(getBatchUsage).toHaveBeenLastCalledWith([1], false, expect.any(AbortSignal))
    } finally { vi.mocked(Date.now).mockRestore() }
  })

  it('discards late page and filter results without caching them, including during filter debounce', async () => {
    const oldPage = deferred<BatchAccountUsageResponse>()
    const oldFilter = deferred<BatchAccountUsageResponse>()
    getBatchUsage.mockReturnValueOnce(oldPage.promise).mockReturnValueOnce(oldFilter.promise)
      .mockResolvedValue({ usage: { 4: usage(48) }, errors: {} })
    list.mockImplementation(async (number: number, _size: number, filters: { search: string }) =>
      page(filters.search ? [account(4)] : number === 1 ? [account(1)] : [account(2)]))
    const wrapper = mountView()
    await flushPromises()
    await wrapper.get('[data-test="p2"]').trigger('click')
    await flushPromises()
    expect(getBatchUsage.mock.calls[0][2].aborted).toBe(true)
    oldPage.resolve({ usage: { 1: usage(99) }, errors: {} })
    await wrapper.get('[data-test="search"]').setValue('new filter')
    expect(getBatchUsage.mock.calls[1][2].aborted).toBe(true)
    oldFilter.resolve({ usage: { 2: usage(98) }, errors: {} })
    await nextTick()
    expect(wrapper.find('[data-test="row-2"] output').exists()).toBe(false)
    await vi.waitFor(() => expect(wrapper.get('[data-test="row-4"] output').text()).toBe('48'))
    await wrapper.get('[data-test="search"]').setValue('')
    await vi.waitFor(() => expect(getBatchUsage).toHaveBeenLastCalledWith([1], false, expect.any(AbortSignal)))
    expect(wrapper.find('[data-test="row-1"] output').exists()).toBe(false)
  })

  it('forces manual refresh, retains good data on per-account failure, and rejects a stale refresh', async () => {
    const older = deferred<BatchAccountUsageResponse>()
    getBatchUsage.mockResolvedValueOnce({ usage: { 1: usage(11), 2: usage(22) }, errors: {} })
      .mockReturnValueOnce(older.promise)
      .mockResolvedValueOnce({ usage: { 1: usage(33) }, errors: { 2: 'unavailable' } })
    const wrapper = mountView()
    await flushPromises()
    await wrapper.get('[data-test="refresh"]').trigger('click')
    await flushPromises()
    expect(wrapper.get('[data-test="row-2"] output').text()).toBe('22')
    await wrapper.get('[data-test="refresh"]').trigger('click')
    await flushPromises()
    expect(getBatchUsage.mock.calls[1][2].aborted).toBe(true)
    expect(getBatchUsage).toHaveBeenLastCalledWith([1, 2], true, expect.any(AbortSignal))
    older.resolve({ usage: { 1: usage(99), 2: usage(98) }, errors: {} })
    await flushPromises()
    expect(wrapper.get('[data-test="row-1"] output').text()).toBe('33')
    expect(wrapper.get('[data-test="row-2"] output').text()).toBe('22')
  })

  it('does not fetch a hidden usage column', async () => {
    localStorage.setItem('account-hidden-columns', '["usage"]')
    const wrapper = mountView()
    await flushPromises()
    expect(wrapper.find('[data-test="row-1"]').exists()).toBe(false)
    expect(getBatchUsage).not.toHaveBeenCalled()
    expect(getUsage).not.toHaveBeenCalled()
  })

  it('chunks large pages and deduplicates IDs', async () => {
    list.mockResolvedValue(page([...Array.from({ length: 102 }, (_, index) => account(index + 1)), account(1)]))
    // Avoid rendering duplicate table keys; the batch still sees the original list.
    const wrapper = mountView()
    await flushPromises()
    expect(getBatchUsage.mock.calls.map(([ids]) => ids.length)).toEqual([100, 2])
    expect(new Set(getBatchUsage.mock.calls.flatMap(([ids]) => ids)).size).toBe(102)
    wrapper.unmount()
  })

  it('uses mobile singles only after intersection, then switches to desktop without more single reads', async () => {
    setDesktop(false)
    list.mockResolvedValue(page([account(1, 'anthropic', 'setup-token')]))
    getBatchUsage.mockResolvedValue({ usage: { 1: usage(60) }, errors: {} })
    const wrapper = mountView()
    await flushPromises()
    expect(getBatchUsage).not.toHaveBeenCalled()
    expect(getUsage).not.toHaveBeenCalled()
    expect(intersect.length).toBeGreaterThan(0)
    intersect.forEach(enter => enter())
    await flushPromises()
    expect(getUsage).toHaveBeenCalledTimes(1)
    expect(getUsage).toHaveBeenCalledWith(1, 'passive')
    expect(wrapper.get('[data-test="row-1"] output').text()).toBe('45')
    setDesktop(true)
    await flushPromises()
    expect(getBatchUsage).toHaveBeenCalledTimes(1)
    expect(getUsage).toHaveBeenCalledTimes(1)
    expect(wrapper.get('[data-test="row-1"] output').text()).toBe('60')
  })

  it('reuses the list cache for official Ollama lite rows on mobile through refresh and remount', async () => {
    setDesktop(false)
    const cloud = { ...account(1, 'kimi', 'apikey'), ollama_cloud_usage_eligible: true, ollama_cloud_session_configured: true }
    list.mockResolvedValue(page([cloud, account(2, 'anthropic', 'setup-token')]))
    getBatchUsage.mockResolvedValue({ usage: { 1: { ...usage(25), source: 'official' } }, errors: {} })
    const wrapper = mountView()
    await flushPromises()
    expect(getBatchUsage).toHaveBeenCalledTimes(1)
    expect(getBatchUsage).toHaveBeenLastCalledWith([1], false, expect.any(AbortSignal))
    expect(wrapper.get('[data-test="row-1"]').text()).toContain('25%')
    expect(getUsage).not.toHaveBeenCalled()
    await wrapper.get('[data-test="refresh"]').trigger('click')
    await flushPromises()
    expect(getBatchUsage).toHaveBeenCalledTimes(1)
    expect(wrapper.get('[data-test="row-1"]').text()).toContain('25%')
    expect(wrapper.findAllComponents(AccountUsageCell)[0].props('desktopBatch')).toBeDefined()
    intersect.forEach(enter => enter())
    await flushPromises()
    expect(getUsage).toHaveBeenCalledTimes(1)
    expect(getUsage).toHaveBeenLastCalledWith(2, 'passive')
  })

  it('keeps a reordered Grok snapshot stable and refreshes a genuinely changed one', async () => {
    const row = { ...account(1, 'grok'), extra: { grok_usage_snapshot: { subscription_tier: 'SuperGrok', requests: { limit: 10, remaining: 5 } } } }
    const response = (remaining: number) => ({ notModified: false, data: page([{
      ...row, extra: { grok_usage_snapshot: { requests: { remaining, limit: 10 }, subscription_tier: 'SuperGrok' } }
    }]) })
    localStorage.setItem('account-auto-refresh', JSON.stringify({ enabled: true, interval_seconds: 5 }))
    list.mockResolvedValue(page([row]))
    listWithEtag.mockResolvedValueOnce(response(5)).mockResolvedValueOnce(response(4))
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] })
    const wrapper = mountView()
    await flushPromises()
    const cell = wrapper.getComponent(AccountUsageCell)
    const initialRow = cell.props('account')
    await vi.advanceTimersByTimeAsync(6000)
    await flushPromises()
    expect(listWithEtag).toHaveBeenCalledTimes(1)
    expect(cell.props('account')).toBe(initialRow)
    expect(getBatchUsage).toHaveBeenCalledTimes(1)
    await vi.advanceTimersByTimeAsync(6000)
    await flushPromises()
    expect(cell.props('account')).not.toBe(initialRow)
    expect(getBatchUsage).toHaveBeenCalledTimes(2)
  })

  it('refreshes a legacy-only Grok quota snapshot change when no canonical tier exists', async () => {
    const row = { ...account(1, 'grok'), extra: { grok_quota_snapshot: { requests: { limit: 10, remaining: 5 } } } }
    const response = (remaining: number) => ({ notModified: false, data: page([{
      ...row, extra: { grok_quota_snapshot: { requests: { limit: 10, remaining } } }
    }]) })
    localStorage.setItem('account-auto-refresh', JSON.stringify({ enabled: true, interval_seconds: 5 }))
    list.mockResolvedValue(page([row]))
    listWithEtag.mockResolvedValueOnce(response(5)).mockResolvedValueOnce(response(4))
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] })
    const wrapper = mountView()
    await flushPromises()
    const cell = wrapper.getComponent(AccountUsageCell)
    const initialRow = cell.props('account')
    await vi.advanceTimersByTimeAsync(6000)
    await flushPromises()
    expect(listWithEtag).toHaveBeenCalledTimes(1)
    expect(cell.props('account')).toBe(initialRow)
    expect(getBatchUsage).toHaveBeenCalledTimes(1)
    await vi.advanceTimersByTimeAsync(6000)
    await flushPromises()
    expect(cell.props('account')).not.toBe(initialRow)
    expect(getBatchUsage).toHaveBeenCalledTimes(2)
  })

  it('lets an explicit row query supersede just that row in a pending batch', async () => {
    const refresh = deferred<BatchAccountUsageResponse>()
    getBatchUsage.mockResolvedValueOnce({ usage: { 1: usage(11), 2: usage(22) }, errors: {} })
      .mockReturnValueOnce(refresh.promise)
    const wrapper = mountView()
    await flushPromises()
    await wrapper.get('[data-test="refresh"]').trigger('click')
    await flushPromises()
    await wrapper.get('[data-test="row-1"] button').trigger('click')
    await flushPromises()
    expect(getUsage).toHaveBeenCalledWith(1, 'active', true)
    refresh.resolve({ usage: { 1: usage(99), 2: usage(60) }, errors: {} })
    await flushPromises()
    expect(wrapper.get('[data-test="row-1"] output').text()).toBe('45')
    expect(wrapper.get('[data-test="row-2"] output').text()).toBe('60')
  })

  it('replaces row, updates plan badge, and syncs bound modal account on Grok billing snapshot change while ignoring key order and legacy drift', async () => {
    const freshAt = new Date().toISOString()
    const baseRow = {
      ...account(1, 'grok'),
      credentials: { subscription_tier: 'SuperGrokPro' },
      extra: {
        grok_billing_snapshot: { plan: 'SuperGrok', usage_percent: 20 },
        grok_usage_snapshot: { subscription_tier: 'SuperGrok', model: 'grok-4.5', requests: { limit: 1000, remaining: 500 }, last_headers_seen_at: freshAt },
        grok_quota_snapshot: { subscription_tier: 'Free', requests: { limit: 10, remaining: 5 } },
        unrelated_note: 'v1',
      },
    }
    const reorderedAndLegacyMutated = {
      ...baseRow,
      extra: {
        grok_billing_snapshot: { usage_percent: 20, plan: 'SuperGrok' },
        grok_usage_snapshot: { last_headers_seen_at: freshAt, requests: { remaining: 500, limit: 1000 }, model: 'grok-4.5', subscription_tier: 'SuperGrok' },
        // Canonical tier is nonblank, so legacy quota drift and unrelated extra fields must not trigger a replacement.
        grok_quota_snapshot: { subscription_tier: 'Premium', requests: { limit: 10, remaining: 1 } },
        unrelated_note: 'v2',
      },
    }
    const upgradedBilling = {
      ...baseRow,
      extra: {
        grok_billing_snapshot: { plan: 'SuperGrok', usage_percent: 55 },
        grok_usage_snapshot: { subscription_tier: 'SuperGrok', model: 'grok-4.5', requests: { limit: 8300, remaining: 8000 }, last_headers_seen_at: freshAt },
      },
    }
    const inFlightRefresh = deferred<{ notModified: boolean; data: ReturnType<typeof page> }>()
    localStorage.setItem('account-auto-refresh', JSON.stringify({ enabled: true, interval_seconds: 5 }))
    list.mockResolvedValue(page([baseRow]))
    listWithEtag
      .mockResolvedValueOnce({ notModified: false, data: page([reorderedAndLegacyMutated]) })
      .mockReturnValueOnce(inFlightRefresh.promise)
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] })
    const wrapper = mountView()
    await flushPromises()

    const cell = wrapper.getComponent(AccountUsageCell)
    const initialRow = cell.props('account')
    expect(wrapper.get('[data-test="row-1"] [data-test="plan-badge"]').attributes('data-plan-type')).toBe('SuperGrok')

    // Tick 1: reordered keys + legacy quota drift + unrelated field -> keep exact row identity, no extra batch.
    await vi.advanceTimersByTimeAsync(6000)
    await flushPromises()
    expect(listWithEtag).toHaveBeenCalledTimes(1)
    expect(cell.props('account')).toBe(initialRow)
    expect(getBatchUsage).toHaveBeenCalledTimes(1)

    // Tick 2: start incremental refresh, then open EditAccountModal while it is in flight.
    await vi.advanceTimersByTimeAsync(6000)
    expect(listWithEtag).toHaveBeenCalledTimes(2)
    getById.mockResolvedValueOnce(initialRow)
    await (wrapper.vm as any).handleEdit(initialRow)
    await nextTick()
    expect(wrapper.get('[data-test="edit-modal-stub"]').attributes('data-account-updated')).toBe('20')

    inFlightRefresh.resolve({ notModified: false, data: page([upgradedBilling]) })
    await flushPromises()
    expect(cell.props('account')).not.toBe(initialRow)
    expect(getBatchUsage).toHaveBeenCalledTimes(2)
    expect(wrapper.get('[data-test="row-1"] [data-test="plan-badge"]').attributes('data-plan-type')).toBe('SuperGrok Heavy')
    expect(wrapper.get('[data-test="edit-modal-stub"]').attributes('data-account-updated')).toBe('55')
  })

  it('keeps OpenAI incremental auto-refresh stable when unchanged and refreshes when codex usage changes', async () => {
    const baseRow = {
      ...account(1, 'openai', 'oauth'),
      updated_at: '2026-11-19T10:00:00Z',
      last_used_at: '2026-11-19T10:00:00Z',
      extra: { codex_usage_updated_at: '2026-11-19T10:00:00Z', codex_5h_used_percent: 15, unrelated: 'a' },
    }
    localStorage.setItem('account-auto-refresh', JSON.stringify({ enabled: true, interval_seconds: 5 }))
    list.mockResolvedValue(page([baseRow]))
    listWithEtag
      .mockResolvedValueOnce({ notModified: false, data: page([{ ...baseRow, extra: { ...baseRow.extra, unrelated: 'b' } }]) })
      .mockResolvedValueOnce({ notModified: false, data: page([{ ...baseRow, extra: { ...baseRow.extra, codex_5h_used_percent: 40 } }]) })
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] })
    const wrapper = mountView()
    await flushPromises()
    const cell = wrapper.getComponent(AccountUsageCell)
    const initialRow = cell.props('account')

    await vi.advanceTimersByTimeAsync(6000)
    await flushPromises()
    expect(cell.props('account')).toBe(initialRow)
    expect(getBatchUsage).toHaveBeenCalledTimes(1)

    await vi.advanceTimersByTimeAsync(6000)
    await flushPromises()
    expect(cell.props('account')).not.toBe(initialRow)
    expect(getBatchUsage).toHaveBeenCalledTimes(2)
  })

  it('keeps a non-Grok row and open edit modal stable on unrelated and key-order refreshes, then syncs the modal on a real codex change', async () => {
    const baseRow = {
      ...account(1, 'openai', 'oauth'),
      updated_at: '2026-11-19T10:00:00Z',
      last_used_at: '2026-11-19T10:00:00Z',
      extra: { codex_usage_updated_at: '2026-11-19T10:00:00Z', codex_5h_used_percent: 15, codex_7d_used_percent: 30, unrelated: 'a' },
    }
    const reorderedUnrelated = {
      ...baseRow,
      extra: { unrelated: 'b', codex_7d_used_percent: 30, codex_5h_used_percent: 15, codex_usage_updated_at: '2026-11-19T10:00:00Z' },
    }
    const realChange = {
      ...baseRow,
      extra: { ...baseRow.extra, codex_5h_used_percent: 40, codex_usage_updated_at: '2026-11-19T10:01:00Z' },
    }
    const inFlightRefresh = deferred<{ notModified: boolean; data: ReturnType<typeof page> }>()
    localStorage.setItem('account-auto-refresh', JSON.stringify({ enabled: true, interval_seconds: 5 }))
    list.mockResolvedValue(page([baseRow]))
    listWithEtag
      .mockResolvedValueOnce({ notModified: false, data: page([reorderedUnrelated]) })
      .mockReturnValueOnce(inFlightRefresh.promise)
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] })
    const wrapper = mountView()
    await flushPromises()
    const cell = wrapper.getComponent(AccountUsageCell)
    const initialRow = cell.props('account')

    await vi.advanceTimersByTimeAsync(6000)
    await flushPromises()
    expect(listWithEtag).toHaveBeenCalledTimes(1)
    expect(cell.props('account')).toBe(initialRow)
    expect(getBatchUsage).toHaveBeenCalledTimes(1)

    await vi.advanceTimersByTimeAsync(6000)
    expect(listWithEtag).toHaveBeenCalledTimes(2)
    getById.mockResolvedValueOnce(initialRow)
    await (wrapper.vm as any).handleEdit(initialRow)
    await nextTick()
    expect(wrapper.get('[data-test="edit-modal-stub"]').attributes('data-codex-5h')).toBe('15')

    inFlightRefresh.resolve({ notModified: false, data: page([realChange]) })
    await flushPromises()
    expect(cell.props('account')).not.toBe(initialRow)
    expect(cell.props('account').extra.codex_5h_used_percent).toBe(40)
    expect(getBatchUsage).toHaveBeenCalledTimes(2)
    expect(wrapper.get('[data-test="edit-modal-stub"]').attributes('data-codex-5h')).toBe('40')
  })

  it('keeps a narrow-screen OpenAI row stable on unrelated and key-order refreshes, and reloads only that row on a real codex change', async () => {
    setDesktop(false)
    const baseRow = {
      ...account(1, 'openai', 'oauth'),
      updated_at: '2026-11-19T10:00:00Z',
      last_used_at: '2026-11-19T10:00:00Z',
      extra: { codex_usage_updated_at: '2026-11-19T10:00:00Z', codex_5h_used_percent: 15, codex_7d_used_percent: 30, unrelated: 'a' },
    }
    const reorderedUnrelated = {
      ...baseRow,
      extra: { unrelated: 'b', codex_7d_used_percent: 30, codex_5h_used_percent: 15, codex_usage_updated_at: '2026-11-19T10:00:00Z' },
    }
    const realChange = {
      ...baseRow,
      extra: { ...baseRow.extra, codex_5h_used_percent: 40, codex_usage_updated_at: '2026-11-19T10:01:00Z' },
    }
    localStorage.setItem('account-auto-refresh', JSON.stringify({ enabled: true, interval_seconds: 5 }))
    list.mockResolvedValue(page([baseRow]))
    listWithEtag
      .mockResolvedValueOnce({ notModified: false, data: page([reorderedUnrelated]) })
      .mockResolvedValueOnce({ notModified: false, data: page([realChange]) })
    getUsage.mockResolvedValue(usage(40))
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] })
    const wrapper = mountView()
    await flushPromises()
    expect(getUsage).not.toHaveBeenCalled()
    intersect.forEach(enter => enter())
    await flushPromises()
    expect(getUsage).toHaveBeenCalledTimes(1)
    expect(getUsage).toHaveBeenLastCalledWith(1)
    const cell = wrapper.getComponent(AccountUsageCell)
    const initialRow = cell.props('account')

    await vi.advanceTimersByTimeAsync(6000)
    await flushPromises()
    expect(listWithEtag).toHaveBeenCalledTimes(1)
    expect(cell.props('account')).toBe(initialRow)
    expect(getUsage).toHaveBeenCalledTimes(1)

    await vi.advanceTimersByTimeAsync(6000)
    await flushPromises()
    expect(listWithEtag).toHaveBeenCalledTimes(2)
    expect(cell.props('account')).not.toBe(initialRow)
    expect(cell.props('account').extra.codex_5h_used_percent).toBe(40)
    expect(getUsage).toHaveBeenCalledTimes(2)
    expect(getUsage).toHaveBeenLastCalledWith(1)
    expect(getBatchUsage).not.toHaveBeenCalled()
  })

  it('keeps mobile Grok single-row lazy loading stable on key-order refresh and reloads on snapshot change', async () => {
    setDesktop(false)
    const baseRow = {
      ...account(1, 'grok', 'oauth'),
      extra: { grok_usage_snapshot: { subscription_tier: 'SuperGrok', requests: { limit: 100, remaining: 50 } } },
    }
    const reordered = {
      ...baseRow,
      extra: { grok_usage_snapshot: { requests: { remaining: 50, limit: 100 }, subscription_tier: 'SuperGrok' } },
    }
    const changed = {
      ...baseRow,
      extra: { grok_usage_snapshot: { requests: { remaining: 49, limit: 100 }, subscription_tier: 'SuperGrok' } },
    }
    localStorage.setItem('account-auto-refresh', JSON.stringify({ enabled: true, interval_seconds: 5 }))
    list.mockResolvedValue(page([baseRow]))
    listWithEtag
      .mockResolvedValueOnce({ notModified: false, data: page([reordered]) })
      .mockResolvedValueOnce({ notModified: false, data: page([changed]) })
    getUsage.mockResolvedValue({ grok_quota_snapshot_state: 'observed', grok_entitlement_status: 'active' })
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] })

    // Keep the mounted view alive for the interval-driven refresh; the assertions below read the API mocks.
    const wrapper = mountView()
    void wrapper
    await flushPromises()
    expect(getBatchUsage).not.toHaveBeenCalled()
    expect(getUsage).not.toHaveBeenCalled()
    intersect.forEach(enter => enter())
    await flushPromises()
    expect(getUsage).toHaveBeenCalledTimes(1)

    await vi.advanceTimersByTimeAsync(6000)
    await flushPromises()
    expect(getUsage).toHaveBeenCalledTimes(1)
    expect(getBatchUsage).not.toHaveBeenCalled()

    await vi.advanceTimersByTimeAsync(6000)
    await flushPromises()
    expect(getUsage).toHaveBeenCalledTimes(2)
    expect(getBatchUsage).not.toHaveBeenCalled()
  })
})
