import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { reactive } from 'vue'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createI18n } from 'vue-i18n'
import GroupsView from '../GroupsView.vue'
import { getUsageSummary } from '@/api/admin/groups'

const { api, clientGet } = vi.hoisted(() => ({
  api: { list: vi.fn(), getUsageSummary: vi.fn(), getCapacitySummary: vi.fn() },
  clientGet: vi.fn(),
}))
const auth = reactive({ isSimpleMode: false, runModePending: false })
vi.mock('@/api/admin', () => ({ adminAPI: { groups: api } }))
vi.mock('@/api/client', () => ({ apiClient: { get: clientGet } }))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => auth }))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showError: vi.fn() }) }))
vi.mock('@/stores/onboarding', () => ({ useOnboardingStore: () => ({ isCurrentStep: () => false }) }))

enableAutoUnmount(afterEach)
const group = {
  id: 12, name: 'Quota group', platform: 'openai', status: 'active', sort_order: 0,
  created_at: '2026-12-13T00:00:00Z', updated_at: '2026-12-13T00:00:00Z',
  rate_multiplier: 1, subscription_type: 'subscription',
  daily_limit_usd: 25, weekly_limit_usd: 100, monthly_limit_usd: 400,
}
const page = { items: [group], total: 1, pages: 1 }
const latestUsage = {
  group_id: 12, today_cost: 8.25, yesterday_cost: 7.5, this_week_cost: 18.5,
  this_month_cost: 28.5, total_cost: 8000,
}
const oldUsage = {
  group_id: 12, today_cost: 2.5, yesterday_cost: 1.5, this_week_cost: 2.5,
  this_month_cost: 5.5, total_cost: 2500,
}
const pending = <T,>() => {
  let resolve!: (value: T) => void
  let reject!: (reason?: unknown) => void
  const promise = new Promise<T>((yes, no) => { resolve = yes; reject = no })
  return { promise, resolve, reject }
}

async function mountView(summary: unknown[] | Promise<unknown[]> = []) {
  api.list.mockResolvedValue(page)
  api.getUsageSummary.mockReturnValue(summary)
  api.getCapacitySummary.mockResolvedValue([])
  const wrapper = mount(GroupsView, {
    global: {
      plugins: [createPinia(), createI18n({ legacy: false, locale: 'en', missingWarn: false })],
      stubs: {
        AppLayout: { template: '<div><slot /></div>' },
        TablePageLayout: { template: '<div><slot name="filters" /><slot name="table" /></div>' },
        DataTable: {
          props: ['columns', 'data'],
          template: `<div>
            <div v-for="row in data" :key="row.id" :data-row="row.id">
              <div data-quota><slot name="cell-billing_type" :row="row" /></div>
              <div data-usage><slot name="cell-usage" :row="row" /></div>
            </div>
          </div>`,
        },
        BaseDialog: true, Select: true, Icon: true,
        GroupRateMultipliersModal: true, GroupRPMOverridesModal: true,
      },
    },
  })
  return wrapper
}

type View = Awaited<ReturnType<typeof mountView>>
const quota = (view: View) => view.get('[data-row="12"] [data-quota]')
const usage = (view: View) => view.get('[data-row="12"] [data-usage]')
const expectQuotaCost = (view: View, daily: string, weekly: string, monthly: string) => {
  expect(quota(view).text()).toContain(`${daily} / $25/admin.groups.limitDay`)
  expect(quota(view).text()).toContain(`${weekly} / $100/admin.groups.limitWeek`)
  expect(quota(view).text()).toContain(`${monthly} / $400/admin.groups.limitMonth`)
}
const expectUsageCosts = (view: View, today: string, yesterday: string, total: string) => {
  expect(usage(view).findAll('div > span + span').map(cost => cost.text())).toEqual([today, yesterday, total])
  expect(usage(view).text()).toContain(`admin.groups.usageToday${today}`)
  expect(usage(view).text()).toContain(`dates.yesterday${yesterday}`)
  expect(usage(view).text()).toContain(`admin.groups.usageTotal${total}`)
}

beforeEach(() => {
  vi.resetAllMocks()
  Object.assign(auth, { isSimpleMode: false, runModePending: false })
  localStorage.removeItem('group-hidden-columns')
  api.getCapacitySummary.mockResolvedValue([])
})
afterEach(() => localStorage.removeItem('group-hidden-columns'))

describe('getUsageSummary timezone contract (V09 T36)', () => {
  it('calls the HTTP client with the summary URL alone', async () => {
    clientGet.mockResolvedValue({ data: [latestUsage] })
    await expect(getUsageSummary()).resolves.toEqual([latestUsage])
    expect(clientGet).toHaveBeenCalledTimes(1)
    expect(clientGet).toHaveBeenCalledWith('/admin/groups/usage-summary')
  })
})

describe('GroupsView usage values (V09 T36)', () => {
  it('calls the usage summary without browser timezone arguments', async () => {
    await mountView()
    await flushPromises()
    expect(api.getUsageSummary).toHaveBeenCalledTimes(1)
    expect(api.getUsageSummary).toHaveBeenCalledWith()
  })

  it('shows dashes while loading, then renders real zeroes in all periods', async () => {
    const response = pending<unknown[]>()
    const view = await mountView(response.promise)
    await flushPromises()
    expect(usage(view).text()).toBe('—')
    expectQuotaCost(view, '—', '—', '—')
    response.resolve([{
      group_id: 12, today_cost: 0, yesterday_cost: 0, this_week_cost: 0,
      this_month_cost: 0, total_cost: 0,
    }])
    await flushPromises()
    expectQuotaCost(view, '$0.00', '$0.00', '$0.00')
    expectUsageCosts(view, '$0.00', '$0.00', '$0.00')
  })

  it.each([
    ['null', { yesterday_cost: null, this_week_cost: null, this_month_cost: null }],
    ['undefined', { yesterday_cost: undefined, this_week_cost: undefined, this_month_cost: undefined }],
    ['missing fields', {}],
    ['NaN', { yesterday_cost: Number.NaN, this_week_cost: Number.NaN, this_month_cost: Number.NaN }],
    ['infinity', {
      yesterday_cost: Number.POSITIVE_INFINITY, this_week_cost: Number.POSITIVE_INFINITY,
      this_month_cost: Number.POSITIVE_INFINITY,
    }],
  ])('renders unavailable period costs as dashes for %s values', async (_label, periods) => {
    const view = await mountView([{
      group_id: 12, today_cost: 1, total_cost: 2, ...periods,
    }])
    await flushPromises()
    expectQuotaCost(view, '$1.00', '—', '—')
    expectUsageCosts(view, '$1.00', '—', '$2.00')
  })

  it.each([
    ['missing daily cost', {}],
    ['undefined daily cost', { today_cost: undefined }],
    ['null daily cost', { today_cost: null }],
    ['non-finite daily cost', { today_cost: Number.NaN }],
  ])('renders unavailable daily cost as a dash for %s', async (_label, daily) => {
    const view = await mountView([{ group_id: 12, total_cost: 99, ...daily }])
    await flushPromises()
    expectQuotaCost(view, '—', '—', '—')
    expectUsageCosts(view, '—', '—', '$99.00')
  })

  it('renders a missing group record as dashes', async () => {
    const view = await mountView([{ ...latestUsage, group_id: 99 }])
    await flushPromises()
    expectQuotaCost(view, '—', '—', '—')
    expectUsageCosts(view, '—', '—', '—')
  })

  it('formats decimal, hundred-plus, and thousand-plus costs at the established precision', async () => {
    const view = await mountView([{
      group_id: 12, today_cost: 1.25, yesterday_cost: 123.456,
      this_week_cost: 100, this_month_cost: 1000, total_cost: 9876,
    }])
    await flushPromises()
    expectQuotaCost(view, '$1.25', '$100.0', '$1000')
    expectUsageCosts(view, '$1.25', '$123.5', '$9876')
  })

  it('clears displayed costs on refresh and keeps dashes after a request fails', async () => {
    const view = await mountView([latestUsage])
    await flushPromises()
    expectQuotaCost(view, '$8.25', '$18.50', '$28.50')
    expectUsageCosts(view, '$8.25', '$7.50', '$8000')
    const response = pending<unknown[]>()
    api.getUsageSummary.mockReturnValueOnce(response.promise)
    await view.get('button[title="common.refresh"]').trigger('click')
    await flushPromises()
    expectQuotaCost(view, '—', '—', '—')
    expect(usage(view).text()).toBe('—')
    response.reject(new Error('offline'))
    await flushPromises()
    expectQuotaCost(view, '—', '—', '—')
    expectUsageCosts(view, '—', '—', '—')
  })

  it('keeps the latest request on top when an older success resolves later', async () => {
    const old = pending<unknown[]>()
    const fresh = pending<unknown[]>()
    const view = await mountView(old.promise)
    await flushPromises()
    api.getUsageSummary.mockReturnValueOnce(fresh.promise)
    await view.get('button[title="common.refresh"]').trigger('click')
    await flushPromises()
    expect(api.getUsageSummary).toHaveBeenCalledTimes(2)
    fresh.resolve([latestUsage])
    await flushPromises()
    old.resolve([oldUsage])
    await flushPromises()
    expectQuotaCost(view, '$8.25', '$18.50', '$28.50')
    expectUsageCosts(view, '$8.25', '$7.50', '$8000')
  })

  it('invalidates old usage as soon as a list refresh starts', async () => {
    const old = pending<unknown[]>()
    const list = pending<typeof page>()
    const fresh = pending<unknown[]>()
    const view = await mountView(old.promise)
    await flushPromises()
    api.list.mockReturnValueOnce(list.promise)
    api.getUsageSummary.mockReturnValueOnce(fresh.promise)
    await view.get('button[title="common.refresh"]').trigger('click')
    old.resolve([oldUsage])
    await flushPromises()
    expect(api.getUsageSummary).toHaveBeenCalledTimes(1)
    expectQuotaCost(view, '—', '—', '—')
    expectUsageCosts(view, '—', '—', '—')
    list.resolve(page)
    await flushPromises()
    expect(usage(view).text()).toBe('—')
    fresh.resolve([latestUsage])
    await flushPromises()
    expectQuotaCost(view, '$8.25', '$18.50', '$28.50')
    expectUsageCosts(view, '$8.25', '$7.50', '$8000')
  })

  it('does not let a stale rejection end the latest loading state', async () => {
    const old = pending<unknown[]>()
    const fresh = pending<unknown[]>()
    const view = await mountView(old.promise)
    await flushPromises()
    api.getUsageSummary.mockReturnValueOnce(fresh.promise)
    await view.get('button[title="common.refresh"]').trigger('click')
    await flushPromises()
    old.reject(new Error('stale failure'))
    await flushPromises()
    expect(usage(view).text()).toBe('—')
    fresh.resolve([{
      group_id: 12, today_cost: 18.5, yesterday_cost: 100, this_week_cost: 500,
      this_month_cost: 1000, total_cost: 1850,
    }])
    await flushPromises()
    expectQuotaCost(view, '$18.50', '$500.0', '$1000')
    expectUsageCosts(view, '$18.50', '$100.0', '$1850')
  })
})
