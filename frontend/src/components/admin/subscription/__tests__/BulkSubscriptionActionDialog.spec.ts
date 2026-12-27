import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import BulkSubscriptionActionDialog from '../BulkSubscriptionActionDialog.vue'

const { bulkAction } = vi.hoisted(() => ({
  bulkAction: vi.fn()
}))

vi.mock('@/api/admin/subscriptions', () => ({
  bulkAction
}))

vi.mock('vue-i18n', () => ({
  useI18n: () => ({
    t: (key: string, params?: Record<string, unknown>) =>
      params ? `${key}:${JSON.stringify(params)}` : key
  })
}))

const BaseDialogStub = {
  props: ['show', 'title'],
  emits: ['close'],
  template: '<div v-if="show" data-test="base-dialog"><h2>{{ title }}</h2><slot /><slot name="footer" /></div>'
}

describe('BulkSubscriptionActionDialog', () => {
  beforeEach(() => {
    bulkAction.mockReset()
    localStorage.clear()
    sessionStorage.clear()
    localStorage.setItem('auth_user', JSON.stringify({ id: 1 }))
  })

  it('submits signed extend days with sorted ids and displays per-item result summary', async () => {
    bulkAction.mockResolvedValue({
      success_count: 1,
      failed_count: 1,
      results: [
        { subscription_id: 10, success: true },
        { subscription_id: 20, success: false, error: 'already revoked' }
      ]
    })

    const wrapper = mount(BulkSubscriptionActionDialog, {
      props: {
        show: true,
        action: 'extend',
        subscriptionIds: [20, 10, 20]
      },
      global: { stubs: { BaseDialog: BaseDialogStub } }
    })

    await wrapper.get('[data-test="bulk-subscription-days-input"]').setValue('-5')
    await wrapper.get('[data-test="bulk-subscription-submit"]').trigger('click')
    await flushPromises()

    expect(bulkAction).toHaveBeenCalledTimes(1)
    expect(bulkAction.mock.calls[0][0]).toEqual({
      subscription_ids: [10, 20],
      action: 'extend',
      days: -5
    })
    expect(typeof bulkAction.mock.calls[0][1]).toBe('string')
    expect(bulkAction.mock.calls[0][1].length).toBeGreaterThan(0)

    expect(wrapper.get('[data-test="bulk-subscription-result"]').text()).toContain('"success":1')
    expect(wrapper.get('[data-test="bulk-subscription-failed-list"]').text()).toContain('#20: already revoked')
    expect(wrapper.emitted('completed')?.[0]?.[0]).toMatchObject({ success_count: 1, failed_count: 1 })
  })

  it('reuses the same Idempotency-Key when retrying after a transient failure', async () => {
    bulkAction
      .mockRejectedValueOnce(new Error('network timeout'))
      .mockResolvedValueOnce({
        success_count: 2,
        failed_count: 0,
        results: [
          { subscription_id: 1, success: true },
          { subscription_id: 2, success: true }
        ]
      })

    const wrapper = mount(BulkSubscriptionActionDialog, {
      props: {
        show: true,
        action: 'revoke',
        subscriptionIds: [2, 1]
      },
      global: { stubs: { BaseDialog: BaseDialogStub } }
    })

    await wrapper.get('[data-test="bulk-subscription-submit"]').trigger('click')
    await flushPromises()

    expect(wrapper.get('[data-test="bulk-subscription-error"]').text()).toContain('network timeout')
    const firstKey = bulkAction.mock.calls[0][1]

    await wrapper.get('[data-test="bulk-subscription-submit"]').trigger('click')
    await flushPromises()

    const secondKey = bulkAction.mock.calls[1][1]
    expect(secondKey).toBe(firstKey)
  })

  it('blocks selection exceeding 500 subscriptions on the client', async () => {
    const ids = Array.from({ length: 501 }, (_, idx) => idx + 1)
    const wrapper = mount(BulkSubscriptionActionDialog, {
      props: {
        show: true,
        action: 'extend',
        subscriptionIds: ids
      },
      global: { stubs: { BaseDialog: BaseDialogStub } }
    })

    expect(wrapper.find('[data-test="bulk-subscription-limit-error"]').exists()).toBe(true)
    expect(wrapper.get('[data-test="bulk-subscription-submit"]').attributes('disabled')).toBeDefined()
    await wrapper.get('[data-test="bulk-subscription-submit"]').trigger('click')
    expect(bulkAction).not.toHaveBeenCalled()
  })

  it('requires at least one quota window when resetting quota', async () => {
    const wrapper = mount(BulkSubscriptionActionDialog, {
      props: {
        show: true,
        action: 'reset_quota',
        subscriptionIds: [5]
      },
      global: { stubs: { BaseDialog: BaseDialogStub } }
    })

    await wrapper.get('[data-test="bulk-reset-daily"]').setValue(false)
    await wrapper.get('[data-test="bulk-reset-weekly"]').setValue(false)
    await wrapper.get('[data-test="bulk-reset-monthly"]').setValue(false)

    expect(wrapper.get('[data-test="bulk-subscription-submit"]').attributes('disabled')).toBeDefined()
    await wrapper.get('[data-test="bulk-reset-daily"]').setValue(true)
    expect(wrapper.get('[data-test="bulk-subscription-submit"]').attributes('disabled')).toBeUndefined()

    bulkAction.mockResolvedValue({
      success_count: 1,
      failed_count: 0,
      results: [{ subscription_id: 5, success: true }]
    })
    await wrapper.get('[data-test="bulk-subscription-submit"]').trigger('click')
    await flushPromises()

    expect(bulkAction.mock.calls[0][0]).toEqual({
      subscription_ids: [5],
      action: 'reset_quota',
      daily: true,
      weekly: false,
      monthly: false
    })
  })

  it('retains Idempotency-Key on retryable 409 IDEMPOTENCY_IN_PROGRESS and clears on 400', async () => {
    bulkAction
      .mockRejectedValueOnce({ status: 409, reason: 'IDEMPOTENCY_IN_PROGRESS', message: 'in progress' })
      .mockRejectedValueOnce({ status: 400, reason: 'INVALID_ADJUSTMENT_DAYS', message: 'bad days' })
      .mockResolvedValueOnce({
        success_count: 1,
        failed_count: 0,
        results: [{ subscription_id: 7, success: true }]
      })

    const wrapper = mount(BulkSubscriptionActionDialog, {
      props: {
        show: true,
        action: 'revoke',
        subscriptionIds: [7]
      },
      global: { stubs: { BaseDialog: BaseDialogStub } }
    })

    await wrapper.get('[data-test="bulk-subscription-submit"]').trigger('click')
    await flushPromises()
    const key1 = bulkAction.mock.calls[0][1]
    expect(wrapper.get('[data-test="bulk-subscription-error"]').text()).toContain('in progress')

    // Retry after 409 IDEMPOTENCY_IN_PROGRESS must reuse key1
    await wrapper.get('[data-test="bulk-subscription-submit"]').trigger('click')
    await flushPromises()
    const key2 = bulkAction.mock.calls[1][1]
    expect(key2).toBe(key1)
    expect(wrapper.get('[data-test="bulk-subscription-error"]').text()).toContain('bad days')

    // Retry after non-retryable 400 must allocate a fresh key
    await wrapper.get('[data-test="bulk-subscription-submit"]').trigger('click')
    await flushPromises()
    const key3 = bulkAction.mock.calls[2][1]
    expect(key3).not.toBe(key2)
  })
})
