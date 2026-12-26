import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'
import type { Account, AntigravityQuotaGroup } from '@/types'
import AccountUsageCell from '../AccountUsageCell.vue'
import UsageProgressBar from '../UsageProgressBar.vue'

const { getUsage } = vi.hoisted(() => ({ getUsage: vi.fn() }))
vi.mock('@/api/admin', () => ({ adminAPI: { accounts: { getUsage } } }))

const account = { id: 3801, platform: 'antigravity', type: 'oauth', extra: {} } as Account
const query = '[data-testid="antigravity-active-query"]'
const reset = '2030-03-01T09:00:00Z'
const groups: AntigravityQuotaGroup[] = [
  { key: 'gemini', name: 'Gemini Models', windows: [
    { window: 'weekly', utilization: 12.6, resets_at: reset },
    { window: '5h', utilization: 7.2, resets_at: null }
  ] },
  { key: 'gemini-argon-wtu', name: 'Gemini Argon', windows: [
    { window: 'weekly', utilization: 31, resets_at: null },
    { window: '5h', utilization: 4, resets_at: reset }
  ] },
  { key: '3p', name: 'Claude and GPT', windows: [
    { window: '5h', utilization: 0, resets_at: null },
    { window: 'weekly', utilization: 88, resets_at: reset }
  ] }
]
const perModel = Object.fromEntries(
  ['gemini-3-pro-low', 'gemini-3-flash', 'gemini-3-pro-image', 'claude-sonnet-4-6']
    .map(model => [model, { utilization: 99, reset_time: reset }])
)

function mountCell(locale = 'en') {
  return mount(AccountUsageCell, {
    props: { account },
    global: { plugins: [createI18n({ legacy: false, locale, messages: { en, zh } })] }
  })
}

enableAutoUnmount(afterEach)
beforeEach(() => {
  getUsage.mockReset()
  vi.stubGlobal('matchMedia', () => Object.assign(new EventTarget(), { matches: true }))
})
afterEach(() => { vi.unstubAllGlobals(); vi.restoreAllMocks() })

describe('Antigravity quota groups', () => {
  it.each([['en', 'wk'], ['zh', '周']])('renders ordered %s windows instead of model bars and keeps credits', async (locale, week) => {
    getUsage.mockResolvedValue({
      antigravity_quota_groups: groups,
      antigravity_quota: perModel,
      ai_credits: [{ amount: 25 }]
    })
    const wrapper = mountCell(locale)
    await flushPromises()
    const bars = wrapper.findAllComponents(UsageProgressBar)
    expect(bars.map(bar => [bar.props('label'), bar.props('utilization'), bar.props('resetsAt'),
      bar.props('color'), bar.attributes('title')])).toEqual([
      [`G·${week}`, 13, reset, 'indigo', 'Gemini Models'],
      ['G·5h', 7, null, 'emerald', 'Gemini Models'],
      [`A·${week}`, 31, null, 'indigo', 'Gemini Argon'],
      ['A·5h', 4, reset, 'indigo', 'Gemini Argon'],
      ['C·5h', 0, null, 'amber', 'Claude and GPT'],
      [`C·${week}`, 88, reset, 'purple', 'Claude and GPT']
    ])
    expect(wrapper.text()).not.toContain('G3P')
    expect(wrapper.text()).toContain('💳')
    expect(wrapper.text()).toContain(': 25')
  })

  it.each([undefined, null, [], [{ ...groups[0], windows: [] }]].map(summary => ({ summary })))('falls back to model bars for $summary', async ({ summary }) => {
    getUsage.mockResolvedValue({ antigravity_quota_groups: summary, antigravity_quota: perModel })
    const wrapper = mountCell()
    await flushPromises()
    expect(wrapper.findAllComponents(UsageProgressBar).map(bar => bar.props('label')))
      .toEqual(['G3P', 'G3F', 'G31FI', 'Claude'])
  })

  it.each([
    ['quota', { antigravity_quota_groups: groups }],
    ['forbidden', { is_forbidden: true }],
    ['reauth', { needs_reauth: true }],
    ['degraded', { error: 'degraded' }],
    ['empty', {}],
    ['transport failure', null]
  ] as const)('allows a forced active query after %s and disables repeat clicks', async (_, initial) => {
    if (initial) getUsage.mockResolvedValueOnce(initial)
    else {
      vi.spyOn(console, 'error').mockImplementation(() => {})
      getUsage.mockRejectedValueOnce(new Error('offline fixture'))
    }
    let finish!: (data: unknown) => void
    getUsage.mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
    const wrapper = mountCell()
    await flushPromises()
    const button = wrapper.get(query)
    expect(button.text()).toBe('Query')
    await button.trigger('click')
    expect(getUsage).toHaveBeenLastCalledWith(account.id, 'active', true)
    expect(button.attributes('disabled')).toBeDefined()
    expect(button.get('svg').classes()).toContain('animate-spin')
    expect(wrapper.attributes('aria-busy')).toBe('true')
    await button.trigger('click')
    expect(getUsage).toHaveBeenCalledTimes(2)
    finish({ antigravity_quota: perModel })
    await flushPromises()
    expect(wrapper.text()).toContain('99%')
    expect(button.attributes('disabled')).toBeUndefined()
    expect(wrapper.attributes('aria-busy')).toBe('false')
  })

  it('keeps the previous group values during a passive refresh without showing skeletons', async () => {
    let finish!: (data: unknown) => void
    getUsage.mockResolvedValueOnce({ antigravity_quota_groups: groups })
      .mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
    const wrapper = mountCell()
    await flushPromises()
    const bar = wrapper.getComponent(UsageProgressBar).element
    await wrapper.setProps({ manualRefreshToken: 1 })
    await flushPromises()
    expect(wrapper.attributes('aria-busy')).toBe('true')
    expect(wrapper.getComponent(UsageProgressBar).element).toBe(bar)
    expect(wrapper.text()).toContain('13%')
    expect(wrapper.find('.animate-pulse').exists()).toBe(false)
    expect(wrapper.find(query).exists()).toBe(false)
    finish({ antigravity_quota: perModel })
    await flushPromises()
    expect(wrapper.attributes('aria-busy')).toBe('false')
    expect(wrapper.text()).toContain('99%')
    expect(wrapper.find(query).exists()).toBe(true)
  })
})
