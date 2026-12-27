import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import PlanEditDialog from '../PlanEditDialog.vue'
import type { SubscriptionPlan } from '@/types/payment'

const getSubscriptionCNYPreviewMock = vi.fn()

vi.mock('vue-i18n', () => ({
  useI18n: () => ({
    t: (key: string, params?: Record<string, unknown>) =>
      params ? `${key}:${JSON.stringify(params)}` : key,
  }),
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    showError: vi.fn(),
    showSuccess: vi.fn(),
  }),
}))

vi.mock('@/api/admin/payment', () => ({
  adminPaymentAPI: {
    getSubscriptionCNYPreview: (...args: unknown[]) => getSubscriptionCNYPreviewMock(...args),
    createPlan: vi.fn(),
    updatePlan: vi.fn(),
  },
}))

enableAutoUnmount(afterEach)

const basePlan: SubscriptionPlan = {
  id: 1,
  group_id: 2,
  name: 'Pro',
  description: 'Pro plan',
  price: 10,
  original_price: 12,
  validity_days: 30,
  validity_unit: 'days',
  features: ['Feature A'],
  for_sale: true,
  sort_order: 1,
}

function mountDialog(plan: SubscriptionPlan | null = basePlan) {
  return mount(PlanEditDialog, {
    props: {
      show: true,
      plan,
      groups: [],
    },
    global: {
      stubs: {
        BaseDialog: { template: '<div><slot /><slot name="footer" /></div>' },
        Select: { template: '<div />' },
        Icon: { template: '<i />' },
        GroupBadge: { template: '<span />' },
        RouterLink: {
          props: ['to'],
          template: '<a :href="String(to)"><slot /></a>',
        },
      },
    },
  })
}

describe('PlanEditDialog CNY FX preview', () => {
  beforeEach(() => {
    vi.clearAllMocks()
  })

  it('shows live CNY breakdown, FX version, and link to /admin/finance when enabled and rate available', async () => {
    getSubscriptionCNYPreviewMock.mockResolvedValue({
      data: {
        enabled: true,
        rate_available: true,
        fx_rate_version_id: 7,
        fx_rate_to_usd: '0.14',
        usd_to_cny_rate: 7.142857,
        price_usd: 10,
        cny_base: 71.43,
        fee_rate: 2,
        cny_fee: 1.43,
        cny_total: 72.86,
      },
    })

    const wrapper = mountDialog()
    await flushPromises()

    expect(getSubscriptionCNYPreviewMock).toHaveBeenCalledWith(10)
    const box = wrapper.get('[data-testid="plan-cny-preview"]')
    expect(box.text()).toContain('71.43')
    expect(box.text()).toContain('1.43')
    expect(box.text()).toContain('72.86')
    expect(box.text()).toContain('7.142857')
    expect(box.text()).toContain('0.14')
    expect(box.text()).toContain('payment.admin.cnyVersionLabel:{"id":7}')
    expect(wrapper.get('[data-testid="plan-cny-fx-link"]').attributes('href')).toBe('/admin/finance')
  })

  it('shows warning banner when CNY conversion is enabled but no active FX rate exists', async () => {
    getSubscriptionCNYPreviewMock.mockResolvedValue({
      data: {
        enabled: true,
        rate_available: false,
        price_usd: 10,
        cny_base: 0,
        fee_rate: 0,
        cny_fee: 0,
        cny_total: 0,
      },
    })

    const wrapper = mountDialog()
    await flushPromises()

    expect(wrapper.find('[data-testid="plan-cny-rate-warning"]').exists()).toBe(true)
    expect(wrapper.get('[data-testid="plan-cny-fx-link"]').attributes('href')).toBe('/admin/finance')
  })

  it('shows disabled hint when CNY conversion is disabled', async () => {
    getSubscriptionCNYPreviewMock.mockResolvedValue({
      data: {
        enabled: false,
        rate_available: false,
        price_usd: 10,
        cny_base: 0,
        fee_rate: 0,
        cny_fee: 0,
        cny_total: 0,
      },
    })

    const wrapper = mountDialog()
    await flushPromises()

    expect(wrapper.get('[data-testid="plan-cny-preview"]').text()).toContain('payment.admin.cnyPreviewDisabled')
  })

  it('preserves plan currency when editing a non-USD plan', async () => {
    const { adminPaymentAPI } = await import('@/api/admin/payment')
    vi.mocked(adminPaymentAPI.updatePlan).mockResolvedValue({ data: basePlan } as any)
    getSubscriptionCNYPreviewMock.mockResolvedValue({
      data: { enabled: false, rate_available: false, price_usd: 10, cny_base: 0, fee_rate: 0, cny_fee: 0, cny_total: 0 },
    })

    const wrapper = mountDialog({ ...basePlan, currency: 'EUR' })
    await flushPromises()

    await wrapper.find('form').trigger('submit.prevent')
    await flushPromises()

    expect(adminPaymentAPI.updatePlan).toHaveBeenCalledWith(
      1,
      expect.objectContaining({ currency: 'EUR' }),
    )
  })
})
