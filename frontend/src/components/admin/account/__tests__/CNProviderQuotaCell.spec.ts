import { createI18n } from 'vue-i18n'
import { flushPromises, mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { adminAPI } from '@/api/admin'
import type { Account, AccountUsageInfo, CNProviderQuotaSnapshot } from '@/types'
import AccountUsageCell from '@/components/account/AccountUsageCell.vue'
import AccountsView from '@/views/admin/AccountsView.vue'
import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'
import CNProviderQuotaCell from '../CNProviderQuotaCell.vue'

const { getUsage, list, listWithEtag, getBatchUsage, getBatchTodayStats, getProxies, getGroups } = vi.hoisted(() => ({
  getUsage: vi.fn(), list: vi.fn(), listWithEtag: vi.fn(), getBatchUsage: vi.fn(), getBatchTodayStats: vi.fn(),
  getProxies: vi.fn(), getGroups: vi.fn(),
}))
vi.mock('@/api/admin', () => ({ adminAPI: {
  accounts: { getUsage, list, listWithEtag, getBatchUsage, getBatchTodayStats },
  proxies: { getAll: getProxies }, groups: { getAll: getGroups },
} }))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showSuccess: vi.fn(), showError: vi.fn(), showWarning: vi.fn(), showInfo: vi.fn() }) }))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => ({ isSimpleMode: false, token: 'test' }) }))
vi.mock('@/composables/useAccountUsageBatch', () => ({ useAccountUsageBatch: () => ({}) }))

const i18n = createI18n({ legacy: false, locale: 'en', messages: { en, 'zh-CN': zh } })
const snapshot = (overrides: Partial<CNProviderQuotaSnapshot> = {}): CNProviderQuotaSnapshot => ({
  state: 'fresh', remaining: 25, limit: 100, unit: 'USD', reset_at: null, ...overrides,
})
const mountCell = (value?: CNProviderQuotaSnapshot | null) => mount(CNProviderQuotaCell, {
  props: { accountId: 42, snapshot: value },
  global: { plugins: [i18n] },
})

const account = (id: number, platform: string): Account => ({
  id, name: `Fixture ${platform}`, platform, type: 'apikey', priority: 1, status: 'active', schedulable: true,
  groups: [], cn_provider_quota_snapshot: snapshot(), extra: { private: 'not forwarded' },
} as unknown as Account)

const mountAccountsView = () => mount(AccountsView, {
  global: {
    plugins: [i18n],
    stubs: {
      AppLayout: { template: '<main><slot /></main>' },
      TablePageLayout: { template: '<div><slot name="filters"/><slot name="table"/><slot name="pagination"/></div>' },
      DataTable: {
        props: ['data', 'columns'],
        template: '<div><div v-for="row in data" :key="row.id"><slot name="cell-usage" :row="row"/></div></div>',
      },
      AccountTableFilters: { props: ['groups'], template: '<div />' },
      AccountTableActions: { template: '<div><slot name="after" /></div>' },
      Pagination: true, ConfirmDialog: true, CreateAccountModal: true, EditAccountModal: true,
      BulkEditAccountModal: true, SyncFromCrsModal: true, TempUnschedStatusModal: true,
      ImportDataModal: true, ReAuthAccountModal: true, AccountTestModal: true, AccountStatsModal: true,
      ScheduledTestsPanel: true, ErrorPassthroughRulesModal: true, TLSFingerprintProfilesModal: true,
      TotpStepUpDialog: true, AccountUsageCell: true, AccountTodayStatsCell: true, AccountGroupsCell: true,
      AccountCapacityCell: true, AccountPriorityCell: true, AccountUpstreamLink: true, PlatformTypeBadge: true,
      Icon: true, AccountStatusIndicator: true,
    },
  },
})
const usageResponse = (quota?: CNProviderQuotaSnapshot): AccountUsageInfo => ({
  source: 'active', updated_at: null, five_hour: null, seven_day: null, seven_day_sonnet: null,
  ...(quota ? { cn_provider_quota_snapshot: quota } : {}),
})

beforeEach(() => vi.clearAllMocks())
afterEach(() => vi.restoreAllMocks())

describe('CNProviderQuotaCell', () => {
  it('renders a fresh snapshot and reuses the progress meter without exposing account extra data', () => {
    const wrapper = mountCell(snapshot())
    expect(wrapper.get('[data-testid="quota-balance"]').text()).toContain('25 USD')
    expect(wrapper.get('[data-testid="quota-limit"]').text()).toContain('100 USD')
    expect(wrapper.find('[role="meter"]').attributes('aria-valuenow')).toBe('25')
    expect(wrapper.text()).not.toContain('api_key')
    expect(Object.keys(wrapper.props())).toEqual(['accountId', 'snapshot', 'platform'])
    wrapper.unmount()
  })

  it('labels monthly tier as 30d for Cline and 1m otherwise', () => {
    const clineWrapper = mount(CNProviderQuotaCell, {
      props: {
        accountId: 42,
        platform: 'cline',
        snapshot: snapshot({ remaining: null, limit: null, tiers: [{ window: 'monthly', used_percent: 42 }] }),
      },
      global: { plugins: [i18n] },
    })
    expect(clineWrapper.get('[data-testid="quota-window-monthly"]').text()).toContain('30d')
    clineWrapper.unmount()

    const otherWrapper = mount(CNProviderQuotaCell, {
      props: {
        accountId: 43,
        platform: 'command_code',
        snapshot: snapshot({ remaining: null, limit: null, tiers: [{ window: 'monthly', used_percent: 42 }] }),
      },
      global: { plugins: [i18n] },
    })
    expect(otherWrapper.get('[data-testid="quota-window-monthly"]').text()).toContain('1m')
    otherWrapper.unmount()
  })

  it('marks stale snapshots while retaining the displayed values', () => {
    const wrapper = mountCell(snapshot({ state: 'stale', remaining: 8 }))
    expect(wrapper.get('[data-testid="quota-stale"]').text()).toBe('Stale')
    expect(wrapper.get('[data-testid="quota-balance"]').text()).toContain('8 USD')
    expect(wrapper.find('[role="meter"]').exists()).toBe(true)
    wrapper.unmount()
  })

  it('preserves numeric zero for remaining balance and limit', () => {
    const wrapper = mountCell(snapshot({ remaining: 0, limit: 0 }))
    expect(wrapper.get('[data-testid="quota-balance"]').text()).toBe('0 USD')
    expect(wrapper.get('[data-testid="quota-limit"]').text()).toBe('0 USD')
    expect(wrapper.get('[data-testid="quota-balance"]').text()).not.toBe('--')
    wrapper.unmount()
  })

  it.each([null, undefined])('shows dashes for null or absent snapshots (%s)', (value) => {
    const wrapper = mountCell(value)
    expect(wrapper.get('[data-testid="quota-balance"]').text()).toBe('--')
    expect(wrapper.get('[data-testid="quota-limit"]').text()).toBe('--')
    wrapper.unmount()
  })

  it('localizes the static balance placeholder in both locales', async () => {
    const wrapper = mountCell()
    expect(wrapper.text()).toMatch(/Balance\s+--/)
    i18n.global.locale.value = 'zh-CN'
    try {
      await flushPromises()
      expect(wrapper.text()).toMatch(/余额\s+--/)
      expect(wrapper.text()).not.toContain('cnProviders.balance')
    } finally {
      i18n.global.locale.value = 'en'
      wrapper.unmount()
    }
  })

  it('retains saved balance and reports a successful response that omitted the snapshot', async () => {
    const response = usageResponse()
    expect(response).not.toHaveProperty('cn_provider_quota_snapshot')
    getUsage.mockResolvedValueOnce(response)
    const wrapper = mountCell(snapshot({ remaining: 12 }))
    await wrapper.get('button').trigger('click')
    await flushPromises()
    expect(wrapper.get('[data-testid="quota-balance"]').text()).toBe('12 USD')
    expect(wrapper.get('[role="status"]').text()).toBe('Quota query failed')
    wrapper.unmount()
  })

  it('renders two genuine windows, standard thresholds, and non-wrapping countdowns', async () => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2030-01-15T00:00:00Z'))
    const wrapper = mountCell(snapshot({ remaining: null, limit: null, tiers: [
      { window: 'weekly', used_percent: 100, reset_at: '2030-01-17T03:00:00Z' },
      { window: '5h', used_percent: 80, reset_at: '2030-01-15T02:35:00Z' },
    ] }))
    try {
      expect(wrapper.classes()).toEqual(expect.arrayContaining(['min-w-[220px]', 'whitespace-nowrap']))
      expect(wrapper.findAll('[data-testid^="quota-window-"]').map(row => row.attributes('data-testid')))
        .toEqual(['quota-window-5h', 'quota-window-weekly'])
      const five = wrapper.get('[data-testid="quota-window-5h"]')
      const week = wrapper.get('[data-testid="quota-window-weekly"]')
      expect(five.text()).toContain('80%')
      expect(week.text()).toContain('100%')
      expect(five.get('.w-14').classes()).toContain('whitespace-nowrap')
      expect(week.get('.w-14').classes()).toContain('whitespace-nowrap')
      expect(five.find('.bg-amber-500').exists()).toBe(true)
      expect(week.find('.bg-red-500').exists()).toBe(true)
      const reset = five.get('button')
      expect(reset.classes()).toContain('whitespace-nowrap')
      expect(reset.text()).toBe('2h 35m')
      expect(week.get('button').text()).toBe('2d 3h')
      await reset.trigger('click')
      expect(reset.attributes('aria-pressed')).toBe('true')
      expect(reset.get('time').attributes('datetime')).toBe('2030-01-15T02:35:00Z')
      expect(reset.text()).not.toBe('2h 35m')
      expect(week.get('button').text()).toBe('2d 3h')
    } finally {
      wrapper.unmount()
      vi.useRealTimers()
    }
  })

  it('adds a returned window on active refresh without inventing a missing tier', async () => {
    getUsage.mockResolvedValueOnce(usageResponse(snapshot({ tiers: [{ window: 'weekly', used_percent: 79 }] })))
    const wrapper = mountCell()
    await wrapper.get('button').trigger('click')
    await flushPromises()
    expect(wrapper.get('[data-testid="quota-window-weekly"]').text()).toContain('79%')
    expect(wrapper.find('[data-testid="quota-window-weekly"] .bg-green-500').exists()).toBe(true)
    expect(wrapper.find('[data-testid="quota-window-5h"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('shows dashes for null amounts without deriving a balance from utilization', () => {
    const wrapper = mountCell(snapshot({ remaining: null, limit: null }))
    expect(wrapper.get('[data-testid="quota-balance"]').text()).toBe('--')
    expect(wrapper.get('[data-testid="quota-limit"]').text()).toBe('--')
    expect(wrapper.find('[role="meter"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('calls the unified usage API with active force and an abort signal, and prevents duplicate requests', async () => {
    let resolveRequest!: (value: AccountUsageInfo) => void
    vi.mocked(adminAPI.accounts.getUsage).mockImplementationOnce(() => new Promise((resolve) => { resolveRequest = resolve }))
    const wrapper = mountCell(snapshot({ state: 'unknown', remaining: null, limit: null }))
    await wrapper.get('button').trigger('click')
    await wrapper.get('button').trigger('click')
    expect(adminAPI.accounts.getUsage).toHaveBeenCalledTimes(1)
    expect(adminAPI.accounts.getUsage).toHaveBeenCalledWith(42, expect.objectContaining({
      source: 'active', force: true, signal: expect.any(AbortSignal),
    }))
    resolveRequest(usageResponse(snapshot({ remaining: 18 })))
    await flushPromises()
    expect(wrapper.get('[data-testid="quota-balance"]').text()).toContain('18 USD')
    wrapper.unmount()
  })

  it.each(['failed', 'unknown'] as const)('retains the static snapshot when active query returns %s', async (state) => {
    vi.mocked(adminAPI.accounts.getUsage).mockResolvedValueOnce(usageResponse(snapshot({ state, remaining: null, limit: null })))
    const wrapper = mountCell(snapshot({ remaining: 12 }))
    await wrapper.get('button').trigger('click')
    await flushPromises()
    expect(wrapper.get('[data-testid="quota-balance"]').text()).toContain('12 USD')
    expect(wrapper.get('[data-testid="quota-refresh-status"]').text()).toBe('Quota query failed')
    wrapper.unmount()
  })

  it('retains the static snapshot after a request error and shows a restrained message', async () => {
    vi.mocked(adminAPI.accounts.getUsage).mockRejectedValueOnce(new Error('private upstream detail'))
    const wrapper = mountCell(snapshot({ remaining: 9 }))
    await wrapper.get('button').trigger('click')
    await flushPromises()
    expect(wrapper.get('[data-testid="quota-balance"]').text()).toContain('9 USD')
    expect(wrapper.get('[data-testid="quota-refresh-status"]').text()).toBe('Quota query failed')
    expect(wrapper.text()).not.toContain('private upstream detail')
    wrapper.unmount()
  })

  it('keeps an empty display and a restrained error when no snapshot exists', async () => {
    vi.mocked(adminAPI.accounts.getUsage).mockResolvedValueOnce(usageResponse({
      state: 'failed', remaining: null, limit: null, unit: null, reset_at: null,
    }))
    const wrapper = mountCell()
    await wrapper.get('button').trigger('click')
    await flushPromises()
    expect(wrapper.get('[data-testid="quota-balance"]').text()).toBe('--')
    expect(wrapper.get('[data-testid="quota-refresh-status"]').text()).toBe('Quota query failed')
    wrapper.unmount()
  })

  it('aborts an in-flight refresh when unmounted', async () => {
    vi.mocked(adminAPI.accounts.getUsage).mockImplementationOnce((_id, options) => new Promise((_resolve, reject) => {
      options?.signal?.addEventListener('abort', () => reject(new Error('aborted')))
    }))
    const wrapper = mountCell()
    await wrapper.get('button').trigger('click')
    const signal = vi.mocked(adminAPI.accounts.getUsage).mock.calls.at(-1)?.[1]?.signal
    expect(signal?.aborted).toBe(false)
    wrapper.unmount()
    expect(signal?.aborted).toBe(true)
  })

  it('wires only domestic provider accounts to CNProviderQuotaCell and keeps others on AccountUsageCell', async () => {
    vi.mocked(list).mockResolvedValueOnce({ items: [
      account(1, 'kimi'), account(2, 'zhipu'), account(3, 'deepseek'),
      account(4, 'anthropic'), account(5, 'openai'), account(6, 'gemini'),
      account(7, 'antigravity'), account(8, 'grok'),
    ], total: 8, pages: 1 })
    vi.mocked(listWithEtag).mockResolvedValue({ notModified: false, etag: null, data: { items: [], total: 0, pages: 1 } })
    vi.mocked(getBatchTodayStats).mockResolvedValue({ stats: {} })
    vi.mocked(getBatchUsage).mockResolvedValue({ usage: {}, errors: {} })
    vi.mocked(getProxies).mockResolvedValue([])
    vi.mocked(getGroups).mockResolvedValue([])
    const wrapper = mountAccountsView()
    await flushPromises()

    const quotaCells = wrapper.findAllComponents(CNProviderQuotaCell)
    expect(quotaCells).toHaveLength(3)
    expect(quotaCells.map(cell => cell.props('accountId'))).toEqual([1, 2, 3])
    expect(quotaCells[0].props('snapshot')).toEqual(snapshot())
    expect(wrapper.findAllComponents(AccountUsageCell)).toHaveLength(5)
    expect(quotaCells[0].props()).not.toHaveProperty('account')
    expect(quotaCells[0].props()).not.toHaveProperty('extra')
    wrapper.unmount()
  })
})
