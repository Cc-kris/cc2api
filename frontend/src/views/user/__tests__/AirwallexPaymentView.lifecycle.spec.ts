import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, shallowMount } from '@vue/test-utils'

const routeState = vi.hoisted(() => ({
  query: {} as Record<string, unknown>,
}))
const routerPush = vi.hoisted(() => vi.fn())
const airwallexInit = vi.hoisted(() => vi.fn())
const redirectToCheckout = vi.hoisted(() => vi.fn())

vi.mock('vue-router', async () => {
  const actual = await vi.importActual<typeof import('vue-router')>('vue-router')
  return {
    ...actual,
    useRoute: () => routeState,
    useRouter: () => ({ push: routerPush }),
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

vi.mock('@airwallex/components-sdk', () => ({
  init: airwallexInit,
}))

import AirwallexPaymentView from '../AirwallexPaymentView.vue'
import { PAYMENT_RECOVERY_STORAGE_KEY } from '@/components/payment/paymentFlow'

function createDeferred<T>() {
  let resolve!: (value: T) => void
  let reject!: (reason?: unknown) => void
  const promise = new Promise<T>((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

describe('AirwallexPaymentView lifecycle disposed guard (V10-T46 / R45)', () => {
  beforeEach(() => {
    routeState.query = {
      order_id: '101',
      out_trade_no: 'sub2_awx_101',
      resume_token: 'resume-awx',
    }
    routerPush.mockReset()
    airwallexInit.mockReset()
    redirectToCheckout.mockReset()
    window.localStorage.setItem(
      PAYMENT_RECOVERY_STORAGE_KEY,
      JSON.stringify({
        orderId: 101,
        amount: 88,
        qrCode: '',
        expiresAt: '2099-01-01T00:10:00.000Z',
        paymentType: 'airwallex',
        payUrl: '/payment/airwallex?order_id=101',
        outTradeNo: 'sub2_awx_101',
        clientSecret: 'awx_client_secret',
        intentId: 'int_awx_101',
        currency: 'CNY',
        countryCode: 'CN',
        paymentEnv: 'demo',
        payAmount: 88,
        orderType: 'balance',
        paymentMode: '',
        resumeToken: 'resume-awx',
        createdAt: Date.UTC(2099, 0, 1, 0, 0, 0),
      }),
    )
  })

  it('does not call redirectToCheckout when unmounted before init resolves', async () => {
    const deferred = createDeferred<any>()
    airwallexInit.mockReturnValue(deferred.promise)

    const wrapper = shallowMount(AirwallexPaymentView, {
      global: {
        stubs: {
          AppLayout: { template: '<div><slot /></div>' },
          Icon: true,
        },
      },
    })
    await flushPromises()
    expect(airwallexInit).toHaveBeenCalledTimes(1)

    wrapper.unmount()
    deferred.resolve({ payments: { redirectToCheckout } })
    await flushPromises()

    expect(redirectToCheckout).not.toHaveBeenCalled()
  })

  it('does not write error state when init rejects after unmount', async () => {
    const deferred = createDeferred<any>()
    airwallexInit.mockReturnValue(deferred.promise)

    const wrapper = shallowMount(AirwallexPaymentView, {
      global: {
        stubs: {
          AppLayout: { template: '<div><slot /></div>' },
          Icon: true,
        },
      },
    })
    await flushPromises()

    wrapper.unmount()
    deferred.reject(new Error('late SDK error'))
    await flushPromises()

    expect(redirectToCheckout).not.toHaveBeenCalled()
  })
})
