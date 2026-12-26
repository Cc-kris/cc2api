import { createI18n } from 'vue-i18n'
import { mount } from '@vue/test-utils'
import { describe, expect, it, vi } from 'vitest'
import PricingEntryCard from '../PricingEntryCard.vue'
import type { PricingFormEntry } from '../types'
import zh from '@/i18n/locales/zh'
import en from '@/i18n/locales/en'

vi.mock('@/api/admin/channels', () => ({
  default: { getModelDefaultPricing: vi.fn() },
  BillingMode: undefined,
}))

const pricingKeys = [
  'timePricing',
  'timezone',
  'fastMultiplier',
  'flexMultiplier',
  'timePricingHint',
  'periodStartMinute',
  'periodEndMinute',
  'periodMultiplier',
  'addPeriod',
] as const

function makeEntry(): PricingFormEntry {
  return {
    models: [],
    billing_mode: 'token',
    input_price: null,
    output_price: null,
    cache_write_price: null,
    cache_read_price: null,
    image_output_price: null,
    per_request_price: null,
    intervals: [],
    time_pricing: {
      timezone: 'UTC',
      periods: [{ start_minute: 60, end_minute: 120, multiplier: 1.5 }],
    },
  } as PricingFormEntry
}

describe('PricingEntryCard pricing locale coverage', () => {
  it('defines all time-pricing labels in both Chinese and English locales', () => {
    const zhForm = (zh as any).admin.channels.form
    const enForm = (en as any).admin.channels.form

    for (const key of pricingKeys) {
      expect(typeof zhForm[key]).toBe('string')
      expect(zhForm[key].length).toBeGreaterThan(0)
      expect(typeof enForm[key]).toBe('string')
      expect(enForm[key].length).toBeGreaterThan(0)
      expect(enForm[key]).not.toMatch(/[\u4e00-\u9fff]/)
    }
  })

  it('renders translated labels for the English pricing editor', () => {
    const i18n = createI18n({
      legacy: false,
      locale: 'en',
      messages: { en, zh },
    })
    const wrapper = mount(PricingEntryCard, {
      props: { entry: makeEntry(), platform: 'openai' },
      global: {
        plugins: [i18n],
        stubs: {
          Icon: true,
          Select: true,
          ModelTagInput: true,
          IntervalRow: true,
        },
      },
    })

    const text = wrapper.text()
    expect(text).toContain('Time-based & service tier multipliers')
    expect(text).toContain('Timezone')
    expect(text).toContain('Fast multiplier')
    expect(text).toContain('Flex multiplier')
    expect(text).toContain('Periods are left-closed, right-open; unmatched periods use a multiplier of 1.')
    expect(text).toContain('Start minute')
    expect(text).toContain('End minute')
    expect(text).toContain('Period multiplier')
    expect(text).toContain('Add period')
    expect(text).not.toContain('分时与服务档位倍率')
    expect(text).not.toContain('时区')
    expect(text).not.toContain('Fast 倍率')
    expect(text).not.toContain('Flex 倍率')
    expect(text).not.toContain('开始分钟')
    expect(text).not.toContain('结束分钟')
    expect(text).not.toContain('时段倍率')
    expect(text).not.toContain('添加时段')
  })
})
