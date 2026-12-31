import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, shallowMount } from '@vue/test-utils'
import PaymentView from '../PaymentView.vue'
import { PAYMENT_RECOVERY_STORAGE_KEY } from '@/components/payment/paymentFlow'

const routeState = vi.hoisted(() => ({
  path: '/purchase',
  query: {} as Record<string, unknown>,
}))

const routerReplace = vi.hoisted(() => vi.fn())
const routerPush = vi.hoisted(() => vi.fn())
const routerResolve = vi.hoisted(() => vi.fn(() => ({ href: '/payment/stripe?mock=1' })))
const createOrder = vi.hoisted(() => vi.fn())
const refreshUser = vi.hoisted(() => vi.fn())
const fetchActiveSubscriptions = vi.hoisted(() => vi.fn().mockResolvedValue(undefined))
const showError = vi.hoisted(() => vi.fn())
const showInfo = vi.hoisted(() => vi.fn())
const showWarning = vi.hoisted(() => vi.fn())
const getCheckoutInfo = vi.hoisted(() => vi.fn())
const bridgeInvoke = vi.hoisted(() => vi.fn())

vi.mock('vue-router', async () => {
  const actual = await vi.importActual<typeof import('vue-router')>('vue-router')
  return {
    ...actual,
    useRoute: () => routeState,
    useRouter: () => ({
      replace: routerReplace,
      push: routerPush,
      resolve: routerResolve,
    }),
  }
})

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string) => key,
    }),
  }
})

vi.mock('@/stores/auth', () => ({
  useAuthStore: () => ({
    user: {
      username: 'demo-user',
      balance: 0,
    },
    refreshUser,
  }),
}))

vi.mock('@/stores/payment', () => ({
  usePaymentStore: () => ({
    createOrder,
  }),
}))

vi.mock('@/stores/subscriptions', () => ({
  useSubscriptionStore: () => ({
    activeSubscriptions: [],
    fetchActiveSubscriptions,
  }),
}))

vi.mock('@/stores', () => ({
  useAppStore: () => ({
    showError,
    showInfo,
    showWarning,
  }),
}))

vi.mock('@/api/payment', () => ({
  paymentAPI: {
    getCheckoutInfo,
  },
}))

vi.mock('@/utils/device', () => ({
  isMobileDevice: () => true,
}))

function checkoutInfoFixture() {
  return {
    data: {
      methods: {
        wxpay: {
          daily_limit: 0,
          daily_used: 0,
          daily_remaining: 0,
          single_min: 0,
          single_max: 0,
          fee_rate: 0,
          available: true,
        },
      },
      global_min: 0,
      global_max: 0,
      plans: [],
      balance_disabled: false,
      balance_recharge_multiplier: 1,
      recharge_fee_rate: 0,
      help_text: '',
      help_image_url: '',
      stripe_publishable_key: '',
    },
  }
}

function checkoutInfoWithPlansFixture() {
  return {
    data: {
      ...checkoutInfoFixture().data,
      plans: [
        {
          id: 7,
          group_id: 3,
          name: 'Starter',
          description: '',
          price: 128,
          original_price: 0,
          validity_days: 30,
          validity_unit: 'day',
          rate_multiplier: 1,
          daily_limit_usd: null,
          weekly_limit_usd: null,
          monthly_limit_usd: null,
          features: [],
          group_platform: 'openai',
          sort_order: 1,
          for_sale: true,
          group_name: 'OpenAI',
        },
      ],
    },
  }
}

function jsapiOrderFixture(resumeToken: string) {
  return {
    order_id: 123,
    amount: 88,
    pay_amount: 88,
    fee_rate: 0,
    expires_at: '2099-01-01T00:10:00.000Z',
    payment_type: 'wxpay',
    out_trade_no: 'sub2_jsapi_123',
    result_type: 'jsapi_ready' as const,
    resume_token: resumeToken,
    jsapi: {
      appId: 'wx123',
      timeStamp: '1712345678',
      nonceStr: 'nonce',
      package: 'prepay_id=wx123',
      signType: 'RSA',
      paySign: 'signed',
    },
  }
}

function oauthOrderFixture() {
  return {
    order_id: 456,
    amount: 128,
    pay_amount: 128,
    fee_rate: 0,
    expires_at: '2099-01-01T00:10:00.000Z',
    payment_type: 'wxpay',
    result_type: 'oauth_required' as const,
    oauth: {
      authorize_url: '/api/v1/auth/oauth/wechat/payment/start?payment_type=wxpay&redirect=%2Fpurchase%3Ffrom%3Dwechat',
      appid: 'wx123',
      scope: 'snsapi_base',
      redirect_url: '/auth/wechat/payment/callback',
    },
  }
}

describe('PaymentView WeChat JSAPI flow', () => {
  beforeEach(() => {
    routeState.path = '/purchase'
    routeState.query = {
      wechat_resume: '1',
      wechat_resume_token: 'resume-token-123',
    }
    routerReplace.mockReset().mockResolvedValue(undefined)
    routerPush.mockReset().mockResolvedValue(undefined)
    routerResolve.mockClear()
    createOrder.mockReset()
    refreshUser.mockReset()
    fetchActiveSubscriptions.mockReset().mockResolvedValue(undefined)
    showError.mockReset()
    showInfo.mockReset()
    showWarning.mockReset()
    getCheckoutInfo.mockReset().mockResolvedValue(checkoutInfoFixture())
    bridgeInvoke.mockReset()
    window.localStorage.clear()
    ;(window as Window & { WeixinJSBridge?: { invoke: typeof bridgeInvoke } }).WeixinJSBridge = {
      invoke: bridgeInvoke,
    }
  })

  it('resets payment state and redirects to /payment/result after JSAPI reports success', async () => {
    createOrder.mockResolvedValue(jsapiOrderFixture('resume-token-123'))
    bridgeInvoke.mockImplementation((_action, _payload, callback) => {
      callback({ err_msg: 'get_brand_wcpay_request:ok' })
    })

    shallowMount(PaymentView, {
      global: {
        stubs: {
          Teleport: true,
          Transition: false,
        },
      },
    })
    await flushPromises()
    await flushPromises()

    expect(routerReplace).toHaveBeenCalledWith({ path: '/purchase', query: {} })
    expect(routerPush).toHaveBeenCalledWith({
      path: '/payment/result',
      query: {
        order_id: '123',
        out_trade_no: 'sub2_jsapi_123',
        resume_token: 'resume-token-123',
      },
    })
    expect(window.localStorage.getItem(PAYMENT_RECOVERY_STORAGE_KEY)).toBeNull()
  })

  it('resets payment state when JSAPI reports cancellation', async () => {
    createOrder.mockResolvedValue(jsapiOrderFixture('resume-token-cancel'))
    bridgeInvoke.mockImplementation((_action, _payload, callback) => {
      callback({ err_msg: 'get_brand_wcpay_request:cancel' })
    })

    shallowMount(PaymentView, {
      global: {
        stubs: {
          Teleport: true,
          Transition: false,
        },
      },
    })
    await flushPromises()
    await flushPromises()

    expect(showInfo).toHaveBeenCalledWith('payment.qr.cancelled')
    expect(routerPush).not.toHaveBeenCalled()
    expect(window.localStorage.getItem(PAYMENT_RECOVERY_STORAGE_KEY)).toBeNull()
  })

  it('clears stale recovery state when JSAPI never becomes available', async () => {
    vi.useFakeTimers()
    createOrder.mockResolvedValue(jsapiOrderFixture('resume-token-missing-bridge'))
    ;(window as Window & { WeixinJSBridge?: { invoke: typeof bridgeInvoke } }).WeixinJSBridge = undefined

    const wrapper = shallowMount(PaymentView, {
      global: {
        stubs: {
          Teleport: true,
          Transition: false,
        },
      },
    })

    await flushPromises()
    await vi.advanceTimersByTimeAsync(4000)
    await flushPromises()
    await flushPromises()

    expect(showError).toHaveBeenCalledWith(
      'payment.errors.wechatJsapiUnavailable payment.errors.wechatOpenInWeChatHint',
    )
    expect(routerPush).not.toHaveBeenCalled()
    expect(window.localStorage.getItem(PAYMENT_RECOVERY_STORAGE_KEY)).toBeNull()
    expect(wrapper.html()).not.toContain('payment-status-panel-stub')
  })

  it('clears a stale recovery snapshot before handling wechat resume callback params', async () => {
    createOrder.mockRejectedValueOnce(new Error('resume failed'))
    window.localStorage.setItem(PAYMENT_RECOVERY_STORAGE_KEY, JSON.stringify({
      orderId: 999,
      amount: 66,
      qrCode: 'stale-qr',
      expiresAt: '2099-01-01T00:10:00.000Z',
      paymentType: 'alipay',
      payUrl: 'https://pay.example.com/stale',
      outTradeNo: 'stale-out-trade-no',
      clientSecret: '',
      intentId: '',
      currency: '',
      countryCode: '',
      paymentEnv: '',
      payAmount: 66,
      orderType: 'balance',
      paymentMode: 'popup',
      resumeToken: '',
      createdAt: Date.UTC(2099, 0, 1, 0, 0, 0),
    }))

    shallowMount(PaymentView, {
      global: {
        stubs: {
          Teleport: true,
          Transition: false,
        },
      },
    })
    await flushPromises()
    await flushPromises()

    expect(createOrder).toHaveBeenCalledWith(expect.objectContaining({
      wechat_resume_token: 'resume-token-123',
    }))
    expect(window.localStorage.getItem(PAYMENT_RECOVERY_STORAGE_KEY)).toBeNull()
  })

  it('keeps subscription resume context for token-only WeChat callbacks', async () => {
    routeState.query = {
      wechat_resume: '1',
      wechat_resume_token: 'resume-subscription-7',
      payment_type: 'wxpay_direct',
      order_type: 'subscription',
      plan_id: '7',
    }
    getCheckoutInfo.mockResolvedValue(checkoutInfoWithPlansFixture())
    createOrder.mockResolvedValue(oauthOrderFixture())

    const originalLocation = window.location
    const locationState = {
      href: 'http://localhost/purchase',
      origin: 'http://localhost',
    }
    Object.defineProperty(window, 'location', {
      configurable: true,
      value: locationState,
    })

    shallowMount(PaymentView, {
      global: {
        stubs: {
          Teleport: true,
          Transition: false,
        },
      },
    })
    await flushPromises()
    await flushPromises()

    expect(routerReplace).toHaveBeenCalledWith({ path: '/purchase', query: {} })
    expect(createOrder).toHaveBeenCalledWith(expect.objectContaining({
      payment_type: 'wxpay',
      order_type: 'subscription',
      plan_id: 7,
      wechat_resume_token: 'resume-subscription-7',
    }))
    expect(locationState.href).toContain('/api/v1/auth/oauth/wechat/payment/start?')
    expect(new URL(locationState.href, 'http://localhost').searchParams.get('redirect')).toBe(
      '/purchase?from=wechat&payment_type=wxpay&order_type=subscription&plan_id=7',
    )

    Object.defineProperty(window, 'location', {
      configurable: true,
      value: originalLocation,
    })
  })

  it('retains an ambiguous mobile QR fallback for confirmation without another create', async () => {
    routeState.query = {
      wechat_resume: '1',
      wechat_resume_token: 'resume-token-h5',
      payment_type: 'wxpay_direct',
    }
    createOrder
      .mockRejectedValueOnce({ reason: 'WECHAT_H5_NOT_AUTHORIZED' })
      .mockResolvedValueOnce({
        order_id: 779,
        amount: 88,
        pay_amount: 88,
        fee_rate: 0,
        expires_at: '2099-01-01T00:10:00.000Z',
        payment_type: 'wxpay',
        result_type: 'confirming',
        out_trade_no: 'sub2_pending_779',
      })

    const wrapper = shallowMount(PaymentView, {
      global: { stubs: { AppLayout: { template: '<div><slot /></div>' }, Teleport: true, Transition: false } },
    })
    await flushPromises()
    await flushPromises()

    expect(createOrder).toHaveBeenCalledTimes(2)
    expect(showError).not.toHaveBeenCalled()
    expect(showWarning).not.toHaveBeenCalledWith('payment.errors.mobilePaymentFallbackToQr')
    expect(wrapper.findComponent({ name: 'PaymentStatusPanel' }).props()).toMatchObject({
      orderId: 779, confirming: true, qrCode: '',
    })
    expect(JSON.parse(window.localStorage.getItem(PAYMENT_RECOVERY_STORAGE_KEY) || '{}')).toMatchObject({
      confirming: true, outTradeNo: 'sub2_pending_779', orderId: 779,
    })
    wrapper.unmount()
  })

  it('falls back to QR flow when mobile WeChat payment is unavailable', async () => {
    routeState.query = {
      wechat_resume: '1',
      wechat_resume_token: 'resume-token-h5',
      payment_type: 'wxpay_direct',
    }
    createOrder
      .mockRejectedValueOnce({ reason: 'WECHAT_H5_NOT_AUTHORIZED' })
      .mockResolvedValueOnce({
        order_id: 778,
        amount: 88,
        pay_amount: 88,
        fee_rate: 0,
        expires_at: '2099-01-01T00:10:00.000Z',
        payment_type: 'wxpay',
        qr_code: 'weixin://wxpay/bizpayurl?pr=fallback-native',
        out_trade_no: 'sub2_qr_778',
      })

    shallowMount(PaymentView, {
      global: {
        stubs: {
          Teleport: true,
          Transition: false,
        },
      },
    })
    await flushPromises()
    await flushPromises()

    expect(createOrder).toHaveBeenNthCalledWith(1, expect.objectContaining({
      payment_type: 'wxpay',
      is_mobile: true,
      wechat_resume_token: 'resume-token-h5',
    }))
    expect(createOrder).toHaveBeenNthCalledWith(2, expect.objectContaining({
      payment_type: 'wxpay',
      is_mobile: false,
      payment_source: 'hosted_redirect',
    }))
    expect(showWarning).toHaveBeenCalledWith('payment.errors.mobilePaymentFallbackToQr')
    expect(showError).not.toHaveBeenCalled()
    expect(window.localStorage.getItem(PAYMENT_RECOVERY_STORAGE_KEY)).toContain('weixin://wxpay/bizpayurl?pr=fallback-native')
  })
})

describe('PaymentView V10 checkout features', () => {
  beforeEach(() => {
    routeState.path = '/purchase'
    routeState.query = {}
    routerReplace.mockReset().mockResolvedValue(undefined)
    routerPush.mockReset().mockResolvedValue(undefined)
    createOrder.mockReset()
    refreshUser.mockReset()
    fetchActiveSubscriptions.mockReset().mockResolvedValue(undefined)
    showError.mockReset()
    showInfo.mockReset()
    showWarning.mockReset()
    getCheckoutInfo.mockReset()
    window.localStorage.clear()
  })

  it('sanitizes help_text and recharge_bonus_notice Markdown to prevent XSS (V10-T50)', async () => {
    getCheckoutInfo.mockResolvedValue({
      data: {
        ...checkoutInfoFixture().data,
        help_text: 'Safe help <script>alert(1)</script> [docs](https://example.com)',
        recharge_bonus_notice: '**Bonus!** <img src=x onerror=alert(2)>',
      },
    })

    const wrapper = shallowMount(PaymentView, {
      global: {
        stubs: {
          AppLayout: { template: '<div><slot /></div>' },
          Teleport: true,
          Transition: false,
        },
      },
    })
    await flushPromises()

    const html = wrapper.html()
    expect(html).not.toContain('<script')
    expect(html).not.toContain('onerror=')
    expect(html).toContain('Safe help')
    expect(html).toContain('<strong>Bonus!</strong>')
  })

  it('shows empty state gracefully when methods map is empty (V10-T42-FE)', async () => {
    getCheckoutInfo.mockResolvedValue({
      data: {
        ...checkoutInfoFixture().data,
        methods: {},
      },
    })

    const wrapper = shallowMount(PaymentView, {
      global: {
        stubs: {
          AppLayout: { template: '<div><slot /></div>' },
          Teleport: true,
          Transition: false,
        },
      },
    })
    await flushPromises()

    expect(wrapper.text()).toContain('payment.notAvailable')
  })

  it('hides subscription tab and blocks ?tab=subscription deep link when subscription_enabled=false (V10-T16-FE)', async () => {
    routeState.query = { tab: 'subscription' }
    getCheckoutInfo.mockResolvedValue({
      data: {
        ...checkoutInfoWithPlansFixture().data,
        subscription_enabled: false,
        balance_disabled: false,
      },
    })

    const wrapper = shallowMount(PaymentView, {
      global: {
        stubs: {
          AppLayout: { template: '<div><slot /></div>' },
          Teleport: true,
          Transition: false,
        },
      },
    })
    await flushPromises()

    expect(wrapper.text()).not.toContain('payment.tabSubscribe')
    expect(wrapper.text()).toContain('payment.rechargeAccount')
    expect(fetchActiveSubscriptions).not.toHaveBeenCalled()
  })

  it('shows allDisabled empty state when both recharge and subscription are disabled', async () => {
    getCheckoutInfo.mockResolvedValue({
      data: {
        ...checkoutInfoFixture().data,
        subscription_enabled: false,
        balance_disabled: true,
      },
    })

    const wrapper = shallowMount(PaymentView, {
      global: {
        stubs: {
          AppLayout: { template: '<div><slot /></div>' },
          Teleport: true,
          Transition: false,
        },
      },
    })
    await flushPromises()

    expect(wrapper.text()).toContain('payment.allDisabled')
  })

  it('keeps checkoutReady false and blocks submission when initial getCheckoutInfo rejects', async () => {
    getCheckoutInfo.mockRejectedValueOnce(new Error('checkout load failed'))

    const wrapper = shallowMount(PaymentView, {
      global: {
        stubs: {
          AppLayout: { template: '<div><slot /></div>' },
          Teleport: true,
          Transition: false,
        },
      },
    })
    await flushPromises()

    const fixture = checkoutInfoWithPlansFixture().data
    const vm = wrapper.vm as unknown as {
      checkout: typeof fixture
      checkoutReady: boolean
      canSubmit: boolean
      canSubmitSubscription: boolean
      amount: number | null
      selectedMethod: string
      selectedPlan: (typeof fixture.plans)[number] | null
      handleSubmitRecharge: () => Promise<void>
      confirmSubscribe: () => Promise<void>
    }
    expect(showError).toHaveBeenCalledTimes(1)
    expect(fetchActiveSubscriptions).not.toHaveBeenCalled()

    // Populate a valid recharge amount, payment method, and subscription plan so
    // checkoutReady === false is genuinely the sole condition blocking submission.
    vm.checkout.methods = fixture.methods
    vm.selectedMethod = 'wxpay'
    vm.amount = 100
    vm.selectedPlan = fixture.plans[0]
    await flushPromises()

    expect(vm.selectedPlan).toEqual(fixture.plans[0])
    expect(vm.selectedMethod).toBe('wxpay')
    expect(vm.checkoutReady).toBe(false)
    expect(vm.canSubmit).toBe(false)
    expect(vm.canSubmitSubscription).toBe(false)

    await vm.handleSubmitRecharge()
    await vm.confirmSubscribe()
    expect(createOrder).not.toHaveBeenCalled()

    // Sanity check: flipping checkoutReady alone enables both submit gates.
    vm.checkoutReady = true
    await flushPromises()
    expect(vm.canSubmit).toBe(true)
    expect(vm.canSubmitSubscription).toBe(true)
  })

  it('resets checkoutReady to false and blocks submission when reload getCheckoutInfo rejects after prior success', async () => {
    routeState.query = { tab: 'subscription', group: '3' }
    getCheckoutInfo
      .mockResolvedValueOnce(checkoutInfoWithPlansFixture())
      .mockRejectedValueOnce(new Error('checkout reload failed'))

    const wrapper = shallowMount(PaymentView, {
      global: {
        stubs: {
          AppLayout: { template: '<div><slot /></div>' },
          Teleport: true,
          Transition: false,
        },
      },
    })
    await flushPromises()

    const vm = wrapper.vm as unknown as {
      checkoutReady: boolean
      canSubmit: boolean
      canSubmitSubscription: boolean
      amount: number | null
      selectedMethod: string
      selectedPlan: { id: number } | null
      loadCheckoutInfo: () => Promise<void>
      handleSubmitRecharge: () => Promise<void>
      confirmSubscribe: () => Promise<void>
    }
    vm.amount = 100
    await flushPromises()

    expect(vm.checkoutReady).toBe(true)
    expect(vm.selectedPlan?.id).toBe(7)
    expect(vm.selectedMethod).toBe('wxpay')
    expect(vm.canSubmit).toBe(true)
    expect(vm.canSubmitSubscription).toBe(true)

    // Reload fails -> checkoutReady MUST flip back to false and block both submit paths
    // even while the previously selected plan, method, and amount remain populated.
    await vm.loadCheckoutInfo()
    await flushPromises()

    expect(showError).toHaveBeenCalledTimes(1)
    expect(vm.selectedPlan?.id).toBe(7)
    expect(vm.selectedMethod).toBe('wxpay')
    expect(vm.checkoutReady).toBe(false)
    expect(vm.canSubmit).toBe(false)
    expect(vm.canSubmitSubscription).toBe(false)

    await vm.handleSubmitRecharge()
    await vm.confirmSubscribe()
    expect(createOrder).not.toHaveBeenCalled()
  })
})

describe('PaymentView quick amounts and custom amount switch', () => {
  beforeEach(() => {
    routeState.path = '/purchase'
    routeState.query = {}
    routerReplace.mockReset().mockResolvedValue(undefined)
    routerPush.mockReset().mockResolvedValue(undefined)
    createOrder.mockReset()
    refreshUser.mockReset()
    fetchActiveSubscriptions.mockReset().mockResolvedValue(undefined)
    showError.mockReset()
    showInfo.mockReset()
    showWarning.mockReset()
    getCheckoutInfo.mockReset()
    window.localStorage.clear()
  })

  it('falls back to default quick amounts and disables custom amount when fields are omitted', async () => {
    getCheckoutInfo.mockResolvedValue({
      data: checkoutInfoFixture().data,
    })

    const wrapper = shallowMount(PaymentView, {
      global: {
        stubs: {
          AppLayout: { template: '<div><slot /></div>' },
          Teleport: true,
          Transition: false,
        },
      },
    })
    await flushPromises()

    const amountInput = wrapper.findComponent({ name: 'AmountInput' })
    expect(amountInput.props('amounts')).toEqual([10, 50, 100, 500])
    expect(amountInput.props('allowCustom')).toBe(false)
  })

  it('preserves explicit empty quick_amounts when custom_amount_enabled is true', async () => {
    getCheckoutInfo.mockResolvedValue({
      data: {
        ...checkoutInfoFixture().data,
        quick_amounts: [],
        custom_amount_enabled: true,
      },
    })

    const wrapper = shallowMount(PaymentView, {
      global: {
        stubs: {
          AppLayout: { template: '<div><slot /></div>' },
          Teleport: true,
          Transition: false,
        },
      },
    })
    await flushPromises()

    const amountInput = wrapper.findComponent({ name: 'AmountInput' })
    expect(amountInput.props('amounts')).toEqual([])
    expect(amountInput.props('allowCustom')).toBe(true)

    const vm = wrapper.vm as unknown as { amount: number | null; canSubmit: boolean }
    vm.amount = 33.5
    await flushPromises()
    expect(vm.canSubmit).toBe(true)
  })

  it('blocks non-quick amounts and permits cent-exact quick amounts when custom amount is disabled', async () => {
    getCheckoutInfo.mockResolvedValue({
      data: {
        ...checkoutInfoFixture().data,
        quick_amounts: [19.99, 50],
        custom_amount_enabled: false,
      },
    })

    const wrapper = shallowMount(PaymentView, {
      global: {
        stubs: {
          AppLayout: { template: '<div><slot /></div>' },
          Teleport: true,
          Transition: false,
        },
      },
    })
    await flushPromises()

    const vm = wrapper.vm as unknown as {
      amount: number | null
      canSubmit: boolean
      handleSubmitRecharge: () => Promise<void>
    }

    vm.amount = 20
    await flushPromises()
    expect(vm.canSubmit).toBe(false)
    expect(wrapper.text()).toContain('payment.errors.CUSTOM_AMOUNT_DISABLED')
    await vm.handleSubmitRecharge()
    expect(createOrder).not.toHaveBeenCalled()

    vm.amount = 19.99
    await flushPromises()
    expect(vm.canSubmit).toBe(true)
  })

  it('clears incompatible selected amount when switching payment method with custom amount disabled', async () => {
    getCheckoutInfo.mockResolvedValue({
      data: {
        ...checkoutInfoFixture().data,
        methods: {
          alipay: {
            daily_limit: 0,
            single_min: 1,
            single_max: 100,
            fee_rate: 0,
            available: true,
          },
          wxpay: {
            daily_limit: 0,
            single_min: 200,
            single_max: 1000,
            fee_rate: 0,
            available: true,
          },
        },
        quick_amounts: [10, 50, 500],
        custom_amount_enabled: false,
      },
    })

    const wrapper = shallowMount(PaymentView, {
      global: {
        stubs: {
          AppLayout: { template: '<div><slot /></div>' },
          Teleport: true,
          Transition: false,
        },
      },
    })
    await flushPromises()

    const vm = wrapper.vm as unknown as {
      selectedMethod: string
      amount: number | null
      canSubmit: boolean
    }
    expect(vm.selectedMethod).toBe('alipay')
    vm.amount = 10
    await flushPromises()
    expect(vm.canSubmit).toBe(true)

    vm.selectedMethod = 'wxpay'
    await flushPromises()
    expect(vm.amount).toBeNull()
    expect(vm.canSubmit).toBe(false)
  })

  it('shows friendly i18n error toast when backend returns CUSTOM_AMOUNT_DISABLED', async () => {
    getCheckoutInfo.mockResolvedValue({
      data: {
        ...checkoutInfoFixture().data,
        quick_amounts: [10, 50],
        custom_amount_enabled: false,
      },
    })
    createOrder.mockRejectedValueOnce({ reason: 'CUSTOM_AMOUNT_DISABLED' })

    const wrapper = shallowMount(PaymentView, {
      global: {
        stubs: {
          AppLayout: { template: '<div><slot /></div>' },
          Teleport: true,
          Transition: false,
        },
      },
    })
    await flushPromises()

    const vm = wrapper.vm as unknown as {
      amount: number | null
      handleSubmitRecharge: () => Promise<void>
    }
    vm.amount = 10
    await flushPromises()
    await vm.handleSubmitRecharge()
    await flushPromises()

    expect(showError).toHaveBeenCalledWith('payment.errors.CUSTOM_AMOUNT_DISABLED')
  })
})
