import { describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import SupportedModelChip from '../SupportedModelChip.vue'
import type { UserSupportedModel } from '@/api/channels'

vi.mock('vue-i18n', () => ({
  useI18n: () => ({ t: (key: string) => key }),
}))

const model: UserSupportedModel = {
  name: 't14-synthetic',
  platform: 'anthropic',
  pricing: {
    billing_mode: 'token',
    input_price: 0.000003,
    output_price: 0.000015,
    cache_write_price: 0.000004,
    cache_write_1h_price: 0.000006,
    cache_read_price: 0.0000003,
    image_output_price: null,
    per_request_price: null,
    intervals: [{
      min_tokens: 0, max_tokens: null,
      input_price: 0, output_price: null,
      cache_write_price: null, cache_write_1h_price: null, cache_read_price: null,
      per_request_price: null,
      input_multiplier: 2, output_multiplier: 3, cache_write_multiplier: 2, cache_read_multiplier: 4,
    }],
    time_pricing: {
      timezone: 'Asia/Shanghai', weekdays_only: true,
      periods: [{ start_minute: 540, end_minute: 1080, multiplier: 2 }],
    },
  },
}

function mountChip(value = model) {
  return mount(SupportedModelChip, {
    props: { model: value },
    global: { stubs: { Teleport: true, PlatformIcon: true } },
  })
}

describe('SupportedModelChip T14 pricing disclosure', () => {
  it('displays all four derived components and distinct 1h cache price on keyboard focus', async () => {
    const wrapper = mountChip()
    await wrapper.get('[tabindex="0"]').trigger('focusin')
    const tooltip = wrapper.get('[role="tooltip"]')
    expect(tooltip.isVisible()).toBe(true)
    expect(tooltip.text()).toContain('$0 / $45')
    expect(tooltip.text()).toContain('$8 availableChannels.pricing.unitPerMillion')
    expect(tooltip.text()).toContain('modelSquare.columns.cacheWrite1h')
    expect(tooltip.text()).toContain('$12 availableChannels.pricing.unitPerMillion')
    expect(tooltip.text()).toContain('$1.2 availableChannels.pricing.unitPerMillion')
    expect(tooltip.text()).toContain('modelSquare.timePricingWeekdays')
    expect(tooltip.text()).toContain('09:00–18:00')
    wrapper.unmount()
  })

  it('does not derive a missing interval input price from the flat price without a multiplier', () => {
    const value = structuredClone(model)
    value.pricing!.intervals = [{
      min_tokens: 0, max_tokens: null, input_price: null, output_price: 1.5e-5,
      cache_write_price: null, cache_read_price: null, per_request_price: null,
    }]
    const wrapper = mountChip(value)
    const tooltip = wrapper.get('[role="tooltip"]').text()
    expect(tooltip).toContain('- / $15')
    expect(tooltip).not.toContain('$3 / $15')
    wrapper.unmount()
  })

  it('derives both cache write tiers from the catalog bases supplied by ListAvailable', () => {
    const value = structuredClone(model)
    value.pricing!.cache_write_price = 3.75e-6
    value.pricing!.intervals = [{
      min_tokens: 0, max_tokens: null, input_price: 3e-6, output_price: 1.5e-5,
      cache_write_price: null, cache_read_price: null, per_request_price: null,
      cache_write_multiplier: 2,
    }]
    const wrapper = mountChip(value)
    const tooltip = wrapper.get('[role="tooltip"]').text()
    expect(tooltip).toContain('$7.5 availableChannels.pricing.unitPerMillion')
    expect(tooltip).toContain('$12 availableChannels.pricing.unitPerMillion')
    wrapper.unmount()
  })

  it('retains explicit zero 1h price and omits weekday wording for legacy schedules', () => {
    const legacy = structuredClone(model)
    legacy.pricing!.intervals[0]!.cache_write_1h_price = 0
    delete legacy.pricing!.time_pricing!.weekdays_only
    const wrapper = mountChip(legacy)
    const tooltip = wrapper.get('[role="tooltip"]')
    const hourPrice = wrapper.findAllComponents({ name: 'PricingRow' })
      .find(row => row.props('label') === 'modelSquare.columns.cacheWrite1h')
    expect(hourPrice?.props('value')).toBe(0)
    expect(tooltip.text()).not.toContain('modelSquare.timePricingWeekdays')
    wrapper.unmount()
  })
})
