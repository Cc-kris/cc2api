import { afterEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, mount } from '@vue/test-utils'
import AdminOrderTable from '../AdminOrderTable.vue'
import AdminOrderDetail from '../AdminOrderDetail.vue'
import AdminRefundDialog from '../AdminRefundDialog.vue'
import type { PaymentOrder } from '@/types/payment'

vi.mock('vue-i18n', () => ({
  useI18n: () => ({
    t: (key: string, params?: Record<string, unknown>) =>
      params ? `${key}:${JSON.stringify(params)}` : key,
    locale: { value: 'en-US' },
  }),
}))

enableAutoUnmount(afterEach)

const usdOrder: PaymentOrder = {
  id: 101,
  user_id: 10,
  user_email: 'buyer@example.com',
  amount: 165,
  pay_amount: 150,
  bonus_amount: 15,
  fx_rate_version_id: 7,
  fx_rate_to_usd: '0.14',
  currency: 'USD',
  fee_rate: 0,
  payment_type: 'stripe',
  out_trade_no: 'ORD-101',
  status: 'COMPLETED',
  order_type: 'balance',
  created_at: '2026-12-01T00:00:00Z',
  expires_at: '2026-12-01T01:00:00Z',
  refund_amount: 0,
}

describe('Admin payment order per-currency display', () => {
  it('displays currency, bonus_amount, fx_rate_to_usd and fx_rate_version_id in AdminOrderTable', () => {
    const wrapper = mount(AdminOrderTable, {
      props: { orders: [usdOrder], loading: false, showUser: true, hideFilters: true },
      global: {
        stubs: {
          DataTable: {
            props: ['columns', 'data'],
            template: `<div><div v-for="(row, i) in data" :key="i"><slot v-for="col in columns" :name="'cell-' + col.key" :row="row" :value="row[col.key]" /></div></div>`,
          },
          Pagination: { template: '<div />' },
          Select: { template: '<div />' },
          Icon: { template: '<i />' },
        },
      },
    })

    const text = wrapper.text()
    expect(text).toContain('USD')
    expect(text).toContain('150.00')
    expect(text).toContain('15.00')
    expect(text).toContain('0.14')
    expect(text).toContain('v7')
  })

  it('displays currency, bonus_amount, fx_rate_to_usd and fx_rate_version_id in AdminOrderDetail and AdminRefundDialog', async () => {
    const detail = mount(AdminOrderDetail, {
      props: { show: true, order: usdOrder },
      global: {
        stubs: { BaseDialog: { template: '<div><slot /></div>' } },
      },
    })
    expect(detail.text()).toContain('USD')
    expect(detail.text()).toContain('15.00')
    expect(detail.text()).toContain('0.14')
    expect(detail.text()).toContain('payment.admin.cnyVersionLabel:{"id":7}')

    const refund = mount(AdminRefundDialog, {
      props: { show: false, order: usdOrder },
      global: {
        stubs: { BaseDialog: { template: '<div><slot /><slot name="footer" /></div>' } },
      },
    })
    await refund.setProps({ show: true })
    expect(refund.text()).toContain('USD')
    expect(refund.text()).toContain('15.00')
    expect(refund.text()).toContain('0.14')
    expect(refund.text()).toContain('v7')
  })
})
