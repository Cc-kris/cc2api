import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import GroupOptionItem from '../GroupOptionItem.vue'

const i18n = createI18n({
  legacy: false,
  locale: 'en',
  messages: {
    en: {
      groups: {
        subscription: 'Sub',
        peakRate: 'Peak {multiplier}x · {start}–{end}',
        peakRateActive: 'Peak now {multiplier}x · {start}–{end}',
        peakRateTimezone: 'Server local time',
      },
    },
  },
})

const mountItem = (peakRate: Record<string, unknown> | null) =>
  mount(GroupOptionItem, {
    props: { name: 'Example', platform: 'anthropic', rateMultiplier: 1, peakRate },
    global: { plugins: [i18n], stubs: { PlatformIcon: true } },
  })

describe('GroupOptionItem peak-rate pill (V09-R07 / AC17)', () => {
  beforeEach(() => {
    // 14:00–18:00 window; pin "now" inside it.
    vi.useFakeTimers()
    vi.setSystemTime(new Date(2026, 0, 1, 15, 0))
  })
  afterEach(() => {
    vi.useRealTimers()
  })

  const window = {
    peak_rate_enabled: true,
    peak_start: '14:00',
    peak_end: '18:00',
    peak_rate_multiplier: 1.5,
  }

  it('shows the time range and multiplier while the peak is active', () => {
    const text = mountItem(window).text()
    expect(text).toContain('Peak now 1.5x · 14:00–18:00')
  })

  it('shows a passive hint outside the window', () => {
    vi.setSystemTime(new Date(2026, 0, 1, 19, 0))
    const text = mountItem(window).text()
    expect(text).toContain('Peak 1.5x · 14:00–18:00')
    expect(text).not.toContain('Peak now')
  })

  it('renders nothing when peak rate is disabled', () => {
    expect(mountItem({ ...window, peak_rate_enabled: false }).text()).not.toContain('Peak')
    expect(mountItem(null).text()).not.toContain('Peak')
  })

  it('keeps the base rate pill next to the peak pill', () => {
    const text = mountItem(window).text()
    expect(text).toContain('1x')
    expect(text).toContain('Peak now')
  })
})