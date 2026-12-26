import { afterEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, shallowMount } from '@vue/test-utils'
import { defineComponent } from 'vue'
import { keysAPI, usageAPI } from '@/api'
import type { ApiKeyDailyUsageResponse, BatchApiKeysUsageResponse } from '@/api/usage'
import type { ApiKey, PaginatedResponse } from '@/types'
import KeysView from '../KeysView.vue'

const { availableGroups, fixtureKey, showError } = vi.hoisted(() => {
  const availableGroups = [
    { id: 1, platform: 'anthropic', name: 'Claude', subscription_type: 'standard' },
    { id: 2, platform: 'openai', name: 'GPT', subscription_type: 'standard', claude_code_only: true },
    { id: 3, platform: 'grok', name: 'Grok', subscription_type: 'standard' }
  ]
  return { availableGroups, showError: vi.fn(), fixtureKey: {
    id: 7, name: 'Synthetic key', key: 'sk-fixture-only', group_id: 2, group: availableGroups[1],
    status: 'active', quota: 0, rate_limit_5h: 0, rate_limit_1d: 0, rate_limit_7d: 0
  } }
})
vi.mock('vue-i18n', async importOriginal => ({
  ...await importOriginal<typeof import('vue-i18n')>(),
  useI18n: () => ({ t: (key: string) => key })
}))
vi.mock('@/composables/useClipboard', () => ({ useClipboard: () => ({ copyToClipboard: vi.fn() }) }))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showError, showSuccess: vi.fn() }) }))
vi.mock('@/stores/onboarding', () => ({ useOnboardingStore: () => ({ isCurrentStep: () => false }) }))
vi.mock('@/api', () => ({
  keysAPI: { list: vi.fn(async () => ({ items: [fixtureKey], total: 1, pages: 1 })) },
  userGroupsAPI: { getAvailable: vi.fn(async () => availableGroups), getUserGroupRates: vi.fn(async () => ({})) },
  usageAPI: {
    getDashboardApiKeysUsage: vi.fn(async () => ({ stats: {} })),
    getMyApiKeyDailyUsage: vi.fn(async () => ({
      items: [], days: 30, start_date: '2026-05-01', end_date: '2026-05-30'
    }))
  },
  authAPI: { getPublicSettings: vi.fn(async () => ({})) }
}))

const SelectStub = defineComponent({
  props: ['modelValue', 'options'],
  emits: ['update:modelValue'],
  template: `<select :value="modelValue ?? ''" @change="$emit('update:modelValue', options.find(o => String(o.value) === $event.target.value)?.value ?? null)">
    <option value="" /><option v-for="option in options" :key="option.value" :value="option.value">{{ option.label }}</option>
  </select>`
})
const wrappers: ReturnType<typeof shallowMount>[] = []
afterEach(() => {
  wrappers.splice(0).forEach(wrapper => wrapper.unmount())
  vi.mocked(usageAPI.getMyApiKeyDailyUsage).mockReset().mockResolvedValue({
    items: [], days: 30, start_date: '2026-05-01', end_date: '2026-05-30'
  })
  vi.clearAllMocks()
  vi.restoreAllMocks()
})

const DataTableStub = defineComponent({
  name: 'DataTable',
  props: { columns: { type: Array, default: () => [] }, data: { type: Array, default: () => [] }, loading: Boolean },
  emits: ['sort'],
  template: `<div>
    <div data-test="columns">{{ columns.map((col) => col.key).join(',') }}</div>
    <div data-test="columns-meta">{{ JSON.stringify(columns.map((col) => ({ key: col.key, sortable: !!col.sortable }))) }}</div>
    <div v-if="loading" data-test="keys-loading" />
    <template v-else>
      <div data-test="select-all"><slot name="header-select" /></div>
      <div v-for="row in data" :key="row.id" data-test="key-row">
        <div data-test="key-select"><slot name="cell-select" :row="row" /></div>
        <div v-if="columns.some((col) => col.key === 'id')" data-test="key-id"><slot name="cell-id" :value="row.id" :row="row" /></div>
        <slot name="cell-name" :value="row.name" :row="row" />
        <div data-test="key-concurrency"><slot name="cell-current_concurrency" :value="row.current_concurrency" :row="row" /></div>
        <div data-test="key-usage"><slot name="cell-usage" :row="row" /></div>
        <slot name="cell-actions" :row="row" />
      </div>
    </template>
  </div>`
})

async function mountKeys() {
  const wrapper = shallowMount(KeysView, {
    global: { stubs: {
      AppLayout: { template: '<div><slot /></div>' },
      TablePageLayout: {
        template: '<div><slot name="filters" /><slot name="actions" /><slot name="table" /><slot name="pagination" /></div>'
      },
      BaseDialog: { props: ['show'], template: '<div v-if="show"><slot /><slot name="footer" /></div>' },
      DataTable: DataTableStub,
      Select: SelectStub,
      BulkEditKeysModal: true,
      Teleport: true
    } }
  })
  wrappers.push(wrapper)
  await flushPromises()
  return wrapper
}

function usageResponse(total: number): BatchApiKeysUsageResponse {
  return {
    stats: { [fixtureKey.id]: { api_key_id: fixtureKey.id, today_actual_cost: 0.5, total_actual_cost: total } }
  }
}

function dailyUsageResponse(actualCost: number): ApiKeyDailyUsageResponse {
  return {
    items: [{
      date: '2026-05-30', requests: 2, input_tokens: 10, output_tokens: 5,
      cache_read_tokens: 1, cache_write_tokens: 2, total_tokens: 17,
      cost: actualCost, actual_cost: actualCost
    }],
    days: 30,
    start_date: '2026-05-01',
    end_date: '2026-05-30'
  }
}

const pendingUsage = '[data-test="key-usage"] [aria-busy="true"]'
const usageCell = '[data-test="key-usage"]'

describe('KeysView asynchronous usage statistics (AC80)', () => {
  it('renders the key list and enables refresh while usage is pending', async () => {
    const usage = Promise.withResolvers<BatchApiKeysUsageResponse>()
    const items = Array.from({ length: 20 }, (_, index) => ({ ...fixtureKey, id: fixtureKey.id + index })) as ApiKey[]
    vi.mocked(keysAPI.list).mockResolvedValueOnce({ items, total: 1000, page: 1, page_size: 20, pages: 50 })
    vi.mocked(usageAPI.getDashboardApiKeysUsage).mockReturnValueOnce(usage.promise)
    const wrapper = await mountKeys()

    expect(usageAPI.getDashboardApiKeysUsage).toHaveBeenCalledWith(items.map(key => key.id), { signal: expect.any(AbortSignal) })
    expect(wrapper.findAll('[data-test="key-row"]')).toHaveLength(20)
    expect(wrapper.get('[data-test="key-row"]').text()).toContain(fixtureKey.name)
    expect(wrapper.get<HTMLButtonElement>('button[title="common.refresh"]').element.disabled).toBe(false)
    expect(wrapper.findAll(pendingUsage)).toHaveLength(20)

    usage.resolve(usageResponse(12.25))
    await flushPromises()
    expect(wrapper.find(pendingUsage).exists()).toBe(false)
    expect(wrapper.get(usageCell).text()).toContain('$0.50000000')
    expect(wrapper.get(usageCell).text()).toContain('$12.25000000')
  })

  it('cancels pending usage when leaving the key list', async () => {
    const usage = Promise.withResolvers<BatchApiKeysUsageResponse>()
    const stats = vi.mocked(usageAPI.getDashboardApiKeysUsage).mockReturnValueOnce(usage.promise)
    const wrapper = await mountKeys()
    const signal = stats.mock.calls[0][1]?.signal
    expect(signal?.aborted).toBe(false)

    wrapper.unmount()
    wrappers.pop()
    expect(signal?.aborted).toBe(true)
    usage.resolve(usageResponse(12.25))
    await flushPromises()
  })

  it('keeps the list usable and shows unavailable instead of zero when delayed usage fails', async () => {
    vi.spyOn(console, 'error').mockImplementation(() => {})
    const usage = Promise.withResolvers<BatchApiKeysUsageResponse>()
    vi.mocked(usageAPI.getDashboardApiKeysUsage)
      .mockResolvedValueOnce(usageResponse(12.25))
      .mockReturnValueOnce(usage.promise)
    vi.mocked(usageAPI.getMyApiKeyDailyUsage)
      .mockResolvedValueOnce(dailyUsageResponse(1.25))
      .mockResolvedValueOnce(dailyUsageResponse(1.25))
    const wrapper = await mountKeys()
    expect(wrapper.get(usageCell).text()).toContain('$12.25000000')

    await wrapper.get('button[title="common.refresh"]').trigger('click')
    await flushPromises()
    expect(wrapper.get('[data-test="key-row"]').text()).toContain(fixtureKey.name)
    expect(wrapper.find(pendingUsage).exists()).toBe(true)

    usage.reject(new Error('Synthetic usage timeout'))
    await flushPromises()
    expect(wrapper.get('[data-test="key-row"]').text()).toContain(fixtureKey.name)
    expect(wrapper.find(pendingUsage).exists()).toBe(false)
    expect(wrapper.findAll('[data-testid="usage-unavailable"]')).toHaveLength(2)
    expect(wrapper.get(usageCell).text()).not.toContain('$0.00000000')
    expect(showError).not.toHaveBeenCalled()
  })

  it('shows unavailable in both aggregate cells when initial usage fails', async () => {
    vi.spyOn(console, 'error').mockImplementation(() => {})
    vi.mocked(usageAPI.getDashboardApiKeysUsage).mockRejectedValueOnce(new Error('Synthetic initial usage failure'))
    vi.mocked(usageAPI.getMyApiKeyDailyUsage).mockResolvedValueOnce(dailyUsageResponse(1.25))

    const wrapper = await mountKeys()
    expect(wrapper.get('[data-test="key-row"]').text()).toContain(fixtureKey.name)
    expect(wrapper.findAll('[data-testid="usage-unavailable"]')).toHaveLength(2)
    expect(wrapper.get(usageCell).text()).toContain('--')
    expect(wrapper.get(usageCell).text()).not.toContain('$0.00000000')
    expect(showError).not.toHaveBeenCalled()
  })

  it('renders a legitimate zero aggregate cost instead of unavailable', async () => {
    vi.mocked(usageAPI.getDashboardApiKeysUsage).mockResolvedValueOnce({
      stats: {
        [fixtureKey.id]: {
          api_key_id: fixtureKey.id,
          today_actual_cost: 0,
          total_actual_cost: 0
        }
      }
    })

    const wrapper = await mountKeys()
    expect(wrapper.get(usageCell).text()).toContain('$0.00000000')
    expect(wrapper.findAll('[data-testid="usage-unavailable"]')).toHaveLength(0)
  })

  it('restores aggregate amounts after a failed usage request on refresh', async () => {
    vi.spyOn(console, 'error').mockImplementation(() => {})
    vi.mocked(usageAPI.getDashboardApiKeysUsage)
      .mockRejectedValueOnce(new Error('Synthetic initial usage failure'))
      .mockResolvedValueOnce(usageResponse(8.75))

    const wrapper = await mountKeys()
    expect(wrapper.findAll('[data-testid="usage-unavailable"]')).toHaveLength(2)

    await wrapper.get('button[title="common.refresh"]').trigger('click')
    await flushPromises()

    expect(wrapper.findAll('[data-testid="usage-unavailable"]')).toHaveLength(0)
    expect(wrapper.get(usageCell).text()).toContain('$0.50000000')
    expect(wrapper.get(usageCell).text()).toContain('$8.75000000')
  })

  it.each(['resolves', 'rejects'])('ignores a superseded page and its stats when the page request later %s', async (outcome) => {
    const oldUsage = Promise.withResolvers<BatchApiKeysUsageResponse>()
    const oldPage = Promise.withResolvers<PaginatedResponse<ApiKey>>()
    const currentUsage = Promise.withResolvers<BatchApiKeysUsageResponse>()
    const firstPage = { items: [fixtureKey as ApiKey], total: 21, page: 1, page_size: 20, pages: 2 }
    const filteredPage = { ...firstPage, items: [{ ...firstPage.items[0], name: 'Filtered key' }], total: 1, pages: 1 }
    const list = vi.mocked(keysAPI.list)
      .mockResolvedValueOnce(firstPage)
      .mockReturnValueOnce(oldPage.promise)
      .mockResolvedValueOnce(filteredPage)
    const stats = vi.mocked(usageAPI.getDashboardApiKeysUsage)
      .mockReturnValueOnce(oldUsage.promise)
      .mockReturnValueOnce(currentUsage.promise)
    const wrapper = await mountKeys()
    const pagination = wrapper.getComponent({ name: 'Pagination' })

    pagination.vm.$emit('update:page', 2)
    await flushPromises()
    expect(list).toHaveBeenNthCalledWith(2, 2, expect.any(Number), expect.any(Object), expect.any(Object))
    expect(wrapper.find('[data-test="keys-loading"]').exists()).toBe(true)

    await wrapper.findAll('select')[1].setValue('active')
    await flushPromises()
    expect(list).toHaveBeenNthCalledWith(3, 1, expect.any(Number), expect.objectContaining({ status: 'active' }), expect.any(Object))
    expect(list.mock.calls[1][3]?.signal?.aborted).toBe(true)
    expect(stats.mock.calls[0][1]?.signal?.aborted).toBe(true)
    expect(wrapper.get('[data-test="key-row"]').text()).toContain('Filtered key')
    expect(pagination.props('page')).toBe(1)
    expect(pagination.props('total')).toBe(1)

    // These mocks deliberately settle even though their signals have been aborted.
    if (outcome === 'resolves') {
      oldPage.resolve({ ...firstPage, page: 2, items: [{ ...firstPage.items[0], id: 8, name: 'Stale page key' }] })
    } else {
      oldUsage.resolve(usageResponse(99))
      oldPage.reject(new Error('Synthetic stale page failure'))
    }
    await flushPromises()
    expect(wrapper.get('[data-test="key-row"]').text()).toContain('Filtered key')
    expect(pagination.props('total')).toBe(1)
    expect(stats).toHaveBeenCalledTimes(2)
    expect(wrapper.find(pendingUsage).exists()).toBe(true)
    expect(showError).not.toHaveBeenCalled()

    currentUsage.resolve(usageResponse(2.5))
    await flushPromises()
    if (outcome === 'resolves') {
      oldUsage.resolve(usageResponse(99))
      await flushPromises()
    }
    expect(wrapper.find(pendingUsage).exists()).toBe(false)
    expect(wrapper.get(usageCell).text()).toContain('$2.50000000')
  })
})

describe('KeysView 30-day daily usage (T40 / AC80)', () => {
  it('renders the key list while daily usage is pending without showing a zero', async () => {
    const daily = Promise.withResolvers<ApiKeyDailyUsageResponse>()
    const batch = Promise.withResolvers<BatchApiKeysUsageResponse>()
    vi.mocked(usageAPI.getMyApiKeyDailyUsage).mockReturnValueOnce(daily.promise)
    vi.mocked(usageAPI.getDashboardApiKeysUsage).mockReturnValueOnce(batch.promise)

    const wrapper = await mountKeys()
    expect(wrapper.findAll('[data-test="key-row"]')).toHaveLength(1)
    expect(wrapper.find('[data-test="keys-loading"]').exists()).toBe(false)
    expect(wrapper.get('[data-testid="daily-usage-loading"]').exists()).toBe(true)
    expect(wrapper.get('[data-testid="key-daily-usage"]').text()).not.toContain('$0.00000000')
    expect(wrapper.get('button[title="common.refresh"]').element.disabled).toBe(false)

    daily.resolve(dailyUsageResponse(4.25))
    batch.resolve({ stats: {} })
    await flushPromises()
    expect(wrapper.get('[data-testid="daily-usage-value"]').text()).toContain('$4.25000000')
  })

  it('requests only visible page keys with a maximum of four concurrent daily calls', async () => {
    const visibleKeys = Array.from({ length: 6 }, (_, index) => ({ ...fixtureKey, id: 20 + index })) as ApiKey[]
    vi.mocked(keysAPI.list).mockResolvedValueOnce({
      items: visibleKeys, total: 100, page: 1, page_size: 6, pages: 17
    })
    const deferred = new Map<number, ReturnType<typeof Promise.withResolvers<ApiKeyDailyUsageResponse>>>()
    let activeRequests = 0
    let peakRequests = 0
    const dailyMock = vi.mocked(usageAPI.getMyApiKeyDailyUsage).mockImplementation((keyId, days, options) => {
      expect(days).toBe(30)
      expect(options?.signal).toBeInstanceOf(AbortSignal)
      activeRequests++
      peakRequests = Math.max(peakRequests, activeRequests)
      const request = Promise.withResolvers<ApiKeyDailyUsageResponse>()
      deferred.set(keyId, request)
      return request.promise.finally(() => { activeRequests-- })
    })

    const wrapper = await mountKeys()
    expect(dailyMock.mock.calls.map(([keyId]) => keyId)).toEqual(visibleKeys.slice(0, 4).map(key => key.id))
    expect(dailyMock.mock.calls.every(([, days]) => days === 30)).toBe(true)

    for (const key of visibleKeys) {
      while (!deferred.has(key.id)) await flushPromises()
      deferred.get(key.id)!.resolve(dailyUsageResponse(key.id))
      await flushPromises()
    }

    expect(dailyMock.mock.calls.map(([keyId]) => keyId)).toEqual(visibleKeys.map(key => key.id))
    expect(peakRequests).toBe(4)
    expect(wrapper.findAll('[data-test="key-row"]')).toHaveLength(6)
  })

  it('updates the daily amount when a delayed response succeeds', async () => {
    const daily = Promise.withResolvers<ApiKeyDailyUsageResponse>()
    vi.mocked(usageAPI.getMyApiKeyDailyUsage).mockReturnValueOnce(daily.promise)
    const wrapper = await mountKeys()

    expect(wrapper.get('[data-testid="daily-usage-loading"]').exists()).toBe(true)
    const firstDay = dailyUsageResponse(7.125)
    daily.resolve({
      ...firstDay,
      items: [...firstDay.items, { ...firstDay.items[0], date: '2026-05-29', actual_cost: 2.5 }]
    })
    await flushPromises()
    expect(wrapper.get('[data-testid="daily-usage-value"]').text()).toContain('$9.62500000')
  })

  it('keeps other keys visible when one daily request fails and marks only that key unavailable', async () => {
    const visibleKeys = [fixtureKey, { ...fixtureKey, id: 8, name: 'Second key' }] as ApiKey[]
    vi.mocked(keysAPI.list).mockResolvedValueOnce({
      items: visibleKeys, total: 2, page: 1, page_size: 20, pages: 1
    })
    vi.mocked(usageAPI.getMyApiKeyDailyUsage)
      .mockResolvedValueOnce(dailyUsageResponse(3.5))
      .mockRejectedValueOnce(new Error('Synthetic daily usage failure'))
    vi.spyOn(console, 'error').mockImplementation(() => {})
    const wrapper = await mountKeys()
    const rows = wrapper.findAll('[data-test="key-row"]')

    expect(rows).toHaveLength(2)
    expect(rows[0].get('[data-testid="daily-usage-value"]').text()).toContain('$3.50000000')
    expect(rows[1].get('[data-testid="daily-usage-unavailable"]').text()).toBe('--')
    expect(rows[1].get('[data-testid="key-daily-usage"]').text()).not.toContain('$0.00000000')
  })

  it.each(['page change', 'manual refresh'])('aborts the previous page daily requests on %s and ignores late results', async action => {
    const oldRequest = Promise.withResolvers<ApiKeyDailyUsageResponse>()
    const currentRequest = Promise.withResolvers<ApiKeyDailyUsageResponse>()
    const firstPage = { items: [fixtureKey as ApiKey], total: 21, page: 1, page_size: 20, pages: 2 }
    const secondKey = { ...fixtureKey, id: 8, name: 'Current page key' } as ApiKey
    const secondPage = { ...firstPage, items: [secondKey], page: 2 }
    vi.mocked(keysAPI.list).mockResolvedValueOnce(firstPage).mockResolvedValueOnce(secondPage)
    const dailyMock = vi.mocked(usageAPI.getMyApiKeyDailyUsage)
      .mockReturnValueOnce(oldRequest.promise)
      .mockReturnValueOnce(currentRequest.promise)

    const wrapper = await mountKeys()
    const oldSignal = dailyMock.mock.calls[0][2]?.signal
    expect(oldSignal?.aborted).toBe(false)

    if (action === 'page change') {
      wrapper.getComponent({ name: 'Pagination' }).vm.$emit('update:page', 2)
    } else {
      await wrapper.get('button[title="common.refresh"]').trigger('click')
    }
    await flushPromises()

    expect(oldSignal?.aborted).toBe(true)
    expect(wrapper.get('[data-test="key-row"]').text()).toContain(secondKey.name)
    expect(dailyMock).toHaveBeenCalledTimes(2)
    expect(dailyMock.mock.calls[1]).toEqual([secondKey.id, 30, { signal: expect.any(AbortSignal) }])

    oldRequest.resolve(dailyUsageResponse(99))
    await flushPromises()
    expect(wrapper.get('[data-testid="daily-usage-loading"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="daily-usage-value"]').exists()).toBe(false)

    currentRequest.resolve(dailyUsageResponse(2.75))
    await flushPromises()
    expect(wrapper.get('[data-testid="daily-usage-value"]').text()).toContain('$2.75000000')
  })

  it('aborts daily usage requests when the view unmounts', async () => {
    const daily = Promise.withResolvers<ApiKeyDailyUsageResponse>()
    const dailyMock = vi.mocked(usageAPI.getMyApiKeyDailyUsage).mockReturnValueOnce(daily.promise)
    const wrapper = await mountKeys()
    const signal = dailyMock.mock.calls[0][2]?.signal
    expect(signal?.aborted).toBe(false)

    wrapper.unmount()
    wrappers.pop()
    expect(signal?.aborted).toBe(true)
    daily.resolve(dailyUsageResponse(99))
    await flushPromises()
  })
})

describe('KeysView provider selection (AC122/123)', () => {
  it('filters the create form and clears an incompatible selected group', async () => {
    const wrapper = await mountKeys()
    await wrapper.get('[data-tour="keys-create-btn"]').trigger('click')
    const provider = wrapper.get('[data-testid="key-form-provider"]')
    const group = () => wrapper.get('[data-tour="key-form-group"]')
    await provider.setValue('anthropic')
    expect(group().findAll('option').map(option => option.text())).toEqual(['', 'Claude'])
    await group().setValue('1')
    await provider.setValue('openai')
    expect(group().findAll('option').map(option => option.text())).toEqual(['', 'GPT'])
    expect((group().element as HTMLSelectElement).value).toBe('')
    await group().setValue('2')
    await provider.setValue('')
    expect((group().element as HTMLSelectElement).value).toBe('2')
    // The table's independent group filter still contains all groups.
    expect(wrapper.findAll('select')[0].text()).toContain('Grok')
  })

  it('initializes the edit provider without losing the group, then clears it after changing provider', async () => {
    const wrapper = await mountKeys()
    await wrapper.findAll('button').find(button => button.text() === 'common.edit')!.trigger('click')
    expect((wrapper.get('[data-testid="key-form-provider"]').element as HTMLSelectElement).value).toBe('openai')
    expect((wrapper.get('[data-tour="key-form-group"]').element as HTMLSelectElement).value).toBe('2')
    await wrapper.get('[data-testid="key-form-provider"]').setValue('other')
    expect((wrapper.get('[data-tour="key-form-group"]').element as HTMLSelectElement).value).toBe('')
    expect(wrapper.get('[data-tour="key-form-group"]').text()).toContain('Grok')
  })

  it('passes the selected group Claude Code restriction to the usage modal', async () => {
    const wrapper = await mountKeys()
    await wrapper.findAll('button').find(button => button.text() === 'keys.useKey')!.trigger('click')
    expect(wrapper.findComponent({ name: 'UseKeyModal' }).props('claudeCodeOnly')).toBe(true)
  })
})

describe('KeysView column settings, concurrency, and bulk editing (AC13, AC15, AC16, AC17)', () => {
  afterEach(() => {
    localStorage.clear()
  })

  it('hides optional ID column by default, persists toggles under keys.hiddenColumns, and renders concurrency states', async () => {
    localStorage.clear()
    vi.mocked(keysAPI.list).mockResolvedValueOnce({
      items: [
        { ...fixtureKey, id: 7, current_concurrency: null },
        { ...fixtureKey, id: 8, name: 'Zero concurrency', current_concurrency: 0 },
        { ...fixtureKey, id: 9, name: 'Active concurrency', current_concurrency: 3 }
      ] as ApiKey[],
      total: 3, page: 1, page_size: 20, pages: 1
    })

    const wrapper = await mountKeys()
    const visibleCols = () => wrapper.get('[data-test="columns"]').text().split(',')
    expect(visibleCols()).not.toContain('id')
    expect(visibleCols()).toContain('current_concurrency')
    expect(visibleCols()).toContain('group_name')

    const meta = JSON.parse(wrapper.get('[data-test="columns-meta"]').text()) as Array<{ key: string; sortable: boolean }>
    expect(meta.find(col => col.key === 'current_concurrency')?.sortable).toBe(true)
    expect(meta.find(col => col.key === 'group_name')?.sortable).toBe(true)

    expect(wrapper.findAll('[data-test="key-concurrency"]').map(n => n.text())).toEqual(['—', '0', '3'])

    await wrapper.get('[data-test="keys-column-settings-btn"]').trigger('click')
    const idOption = wrapper.get('[data-test="keys-column-settings-menu"]')
      .findAll('button')
      .find(b => b.text().includes('keys.id'))!
    await idOption.trigger('click')

    expect(visibleCols()).toContain('id')
    expect(wrapper.findAll('[data-test="key-id"]').map(n => n.text())).toEqual(['#7', '#8', '#9'])
    expect(JSON.parse(localStorage.getItem('keys.hiddenColumns') || '[]')).not.toContain('id')
  })

  it('sends sort_by=current_concurrency and sort_by=group_name when sorting', async () => {
    const wrapper = await mountKeys()
    const table = wrapper.getComponent({ name: 'DataTable' })

    table.vm.$emit('sort', 'current_concurrency', 'asc')
    await flushPromises()
    expect(keysAPI.list).toHaveBeenLastCalledWith(
      1,
      expect.any(Number),
      expect.objectContaining({ sort_by: 'current_concurrency', sort_order: 'asc' }),
      expect.any(Object)
    )

    table.vm.$emit('sort', 'group_name', 'desc')
    await flushPromises()
    expect(keysAPI.list).toHaveBeenLastCalledWith(
      1,
      expect.any(Number),
      expect.objectContaining({ sort_by: 'group_name', sort_order: 'desc' }),
      expect.any(Object)
    )
  })

  it('keeps failed keys selected after a partial bulk update and clears selection on sort', async () => {
    vi.mocked(keysAPI.list).mockResolvedValue({
      items: [
        { ...fixtureKey, id: 1, name: 'First' },
        { ...fixtureKey, id: 2, name: 'Second' }
      ] as ApiKey[],
      total: 2, page: 1, page_size: 20, pages: 1
    })

    const wrapper = await mountKeys()
    await wrapper.get('[data-test="select-all"] input').setValue(true)
    await wrapper.get('[data-test="bulk-edit-keys"]').trigger('click')

    const modal = wrapper.findComponent({ name: 'BulkEditKeysModal' })
    expect(modal.props('show')).toBe(true)
    expect((modal.props('selectedKeys') as ApiKey[]).map(k => k.id)).toEqual([1, 2])

    modal.vm.$emit('updated', [1])
    await flushPromises()

    expect(keysAPI.list).toHaveBeenCalledTimes(2)
    expect(wrapper.get('[data-test="bulk-edit-keys"]').exists()).toBe(true)
    expect((modal.props('selectedKeys') as ApiKey[]).map(k => k.id)).toEqual([2])

    wrapper.getComponent({ name: 'DataTable' }).vm.$emit('sort', 'created_at', 'asc')
    await flushPromises()
    expect(wrapper.find('[data-test="bulk-edit-keys"]').exists()).toBe(false)
  })

  it('retains a failed deleted key ID and snapshot across refresh after partial bulk update (AC17)', async () => {
    const initialItems = [
      { ...fixtureKey, id: 1, name: 'First' },
      { ...fixtureKey, id: 2, name: 'Second' },
      { ...fixtureKey, id: 3, name: 'Deleted' }
    ] as ApiKey[]
    const refreshedItems = [
      { ...fixtureKey, id: 1, name: 'First' },
      { ...fixtureKey, id: 2, name: 'Second' }
    ] as ApiKey[]
    vi.mocked(keysAPI.list)
      .mockResolvedValueOnce({ items: initialItems, total: 3, page: 1, page_size: 20, pages: 1 })
      .mockResolvedValueOnce({ items: refreshedItems, total: 2, page: 1, page_size: 20, pages: 1 })

    const wrapper = await mountKeys()
    await wrapper.get('[data-test="select-all"] input').setValue(true)
    await wrapper.get('[data-test="bulk-edit-keys"]').trigger('click')

    const modal = wrapper.findComponent({ name: 'BulkEditKeysModal' })
    expect((modal.props('selectedKeys') as ApiKey[]).map(k => k.id)).toEqual([1, 2, 3])

    // Keys 1 and 2 succeed; key 3 failed and is no longer returned by the refreshed list.
    modal.vm.$emit('updated', [1, 2])
    await flushPromises()

    expect(keysAPI.list).toHaveBeenCalledTimes(2)
    expect(wrapper.get('[data-test="bulk-edit-keys"]').exists()).toBe(true)
    expect((modal.props('selectedKeys') as ApiKey[]).map(k => k.id)).toEqual([3])
    expect((modal.props('selectedKeys') as ApiKey[])[0].name).toBe('Deleted')
  })

  it('resets hidden columns to defaults cleanly when localStorage.setItem throws during load (AC13)', async () => {
    localStorage.setItem('keys.hiddenColumns', JSON.stringify(['status']))
    localStorage.setItem('keys.hiddenColumns.version', '2')
    const setItemSpy = vi.spyOn(window.localStorage, 'setItem').mockImplementation(() => {
      throw new DOMException('Quota exceeded', 'QuotaExceededError')
    })
    vi.spyOn(console, 'error').mockImplementation(() => {})

    const wrapper = await mountKeys()
    const visibleCols = wrapper.get('[data-test="columns"]').text().split(',')
    expect(visibleCols).toContain('status')
    expect(visibleCols).not.toContain('id')
    expect(visibleCols).not.toContain('rate_limit')
    expect(visibleCols).not.toContain('last_used_at')

    setItemSpy.mockRestore()
  })
})

describe('KeysView V10 conditional status, quota reset sync, and last_used_ip', () => {
  it('displays last_used_ip column values', async () => {
    vi.mocked(keysAPI.list).mockResolvedValueOnce({
      items: [
        { ...fixtureKey, id: 1, last_used_ip: '203.0.113.10' },
        { ...fixtureKey, id: 2, last_used_ip: null }
      ] as ApiKey[],
      total: 2, page: 1, page_size: 20, pages: 1
    })

    const wrapper = await mountKeys()
    expect(wrapper.get('[data-test="columns"]').text().split(',')).toContain('last_used_ip')
  })

  it('omits status when editing a quota_exhausted key without changing status to active', async () => {
    const updateMock = vi.fn().mockResolvedValue({ ...fixtureKey, id: 11, status: 'active' })
    ;(keysAPI as any).update = updateMock
    vi.mocked(keysAPI.list).mockResolvedValueOnce({
      items: [{
        ...fixtureKey,
        id: 11,
        name: 'Exhausted',
        status: 'quota_exhausted',
        quota: 10,
        quota_used: 10
      }] as ApiKey[],
      total: 1, page: 1, page_size: 20, pages: 1
    })

    const wrapper = await mountKeys()
    const editBtn = wrapper.findAll('button').find((b) => b.text().includes('common.edit'))!
    await editBtn.trigger('click')
    await flushPromises()

    await wrapper.find('#key-form').trigger('submit.prevent')
    await flushPromises()

    expect(updateMock).toHaveBeenCalledTimes(1)
    expect('status' in updateMock.mock.calls[0][1]).toBe(false)
  })

  it('includes status=active when explicitly enabling an expired key in edit modal', async () => {
    const updateMock = vi.fn().mockResolvedValue({ ...fixtureKey, id: 13, status: 'active' })
    ;(keysAPI as any).update = updateMock
    vi.mocked(keysAPI.list).mockResolvedValueOnce({
      items: [{
        ...fixtureKey,
        id: 13,
        name: 'Expired',
        status: 'expired',
        quota: 10,
        quota_used: 0
      }] as ApiKey[],
      total: 1, page: 1, page_size: 20, pages: 1
    })

    const wrapper = await mountKeys()
    const editBtn = wrapper.findAll('button').find((b) => b.text().includes('common.edit'))!
    await editBtn.trigger('click')
    await flushPromises()

    const statusSelect = wrapper.findAll('#key-form select').at(2)!
    await statusSelect.setValue('active')
    await wrapper.find('#key-form').trigger('submit.prevent')
    await flushPromises()

    expect(updateMock).toHaveBeenCalledTimes(1)
    expect(updateMock.mock.calls[0][1].status).toBe('active')
  })

  it('syncs table row and edit form status on resetQuotaUsed without overwriting draft name', async () => {
    const updateMock = vi.fn().mockResolvedValue({
      ...fixtureKey,
      id: 12,
      name: 'Old Name',
      status: 'active',
      quota: 10,
      quota_used: 0
    })
    ;(keysAPI as any).update = updateMock
    vi.mocked(keysAPI.list).mockResolvedValueOnce({
      items: [{
        ...fixtureKey,
        id: 12,
        name: 'Old Name',
        status: 'quota_exhausted',
        quota: 10,
        quota_used: 10
      }] as ApiKey[],
      total: 1, page: 1, page_size: 20, pages: 1
    })

    const wrapper = await mountKeys()
    const editBtn = wrapper.findAll('button').find((b) => b.text().includes('common.edit'))!
    await editBtn.trigger('click')
    await flushPromises()

    const nameInput = wrapper.find('input[placeholder="keys.namePlaceholder"]')
    await nameInput.setValue('Unsaved Draft Name')

    const resetBtn = wrapper.findAll('button').find((b) => b.text().includes('keys.reset'))!
    await resetBtn.trigger('click')
    const confirmReset = wrapper.findAllComponents({ name: 'ConfirmDialog' })[1]
    confirmReset.vm.$emit('confirm')
    await flushPromises()

    expect(updateMock).toHaveBeenCalledWith(12, { reset_quota: true })
    expect((nameInput.element as HTMLInputElement).value).toBe('Unsaved Draft Name')
  })
})
