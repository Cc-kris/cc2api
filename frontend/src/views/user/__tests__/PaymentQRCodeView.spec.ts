import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, shallowMount } from '@vue/test-utils'

const routeState = vi.hoisted(() => ({
  query: {} as Record<string, unknown>,
}))
const routerPush = vi.hoisted(() => vi.fn())
const pollOrderStatus = vi.hoisted(() => vi.fn())
const cancelOrder = vi.hoisted(() => vi.fn())
const showError = vi.hoisted(() => vi.fn())
const toCanvas = vi.hoisted(() => vi.fn())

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

vi.mock('@/stores/payment', () => ({
  usePaymentStore: () => ({
    pollOrderStatus,
  }),
}))

vi.mock('@/stores', () => ({
  useAppStore: () => ({
    showError,
  }),
}))

vi.mock('@/api/payment', () => ({
  paymentAPI: {
    cancelOrder,
  },
}))

vi.mock('qrcode', () => ({
  default: {
    toCanvas,
  },
}))

import PaymentQRCodeView from '../PaymentQRCodeView.vue'

function createDeferred<T>() {
  let resolve!: (value: T) => void
  const promise = new Promise<T>((res) => {
    resolve = res
  })
  return { promise, resolve }
}

describe('PaymentQRCodeView (V10-T45 / V10-T58-FE)', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-12-26T10:00:00.000Z'))
    routeState.query = {
      order_id: '55',
      qr: 'https://pay.example.com/qr/55',
      payment_type: 'alipay',
      currency: 'CNY',
      amount: '50',
      expires_at: '2026-12-26T10:01:00.000Z',
    }
    routerPush.mockReset()
    pollOrderStatus.mockReset()
    cancelOrder.mockReset()
    showError.mockReset()
    toCanvas.mockReset().mockResolvedValue(undefined)
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  it('recalculates countdown from absolute expires_at on visibilitychange', async () => {
    const originalDescriptor = Object.getOwnPropertyDescriptor(document, 'visibilityState')
    Object.defineProperty(document, 'visibilityState', { configurable: true, value: 'hidden' })

    const wrapper = shallowMount(PaymentQRCodeView, {
      global: {
        stubs: {
          AppLayout: { template: '<div><slot /></div>' },
        },
      },
    })
    await flushPromises()
    expect(wrapper.text()).toContain('01:00')

    // Simulate 30s elapsed while tab was hidden
    vi.setSystemTime(new Date('2026-12-26T10:00:30.000Z'))
    Object.defineProperty(document, 'visibilityState', { configurable: true, value: 'visible' })
    document.dispatchEvent(new Event('visibilitychange'))
    await flushPromises()

    expect(wrapper.text()).toContain('00:30')

    if (originalDescriptor) {
      Object.defineProperty(document, 'visibilityState', originalDescriptor)
    }
  })

  it('prevents overlapping polls via inFlight guard and releases in finally', async () => {
    const first = createDeferred<any>()
    const second = createDeferred<any>()
    pollOrderStatus
      .mockReturnValueOnce(first.promise)
      .mockReturnValueOnce(second.promise)

    shallowMount(PaymentQRCodeView, {
      global: {
        stubs: {
          AppLayout: { template: '<div><slot /></div>' },
        },
      },
    })

    await vi.advanceTimersByTimeAsync(3000)
    expect(pollOrderStatus).toHaveBeenCalledTimes(1)

    // Next interval fires while first poll is still in flight — must NOT re-enter
    await vi.advanceTimersByTimeAsync(3000)
    expect(pollOrderStatus).toHaveBeenCalledTimes(1)

    first.resolve({ id: 55, status: 'PENDING', pay_amount: 50, currency: 'CNY' })
    await flushPromises()

    await vi.advanceTimersByTimeAsync(3000)
    expect(pollOrderStatus).toHaveBeenCalledTimes(2)

    second.resolve({ id: 55, status: 'COMPLETED', pay_amount: 50, currency: 'CNY' })
    await flushPromises()
    expect(routerPush).toHaveBeenCalledWith({
      path: '/payment/result',
      query: { order_id: '55', status: 'success' },
    })
  })
})
