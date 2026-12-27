import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import { reactive } from 'vue'
import SubscriptionProgressMini from '../SubscriptionProgressMini.vue'

const storeState = reactive({
  activeSubscriptions: [] as unknown[],
  hasActiveSubscriptions: true,
  fetchActiveSubscriptions: vi.fn().mockResolvedValue([]),
})

vi.mock('@/stores', () => ({
  useAppStore: () => ({ subscriptionEnabled: true }),
  useSubscriptionStore: () => storeState,
}))

function mountMini() {
  return mount(SubscriptionProgressMini, {
    global: {
      plugins: [createI18n({ legacy: false, locale: 'en', missingWarn: false })],
      stubs: { Icon: true, 'router-link': { template: '<a><slot /></a>' } },
    },
  })
}

describe('SubscriptionProgressMini tri-state limits (AC180)', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    storeState.hasActiveSubscriptions = true
    storeState.activeSubscriptions = []
  })

  it('renders 0 limit as disabled with full red bar instead of unlimited', async () => {
    storeState.activeSubscriptions = [
      {
        id: 1,
        group_id: 9,
        daily_usage_usd: 0,
        weekly_usage_usd: 0,
        monthly_usage_usd: 0,
        group: {
          id: 9,
          name: 'Zero Quota',
          daily_limit_usd: 0,
          weekly_limit_usd: null,
          monthly_limit_usd: 100,
        },
      },
    ]

    const wrapper = mountMini()
    await flushPromises()
    await wrapper.get('button').trigger('click')
    await flushPromises()

    expect(wrapper.text()).not.toContain('subscriptionProgress.unlimited')
    expect(wrapper.text()).toContain('common.disabled')
    expect(wrapper.text()).toContain('$0.00/$100.00')
    expect(wrapper.find('.bg-red-500').exists()).toBe(true)
  })

  it('renders unlimited badge only when all limits are null', async () => {
    storeState.activeSubscriptions = [
      {
        id: 2,
        group_id: 10,
        daily_usage_usd: 1,
        weekly_usage_usd: 2,
        monthly_usage_usd: 3,
        group: {
          id: 10,
          name: 'Unlimited Plan',
          daily_limit_usd: null,
          weekly_limit_usd: null,
          monthly_limit_usd: null,
        },
      },
    ]

    const wrapper = mountMini()
    await flushPromises()
    await wrapper.get('button').trigger('click')
    await flushPromises()

    expect(wrapper.text()).toContain('subscriptionProgress.unlimited')
  })
})
