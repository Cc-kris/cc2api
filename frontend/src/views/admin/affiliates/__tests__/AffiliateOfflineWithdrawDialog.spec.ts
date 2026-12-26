import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import AffiliateOfflineWithdrawDialog from '../AffiliateOfflineWithdrawDialog.vue'

const offlineWithdrawMock = vi.fn()
const showSuccessMock = vi.fn()
const showErrorMock = vi.fn()

vi.mock('vue-i18n', () => ({
  useI18n: () => ({
    t: (key: string) => key,
  }),
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    showSuccess: showSuccessMock,
    showError: showErrorMock,
  }),
}))

vi.mock('@/api/admin/affiliates', () => ({
  affiliatesAPI: {
    offlineWithdraw: (...args: unknown[]) => offlineWithdrawMock(...args),
  },
}))

enableAutoUnmount(afterEach)

function mountDialog() {
  return mount(AffiliateOfflineWithdrawDialog, {
    props: {
      show: true,
      userId: 42,
      userEmail: 'aff@example.com',
      username: 'affuser',
      availableQuota: 100,
    },
    global: {
      stubs: {
        BaseDialog: { template: '<div><slot /><slot name="footer" /></div>' },
      },
    },
  })
}

describe('AffiliateOfflineWithdrawDialog', () => {
  beforeEach(() => {
    vi.clearAllMocks()
  })

  it('reuses the same Idempotency-Key and locks amount on network/5xx error retry', async () => {
    offlineWithdrawMock
      .mockRejectedValueOnce(new Error('network timeout'))
      .mockResolvedValueOnce({
        ledger_id: 99,
        user_id: 42,
        amount: 30,
        available_quota_after: 70,
        frozen_quota_after: 0,
        history_quota_after: 100,
        replayed: false,
      })

    const wrapper = mountDialog()
    const initialKey = wrapper.get('[data-testid="offline-withdraw-idempotency-key"]').text()
    expect(initialKey.length).toBeGreaterThan(8)

    await wrapper.get('[data-testid="offline-withdraw-amount"]').setValue('30')
    await wrapper.get('form').trigger('submit.prevent')
    await flushPromises()

    expect(offlineWithdrawMock).toHaveBeenNthCalledWith(1, 42, 30, initialKey)
    expect(wrapper.find('[data-testid="offline-withdraw-retry-locked"]').exists()).toBe(true)
    expect(wrapper.get('[data-testid="offline-withdraw-amount"]').attributes('disabled')).toBeDefined()

    // Retry with same key
    await wrapper.get('form').trigger('submit.prevent')
    await flushPromises()

    expect(offlineWithdrawMock).toHaveBeenNthCalledWith(2, 42, 30, initialKey)
    expect(showSuccessMock).toHaveBeenCalledWith('admin.affiliates.offlineWithdraw.success')
    expect(wrapper.emitted('success')).toHaveLength(1)
  })

  it('shows replayed feedback when backend returns X-Idempotency-Replayed: true', async () => {
    offlineWithdrawMock.mockResolvedValue({
      ledger_id: 99,
      user_id: 42,
      amount: 30,
      available_quota_after: 70,
      frozen_quota_after: 0,
      history_quota_after: 100,
      replayed: true,
    })

    const wrapper = mountDialog()
    await wrapper.get('[data-testid="offline-withdraw-amount"]').setValue('30')
    await wrapper.get('form').trigger('submit.prevent')
    await flushPromises()

    expect(showSuccessMock).toHaveBeenCalledWith('admin.affiliates.offlineWithdraw.replayedSuccess')
    expect(wrapper.emitted('success')?.[0]?.[0]).toMatchObject({ replayed: true })
  })

  it('handles 409 IDEMPOTENCY_KEY_CONFLICT and allows resetting the key', async () => {
    offlineWithdrawMock.mockRejectedValue({
      response: { status: 409, data: { reason: 'IDEMPOTENCY_KEY_CONFLICT' } },
    })

    const wrapper = mountDialog()
    const firstKey = wrapper.get('[data-testid="offline-withdraw-idempotency-key"]').text()
    await wrapper.get('[data-testid="offline-withdraw-amount"]').setValue('20')
    await wrapper.get('form').trigger('submit.prevent')
    await flushPromises()

    expect(wrapper.get('[data-testid="offline-withdraw-error"]').text()).toContain(
      'admin.affiliates.offlineWithdraw.keyConflict',
    )
    await wrapper.get('[data-testid="offline-withdraw-reset-key"]').trigger('click')
    const secondKey = wrapper.get('[data-testid="offline-withdraw-idempotency-key"]').text()
    expect(secondKey).not.toBe(firstKey)
  })

  it('handles AFFILIATE_QUOTA_INSUFFICIENT error clearly', async () => {
    offlineWithdrawMock.mockRejectedValue({
      response: { status: 400, data: { reason: 'AFFILIATE_QUOTA_INSUFFICIENT' } },
    })

    const wrapper = mountDialog()
    await wrapper.get('[data-testid="offline-withdraw-amount"]').setValue('999')
    await wrapper.get('form').trigger('submit.prevent')
    await flushPromises()

    expect(wrapper.get('[data-testid="offline-withdraw-error"]').text()).toContain(
      'admin.affiliates.offlineWithdraw.quotaInsufficient',
    )
  })
})
