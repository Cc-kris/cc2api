import { enableAutoUnmount, mount } from '@vue/test-utils'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { createI18n } from 'vue-i18n'
import GroupBadge from '../GroupBadge.vue'
import GroupOptionItem from '../GroupOptionItem.vue'
import PeakRatePill from '../PeakRatePill.vue'
import PlatformIcon from '../PlatformIcon.vue'

enableAutoUnmount(afterEach)
afterEach(() => vi.useRealTimers())

const i18n = createI18n({
  legacy: false,
  locale: 'en',
  messages: {
    en: {
      groups: {
        peakRate: 'Peak {multiplier}x · {start}–{end}',
        peakRateActive: 'Peak now {multiplier}x · {start}–{end}',
        peakRateTimezone: 'Server local time',
      },
    },
  },
})

describe('GroupOptionItem long names (V09 T36)', () => {
  it('preserves the full multiline name and clamps its display without changing a standalone badge', () => {
    const name = `Team one\n${'abcdefghij'.repeat(15)}\nTeam two\nTeam three`
    const item = mount(GroupOptionItem, {
      props: { name, platform: 'openai', description: 'Full description' },
      global: { plugins: [i18n] },
    })
    const badge = item.getComponent(GroupBadge)
    expect(badge.get('span.truncate').element.textContent).toBe(name)
    expect(badge.attributes('title')).toBe(name)
    expect(item.get('[title="Full description"]').text()).toContain('Full description')
    expect(badge.classes()).toEqual(expect.arrayContaining([
      'max-w-full', 'min-w-0', '[&_span.truncate]:line-clamp-3',
      '[&_span.truncate]:whitespace-pre-wrap', '[&_span.truncate]:[overflow-wrap:anywhere]',
    ]))

    const standalone = mount(GroupBadge, { props: { name, platform: 'openai' }, global: { plugins: [i18n] } })
    expect(standalone.get('span.truncate').element.textContent).toBe(name)
    expect(standalone.classes()).not.toContain('[&_span.truncate]:line-clamp-3')
  })

  it('retains the platform icon, base rate, peak rate and nonshrinking selection check beside a long name', async () => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date(2026, 0, 1, 15, 0))
    const item = mount(GroupOptionItem, {
      props: {
        name: `Team\n${'Z'.repeat(200)}`,
        platform: 'anthropic',
        subscriptionType: 'subscription',
        rateMultiplier: 2,
        selected: true,
        peakRate: { peak_rate_enabled: true, peak_start: '14:00', peak_end: '18:00', peak_rate_multiplier: 1.5 },
      },
      global: { plugins: [i18n] },
    })
    const platform = item.getComponent(PlatformIcon)
    expect(platform.props('platform')).toBe('anthropic')
    expect(platform.get('svg').classes()).toContain('flex-shrink-0')
    const rates = item.get('div.shrink-0')
    expect(rates.getComponent(PeakRatePill).text()).toContain('Peak now 1.5x · 14:00–18:00')
    const rate = rates.get('span.whitespace-nowrap.px-3')
    expect(rate.text()).toBe('2x 倍率')
    expect(rates.find('svg.shrink-0').exists()).toBe(true)

    return item.setProps({ userRateMultiplier: 1.25 }).then(() => {
      expect(rate.get('.line-through').text()).toBe('2x')
      expect(rate.get('.font-bold').text()).toBe('1.25x')
    })
  })

  it('still renders a short name and does not display a check when unselected', () => {
    const item = mount(GroupOptionItem, {
      props: { name: 'Team', platform: 'openai' },
      global: { plugins: [i18n] },
    })
    expect(item.getComponent(GroupBadge).get('.truncate').text()).toBe('Team')
    expect(item.find('div.shrink-0 svg').exists()).toBe(false)
  })
})
