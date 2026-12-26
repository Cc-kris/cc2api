import { beforeEach, describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string, params?: Record<string, unknown> | string) => {
        if (typeof params === 'string') return params
        if (!params) return key
        return `${key}:${JSON.stringify(params)}`
      },
      locale: { value: 'zh-CN' },
    }),
  }
})

import OrderTable from '../OrderTable.vue'
import { formatPaymentAmount } from '@/components/payment/currency'
import type { PaymentOrder } from '@/types/payment'

const baseOrder: PaymentOrder = {
  id: 1,
  user_id: 10,
  amount: 165,
  pay_amount: 150,
  bonus_amount: 15,
  currency: 'CNY',
  fee_rate: 0,
  payment_type: 'alipay',
  out_trade_no: 'ORD-1',
  status: 'COMPLETED',
  order_type: 'balance',
  created_at: '2026-12-26T00:00:00Z',
  expires_at: '2026-12-26T00:30:00Z',
  refund_amount: 0,
}

describe('OrderTable (V10-T18 / T45 / T60-FE)', () => {
  beforeEach(() => {
    Object.defineProperty(window, 'matchMedia', {
      writable: true,
      configurable: true,
      value: vi.fn().mockImplementation((query: string) => ({
        matches: true,
        media: query,
        onchange: null,
        addListener: vi.fn(),
        removeListener: vi.fn(),
        addEventListener: vi.fn(),
        removeEventListener: vi.fn(),
        dispatchEvent: vi.fn(),
      })),
    })
  })

  it('renders currency-aware pay amount, credited amount, bonus_amount, and fx_rate_to_usd', () => {
    const wrapper = mount(OrderTable, {
      props: {
        loading: false,
        orders: [
          baseOrder,
          {
            ...baseOrder,
            id: 2,
            order_type: 'subscription',
            amount: 10,
            pay_amount: 71.43,
            bonus_amount: 0,
            fx_rate_to_usd: '0.14',
            currency: 'CNY',
          },
          {
            ...baseOrder,
            id: 3,
            amount: 50,
            pay_amount: 50,
            bonus_amount: 0,
            currency: 'HKD',
          },
        ],
      },
      global: {
        stubs: {
          OrderStatusBadge: true,
        },
      },
    })

    const text = wrapper.text()
    expect(text).toContain(formatPaymentAmount(150, 'CNY', 'zh-CN'))
    expect(text).toContain('$165.00')
    expect(text).toContain('$15.00')
    expect(text).toContain(formatPaymentAmount(71.43, 'CNY', 'zh-CN'))
    expect(text).toContain('0.14')
    expect(text).toContain(formatPaymentAmount(50, 'HKD', 'zh-CN'))
  })

  it('emits update:page = 1 when filterKey changes', async () => {
    const wrapper = mount(OrderTable, {
      props: {
        loading: false,
        orders: [baseOrder],
        filterKey: '',
      },
      global: {
        stubs: {
          OrderStatusBadge: true,
        },
      },
    })

    await wrapper.setProps({ filterKey: 'COMPLETED' })
    expect(wrapper.emitted('update:page')).toEqual([[1]])
  })
})
