import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import AccountUsageCell from '../AccountUsageCell.vue'
import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'
import type { Account, AccountUsageInfo, UsageProgress } from '@/types'

const { getUsage } = vi.hoisted(() => ({ getUsage: vi.fn() }))

vi.mock('@/api/admin', () => ({
  adminAPI: { accounts: { getUsage }, grok: { queryQuota: vi.fn() } }
}))

function makeAccount(platform = 'openai', type = 'oauth'): Account {
  return {
    id: 712,
    name: 'weekly-estimate',
    platform,
    type,
    proxy_id: null,
    concurrency: 1,
    priority: 1,
    status: 'active',
    error_message: null,
    last_used_at: null,
    expires_at: null,
    auto_pause_on_expired: true,
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T00:00:00Z',
    schedulable: true,
    rate_limited_at: null,
    rate_limit_reset_at: null,
    overload_until: null,
    temp_unschedulable_until: null,
    temp_unschedulable_reason: null,
    session_window_start: null,
    session_window_end: null,
    session_window_status: null
  } as Account
}

function usage(options: {
  platform?: string
  type?: string
  sevenDay?: UsageProgress | null
  fiveHour?: UsageProgress | null
} = {}) {
  const account = Object.freeze(makeAccount(options.platform, options.type))
  const snapshot = Object.freeze({
    updated_at: null,
    five_hour: options.fiveHour ?? null,
    seven_day: options.sevenDay ?? null,
    seven_day_sonnet: null
  }) as AccountUsageInfo
  getUsage.mockResolvedValue(snapshot)
  const i18n = createI18n({ legacy: false, locale: 'en', messages: { en, zh } })
  return { account, snapshot, i18n }
}

function progress(utilization: number, cost: number): UsageProgress {
  return {
    utilization,
    resets_at: null,
    remaining_seconds: 0,
    window_stats: { requests: 0, tokens: 0, cost }
  }
}

async function mountCell(options: Parameters<typeof usage>[0] = {}, locale: 'en' | 'zh' = 'en') {
  const setup = usage(options)
  setup.i18n.global.locale.value = locale
  const wrapper = mount(AccountUsageCell, {
    props: { account: setup.account },
    global: { plugins: [setup.i18n] }
  })
  await flushPromises()
  return { ...setup, wrapper }
}

describe('AccountUsageCell OpenAI weekly estimate (V09-AC191)', () => {
  beforeEach(() => {
    getUsage.mockReset()
    Object.defineProperty(window, 'matchMedia', {
      writable: true,
      value: vi.fn().mockReturnValue({ matches: true, addListener: vi.fn(), removeListener: vi.fn(), addEventListener: vi.fn(), removeEventListener: vi.fn() })
    })
  })

  it.each([
    ['en', 12.5, 25, 'Est. $50.00', 'Estimated weekly cost'],
    ['zh', 3, 150, '估算 $2.00', '仅估算展示']
  ] as const)('shows a localized finite estimate (%s)', async (locale, cost, utilization, text, tooltip) => {
    const { wrapper } = await mountCell({ sevenDay: progress(utilization, cost) }, locale)
    const badge = wrapper.get('[data-testid="estimated-weekly-cost"]')
    expect(badge.text()).toBe(text)
    expect(badge.attributes('title')).toContain(tooltip)
    expect(badge.attributes('title')).not.toMatch(/weeklyEstimatedCostTooltip/)
    expect(badge.text()).not.toMatch(/weeklyEstimatedCostLabel/)
    expect(getUsage).toHaveBeenCalledTimes(1)
    wrapper.unmount()
  })

  it('does not estimate 5h rows or missing 7d/window stats', async () => {
    const fiveHour = progress(25, 12.5)
    const first = await mountCell({ fiveHour })
    expect(first.wrapper.find('[data-testid="estimated-weekly-cost"]').exists()).toBe(false)
    first.wrapper.unmount()
    const noWindowStats = progress(25, 12.5)
    noWindowStats.window_stats = undefined
    const second = await mountCell({ sevenDay: noWindowStats })
    expect(second.wrapper.find('[data-testid="estimated-weekly-cost"]').exists()).toBe(false)
    second.wrapper.unmount()
  })

  it.each([
    ['zero cost', 0, 25], ['negative cost', -5, 25], ['NaN cost', NaN, 25],
    ['infinite cost', Infinity, 25], ['negative infinite cost', -Infinity, 25],
    ['undefined cost', undefined, 25], ['zero utilization', 12.5, 0],
    ['negative utilization', 12.5, -10], ['NaN utilization', 12.5, NaN],
    ['infinite utilization', 12.5, Infinity], ['negative infinite utilization', 12.5, -Infinity],
    ['overflow result', Number.MAX_VALUE, 1], ['underflow result', 1e-320, 1e20]
  ])('hides invalid %s without substituting zero', async (_label, cost, utilization) => {
    const { wrapper } = await mountCell({ sevenDay: progress(utilization as number, cost as number) })
    expect(wrapper.find('[data-testid="estimated-weekly-cost"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it.each([
    ['anthropic', 'oauth'], ['openai', 'apikey'], ['antigravity', 'oauth'],
    ['gemini', 'oauth'], ['grok', 'oauth'], ['ollama', 'oauth']
  ])('does not estimate non-OpenAI OAuth scope (%s/%s)', async (platform, type) => {
    const { wrapper } = await mountCell({ platform, type, sevenDay: progress(25, 12.5) })
    expect(wrapper.find('[data-testid="estimated-weekly-cost"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('estimates even when requests and tokens are zero, without triggering financial APIs', async () => {
    const { wrapper } = await mountCell({ sevenDay: progress(25, 12.5) })
    expect(wrapper.get('[data-testid="estimated-weekly-cost"]').text()).toBe('Est. $50.00')
    expect(getUsage).toHaveBeenCalledTimes(1)
    expect(getUsage.mock.calls[0][0]).toBe(712)
    expect(getUsage.mock.calls[0]).toHaveLength(1)
    wrapper.unmount()
  })

  it('retains the previously loaded estimate when refresh fails', async () => {
    const { wrapper } = await mountCell({ sevenDay: progress(25, 12.5) })
    getUsage.mockRejectedValueOnce(new Error('offline'))
    await wrapper.setProps({ manualRefreshToken: 1 })
    await flushPromises()
    expect(wrapper.get('[data-testid="estimated-weekly-cost"]').text()).toBe('Est. $50.00')
    wrapper.unmount()
  })
})
