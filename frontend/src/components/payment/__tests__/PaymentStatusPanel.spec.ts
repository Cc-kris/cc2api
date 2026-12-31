import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'

const pollOrderStatus = vi.hoisted(() => vi.fn())
const cancelOrder = vi.hoisted(() => vi.fn())
const verifyOrder = vi.hoisted(() => vi.fn())
const showError = vi.hoisted(() => vi.fn())
const toCanvas = vi.hoisted(() => vi.fn())

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string) => key,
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
    verifyOrder,
  },
}))

vi.mock('qrcode', () => ({
  default: {
    toCanvas,
  },
}))

import PaymentStatusPanel from '../PaymentStatusPanel.vue'
import { formatPaymentAmount } from '@/components/payment/currency'

const orderFactory = (status: string) => ({
  id: 42,
  user_id: 9,
  amount: 88,
  pay_amount: 88,
  fee_rate: 0,
  payment_type: 'alipay',
  out_trade_no: 'sub2_20260420abcd1234',
  status,
  order_type: 'balance',
  created_at: '2026-04-20T12:00:00Z',
  expires_at: '2099-01-01T12:30:00Z',
  refund_amount: 0,
})

describe('PaymentStatusPanel', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    pollOrderStatus.mockReset()
    cancelOrder.mockReset()
    verifyOrder.mockReset()
    showError.mockReset()
    toCanvas.mockReset().mockResolvedValue(undefined)
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  function mountConfirming() {
    return mount(PaymentStatusPanel, {
      props: {
        orderId: 42,
        confirming: true,
        qrCode: '',
        expiresAt: '2099-01-01T12:30:00Z',
        paymentType: 'alipay',
        orderType: 'balance',
      },
      global: { stubs: { Icon: true } },
    })
  }

  it('verifies a confirming order without prompting another payment', async () => {
    pollOrderStatus.mockResolvedValue(orderFactory('PENDING'))
    verifyOrder.mockResolvedValue({ data: orderFactory('COMPLETED') })
    const wrapper = mountConfirming()
    expect(wrapper.text()).toContain('payment.result.processingHint')
    expect(wrapper.text()).not.toContain('payment.qr.openPayWindow')
    expect(wrapper.text()).not.toContain('payment.qr.payInNewWindowHint')
    await vi.advanceTimersByTimeAsync(3000)
    expect(verifyOrder).toHaveBeenCalledWith('sub2_20260420abcd1234')
    expect(wrapper.emitted('success')).toHaveLength(1)
    expect(wrapper.emitted('settled')).toEqual([['success']])
    wrapper.unmount()
  })

  it('refreshes already_paid on cancel instead of reporting cancellation', async () => {
    cancelOrder.mockResolvedValue({ data: { message: 'already_paid' } })
    pollOrderStatus.mockResolvedValue(orderFactory('COMPLETED'))
    const wrapper = mountConfirming()
    await wrapper.get('button').trigger('click')
    await flushPromises()
    expect(cancelOrder).toHaveBeenCalledWith(42)
    expect(pollOrderStatus).toHaveBeenCalledWith(42)
    expect(wrapper.text()).toContain('payment.result.success')
    expect(wrapper.emitted('settled')).toEqual([['success']])
    wrapper.unmount()
  })

  it('keeps polling if already_paid cannot be refreshed immediately', async () => {
    cancelOrder.mockResolvedValue({ data: { message: 'already_paid' } })
    pollOrderStatus.mockResolvedValueOnce(null).mockResolvedValue(orderFactory('COMPLETED'))
    const wrapper = mountConfirming()
    await wrapper.get('button').trigger('click')
    await flushPromises()
    expect(wrapper.emitted('settled')).toBeUndefined()
    await vi.advanceTimersByTimeAsync(3000)
    expect(wrapper.emitted('settled')).toEqual([['success']])
    wrapper.unmount()
  })

  it('does not let a late cancellation response overwrite a successful poll', async () => {
    let finishCancel!: (value: unknown) => void
    cancelOrder.mockReturnValueOnce(new Promise(resolve => { finishCancel = resolve }))
    pollOrderStatus.mockResolvedValue(orderFactory('PAID'))
    const wrapper = mountConfirming()
    await wrapper.get('button').trigger('click')
    await vi.advanceTimersByTimeAsync(3000)
    finishCancel({ data: { message: 'cancelled' } })
    await flushPromises()
    expect(wrapper.emitted('settled')).toEqual([['success']])
    wrapper.unmount()
  })

  it('only reports cancellation after the server confirms it', async () => {
    cancelOrder.mockResolvedValue({ data: { message: 'cancelled' } })
    const wrapper = mountConfirming()
    await wrapper.get('button').trigger('click')
    await flushPromises()
    expect(wrapper.emitted('settled')).toEqual([['cancelled']])
    expect(wrapper.emitted('success')).toBeUndefined()
    wrapper.unmount()
  })

  it('treats RECHARGING as a successful terminal state', async () => {
    pollOrderStatus.mockResolvedValue(orderFactory('RECHARGING'))

    const wrapper = mount(PaymentStatusPanel, {
      props: {
        orderId: 42,
        qrCode: 'https://pay.example.com/qr/42',
        expiresAt: '2099-01-01T12:30:00Z',
        paymentType: 'alipay',
        orderType: 'balance',
      },
      global: {
        stubs: {
          Icon: true,
        },
      },
    })

    await flushPromises()
    await vi.advanceTimersByTimeAsync(3000)
    await flushPromises()

    expect(pollOrderStatus).toHaveBeenCalledWith(42)
    expect(wrapper.text()).toContain('payment.result.success')
    expect(wrapper.emitted('success')).toHaveLength(1)
  })

  it('shows reopen button in QR mode when payUrl is also available', async () => {
    const openSpy = vi.spyOn(window, 'open').mockReturnValue({ closed: false } as Window)

    const wrapper = mount(PaymentStatusPanel, {
      props: {
        orderId: 42,
        qrCode: 'https://pay.example.com/qr/42',
        payUrl: 'https://pay.example.com/session/42',
        expiresAt: '2099-01-01T12:30:00Z',
        paymentType: 'alipay',
        orderType: 'balance',
      },
      global: {
        stubs: {
          Icon: true,
        },
      },
    })

    await flushPromises()
    expect(wrapper.text()).toContain('payment.qr.openPayWindow')

    await wrapper.get('button.btn.btn-secondary.text-sm').trigger('click')
    expect(openSpy).toHaveBeenCalledWith(
      'https://pay.example.com/session/42',
      'paymentPopup',
      expect.any(String),
    )

    openSpy.mockRestore()
  })

  it('actively verifies a stuck pending order and settles it when upstream confirms payment', async () => {
    pollOrderStatus.mockResolvedValue(orderFactory('PENDING'))
    verifyOrder.mockResolvedValue({
      data: orderFactory('COMPLETED'),
    })

    const wrapper = mount(PaymentStatusPanel, {
      props: {
        orderId: 42,
        qrCode: 'https://pay.example.com/qr/42',
        expiresAt: '2099-01-01T12:30:00Z',
        paymentType: 'wxpay',
        orderType: 'balance',
      },
      global: {
        stubs: {
          Icon: true,
        },
      },
    })

    await flushPromises()
    await vi.advanceTimersByTimeAsync(3000)
    await flushPromises()

    expect(pollOrderStatus).toHaveBeenCalledWith(42)
    expect(verifyOrder).toHaveBeenCalledWith('sub2_20260420abcd1234')
    expect(wrapper.text()).toContain('payment.result.success')
    expect(wrapper.emitted('success')).toHaveLength(1)
  })

  it('prevents overlapping polls via inFlight guard (V10-T58-FE)', async () => {
    let resolveFirst!: (val: unknown) => void
    const firstPromise = new Promise((resolve) => { resolveFirst = resolve })
    pollOrderStatus
      .mockReturnValueOnce(firstPromise)
      .mockResolvedValueOnce(orderFactory('PENDING'))

    mount(PaymentStatusPanel, {
      props: {
        orderId: 42,
        qrCode: 'https://pay.example.com/qr/42',
        expiresAt: '2099-01-01T12:30:00Z',
        paymentType: 'alipay',
        orderType: 'balance',
      },
      global: {
        stubs: {
          Icon: true,
        },
      },
    })

    await vi.advanceTimersByTimeAsync(3000)
    expect(pollOrderStatus).toHaveBeenCalledTimes(1)

    await vi.advanceTimersByTimeAsync(3000)
    expect(pollOrderStatus).toHaveBeenCalledTimes(1)

    resolveFirst(orderFactory('PENDING'))
    await flushPromises()

    await vi.advanceTimersByTimeAsync(3000)
    expect(pollOrderStatus).toHaveBeenCalledTimes(2)
  })

  it('recalculates countdown from absolute expires_at on visibilitychange', async () => {
    vi.setSystemTime(new Date('2026-12-26T10:00:00.000Z'))
    const originalDescriptor = Object.getOwnPropertyDescriptor(document, 'visibilityState')
    Object.defineProperty(document, 'visibilityState', { configurable: true, value: 'hidden' })

    const wrapper = mount(PaymentStatusPanel, {
      props: {
        orderId: 42,
        qrCode: 'https://pay.example.com/qr/42',
        expiresAt: '2026-12-26T10:01:00.000Z',
        paymentType: 'alipay',
        orderType: 'balance',
      },
      global: {
        stubs: {
          Icon: true,
        },
      },
    })

    expect(wrapper.text()).toContain('01:00')
    vi.setSystemTime(new Date('2026-12-26T10:00:35.000Z'))
    Object.defineProperty(document, 'visibilityState', { configurable: true, value: 'visible' })
    document.dispatchEvent(new Event('visibilitychange'))
    await flushPromises()

    expect(wrapper.text()).toContain('00:25')

    if (originalDescriptor) {
      Object.defineProperty(document, 'visibilityState', originalDescriptor)
    }
  })

  it('renders bonus_amount and currency-aware pay_amount on success', async () => {
    pollOrderStatus.mockResolvedValue({
      ...orderFactory('COMPLETED'),
      currency: 'HKD',
      amount: 165,
      pay_amount: 150,
      bonus_amount: 15,
    })

    const wrapper = mount(PaymentStatusPanel, {
      props: {
        orderId: 42,
        qrCode: 'https://pay.example.com/qr/42',
        expiresAt: '2099-01-01T12:30:00Z',
        paymentType: 'alipay',
        orderType: 'balance',
        currency: 'HKD',
      },
      global: {
        stubs: {
          Icon: true,
        },
      },
    })

    await vi.advanceTimersByTimeAsync(3000)
    await flushPromises()

    expect(wrapper.text()).toContain('$165.00')
    expect(wrapper.text()).toContain('$15.00')
    expect(wrapper.text()).toContain(formatPaymentAmount(150, 'HKD'))
  })
})
