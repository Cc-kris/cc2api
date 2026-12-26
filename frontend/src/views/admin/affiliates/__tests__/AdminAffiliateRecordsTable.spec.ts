import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import AdminAffiliateRecordsTable from '../AdminAffiliateRecordsTable.vue'

const listRebateRecordsMock = vi.fn()
const listTransferRecordsMock = vi.fn()
const listInviteRecordsMock = vi.fn()

vi.mock('vue-i18n', async (importOriginal) => {
  const actual = await importOriginal<typeof import('vue-i18n')>()
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string) => key,
    }),
  }
})

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    showError: vi.fn(),
    showSuccess: vi.fn(),
  }),
}))

vi.mock('@/api/admin/affiliates', () => {
  const api = {
    listInviteRecords: (...args: unknown[]) => listInviteRecordsMock(...args),
    listRebateRecords: (...args: unknown[]) => listRebateRecordsMock(...args),
    listTransferRecords: (...args: unknown[]) => listTransferRecordsMock(...args),
    getUserOverview: vi.fn(),
    offlineWithdraw: vi.fn(),
  }
  return {
    affiliatesAPI: api,
    default: api,
  }
})

enableAutoUnmount(afterEach)

function mountTable(type: 'invites' | 'rebates' | 'transfers') {
  return mount(AdminAffiliateRecordsTable, {
    props: { type },
    global: {
      stubs: {
        AppLayout: { template: '<div><slot /></div>' },
        TablePageLayout: { template: '<div><slot name="filters" /><slot name="table" /><slot name="pagination" /></div>' },
        DataTable: {
          props: ['columns', 'data'],
          template: `
            <div data-testid="mock-table">
              <div v-for="(row, rIdx) in data" :key="rIdx" :data-testid="'row-' + rIdx">
                <div v-for="col in columns" :key="col.key" :data-testid="'cell-' + rIdx + '-' + col.key">
                  <slot :name="'cell-' + col.key" :row="row" />
                </div>
              </div>
            </div>
          `,
        },
        Pagination: { template: '<div />' },
        BaseDialog: { template: '<div><slot /></div>' },
        Icon: { template: '<i />' },
        OrderStatusBadge: { template: '<span />' },
        Select: {
          props: ['modelValue', 'options'],
          emits: ['update:modelValue', 'change'],
          template: `
            <select
              :value="modelValue"
              v-bind="$attrs"
              @change="$emit('update:modelValue', $event.target.value); $emit('change', $event.target.value)"
            >
              <option v-for="opt in options" :key="opt.value" :value="opt.value">{{ opt.label }}</option>
            </select>
          `,
        },
        AffiliateOfflineWithdrawDialog: {
          props: ['show', 'userId'],
          template: '<div v-if="show" data-testid="withdraw-dialog-stub">{{ userId }}</div>',
        },
      },
    },
  })
}

describe('AdminAffiliateRecordsTable', () => {
  beforeEach(() => {
    vi.clearAllMocks()
  })

  it('renders nullable non-order rebate rows without #null or $0.00', async () => {
    listRebateRecordsMock.mockResolvedValue({
      items: [
        {
          order_id: null,
          out_trade_no: 'admin_recharge:10',
          inviter_id: 5,
          inviter_email: 'inviter@example.com',
          inviter_username: 'inv',
          invitee_id: null,
          invitee_email: 'deleted@example.com',
          invitee_username: '',
          order_amount: null,
          pay_amount: null,
          rebate_amount: 12.5,
          payment_type: '',
          order_status: '',
          created_at: '2026-12-01T00:00:00Z',
        },
      ],
      total: 1,
    })

    const wrapper = mountTable('rebates')
    await flushPromises()

    expect(wrapper.get('[data-testid="cell-0-order"]').text()).toContain('admin.affiliates.records.nonOrderSource')
    expect(wrapper.get('[data-testid="cell-0-invitee"]').text()).not.toContain('#null')
    expect(wrapper.get('[data-testid="cell-0-order_amount"]').text()).toBe('-')
    expect(wrapper.get('[data-testid="cell-0-pay_amount"]').text()).toBe('-')
    expect(wrapper.get('[data-testid="cell-0-rebate_amount"]').text()).toContain('$12.50')
  })

  it('filters transfer records by action type and opens offline withdraw dialog', async () => {
    listTransferRecordsMock.mockResolvedValue({
      items: [
        {
          ledger_id: 1,
          action: 'offline_withdraw',
          user_id: 42,
          user_email: 'u42@example.com',
          username: 'u42',
          amount: 25,
          snapshot_available: true,
          created_at: '2026-12-01T00:00:00Z',
        },
      ],
      total: 1,
    })

    const wrapper = mountTable('transfers')
    await flushPromises()

    expect(wrapper.get('[data-testid="cell-0-action"]').text()).toContain(
      'admin.affiliates.records.actionOfflineWithdraw',
    )

    await wrapper.get('[data-testid="transfer-type-filter"]').setValue('offline_withdraw')
    await flushPromises()

    expect(listTransferRecordsMock).toHaveBeenLastCalledWith(
      expect.objectContaining({ type: 'offline_withdraw' }),
    )

    await wrapper.get('[data-testid="offline-withdraw-btn-42"]').trigger('click')
    expect(wrapper.get('[data-testid="withdraw-dialog-stub"]').text()).toBe('42')
  })
})
