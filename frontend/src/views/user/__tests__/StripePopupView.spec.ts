import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, shallowMount } from '@vue/test-utils'

const routeState = vi.hoisted(() => ({
  query: {} as Record<string, unknown>,
}))
const loadStripe = vi.hoisted(() => vi.fn())
const confirmWechatPayPayment = vi.hoisted(() => vi.fn())

vi.mock('vue-router', async () => {
  const actual = await vi.importActual<typeof import('vue-router')>('vue-router')
  return {
    ...actual,
    useRoute: () => routeState,
  }
})

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string) => key,
      locale: { value: 'zh-CN' },
    }),
  }
})

vi.mock('@stripe/stripe-js', () => ({
  loadStripe,
}))

vi.mock('@/utils/device', () => ({
  isMobileDevice: () => false,
}))

import StripePopupView from '../StripePopupView.vue'
import { formatPaymentAmount } from '@/components/payment/currency'

describe('StripePopupView (V10-T58-FE / T60-FE)', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    routeState.query = {
      order_id: '77',
      method: 'wechat_pay',
      amount: '100',
      currency: 'HKD',
    }
    loadStripe.mockReset()
    confirmWechatPayPayment.mockReset()
    window.localStorage.clear()
    window.localStorage.setItem('auth_token', 'jwt-auth-token-77')
  })

  afterEach(() => {
    vi.useRealTimers()
    vi.restoreAllMocks()
  })

  it('uses auth_token for polling Bearer header and cleans up listeners/timers on unmount', async () => {
    const fetchSpy = vi.spyOn(globalThis, 'fetch').mockResolvedValue({
      ok: true,
      json: async () => ({ data: { status: 'PENDING' } }),
    } as Response)
    const removeListenerSpy = vi.spyOn(window, 'removeEventListener')

    loadStripe.mockResolvedValue({
      confirmWechatPayPayment: confirmWechatPayPayment.mockResolvedValue({
        paymentIntent: { status: 'requires_action' },
      }),
    })

    const wrapper = shallowMount(StripePopupView)
    expect(wrapper.text()).toContain(formatPaymentAmount(100, 'HKD', 'zh-CN'))

    window.dispatchEvent(
      new MessageEvent('message', {
        origin: window.location.origin,
        data: {
          type: 'STRIPE_POPUP_INIT',
          clientSecret: 'pi_secret_77',
          publishableKey: 'pk_test_77',
        },
      }),
    )

    await flushPromises()
    await vi.advanceTimersByTimeAsync(0)
    await flushPromises()

    expect(removeListenerSpy).toHaveBeenCalledWith('message', expect.any(Function))
    expect(loadStripe).toHaveBeenCalledWith('pk_test_77')
    expect(wrapper.text()).toContain('payment.stripePopup.loadingQr')
    expect(confirmWechatPayPayment).toHaveBeenCalledTimes(1)

    await vi.advanceTimersByTimeAsync(3000)
    await flushPromises()

    expect(fetchSpy).toHaveBeenCalledWith(
      '/api/v1/payment/orders/77',
      expect.objectContaining({
        headers: { Authorization: 'Bearer jwt-auth-token-77' },
      }),
    )

    const callsBeforeUnmount = fetchSpy.mock.calls.length
    wrapper.unmount()

    await vi.advanceTimersByTimeAsync(20000)
    await flushPromises()
    expect(fetchSpy.mock.calls.length).toBe(callsBeforeUnmount)
  })

  it('clears message listener and timeout timer when unmounted before INIT', async () => {
    const removeListenerSpy = vi.spyOn(window, 'removeEventListener')
    const wrapper = shallowMount(StripePopupView)

    wrapper.unmount()
    expect(removeListenerSpy).toHaveBeenCalledWith('message', expect.any(Function))

    await vi.advanceTimersByTimeAsync(20000)
    expect(loadStripe).not.toHaveBeenCalled()
  })
})
