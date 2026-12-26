import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import AvailableChannelsTable from '../AvailableChannelsTable.vue'
import type { UserAvailableChannel } from '@/api/channels'

const i18n = createI18n({
  legacy: false,
  locale: 'en',
  messages: {
    en: {
      availableChannels: {
        exclusive: 'Exclusive',
        public: 'Public',
        exclusiveTooltip: 'Exclusive groups',
        publicTooltip: 'Public groups',
        peakRate: 'Peak rate',
        pricing: {},
      },
      groups: {
        peakRate: 'Peak {multiplier}x · {start}–{end}',
        peakRateActive: 'Peak now {multiplier}x · {start}–{end}',
        peakRateTimezone: 'Server local time',
      },
    },
  },
})

const columns = { name: 'Name', description: 'Description', platform: 'Platform', groups: 'Groups', supportedModels: 'Models' }

const group = (id: number, peak: Record<string, unknown> | null) => ({
  id,
  name: `g${id}`,
  platform: 'anthropic',
  subscription_type: 'standard',
  rate_multiplier: 1,
  is_exclusive: false,
  ...(peak ?? {}),
})

const channel = (groups: ReturnType<typeof group>[]): UserAvailableChannel => ({
  name: 'chan',
  description: '',
  platforms: [{ platform: 'anthropic', groups, supported_models: [] }],
})

const mountTable = (rows: UserAvailableChannel[]) =>
  mount(AvailableChannelsTable, {
    props: {
      columns,
      rows,
      loading: false,
      pricingKeyPrefix: 'availableChannels.pricing',
      noPricingLabel: 'no pricing',
      noModelsLabel: 'no models',
      emptyLabel: 'empty',
      userGroupRates: {},
    },
    global: { plugins: [i18n], stubs: { PlatformIcon: true, Icon: true, SupportedModelChip: true } },
  })

const peak = { peak_rate_enabled: true, peak_start: '14:00', peak_end: '18:00', peak_rate_multiplier: 2 }

describe('AvailableChannelsTable peak-rate row (V09-R07 / AC17)', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date(2026, 0, 1, 15, 0))
  })
  afterEach(() => {
    vi.useRealTimers()
  })

  it('shows the shared peak window for a platform section', () => {
    const wrapper = mountTable([channel([group(1, peak)])])
    const text = wrapper.text()
    expect(text).toContain('Peak rate')
    expect(text).toContain('Peak now 2x · 14:00–18:00')
    // title 不进入 text()，用 DOM 查询断言服务器时区提示。
    expect(wrapper.find('[title="Server local time"]').exists()).toBe(true)
  })

  it('omits the row when no group in the section has a peak window', () => {
    const text = mountTable([channel([group(1, { peak_rate_enabled: false })])]).text()
    expect(text).not.toContain('Peak rate')
  })

  it('refuses to summarize conflicting windows in one row', () => {
    const other = { peak_rate_enabled: true, peak_start: '20:00', peak_end: '22:00', peak_rate_multiplier: 3 }
    const text = mountTable([channel([group(1, peak), group(2, other)])]).text()
    expect(text).not.toContain('Peak rate')
  })

  it('ignores groups without a window when the rest agree', () => {
    const text = mountTable([channel([group(1, peak), group(2, null)])]).text()
    expect(text).toContain('Peak now 2x · 14:00–18:00')
  })
})